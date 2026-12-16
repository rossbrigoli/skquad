package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/k8sname"
)

const (
	secondsFormat = "%d seconds"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

const migrationLockKey int64 = 0x5A51444144
const agentWorkNotifyChannel = "skquad_agent_work"

// chatStreamNotifyChannel carries chat stream events (ADR-0031).
const chatStreamNotifyChannel = "skquad_chat_stream"

type migrationFile struct {
	Version  string
	SQL      string
	Checksum string
}

// PostgresStore persists control-plane data in Postgres.
type PostgresStore struct {
	pool *pgxpool.Pool
	// workHub holds the one LISTEN for agent work waits (S-438).
	workHub *agentWorkHub
}

// NewPostgresStore connects to Postgres, pings it, and applies embedded
// migrations under a Postgres advisory lock.
func NewPostgresStore(ctx context.Context, databaseURL string) (*PostgresStore, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}

	store := &PostgresStore{
		pool:    pool,
		workHub: newAgentWorkHub(pgListenConnector(pool.Config().ConnConfig)),
	}
	if err := store.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return store, nil
}

// PoolStat reads the connection pool's statistics (chat wake step 1).
func (p *PostgresStore) PoolStat() *pgxpool.Stat {
	return p.pool.Stat()
}

// Close stops the agent work listener and releases the database pool.
func (p *PostgresStore) Close() {
	p.workHub.close()
	p.pool.Close()
}

func (p *PostgresStore) migrate(ctx context.Context) error {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("postgres: acquire migration connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockKey); err != nil {
		return fmt.Errorf("postgres: acquire migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockKey)
	}()

	if err := ensureSchemaMigrations(ctx, conn); err != nil {
		return err
	}
	migrations, err := readMigrationFiles()
	if err != nil {
		return err
	}
	for _, migration := range migrations {
		applied, err := migrationApplied(ctx, conn, migration)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("postgres: begin migration %s: %w", migration.Version, err)
		}
		if err := applyMigrationTx(ctx, tx, migration); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("postgres: commit migration %s: %w", migration.Version, err)
		}
	}
	return nil
}

func readMigrationFiles() ([]migrationFile, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("postgres: read migrations: %w", err)
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	migrations := []migrationFile{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("postgres: read migration %s: %w", entry.Name(), err)
		}
		migrations = append(migrations, migrationFile{
			Version:  entry.Name(),
			SQL:      string(body),
			Checksum: migrationChecksum(body),
		})
	}
	return migrations, nil
}

func migrationChecksum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func vectorLiteral(values []float64) string {
	if len(values) == 0 {
		return ""
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.FormatFloat(value, 'g', -1, 64))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func parseVectorText(raw string) []float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	values := make([]float64, 0, len(parts))
	for _, part := range parts {
		value, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil {
			return nil
		}
		values = append(values, value)
	}
	return values
}

func ensureSchemaMigrations(ctx context.Context, conn *pgxpool.Conn) error {
	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    text PRIMARY KEY,
			checksum   text NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now()
		)
	`); err != nil {
		return fmt.Errorf("postgres: ensure schema_migrations: %w", err)
	}
	return nil
}

func migrationApplied(ctx context.Context, conn *pgxpool.Conn, migration migrationFile) (bool, error) {
	var checksum string
	err := conn.QueryRow(ctx, `
		SELECT checksum
		FROM schema_migrations
		WHERE version = $1
	`, migration.Version).Scan(&checksum)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("postgres: read migration ledger %s: %w", migration.Version, err)
	}
	if checksum != migration.Checksum {
		return false, fmt.Errorf("postgres: migration %s checksum mismatch", migration.Version)
	}
	return true, nil
}

func applyMigrationTx(ctx context.Context, tx pgx.Tx, migration migrationFile) error {
	if _, err := tx.Exec(ctx, migration.SQL); err != nil {
		return fmt.Errorf("postgres: apply migration %s: %w", migration.Version, err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO schema_migrations (version, checksum)
		VALUES ($1, $2)
	`, migration.Version, migration.Checksum); err != nil {
		return fmt.Errorf("postgres: record migration %s: %w", migration.Version, err)
	}
	return nil
}

func (p *PostgresStore) enqueueKubernetesOutboxTx(ctx context.Context, tx pgx.Tx, aggregateType, aggregateID, operation string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("postgres: marshal kubernetes outbox payload: %w", err)
	}
	// Coalesce: every CR write payload is full-state and idempotent, so any
	// still-pending/failed event for the same aggregate is superseded by the
	// one being enqueued. Without this, a producer-rate burst (e.g. a runtime
	// retry loop) grows the backlog unboundedly and delays the one wake that
	// matters. Same-tx UPDATE keeps ordering-safe: the INSERT below is the
	// only live event for this aggregate when the worker leases it.
	//
	// S-377: a delete is never superseded. Aggregate ids are never reused,
	// so an event enqueued after a delete is a stale upsert (e.g. a fan-out
	// that read the agent before the delete committed); letting it
	// supersede the delete left the CR in place forever. The worker turns
	// such a stale upsert into a delete (kube.applyOutboxEvent).
	if _, err := tx.Exec(ctx, `
		UPDATE kubernetes_outbox
		SET status = 'applied',
		    last_error = 'coalesced: superseded by newer event at enqueue',
		    updated_at = now()
		WHERE aggregate_type = $1 AND aggregate_id = $2
		  AND status IN ('pending', 'failed')
		  AND operation NOT IN ('delete_agent', 'delete_squad')
	`, aggregateType, aggregateID); err != nil {
		return mapPgErr(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO kubernetes_outbox (aggregate_type, aggregate_id, operation, payload)
		VALUES ($1, $2, $3, $4)
	`, aggregateType, aggregateID, operation, raw); err != nil {
		return mapPgErr(err)
	}
	return nil
}

func (p *PostgresStore) enqueueSquadOutboxTx(ctx context.Context, tx pgx.Tx, operation string, squad *domain.Squad) error {
	return p.enqueueKubernetesOutboxTx(ctx, tx, domain.KubernetesAggregateSquad, squad.ID, operation, domain.KubernetesOutboxPayload{Squad: squad})
}

func (p *PostgresStore) enqueueAgentOutboxTx(ctx context.Context, tx pgx.Tx, operation string, agent *domain.Agent) error {
	identity, err := getAgentIdentityTx(ctx, tx, agent.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if errors.Is(err, ErrNotFound) {
		identity = nil
	}
	return p.enqueueKubernetesOutboxTx(ctx, tx, domain.KubernetesAggregateAgent, agent.ID, operation, domain.KubernetesOutboxPayload{
		Agent:    agent,
		Identity: identity,
	})
}

func getAgentTx(ctx context.Context, tx pgx.Tx, id string) (*domain.Agent, error) {
	row := tx.QueryRow(ctx, `
		SELECT id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		       coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
		FROM agents
		WHERE id = $1
	`, id)
	return scanAgent(row)
}

func getAgentIdentityTx(ctx context.Context, tx pgx.Tx, agentID string) (*domain.AgentIdentity, error) {
	row := tx.QueryRow(ctx, `
		SELECT id::text, agent_id::text, credential_ref, credential_hash, coalesce(virtual_key_ref, ''), created_by::text, created_at, rotated_at, gateway_key_token, gateway_key_status, generation
		FROM agent_identities
		WHERE agent_id = $1
	`, agentID)
	return scanAgentIdentity(row)
}

func (p *PostgresStore) GetUser(ctx context.Context, id string) (*domain.User, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
		FROM users
		WHERE id = $1
	`, id)
	return scanUser(row)
}

func (p *PostgresStore) GetUserByEmail(ctx context.Context, email string) (*domain.User, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
		FROM users
		WHERE email = lower($1)
		ORDER BY created_at
		LIMIT 1
	`, email)
	return scanUser(row)
}

func (p *PostgresStore) UpsertUser(ctx context.Context, u *domain.User) (*domain.User, error) {
	role := u.Role
	if role == "" {
		role = domain.RoleUser
	}
	issuer := strings.TrimSpace(u.OIDCIssuer)
	subject := strings.TrimSpace(u.OIDCSubject)
	if issuer == "" || subject == "" {
		existing, err := p.GetUserByEmail(ctx, u.Email)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if err == nil {
			row := p.pool.QueryRow(ctx, `
				UPDATE users
				SET name = $2
				WHERE id = $1
				RETURNING id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
			`, existing.ID, u.Name)
			return scanUser(row)
		}
		row := p.pool.QueryRow(ctx, `
			INSERT INTO users (email, email_verified, name, role)
			VALUES (lower($1), $2, $3, $4)
			RETURNING id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
		`, u.Email, u.EmailVerified, u.Name, role)
		return scanUser(row)
	}
	// S-427: every authenticated request comes through here, so the
	// steady state is a read. The upsert below always rewrites the row
	// (and commits), even when the profile is unchanged; it now runs only
	// for a new user or a changed email, verification or name.
	if existing, err := p.getUserByOIDC(ctx, issuer, subject); err == nil && userProfileUnchanged(existing, u) {
		return existing, nil
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	row := p.pool.QueryRow(ctx, `
		INSERT INTO users (oidc_issuer, oidc_subject, email, email_verified, name, role)
		VALUES (nullif($1, ''), nullif($2, ''), lower($3), $4, $5, $6)
		ON CONFLICT (oidc_issuer, oidc_subject)
		WHERE oidc_issuer IS NOT NULL AND oidc_subject IS NOT NULL
		DO UPDATE
		SET email = EXCLUDED.email,
		    email_verified = EXCLUDED.email_verified,
		    name = EXCLUDED.name
		RETURNING id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
	`, issuer, subject, u.Email, u.EmailVerified, u.Name, role)
	return scanUser(row)
}

// getUserByOIDC reads the user bound to an OIDC issuer and subject.
func (p *PostgresStore) getUserByOIDC(ctx context.Context, issuer, subject string) (*domain.User, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
		FROM users
		WHERE oidc_issuer = $1 AND oidc_subject = $2
	`, issuer, subject)
	return scanUser(row)
}

// userProfileUnchanged reports whether the stored user already holds the
// profile fields an OIDC upsert would write. Email is compared lowercased,
// as the upsert stores it; a case-folding difference between Go and
// Postgres only costs an unneeded upsert. Role is not compared: after the
// first login it is app-managed and the upsert never changes it.
func userProfileUnchanged(stored, incoming *domain.User) bool {
	return stored.Email == strings.ToLower(incoming.Email) &&
		stored.EmailVerified == incoming.EmailVerified &&
		stored.Name == incoming.Name
}

func (p *PostgresStore) SetUserRole(ctx context.Context, id string, role domain.Role) error {
	return p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		tag, err := tx.Exec(ctx, `
			UPDATE users
			SET role = $2
			WHERE id = $1
		`, id, role)
		if err != nil {
			return "", mapPgErr(err)
		}
		if tag.RowsAffected() == 0 {
			return "", ErrNotFound
		}
		return id, nil
	})
}

func (p *PostgresStore) ListUsers(ctx context.Context) ([]*domain.User, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, coalesce(oidc_issuer, ''), coalesce(oidc_subject, ''), email, email_verified, name, role, created_at
		FROM users
		ORDER BY email
	`)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	users := make([]*domain.User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, mapPgErr(rows.Err())
}

func (p *PostgresStore) CreateSquad(ctx context.Context, s *domain.Squad) (*domain.Squad, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		INSERT INTO squads (name, mission, prompt, operating_model, owner_id, namespace, status, board_policy)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
	`, s.Name, s.Mission, s.Prompt, defaultJSON(s.OperatingModel, "{}"), s.OwnerID, s.Namespace, defaultSquadStatus(s.Status), boardPolicyJSON(s.BoardPolicy))
	created, err := scanSquad(row)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO kanban_boards (squad_id)
		VALUES ($1)
	`, created.ID); err != nil {
		return nil, mapPgErr(err)
	}
	// S-158: a squad born with a prompt (e.g. from a template) records its
	// first revision in the same transaction as the row insert.
	if intent := DrainPromptRevision(ctx); intent != nil && created.Prompt != "" {
		rev := buildPromptRevision(intent, created.Prompt)
		rev.ScopeID = created.ID
		if err := insertPromptRevisionTx(ctx, tx, rev); err != nil {
			return nil, err
		}
	}
	if err := p.enqueueSquadOutboxTx(ctx, tx, domain.KubernetesOpUpsertSquad, created); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) GetSquad(ctx context.Context, id string) (*domain.Squad, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
		FROM squads
		WHERE id = $1
	`, id)
	return scanSquad(row)
}

func (p *PostgresStore) GetSquadByName(ctx context.Context, ownerID, name string) (*domain.Squad, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
		FROM squads
		WHERE owner_id = $1 AND lower(name) = lower($2)
	`, ownerID, name)
	return scanSquad(row)
}

// SquadNamespaceExists reports whether any squad already owns the namespace
// (S-156 namespace de-duplication).
func (p *PostgresStore) SquadNamespaceExists(ctx context.Context, namespace string) (bool, error) {
	var exists bool
	err := p.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM squads WHERE namespace = $1)`, namespace).Scan(&exists)
	if err != nil {
		return false, mapPgErr(err)
	}
	return exists, nil
}

// GetAgentByNameForOwner finds an agent by name across every squad owned by
// ownerID (S-156 per-user agent name uniqueness).
func (p *PostgresStore) GetAgentByNameForOwner(ctx context.Context, ownerID, name string) (*domain.Agent, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT a.id::text, a.squad_id::text, a.name, a.role, a.system_prompt, coalesce(a.identity_id::text, ''),
		       coalesce(a.ai_model_id::text, ''), coalesce(a.fallback_ai_model_id::text, ''), a.permissions, a.idle_timeout_sec, a.thinking_level, a.storage_enabled, a.storage_size, a.deployment_name, a.workspace_pvc_name, a.chat_reset_at, a.status, a.created_at, a.updated_at, a.self_approve_allowed, a.task_subagent_max_turns, a.flavor, a.chat_max_tool_steps
		FROM agents a
		JOIN squads s ON s.id = a.squad_id
		WHERE s.owner_id = $1 AND lower(a.name) = lower($2)
		LIMIT 1`, ownerID, name)
	return scanAgent(row)
}

func (p *PostgresStore) UpdateSquad(ctx context.Context, s *domain.Squad) (*domain.Squad, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-PROMPT WP2: a declared prompt revision lands in the same
	// transaction as the squad row update (append-only history).
	if intent := DrainPromptRevision(ctx); intent != nil {
		if err := p.appendPromptRevisionTx(ctx, tx, intent, `SELECT prompt FROM squads WHERE id = $1`, s.Prompt, s.ID); err != nil {
			return nil, err
		}
	}

	row := tx.QueryRow(ctx, `
		UPDATE squads
		SET name = $2,
		    mission = $3,
		    prompt = $4,
		    operating_model = CASE
		        WHEN squads.operating_model ? 'egress'
		        THEN ($5::jsonb - 'egress') || jsonb_build_object('egress', squads.operating_model->'egress')
		        ELSE $5::jsonb - 'egress'
		    END,
		    status = $6,
		    board_policy = $7,
		    updated_at = now()
		WHERE id = $1
		RETURNING id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
	`, s.ID, s.Name, s.Mission, s.Prompt, defaultJSON(s.OperatingModel, "{}"), defaultSquadStatus(s.Status), boardPolicyJSON(s.BoardPolicy))
	updated, err := scanSquad(row)
	if err != nil {
		return nil, err
	}
	if err := p.enqueueSquadOutboxTx(ctx, tx, domain.KubernetesOpUpsertSquad, updated); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

// SetSquadEgress replaces the squad's egress settings under a
// compare-and-set on their ETag (ADR-0029 D3). The row is locked first, so
// a concurrent UpdateSquad (which keeps the stored egress) cannot
// interleave.
func (p *PostgresStore) SetSquadEgress(ctx context.Context, squadID string, egress domain.SquadEgress, expectedETag string) (*domain.Squad, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT operating_model FROM squads WHERE id = $1 FOR UPDATE`, squadID).Scan(&raw); err != nil {
		return nil, mapPgErr(err)
	}
	current, err := domain.SquadEgressFromOperatingModel(raw)
	if err != nil {
		return nil, err
	}
	if domain.SquadEgressETag(current) != expectedETag {
		return nil, ErrPreconditionFailed
	}
	model, err := domain.OperatingModelWithEgress(raw, egress)
	if err != nil {
		return nil, err
	}
	row := tx.QueryRow(ctx, `
		UPDATE squads
		SET operating_model = $2, updated_at = now()
		WHERE id = $1
		RETURNING id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
	`, squadID, []byte(model))
	updated, err := scanSquad(row)
	if err != nil {
		return nil, err
	}
	if err := p.enqueueSquadOutboxTx(ctx, tx, domain.KubernetesOpUpsertSquad, updated); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

// GetBoardPolicy returns the raw squad board-policy document (ADR-0016 D8).
func (p *PostgresStore) GetBoardPolicy(ctx context.Context, squadID string) (domain.BoardPolicy, error) {
	var raw []byte
	err := p.pool.QueryRow(ctx, `SELECT board_policy FROM squads WHERE id = $1`, squadID).Scan(&raw)
	if err != nil {
		return domain.BoardPolicy{}, mapPgErr(err)
	}
	var policy domain.BoardPolicy
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &policy); err != nil {
			return domain.BoardPolicy{}, fmt.Errorf("decode squad board_policy: %w", err)
		}
	}
	return policy, nil
}

// UpdateBoardPolicy replaces the whole board-policy document (S-289).
// Board policy is control-plane-only state (transition guards read it at
// transition time), so no Kubernetes outbox event is enqueued.
func (p *PostgresStore) UpdateBoardPolicy(ctx context.Context, squadID string, policy domain.BoardPolicy) (*domain.Squad, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE squads
		SET board_policy = $2, updated_at = now()
		WHERE id = $1
		RETURNING id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
	`, squadID, boardPolicyJSON(policy))
	updated, err := scanSquad(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

// boardPolicyJSON marshals a BoardPolicy for its JSONB column. An empty
// document marshals to '{}', the column's interpretation of "platform
// defaults"; a marshal failure (unreachable for this struct) degrades to
// the same empty document rather than corrupting the row.
func boardPolicyJSON(policy domain.BoardPolicy) []byte {
	raw, err := json.Marshal(policy)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

func (p *PostgresStore) DeleteSquad(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-377: lock the squad row before listing its agents. Without the
	// lock, an agent INSERT that commits after the list below but before
	// DELETE FROM squads is removed by the FK cascade with no delete_agent
	// event, and its committed upsert_agent then creates an orphaned Agent
	// CR. With FOR UPDATE, a concurrent CreateAgent (which takes a KEY
	// SHARE lock on the squad row through the FK) either committed first,
	// so the list sees it, or waits and then fails the FK check.
	row := tx.QueryRow(ctx, `
		SELECT id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
		FROM squads
		WHERE id = $1
		FOR UPDATE
	`, id)
	squad, err := scanSquad(row)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		       coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
		FROM agents
		WHERE squad_id = $1
		ORDER BY name
	`, id)
	if err != nil {
		return mapPgErr(err)
	}
	defer rows.Close()
	agents := make([]*domain.Agent, 0)
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return err
		}
		agents = append(agents, agent)
	}
	if err := rows.Err(); err != nil {
		return mapPgErr(err)
	}
	for _, agent := range agents {
		if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpDeleteAgent, agent); err != nil {
			return err
		}
	}
	if err := p.enqueueSquadOutboxTx(ctx, tx, domain.KubernetesOpDeleteSquad, squad); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM squads WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListSquads(ctx context.Context, ownerID string) ([]*domain.Squad, error) {
	var rows pgx.Rows
	var err error
	if ownerID == "" {
		rows, err = p.pool.Query(ctx, `
			SELECT id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
			FROM squads
			ORDER BY name
		`)
	} else {
		rows, err = p.pool.Query(ctx, `
			SELECT id::text, name, mission, prompt, operating_model, owner_id::text, namespace, status, created_at, updated_at, board_policy
			FROM squads
			WHERE owner_id = $1
			ORDER BY name
		`, ownerID)
	}
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	squads := make([]*domain.Squad, 0)
	for rows.Next() {
		s, err := scanSquad(rows)
		if err != nil {
			return nil, err
		}
		squads = append(squads, s)
	}
	return squads, mapPgErr(rows.Err())
}

func (p *PostgresStore) CreateAgent(ctx context.Context, a *domain.Agent) (*domain.Agent, error) {
	if err := validateAgentModelBinding(a); err != nil {
		return nil, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-156: agent names are unique per user (across all their squads).
	// The legacy per-squad DB constraint stays as a backstop; the per-owner
	// rule needs the squads join, so it is checked here in-tx.
	info, err := lookupAgentSquadInfo(ctx, tx, a.SquadID)
	if err != nil {
		return nil, err
	}
	if err := rejectAgentNameClashForOwner(ctx, tx, info.ownerID, a.Name); err != nil {
		return nil, err
	}

	row := tx.QueryRow(ctx, `
		INSERT INTO agents (squad_id, name, role, system_prompt, ai_model_id, fallback_ai_model_id, permissions, idle_timeout_sec, status, storage_enabled, storage_size, deployment_name, thinking_level, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps)
		VALUES ($1, $2, $3, $4, nullif($5, '')::uuid, nullif($6, '')::uuid, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		RETURNING id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		          coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
	`, a.SquadID, a.Name, a.Role, a.SystemPrompt, a.AIModelID, a.FallbackAIModelID, defaultJSON(a.Permissions, "[]"), a.IdleTimeoutSec, defaultAgentStatus(a.Status), a.StorageEnabled, defaultStorageSize(a.StorageSize), a.DeploymentName, a.ThinkingLevel, a.SelfApproveAllowed, a.TaskSubagentMaxTurns, defaultAgentFlavor(a.Flavor), a.ChatMaxToolSteps)
	created, err := scanAgent(row)
	if err != nil {
		return nil, err
	}
	// S-261: fix the friendly workspace PVC name at creation (immutable,
	// same pattern as deployment_name). Pre-S-261 rows keep '' and the
	// operator's legacy agent-<cr-name>-workspace fallback — live volumes
	// are never renamed. Done in-tx so the outbox payload always carries it.
	if err := stampWorkspacePVCName(ctx, tx, created, info); err != nil {
		return nil, err
	}
	// S-390 (ADR-0023): the new-agent default built-in grants
	// (platform-applied: granted_by NULL) and the system-web grant derived
	// from them, in the same transaction as the agent row. Migration 0076
	// dropped the 0071 trigger, so this is the only creation-time grant.
	defaults := domain.DefaultNewAgentBuiltinGrants()
	if err := insertBuiltinGrantsTx(ctx, tx, created.ID, defaults, ""); err != nil {
		return nil, err
	}
	if _, err := syncSystemWebGrantTx(ctx, tx, created.ID, slices.Contains(defaults, domain.BuiltinToolWebFetch)); err != nil {
		return nil, err
	}
	// S-PROMPT WP2: an agent born with a prompt records its first revision
	// in the same transaction as the row insert.
	if intent := DrainPromptRevision(ctx); intent != nil && created.SystemPrompt != "" {
		rev := buildPromptRevision(intent, created.SystemPrompt)
		rev.ScopeID = created.ID
		if err := insertPromptRevisionTx(ctx, tx, rev); err != nil {
			return nil, err
		}
	}
	if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, created); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

// agentSquadInfo carries the owning-squad fields CreateAgent needs for the
// per-owner name rule and the friendly PVC slug.
type agentSquadInfo struct {
	ownerID    string
	squadName  string
	ownerName  string
	ownerEmail string
}

// lookupAgentSquadInfo fetches the owning squad + owner identity for an
// agent's squad inside the caller's transaction.
func lookupAgentSquadInfo(ctx context.Context, tx pgx.Tx, squadID string) (agentSquadInfo, error) {
	var info agentSquadInfo
	err := tx.QueryRow(ctx, `
		SELECT s.owner_id::text, s.name, coalesce(u.name, ''), coalesce(u.email, '')
		FROM squads s LEFT JOIN users u ON u.id = s.owner_id
		WHERE s.id = $1`, squadID).Scan(&info.ownerID, &info.squadName, &info.ownerName, &info.ownerEmail)
	return info, mapPgErr(err)
}

// rejectAgentNameClashForOwner enforces the S-156 per-owner unique-name
// rule inside the caller's transaction.
func rejectAgentNameClashForOwner(ctx context.Context, tx pgx.Tx, ownerID, agentName string) error {
	var clashID string
	err := tx.QueryRow(ctx, `
		SELECT a.id::text FROM agents a
		JOIN squads s ON s.id = a.squad_id
		WHERE s.owner_id = $1 AND lower(a.name) = lower($2)
		LIMIT 1`, ownerID, agentName).Scan(&clashID)
	if err == nil {
		return ErrConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return mapPgErr(err)
	}
	return nil
}

// stampWorkspacePVCName computes and persists the immutable friendly
// workspace PVC name for a freshly created agent (S-261).
func stampWorkspacePVCName(ctx context.Context, tx pgx.Tx, created *domain.Agent, info agentSquadInfo) error {
	if created.WorkspacePVCName != "" {
		return nil
	}
	created.WorkspacePVCName = k8sname.WorkspacePVCName(
		k8sname.OwnerSlug(info.ownerName, info.ownerEmail, info.ownerID),
		info.squadName, created.Name, created.ID,
	)
	if created.WorkspacePVCName == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE agents SET workspace_pvc_name = $2 WHERE id = $1`, created.ID, created.WorkspacePVCName); err != nil {
		return mapPgErr(err)
	}
	return nil
}

func (p *PostgresStore) GetAgent(ctx context.Context, id string) (*domain.Agent, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		       coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
		FROM agents
		WHERE id = $1
	`, id)
	return scanAgent(row)
}

func (p *PostgresStore) UpdateAgent(ctx context.Context, a *domain.Agent) (*domain.Agent, error) {
	if err := validateAgentModelBinding(a); err != nil {
		return nil, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-PROMPT WP2: the agent tier's revision lands in the same
	// transaction as the agent row update.
	if intent := DrainPromptRevision(ctx); intent != nil {
		if err := p.appendPromptRevisionTx(ctx, tx, intent, `SELECT system_prompt FROM agents WHERE id = $1`, a.SystemPrompt, a.ID); err != nil {
			return nil, err
		}
	}

	row := tx.QueryRow(ctx, `
		UPDATE agents
		SET name = $2,
		    role = $3,
		    system_prompt = $4,
		    ai_model_id = nullif($8, '')::uuid,
		    fallback_ai_model_id = nullif($9, '')::uuid,
		    permissions = $5,
		    idle_timeout_sec = $6,
		    status = $7,
		    storage_enabled = $10,
		    storage_size = $11,
		    thinking_level = $12,
		    self_approve_allowed = $13,
		    task_subagent_max_turns = $14,
		    flavor = $15,
		    chat_max_tool_steps = $16,
		    updated_at = now()
		WHERE id = $1
		RETURNING id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		          coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
	`, a.ID, a.Name, a.Role, a.SystemPrompt, defaultJSON(a.Permissions, "[]"), a.IdleTimeoutSec, defaultAgentStatus(a.Status), a.AIModelID, a.FallbackAIModelID, a.StorageEnabled, defaultStorageSize(a.StorageSize), a.ThinkingLevel, a.SelfApproveAllowed, a.TaskSubagentMaxTurns, defaultAgentFlavor(a.Flavor), a.ChatMaxToolSteps)
	updated, err := scanAgent(row)
	if err != nil {
		return nil, err
	}
	if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, updated); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) DeleteAgent(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		SELECT id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		       coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
		FROM agents
		WHERE id = $1
	`, id)
	agent, err := scanAgent(row)
	if err != nil {
		return err
	}
	if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpDeleteAgent, agent); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM agents WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListAgents(ctx context.Context, squadID string) ([]*domain.Agent, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		       coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
		FROM agents
		WHERE squad_id = $1
		ORDER BY name
	`, squadID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	agents := make([]*domain.Agent, 0)
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		agents = append(agents, a)
	}
	return agents, mapPgErr(rows.Err())
}

func (p *PostgresStore) SetAgentStatus(ctx context.Context, id string, status domain.AgentStatus) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-432: lock the row and read the previous status, so an unchanged
	// status (every heartbeat) enqueues only once per re-assert interval.
	var previous string
	if err := tx.QueryRow(ctx, `SELECT status FROM agents WHERE id = $1 FOR UPDATE`, id).Scan(&previous); err != nil {
		return mapPgErr(err)
	}
	row := tx.QueryRow(ctx, `
		UPDATE agents
		SET status = $2, updated_at = now()
		WHERE id = $1
		RETURNING id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		          coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
	`, id, status)
	agent, err := scanAgent(row)
	if err != nil {
		return err
	}
	if previous == string(status) {
		recent, err := agentOutboxRecentTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if recent {
			return mapPgErr(tx.Commit(ctx))
		}
	}
	if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, agent); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) CreateAgentIdentity(ctx context.Context, i *domain.AgentIdentity) (*domain.AgentIdentity, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		INSERT INTO agent_identities (agent_id, credential_ref, credential_hash, virtual_key_ref, created_by)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text, agent_id::text, credential_ref, credential_hash, coalesce(virtual_key_ref, ''), created_by::text, created_at, rotated_at, gateway_key_token, gateway_key_status, generation
	`, i.AgentID, i.CredentialRef, i.CredentialHash, nullableText(i.VirtualKeyRef), i.CreatedBy)
	created, err := scanAgentIdentity(row)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE agents
		SET identity_id = $2, updated_at = now()
		WHERE id = $1
	`, created.AgentID, created.ID); err != nil {
		return nil, mapPgErr(err)
	}
	agent, err := getAgentTx(ctx, tx, created.AgentID)
	if err != nil {
		return nil, err
	}
	if err := p.enqueueKubernetesOutboxTx(ctx, tx, domain.KubernetesAggregateAgent, agent.ID, domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxPayload{
		Agent:    agent,
		Identity: created,
	}); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) GetAgentIdentity(ctx context.Context, agentID string) (*domain.AgentIdentity, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, agent_id::text, credential_ref, credential_hash, coalesce(virtual_key_ref, ''), created_by::text, created_at, rotated_at, gateway_key_token, gateway_key_status, generation
		FROM agent_identities
		WHERE agent_id = $1
	`, agentID)
	return scanAgentIdentity(row)
}

// identityHashLookupSQL backs AgentCredentialHashExists. S-394:
// the non-empty check repeats the predicate of the partial index from migration 0085,
// so the lookup uses it with a generic plan too.
const identityHashLookupSQL = `SELECT EXISTS (SELECT 1 FROM agent_identities WHERE credential_hash = $1 AND credential_hash <> '')`

func (p *PostgresStore) AgentCredentialHashExists(ctx context.Context, credentialHash string) (bool, error) {
	if credentialHash == "" {
		return false, nil
	}
	var exists bool
	if err := p.pool.QueryRow(ctx, identityHashLookupSQL, credentialHash).Scan(&exists); err != nil {
		return false, mapPgErr(err)
	}
	return exists, nil
}

func (p *PostgresStore) RotateAgentIdentity(ctx context.Context, agentID string, credentialRef string, credentialHash string, virtualKeyRef string) (*domain.AgentIdentity, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE agent_identities
		SET credential_ref = $2,
		    credential_hash = $3,
		    virtual_key_ref = $4,
		    gateway_key_token = '',
		    gateway_key_status = 'none',
		    rotated_at = now(),
		    generation = generation + 1
		WHERE agent_id = $1
		RETURNING id::text, agent_id::text, credential_ref, credential_hash, coalesce(virtual_key_ref, ''), created_by::text, created_at, rotated_at, gateway_key_token, gateway_key_status, generation
	`, agentID, credentialRef, credentialHash, nullableText(virtualKeyRef))
	identity, err := scanAgentIdentity(row)
	if err != nil {
		return nil, err
	}
	agent, err := getAgentTx(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	if err := p.enqueueKubernetesOutboxTx(ctx, tx, domain.KubernetesAggregateAgent, agent.ID, domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxPayload{
		Agent:    agent,
		Identity: identity,
	}); err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, identity.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return identity, nil
}

func (p *PostgresStore) SetAgentIdentityGatewayKey(ctx context.Context, agentID string, token string, status domain.GatewayKeyStatus) (*domain.AgentIdentity, error) {
	row := p.pool.QueryRow(ctx, `
		UPDATE agent_identities
		SET gateway_key_token = $2,
		    gateway_key_status = $3
		WHERE agent_id = $1
		RETURNING id::text, agent_id::text, credential_ref, credential_hash, coalesce(virtual_key_ref, ''), created_by::text, created_at, rotated_at, gateway_key_token, gateway_key_status, generation
	`, agentID, token, string(status))
	return scanAgentIdentity(row)
}

func (p *PostgresStore) ListAllAgents(ctx context.Context) ([]*domain.Agent, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, squad_id::text, name, role, system_prompt, coalesce(identity_id::text, ''),
		       coalesce(ai_model_id::text, ''), coalesce(fallback_ai_model_id::text, ''), permissions, idle_timeout_sec, thinking_level, storage_enabled, storage_size, deployment_name, workspace_pvc_name, chat_reset_at, status, created_at, updated_at, self_approve_allowed, task_subagent_max_turns, flavor, chat_max_tool_steps
		FROM agents
		ORDER BY name
	`)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	agents := make([]*domain.Agent, 0)
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		agents = append(agents, a)
	}
	return agents, mapPgErr(rows.Err())
}

func (p *PostgresStore) CreateGrant(ctx context.Context, g *domain.AccessGrant) (*domain.AccessGrant, error) {
	var created *domain.AccessGrant
	err := p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		row := tx.QueryRow(ctx, `
			INSERT INTO access_grants (squad_id, grantee_type, grantee_id, permissions, granted_by)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING id::text, squad_id::text, grantee_type, grantee_id::text, permissions, granted_by::text, created_at
		`, g.SquadID, g.GranteeType, g.GranteeID, g.Permissions, g.GrantedBy)
		var err error
		created, err = scanGrant(row)
		if err != nil {
			return "", err
		}
		return created.ID, nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (p *PostgresStore) GetGrant(ctx context.Context, id string) (*domain.AccessGrant, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, squad_id::text, grantee_type, grantee_id::text, permissions, granted_by::text, created_at
		FROM access_grants
		WHERE id = $1
	`, id)
	return scanGrant(row)
}

func (p *PostgresStore) RevokeGrant(ctx context.Context, id string) error {
	return p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		tag, err := tx.Exec(ctx, `DELETE FROM access_grants WHERE id = $1`, id)
		if err != nil {
			return "", mapPgErr(err)
		}
		if tag.RowsAffected() == 0 {
			return "", ErrNotFound
		}
		return id, nil
	})
}

func (p *PostgresStore) ListGrants(ctx context.Context, squadID string) ([]*domain.AccessGrant, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, squad_id::text, grantee_type, grantee_id::text, permissions, granted_by::text, created_at
		FROM access_grants
		WHERE squad_id = $1
		ORDER BY created_at, id
	`, squadID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	grants := make([]*domain.AccessGrant, 0)
	for rows.Next() {
		grant, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, mapPgErr(rows.Err())
}

func (p *PostgresStore) UserMayAccessSquad(ctx context.Context, userID, squadID string, action string) (bool, error) {
	var allowed bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM squads
			WHERE id = $2 AND owner_id = $1
		) OR EXISTS (
			SELECT 1
			FROM access_grants
			WHERE squad_id = $2
			  AND grantee_type = 'user'
			  AND grantee_id = $1
			  AND EXISTS (
			      SELECT 1
			      FROM regexp_split_to_table(permissions, '\s*,\s*') AS perm
			      WHERE lower(perm) IN ('*', 'admin', lower($3))
			         OR (lower($3) = 'ping' AND lower(perm) = 'talk')
			  )
		)
	`, userID, squadID, action).Scan(&allowed)
	return allowed, mapPgErr(err)
}

func (p *PostgresStore) AgentMayMessageSquad(ctx context.Context, agentID, squadID string, action string) (bool, error) {
	var allowed bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM access_grants
			WHERE squad_id = $2
			  AND grantee_type = 'agent'
			  AND grantee_id = $1
			  AND EXISTS (
			      SELECT 1
			      FROM regexp_split_to_table(permissions, '\s*,\s*') AS perm
			      WHERE lower(perm) IN ('*', 'admin', lower($3))
			         OR (lower($3) = 'ping' AND lower(perm) = 'talk')
			  )
		)
	`, agentID, squadID, action).Scan(&allowed)
	return allowed, mapPgErr(err)
}

func (p *PostgresStore) CreateAIProvider(ctx context.Context, provider *domain.AIProvider) (*domain.AIProvider, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	txRow := tx.QueryRow(ctx, `
		INSERT INTO providers (name, kind, base_url, api_key_ref, status, registered_by, api_key_mask)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id::text, name, kind, base_url, api_key_ref, status, registered_by::text, created_at, api_key_mask
	`, provider.Name, provider.Kind, provider.BaseURL, provider.APIKeyRef, defaultResourceStatus(provider.Status), provider.RegisteredBy, provider.APIKeyMask)
	created, err := scanAIProvider(txRow)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) GetAIProvider(ctx context.Context, id string) (*domain.AIProvider, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, name, kind, base_url, api_key_ref, status, registered_by::text, created_at, api_key_mask
		FROM providers
		WHERE id = $1
	`, id)
	return scanAIProvider(row)
}

func (p *PostgresStore) UpdateAIProvider(ctx context.Context, provider *domain.AIProvider) (*domain.AIProvider, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	txRow := tx.QueryRow(ctx, `
		UPDATE providers
		SET name = $2,
		    kind = $3,
		    base_url = $4,
		    api_key_ref = $5,
		    status = $6,
		    api_key_mask = $7
		WHERE id = $1
		RETURNING id::text, name, kind, base_url, api_key_ref, status, registered_by::text, created_at, api_key_mask
	`, provider.ID, provider.Name, provider.Kind, provider.BaseURL, provider.APIKeyRef, defaultResourceStatus(provider.Status), provider.APIKeyMask)
	created, err := scanAIProvider(txRow)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) DeprecateAIProvider(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE providers
		SET status = $2
		WHERE id = $1
	`, id, domain.ResourceDeprecated)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// DeleteAIProvider hard-deletes the provider and revokes every grant that
// references it in the same transaction (S-103). It is RESTRICTed while
// any ai_models still reference the provider's credential (ADR-0010 D2).
func (p *PostgresStore) DeleteAIProvider(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var refCount int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM ai_models WHERE provider_id = $1`, id).Scan(&refCount); err != nil {
		return mapPgErr(err)
	}
	if refCount > 0 {
		return fmt.Errorf("%w: provider still has %d registered AI model(s)", ErrConflict, refCount)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM agent_permissions WHERE resource_type = $1 AND resource_id = $2`,
		domain.ResAIProvider, id,
	); err != nil {
		return mapPgErr(err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM providers WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListAIProviders(ctx context.Context) ([]*domain.AIProvider, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, name, kind, base_url, api_key_ref, status, registered_by::text, created_at, api_key_mask
		FROM providers
		ORDER BY name
	`)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	providers := make([]*domain.AIProvider, 0)
	for rows.Next() {
		provider, err := scanAIProvider(rows)
		if err != nil {
			return nil, err
		}
		providers = append(providers, provider)
	}
	return providers, mapPgErr(rows.Err())
}

// aiModelColumns is the shared SELECT list for ai_models rows.
const aiModelColumns = `
	id::text, provider_id::text, display_name, model_name, context_window, supports_tools,
	supports_vision, pricing, long_context_threshold_tokens, status, registered_by, created_at, updated_at,
	gateway_key_fingerprint, thinking_levels, default_thinking_level, gateway_deployment_id`

// CreateAIModel registers a model under an existing provider credential.
// The (provider_id, model_name) pair is unique (UNIQUE violation →
// ErrConflict); an unknown provider → ErrNotFound.
func (p *PostgresStore) CreateAIModel(ctx context.Context, model *domain.AIModel) (*domain.AIModel, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM providers WHERE id = $1`, model.ProviderID).Scan(&one); err != nil {
		return nil, mapPgErr(err)
	}
	txRow := tx.QueryRow(ctx, `
		INSERT INTO ai_models (provider_id, display_name, model_name, context_window, supports_tools,
		                     supports_vision, pricing, long_context_threshold_tokens, status, registered_by,
		                     gateway_key_fingerprint, thinking_levels, default_thinking_level, gateway_deployment_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING `+aiModelColumns,
		model.ProviderID, model.DisplayName, model.ModelName, model.ContextWindow, model.SupportsTools,
		model.SupportsVision, defaultJSON(model.Pricing, "{}"), model.LongContextThresholdTokens, defaultResourceStatus(model.Status), model.RegisteredBy,
		model.GatewayKeyFingerprint, stringArrayOrEmpty(model.ThinkingLevels), model.DefaultThinkingLevel, model.GatewayDeploymentID)
	created, err := scanAIModel(txRow)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) GetAIModel(ctx context.Context, id string) (*domain.AIModel, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT `+aiModelColumns+`
		FROM ai_models
		WHERE id = $1
	`, id)
	return scanAIModel(row)
}

// ListAIModels returns models filtered by status; status "" = all.
func (p *PostgresStore) ListAIModels(ctx context.Context, status domain.ResourceStatus) ([]*domain.AIModel, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT `+aiModelColumns+`
		FROM ai_models
		WHERE $1 = '' OR status = $1
		ORDER BY display_name
	`, string(status))
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	models := make([]*domain.AIModel, 0)
	for rows.Next() {
		model, err := scanAIModel(rows)
		if err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, mapPgErr(rows.Err())
}

func (p *PostgresStore) UpdateAIModel(ctx context.Context, model *domain.AIModel) (*domain.AIModel, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM providers WHERE id = $1`, model.ProviderID).Scan(&one); err != nil {
		return nil, mapPgErr(err)
	}
	var oldName string
	if err := tx.QueryRow(ctx, `SELECT model_name FROM ai_models WHERE id = $1 FOR UPDATE`, model.ID).Scan(&oldName); err != nil {
		return nil, mapPgErr(err)
	}
	txRow := tx.QueryRow(ctx, `
		UPDATE ai_models
		SET provider_id = $2,
		    display_name = $3,
		    model_name = $4,
		    context_window = $5,
		    supports_tools = $6,
		    supports_vision = $7,
		    pricing = $8,
		    long_context_threshold_tokens = $9,
		    status = $10,
		    gateway_key_fingerprint = $11,
		    thinking_levels = $12,
		    default_thinking_level = $13,
		    gateway_deployment_id = $14,
		    updated_at = now()
		WHERE id = $1
		RETURNING `+aiModelColumns,
		model.ID, model.ProviderID, model.DisplayName, model.ModelName, model.ContextWindow, model.SupportsTools,
		model.SupportsVision, defaultJSON(model.Pricing, "{}"), model.LongContextThresholdTokens, defaultResourceStatus(model.Status),
		model.GatewayKeyFingerprint, stringArrayOrEmpty(model.ThinkingLevels), model.DefaultThinkingLevel, model.GatewayDeploymentID)
	updated, err := scanAIModel(txRow)
	if err != nil {
		return nil, err
	}
	if updated.ModelName != oldName {
		if err := p.republishModelBoundAgentsTx(ctx, tx, updated.ID); err != nil {
			return nil, err
		}
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

// republishModelBoundAgentsTx (S-458) queues an Agent CR upsert for every
// agent bound to the model in either slot. The CR carries the model's
// name (defaultModel), resolved when the upsert is applied, so after a
// rename the runtime asks the gateway for the new name rather than one it
// no longer routes.
func (p *PostgresStore) republishModelBoundAgentsTx(ctx context.Context, tx pgx.Tx, modelID string) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM agents WHERE ai_model_id = $1 OR fallback_ai_model_id = $1`, modelID)
	if err != nil {
		return mapPgErr(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return mapPgErr(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return mapPgErr(err)
	}
	for _, id := range ids {
		agent, err := getAgentTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, agent); err != nil {
			return err
		}
	}
	return nil
}

// SetAIModelGatewayDeployment persists the gateway deployment id (S-437)
// and the fingerprint of what was last written into it (S-303, S-430).
// Targeted update so reconcile and the provider sync can re-stamp
// without the full UpdateAIModel semantics (provider re-check, audit
// writes).
func (p *PostgresStore) SetAIModelGatewayDeployment(ctx context.Context, id, deploymentID, fingerprint string) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE ai_models
		SET gateway_deployment_id = $2, gateway_key_fingerprint = $3, updated_at = now()
		WHERE id = $1
	`, id, deploymentID, fingerprint)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) DeprecateAIModel(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE ai_models
		SET status = $2, updated_at = now()
		WHERE id = $1
	`, id, domain.ResourceDeprecated)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// DeleteAIModel hard-deletes the model and cascades its user grants. It is
// RESTRICTed while any agent is bound to the model (primary or fallback),
// mirroring the FK default (NO ACTION) with a detectable ErrConflict.
func (p *PostgresStore) DeleteAIModel(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var bound int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM agents WHERE ai_model_id = $1 OR fallback_ai_model_id = $1
	`, id).Scan(&bound); err != nil {
		return mapPgErr(err)
	}
	if bound > 0 {
		return fmt.Errorf("%w: %d agent(s) still bound to this AI model", ErrConflict, bound)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_model_grants WHERE ai_model_id = $1`, id); err != nil {
		return mapPgErr(err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM ai_models WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// GrantModelToUser grants a user the right to bind a model. Missing user or
// model → ErrNotFound; duplicate (user, model) pair → ErrConflict.
func (p *PostgresStore) GrantModelToUser(ctx context.Context, g *domain.UserModelGrant) (*domain.UserModelGrant, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1`, g.GranteeUserID).Scan(&one); err != nil {
		return nil, mapPgErr(err)
	}
	if err := tx.QueryRow(ctx, `SELECT 1 FROM ai_models WHERE id = $1`, g.AIModelID).Scan(&one); err != nil {
		return nil, mapPgErr(err)
	}
	txRow := tx.QueryRow(ctx, `
		INSERT INTO user_model_grants (grantee_user_id, ai_model_id, granted_by)
		VALUES ($1, $2, $3)
		RETURNING id::text, grantee_user_id::text, ai_model_id::text, granted_by::text, created_at
	`, g.GranteeUserID, g.AIModelID, g.GrantedBy)
	created, err := scanUserModelGrant(txRow)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) RevokeModelFromUser(ctx context.Context, userID string, aiModelID string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		DELETE FROM user_model_grants WHERE grantee_user_id = $1 AND ai_model_id = $2
	`, userID, aiModelID)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, aiModelID); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListUserModelGrants(ctx context.Context, userID string) ([]*domain.UserModelGrant, error) {
	return p.queryUserModelGrants(ctx, `grantee_user_id = $1`, userID)
}

func (p *PostgresStore) ListUsersGrantedModel(ctx context.Context, aiModelID string) ([]*domain.UserModelGrant, error) {
	return p.queryUserModelGrants(ctx, `ai_model_id = $1`, aiModelID)
}

func (p *PostgresStore) queryUserModelGrants(ctx context.Context, where string, arg string) ([]*domain.UserModelGrant, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, grantee_user_id::text, ai_model_id::text, granted_by::text, created_at
		FROM user_model_grants
		WHERE `+where+`
		ORDER BY created_at, id
	`, arg)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	grants := make([]*domain.UserModelGrant, 0)
	for rows.Next() {
		grant, err := scanUserModelGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, mapPgErr(rows.Err())
}

func (p *PostgresStore) CreateResource(ctx context.Context, resource *domain.RegistryResource) (*domain.RegistryResource, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	txRow := tx.QueryRow(ctx, `
		INSERT INTO registry_resources (
			type, name, description, endpoint, auth_ref, manifest, status, registered_by,
			endpoint_config, policy_ceiling, risk_tier, egress_class, owner_user_id,
			tools_snapshot, tools_hash, tools_enumerated_at,
			mcp_drift_pending, mcp_drift_checked_at,
			metered, price_per_call, currency
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		RETURNING `+resourceColumns+`
	`, domain.CanonicalResourceType(resource.Type), resource.Name, resource.Description, resource.Endpoint, resource.AuthRef, defaultJSON(resource.Manifest, "{}"), defaultResourceStatus(resource.Status), resource.RegisteredBy,
		defaultJSON(resource.EndpointConfig, "{}"), defaultJSON(resource.PolicyCeiling, "{}"), defaultRiskTier(resource.RiskTier), defaultEgressClass(resource.EgressClass), nullableText(resource.OwnerUserID),
		nullableJSON(resource.ToolsSnapshot), resource.ToolsHash, nullableTime(resource.ToolsEnumeratedAt),
		nullableJSON(resource.MCPDriftPending), nullableTime(resource.MCPDriftCheckedAt),
		resource.Metered, nullableFloat(resource.PricePerCall), defaultCurrency(resource.Currency))
	created, err := scanResource(txRow)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) GetResource(ctx context.Context, typ domain.ResourceType, id string) (*domain.RegistryResource, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT `+resourceColumns+`
		FROM registry_resources
		WHERE type = $1 AND id = $2
	`, domain.CanonicalResourceType(typ), id)
	return scanResource(row)
}

func (p *PostgresStore) GetResourceByID(ctx context.Context, id string) (*domain.RegistryResource, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT `+resourceColumns+`
		FROM registry_resources
		WHERE id = $1
	`, id)
	return scanResource(row)
}

func (p *PostgresStore) UpdateResource(ctx context.Context, resource *domain.RegistryResource) (*domain.RegistryResource, error) {
	return p.updateResource(ctx, resource, false)
}

// UpdateResourceCheckingGrants is UpdateResource for a change to the
// policy ceiling or the endpoint config: under the row lock it checks
// every grant on the resource against the new values and refuses with
// *CeilingConflictsError when any exceeds them (S-389).
func (p *PostgresStore) UpdateResourceCheckingGrants(ctx context.Context, resource *domain.RegistryResource) (*domain.RegistryResource, error) {
	return p.updateResource(ctx, resource, true)
}

func (p *PostgresStore) updateResource(ctx context.Context, resource *domain.RegistryResource, checkGrants bool) (*domain.RegistryResource, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-375: read the CR-relevant fields before the update so only a real
	// change re-syncs the grantees (the hourly MCP drift scan rewrites
	// every mcp row without changing them).
	var before domain.RegistryResource
	err = tx.QueryRow(ctx, `
		SELECT status, auth_ref, manifest, endpoint_config
		FROM registry_resources
		WHERE type = $1 AND id = $2
		FOR UPDATE
	`, domain.CanonicalResourceType(resource.Type), resource.ID).Scan(&before.Status, &before.AuthRef, &before.Manifest, &before.EndpointConfig)
	if err != nil {
		return nil, mapPgErr(err)
	}
	if checkGrants {
		if err := checkResourceGrantsTx(ctx, tx, resource); err != nil {
			return nil, err
		}
	}

	txRow := tx.QueryRow(ctx, `
		UPDATE registry_resources
		SET name = $3,
		    description = $4,
		    endpoint = $5,
		    auth_ref = $6,
		    manifest = $7,
		    status = $8,
		    endpoint_config = $9,
		    policy_ceiling = $10,
		    risk_tier = $11,
		    egress_class = $12,
		    owner_user_id = $13,
		    tools_snapshot = $14,
		    tools_hash = $15,
		    tools_enumerated_at = $16,
		    mcp_drift_pending = $17,
		    mcp_drift_checked_at = $18,
		    metered = $19,
		    price_per_call = $20,
		    currency = $21
		WHERE type = $1 AND id = $2
		RETURNING `+resourceColumns+`
	`, domain.CanonicalResourceType(resource.Type), resource.ID, resource.Name, resource.Description, resource.Endpoint, resource.AuthRef, defaultJSON(resource.Manifest, "{}"), defaultResourceStatus(resource.Status),
		defaultJSON(resource.EndpointConfig, "{}"), defaultJSON(resource.PolicyCeiling, "{}"), defaultRiskTier(resource.RiskTier), defaultEgressClass(resource.EgressClass), nullableText(resource.OwnerUserID),
		nullableJSON(resource.ToolsSnapshot), resource.ToolsHash, nullableTime(resource.ToolsEnumeratedAt),
		nullableJSON(resource.MCPDriftPending), nullableTime(resource.MCPDriftCheckedAt),
		resource.Metered, nullableFloat(resource.PricePerCall), defaultCurrency(resource.Currency))
	created, err := scanResource(txRow)
	if err != nil {
		return nil, err
	}
	if agentCRFieldsChanged(&before, created) {
		if err := p.enqueueUpsertsForResourceGrantsTx(ctx, tx, created.Type, created.ID); err != nil {
			return nil, err
		}
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

// enqueueUpsertsForResourceGrantsTx re-syncs the Agent CR of every agent
// granted the resource: grant-derived CR fields (workspaceSecrets, the
// per-agent browser) depend on the resource's status and config, not only
// on the grant row (S-375).
func (p *PostgresStore) enqueueUpsertsForResourceGrantsTx(ctx context.Context, tx pgx.Tx, typ domain.ResourceType, id string) error {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT agent_id::text
		FROM agent_permissions
		WHERE resource_type = $1 AND resource_id = $2
		ORDER BY 1
	`, domain.CanonicalResourceType(typ), id)
	if err != nil {
		return mapPgErr(err)
	}
	var agentIDs []string
	for rows.Next() {
		var agentID string
		if err := rows.Scan(&agentID); err != nil {
			rows.Close()
			return mapPgErr(err)
		}
		agentIDs = append(agentIDs, agentID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return mapPgErr(err)
	}
	for _, agentID := range agentIDs {
		if err := p.enqueueAgentUpsertByIDTx(ctx, tx, agentID); err != nil {
			return err
		}
	}
	return nil
}

// enqueueAgentUpsertByIDTx enqueues upsert_agent for one agent, skipping an
// agent that no longer exists.
func (p *PostgresStore) enqueueAgentUpsertByIDTx(ctx context.Context, tx pgx.Tx, agentID string) error {
	agent, err := getAgentTx(ctx, tx, agentID)
	if err != nil {
		if errors.Is(mapPgErr(err), ErrNotFound) {
			return nil
		}
		return mapPgErr(err)
	}
	return p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, agent)
}

func (p *PostgresStore) DeprecateResource(ctx context.Context, typ domain.ResourceType, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE registry_resources
		SET status = $3
		WHERE type = $1 AND id = $2
	`, typ, id, domain.ResourceDeprecated)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.enqueueUpsertsForResourceGrantsTx(ctx, tx, typ, id); err != nil {
		return err
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// DeleteResource hard-deletes a registry resource and revokes every agent
// grant that references it in the same transaction (S-103).
func (p *PostgresStore) DeleteResource(ctx context.Context, typ domain.ResourceType, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// Re-sync the affected agents' CRs. The outbox payload's grant-derived
	// fields are computed when the worker runs, after this transaction, so
	// they see the grants gone.
	if err := p.enqueueUpsertsForResourceGrantsTx(ctx, tx, typ, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM agent_permissions WHERE resource_type = $1 AND resource_id = $2`,
		domain.CanonicalResourceType(typ), id,
	); err != nil {
		return mapPgErr(err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM registry_resources WHERE type = $1 AND id = $2`, domain.CanonicalResourceType(typ), id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListResources(ctx context.Context, typ domain.ResourceType) ([]*domain.RegistryResource, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT `+resourceColumns+`
		FROM registry_resources
		WHERE type = $1
		ORDER BY name
	`, domain.CanonicalResourceType(typ))
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	resources := make([]*domain.RegistryResource, 0)
	for rows.Next() {
		resource, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		resources = append(resources, resource)
	}
	return resources, mapPgErr(rows.Err())
}

// GrantAgentPermission adds one grant (grant-request approval) and re-syncs
// the agent's CR, like SetAgentPermissions, so grant-derived CR fields
// (workspaceSecrets, the per-agent browser) follow (S-375).
func (p *PostgresStore) GrantAgentPermission(ctx context.Context, perm *domain.AgentPermission) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)
	if err := checkGrantCeilingsTx(ctx, tx, []domain.AgentPermission{*perm}); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING
	`, perm.AgentID, domain.CanonicalResourceType(perm.ResourceType), perm.ResourceID, perm.GrantedBy, defaultJSON(perm.Constraints, "{}"))
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() > 0 {
		if err := p.enqueueAgentUpsertByIDTx(ctx, tx, perm.AgentID); err != nil {
			return err
		}
	}
	return mapPgErr(tx.Commit(ctx))
}

// RevokeAgentPermission removes one grant and re-syncs the agent's CR.
func (p *PostgresStore) RevokeAgentPermission(ctx context.Context, agentID string, typ domain.ResourceType, resourceID string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		DELETE FROM agent_permissions
		WHERE agent_id = $1 AND resource_type = $2 AND resource_id = $3
	`, agentID, domain.CanonicalResourceType(typ), resourceID)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() > 0 {
		if err := p.enqueueAgentUpsertByIDTx(ctx, tx, agentID); err != nil {
			return err
		}
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListAgentPermissions(ctx context.Context, agentID string) ([]*domain.AgentPermission, error) {
	return listAgentPermissionsQ(ctx, p.pool, agentID)
}

// listAgentPermissionsQ is ListAgentPermissions on a pool or a transaction.
func listAgentPermissionsQ(ctx context.Context, q pgQuerier, agentID string) ([]*domain.AgentPermission, error) {
	rows, err := q.Query(ctx, `
		SELECT `+agentPermissionColumns+`
		FROM agent_permissions
		WHERE agent_id = $1
		ORDER BY resource_type, resource_id
	`, agentID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	perms := make([]*domain.AgentPermission, 0)
	for rows.Next() {
		perm, err := scanAgentPermission(rows)
		if err != nil {
			return nil, err
		}
		perms = append(perms, perm)
	}
	return perms, mapPgErr(rows.Err())
}

// ListPermissionsByResource returns every agent grant pointing at one
// resource — the usage check behind delete warnings (S-103).
func (p *PostgresStore) ListPermissionsByResource(ctx context.Context, typ domain.ResourceType, resourceID string) ([]*domain.AgentPermission, error) {
	return listPermissionsByResource(ctx, p.pool, typ, resourceID)
}

func listPermissionsByResource(ctx context.Context, q pgQuerier, typ domain.ResourceType, resourceID string) ([]*domain.AgentPermission, error) {
	rows, err := q.Query(ctx, `
		SELECT `+agentPermissionColumns+`
		FROM agent_permissions
		WHERE resource_type = $1 AND resource_id = $2
		ORDER BY agent_id
	`, domain.CanonicalResourceType(typ), resourceID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	perms := make([]*domain.AgentPermission, 0)
	for rows.Next() {
		perm, err := scanAgentPermission(rows)
		if err != nil {
			return nil, err
		}
		perms = append(perms, perm)
	}
	return perms, mapPgErr(rows.Err())
}

func (p *PostgresStore) SetAgentPermissions(ctx context.Context, agentID string, perms []domain.AgentPermission) error {
	return p.SetAgentPermissionsIfMatch(ctx, agentID, perms, nil)
}

func (p *PostgresStore) SetAgentPermissionsIfMatch(ctx context.Context, agentID string, perms []domain.AgentPermission, ifMatch func(etag string) bool) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// S-390: same agent row lock as SetAgentBuiltinGrants, so the
	// system-web derivation below sees a stable web_fetch grant.
	if err := lockAgentTx(ctx, tx, agentID); err != nil {
		return err
	}
	agent, err := getAgentTx(ctx, tx, agentID)
	if err != nil {
		return mapPgErr(err)
	}
	// S-385: the version check runs under the agent row lock, so no other
	// grant writer can land between it and the replace.
	if ifMatch != nil {
		stored, err := listAgentPermissionsQ(ctx, tx, agentID)
		if err != nil {
			return err
		}
		if !ifMatch(domain.AgentPermissionsETag(stored)) {
			return ErrPreconditionFailed
		}
	}
	// S-389: re-check every constrained grant against its resource's
	// ceiling under FOR SHARE, so a ceiling update cannot land between.
	if err := checkGrantCeilingsTx(ctx, tx, perms); err != nil {
		return err
	}
	oldWebConstraints, oldWebPresent, err := storedSystemWebTx(ctx, tx, agentID)
	if err != nil {
		return err
	}
	if err := replaceAgentPermissionsTx(ctx, tx, agentID, perms); err != nil {
		return err
	}
	if err := reconcileSystemWebTx(ctx, tx, agentID, perms, oldWebConstraints, oldWebPresent); err != nil {
		return err
	}
	// Grant changes (especially project_workspace) must re-sync the Agent CR so
	// workspaceSecrets reflect the live grant set (ADR-0009).
	if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, agent); err != nil {
		return err
	}
	if err := p.writePendingAuditsTx(ctx, tx, agentID); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// replaceAgentPermissionsTx swaps the agent's grant rows for perms.
func replaceAgentPermissionsTx(ctx context.Context, tx pgx.Tx, agentID string, perms []domain.AgentPermission) error {
	if _, err := tx.Exec(ctx, `DELETE FROM agent_permissions WHERE agent_id = $1`, agentID); err != nil {
		return mapPgErr(err)
	}
	for _, perm := range perms {
		if _, err := tx.Exec(ctx, `
			INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING
		`, agentID, domain.CanonicalResourceType(perm.ResourceType), perm.ResourceID, perm.GrantedBy, defaultJSON(perm.Constraints, "{}")); err != nil {
			return mapPgErr(err)
		}
	}
	return nil
}

// reconcileSystemWebTx keeps system-web and web_fetch in step after a
// grant replace. S-390 (ADR-0023 D6): an explicit add or drop of system-web
// carries web_fetch with it (the request's constraints win over any parked
// ones); otherwise system-web is re-derived from web_fetch.
func reconcileSystemWebTx(ctx context.Context, tx pgx.Tx, agentID string, perms []domain.AgentPermission, oldWebConstraints []byte, oldWebPresent bool) error {
	req, requested := SystemWebRequested(perms)
	if requested == oldWebPresent {
		holdsWebFetch, err := holdsBuiltinGrantTx(ctx, tx, agentID, domain.BuiltinToolWebFetch)
		if err != nil {
			return err
		}
		_, err = syncSystemWebGrantTx(ctx, tx, agentID, holdsWebFetch)
		return err
	}
	if err := setWebFetchGrantTx(ctx, tx, agentID, requested, grantedByOf(req)); err != nil {
		return err
	}
	if requested {
		return clearParkedSystemWebTx(ctx, tx, agentID)
	}
	return parkSystemWebConstraintsTx(ctx, tx, agentID, oldWebConstraints)
}

func (p *PostgresStore) AgentHasPermission(ctx context.Context, agentID string, typ domain.ResourceType, resourceID string) (bool, error) {
	var allowed bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM agent_permissions
			WHERE agent_id = $1 AND resource_type = $2 AND resource_id = $3
		)
	`, agentID, typ, resourceID).Scan(&allowed)
	return allowed, mapPgErr(err)
}

func (p *PostgresStore) RecordMetering(ctx context.Context, event *domain.MeteringEvent) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO metering (
			agent_id, squad_id, task_id, provider_id, model, input_tokens, output_tokens,
			cost, currency, timestamp, model_used,
			rate_input_per_1m, rate_cached_input_per_1m, rate_cache_write_per_1m,
			rate_output_per_1m, rate_snapshot, resource_id, resource_type
		)
		VALUES ($1, $2, nullif($3, '')::uuid, nullif($4, '')::uuid, $5, $6, $7, $8, $9, coalesce(nullif($10, ''), now()::text)::timestamptz, $11, $12, $13, $14, $15, $16, nullif($17, '')::uuid, $18)
	`, event.AgentID, event.SquadID, event.TaskID, event.ProviderID, event.Model, event.InputTokens, event.OutputTokens, event.Cost, defaultCurrency(event.Currency), nullableTimeText(event.Timestamp), event.ModelUsed,
		rateValue(event.RateInputPer1M), rateValue(event.RateCachedInputPer1M), rateValue(event.RateCacheWritePer1M), rateValue(event.RateOutputPer1M), event.RateSnapshot,
		event.ResourceID, event.ResourceType)
	return mapPgErr(err)
}

// rateValue maps a nil rate pointer to a SQL NULL (no snapshot) without
// importing database/sql into the call sites.
func rateValue(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// SumMetering aggregates metering events. A non-zero `since` restricts
// the sum to events at/after that instant (S-169: month-to-date spend);
// the zero value aggregates over all time.
func (p *PostgresStore) SumMetering(ctx context.Context, squadID, agentID string, since time.Time) (*domain.MeteringEvent, error) {
	var sinceArg any
	if !since.IsZero() {
		sinceArg = since.UTC()
	}
	row := p.pool.QueryRow(ctx, `
		SELECT coalesce(sum(input_tokens), 0)::integer,
		       coalesce(sum(output_tokens), 0)::integer,
		       coalesce(sum(cost), 0)::double precision,
		       coalesce(max(currency), 'USD'),
		       max(timestamp)
		FROM metering
		WHERE ($1 = '' OR squad_id = nullif($1, '')::uuid)
		  AND ($2 = '' OR agent_id = nullif($2, '')::uuid)
		  AND ($3::timestamptz IS NULL OR timestamp >= $3::timestamptz)
	`, squadID, agentID, sinceArg)

	var out domain.MeteringEvent
	var timestamp sql.NullTime
	if err := row.Scan(&out.InputTokens, &out.OutputTokens, &out.Cost, &out.Currency, &timestamp); err != nil {
		return nil, mapPgErr(err)
	}
	out.SquadID = squadID
	out.AgentID = agentID
	if timestamp.Valid {
		out.Timestamp = timestamp.Time
	}
	return &out, nil
}

// SumMeteringDaily buckets metering per UTC day per
// (squad, agent, provider, model) for the S-190 dashboard histograms.
// squadIDs is an explicit allowlist; empty means all squads (see
// MeteringStore). Names come from LEFT JOINs so deleted rows degrade to
// empty labels rather than dropping history.
//
// S-230: the provider id is RESOLVED per row — the reported
// metering.provider_id wins when present, otherwise the provider of the
// registered AI model whose model_name matches the metered model. The
// gateway does not always stamp provider_id on its callback, so without
// this registry join every provider rollup on the dashboard came back
// empty ("no usage"). The lookup is a scalar subquery so a model_name
// registered under two providers can never multiply rows.
//
// S-238: the registry lookup keys on the SERVED model — model_used,
// falling back to the requested model — not the requested model alone.
// The gateway restamps model_used with the deployment that actually
// served the turn (ADR-0010 Risk 3), so joining on m.model alone made
// every fallback-served or alias-requested row miss the registry and
// roll up under "unknown provider". This mirrors the ingest rule
// (httpapi.ingestGatewayMetering) and migration 0044 exactly.
func (p *PostgresStore) SumMeteringDaily(ctx context.Context, since time.Time, squadIDs []string) ([]domain.MeteringDailyRow, error) {
	var sinceArg any
	if !since.IsZero() {
		sinceArg = since.UTC()
	}
	// Text array literal cast to uuid[]; empty list → '{}' → no filter.
	squadArg := "{" + strings.Join(squadIDs, ",") + "}"

	rows, err := p.pool.Query(ctx, `
		WITH resolved AS (
			SELECT m.timestamp, m.squad_id, m.agent_id, m.model,
			       m.input_tokens, m.output_tokens, m.cost, m.currency,
			       coalesce(
			         nullif(m.provider_id::text, '')::uuid,
			         (SELECT am.provider_id
			          FROM ai_models am
			          WHERE am.model_name = coalesce(nullif(m.model_used, ''), m.model)
			          ORDER BY am.provider_id
			          LIMIT 1)
			       ) AS provider_id
			FROM metering m
		)
		SELECT to_char(r.timestamp AT TIME ZONE 'UTC', 'YYYY-MM-DD'),
		       r.squad_id::text, coalesce(s.name, ''),
		       r.agent_id::text, coalesce(a.name, ''),
		       coalesce(r.provider_id::text, ''), coalesce(p.name, ''),
		       r.model,
		       sum(r.input_tokens)::integer,
		       sum(r.output_tokens)::integer,
		       coalesce(sum(r.cost), 0)::double precision,
		       coalesce(max(r.currency), 'USD')
		FROM resolved r
		LEFT JOIN squads s ON s.id = r.squad_id
		LEFT JOIN agents a ON a.id = r.agent_id
		LEFT JOIN providers p ON p.id = r.provider_id
		WHERE ($1::timestamptz IS NULL OR r.timestamp >= $1::timestamptz)
		  AND (cardinality($2::uuid[]) = 0 OR r.squad_id = ANY($2::uuid[]))
		GROUP BY 1, 2, 3, 4, 5, 6, 7, 8
		ORDER BY 1, 3, 5, 7, 8
	`, sinceArg, squadArg)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	out := []domain.MeteringDailyRow{}
	for rows.Next() {
		var row domain.MeteringDailyRow
		if err := rows.Scan(&row.Day, &row.SquadID, &row.SquadName, &row.AgentID, &row.AgentName,
			&row.ProviderID, &row.ProviderName, &row.Model,
			&row.InputTokens, &row.OutputTokens, &row.Cost, &row.Currency); err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// SumMeteringByResource aggregates per-resource usage for the S-269
// per-resource metering API. Only events carrying a resource_id count;
// resourceID / resourceType are optional filters (empty = no filter).
// Names and the metered flag come from a LEFT JOIN on the registry so
// deleted resources degrade to empty labels rather than dropping
// history (same pattern as SumMeteringDaily). Cost is summed from the
// event-time billed values — non-metered resources sum to an explicit
// zero, not missing data. Read-time rollup over the retained raw events
// (S-203 retention alignment: no separate rollup table).
// SumMeteringByResourceAgent groups resource-attributed metering by
// resource and calling agent (S-400). Names come from LEFT JOINs so a
// deleted agent or squad keeps its history with an empty label.
func (p *PostgresStore) SumMeteringByResourceAgent(ctx context.Context, since, until time.Time) ([]domain.ResourceAgentUsage, error) {
	sinceArg, untilArg := optionalTimeArg(since), optionalTimeArg(until)
	rows, err := p.pool.Query(ctx, `
		SELECT m.resource_id::text,
		       coalesce(m.agent_id::text, ''), coalesce(a.name, ''),
		       coalesce(m.squad_id::text, ''), coalesce(s.name, ''),
		       count(*)::bigint,
		       coalesce(sum(m.cost), 0)::double precision
		FROM metering m
		LEFT JOIN agents a ON a.id = m.agent_id
		LEFT JOIN squads s ON s.id = m.squad_id
		WHERE m.resource_id IS NOT NULL
		  AND ($1::timestamptz IS NULL OR m.timestamp >= $1::timestamptz)
		  AND ($2::timestamptz IS NULL OR m.timestamp < $2::timestamptz)
		GROUP BY 1, 2, 3, 4, 5
		ORDER BY 6 DESC, 1, 2
	`, sinceArg, untilArg)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	out := []domain.ResourceAgentUsage{}
	for rows.Next() {
		var row domain.ResourceAgentUsage
		if err := rows.Scan(&row.ResourceID, &row.AgentID, &row.AgentName, &row.SquadID, &row.SquadName,
			&row.Calls, &row.Cost); err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// optionalTimeArg is a nullable timestamptz argument: NULL for the zero
// time (an open bound), else the time in UTC.
func optionalTimeArg(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func (p *PostgresStore) SumMeteringByResource(ctx context.Context, since, until time.Time, resourceID, resourceType string) ([]domain.ResourceMeteringRow, error) {
	sinceArg, untilArg := optionalTimeArg(since), optionalTimeArg(until)
	var resourceArg any
	if strings.TrimSpace(resourceID) != "" {
		resourceArg = strings.TrimSpace(resourceID)
	}
	// Canonicalise the filter type so callers can pass legacy 'api' and
	// still match 'rest' rows (mirrors read-path canonicalisation).
	typeFilter := strings.TrimSpace(resourceType)
	if typeFilter != "" {
		typeFilter = string(domain.CanonicalResourceType(domain.ResourceType(typeFilter)))
	}

	rows, err := p.pool.Query(ctx, `
		SELECT m.resource_id::text,
		       coalesce(nullif(m.resource_type, ''), coalesce(rr.type, '')),
		       coalesce(rr.name, ''),
		       coalesce(rr.metered, false),
		       count(*)::bigint,
		       coalesce(sum(m.cost), 0)::double precision,
		       coalesce(max(m.currency), 'USD'),
		       max(m.timestamp)
		FROM metering m
		LEFT JOIN registry_resources rr ON rr.id = m.resource_id
		WHERE m.resource_id IS NOT NULL
		  AND ($1::timestamptz IS NULL OR m.timestamp >= $1::timestamptz)
		  AND ($2::uuid IS NULL OR m.resource_id = $2::uuid)
		  AND ($3::text = '' OR coalesce(nullif(m.resource_type, ''), coalesce(rr.type, '')) = $3::text)
		  AND ($4::timestamptz IS NULL OR m.timestamp < $4::timestamptz)
		GROUP BY 1, 2, 3, 4
		ORDER BY 6 DESC, 1
	`, sinceArg, resourceArg, typeFilter, untilArg)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	out := []domain.ResourceMeteringRow{}
	for rows.Next() {
		var row domain.ResourceMeteringRow
		if err := rows.Scan(&row.ResourceID, &row.ResourceType, &row.Name, &row.Metered,
			&row.Calls, &row.Cost, &row.Currency, &row.LastSeen); err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (p *PostgresStore) RecordAudit(ctx context.Context, entry *domain.AuditEntry) error {
	entry = normalizeAuditEntry(entry) // S-370
	_, err := p.pool.Exec(ctx, `
		INSERT INTO audit_log (
			actor_type, actor_id, action, resource_type, resource_id, squad_id,
			metadata, timestamp
		)
		VALUES (
			$1, $2, $3, $4, nullif($5, '')::uuid, nullif($6, '')::uuid,
			$7, coalesce(nullif($8, ''), now()::text)::timestamptz
		)
	`, entry.ActorType, entry.ActorID, entry.Action, entry.ResourceType, entry.ResourceID, entry.SquadID, defaultJSON(entry.Metadata, "{}"), nullableTimeText(entry.Timestamp))
	return mapPgErr(err)
}

// writePendingAuditsTx drains the context's pending audit entries and
// writes them inside the caller's transaction (S-86). A failure here rolls
// the whole mutation back, so a committed state change always has its
// audit record.
func (p *PostgresStore) writePendingAuditsTx(ctx context.Context, tx pgx.Tx, resourceID string) error {
	for _, entry := range DrainPendingAudits(ctx) {
		if entry.ResourceID == "" && resourceID != "" {
			entry.ResourceID = resourceID
		}
		// A squad mutation audits the squad itself; the store knows the new
		// squad id even when the handler could not.
		if entry.ResourceType == "squad" && entry.SquadID == "" && resourceID != "" {
			entry.SquadID = resourceID
		}
		entry = normalizeAuditEntry(entry) // S-370
		if _, err := tx.Exec(ctx, `
			INSERT INTO audit_log (
				actor_type, actor_id, action, resource_type, resource_id, squad_id,
				metadata, timestamp
			)
			VALUES (
				$1, $2, $3, $4, nullif($5, '')::uuid, nullif($6, '')::uuid,
				$7, coalesce(nullif($8, ''), now()::text)::timestamptz
			)
		`, entry.ActorType, entry.ActorID, entry.Action, entry.ResourceType, entry.ResourceID, entry.SquadID, defaultJSON(entry.Metadata, "{}"), nullableTimeText(entry.Timestamp)); err != nil {
			return mapPgErr(err)
		}
	}
	return nil
}

// auditedTx runs fn in a transaction and writes the context's pending audit
// entries (S-86) in that same transaction before it commits (S-456). fn
// returns the id of the row it changed, which fills in an entry's empty
// resource id. If fn or the audit write fails, nothing is committed.
func (p *PostgresStore) auditedTx(ctx context.Context, fn func(tx pgx.Tx) (string, error)) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	resourceID, err := fn(tx)
	if err != nil {
		return err
	}
	if err := p.writePendingAuditsTx(ctx, tx, resourceID); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListAudit(ctx context.Context, squadID string, limit int) ([]*domain.AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, actor_type, actor_id::text, action, resource_type,
		       coalesce(resource_id::text, ''), coalesce(squad_id::text, ''),
		       metadata, timestamp
		FROM audit_log
		WHERE ($1 = '' OR squad_id = nullif($1, '')::uuid)
		ORDER BY timestamp DESC, id
		LIMIT $2
	`, squadID, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	entries := make([]*domain.AuditEntry, 0)
	for rows.Next() {
		entry, err := scanAuditEntry(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, mapPgErr(rows.Err())
}

// DeleteAuditByActionBefore (S-198) purges audit rows with the given
// action recorded before cutoff. Action-scoped so the retention sweep
// never touches unrelated audit history (the log stays append-only for
// everything else).
func (p *PostgresStore) DeleteAuditByActionBefore(ctx context.Context, action string, cutoff time.Time) (int, error) {
	tag, err := p.pool.Exec(ctx, `
		DELETE FROM audit_log WHERE action = $1 AND timestamp < $2
	`, action, cutoff.UTC())
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(tag.RowsAffected()), nil
}

func (p *PostgresStore) GetBoard(ctx context.Context, squadID string) (*domain.Board, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, squad_id::text, created_at
		FROM kanban_boards
		WHERE squad_id = $1
	`, squadID)
	return scanBoard(row)
}

func (p *PostgresStore) CreateTask(ctx context.Context, t *domain.Task) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		INSERT INTO tasks (
			board_id, squad_id, title, description, status, assignee_agent_id,
			created_by_type, created_by_id, position, origin_message_id, task_number
		)
		VALUES (
			$1, $2, $3, $4, $5, nullif($6, '')::uuid,
			$7, $8,
			coalesce((SELECT max(position) + 1 FROM tasks WHERE board_id = $1 AND status = $5), 1),
			$9,
			(SELECT coalesce(max(task_number), 0) + 1 FROM tasks WHERE squad_id = $2)
		)
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, t.BoardID, t.SquadID, t.Title, t.Description, defaultTaskStatus(t.Status), t.AssigneeAgentID, t.CreatedByType, t.CreatedByID, t.OriginMessageID)
	created, err := scanTask(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) GetTask(ctx context.Context, id string) (*domain.Task, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, board_id::text, squad_id::text, title, description, status,
		       coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		       position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
		FROM tasks
		WHERE id = $1
	`, id)
	return scanTask(row)
}

func (p *PostgresStore) UpdateTask(ctx context.Context, t *domain.Task) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		WITH existing AS (
			SELECT id, board_id, status
			FROM tasks
			WHERE id = $1
		),
		next_position AS (
			SELECT coalesce(max(position) + 1, 1) AS position
			FROM tasks
			WHERE board_id = (SELECT board_id FROM existing)
			  AND status = $5
			  AND id <> $1
		)
		UPDATE tasks
		SET title = $2,
		    description = $3,
		    assignee_agent_id = nullif($4, '')::uuid,
		    status = $5,
		    position = CASE
		    	WHEN tasks.status = $5 THEN tasks.position
		    	ELSE (SELECT position FROM next_position)
		    END,
		    updated_at = now()
		WHERE id = $1
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, t.ID, t.Title, t.Description, t.AssigneeAgentID, defaultTaskStatus(t.Status))
	updated, err := scanTask(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) SetTaskWorkspace(ctx context.Context, taskID string, resourceID string, branch string, commitSHA string) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE tasks
		SET workspace_resource_id = $2,
		    workspace_branch = $3,
		    workspace_commit_sha = $4,
		    updated_at = now()
		WHERE id = $1
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, taskID, resourceID, branch, commitSHA)
	updated, err := scanTask(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, taskID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) DeleteTask(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// ReorderTasks (S-304) renumbers one board column atomically: the i-th
// id in orderedIDs gets position i+1. The whole column must be present —
// the SQL rejects the batch unless the supplied ids are exactly the
// board's tasks carrying the given status (count match), so a stale
// client can never half-renumber the column.
func (p *PostgresStore) ReorderTasks(ctx context.Context, boardID string, status domain.TaskStatus, orderedIDs []string) error {
	if len(orderedIDs) == 0 {
		return ErrInvalidInput
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var columnCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM tasks WHERE board_id = $1 AND status = $2
	`, boardID, status).Scan(&columnCount); err != nil {
		return mapPgErr(err)
	}
	if columnCount != len(orderedIDs) {
		return ErrConflict
	}
	for i, id := range orderedIDs {
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET position = $2, updated_at = now()
			WHERE id = $1 AND board_id = $3 AND status = $4
		`, id, i+1, boardID, status)
		if err != nil {
			return mapPgErr(err)
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) ListTasks(ctx context.Context, boardID string, status domain.TaskStatus) ([]*domain.Task, error) {
	var rows pgx.Rows
	var err error
	if status == "" {
		rows, err = p.pool.Query(ctx, `
			SELECT id::text, board_id::text, squad_id::text, title, description, status,
			       coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
			       position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
			FROM tasks
			WHERE board_id = $1
			ORDER BY status, position
		`, boardID)
	} else {
		rows, err = p.pool.Query(ctx, `
			SELECT id::text, board_id::text, squad_id::text, title, description, status,
			       coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
			       position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
			FROM tasks
			WHERE board_id = $1 AND status = $2
			ORDER BY position
		`, boardID, status)
	}
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	tasks := []*domain.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, mapPgErr(rows.Err())
}

func (p *PostgresStore) ListAgentTasks(ctx context.Context, agentID string) ([]*domain.Task, error) {
	// Visibility rule (S-213): only backlog tasks are hidden from the
	// agent-facing listing; an agent may still see its own done/review
	// work. This is NOT the pickup rule — claim/start enforce the
	// AgentPickupStatuses allowlist server-side (S-228).
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, board_id::text, squad_id::text, title, description, status,
		       coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		       position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
		FROM tasks
		WHERE assignee_agent_id = $1
		  AND status <> $2 -- S-213: backlog tasks are not agent-facing until a human moves them out
		ORDER BY status, position
	`, agentID, domain.TaskBacklog)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	tasks := make([]*domain.Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, mapPgErr(rows.Err())
}

func (p *PostgresStore) ClaimNextTask(ctx context.Context, agentID string, workerID string, leaseFor time.Duration) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	if workerID == "" {
		workerID = agentID
	}
	active, err := p.agentHasActiveTaskExecution(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, ErrNotFound
	}

	task, err := p.claimReclaimableInProgress(ctx, tx, agentID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, ErrNotFound) {
		task, err = p.claimTodoTask(ctx, tx, agentID)
		if err != nil {
			return nil, err
		}
	}
	exec, err := p.createTaskExecutionTx(ctx, tx, task.ID, agentID, workerID, leaseFor)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, task.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return attachTaskExecution(task, exec), nil
}

func (p *PostgresStore) agentHasActiveTaskExecution(ctx context.Context, tx pgx.Tx, agentID string) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM task_executions
			WHERE agent_id = $1
			  AND status = $2
			  AND lease_expires_at > now()
		)
	`, agentID, domain.TaskExecutionActive).Scan(&active)
	return active, mapPgErr(err)
}

func (p *PostgresStore) claimReclaimableInProgress(ctx context.Context, tx pgx.Tx, agentID string) (*domain.Task, error) {
	row := tx.QueryRow(ctx, `
		SELECT id::text, board_id::text, squad_id::text, title, description, status,
		       coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		       position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
		FROM tasks
		WHERE assignee_agent_id = $1
		  AND status = $2
		  AND NOT EXISTS (
		    SELECT 1
		    FROM task_executions
		    WHERE task_id = tasks.id
		      AND status = $3
		      AND lease_expires_at > now()
		  )
		ORDER BY updated_at
		LIMIT 1
		FOR UPDATE SKIP LOCKED
	`, agentID, domain.TaskInProgress, domain.TaskExecutionActive)
	return scanTask(row)
}

func (p *PostgresStore) claimTodoTask(ctx context.Context, tx pgx.Tx, agentID string) (*domain.Task, error) {
	row := tx.QueryRow(ctx, `
		WITH candidate AS (
			SELECT id, board_id
			FROM tasks
			WHERE assignee_agent_id = $1 AND status = $2
			  -- S-278: skip tasks blocked by unfinished dependencies.
			  AND NOT EXISTS (
			    SELECT 1
			    FROM task_dependencies td
			    JOIN tasks p ON p.id = td.depends_on_task_id
			    WHERE td.task_id = tasks.id AND p.status <> 'done'
			  )
			ORDER BY position
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		),
		next_position AS (
			SELECT coalesce(max(t.position) + 1, 1) AS position
			FROM tasks t
			JOIN candidate c ON c.board_id = t.board_id
			WHERE t.status = $3
		)
		UPDATE tasks
		SET status = $3,
		    position = (SELECT position FROM next_position),
		    updated_at = now()
		WHERE id = (SELECT id FROM candidate)
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, agentID, domain.TaskTodo, domain.TaskInProgress)
	return scanTask(row)
}

func (p *PostgresStore) createTaskExecutionTx(ctx context.Context, tx pgx.Tx, taskID string, agentID string, workerID string, leaseFor time.Duration) (*domain.TaskExecution, error) {
	row := tx.QueryRow(ctx, `
		INSERT INTO task_executions (
			task_id, agent_id, worker_id, lease_expires_at
		)
		VALUES ($1, $2, $3, now() + ($4::text)::interval)
		RETURNING id::text, task_id::text, agent_id::text, worker_id, fencing_token,
		          status, lease_expires_at, coalesce(result_status, ''), result_summary,
		          prompt_sha, started_at, completed_at, updated_at, coalesce(reviewer_feedback, ''), reopen_seq
	`, taskID, agentID, workerID, fmt.Sprintf(secondsFormat, int(leaseFor/time.Second)))
	return scanTaskExecution(row)
}

// StartTaskExecution mints a new active, fenced execution attempt for
// (agent, task) without touching the task row — the board.claim path
// (S-292, ADR-0016 D1) where the caller (start handler) has already
// validated transition legality. Refuses with ErrConflict when the
// agent already holds a live execution on another task, preserving the
// one-live-attempt-per-agent posture of the claim path.
func (p *PostgresStore) StartTaskExecution(ctx context.Context, agentID string, taskID string, workerID string, leaseFor time.Duration) (*domain.TaskExecution, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	if workerID == "" {
		workerID = agentID
	}
	if _, err := p.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	active, err := p.agentHasActiveTaskExecution(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, ErrConflict
	}
	exec, err := p.createTaskExecutionTx(ctx, tx, taskID, agentID, workerID, leaseFor)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return exec, nil
}

func (p *PostgresStore) ListBoardTaskExecutions(ctx context.Context, boardID string) ([]*domain.TaskExecution, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT e.id::text, e.task_id::text, e.agent_id::text, e.worker_id, e.fencing_token,
		       e.status, e.lease_expires_at, coalesce(e.result_status, ''), e.result_summary,
		       e.prompt_sha, e.started_at, e.completed_at, e.updated_at, coalesce(e.reviewer_feedback, ''), e.reopen_seq
		FROM task_executions e
		JOIN tasks t ON t.id = e.task_id
		WHERE t.board_id = $1 AND e.status = $2
		ORDER BY e.started_at
	`, boardID, domain.TaskExecutionActive)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	executions := []*domain.TaskExecution{}
	for rows.Next() {
		exec, err := scanTaskExecution(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, exec)
	}
	return executions, mapPgErr(rows.Err())
}

func (p *PostgresStore) HeartbeatTaskExecution(ctx context.Context, agentID string, executionID string, fencingToken string, leaseFor time.Duration) (*domain.TaskExecution, error) {
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	row := p.pool.QueryRow(ctx, `
		UPDATE task_executions
		SET lease_expires_at = now() + ($4::text)::interval,
		    updated_at = now()
		WHERE id = $1
		  AND agent_id = $2
		  AND fencing_token = $3
		  AND status = 'active'
		RETURNING id::text, task_id::text, agent_id::text, worker_id, fencing_token,
		          status, lease_expires_at, coalesce(result_status, ''), result_summary,
		          prompt_sha, started_at, completed_at, updated_at, coalesce(reviewer_feedback, ''), reopen_seq
	`, executionID, agentID, fencingToken, fmt.Sprintf(secondsFormat, int(leaseFor/time.Second)))
	exec, err := scanTaskExecution(row)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrConflict
	}
	return exec, err
}

// ReapExpiredTaskExecutions expires dead attempts and re-queues their tasks.
// Two conditional statements in one transaction: a heartbeat or complete that
// lands after the cutoff wins (its own WHERE clause matches first), so the
// reaper is idempotent and safe under concurrent replicas.
func (p *PostgresStore) ReapExpiredTaskExecutions(ctx context.Context, cutoff time.Time) ([]domain.ReapedExecution, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		UPDATE task_executions
		SET status         = $2,
		    completed_at   = now(),
		    result_summary = 'lease expired without completion',
		    updated_at     = now()
		WHERE status = $1
		  AND lease_expires_at < $3
		RETURNING id::text, task_id::text, agent_id::text
	`, domain.TaskExecutionActive, domain.TaskExecutionExpired, cutoff)
	if err != nil {
		return nil, mapPgErr(err)
	}
	reaped := []domain.ReapedExecution{}
	taskIDs := []string{}
	for rows.Next() {
		var r domain.ReapedExecution
		if err := rows.Scan(&r.ExecutionID, &r.TaskID, &r.AgentID); err != nil {
			rows.Close()
			return nil, mapPgErr(err)
		}
		reaped = append(reaped, r)
		taskIDs = append(taskIDs, r.TaskID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, mapPgErr(err)
	}
	if len(taskIDs) == 0 {
		return reaped, mapPgErr(tx.Commit(ctx))
	}

	// Re-queue only tasks with no remaining live attempt: a task can
	// transiently hold two active executions (a lapsed one plus a fresh one
	// from a lazy reclaim), and the fresh lease must keep it in-progress.
	_, err = tx.Exec(ctx, `
		UPDATE tasks
		SET status     = $2,
		    updated_at = now()
		WHERE id = ANY($1)
		  AND status = $3
		  AND NOT EXISTS (
		    SELECT 1
		    FROM task_executions e
		    WHERE e.task_id = tasks.id
		      AND e.status = $4
		      AND e.lease_expires_at > now()
		  )
	`, taskIDs, domain.TaskTodo, domain.TaskInProgress, domain.TaskExecutionActive)
	if err != nil {
		return nil, mapPgErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return reaped, nil
}

func (p *PostgresStore) CompleteTaskExecution(ctx context.Context, agentID string, taskID string, executionID string, fencingToken string, status domain.TaskStatus, summary string) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var execStatus domain.TaskExecutionStatus
	if status == domain.TaskBlocked {
		execStatus = domain.TaskExecutionBlocked
	} else {
		execStatus = domain.TaskExecutionCompleted
	}
	tag, err := tx.Exec(ctx, `
		UPDATE task_executions
		SET status = $6,
		    result_status = $7,
		    result_summary = $8,
		    completed_at = now(),
		    updated_at = now()
		WHERE id = $1
		  AND task_id = $2
		  AND agent_id = $3
		  AND fencing_token = $4
		  AND status = $5
	`, executionID, taskID, agentID, fencingToken, domain.TaskExecutionActive, execStatus, status, summary)
	if err != nil {
		return nil, mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrConflict
	}

	row := tx.QueryRow(ctx, `
		WITH existing AS (
			SELECT id, board_id, status
			FROM tasks
			WHERE id = $1 AND assignee_agent_id = $2
			FOR UPDATE
		),
		next_position AS (
			SELECT coalesce(max(position) + 1, 1) AS position
			FROM tasks
			WHERE board_id = (SELECT board_id FROM existing)
			  AND status = $3
			  AND id <> $1
		)
		UPDATE tasks
		SET status = $3,
		    position = CASE
		        WHEN tasks.status = $3 THEN tasks.position
		        ELSE (SELECT position FROM next_position)
		    END,
		    result = CASE
		        WHEN $3 IN ('done', 'blocked') THEN $4 ELSE result
		    END,
		    result_status = CASE
		        WHEN $3 IN ('done', 'blocked') THEN $3 ELSE result_status
		    END,
		    result_at = CASE
		        WHEN $3 IN ('done', 'blocked') THEN now() ELSE result_at
		    END,
		    updated_at = now()
		WHERE id = (SELECT id FROM existing)
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, taskID, agentID, status, summary)
	task, err := scanTask(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, task.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return task, nil
}

// checkReopenCapTx enforces the rolling-24h reopen cap over this
// task's reopen_seq attempts (agent-only; maxReopens < 0 disables the
// cap). Returns ErrReopenCapExceeded when the cap is already reached.
func (p *PostgresStore) checkReopenCapTx(ctx context.Context, tx pgx.Tx, taskID string, maxReopens int) error {
	if maxReopens < 0 {
		return nil
	}
	var reopens int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM task_executions
		WHERE task_id = $1 AND reopen_seq
		  AND started_at > now() - interval '24 hours'
	`, taskID).Scan(&reopens); err != nil {
		return mapPgErr(err)
	}
	if reopens >= maxReopens {
		return ErrReopenCapExceeded
	}
	return nil
}

// checkNoLiveExecutionTx returns ErrConflict when the agent still
// holds a live (unexpired-lease) task execution.
func (p *PostgresStore) checkNoLiveExecutionTx(ctx context.Context, tx pgx.Tx, agentID string) error {
	var live bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM task_executions
			WHERE agent_id = $1 AND status = $2 AND lease_expires_at > now()
		)
	`, agentID, domain.TaskExecutionActive).Scan(&live); err != nil {
		return mapPgErr(err)
	}
	if live {
		return ErrConflict
	}
	return nil
}

// ReopenTaskExecution implements the agent reopen (ADR-0016 D3, S-290).
// Only the assignee may reopen, only from in-review; the prior completed
// attempt is retained and a NEW active attempt (new fencing token, fresh
// lease, reopen_seq) is created. The rolling-24h cap counts reopen_seq
// attempts for this task, so it governs agent reopens only.
func (p *PostgresStore) ReopenTaskExecution(ctx context.Context, agentID string, taskID string, workerID string, reviewerFeedback string, leaseFor time.Duration, maxReopens int) (*domain.Task, error) {
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	if workerID == "" {
		workerID = agentID
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// Lock the task row: assignee-scoped, then enforce the status guard.
	var status domain.TaskStatus
	if err := tx.QueryRow(ctx, `
		SELECT status FROM tasks
		WHERE id = $1 AND assignee_agent_id = $2
		FOR UPDATE
	`, taskID, agentID).Scan(&status); err != nil {
		return nil, mapPgErr(err)
	}
	if status != domain.TaskInReview {
		return nil, ErrConflict
	}

	// Rolling-24h reopen cap over reopen_seq attempts (agent-only).
	if err := p.checkReopenCapTx(ctx, tx, taskID, maxReopens); err != nil {
		return nil, err
	}

	// The agent must not hold another live execution lease.
	if err := p.checkNoLiveExecutionTx(ctx, tx, agentID); err != nil {
		return nil, err
	}

	row := tx.QueryRow(ctx, `
		WITH next_position AS (
			SELECT coalesce(max(position) + 1, 1) AS position
			FROM tasks
			WHERE board_id = (SELECT board_id FROM tasks WHERE id = $1)
			  AND status = $2
		)
		UPDATE tasks
		SET status = $2,
		    position = (SELECT position FROM next_position),
		    updated_at = now()
		WHERE id = $1 AND assignee_agent_id = $3 AND status = $4
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, taskID, domain.TaskInProgress, agentID, domain.TaskInReview)
	task, err := scanTask(row)
	if err != nil {
		return nil, err
	}

	execRow := tx.QueryRow(ctx, `
		INSERT INTO task_executions (
			task_id, agent_id, worker_id, lease_expires_at, reviewer_feedback, reopen_seq
		)
		VALUES ($1, $2, $3, now() + ($4::text)::interval, $5, TRUE)
		RETURNING id::text, task_id::text, agent_id::text, worker_id, fencing_token,
		          status, lease_expires_at, coalesce(result_status, ''), result_summary,
		          prompt_sha, started_at, completed_at, updated_at, coalesce(reviewer_feedback, ''), reopen_seq
	`, taskID, agentID, workerID, fmt.Sprintf(secondsFormat, int(leaseFor/time.Second)), reviewerFeedback)
	exec, err := scanTaskExecution(execRow)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, task.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return taskWithExecution(task, exec), nil
}

// UnblockTask implements the agent unblock (S-341, ADR-0016 D9): the
// assignee moves its own BLOCKED task back to TO DO. The rolling-24h cap
// is counted from the audit trail (task.unblock entries for this task),
// written by the caller's pending-audit context — the count runs before
// this call's own audit row is inserted, so it counts prior unblocks.
func (p *PostgresStore) UnblockTask(ctx context.Context, agentID string, taskID string, maxUnblocks int) (*domain.Task, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// Lock the task row: assignee-scoped, then enforce the status guard.
	var status domain.TaskStatus
	if err := tx.QueryRow(ctx, `
		SELECT status FROM tasks
		WHERE id = $1 AND assignee_agent_id = $2
		FOR UPDATE
	`, taskID, agentID).Scan(&status); err != nil {
		return nil, mapPgErr(err)
	}
	if status != domain.TaskBlocked {
		return nil, ErrConflict
	}

	// Rolling-24h unblock cap over this task's audit trail (agent-only).
	if maxUnblocks >= 0 {
		var unblocks int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM audit_log
			WHERE action = 'task.unblock' AND resource_id = $1
			  AND timestamp > now() - interval '24 hours'
		`, taskID).Scan(&unblocks); err != nil {
			return nil, mapPgErr(err)
		}
		if unblocks >= maxUnblocks {
			return nil, ErrUnblockCapExceeded
		}
	}

	row := tx.QueryRow(ctx, `
		WITH next_position AS (
			SELECT coalesce(max(position) + 1, 1) AS position
			FROM tasks
			WHERE board_id = (SELECT board_id FROM tasks WHERE id = $1)
			  AND status = $2
		)
		UPDATE tasks
		SET status = $2,
		    position = (SELECT position FROM next_position),
		    result = NULL, result_status = NULL, result_at = NULL,
		    updated_at = now()
		WHERE id = $1 AND assignee_agent_id = $3 AND status = $4
		RETURNING id::text, board_id::text, squad_id::text, title, description, status,
		          coalesce(assignee_agent_id::text, ''), created_by_type, created_by_id::text,
		          position, created_at, updated_at, coalesce(origin_message_id, ''), coalesce(workspace_resource_id, ''), coalesce(workspace_branch, ''), coalesce(workspace_commit_sha, ''), coalesce(result, ''), coalesce(result_status, ''), result_at, task_number
	`, taskID, domain.TaskTodo, agentID, domain.TaskBlocked)
	task, err := scanTask(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, task.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return task, nil
}

func (p *PostgresStore) CreateAgentMemory(ctx context.Context, memory *domain.AgentMemory) (*domain.AgentMemory, error) {
	applyMemoryDefaults(memory)
	row := p.pool.QueryRow(ctx, `
		INSERT INTO agent_memory (
			agent_id, squad_id, content, raw_content, trust_level, provenance,
			review_status, embedding, embedding_model, source_task_id, metadata
		)
		VALUES (
			$1, nullif($2, '')::uuid, $3, $4, $5, $6, $7,
			nullif($8, '')::vector, $9, nullif($10, '')::uuid, $11
		)
		RETURNING id::text, agent_id::text, coalesce(squad_id::text, ''), content,
		          raw_content, trust_level, provenance, review_status,
		          coalesce(embedding::text, ''), embedding_model,
		          coalesce(source_task_id::text, ''), metadata, created_at
	`, memory.AgentID, memory.SquadID, memory.Content, memory.RawContent, memory.TrustLevel, memory.Provenance, memory.ReviewStatus, vectorLiteral(memory.Embedding), memory.EmbeddingModel, memory.SourceTaskID, defaultJSON(memory.Metadata, "{}"))
	return scanAgentMemory(row)
}

func (p *PostgresStore) ListAgentMemory(ctx context.Context, agentID string, squadID string, queryEmbedding []float64, limit int) ([]*domain.AgentMemory, error) {
	if limit <= 0 {
		limit = 10
	}
	queryVector := vectorLiteral(queryEmbedding)
	orderBy := "created_at DESC, id"
	if queryVector != "" {
		orderBy = "CASE WHEN embedding IS NULL THEN 1 ELSE 0 END, embedding <=> $4::vector, created_at DESC, id"
	}
	args := []any{agentID, squadID, limit}
	if queryVector != "" {
		args = append(args, queryVector)
	}
	rows, err := p.pool.Query(ctx, fmt.Sprintf(`
		SELECT id::text, agent_id::text, coalesce(squad_id::text, ''), content,
		       raw_content, trust_level, provenance, review_status,
		       coalesce(embedding::text, ''), embedding_model,
		       coalesce(source_task_id::text, ''), metadata, created_at
		FROM agent_memory
		WHERE agent_id = $1
		  AND (squad_id IS NULL OR squad_id = nullif($2, '')::uuid)
		ORDER BY %s
		LIMIT $3
	`, orderBy), args...)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	memories := make([]*domain.AgentMemory, 0)
	for rows.Next() {
		memory, err := scanAgentMemory(rows)
		if err != nil {
			return nil, err
		}
		memories = append(memories, memory)
	}
	return memories, mapPgErr(rows.Err())
}

// SearchAgentMemory (S-212) ranks the agent's own memories by cosine
// similarity. Trust-gating policy: review_status='rejected' rows are
// never recalled; pending_review and approved rows are recallable across
// every trust level (raw_model_output, distilled, verified) — pending
// review means "not yet curated", not "untrustworthy", and withholding
// it would starve recall. Rows without an embedding cannot participate
// in cosine ranking and are excluded. Score = 1 - cosine distance.
func (p *PostgresStore) SearchAgentMemory(ctx context.Context, agentID string, squadID string, queryEmbedding []float64, limit int) ([]MemorySearchHit, error) {
	if limit <= 0 {
		limit = 5
	}
	queryVector := vectorLiteral(queryEmbedding)
	if queryVector == "" {
		return nil, ErrInvalidInput
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, agent_id::text, coalesce(squad_id::text, ''), content,
		       raw_content, trust_level, provenance, review_status,
		       coalesce(embedding::text, ''), embedding_model,
		       coalesce(source_task_id::text, ''), metadata, created_at,
		       1 - (embedding <=> $4::vector) AS score
		FROM agent_memory
		WHERE agent_id = $1
		  AND (squad_id IS NULL OR squad_id = nullif($2, '')::uuid)
		  AND review_status <> 'rejected'
		  AND embedding IS NOT NULL
		ORDER BY embedding <=> $4::vector
		LIMIT $3
	`, agentID, squadID, limit, queryVector)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	hits := make([]MemorySearchHit, 0)
	for rows.Next() {
		var memory domain.AgentMemory
		var embeddingText string
		var score float64
		if err := rows.Scan(
			&memory.ID,
			&memory.AgentID,
			&memory.SquadID,
			&memory.Content,
			&memory.RawContent,
			&memory.TrustLevel,
			&memory.Provenance,
			&memory.ReviewStatus,
			&embeddingText,
			&memory.EmbeddingModel,
			&memory.SourceTaskID,
			&memory.Metadata,
			&memory.CreatedAt,
			&score,
		); err != nil {
			return nil, mapPgErr(err)
		}
		memory.Embedding = parseVectorText(embeddingText)
		hits = append(hits, MemorySearchHit{Memory: &memory, Score: score})
	}
	return hits, mapPgErr(rows.Err())
}

// ListMemoriesNeedingEmbedding (S-212 backfill) returns rows whose
// embedding_model differs from the current model — including rows
// without any embedding (embedding_model = ”). Ordered by created_at
// so the oldest memories are embedded first.
func (p *PostgresStore) ListMemoriesNeedingEmbedding(ctx context.Context, currentModel string, limit int) ([]*domain.AgentMemory, error) {
	if limit <= 0 {
		limit = 32
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, agent_id::text, coalesce(squad_id::text, ''), content,
		       raw_content, trust_level, provenance, review_status,
		       coalesce(embedding::text, ''), embedding_model,
		       coalesce(source_task_id::text, ''), metadata, created_at
		FROM agent_memory
		WHERE embedding_model IS DISTINCT FROM $1
		ORDER BY created_at, id
		LIMIT $2
	`, currentModel, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	memories := make([]*domain.AgentMemory, 0)
	for rows.Next() {
		memory, err := scanAgentMemory(rows)
		if err != nil {
			return nil, err
		}
		memories = append(memories, memory)
	}
	return memories, mapPgErr(rows.Err())
}

// SetAgentMemoryEmbedding (S-212 backfill) writes a freshly generated
// vector plus the model that produced it.
func (p *PostgresStore) SetAgentMemoryEmbedding(ctx context.Context, id string, embedding []float64, model string) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE agent_memory
		SET embedding = nullif($2, '')::vector,
		    embedding_model = $3
		WHERE id = $1::uuid
	`, id, vectorLiteral(embedding), model)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) LeaseKubernetesOutbox(ctx context.Context, limit int, leaseFor time.Duration) ([]*domain.KubernetesOutboxEvent, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := p.pool.Query(ctx, `
		WITH leased AS (
			SELECT id
			FROM kubernetes_outbox
			WHERE status IN ('pending','failed')
			  AND next_attempt_at <= now()
			  AND (locked_until IS NULL OR locked_until <= now())
			ORDER BY created_at
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		UPDATE kubernetes_outbox
		SET locked_until = now() + $2::interval,
		    updated_at = now()
		WHERE id IN (SELECT id FROM leased)
		RETURNING id::text, aggregate_type, aggregate_id::text, operation, payload, status,
		          attempts, last_error, next_attempt_at, locked_until, created_at, updated_at
	`, limit, fmt.Sprintf(secondsFormat, int(leaseFor/time.Second)))
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	return scanKubernetesOutboxRows(rows)
}

func (p *PostgresStore) MarkKubernetesOutboxApplied(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE kubernetes_outbox
		SET status = 'applied',
		    locked_until = NULL,
		    updated_at = now()
		WHERE id = $1
	`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) MarkKubernetesOutboxFailed(ctx context.Context, id string, lastError string, retryAfter time.Duration) error {
	// S-377: an event coalesced while it was in flight is already
	// 'applied'. If a newer upsert superseded it, reviving it would
	// re-apply a stale payload after the newer one, so it stays applied.
	// If the aggregate was deleted (a delete_* event exists; ids are never
	// reused and deletes are never coalesced), it IS revived: the worker's
	// liveness guard turns the retry into a delete. Without that retry, a
	// write that landed after the delete ran, followed by a failed
	// corrective delete, would leave the CR orphaned.
	tag, err := p.pool.Exec(ctx, `
		UPDATE kubernetes_outbox k
		SET status = 'failed',
		    attempts = attempts + 1,
		    last_error = $2,
		    next_attempt_at = now() + $3::interval,
		    locked_until = NULL,
		    updated_at = now()
		WHERE k.id = $1
		  AND (k.status <> 'applied'
		       OR EXISTS (SELECT 1 FROM kubernetes_outbox d
		                  WHERE d.aggregate_type = k.aggregate_type
		                    AND d.aggregate_id = k.aggregate_id
		                    AND d.operation IN ('delete_agent', 'delete_squad')))
	`, id, lastError, fmt.Sprintf(secondsFormat, int(retryAfter/time.Second)))
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := p.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kubernetes_outbox WHERE id = $1)`, id).Scan(&exists); err != nil {
			return mapPgErr(err)
		}
		if !exists {
			return ErrNotFound
		}
	}
	return nil
}

func (p *PostgresStore) LatestAppliedAgentUpsert(ctx context.Context, agentID string) (*domain.KubernetesOutboxEvent, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, aggregate_type, aggregate_id::text, operation, payload, status,
		       attempts, last_error, next_attempt_at, locked_until, created_at, updated_at
		FROM kubernetes_outbox
		WHERE aggregate_type = 'agent' AND aggregate_id::text = $1
		  AND operation = 'upsert_agent' AND status = 'applied'
		ORDER BY updated_at DESC
		LIMIT 1
	`, agentID)
	event, err := scanKubernetesOutbox(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return event, err
}

func (p *PostgresStore) RecordWakeLatency(ctx context.Context, e *domain.WakeLatencyEvent) (bool, error) {
	var id string
	err := p.pool.QueryRow(ctx, `
		INSERT INTO wake_latency (
			agent_id, squad_id, task_id, wake_requested_at, cr_applied_at,
			container_started_at, claimed_at, queue_ms, scaleup_ms, claim_delay_ms,
			e2e_ms, cold_start, boot_ms, inbox_ms, pre_claim_ms, inbox_runs,
			segments_reported
		)
		VALUES ($1::uuid, $2::uuid, nullif($3, '')::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		ON CONFLICT (agent_id, container_started_at) DO NOTHING
		RETURNING id::text
	`, e.AgentID, e.SquadID, e.TaskID, e.WakeRequestedAt, e.CRAppliedAt,
		e.ContainerStartedAt, e.ClaimedAt, e.QueueMs, e.ScaleupMs, e.ClaimDelayMs,
		e.E2EMs, e.ColdStart, e.BootMs, e.InboxMs, e.PreClaimMs, e.InboxRuns,
		e.SegmentsReported).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // duplicate wake for this container start
	}
	if err != nil {
		return false, mapPgErr(err)
	}
	return true, nil
}

func (p *PostgresStore) ListWakeLatency(ctx context.Context, squadID string, since time.Time, limit int) ([]*domain.WakeLatencyEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, agent_id::text, squad_id::text, coalesce(task_id::text, ''),
		       wake_requested_at, cr_applied_at, container_started_at, claimed_at,
		       queue_ms, scaleup_ms, claim_delay_ms, e2e_ms, cold_start,
		       boot_ms, inbox_ms, pre_claim_ms, inbox_runs, segments_reported
		FROM wake_latency
		WHERE ($1 = '' OR squad_id::text = $1) AND claimed_at > $2
		ORDER BY claimed_at DESC
		LIMIT $3
	`, squadID, since, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.WakeLatencyEvent{}
	for rows.Next() {
		e := &domain.WakeLatencyEvent{}
		if err := rows.Scan(&e.ID, &e.AgentID, &e.SquadID, &e.TaskID, &e.WakeRequestedAt,
			&e.CRAppliedAt, &e.ContainerStartedAt, &e.ClaimedAt, &e.QueueMs, &e.ScaleupMs,
			&e.ClaimDelayMs, &e.E2EMs, &e.ColdStart, &e.BootMs, &e.InboxMs,
			&e.PreClaimMs, &e.InboxRuns, &e.SegmentsReported); err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (p *PostgresStore) ListKubernetesOutbox(ctx context.Context, status domain.KubernetesOutboxStatus, limit int) ([]*domain.KubernetesOutboxEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, aggregate_type, aggregate_id::text, operation, payload, status,
		       attempts, last_error, next_attempt_at, locked_until, created_at, updated_at
		FROM kubernetes_outbox
		WHERE ($1 = '' OR status = $1)
		ORDER BY created_at
		LIMIT $2
	`, status, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	return scanKubernetesOutboxRows(rows)
}

func (p *PostgresStore) CreateMessage(ctx context.Context, m *domain.Message) (*domain.Message, error) {
	maxAttempts := m.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMessageMaxAttempts
	}
	expiresAt := m.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = time.Now().UTC().Add(defaultMessageTTL)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		INSERT INTO messages (
			from_type, from_id, to_agent_id, squad_id, type, payload, status, correlation_id, max_attempts, expires_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, '')::uuid, $9, $10)
		RETURNING id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		          type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		          next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
	`, m.FromType, m.FromID, m.ToAgentID, m.SquadID, defaultMessageType(m.Type), defaultJSON(m.Payload, "{}"), defaultMessageStatus(m.Status), m.CorrelationID, maxAttempts, expiresAt)
	created, err := scanMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

// ReleaseHeldTaskMessages (T-15) releases held task-thread messages of
// one task to the pending inbox (see the storage interface). Expiry is
// refreshed from release time so a message parked in Backlog for days is
// not born expired.
func (p *PostgresStore) ReleaseHeldTaskMessages(ctx context.Context, taskID, agentID string) (int, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(agentID) == "" {
		return 0, ErrInvalidInput
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE messages
		SET status = $3, next_retry_at = now(), expires_at = now() + $4::interval
		WHERE status = $5 AND to_agent_id = $2::uuid AND payload->>'task_id' = $1
	`, taskID, agentID, domain.MessagePending, defaultMessageTTL.String(), domain.MessageHeld)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(tag.RowsAffected()), nil
}

func (p *PostgresStore) ListPendingMessages(ctx context.Context, agentID string) ([]*domain.Message, error) {
	if err := p.expireMessagesForAgent(ctx, agentID); err != nil {
		return nil, err
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		       type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		       next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
		FROM messages
		WHERE to_agent_id = $1 AND status = $2 AND next_retry_at <= now()
		ORDER BY created_at, id
	`, agentID, domain.MessagePending)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	return scanMessages(rows)
}

func (p *PostgresStore) HasPendingMessages(ctx context.Context, agentID string) (bool, error) {
	if err := p.expireMessagesForAgent(ctx, agentID); err != nil {
		return false, err
	}
	var exists bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM messages WHERE to_agent_id = $1 AND status = $2
		)
	`, agentID, domain.MessagePending).Scan(&exists)
	return exists, mapPgErr(err)
}

func (p *PostgresStore) ListAgentMessageHistory(ctx context.Context, agentID string) ([]*domain.Message, error) {
	if err := p.expireMessagesForAgent(ctx, agentID); err != nil {
		return nil, err
	}
	// S-162: messages at or before the agent's chat_reset_at boundary are
	// excluded — the thread was archived to agent_memory and the user
	// cleared it. chat_reset_at IS NULL means "never reset".
	rows, err := p.pool.Query(ctx, `
		SELECT m.id::text, m.from_type, m.from_id::text, m.to_agent_id::text, m.squad_id::text,
		       m.type, m.payload, m.status, coalesce(m.correlation_id::text, ''), m.attempts, m.max_attempts,
		       m.next_retry_at, m.expires_at, m.timeout_at, m.terminal_reason, m.created_at, m.delivered_at
		FROM messages m
		JOIN agents a ON a.id = m.to_agent_id
		WHERE m.to_agent_id = $1
		  AND (a.chat_reset_at IS NULL OR m.created_at > a.chat_reset_at)
		ORDER BY m.created_at, m.id
	`, agentID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	return scanMessages(rows)
}

// CountMessagesByCorrelation (S-164) counts messages sharing a correlation_id
// so the send path can cap reply-chain depth. Empty IDs are rejected rather
// than silently matching uncorrelated traffic.
func (p *PostgresStore) CountMessagesByCorrelation(ctx context.Context, correlationID string) (int, error) {
	if strings.TrimSpace(correlationID) == "" {
		return 0, ErrInvalidInput
	}
	var count int
	err := p.pool.QueryRow(ctx, `
		SELECT count(*) FROM messages WHERE correlation_id = $1::uuid
	`, correlationID).Scan(&count)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return count, nil
}

func (p *PostgresStore) AgentReceivedConsult(ctx context.Context, agentID, fromAgentID, correlationID string) (bool, error) {
	if strings.TrimSpace(agentID) == "" || strings.TrimSpace(fromAgentID) == "" || strings.TrimSpace(correlationID) == "" {
		return false, ErrInvalidInput
	}
	// Two probes so each can use an index: the primary key, then the
	// receiver's inbox index (to_agent_id leads it).
	var found bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM messages
			WHERE id = $3::uuid AND to_agent_id = $1::uuid
			  AND from_type = 'agent' AND from_id = $2::uuid AND type = 'consult'
		) OR EXISTS (
			SELECT 1 FROM messages
			WHERE to_agent_id = $1::uuid AND correlation_id = $3::uuid
			  AND from_type = 'agent' AND from_id = $2::uuid AND type = 'consult'
		)
	`, agentID, fromAgentID, correlationID).Scan(&found)
	if err != nil {
		return false, mapPgErr(err)
	}
	return found, nil
}

// ResetAgentChat (S-162) archives the current chat transcript into
// agent_memory and moves the agent's chat_reset_at boundary to now, in
// one transaction. Returns the number of messages archived (i.e. those
// at or before the new boundary) and the boundary timestamp. The
// transcript text is rendered by the caller; memory carries it with
// provenance 'chat_reset' so the agent can still recall it semantically.
func (p *PostgresStore) ResetAgentChat(ctx context.Context, agentID, squadID, transcript string, metadata json.RawMessage, embedding []float64, embeddingModel string) (int, time.Time, error) {
	resetAt := time.Now().UTC()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, time.Time{}, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var archived int
	err = tx.QueryRow(ctx, `
		SELECT count(*)
		FROM messages m
		JOIN agents a ON a.id = m.to_agent_id
		WHERE m.to_agent_id = $1
		  AND (a.chat_reset_at IS NULL OR m.created_at > a.chat_reset_at)
	`, agentID).Scan(&archived)
	if err != nil {
		return 0, time.Time{}, mapPgErr(err)
	}

	if archived > 0 {
		_, err = tx.Exec(ctx, `
			INSERT INTO agent_memory (
				agent_id, squad_id, content, raw_content, trust_level, provenance,
				review_status, embedding, embedding_model, source_task_id, metadata
			)
			VALUES (
				nullif($1, '')::uuid, nullif($2, '')::uuid, $3, '', 'distilled', 'chat_reset',
				'approved', nullif($5, '')::vector, $6, NULL, $4
			)`, agentID, squadID, transcript, defaultJSON(metadata, "{}"), vectorLiteral(embedding), embeddingModel)
		if err != nil {
			return 0, time.Time{}, mapPgErr(err)
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE agents SET chat_reset_at = $2, updated_at = now() WHERE id = $1`, agentID, resetAt); err != nil {
		return 0, time.Time{}, mapPgErr(err)
	}
	// S-375: the reset time is the browser epoch on the Agent CR; a new
	// epoch replaces the agent's browser pod.
	if err := p.enqueueAgentUpsertByIDTx(ctx, tx, agentID); err != nil {
		return 0, time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, time.Time{}, mapPgErr(err)
	}
	return archived, resetAt, nil
}

// CancelChatTurn (S-175) marks a still-live user chat message for the
// agent as cancelled. "Live" = pending/delivered, after the chat-reset
// boundary, and not yet answered by the agent (a human-chat reply carries
// the trigger message id as its correlation_id). An empty messageID picks
// the turn being answered (#612): the oldest pending message first, then
// the newest delivered one. Returns ErrNotFound when there is no live turn.
func (p *PostgresStore) CancelChatTurn(ctx context.Context, agentID, messageID string) (*domain.Message, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE messages
		SET status = $2, terminal_reason = $3
		WHERE id = (
			SELECT m.id FROM messages m
			JOIN agents a ON a.id = m.to_agent_id
			WHERE m.to_agent_id = $1
			  AND m.from_type = 'user'
			  AND m.status IN ($4, $5)
			  AND (a.chat_reset_at IS NULL OR m.created_at > a.chat_reset_at)
			  AND NOT EXISTS (
				SELECT 1 FROM messages r
				WHERE r.from_type = 'agent' AND r.correlation_id = m.id
			  )
			  AND ($6 = '' OR m.id::text = $6)
			ORDER BY (m.status = $4) DESC,
			         CASE WHEN m.status = $4 THEN m.created_at END ASC,
			         CASE WHEN m.status = $4 THEN m.id END ASC,
			         m.created_at DESC, m.id DESC
			LIMIT 1
		)
		RETURNING id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		          type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		          next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
	`, agentID, domain.MessageCancelled, "cancelled by user", domain.MessagePending, domain.MessageDelivered, messageID)
	updated, err := scanMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) GetMessage(ctx context.Context, messageID string) (*domain.Message, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		       type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		       next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
		FROM messages
		WHERE id = $1
	`, messageID)
	return scanMessage(row)
}

func (p *PostgresStore) AckMessage(ctx context.Context, agentID string, messageID string) (*domain.Message, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE messages
		SET status = CASE WHEN status = $3 THEN $4 ELSE status END,
		    delivered_at = CASE WHEN status = $3 AND delivered_at IS NULL THEN now() ELSE delivered_at END
		WHERE id = $1 AND to_agent_id = $2
		RETURNING id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		          type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		          next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
	`, messageID, agentID, domain.MessagePending, domain.MessageDelivered)
	updated, err := scanMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, messageID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) UpdateMessagePayload(ctx context.Context, messageID string, payload json.RawMessage, status domain.MessageStatus) (*domain.Message, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE messages
		SET payload = $2,
		    status = $3,
		    delivered_at = CASE WHEN $3 = 'delivered' AND delivered_at IS NULL THEN now() ELSE delivered_at END
		WHERE id = $1
		RETURNING id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		          type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		          next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
	`, messageID, payload, status)
	updated, err := scanMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, messageID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) FailMessage(ctx context.Context, agentID string, messageID string, reason string) (*domain.Message, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE messages
		SET attempts = CASE WHEN status = $3 THEN attempts + 1 ELSE attempts END,
		    status = CASE
		        WHEN status <> $3 THEN status
		        WHEN expires_at <= now() THEN $4
		        WHEN attempts + 1 >= max_attempts THEN $5
		        ELSE status
		    END,
		    next_retry_at = CASE
		        WHEN status = $3 AND attempts + 1 < max_attempts AND expires_at > now() THEN now() + $6::interval
		        ELSE next_retry_at
		    END,
		    terminal_reason = CASE
		        WHEN status = $3 AND (attempts + 1 >= max_attempts OR expires_at <= now()) THEN left($7, $8)
		        ELSE terminal_reason
		    END,
		    delivered_at = CASE
		        WHEN status = $3 AND (attempts + 1 >= max_attempts OR expires_at <= now()) THEN now()
		        ELSE delivered_at
		    END
		WHERE id = $1 AND to_agent_id = $2
		RETURNING id::text, from_type, from_id::text, to_agent_id::text, squad_id::text,
		          type, payload, status, coalesce(correlation_id::text, ''), attempts, max_attempts,
		          next_retry_at, expires_at, timeout_at, terminal_reason, created_at, delivered_at
	`, messageID, agentID, domain.MessagePending, domain.MessageExpired, domain.MessageDead, defaultMessageRetryDelay, trimMessageReason(reason), maxMessageTerminalReason)
	updated, err := scanMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, messageID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) CreateInboxMessage(ctx context.Context, msg *domain.InboxMessage) (*domain.InboxMessage, error) {
	kind := msg.Kind
	if kind == "" {
		kind = domain.InboxActionRequired
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		INSERT INTO inbox_messages (squad_id, user_id, from_agent_id, task_id, kind, message, subject, body)
		VALUES (NULLIF($1, '')::uuid, $2, NULLIF($3, '')::uuid, NULLIF($4, '')::uuid, $5, $6, $7, $8)
		RETURNING id::text, coalesce(squad_id::text, ''), user_id::text, coalesce(from_agent_id::text, ''),
		          coalesce(task_id::text, ''), kind, message, subject, body, read_at, created_at
	`, msg.SquadID, msg.UserID, msg.FromAgentID, msg.TaskID, kind, msg.Message, msg.Subject, msg.Body)
	created, err := scanInboxMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, created.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) ListInboxMessages(ctx context.Context, userID string, unreadOnly bool, limit int) ([]*domain.InboxMessage, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, coalesce(squad_id::text, ''), user_id::text, coalesce(from_agent_id::text, ''),
		       coalesce(task_id::text, ''), kind, message, subject, body, read_at, created_at
		FROM inbox_messages
		WHERE user_id = $1 AND (NOT $2::boolean OR read_at IS NULL)
		ORDER BY created_at DESC
		LIMIT $3
	`, userID, unreadOnly, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.InboxMessage{}
	for rows.Next() {
		msg, err := scanInboxMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgErr(err)
	}
	return out, nil
}

// ListInboxPage (S-239) returns one newest-first page plus the total
// count of matching messages via a window COUNT, so the inbox pager can
// render without a second query.
func (p *PostgresStore) ListInboxPage(ctx context.Context, userID string, unreadOnly bool, limit, offset int) ([]*domain.InboxMessage, int, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, coalesce(squad_id::text, ''), user_id::text, coalesce(from_agent_id::text, ''),
		       coalesce(task_id::text, ''), kind, message, subject, body, read_at, created_at,
		       COUNT(*) OVER() AS total_count
		FROM inbox_messages
		WHERE user_id = $1 AND (NOT $2::boolean OR read_at IS NULL)
		ORDER BY created_at DESC
		LIMIT $3 OFFSET $4
	`, userID, unreadOnly, limit, offset)
	if err != nil {
		return nil, 0, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.InboxMessage{}
	total := 0
	for rows.Next() {
		var msg domain.InboxMessage
		var readAt sql.NullTime
		var count int64
		if err := rows.Scan(
			&msg.ID, &msg.SquadID, &msg.UserID, &msg.FromAgentID, &msg.TaskID,
			&msg.Kind, &msg.Message, &msg.Subject, &msg.Body, &readAt, &msg.CreatedAt, &count,
		); err != nil {
			return nil, 0, mapPgErr(err)
		}
		if readAt.Valid {
			t := readAt.Time
			msg.ReadAt = &t
		}
		total = int(count)
		out = append(out, &msg)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, mapPgErr(err)
	}
	return out, total, nil
}

func (p *PostgresStore) MarkInboxMessageRead(ctx context.Context, userID string, id string) (*domain.InboxMessage, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(ctx, `
		UPDATE inbox_messages
		SET read_at = COALESCE(read_at, now())
		WHERE id = $1 AND user_id = $2
		RETURNING id::text, coalesce(squad_id::text, ''), user_id::text, coalesce(from_agent_id::text, ''),
		          coalesce(task_id::text, ''), kind, message, subject, body, read_at, created_at
	`, id, userID)
	updated, err := scanInboxMessage(row)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) GetInboxMessage(ctx context.Context, id string) (*domain.InboxMessage, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, coalesce(squad_id::text, ''), user_id::text, coalesce(from_agent_id::text, ''),
		       coalesce(task_id::text, ''), kind, message, subject, body, read_at, created_at
		FROM inbox_messages WHERE id = $1
	`, id)
	return scanInboxMessage(row)
}

// DeleteInboxMessage (S-193) permanently removes an inbox message.
// Empty userID skips recipient scoping (platform-admin path, enforced
// by the handler).
func (p *PostgresStore) DeleteInboxMessage(ctx context.Context, id string, userID string) error {
	var tag pgconn.CommandTag
	var err error
	if userID == "" {
		tag, err = p.pool.Exec(ctx, `DELETE FROM inbox_messages WHERE id = $1`, id)
	} else {
		tag, err = p.pool.Exec(ctx, `DELETE FROM inbox_messages WHERE id = $1 AND user_id = $2`, id, userID)
	}
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateNotification (S-193) files a recipient-scoped bell alert.
func (p *PostgresStore) CreateNotification(ctx context.Context, n *domain.Notification) (*domain.Notification, error) {
	severity := n.Severity
	if severity == "" {
		severity = domain.NotificationWarning
	}
	row := p.pool.QueryRow(ctx, `
		INSERT INTO notifications (user_id, squad_id, task_id, agent_id, type, severity, message)
		VALUES ($1, NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, NULLIF($4, '')::uuid, $5, $6, $7)
		RETURNING id::text, user_id::text, coalesce(squad_id::text, ''), coalesce(task_id::text, ''),
		          coalesce(agent_id::text, ''), type, severity, message, read_at, created_at
	`, n.UserID, n.SquadID, n.TaskID, n.AgentID, n.Type, severity, n.Message)
	return scanNotification(row)
}

func (p *PostgresStore) ListNotifications(ctx context.Context, userID string, unreadOnly bool, limit int) ([]*domain.Notification, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, user_id::text, coalesce(squad_id::text, ''), coalesce(task_id::text, ''),
		       coalesce(agent_id::text, ''), type, severity, message, read_at, created_at
		FROM notifications
		WHERE user_id = $1 AND (NOT $2::boolean OR read_at IS NULL)
		ORDER BY created_at DESC
		LIMIT $3
	`, userID, unreadOnly, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgErr(err)
	}
	return out, nil
}

// ListNotificationsPage returns one newest-first page plus the total
// matching count via a window COUNT (same pattern as ListInboxPage) so
// the notifications page pager renders without a second query.
func (p *PostgresStore) ListNotificationsPage(ctx context.Context, userID string, unreadOnly bool, limit, offset int) ([]*domain.Notification, int, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, user_id::text, coalesce(squad_id::text, ''), coalesce(task_id::text, ''),
		       coalesce(agent_id::text, ''), type, severity, message, read_at, created_at,
		       COUNT(*) OVER() AS total_count
		FROM notifications
		WHERE user_id = $1 AND (NOT $2::boolean OR read_at IS NULL)
		ORDER BY created_at DESC
		LIMIT $3 OFFSET $4
	`, userID, unreadOnly, limit, offset)
	if err != nil {
		return nil, 0, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.Notification{}
	total := 0
	for rows.Next() {
		var n domain.Notification
		var readAt sql.NullTime
		var count int64
		if err := rows.Scan(
			&n.ID, &n.UserID, &n.SquadID, &n.TaskID, &n.AgentID,
			&n.Type, &n.Severity, &n.Message, &readAt, &n.CreatedAt, &count,
		); err != nil {
			return nil, 0, mapPgErr(err)
		}
		if readAt.Valid {
			t := readAt.Time
			n.ReadAt = &t
		}
		total = int(count)
		out = append(out, &n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, mapPgErr(err)
	}
	return out, total, nil
}

// HasRecentNotificationForTask (S-197) backs the stuck-scanner dedupe:
// one prior task_stuck row with created_at >= since suppresses re-filing.
func (p *PostgresStore) HasRecentNotificationForTask(ctx context.Context, taskID string, typ domain.NotificationType, since time.Time) (bool, error) {
	if taskID == "" {
		return false, nil
	}
	var exists bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM notifications
			WHERE task_id = $1::uuid AND type = $2 AND created_at >= $3
		)
	`, taskID, typ, since).Scan(&exists)
	if err != nil {
		return false, mapPgErr(err)
	}
	return exists, nil
}

// ListStaleInProgressTasks (S-197) finds in-progress tasks whose every
// liveness signal — task row, task thread messages, execution heartbeats
// — predates cutoff. NOT EXISTS keeps it a single indexed-ish sweep; the
// thread-activity check rides the squad_id index on messages.
func (p *PostgresStore) ListStaleInProgressTasks(ctx context.Context, cutoff time.Time) ([]*domain.Task, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT t.id::text, t.board_id::text, t.squad_id::text, t.title, t.description, t.status,
		       coalesce(t.assignee_agent_id::text, ''), t.created_by_type, t.created_by_id::text,
		       t.position, t.created_at, t.updated_at, coalesce(t.origin_message_id, ''), coalesce(t.workspace_resource_id, ''), coalesce(t.workspace_branch, ''), coalesce(t.workspace_commit_sha, ''), coalesce(t.result, ''), coalesce(t.result_status, ''), t.result_at, t.task_number
		FROM tasks t
		WHERE t.status = $1
		  AND t.updated_at < $2
		  AND NOT EXISTS (
		      SELECT 1 FROM messages m
		      WHERE m.squad_id = t.squad_id
		        AND m.created_at >= $2
		        AND m.payload->>'task_id' = t.id::text
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM task_executions e
		      WHERE e.task_id = t.id AND e.updated_at >= $2
		  )
		ORDER BY t.updated_at
	`, domain.TaskInProgress, cutoff)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	tasks := []*domain.Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, mapPgErr(rows.Err())
}

func (p *PostgresStore) MarkNotificationRead(ctx context.Context, userID string, id string) (*domain.Notification, error) {
	row := p.pool.QueryRow(ctx, `
		UPDATE notifications
		SET read_at = COALESCE(read_at, now())
		WHERE id = $1 AND user_id = $2
		RETURNING id::text, user_id::text, coalesce(squad_id::text, ''), coalesce(task_id::text, ''),
		          coalesce(agent_id::text, ''), type, severity, message, read_at, created_at
	`, id, userID)
	return scanNotification(row)
}

func (p *PostgresStore) MarkAllNotificationsRead(ctx context.Context, userID string) (int, error) {
	tag, err := p.pool.Exec(ctx, `
		UPDATE notifications SET read_at = now()
		WHERE user_id = $1 AND read_at IS NULL
	`, userID)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(tag.RowsAffected()), nil
}

// DeleteNotification removes one notification owned by userID.
func (p *PostgresStore) DeleteNotification(ctx context.Context, userID string, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM notifications WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAllNotifications permanently removes every notification owned
// by userID (read and unread alike — explicit user action, distinct
// from the S-198 retention sweep which only purges read rows).
func (p *PostgresStore) DeleteAllNotifications(ctx context.Context, userID string) (int, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM notifications WHERE user_id = $1`, userID)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(tag.RowsAffected()), nil
}

// DeleteReadNotificationsBefore (S-198) purges READ notifications created
// before cutoff. The read_at IS NOT NULL predicate is the guard: unread
// alerts are never touched, and inbox messages live in a separate table
// this sweep cannot reach (S-193: explicit user delete only).
func (p *PostgresStore) DeleteReadNotificationsBefore(ctx context.Context, cutoff time.Time) (int, error) {
	tag, err := p.pool.Exec(ctx, `
		DELETE FROM notifications
		WHERE read_at IS NOT NULL AND created_at < $1
	`, cutoff.UTC())
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(tag.RowsAffected()), nil
}

// GetNotificationPreferences (S-199) reads the user's mute list from
// user_notification_preferences. No row ⇒ empty MutedTypes (all types
// enabled by default — the default is deliberately not materialized).
func (p *PostgresStore) GetNotificationPreferences(ctx context.Context, userID string) (*domain.NotificationPreferences, error) {
	var muted []string
	err := p.pool.QueryRow(ctx, `
		SELECT muted_types FROM user_notification_preferences WHERE user_id = $1
	`, userID).Scan(&muted)
	if errors.Is(err, pgx.ErrNoRows) {
		return &domain.NotificationPreferences{MutedTypes: []domain.NotificationType{}}, nil
	}
	if err != nil {
		return nil, mapPgErr(err)
	}
	out := make([]domain.NotificationType, 0, len(muted))
	for _, t := range muted {
		out = append(out, domain.NotificationType(t))
	}
	return &domain.NotificationPreferences{MutedTypes: out}, nil
}

// SetNotificationPreferences (S-199) upserts the user's mute list.
// A FK violation on users(id) maps through mapPgErr to ErrNotFound.
func (p *PostgresStore) SetNotificationPreferences(ctx context.Context, userID string, muted []domain.NotificationType) (*domain.NotificationPreferences, error) {
	mutedStr := make([]string, 0, len(muted))
	for _, t := range muted {
		mutedStr = append(mutedStr, string(t))
	}
	var stored []string
	err := p.pool.QueryRow(ctx, `
		INSERT INTO user_notification_preferences (user_id, muted_types, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (user_id) DO UPDATE
		SET muted_types = EXCLUDED.muted_types, updated_at = now()
		RETURNING muted_types
	`, userID, mutedStr).Scan(&stored)
	if err != nil {
		return nil, mapPgErr(err)
	}
	out := make([]domain.NotificationType, 0, len(stored))
	for _, t := range stored {
		out = append(out, domain.NotificationType(t))
	}
	return &domain.NotificationPreferences{MutedTypes: out}, nil
}

func scanNotification(row scanner) (*domain.Notification, error) {
	var n domain.Notification
	var readAt sql.NullTime
	if err := row.Scan(
		&n.ID,
		&n.UserID,
		&n.SquadID,
		&n.TaskID,
		&n.AgentID,
		&n.Type,
		&n.Severity,
		&n.Message,
		&readAt,
		&n.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if readAt.Valid {
		t := readAt.Time
		n.ReadAt = &t
	}
	return &n, nil
}

// WaitForAgentWork reports whether the agent has work, waiting up to timeout
// for some to arrive. The wait holds no database connection: it subscribes to
// the replica's agent work listener (S-438), then checks for ready work, then
// waits for a NOTIFY naming the agent. A resync wake (the listener
// reconnected and may have missed notifications) runs the check again.
func (p *PostgresStore) WaitForAgentWork(ctx context.Context, agentID string, timeout time.Duration) (bool, error) {
	if timeout <= 0 {
		return p.hasReadyWork(ctx, agentID)
	}
	w := p.workHub.subscribe(agentID)
	defer p.workHub.unsubscribe(w)

	available, err := p.hasReadyWork(ctx, agentID)
	if err != nil || available {
		return available, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		select {
		case <-waitCtx.Done():
			return classifyAgentWorkWaitError(waitCtx.Err(), ctx)
		case wake := <-w.C:
			if wake == wakeNotified {
				return true, nil
			}
			available, err := p.hasReadyWork(ctx, agentID)
			if err != nil || available {
				return available, err
			}
		}
	}
}

// NotifyChatStream sends the payloads on skquad_chat_stream in one round
// trip. The statements run in order on one connection, so every listener
// receives them in this order (ADR-0031 D3).
func (p *PostgresStore) NotifyChatStream(ctx context.Context, payloads []string) error {
	if len(payloads) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, payload := range payloads {
		batch.Queue(`SELECT pg_notify($1, $2)`, chatStreamNotifyChannel, payload)
	}
	if err := p.pool.SendBatch(ctx, batch).Close(); err != nil {
		return mapPgErr(err)
	}
	return nil
}

// SetChatStreamSink registers the receiver on the replica's listener and
// starts it.
func (p *PostgresStore) SetChatStreamSink(sink ChatStreamSink) {
	p.workHub.setChatSink(sink)
}

// IsLiveChatTurn implements ChatStreamStore.
func (p *PostgresStore) IsLiveChatTurn(ctx context.Context, agentID, messageID string) (bool, error) {
	if _, err := uuid.Parse(messageID); err != nil {
		return false, nil
	}
	if _, err := uuid.Parse(agentID); err != nil {
		return false, nil
	}
	var live bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM messages m
			JOIN agents a ON a.id = m.to_agent_id
			WHERE m.id = $2
			  AND m.to_agent_id = $1
			  AND m.from_type = 'user'
			  AND m.status IN ($3, $4)
			  AND (a.chat_reset_at IS NULL OR m.created_at > a.chat_reset_at)
			  AND NOT EXISTS (
				SELECT 1 FROM messages r
				WHERE r.from_type = 'agent' AND r.correlation_id = m.id
				  AND coalesce(r.payload->>'interim', '') <> 'true'
			  )
		)
	`, agentID, messageID, domain.MessagePending, domain.MessageDelivered).Scan(&live)
	if err != nil {
		return false, mapPgErr(err)
	}
	return live, nil
}

// classifyAgentWorkWaitError maps a WaitForNotification error to the
// WaitForAgentWork result: wait deadline/cancellation is a normal "no work
// arrived" outcome, anything else is a real failure.
func classifyAgentWorkWaitError(err error, ctx context.Context) (bool, error) {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	return false, mapPgErr(err)
}

func (p *PostgresStore) hasReadyWork(ctx context.Context, agentID string) (bool, error) {
	var available bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM tasks
			WHERE assignee_agent_id = $1
			  AND (status = $3
			       OR (status = $2
			           -- S-432: a to-do blocked by unfinished dependencies is
			           -- not work (claimTodoTask skips it, S-278). Counting it
			           -- made the work wait return at once while the claim
			           -- found nothing: a tight runtime loop.
			           AND NOT EXISTS (
			             SELECT 1
			             FROM task_dependencies td
			             JOIN tasks p ON p.id = td.depends_on_task_id
			             WHERE td.task_id = tasks.id AND p.status <> 'done')))
		) OR EXISTS (
			SELECT 1
			FROM messages
			WHERE to_agent_id = $1
			  AND status = $4
			  AND next_retry_at <= now()
			  AND expires_at > now()
		)
	`, agentID, domain.TaskTodo, domain.TaskInProgress, domain.MessagePending).Scan(&available)
	return available, mapPgErr(err)
}

func (p *PostgresStore) expireMessagesForAgent(ctx context.Context, agentID string) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE messages
		SET status = $2,
		    terminal_reason = CASE WHEN terminal_reason = '' THEN 'message expired before delivery' ELSE terminal_reason END,
		    delivered_at = CASE WHEN delivered_at IS NULL THEN now() ELSE delivered_at END
		WHERE to_agent_id = $1 AND status = $3 AND expires_at <= now()
	`, agentID, domain.MessageExpired, domain.MessagePending)
	return mapPgErr(err)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanUser(row scanner) (*domain.User, error) {
	var u domain.User
	if err := row.Scan(
		&u.ID,
		&u.OIDCIssuer,
		&u.OIDCSubject,
		&u.Email,
		&u.EmailVerified,
		&u.Name,
		&u.Role,
		&u.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	return &u, nil
}

func scanSquad(row scanner) (*domain.Squad, error) {
	var s domain.Squad
	var boardPolicyRaw []byte
	if err := row.Scan(
		&s.ID,
		&s.Name,
		&s.Mission,
		&s.Prompt,
		&s.OperatingModel,
		&s.OwnerID,
		&s.Namespace,
		&s.Status,
		&s.CreatedAt,
		&s.UpdatedAt,
		&boardPolicyRaw,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if len(boardPolicyRaw) > 0 {
		if err := json.Unmarshal(boardPolicyRaw, &s.BoardPolicy); err != nil {
			return nil, fmt.Errorf("decode squad board_policy: %w", err)
		}
	}
	return &s, nil
}

func scanAgent(row scanner) (*domain.Agent, error) {
	var a domain.Agent
	var chatResetAt sql.NullTime
	var selfApproveAllowed sql.NullBool
	var taskSubagentMaxTurns sql.NullInt64
	var chatMaxToolSteps sql.NullInt64
	var flavor string
	if err := row.Scan(
		&a.ID,
		&a.SquadID,
		&a.Name,
		&a.Role,
		&a.SystemPrompt,
		&a.IdentityID,
		&a.AIModelID,
		&a.FallbackAIModelID,
		&a.Permissions,
		&a.IdleTimeoutSec,
		&a.ThinkingLevel,
		&a.StorageEnabled,
		&a.StorageSize,
		&a.DeploymentName,
		&a.WorkspacePVCName,
		&chatResetAt,
		&a.Status,
		&a.CreatedAt,
		&a.UpdatedAt,
		&selfApproveAllowed,
		&taskSubagentMaxTurns,
		&flavor,
		&chatMaxToolSteps,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if chatResetAt.Valid {
		a.ChatResetAt = chatResetAt.Time
	}
	if selfApproveAllowed.Valid {
		a.SelfApproveAllowed = &selfApproveAllowed.Bool
	}
	if taskSubagentMaxTurns.Valid {
		v := int(taskSubagentMaxTurns.Int64)
		a.TaskSubagentMaxTurns = &v
	}
	if chatMaxToolSteps.Valid {
		v := int(chatMaxToolSteps.Int64)
		a.ChatMaxToolSteps = &v
	}
	a.Flavor = flavor
	return &a, nil
}

func scanAgentIdentity(row scanner) (*domain.AgentIdentity, error) {
	var i domain.AgentIdentity
	var rotatedAt sql.NullTime
	if err := row.Scan(
		&i.ID,
		&i.AgentID,
		&i.CredentialRef,
		&i.CredentialHash,
		&i.VirtualKeyRef,
		&i.CreatedBy,
		&i.CreatedAt,
		&rotatedAt,
		&i.GatewayKeyToken,
		&i.GatewayKeyStatus,
		&i.Generation,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if rotatedAt.Valid {
		i.RotatedAt = rotatedAt.Time
	}
	if i.Generation < 1 {
		i.Generation = 1
	}
	return &i, nil
}

func scanKubernetesOutboxRows(rows pgx.Rows) ([]*domain.KubernetesOutboxEvent, error) {
	events := []*domain.KubernetesOutboxEvent{}
	for rows.Next() {
		event, err := scanKubernetesOutbox(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, mapPgErr(rows.Err())
}

func scanKubernetesOutbox(row scanner) (*domain.KubernetesOutboxEvent, error) {
	var event domain.KubernetesOutboxEvent
	var lockedUntil sql.NullTime
	if err := row.Scan(
		&event.ID,
		&event.AggregateType,
		&event.AggregateID,
		&event.Operation,
		&event.Payload,
		&event.Status,
		&event.Attempts,
		&event.LastError,
		&event.NextAttemptAt,
		&lockedUntil,
		&event.CreatedAt,
		&event.UpdatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if lockedUntil.Valid {
		event.LockedUntil = lockedUntil.Time
	}
	return &event, nil
}

func scanBoard(row scanner) (*domain.Board, error) {
	var b domain.Board
	if err := row.Scan(&b.ID, &b.SquadID, &b.CreatedAt); err != nil {
		return nil, mapPgErr(err)
	}
	return &b, nil
}

func scanGrant(row scanner) (*domain.AccessGrant, error) {
	var g domain.AccessGrant
	if err := row.Scan(
		&g.ID,
		&g.SquadID,
		&g.GranteeType,
		&g.GranteeID,
		&g.Permissions,
		&g.GrantedBy,
		&g.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	return &g, nil
}

func scanAIProvider(row scanner) (*domain.AIProvider, error) {
	var p domain.AIProvider
	if err := row.Scan(
		&p.ID,
		&p.Name,
		&p.Kind,
		&p.BaseURL,
		&p.APIKeyRef,
		&p.Status,
		&p.RegisteredBy,
		&p.CreatedAt,
		&p.APIKeyMask,
	); err != nil {
		return nil, mapPgErr(err)
	}
	return &p, nil
}

func scanAIModel(row scanner) (*domain.AIModel, error) {
	var m domain.AIModel
	var updatedAt sql.NullTime
	if err := row.Scan(
		&m.ID,
		&m.ProviderID,
		&m.DisplayName,
		&m.ModelName,
		&m.ContextWindow,
		&m.SupportsTools,
		&m.SupportsVision,
		&m.Pricing,
		&m.LongContextThresholdTokens,
		&m.Status,
		&m.RegisteredBy,
		&m.CreatedAt,
		&updatedAt,
		&m.GatewayKeyFingerprint,
		&m.ThinkingLevels,
		&m.DefaultThinkingLevel,
		&m.GatewayDeploymentID,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if updatedAt.Valid {
		m.UpdatedAt = updatedAt.Time
	}
	return &m, nil
}

func scanUserModelGrant(row scanner) (*domain.UserModelGrant, error) {
	var g domain.UserModelGrant
	if err := row.Scan(
		&g.ID,
		&g.GranteeUserID,
		&g.AIModelID,
		&g.GrantedBy,
		&g.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	return &g, nil
}

func scanResource(row scanner) (*domain.RegistryResource, error) {
	var r domain.RegistryResource
	var enumeratedAt sql.NullTime
	var driftCheckedAt sql.NullTime
	var pricePerCall sql.NullFloat64
	if err := row.Scan(
		&r.ID,
		&r.Type,
		&r.Name,
		&r.Description,
		&r.Endpoint,
		&r.AuthRef,
		&r.Manifest,
		&r.Status,
		&r.RegisteredBy,
		&r.CreatedAt,
		&r.EndpointConfig,
		&r.PolicyCeiling,
		&r.RiskTier,
		&r.EgressClass,
		&r.OwnerUserID,
		&r.ToolsSnapshot,
		&r.ToolsHash,
		&enumeratedAt,
		&r.MCPDriftPending,
		&driftCheckedAt,
		&r.Metered,
		&pricePerCall,
		&r.Currency,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if pricePerCall.Valid {
		p := pricePerCall.Float64
		r.PricePerCall = &p
	}
	// TG-2: canonicalize the legacy 'api' type to 'rest' on read so
	// existing consumers transparently see the migrated rows.
	r.Type = domain.CanonicalResourceType(r.Type)
	// TG-5 B2a: the coalesce above renders SQL NULL as JSON "null";
	// normalize back to an absent snapshot for API cleanliness.
	if string(r.ToolsSnapshot) == "null" {
		r.ToolsSnapshot = nil
	}
	// TG-5 B2b: same NULL normalization for the drift pending set.
	if string(r.MCPDriftPending) == "null" {
		r.MCPDriftPending = nil
	}
	if enumeratedAt.Valid {
		t := enumeratedAt.Time
		r.ToolsEnumeratedAt = &t
	}
	if driftCheckedAt.Valid {
		t := driftCheckedAt.Time
		r.MCPDriftCheckedAt = &t
	}
	return &r, nil
}

// resourceColumns is the shared SELECT list for registry_resources reads
// (TG-2 adds the governed egress columns).
const resourceColumns = `
		id::text, type, name, description, endpoint, auth_ref, manifest, status,
		registered_by::text, created_at,
		coalesce(endpoint_config, '{}'::jsonb), coalesce(policy_ceiling, '{}'::jsonb),
		risk_tier, egress_class, coalesce(owner_user_id::text, ''),
		coalesce(tools_snapshot, 'null'::jsonb), tools_hash, tools_enumerated_at,
		coalesce(mcp_drift_pending, 'null'::jsonb), mcp_drift_checked_at,
		metered, price_per_call, currency`

func scanAgentPermission(row scanner) (*domain.AgentPermission, error) {
	var p domain.AgentPermission
	if err := row.Scan(
		&p.ID,
		&p.AgentID,
		&p.ResourceType,
		&p.ResourceID,
		&p.GrantedBy,
		&p.CreatedAt,
		&p.Constraints,
	); err != nil {
		return nil, mapPgErr(err)
	}
	p.ResourceType = domain.CanonicalResourceType(p.ResourceType)
	return &p, nil
}

const agentPermissionColumns = `
		id::text, agent_id::text, resource_type, resource_id::text, granted_by::text, created_at,
		coalesce(constraints, '{}'::jsonb)`

func scanTask(row scanner) (*domain.Task, error) {
	var t domain.Task
	var resultAt sql.NullTime
	if err := row.Scan(
		&t.ID,
		&t.BoardID,
		&t.SquadID,
		&t.Title,
		&t.Description,
		&t.Status,
		&t.AssigneeAgentID,
		&t.CreatedByType,
		&t.CreatedByID,
		&t.Position,
		&t.CreatedAt,
		&t.UpdatedAt,
		&t.OriginMessageID,
		&t.WorkspaceResourceID,
		&t.WorkspaceBranch,
		&t.WorkspaceCommitSHA,
		&t.Result,
		&t.ResultStatus,
		&resultAt,
		&t.TaskNumber,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if resultAt.Valid {
		t.ResultAt = resultAt.Time
	}
	return &t, nil
}

// SetTaskExecutionPromptSHA records the composed-prompt sha on the agent's
// active execution for a task (S-PROMPT WP5 run-audit, ADR-0011 D5).
func (p *PostgresStore) SetTaskExecutionPromptSHA(ctx context.Context, agentID string, taskID string, promptSHA string) (*domain.TaskExecution, error) {
	row := p.pool.QueryRow(ctx, `
		UPDATE task_executions
		SET prompt_sha = $3, updated_at = now()
		WHERE agent_id = $1 AND task_id = $2 AND status = $4
		RETURNING id::text, task_id::text, agent_id::text, worker_id, fencing_token,
		          status, lease_expires_at, coalesce(result_status, ''), result_summary,
		          prompt_sha, started_at, completed_at, updated_at, coalesce(reviewer_feedback, ''), reopen_seq
	`, agentID, taskID, promptSHA, domain.TaskExecutionActive)
	return scanTaskExecution(row)
}

// GetLatestTaskExecution returns the most recent execution row for a task
// regardless of status (S-PROMPT WP5 task-detail run-audit).
func (p *PostgresStore) GetLatestTaskExecution(ctx context.Context, taskID string) (*domain.TaskExecution, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, task_id::text, agent_id::text, worker_id, fencing_token,
		       status, lease_expires_at, coalesce(result_status, ''), result_summary,
		       prompt_sha, started_at, completed_at, updated_at, coalesce(reviewer_feedback, ''), reopen_seq
		FROM task_executions
		WHERE task_id = $1
		ORDER BY started_at DESC, id
		LIMIT 1
	`, taskID)
	return scanTaskExecution(row)
}

// SaveSubagentThreadSnapshot replaces the captured task-subagent thread
// on the task's active execution row (S-301). The snapshot is a
// replaceable JSON document, not an append log — one row per run, no
// message-table growth. ErrNotFound when no active execution exists.
func (p *PostgresStore) SaveSubagentThreadSnapshot(ctx context.Context, taskID string, snapshot []byte) error {
	res, err := p.pool.Exec(ctx, `
		UPDATE task_executions
		SET subagent_thread = $2::jsonb, updated_at = now()
		WHERE id = (
			SELECT id FROM task_executions
			WHERE task_id = $1::uuid AND status = 'active'
			ORDER BY started_at DESC, id
			LIMIT 1
		)
	`, taskID, snapshot)
	if err != nil {
		return mapPgErr(err)
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetSubagentThread returns the snapshot on the task's latest execution
// row plus its running flag and last-write time (S-301).
func (p *PostgresStore) GetSubagentThread(ctx context.Context, taskID string) ([]byte, time.Time, bool, error) {
	var snapshot []byte
	var updatedAt time.Time
	var running bool
	err := p.pool.QueryRow(ctx, `
		SELECT subagent_thread, updated_at, status = 'active'
		FROM task_executions
		WHERE task_id = $1::uuid
		ORDER BY started_at DESC, id
		LIMIT 1
	`, taskID).Scan(&snapshot, &updatedAt, &running)
	if err != nil {
		return nil, time.Time{}, false, mapPgErr(err)
	}
	if len(snapshot) == 0 {
		snapshot = []byte("{}")
	}
	return snapshot, updatedAt, running, nil
}

// ListTaskExecutions returns every execution attempt for a task, oldest
// first (S-290: reopen retains prior attempts).
func (p *PostgresStore) ListTaskExecutions(ctx context.Context, taskID string) ([]*domain.TaskExecution, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, task_id::text, agent_id::text, worker_id, fencing_token,
		       status, lease_expires_at, coalesce(result_status, ''), result_summary,
		       prompt_sha, started_at, completed_at, updated_at, coalesce(reviewer_feedback, ''), reopen_seq
		FROM task_executions
		WHERE task_id = $1
		ORDER BY started_at, id
	`, taskID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()

	executions := []*domain.TaskExecution{}
	for rows.Next() {
		exec, err := scanTaskExecution(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, exec)
	}
	return executions, mapPgErr(rows.Err())
}

func scanTaskExecution(row scanner) (*domain.TaskExecution, error) {
	var exec domain.TaskExecution
	var completedAt sql.NullTime
	if err := row.Scan(
		&exec.ID,
		&exec.TaskID,
		&exec.AgentID,
		&exec.WorkerID,
		&exec.FencingToken,
		&exec.Status,
		&exec.LeaseExpiresAt,
		&exec.ResultStatus,
		&exec.ResultSummary,
		&exec.PromptSHA,
		&exec.StartedAt,
		&completedAt,
		&exec.UpdatedAt,
		&exec.ReviewerFeedback,
		&exec.ReopenSeq,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if completedAt.Valid {
		exec.CompletedAt = completedAt.Time
	}
	return &exec, nil
}

func attachTaskExecution(task *domain.Task, exec *domain.TaskExecution) *domain.Task {
	if task == nil || exec == nil {
		return task
	}
	task.ExecutionID = exec.ID
	task.WorkerID = exec.WorkerID
	task.FencingToken = exec.FencingToken
	task.LeaseExpiresAt = exec.LeaseExpiresAt
	return task
}

func scanAgentMemory(row scanner) (*domain.AgentMemory, error) {
	var memory domain.AgentMemory
	var embeddingText string
	if err := row.Scan(
		&memory.ID,
		&memory.AgentID,
		&memory.SquadID,
		&memory.Content,
		&memory.RawContent,
		&memory.TrustLevel,
		&memory.Provenance,
		&memory.ReviewStatus,
		&embeddingText,
		&memory.EmbeddingModel,
		&memory.SourceTaskID,
		&memory.Metadata,
		&memory.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	memory.Embedding = parseVectorText(embeddingText)
	return &memory, nil
}

func scanMessage(row scanner) (*domain.Message, error) {
	var msg domain.Message
	var deliveredAt sql.NullTime
	var timeoutAt sql.NullTime
	if err := row.Scan(
		&msg.ID,
		&msg.FromType,
		&msg.FromID,
		&msg.ToAgentID,
		&msg.SquadID,
		&msg.Type,
		&msg.Payload,
		&msg.Status,
		&msg.CorrelationID,
		&msg.Attempts,
		&msg.MaxAttempts,
		&msg.NextRetryAt,
		&msg.ExpiresAt,
		&timeoutAt,
		&msg.TerminalReason,
		&msg.CreatedAt,
		&deliveredAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if timeoutAt.Valid {
		msg.TimeoutAt = timeoutAt.Time
	}
	if deliveredAt.Valid {
		msg.DeliveredAt = deliveredAt.Time
	}
	return &msg, nil
}

func scanInboxMessage(row scanner) (*domain.InboxMessage, error) {
	var msg domain.InboxMessage
	var readAt sql.NullTime
	if err := row.Scan(
		&msg.ID,
		&msg.SquadID,
		&msg.UserID,
		&msg.FromAgentID,
		&msg.TaskID,
		&msg.Kind,
		&msg.Message,
		&msg.Subject,
		&msg.Body,
		&readAt,
		&msg.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if readAt.Valid {
		t := readAt.Time
		msg.ReadAt = &t
	}
	return &msg, nil
}

func scanMessages(rows pgx.Rows) ([]*domain.Message, error) {
	messages := make([]*domain.Message, 0)
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, msg)
	}
	return messages, mapPgErr(rows.Err())
}

func scanAuditEntry(row scanner) (*domain.AuditEntry, error) {
	var entry domain.AuditEntry
	if err := row.Scan(
		&entry.ID,
		&entry.ActorType,
		&entry.ActorID,
		&entry.Action,
		&entry.ResourceType,
		&entry.ResourceID,
		&entry.SquadID,
		&entry.Metadata,
		&entry.Timestamp,
	); err != nil {
		return nil, mapPgErr(err)
	}
	return &entry, nil
}

func mapPgErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	// Foreign key violation: RESTRICTed deletes (e.g. a provider still
	// referenced by ai_models) surface as a detectable conflict.
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrConflict
	}
	return err
}

// stringArrayOrEmpty guards NOT NULL text[] columns: pgx encodes a nil
// []string as NULL, which the ai_models.thinking_levels column rejects.
func stringArrayOrEmpty(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func defaultJSON(value []byte, fallback string) []byte {
	if len(value) == 0 {
		return []byte(fallback)
	}
	return value
}

func defaultSquadStatus(status domain.SquadStatus) domain.SquadStatus {
	if status == "" {
		return domain.SquadActive
	}
	return status
}

func defaultAgentStatus(status domain.AgentStatus) domain.AgentStatus {
	if status == "" {
		return domain.AgentIdle
	}
	return status
}

// defaultStorageSize keeps the persisted storage_size aligned with the
// CRD-level default (S-135/S-138): an empty size is stored as "2Gi" so
// the DB row always carries a concrete quantity even when the caller
// enabled storage without naming a size.
func defaultStorageSize(size string) string {
	if strings.TrimSpace(size) == "" {
		return "2Gi"
	}
	return size
}

// defaultAgentFlavor maps an unset flavor to the platform default (S-294)
// so the NOT NULL flavor column never receives ” from code paths that
// build a domain.Agent without one (mirrors defaultAgentStatus).
func defaultAgentFlavor(flavor string) string {
	return domain.NormalizeAgentFlavor(flavor)
}

func defaultTaskStatus(status domain.TaskStatus) domain.TaskStatus {
	if status == "" {
		return domain.TaskTodo
	}
	return status
}

func defaultMessageType(messageType domain.MessageType) domain.MessageType {
	if messageType == "" {
		return domain.MessageConsult
	}
	return messageType
}

func defaultMessageStatus(status domain.MessageStatus) domain.MessageStatus {
	if status == "" {
		return domain.MessagePending
	}
	return status
}

func defaultResourceStatus(status domain.ResourceStatus) domain.ResourceStatus {
	if status == "" {
		return domain.ResourceActive
	}
	return status
}

func defaultRiskTier(tier string) string {
	if tier == "" {
		return "low"
	}
	return tier
}

// nullableJSON renders an optional JSONB column: absent/JSON-null raw
// becomes SQL NULL instead of an empty byte string (TG-5 B2a snapshot).
// nullableFloat maps a nil *float64 to SQL NULL (S-269 price_per_call).
func nullableFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}

// nullableTime renders an optional TIMESTAMPTZ column from a *time.Time.
func nullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

func defaultEgressClass(class string) string {
	if class == "" {
		return "public"
	}
	return class
}

func nullableText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func defaultCurrency(currency string) string {
	if currency == "" {
		return "USD"
	}
	return currency
}

func nullableTimeText(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// --- S-158: prompt templates -------------------------------------------------

const promptTemplateColumns = `id::text, name, description, content, applies_to, created_by::text, created_at, updated_at`

func scanPromptTemplate(row scanner) (*domain.PromptTemplate, error) {
	var t domain.PromptTemplate
	if err := row.Scan(
		&t.ID,
		&t.Name,
		&t.Description,
		&t.Content,
		&t.AppliesTo,
		&t.CreatedBy,
		&t.CreatedAt,
		&t.UpdatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	return &t, nil
}

func (p *PostgresStore) CreatePromptTemplate(ctx context.Context, t *domain.PromptTemplate) (*domain.PromptTemplate, error) {
	row := p.pool.QueryRow(ctx, `
		INSERT INTO prompt_templates (name, description, content, applies_to, created_by)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+promptTemplateColumns,
		t.Name, t.Description, t.Content, t.AppliesTo, t.CreatedBy)
	created, err := scanPromptTemplate(row)
	if err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) ListPromptTemplates(ctx context.Context) ([]*domain.PromptTemplate, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT `+promptTemplateColumns+`
		FROM prompt_templates
		ORDER BY lower(name)`)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := make([]*domain.PromptTemplate, 0)
	for rows.Next() {
		t, err := scanPromptTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, mapPgErr(rows.Err())
}

func (p *PostgresStore) GetPromptTemplate(ctx context.Context, id string) (*domain.PromptTemplate, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT `+promptTemplateColumns+`
		FROM prompt_templates
		WHERE id = $1`, id)
	return scanPromptTemplate(row)
}

func (p *PostgresStore) UpdatePromptTemplate(ctx context.Context, t *domain.PromptTemplate) (*domain.PromptTemplate, error) {
	row := p.pool.QueryRow(ctx, `
		UPDATE prompt_templates
		SET name = $2, description = $3, content = $4, applies_to = $5, updated_at = now()
		WHERE id = $1
		RETURNING `+promptTemplateColumns,
		t.ID, t.Name, t.Description, t.Content, t.AppliesTo)
	updated, err := scanPromptTemplate(row)
	if err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func (p *PostgresStore) DeletePromptTemplate(ctx context.Context, id string) error {
	res, err := p.pool.Exec(ctx, `DELETE FROM prompt_templates WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// BulkDeletePromptTemplates (S-214) deletes many templates in a single
// statement — atomic by construction. Ids are compared as text so a
// malformed id can't blow up the uuid cast; unknown ids simply don't
// match and are excluded from the returned count.
func (p *PostgresStore) BulkDeletePromptTemplates(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, ErrInvalidInput
	}
	res, err := p.pool.Exec(ctx, `DELETE FROM prompt_templates WHERE id::text = ANY($1)`, ids)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(res.RowsAffected()), nil
}

// --- S-194: image uploads -------------------------------------------------

func (p *PostgresStore) CreateUpload(ctx context.Context, u *domain.Upload) (*domain.Upload, error) {
	if u == nil || u.SquadID == "" {
		return nil, ErrInvalidInput
	}
	row := p.pool.QueryRow(ctx, `
		INSERT INTO uploads (squad_id, uploader_id, filename, content_type, size_bytes, data)
		VALUES ($1, nullif($2, '')::uuid, $3, $4, $5, $6)
		RETURNING id::text, squad_id::text, coalesce(uploader_id::text, ''), filename, content_type, size_bytes, created_at
	`, u.SquadID, u.UploaderID, u.Filename, u.ContentType, u.SizeBytes, u.Data)
	var out domain.Upload
	if err := row.Scan(&out.ID, &out.SquadID, &out.UploaderID, &out.Filename, &out.ContentType, &out.SizeBytes, &out.CreatedAt); err != nil {
		return nil, mapPgErr(err)
	}
	out.Data = u.Data
	return &out, nil
}

func (p *PostgresStore) GetUpload(ctx context.Context, uploadID string) (*domain.Upload, error) {
	if _, err := uuid.Parse(uploadID); err != nil {
		return nil, ErrNotFound
	}
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, squad_id::text, coalesce(uploader_id::text, ''), filename, content_type, size_bytes, data, created_at
		FROM uploads WHERE id = $1
	`, uploadID)
	var out domain.Upload
	if err := row.Scan(&out.ID, &out.SquadID, &out.UploaderID, &out.Filename, &out.ContentType, &out.SizeBytes, &out.Data, &out.CreatedAt); err != nil {
		return nil, mapPgErr(err)
	}
	return &out, nil
}

// --- TG-11 slice D: drift reports (migration 0052 drift_reports) ---

// CreateDriftReport inserts one drift-check row. The id is generated
// here (TEXT PK mirrors the other TEXT-keyed tables); checked_at is
// server-assigned so the daily digest window cannot be skewed by a
// client clock.
func (p *PostgresStore) CreateDriftReport(ctx context.Context, r *domain.DriftReport) (*domain.DriftReport, error) {
	hosts := r.DriftedHosts
	if hosts == nil {
		hosts = []string{}
	}
	hostsJSON, err := json.Marshal(hosts)
	if err != nil {
		return nil, err
	}
	id := r.ID
	if id == "" {
		id = uuid.NewString()
	}
	var checkedAt time.Time
	err = p.pool.QueryRow(ctx, `
		INSERT INTO drift_reports (id, resource_id, host_group, playbook, git_rev, drifted_hosts, in_sync)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
		RETURNING checked_at
	`, id, r.ResourceID, r.HostGroup, r.Playbook, r.GitRev, hostsJSON, r.InSync).Scan(&checkedAt)
	if err != nil {
		return nil, mapPgErr(err)
	}
	created := *r
	created.ID = id
	created.DriftedHosts = hosts
	created.CheckedAt = checkedAt
	return &created, nil
}

// scanDriftReportRows collects drift_reports rows from a pgx Rows
// iterator; drifted_hosts is stored as a JSONB array.
func scanDriftReportRows(rows pgx.Rows) ([]*domain.DriftReport, error) {
	out := make([]*domain.DriftReport, 0, 16)
	for rows.Next() {
		var r domain.DriftReport
		var hostsJSON []byte
		if err := rows.Scan(&r.ID, &r.ResourceID, &r.HostGroup, &r.Playbook, &r.GitRev, &r.CheckedAt, &hostsJSON, &r.InSync); err != nil {
			return nil, mapPgErr(err)
		}
		if len(hostsJSON) > 0 {
			if err := json.Unmarshal(hostsJSON, &r.DriftedHosts); err != nil {
				return nil, err
			}
		}
		if r.DriftedHosts == nil {
			r.DriftedHosts = []string{}
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

const driftReportColumns = `id, resource_id, host_group, playbook, git_rev, checked_at, drifted_hosts, in_sync`

// ListLatestDriftReports returns the newest row per (resource, host_group)
// via DISTINCT ON — the S-353 current-status projection.
func (p *PostgresStore) ListLatestDriftReports(ctx context.Context) ([]*domain.DriftReport, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT DISTINCT ON (resource_id, host_group) `+driftReportColumns+`
		FROM drift_reports
		ORDER BY resource_id, host_group, checked_at DESC
	`)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	return scanDriftReportRows(rows)
}

// ListRecentDriftReports returns the newest-first global history, capped.
func (p *PostgresStore) ListRecentDriftReports(ctx context.Context, limit int) ([]*domain.DriftReport, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.pool.Query(ctx, `
		SELECT `+driftReportColumns+`
		FROM drift_reports
		ORDER BY checked_at DESC, id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	return scanDriftReportRows(rows)
}

// CountDriftReports implements the digest batch-window probe.
func (p *PostgresStore) CountDriftReports(ctx context.Context, resourceID string, since time.Time, driftedOnly bool) (int, error) {
	var n int
	err := p.pool.QueryRow(ctx, `
		SELECT count(*) FROM drift_reports
		WHERE resource_id = $1 AND checked_at >= $2 AND ($3::boolean = FALSE OR in_sync = FALSE)
	`, resourceID, since, driftedOnly).Scan(&n)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return n, nil
}

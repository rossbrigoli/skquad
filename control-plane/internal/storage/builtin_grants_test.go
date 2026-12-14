package storage

// S-390 (ADR-0023): per-agent built-in grants — MemoryStore and Postgres
// parity, the system-web invariant, and migration 0076.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// builtinGrantStoreUnderTest is the slice of Store these tests drive on
// both implementations.
type builtinGrantStoreUnderTest interface {
	BuiltinGrantStore
	PermissionStore
	AgentStore
	AuditStore
}

func memoryAgentForGrants(t *testing.T) (*MemoryStore, *domain.Agent) {
	t.Helper()
	ctx := context.Background()
	store := NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "grants@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "Grants", OwnerID: user.ID, Namespace: "squad-grants"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "Worker"})
	if err != nil {
		t.Fatal(err)
	}
	return store, agent
}

func holdsSystemWeb(t *testing.T, store PermissionStore, agentID string) bool {
	t.Helper()
	held, err := store.AgentHasPermission(context.Background(), agentID, domain.ResWeb, SystemWebResourceID)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func holdsWebFetch(t *testing.T, store BuiltinGrantStore, agentID string) bool {
	t.Helper()
	held, err := store.AgentHoldsBuiltinGrant(context.Background(), agentID, domain.BuiltinToolWebFetch)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func grantsETag(t *testing.T, store BuiltinGrantStore, agentID string) string {
	t.Helper()
	return domain.BuiltinGrantsETag(canonicalGrantsOf(t, store, agentID))
}

func systemWebConstraints(t *testing.T, store PermissionStore, agentID string) string {
	t.Helper()
	perms, err := store.ListAgentPermissions(context.Background(), agentID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range perms {
		if p.ResourceType == domain.ResWeb && p.ResourceID == SystemWebResourceID {
			return string(p.Constraints)
		}
	}
	t.Fatal("no system-web grant")
	return ""
}

func canonicalGrantsOf(t *testing.T, store BuiltinGrantStore, agentID string) []string {
	t.Helper()
	raw, err := store.ListAgentBuiltinGrants(context.Background(), agentID)
	if err != nil {
		t.Fatal(err)
	}
	return domain.CanonicalBuiltinGrants(raw)
}

// exerciseBuiltinGrants runs the shared contract on one store. ownerID is
// a real user id (Postgres granted_by is an FK to users).
func exerciseBuiltinGrants(t *testing.T, store builtinGrantStoreUnderTest, agentID, ownerID string) {
	t.Helper()
	ctx := context.Background()

	// Creation defaults: every group but web and shell; no system-web.
	got := canonicalGrantsOf(t, store, agentID)
	if !slices.Equal(got, domain.DefaultNewAgentBuiltinGrants()) {
		t.Fatalf("defaults = %v, want %v", got, domain.DefaultNewAgentBuiltinGrants())
	}
	if holdsSystemWeb(t, store, agentID) {
		t.Fatal("a new agent must not hold system-web")
	}
	etag := domain.BuiltinGrantsETag(got)

	// CAS: a stale etag changes nothing.
	if err := store.SetAgentBuiltinGrants(ctx, agentID, []string{"read"}, "stale", ownerID); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale etag err = %v, want ErrPreconditionFailed", err)
	}
	// Writes reject names that are not grantable.
	for _, bad := range []string{"browser", "future_tool"} {
		if err := store.SetAgentBuiltinGrants(ctx, agentID, []string{bad}, etag, ownerID); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s err = %v, want ErrInvalidInput", bad, err)
		}
	}
	if !slices.Equal(canonicalGrantsOf(t, store, agentID), got) {
		t.Fatal("refused writes must not change the set")
	}

	// Grant web_fetch → system-web follows, and the audit commits with it.
	next := append(slices.Clone(got), domain.BuiltinToolWebFetch)
	agent, err := store.GetAgent(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	auditCtx := WithPendingAudit(ctx, &domain.AuditEntry{
		ActorType: "user", ActorID: ownerID, Action: "agent_builtin_grants.set",
		ResourceType: "agent", ResourceID: agentID, SquadID: agent.SquadID, Metadata: []byte(`{}`),
	})
	if err := store.SetAgentBuiltinGrants(auditCtx, agentID, next, etag, ownerID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(canonicalGrantsOf(t, store, agentID), domain.CanonicalBuiltinGrants(next)) {
		t.Fatalf("set = %v, want %v", canonicalGrantsOf(t, store, agentID), next)
	}
	if !holdsSystemWeb(t, store, agentID) {
		t.Fatal("granting web_fetch must grant system-web")
	}
	entries, err := store.ListAudit(ctx, agent.SquadID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(entries, func(e *domain.AuditEntry) bool { return e.Action == "agent_builtin_grants.set" }) {
		t.Fatal("the pending audit entry must be written with the grant change")
	}
	held, err := store.AgentHoldsBuiltinGrant(ctx, agentID, domain.BuiltinToolWebFetch)
	if err != nil || !held {
		t.Fatalf("AgentHoldsBuiltinGrant(web_fetch) = %v, %v", held, err)
	}

	// SetAgentPermissions that leaves system-web as stored keeps it (and
	// may narrow its constraints).
	narrowed := []byte(`{"deny_domains": ["internal.example"]}`)
	if err := store.SetAgentPermissions(ctx, agentID, []domain.AgentPermission{
		{ResourceType: domain.ResWeb, ResourceID: SystemWebResourceID, GrantedBy: ownerID, Constraints: narrowed},
	}); err != nil {
		t.Fatal(err)
	}
	if !holdsSystemWeb(t, store, agentID) || !holdsWebFetch(t, store, agentID) {
		t.Fatal("an unchanged system-web keeps web_fetch and system-web")
	}

	// Revoking web_fetch parks the narrowed constraints; re-granting
	// restores them instead of widening to '{}'.
	etag = grantsETag(t, store, agentID)
	if err := store.SetAgentBuiltinGrants(ctx, agentID, domain.DefaultNewAgentBuiltinGrants(), etag, ownerID); err != nil {
		t.Fatal(err)
	}
	if holdsSystemWeb(t, store, agentID) {
		t.Fatal("revoking web_fetch must revoke system-web")
	}
	parked, err := store.ParkedSystemWebConstraints(ctx, agentID)
	if err != nil || !strings.Contains(string(parked), "internal.example") {
		t.Fatalf("parked = %s, %v; want the narrowed constraints", parked, err)
	}
	etag = grantsETag(t, store, agentID)
	if err := store.SetAgentBuiltinGrants(ctx, agentID, next, etag, ownerID); err != nil {
		t.Fatal(err)
	}
	if c := systemWebConstraints(t, store, agentID); !strings.Contains(c, "internal.example") {
		t.Fatalf("re-granted system-web constraints = %s, want the parked ones restored", c)
	}
	if parked, _ := store.ParkedSystemWebConstraints(ctx, agentID); parked != nil {
		t.Fatalf("restored constraints must leave nothing parked, got %s", parked)
	}

	// An explicit drop of system-web through SetAgentPermissions revokes
	// web_fetch with it (and parks the constraints) ...
	if err := store.SetAgentPermissions(ctx, agentID, nil); err != nil {
		t.Fatal(err)
	}
	if holdsSystemWeb(t, store, agentID) || holdsWebFetch(t, store, agentID) {
		t.Fatal("dropping system-web via SetAgentPermissions must revoke web_fetch")
	}
	if parked, _ := store.ParkedSystemWebConstraints(ctx, agentID); !strings.Contains(string(parked), "internal.example") {
		t.Fatalf("parked after explicit drop = %s", parked)
	}
	// ... and an explicit add grants web_fetch, with the request's
	// constraints winning over the parked ones.
	if err := store.SetAgentPermissions(ctx, agentID, []domain.AgentPermission{
		{ResourceType: domain.ResWeb, ResourceID: SystemWebResourceID, GrantedBy: ownerID},
	}); err != nil {
		t.Fatal(err)
	}
	if !holdsSystemWeb(t, store, agentID) || !holdsWebFetch(t, store, agentID) {
		t.Fatal("adding system-web via SetAgentPermissions must grant web_fetch")
	}
	if c := systemWebConstraints(t, store, agentID); strings.Contains(c, "internal.example") {
		t.Fatalf("explicit add constraints = %s, want the request's", c)
	}
	if parked, _ := store.ParkedSystemWebConstraints(ctx, agentID); parked != nil {
		t.Fatalf("an explicit add clears the parked constraints, got %s", parked)
	}

	// Revoke everything → system-web goes too.
	etag = grantsETag(t, store, agentID)
	if err := store.SetAgentBuiltinGrants(ctx, agentID, []string{}, etag, ownerID); err != nil {
		t.Fatal(err)
	}
	if len(canonicalGrantsOf(t, store, agentID)) != 0 {
		t.Fatal("empty set must revoke every grant")
	}
	if holdsSystemWeb(t, store, agentID) {
		t.Fatal("revoking web_fetch must revoke system-web")
	}

	if _, err := store.ListAgentBuiltinGrants(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing agent list err = %v, want ErrNotFound", err)
	}
	if err := store.SetAgentBuiltinGrants(ctx, "00000000-0000-4000-8000-000000000000", nil, etag, ownerID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing agent set err = %v, want ErrNotFound", err)
	}
}

func TestMemoryBuiltinGrants(t *testing.T) {
	t.Parallel()
	store, agent := memoryAgentForGrants(t)
	squad, err := store.GetSquad(context.Background(), agent.SquadID)
	if err != nil {
		t.Fatal(err)
	}
	exerciseBuiltinGrants(t, store, agent.ID, squad.OwnerID)
}

func TestMemoryBuiltinGrantsKeepUnknownNamesAndCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, agent := memoryAgentForGrants(t)
	store.InjectRawBuiltinGrant(agent.ID, "future_tool")
	etag := domain.BuiltinGrantsETag(domain.DefaultNewAgentBuiltinGrants())
	if err := store.SetAgentBuiltinGrants(ctx, agent.ID, []string{"read"}, etag, ""); err != nil {
		t.Fatal(err)
	}
	raw, _ := store.ListAgentBuiltinGrants(ctx, agent.ID)
	if !slices.Equal(raw, []string{"future_tool", "read"}) {
		t.Fatalf("raw = %v, want the unknown row kept", raw)
	}
	if err := store.DeleteAgent(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.builtinGrants[agent.ID]; ok {
		t.Fatal("DeleteAgent must drop the agent's grants (FK cascade parity)")
	}
}

func TestMemorySeedSystemWebFollowsWebFetch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, agent := memoryAgentForGrants(t)
	// Platform flag on must not matter: the grant decides.
	enabled := true
	if _, err := store.UpdateBuiltinTool(ctx, domain.BuiltinToolWebFetch, &enabled, nil, ""); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- store.SeedSystemWeb(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SeedSystemWeb deadlocked")
	}
	if _, err := store.GetResourceByID(ctx, SystemWebResourceID); err != nil {
		t.Fatalf("system-web resource: %v", err)
	}
	if holdsSystemWeb(t, store, agent.ID) {
		t.Fatal("an agent without web_fetch gets no system-web")
	}
	store.InjectRawBuiltinGrant(agent.ID, domain.BuiltinToolWebFetch)
	if err := store.SeedSystemWeb(ctx); err != nil {
		t.Fatal(err)
	}
	if !holdsSystemWeb(t, store, agent.ID) {
		t.Fatal("an agent holding web_fetch gets system-web")
	}
}

// --- Postgres ---------------------------------------------------------------

func TestPostgresBuiltinGrants(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()

	var nullGrantedBy int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM agent_builtin_grants WHERE agent_id = $1 AND granted_by IS NULL`, fx.agent.ID).Scan(&nullGrantedBy); err != nil {
		t.Fatal(err)
	}
	if nullGrantedBy != len(domain.DefaultNewAgentBuiltinGrants()) {
		t.Fatalf("platform-applied defaults with NULL granted_by = %d, want %d", nullGrantedBy, len(domain.DefaultNewAgentBuiltinGrants()))
	}

	drainAgentUpserts(t, store, ctx, fx.agent.ID)
	exerciseBuiltinGrants(t, store, fx.agent.ID, fx.user.ID)
	// The system-web changes re-synced the Agent CR like any grant change.
	assertPendingAgentUpsert(t, store, ctx, fx.agent.ID)
}

func TestPostgresBuiltinGrantsKeepUnknownNamesAndGrantedBy(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()
	if _, err := store.pool.Exec(ctx, `INSERT INTO agent_builtin_grants (agent_id, tool_name) VALUES ($1, 'future_tool')`, fx.agent.ID); err != nil {
		t.Fatal(err)
	}
	if got := canonicalGrantsOf(t, store, fx.agent.ID); !slices.Equal(got, domain.DefaultNewAgentBuiltinGrants()) {
		t.Fatalf("unknown stored names must be ignored on read, got %v", got)
	}
	etag := domain.BuiltinGrantsETag(domain.DefaultNewAgentBuiltinGrants())
	next := []string{domain.BuiltinToolRead, domain.BuiltinToolExec}
	if err := store.SetAgentBuiltinGrants(ctx, fx.agent.ID, next, etag, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	raw, err := store.ListAgentBuiltinGrants(ctx, fx.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(raw, []string{"exec", "future_tool", "read"}) {
		t.Fatalf("raw = %v", raw)
	}
	// read kept its platform-applied provenance; exec records the owner.
	var readBy, execBy *string
	if err := store.pool.QueryRow(ctx, `
		SELECT (SELECT granted_by::text FROM agent_builtin_grants WHERE agent_id = $1 AND tool_name = 'read'),
		       (SELECT granted_by::text FROM agent_builtin_grants WHERE agent_id = $1 AND tool_name = 'exec')
	`, fx.agent.ID).Scan(&readBy, &execBy); err != nil {
		t.Fatal(err)
	}
	if readBy != nil || execBy == nil || *execBy != fx.user.ID {
		t.Fatalf("granted_by read=%v exec=%v", readBy, execBy)
	}
}

func TestBuiltinGrantsMigrationContent(t *testing.T) {
	t.Parallel()
	sql := migrationSQL(t, "0076_agent_builtin_grants.sql")
	values := regexp.MustCompile(`\('([a-z_.]+)'\)`).FindAllStringSubmatch(sql, -1)
	var names []string
	for _, v := range values {
		names = append(names, v[1])
	}
	if !slices.Equal(names, domain.AllGrantableBuiltinTools()) {
		t.Fatalf("0076 backfill list = %v, want domain.AllGrantableBuiltinTools() = %v", names, domain.AllGrantableBuiltinTools())
	}
	// The 0076 skew-shim trigger is retired by 0086 (S-392), so its list
	// no longer has to follow the Go new-agent defaults.
	retire := migrationSQL(t, "0086_drop_builtin_grant_defaults_trigger.sql")
	for _, want := range []string{
		"DROP TRIGGER IF EXISTS agents_builtin_grant_defaults ON agents;",
		"DROP FUNCTION IF EXISTS skquad_agents_builtin_grant_defaults();",
	} {
		if !strings.Contains(retire, want) {
			t.Fatalf("0086 missing %q", want)
		}
	}
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS agent_system_web_parked",
		"CREATE TRIGGER agents_builtin_grant_defaults",
		"WHERE t.name <> 'web_fetch'",
		"CREATE TABLE IF NOT EXISTS agent_builtin_grants",
		"REFERENCES agents(id) ON DELETE CASCADE",
		"PRIMARY KEY (agent_id, tool_name)",
		"ON CONFLICT (agent_id, tool_name) DO NOTHING",
		"'736b7175-6164-4000-8000-000000000002'",
		"ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING",
		"DROP TRIGGER IF EXISTS agents_grant_system_web ON agents;",
		"DROP FUNCTION IF EXISTS skquad_agents_grant_system_web();",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("0076 missing %q", want)
		}
	}
	if regexp.MustCompile(`CHECK\s*\(`).MatchString(sql) {
		t.Fatal("0076 must not CHECK tool_name: reads tolerate unknown names")
	}
}

func migrationSQL(t *testing.T, version string) string {
	t.Helper()
	migrations, err := readMigrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version == version {
			return m.SQL
		}
	}
	t.Fatalf("migration %s not found", version)
	return ""
}

// TestPostgresBuiltinGrantsMigrationBackfill re-runs 0076 against agents
// stripped back to the pre-0076 state, in a throwaway database (the
// shared test DB is used by other packages in parallel).
func TestPostgresBuiltinGrantsMigrationBackfill(t *testing.T) {
	baseDSN := os.Getenv("SKQUAD_TEST_DATABASE_URL")
	if baseDSN == "" {
		baseDSN = os.Getenv("DATABASE_URL")
	}
	if baseDSN == "" {
		t.Skip("SKQUAD_TEST_DATABASE_URL (or DATABASE_URL) is required for Postgres store tests")
	}
	dsn := createThrowawayDB(t, baseDSN)
	t.Cleanup(func() { dropThrowawayDB(baseDSN, dsn) })

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	store, err := NewPostgresStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	fx := newPGFixture(t, store)

	var triggers int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname = 'agents_grant_system_web'`).Scan(&triggers); err != nil {
		t.Fatal(err)
	}
	if triggers != 0 {
		t.Fatal("0076 must drop the 0071 agents_grant_system_web trigger")
	}

	// With platform web_fetch ENABLED, a new agent still gets its defaults
	// and no system-web (the trigger would have granted it).
	enabled := true
	if _, err := store.UpdateBuiltinTool(ctx, domain.BuiltinToolWebFetch, &enabled, nil, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.CreateAgent(ctx, &domain.Agent{SquadID: fx.squad.ID, Name: "fresh-" + fx.agent.ID[:8], Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	if got := canonicalGrantsOf(t, store, fresh.ID); !slices.Equal(got, domain.DefaultNewAgentBuiltinGrants()) {
		t.Fatalf("new agent grants = %v", got)
	}
	if holdsSystemWeb(t, store, fresh.ID) {
		t.Fatal("a new agent must not get system-web with web_fetch platform-enabled")
	}

	// S-392: 0086 retired the 0076 skew-shim trigger and its function, so
	// an agent row inserted without Go (the way a pre-0076 image did) gets
	// no grants: CreateAgent is the only place defaults are decided.
	for _, q := range []string{
		`SELECT count(*) FROM pg_trigger WHERE tgname = 'agents_builtin_grant_defaults'`,
		`SELECT count(*) FROM pg_proc WHERE proname = 'skquad_agents_builtin_grant_defaults'`,
	} {
		var n int
		if err := store.pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("0086 must drop the skew shim: %s = %d", q, n)
		}
	}
	var rawAgent string
	if err := store.pool.QueryRow(ctx, `
		INSERT INTO agents (squad_id, name, status) VALUES ($1, $2, 'idle') RETURNING id::text
	`, fx.squad.ID, "raw-insert-"+fx.agent.ID[:8]).Scan(&rawAgent); err != nil {
		t.Fatal(err)
	}
	if got := canonicalGrantsOf(t, store, rawAgent); len(got) != 0 {
		t.Fatalf("an agent inserted without CreateAgent got grants %v; the trigger must be gone", got)
	}

	// Backfill cases, re-running 0076 against agents stripped back to
	// their pre-0076 state:
	//   kept    — flag on, holds system-web (narrowed)  → web_fetch, row kept
	//   revoked — flag on, no system-web (owner revoked) → no web_fetch
	//   flagOff — flag off, no system-web                → web_fetch + system-web
	mkAgent := func(name string) string {
		a, err := store.CreateAgent(ctx, &domain.Agent{SquadID: fx.squad.ID, Name: name + "-" + fx.agent.ID[:8], Status: domain.AgentIdle})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	kept, revoked, flagOff := fx.agent.ID, mkAgent("revoked"), mkAgent("flagoff")
	strip := func(ids ...string) {
		for _, id := range ids {
			if _, err := store.pool.Exec(ctx, `DELETE FROM agent_builtin_grants WHERE agent_id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := store.pool.Exec(ctx, `DELETE FROM agent_permissions WHERE agent_id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	rerun := func() {
		sql := migrationSQL(t, "0076_agent_builtin_grants.sql")
		for i := 0; i < 2; i++ { // idempotent
			if _, err := store.pool.Exec(ctx, sql); err != nil {
				t.Fatalf("re-run 0076 (%d): %v", i, err)
			}
		}
	}
	strip(kept, revoked)
	if _, err := store.pool.Exec(ctx, `
		INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
		VALUES ($1, 'web', $2, $3, '{"deny_domains": ["internal.example"]}')
	`, kept, SystemWebResourceID, SystemWebUserID); err != nil {
		t.Fatal(err)
	}
	rerun() // platform web_fetch is ENABLED (set above)

	var total, nullBy int
	if err := store.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE granted_by IS NULL)
		FROM agent_builtin_grants WHERE agent_id = $1
	`, kept).Scan(&total, &nullBy); err != nil {
		t.Fatal(err)
	}
	if total != len(domain.AllGrantableBuiltinTools()) || nullBy != total {
		t.Fatalf("backfill rows = %d (NULL granted_by %d), want %d all NULL", total, nullBy, len(domain.AllGrantableBuiltinTools()))
	}
	if got := canonicalGrantsOf(t, store, kept); !slices.Equal(got, domain.AllGrantableBuiltinTools()) {
		t.Fatalf("backfilled set = %v", got)
	}
	if c := systemWebConstraints(t, store, kept); !strings.Contains(c, "internal.example") {
		t.Fatalf("an existing system-web row keeps its constraints, got %s", c)
	}
	wantNoWebFetch := slices.DeleteFunc(domain.AllGrantableBuiltinTools(), func(n string) bool { return n == domain.BuiltinToolWebFetch })
	if got := canonicalGrantsOf(t, store, revoked); !slices.Equal(got, wantNoWebFetch) {
		t.Fatalf("owner-revoked agent backfill = %v, want everything but web_fetch", got)
	}
	if holdsSystemWeb(t, store, revoked) {
		t.Fatal("the backfill must not undo an owner's system-web revocation")
	}

	disabled := false
	if _, err := store.UpdateBuiltinTool(ctx, domain.BuiltinToolWebFetch, &disabled, nil, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	strip(flagOff)
	rerun()
	if got := canonicalGrantsOf(t, store, flagOff); !slices.Equal(got, domain.AllGrantableBuiltinTools()) {
		t.Fatalf("flag-off backfill = %v, want every grantable tool", got)
	}
	if !holdsSystemWeb(t, store, flagOff) {
		t.Fatal("with the flag off the backfill grants web_fetch and system-web follows")
	}
}

func createThrowawayDB(t *testing.T, baseDSN string) string {
	t.Helper()
	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("s390_test_%d", time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE DATABASE "`+name+`"`); err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func dropThrowawayDB(baseDSN, dsn string) {
	u, err := url.Parse(dsn)
	if err != nil {
		return
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, baseDSN)
	if err != nil {
		return
	}
	defer pool.Close()
	_, _ = pool.Exec(ctx, `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`)
}

// TestPostgresAgentLockAllowsFKInserts pins lockAgentTx's lock mode: while
// SetAgentPermissions/SetAgentBuiltinGrants hold the agent row lock, an FK
// insert referencing the agent (here GrantAgentPermission's
// agent_permissions insert) must not block on it. FOR UPDATE conflicts
// with the FK check's FOR KEY SHARE and deadlocked PUT /permissions
// against a concurrent grant-request approval; FOR NO KEY UPDATE does not.
func TestPostgresAgentLockAllowsFKInserts(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()

	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := lockAgentTx(ctx, tx, fx.agent.ID); err != nil {
		t.Fatal(err)
	}

	insertCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := store.pool.Exec(insertCtx, `
		INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
		VALUES ($1, 'web', $2, $3, '{}')
		ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING
	`, fx.agent.ID, SystemWebResourceID, SystemWebUserID); err != nil {
		t.Fatalf("an FK insert referencing the locked agent blocked or failed: %v", err)
	}
	// The lock still serialises the two grant writers against each other.
	tx2, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback(ctx)
	if _, err := tx2.Exec(ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
		t.Fatal(err)
	}
	if err := lockAgentTx(ctx, tx2, fx.agent.ID); err == nil {
		t.Fatal("a second lockAgentTx must wait for the first")
	}
}

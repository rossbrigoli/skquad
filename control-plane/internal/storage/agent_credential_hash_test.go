package storage

// S-361: AgentCredentialHashExists lets dev auth mode recognise an agent
// bearer sent without its agent-id header. Memory and Postgres must agree.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type credentialHashStore interface {
	UserStore
	SquadStore
	AgentStore
}

func assertAgentCredentialHashExists(t *testing.T, store credentialHashStore) {
	t.Helper()
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	user, err := store.UpsertUser(ctx, &domain.User{
		OIDCIssuer: "https://issuer.skquad.test", OIDCSubject: "s361-" + tag,
		Email: "s361-" + tag + "@example.test", Name: "S-361",
	})
	if err != nil {
		t.Fatalf("upsert user: %v", err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "s361-" + tag, OwnerID: user.ID, Status: domain.SquadActive})
	if err != nil {
		t.Fatalf("create squad: %v", err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "s361-" + tag, Status: domain.AgentIdle})
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}

	check := func(hash string, want bool) {
		t.Helper()
		got, err := store.AgentCredentialHashExists(ctx, hash)
		if err != nil {
			t.Fatalf("AgentCredentialHashExists(%q): %v", hash, err)
		}
		if got != want {
			t.Fatalf("AgentCredentialHashExists(%q) = %v, want %v", hash, got, want)
		}
	}

	check("s361-hash-"+tag, false)
	if _, err := store.CreateAgentIdentity(ctx, &domain.AgentIdentity{
		AgentID: agent.ID, CredentialRef: "secret/s361-" + tag, CredentialHash: "s361-hash-" + tag, CreatedBy: user.ID,
	}); err != nil {
		t.Fatalf("create identity: %v", err)
	}
	check("s361-hash-"+tag, true)
	check("s361-other-"+tag, false)
	// An empty hash never matches, even when some identity has none.
	check("", false)

	if _, err := store.RotateAgentIdentity(ctx, agent.ID, "secret/s361-rot-"+tag, "s361-hash2-"+tag, ""); err != nil {
		t.Fatalf("rotate identity: %v", err)
	}
	check("s361-hash-"+tag, false)
	check("s361-hash2-"+tag, true)
}

func TestMemoryAgentCredentialHashExists(t *testing.T) {
	assertAgentCredentialHashExists(t, NewMemoryStore())
}

func TestPostgresAgentCredentialHashExists(t *testing.T) {
	assertAgentCredentialHashExists(t, postgresTestStore(t))
}

// S-394: the dev-auth credential lookup can use the partial index from
// migration 0084, also with a generic plan (the parameter is unknown, so
// only the query's own non-empty check proves the index predicate). Seq scans are
// switched off for the check because the test table is tiny.
func TestPostgresAgentCredentialHashLookupUsesPartialIndex(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, stmt := range []string{
		"SET LOCAL enable_seqscan = off",
		"SET LOCAL plan_cache_mode = force_generic_plan",
		"PREPARE s394_lookup(text) AS " + agentCredentialHashExistsSQL,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	defer func() { _, _ = tx.Exec(ctx, "DEALLOCATE s394_lookup") }()
	rows, err := tx.Query(ctx, "EXPLAIN EXECUTE s394_lookup('s394-probe')")
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan = append(plan, line)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "agent_identities_credential_hash_idx") {
		t.Fatalf("lookup plan does not use agent_identities_credential_hash_idx:\n%s", strings.Join(plan, "\n"))
	}
}

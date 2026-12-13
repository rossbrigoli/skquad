package storage

// S-361: AgentCredentialHashExists lets dev auth mode recognise an agent
// bearer sent without its agent-id header. Memory and Postgres must agree.

import (
	"context"
	"fmt"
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

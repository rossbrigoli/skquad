package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-385: SetAgentPermissionsIfMatch refuses a stale version under the
// agent row lock and writes its pending audit only with the grant write.
func TestPostgresSetAgentPermissionsIfMatch(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()
	webGrant := []domain.AgentPermission{{ResourceType: domain.ResWeb, ResourceID: SystemWebResourceID, GrantedBy: fx.user.ID}}

	before, err := store.ListAgentPermissions(ctx, fx.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	etag := domain.AgentPermissionsETag(before)
	audit := func(action string) context.Context {
		return WithPendingAudit(ctx, &domain.AuditEntry{
			ActorType: "user", ActorID: fx.user.ID, Action: action,
			ResourceType: "agent", ResourceID: fx.agent.ID, SquadID: fx.squad.ID,
		})
	}
	countAudit := func(action string) int {
		all, err := store.ListAudit(ctx, fx.squad.ID, 500)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, a := range all {
			if a.Action == action {
				n++
			}
		}
		return n
	}

	stale := func(string) bool { return false }
	err = store.SetAgentPermissionsIfMatch(audit("s385.refused"), fx.agent.ID, webGrant, stale)
	if !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale version: err = %v, want ErrPreconditionFailed", err)
	}
	if n := countAudit("s385.refused"); n != 0 {
		t.Fatalf("refused write left %d audit rows", n)
	}
	after, _ := store.ListAgentPermissions(ctx, fx.agent.ID)
	if domain.AgentPermissionsETag(after) != etag {
		t.Fatal("refused write changed the grant set")
	}

	var seen string
	match := func(cur string) bool { seen = cur; return cur == etag }
	if err := store.SetAgentPermissionsIfMatch(audit("s385.applied"), fx.agent.ID, webGrant, match); err != nil {
		t.Fatalf("current version: %v", err)
	}
	if seen != etag {
		t.Fatalf("check saw %q, want the stored set's %q", seen, etag)
	}
	if n := countAudit("s385.applied"); n != 1 {
		t.Fatalf("applied write audit rows = %d, want 1", n)
	}
	held, err := store.AgentHasPermission(ctx, fx.agent.ID, domain.ResWeb, SystemWebResourceID)
	if err != nil || !held {
		t.Fatalf("web grant held = %v (%v), want true", held, err)
	}
	// The version the check saw is the one GET answers.
	got, _ := store.ListAgentPermissions(ctx, fx.agent.ID)
	if err := store.SetAgentPermissionsIfMatch(ctx, fx.agent.ID, webGrant, func(cur string) bool { return cur == domain.AgentPermissionsETag(got) }); err != nil {
		t.Fatalf("version from ListAgentPermissions: %v", err)
	}
}

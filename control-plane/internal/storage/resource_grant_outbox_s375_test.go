package storage

import (
	"context"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-375: grant-derived Agent CR fields (workspaceSecrets, the per-agent
// browser) depend on grant rows AND on the granted resource's status and
// config. Every path that changes either must enqueue upsert_agent for the
// affected agents, not only SetAgentPermissions.

type outboxLister interface {
	ListKubernetesOutbox(ctx context.Context, status domain.KubernetesOutboxStatus, limit int) ([]*domain.KubernetesOutboxEvent, error)
	MarkKubernetesOutboxApplied(ctx context.Context, id string) error
}

func pendingUpserts(t *testing.T, store outboxLister, agentID string) int {
	t.Helper()
	events, err := store.ListKubernetesOutbox(context.Background(), domain.KubernetesOutboxPending, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.AggregateID == agentID && e.Operation == domain.KubernetesOpUpsertAgent {
			n++
		}
	}
	return n
}

func drainUpserts(t *testing.T, store outboxLister, agentIDs ...string) {
	t.Helper()
	events, err := store.ListKubernetesOutbox(context.Background(), domain.KubernetesOutboxPending, 1000)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, id := range agentIDs {
		want[id] = true
	}
	for _, e := range events {
		if want[e.AggregateID] {
			if err := store.MarkKubernetesOutboxApplied(context.Background(), e.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

type fanoutFixture struct {
	user               *domain.User
	granted, bystander *domain.Agent
}

// runResourceGrantFanout exercises every grant/resource mutation against one
// store. `fx` supplies two agents of one squad; only `granted` holds grants.
func runResourceGrantFanout(t *testing.T, store Store, fx fanoutFixture, tag string) {
	ctx := context.Background()
	newResource := func(name string) *domain.RegistryResource {
		r, err := store.CreateResource(ctx, &domain.RegistryResource{
			Type:           domain.ResMCP,
			Name:           name + "-" + tag,
			Manifest:       []byte(`{}`),
			EndpointConfig: []byte(`{"driver":"browser","url":"http://browser.invalid:8090"}`),
			Status:         domain.ResourceActive,
			RegisteredBy:   fx.user.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	grant := func(r *domain.RegistryResource) {
		if err := store.GrantAgentPermission(ctx, &domain.AgentPermission{
			AgentID: fx.granted.ID, ResourceType: domain.ResMCP, ResourceID: r.ID, GrantedBy: fx.user.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(step string, granted, bystander int) {
		t.Helper()
		if got := pendingUpserts(t, store, fx.granted.ID); got != granted {
			t.Fatalf("%s: granted agent pending upserts = %d, want %d", step, got, granted)
		}
		if got := pendingUpserts(t, store, fx.bystander.ID); got != bystander {
			t.Fatalf("%s: bystander pending upserts = %d, want %d", step, got, bystander)
		}
		drainUpserts(t, store, fx.granted.ID, fx.bystander.ID)
	}
	drainUpserts(t, store, fx.granted.ID, fx.bystander.ID)

	res := newResource("browser-a")
	expect("create resource (no grants yet)", 0, 0)

	grant(res)
	expect("grant-request approval", 1, 0)
	grant(res)
	expect("duplicate grant is a no-op", 0, 0)

	// A metadata-only edit (description, the drift scan's tool hash) does
	// not touch grant-derived CR fields and must not re-sync the grantees.
	res.Description = "changed"
	res.ToolsHash = "hash-2"
	updated, err := store.UpdateResource(ctx, res)
	if err != nil {
		t.Fatal(err)
	}
	expect("metadata-only resource update", 0, 0)

	// The same JSON with other key order and spacing is not a change.
	updated.EndpointConfig = []byte(`{ "url": "http://browser.invalid:8090", "driver": "browser" }`)
	if updated, err = store.UpdateResource(ctx, updated); err != nil {
		t.Fatal(err)
	}
	expect("reordered endpoint_config", 0, 0)

	// Turning the resource into a plain MCP server changes browser-ness.
	updated.EndpointConfig = []byte(`{"url":"http://browser.invalid:8090"}`)
	if _, err := store.UpdateResource(ctx, updated); err != nil {
		t.Fatal(err)
	}
	expect("endpoint_config update", 1, 0)

	if err := store.DeprecateResource(ctx, domain.ResMCP, res.ID); err != nil {
		t.Fatal(err)
	}
	expect("resource deprecate", 1, 0)

	if err := store.RevokeAgentPermission(ctx, fx.granted.ID, domain.ResMCP, res.ID); err != nil {
		t.Fatal(err)
	}
	expect("revoke", 1, 0)
	if err := store.RevokeAgentPermission(ctx, fx.granted.ID, domain.ResMCP, res.ID); err != nil {
		t.Fatal(err)
	}
	expect("revoking a missing grant is a no-op", 0, 0)

	res2 := newResource("browser-b")
	grant(res2)
	drainUpserts(t, store, fx.granted.ID, fx.bystander.ID)
	if err := store.DeleteResource(ctx, domain.ResMCP, res2.ID); err != nil {
		t.Fatal(err)
	}
	expect("resource delete", 1, 0)
	perms, err := store.ListAgentPermissions(ctx, fx.granted.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range perms {
		if p.ResourceID == res2.ID {
			t.Fatalf("grant on deleted resource survived")
		}
	}
}

func TestMemoryResourceAndGrantChangesResyncAgents(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "fanout@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "Fanout", OwnerID: user.ID, Namespace: "squad-fanout"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "Granted"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "Bystander"})
	if err != nil {
		t.Fatal(err)
	}
	runResourceGrantFanout(t, store, fanoutFixture{user: user, granted: a, bystander: b}, "mem")

	// Unknown agents still report NotFound.
	if err := store.GrantAgentPermission(ctx, &domain.AgentPermission{AgentID: "missing", ResourceType: domain.ResMCP, ResourceID: "x"}); err != ErrNotFound {
		t.Fatalf("grant for missing agent err = %v, want ErrNotFound", err)
	}
}

func TestPostgresResourceAndGrantChangesResyncAgents(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()
	other, err := store.CreateAgent(ctx, &domain.Agent{SquadID: fx.squad.ID, Name: "Bystander-" + fx.agent.ID[:8]})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DeleteAgent(context.Background(), other.ID) })
	runResourceGrantFanout(t, store, fanoutFixture{user: fx.user, granted: fx.agent, bystander: other}, fx.agent.ID[:8])
}

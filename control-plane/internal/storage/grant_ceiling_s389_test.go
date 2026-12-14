package storage

// S-389: grant writes and ceiling updates serialize on the resource row,
// and each re-checks the other's state under the lock.

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	s389Wide   = `{"methods":["GET","POST"],"egress_class":"public"}`
	s389Narrow = `{"methods":["GET"],"egress_class":"public"}`
	s389Post   = `{"methods":["POST"]}`
)

type grantCeilingFixture struct {
	store   Store
	user    *domain.User
	agentID string
	tag     string
}

func (fx grantCeilingFixture) restResource(t *testing.T, ceiling string) *domain.RegistryResource {
	t.Helper()
	r, err := fx.store.CreateResource(context.Background(), &domain.RegistryResource{
		Type: domain.ResRest, Name: "s389-" + fx.tag + "-" + time.Now().Format("150405.000000000"),
		Manifest: []byte(`{}`), EndpointConfig: []byte(`{}`), PolicyCeiling: []byte(ceiling),
		Status: domain.ResourceActive, RegisteredBy: fx.user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.store.DeleteResource(context.Background(), domain.ResRest, r.ID) })
	return r
}

func (fx grantCeilingFixture) perm(r *domain.RegistryResource, constraints string) domain.AgentPermission {
	p := domain.AgentPermission{AgentID: fx.agentID, ResourceType: r.Type, ResourceID: r.ID, GrantedBy: fx.user.ID}
	if constraints != "" {
		p.Constraints = []byte(constraints)
	}
	return p
}

func wantGrantCeilingError(t *testing.T, err error, resourceID string) {
	t.Helper()
	var ce *GrantCeilingError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *GrantCeilingError", err)
	}
	if ce.ResourceID != resourceID || len(ce.Violations) == 0 || ce.Violations[0].Field != "constraints.methods" {
		t.Fatalf("GrantCeilingError = %+v", ce)
	}
}

func wantCeilingConflicts(t *testing.T, err error, agentID string) {
	t.Helper()
	var ce *CeilingConflictsError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *CeilingConflictsError", err)
	}
	if len(ce.Conflicts) != 1 || ce.Conflicts[0].AgentID != agentID || ce.Conflicts[0].GrantID == "" {
		t.Fatalf("conflicts = %+v", ce.Conflicts)
	}
}

// runGrantCeilingChecks covers the store-level checks on one store.
func runGrantCeilingChecks(t *testing.T, fx grantCeilingFixture) {
	ctx := context.Background()
	s := fx.store

	// A grant wider than the stored ceiling is refused by both writers.
	narrow := fx.restResource(t, s389Narrow)
	wantGrantCeilingError(t, s.SetAgentPermissions(ctx, fx.agentID, []domain.AgentPermission{fx.perm(narrow, s389Post)}), narrow.ID)
	p := fx.perm(narrow, s389Post)
	wantGrantCeilingError(t, s.GrantAgentPermission(ctx, &p), narrow.ID)
	if perms, _ := s.ListPermissionsByResource(ctx, domain.ResRest, narrow.ID); len(perms) != 0 {
		t.Fatalf("refused grant was written: %+v", perms)
	}
	// Inside the ceiling, or no constraints (inherits it): written.
	if err := s.SetAgentPermissions(ctx, fx.agentID, []domain.AgentPermission{fx.perm(narrow, `{"methods":["GET"]}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentPermissions(ctx, fx.agentID, []domain.AgentPermission{fx.perm(narrow, "")}); err != nil {
		t.Fatal(err)
	}

	// A ceiling update that an existing grant exceeds is refused by
	// UpdateResourceCheckingGrants and nothing is written; UpdateResource
	// (the drift rewrite) does not check.
	wide := fx.restResource(t, s389Wide)
	if err := s.SetAgentPermissions(ctx, fx.agentID, []domain.AgentPermission{fx.perm(wide, s389Post)}); err != nil {
		t.Fatal(err)
	}
	next := *wide
	next.PolicyCeiling = []byte(s389Narrow)
	_, err := s.UpdateResourceCheckingGrants(ctx, &next)
	wantCeilingConflicts(t, err, fx.agentID)
	stored, err := s.GetResource(ctx, domain.ResRest, wide.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored.PolicyCeiling), "POST") {
		t.Fatalf("refused ceiling was written: %s", stored.PolicyCeiling)
	}
	if _, err := s.UpdateResource(ctx, &next); err != nil {
		t.Fatalf("unchecked update: %v", err)
	}

	// The test-only opt-out plants a row the check would refuse.
	if err := s.SetAgentPermissions(WithUncheckedGrantWrites(ctx), fx.agentID, []domain.AgentPermission{fx.perm(narrow, s389Post)}); err != nil {
		t.Fatalf("unchecked write: %v", err)
	}
	// A grant whose resource row is missing is not the store's check.
	missing := domain.RegistryResource{Type: domain.ResRest, ID: "00000000-0000-4000-8000-0000000003a9"}
	if err := s.SetAgentPermissions(ctx, fx.agentID, []domain.AgentPermission{fx.perm(&missing, s389Post)}); err != nil {
		t.Fatalf("grant on a missing resource: %v", err)
	}
	if err := s.SetAgentPermissions(ctx, fx.agentID, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryGrantCeilingChecks(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "s389@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "S389", OwnerID: user.ID, Namespace: "squad-s389"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "s389"})
	if err != nil {
		t.Fatal(err)
	}
	runGrantCeilingChecks(t, grantCeilingFixture{store: store, user: user, agentID: agent.ID, tag: "mem"})
}

func TestPostgresGrantCeilingChecks(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	runGrantCeilingChecks(t, grantCeilingFixture{store: store, user: fx.user, agentID: fx.agent.ID, tag: fx.agent.ID[:8]})
}

// waitBlocked runs fn in a goroutine and checks it is still blocked
// after a short wait. The returned func waits for fn's result.
func waitBlocked(t *testing.T, fn func() error) func() error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		t.Fatalf("write did not wait for the resource row lock (err = %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	return func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("write still blocked after the lock holder committed")
			return nil
		}
	}
}

// A grant write that starts while a ceiling update holds the row waits
// for it and then checks against the new ceiling.
func TestPostgresGrantWriteWaitsForCeilingUpdate(t *testing.T) {
	store := postgresTestStore(t)
	pg := newPGFixture(t, store)
	fx := grantCeilingFixture{store: store, user: pg.user, agentID: pg.agent.ID, tag: pg.agent.ID[:8] + "a"}
	ctx := context.Background()
	res := fx.restResource(t, s389Wide)

	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM registry_resources WHERE id = $1 FOR UPDATE`, res.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE registry_resources SET policy_ceiling = $2 WHERE id = $1`, res.ID, s389Narrow); err != nil {
		t.Fatal(err)
	}
	// Valid against the ceiling it could read now, not the one committing.
	result := waitBlocked(t, func() error {
		return store.SetAgentPermissions(ctx, fx.agentID, []domain.AgentPermission{fx.perm(res, s389Post)})
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantGrantCeilingError(t, result(), res.ID)
}

// A ceiling update that starts while a grant write holds the row waits
// for it and then sees the new grant.
func TestPostgresCeilingUpdateWaitsForGrantWrite(t *testing.T) {
	store := postgresTestStore(t)
	pg := newPGFixture(t, store)
	fx := grantCeilingFixture{store: store, user: pg.user, agentID: pg.agent.ID, tag: pg.agent.ID[:8] + "b"}
	ctx := context.Background()
	res := fx.restResource(t, s389Wide)

	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// The same lock and insert checkGrantCeilingsTx and SetAgentPermissions take.
	if err := checkGrantCeilingsTx(ctx, tx, []domain.AgentPermission{fx.perm(res, s389Post)}); err != nil {
		t.Fatal(err)
	}
	if err := replaceAgentPermissionsTx(ctx, tx, fx.agentID, []domain.AgentPermission{fx.perm(res, s389Post)}); err != nil {
		t.Fatal(err)
	}
	next := *res
	next.PolicyCeiling = []byte(s389Narrow)
	result := waitBlocked(t, func() error {
		_, err := store.UpdateResourceCheckingGrants(ctx, &next)
		return err
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantCeilingConflicts(t, result(), fx.agentID)
	t.Cleanup(func() { _ = store.SetAgentPermissions(context.Background(), fx.agentID, nil) })
}

// WithUncheckedGrantWrites is for tests only: no production file of the
// control plane may call it.
func TestUncheckedGrantWritesOnlyInTests(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if filepath.Base(path) == "grant_ceiling.go" {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "WithUncheckedGrantWrites" {
				t.Errorf("%s uses WithUncheckedGrantWrites outside a test", fset.Position(id.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

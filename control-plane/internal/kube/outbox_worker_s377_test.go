package kube

import (
	"context"
	"errors"
	"testing"

	dto "github.com/prometheus/client_model/go"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// S-377: an upsert for a squad/agent whose row is gone must be applied as
// a delete, never as a write that recreates the CR.

func s377Fixture(t *testing.T) (*storage.MemoryStore, *domain.Squad, *domain.Agent) {
	t.Helper()
	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "owner@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "S377", OwnerID: user.ID, Namespace: "squad-s377"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "Worker"})
	if err != nil {
		t.Fatal(err)
	}
	return store, squad, agent
}

// The lab case (2026-09-29): agent create, then create-rollback deleted
// the row; the upsert was applied after the delete and recreated the CR.
// Here the upsert is applied while the row is already gone.
func TestOutboxStaleAgentUpsertAppliedAsDelete(t *testing.T) {
	ctx := context.Background()
	store, squad, agent := s377Fixture(t)
	if err := store.DeleteAgent(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	before := staleConverted(t)

	writer := &fakeOutboxWriter{}
	if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil {
		t.Fatal(err)
	}
	for _, op := range writer.ops {
		if op == "upsert-agent:"+agent.ID {
			t.Fatalf("ops = %#v: a deleted agent's CR was written", writer.ops)
		}
	}
	want := []string{"upsert-squad:" + squad.ID, "delete-agent:" + agent.ID, "delete-agent:" + agent.ID}
	if !equalStrings(writer.ops, want) {
		t.Fatalf("ops = %#v, want %#v", writer.ops, want)
	}
	after := staleConverted(t)
	if after-before != 1 {
		t.Fatalf("stale-upsert metric delta = %v, want 1", after-before)
	}
}

// The delete commits while the upsert's write is in flight: its delete
// event may already have run, so the worker deletes again after writing.
func TestOutboxAgentDeletedDuringUpsertIsDeletedAfterWrite(t *testing.T) {
	ctx := context.Background()
	store, squad, agent := s377Fixture(t)
	writer := &racingWriter{fakeOutboxWriter: &fakeOutboxWriter{}, onUpsertAgent: func() {
		if err := store.DeleteAgent(ctx, agent.ID); err != nil {
			t.Errorf("delete during upsert: %v", err)
		}
	}}
	if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil {
		t.Fatal(err)
	}
	want := []string{"upsert-squad:" + squad.ID, "upsert-agent:" + agent.ID, "delete-agent:" + agent.ID}
	if !equalStrings(writer.ops, want) {
		t.Fatalf("ops = %#v, want %#v", writer.ops, want)
	}
}

// A write can land and still return an error (e.g. a timeout after the
// apiserver committed it). If the row is gone by then, the worker must
// still apply the delete instead of only returning the error.
func TestOutboxFailedUpsertStillDeletesWhenRowGone(t *testing.T) {
	ctx := context.Background()
	store, squad, agent := s377Fixture(t)
	writer := &racingWriter{fakeOutboxWriter: &fakeOutboxWriter{}, failUpsertAgent: true, onUpsertAgent: func() {
		if err := store.DeleteAgent(ctx, agent.ID); err != nil {
			t.Errorf("delete during upsert: %v", err)
		}
	}}
	if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil {
		t.Fatal(err)
	}
	want := []string{"upsert-squad:" + squad.ID, "upsert-agent:" + agent.ID, "delete-agent:" + agent.ID}
	if !equalStrings(writer.ops, want) {
		t.Fatalf("ops = %#v, want %#v", writer.ops, want)
	}
}

func TestOutboxStaleSquadUpsertAppliedAsDelete(t *testing.T) {
	ctx := context.Background()
	store, squad, agent := s377Fixture(t)
	if err := store.DeleteSquad(ctx, squad.ID); err != nil {
		t.Fatal(err)
	}
	writer := &fakeOutboxWriter{}
	for i := 0; i < 3; i++ {
		if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range writer.ops {
		if op == "upsert-squad:"+squad.ID || op == "upsert-agent:"+agent.ID {
			t.Fatalf("ops = %#v: a deleted squad/agent CR was written", writer.ops)
		}
	}
	var squadDeletes int
	for _, op := range writer.ops {
		if op == "delete-squad:"+squad.ID {
			squadDeletes++
		}
	}
	if squadDeletes == 0 {
		t.Fatalf("ops = %#v: squad never deleted", writer.ops)
	}
}

// A lookup error is not "gone": the event fails and is retried; it is
// never turned into a delete (a DB blip must not delete live CRs).
func TestOutboxLivenessErrorRetriesInsteadOfDeleting(t *testing.T) {
	ctx := context.Background()
	mem, _, agent := s377Fixture(t)
	store := &flakyLiveness{MemoryStore: mem, err: errors.New("db down")}
	writer := &fakeOutboxWriter{}
	if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil {
		t.Fatal(err)
	}
	for _, op := range writer.ops {
		if op == "delete-agent:"+agent.ID || op == "upsert-agent:"+agent.ID {
			t.Fatalf("ops = %#v: wrote while liveness was unknown", writer.ops)
		}
	}
	failed, err := mem.ListKubernetesOutbox(ctx, domain.KubernetesOutboxFailed, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) == 0 {
		t.Fatal("no failed events: a liveness error must mark the event failed for retry")
	}
}

func staleConverted(t *testing.T) float64 {
	t.Helper()
	var m dto.Metric
	if err := metrics.OutboxStaleUpsertsConverted.WithLabelValues(domain.KubernetesAggregateAgent).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

type racingWriter struct {
	*fakeOutboxWriter
	onUpsertAgent   func()
	failUpsertAgent bool // the write lands, then an error is returned
}

func (r *racingWriter) UpsertAgent(ctx context.Context, agent *domain.Agent, id *domain.AgentIdentity) error {
	if err := r.fakeOutboxWriter.UpsertAgent(ctx, agent, id); err != nil {
		return err
	}
	if r.onUpsertAgent != nil {
		r.onUpsertAgent()
	}
	if r.failUpsertAgent {
		return errors.New("apiserver timeout after commit")
	}
	return nil
}

type flakyLiveness struct {
	*storage.MemoryStore
	err error
}

func (f *flakyLiveness) GetAgent(context.Context, string) (*domain.Agent, error) {
	return nil, f.err
}

func (f *flakyLiveness) GetSquad(context.Context, string) (*domain.Squad, error) {
	return nil, f.err
}

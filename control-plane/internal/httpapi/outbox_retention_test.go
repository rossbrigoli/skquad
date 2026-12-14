package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// pruneStore counts PruneKubernetesOutbox calls and returns scripted batches.
type pruneStore struct {
	*storage.MemoryStore
	batches []int
	err     error
	calls   int
}

func (s *pruneStore) PruneKubernetesOutbox(_ context.Context, _ time.Time, limit int) (int, error) {
	s.calls++
	if s.calls > len(s.batches) {
		return 0, s.err
	}
	return s.batches[s.calls-1], nil
}

func TestPruneOutboxOnceDrainsFullBatches(t *testing.T) {
	s := &pruneStore{MemoryStore: storage.NewMemoryStore(), batches: []int{outboxPruneBatch, outboxPruneBatch, 7}}
	n, err := PruneOutboxOnce(context.Background(), s, time.Now())
	if err != nil || n != 2*outboxPruneBatch+7 || s.calls != 3 {
		t.Fatalf("deleted %d in %d calls (%v), want %d in 3", n, s.calls, err, 2*outboxPruneBatch+7)
	}
}

func TestPruneOutboxOnceStopsAtTheCapAndOnError(t *testing.T) {
	full := make([]int, outboxPruneMaxBatches+5)
	for i := range full {
		full[i] = outboxPruneBatch
	}
	s := &pruneStore{MemoryStore: storage.NewMemoryStore(), batches: full}
	if _, err := PruneOutboxOnce(context.Background(), s, time.Now()); err != nil || s.calls != outboxPruneMaxBatches {
		t.Fatalf("calls = %d (%v), want the cap %d", s.calls, err, outboxPruneMaxBatches)
	}

	boom := errors.New("boom")
	s = &pruneStore{MemoryStore: storage.NewMemoryStore(), batches: []int{outboxPruneBatch}, err: boom}
	n, err := PruneOutboxOnce(context.Background(), s, time.Now())
	if !errors.Is(err, boom) || n != outboxPruneBatch {
		t.Fatalf("got %d, %v; want %d and the store error", n, err, outboxPruneBatch)
	}
}

func TestRemirrorUserAgentsAlwaysEnqueues(t *testing.T) {
	store := storage.NewMemoryStore()
	ctx := context.Background()
	userID := mustUser(t, store, "remirror-s432@example.com")
	_, agentID := seedSquadAgent(t, store, userID, "s432")
	s := &Server{store: store}

	count := func() int {
		events, err := store.ListKubernetesOutbox(ctx, "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range events {
			if e.AggregateID == agentID {
				n++
			}
		}
		return n
	}
	before := count()
	s.remirrorUserAgents(ctx, userID)
	s.remirrorUserAgents(ctx, userID)
	if got := count() - before; got != 2 {
		t.Fatalf("re-mirror events = %d, want 2 (one per fan-out, never throttled)", got)
	}
}

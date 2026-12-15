package storage

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// smallPoolTestStore opens a store whose pool has two connections.
func smallPoolTestStore(t *testing.T) *PostgresStore {
	t.Helper()
	dsn := os.Getenv("SKQUAD_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("SKQUAD_TEST_DATABASE_URL (or DATABASE_URL) is required for Postgres store tests")
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	store, err := NewPostgresStore(ctx, dsn+sep+"pool_max_conns=2")
	if err != nil {
		t.Fatalf("new postgres store: %v", err)
	}
	t.Cleanup(store.Close)
	return store
}

func pingMessage(f *pgFixture) *domain.Message {
	return &domain.Message{
		FromType:    "user",
		FromID:      f.user.ID,
		ToAgentID:   f.agent.ID,
		SquadID:     f.squad.ID,
		Type:        domain.MessagePing,
		Payload:     json.RawMessage(`{"body":"wake"}`),
		MaxAttempts: 2,
	}
}

type waitResult struct {
	ready bool
	err   error
	took  time.Duration
}

func startWait(t *testing.T, store *PostgresStore, agentID string, timeout time.Duration) <-chan waitResult {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan waitResult, 1)
	go func() {
		start := time.Now()
		ready, err := store.WaitForAgentWork(ctx, agentID, timeout)
		out <- waitResult{ready, err, time.Since(start)}
	}()
	return out
}

func waitForSubscribers(t *testing.T, h *agentWorkHub, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		n := 0
		for _, set := range h.waiters {
			n += len(set)
		}
		h.mu.Unlock()
		if n == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waiters never reached %d", want)
}

// S-438: with more waiting agents than pooled connections, the message that
// should wake one of them must still be written, and wake it at once. Before
// the shared listener each wait held a pooled connection, so here the third
// wait and the insert queued for a connection until the waits timed out.
func TestPostgresWorkWaitsDoNotHoldPooledConnections(t *testing.T) {
	store := smallPoolTestStore(t)
	fixtures := []*pgFixture{newPGFixture(t, store), newPGFixture(t, store), newPGFixture(t, store)}

	const waitFor = 20 * time.Second
	results := make([]<-chan waitResult, len(fixtures))
	for i, f := range fixtures {
		results[i] = startWait(t, store, f.agent.ID, waitFor)
	}
	waitForSubscribers(t, store.workHub, len(fixtures))
	time.Sleep(100 * time.Millisecond) // let the readiness checks return their connections

	if got := store.PoolStat().AcquiredConns(); got != 0 {
		t.Fatalf("pool connections in use while %d agents wait = %d, want 0", len(fixtures), got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := store.CreateMessage(ctx, pingMessage(fixtures[0])); err != nil {
		t.Fatalf("message insert while agents wait: %v", err)
	}

	select {
	case r := <-results[0]:
		if r.err != nil || !r.ready {
			t.Fatalf("woken wait = %v (%v), want ready", r.ready, r.err)
		}
		if r.took > 10*time.Second {
			t.Fatalf("wait took %v, want a prompt wake", r.took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the message did not wake its agent")
	}
	// The other two still wait; they have no work.
	for i := 1; i < len(fixtures); i++ {
		select {
		case r := <-results[i]:
			t.Fatalf("agent %d wait returned %v (%v) without work", i, r.ready, r.err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// S-438: a NOTIFY sent while the listener is reconnecting is lost. The
// waiter must still find the work when the LISTEN is back, not at its
// timeout. The reconnect is held at a gate so the message lands in the gap.
func TestPostgresWorkWaitFindsWorkSentWhileTheListenerWasDown(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)

	realConnect := store.workHub.connect
	var connects int
	pids := make(chan uint32, 1)
	reconnecting := make(chan struct{})
	gate := make(chan struct{})
	// Only the hub goroutine calls connect.
	store.workHub.connect = func(ctx context.Context) (notificationSource, error) {
		connects++
		if connects > 1 {
			close(reconnecting)
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		src, err := realConnect(ctx)
		if err == nil && connects == 1 {
			pids <- src.(pgxNotificationSource).conn.PgConn().PID()
		}
		return src, err
	}

	result := startWait(t, store, f.agent.ID, 30*time.Second)
	waitForSubscribers(t, store.workHub, 1)

	ctx := context.Background()
	var pid uint32
	select {
	case pid = <-pids:
	case <-time.After(10 * time.Second):
		t.Fatal("the listener never connected")
	}
	// The first LISTEN resyncs every waiter; let that wake be consumed (and
	// its readiness check finish) so it can't be mistaken for the
	// resync after the reconnect.
	waitForDrainedWakes(t, store.workHub)
	time.Sleep(100 * time.Millisecond)

	var terminated bool
	if err := store.pool.QueryRow(ctx, `SELECT pg_terminate_backend($1)`, int32(pid)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the listener session %d: %v (%v)", pid, terminated, err)
	}
	select {
	case <-reconnecting:
	case <-time.After(10 * time.Second):
		t.Fatal("the listener did not try to reconnect")
	}

	if _, err := store.CreateMessage(ctx, pingMessage(f)); err != nil {
		t.Fatalf("message insert: %v", err)
	}
	select {
	case r := <-result:
		t.Fatalf("wait returned %v (%v) before the listener was back", r.ready, r.err)
	case <-time.After(200 * time.Millisecond):
	}
	close(gate)

	select {
	case r := <-result:
		if r.err != nil || !r.ready {
			t.Fatalf("wait = %v (%v), want ready after the resync", r.ready, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait missed the work sent while the listener was down")
	}
}

func waitForDrainedWakes(t *testing.T, h *agentWorkHub) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pending := 0
		h.mu.Lock()
		for _, set := range h.waiters {
			for w := range set {
				pending += len(w.C)
			}
		}
		h.mu.Unlock()
		if pending == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("waiters never consumed their wakes")
}

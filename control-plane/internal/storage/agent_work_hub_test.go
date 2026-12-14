package storage

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// fakeSource is a LISTEN connection the test drives: send notifications on
// ch, close ch to drop the connection.
type fakeSource struct {
	ch chan *pgconn.Notification
}

func newFakeSource() *fakeSource { return &fakeSource{ch: make(chan *pgconn.Notification, 8)} }

var errFakeLost = errors.New("connection lost")

func (s *fakeSource) WaitForNotification(ctx context.Context) (*pgconn.Notification, error) {
	select {
	case n, ok := <-s.ch:
		if !ok {
			return nil, errFakeLost
		}
		return n, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *fakeSource) Close(context.Context) error { return nil }

func (s *fakeSource) notify(agentID string) {
	s.ch <- &pgconn.Notification{Channel: agentWorkNotifyChannel, Payload: agentID}
}

// fakeConnector hands out the queued results in order and blocks once the
// queue is empty, as a database that is down would.
type fakeConnector struct {
	results chan func() (notificationSource, error)
	calls   atomic.Int32
}

func newFakeConnector() *fakeConnector {
	return &fakeConnector{results: make(chan func() (notificationSource, error), 8)}
}

func (c *fakeConnector) connect(ctx context.Context) (notificationSource, error) {
	c.calls.Add(1)
	select {
	case r := <-c.results:
		return r()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *fakeConnector) give(src *fakeSource) {
	c.results <- func() (notificationSource, error) { return src, nil }
}

func (c *fakeConnector) fail() {
	c.results <- func() (notificationSource, error) { return nil, errors.New("refused") }
}

func newTestHub(t *testing.T, c *fakeConnector) *agentWorkHub {
	t.Helper()
	h := newAgentWorkHub(c.connect)
	h.minBackoff = time.Millisecond
	h.maxBackoff = 4 * time.Millisecond
	t.Cleanup(h.close)
	return h
}

func expectWake(t *testing.T, w *agentWorkWaiter, want agentWorkWake) {
	t.Helper()
	select {
	case got := <-w.C:
		if got != want {
			t.Fatalf("waiter for %s woke with %v, want %v", w.agentID, got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("waiter for %s: no wake, want %v", w.agentID, want)
	}
}

func expectNoWake(t *testing.T, w *agentWorkWaiter) {
	t.Helper()
	select {
	case got := <-w.C:
		t.Fatalf("waiter for %s woke with %v, want none", w.agentID, got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAgentWorkHubFansOutToEveryWaiterOfTheAgent(t *testing.T) {
	c := newFakeConnector()
	h := newTestHub(t, c)
	a1 := h.subscribe("agent-a")
	a2 := h.subscribe("agent-a")
	b := h.subscribe("agent-b")

	src := newFakeSource()
	c.give(src)
	for _, w := range []*agentWorkWaiter{a1, a2, b} {
		expectWake(t, w, wakeResync) // the first LISTEN resyncs everyone
	}

	src.notify("agent-a")
	expectWake(t, a1, wakeNotified)
	expectWake(t, a2, wakeNotified)
	expectNoWake(t, b)

	src.ch <- &pgconn.Notification{Channel: "other_channel", Payload: "agent-b"}
	src.notify("agent-b")
	expectWake(t, b, wakeNotified)
	expectNoWake(t, a1)
}

func TestAgentWorkHubReconnectResyncsAllWaiters(t *testing.T) {
	c := newFakeConnector()
	h := newTestHub(t, c)
	a := h.subscribe("agent-a")
	b := h.subscribe("agent-b")

	first := newFakeSource()
	c.give(first)
	expectWake(t, a, wakeResync)
	expectWake(t, b, wakeResync)

	// The connection drops, and the database refuses twice before it is
	// back. Notifications sent in the gap are gone, so every waiter must
	// be told to look again once the LISTEN is back.
	c.fail()
	c.fail()
	close(first.ch)
	expectNoWake(t, a)
	second := newFakeSource()
	c.give(second)
	expectWake(t, a, wakeResync)
	expectWake(t, b, wakeResync)
	if got := c.calls.Load(); got < 4 {
		t.Fatalf("connect calls = %d, want at least 4 (first, two refusals, reconnect)", got)
	}

	second.notify("agent-b")
	expectWake(t, b, wakeNotified)
}

func TestAgentWorkHubUnsubscribeStopsDelivery(t *testing.T) {
	c := newFakeConnector()
	h := newTestHub(t, c)
	w := h.subscribe("agent-a")
	src := newFakeSource()
	c.give(src)
	expectWake(t, w, wakeResync)

	h.unsubscribe(w)
	h.mu.Lock()
	n := len(h.waiters)
	h.mu.Unlock()
	if n != 0 {
		t.Fatalf("waiters map has %d agents after the last unsubscribe, want 0", n)
	}
	src.notify("agent-a")
	expectNoWake(t, w)
}

func TestAgentWorkWaiterSendNeverBlocksAndKeepsTheNotify(t *testing.T) {
	w := &agentWorkWaiter{agentID: "a", C: make(chan agentWorkWake, 1)}
	w.send(wakeResync)
	w.send(wakeNotified) // replaces the pending resync
	w.send(wakeResync)   // dropped: a notify is already pending
	expectWake(t, w, wakeNotified)
	expectNoWake(t, w)
}

func TestAgentWorkHubCloseWithoutUse(t *testing.T) {
	h := newAgentWorkHub(func(context.Context) (notificationSource, error) {
		t.Fatal("an unused hub must not connect")
		return nil, nil
	})
	h.close()
}

package storage

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// agentWorkHub keeps one LISTEN on skquad_agent_work per control-plane
// replica and fans each notification out to the in-process waiters of that
// agent (S-438). Before it, every GET /agents/me/work/wait held a pooled
// connection for the whole long-poll, so a few waiting agents could take the
// pool and starve the insert that was meant to wake them.
//
// The LISTEN connection is its own connection, outside the main pool, with
// its own reconnect and backoff; it never borrows from the pool.
//
// Missed notifications: while the LISTEN is down (first connect, or a
// reconnect) a NOTIFY goes nowhere. Each time the LISTEN comes (back) up the
// hub wakes every waiter with wakeResync, and the waiter re-runs its
// readiness check, so work that arrived in the gap is found then and not at
// the waiter's timeout.
//
// ADR-0031 (S-477): the same connection also LISTENs on skquad_chat_stream,
// so chat streaming costs no extra Postgres connection. Those payloads go
// to the one registered ChatStreamSink, and a (re)connect tells it to
// Resync (it may have missed events).
type agentWorkHub struct {
	connect func(ctx context.Context) (notificationSource, error)

	mu      sync.Mutex
	waiters map[string]map[*agentWorkWaiter]struct{}
	// chatSink receives skquad_chat_stream payloads; nil drops them.
	chatSink ChatStreamSink

	startOnce sync.Once
	cancel    context.CancelFunc
	done      chan struct{}

	minBackoff time.Duration
	maxBackoff time.Duration
}

// ChatStreamSink receives the chat stream notifications of this replica
// (ADR-0031). Deliver gets each payload in the order Postgres delivered
// them; Resync is called whenever the listener (re)connects, because
// payloads sent while it was down are lost. Neither may block for long:
// they run on the listener goroutine.
type ChatStreamSink interface {
	Deliver(payload string)
	Resync()
}

// notificationSource is a connection that has run LISTEN skquad_agent_work
// and LISTEN skquad_chat_stream.
type notificationSource interface {
	WaitForNotification(ctx context.Context) (*pgconn.Notification, error)
	Close(ctx context.Context) error
}

type agentWorkWake int

const (
	// wakeNotified: a NOTIFY named this agent.
	wakeNotified agentWorkWake = iota + 1
	// wakeResync: the LISTEN was (re)established; notifications may have
	// been missed, so check for work again.
	wakeResync
)

// agentWorkWaiter is one long-poll's subscription. C is buffered so the hub
// never blocks on a slow waiter; a full buffer already holds a wake that
// makes the waiter look for work.
type agentWorkWaiter struct {
	agentID string
	C       chan agentWorkWake
}

func newAgentWorkHub(connect func(ctx context.Context) (notificationSource, error)) *agentWorkHub {
	return &agentWorkHub{
		connect:    connect,
		waiters:    map[string]map[*agentWorkWaiter]struct{}{},
		minBackoff: 100 * time.Millisecond,
		maxBackoff: 5 * time.Second,
	}
}

// agentWorkListenerAppName names the listener's session in pg_stat_activity.
const agentWorkListenerAppName = "skquad-agent-work-listener"

// pgListenConnector opens a dedicated connection with the pool's settings
// and runs LISTEN on it.
func pgListenConnector(cfg *pgx.ConnConfig) func(ctx context.Context) (notificationSource, error) {
	return func(ctx context.Context) (notificationSource, error) {
		c := cfg.Copy()
		c.RuntimeParams["application_name"] = agentWorkListenerAppName
		conn, err := pgx.ConnectConfig(ctx, c)
		if err != nil {
			return nil, err
		}
		if _, err := conn.Exec(ctx, `LISTEN skquad_agent_work; LISTEN skquad_chat_stream`); err != nil {
			_ = conn.Close(context.Background())
			return nil, err
		}
		return pgxNotificationSource{conn}, nil
	}
}

type pgxNotificationSource struct{ conn *pgx.Conn }

func (s pgxNotificationSource) WaitForNotification(ctx context.Context) (*pgconn.Notification, error) {
	return s.conn.WaitForNotification(ctx)
}

func (s pgxNotificationSource) Close(ctx context.Context) error { return s.conn.Close(ctx) }

// subscribe registers a waiter for agentID and starts the listener on first
// use. Subscribe before the readiness check: a NOTIFY after the check then
// reaches the waiter, and one before it is seen by the check.
func (h *agentWorkHub) subscribe(agentID string) *agentWorkWaiter {
	h.startOnce.Do(h.start)
	w := &agentWorkWaiter{agentID: agentID, C: make(chan agentWorkWake, 1)}
	h.mu.Lock()
	set := h.waiters[agentID]
	if set == nil {
		set = map[*agentWorkWaiter]struct{}{}
		h.waiters[agentID] = set
	}
	set[w] = struct{}{}
	h.mu.Unlock()
	return w
}

func (h *agentWorkHub) unsubscribe(w *agentWorkWaiter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.waiters[w.agentID]
	delete(set, w)
	if len(set) == 0 {
		delete(h.waiters, w.agentID)
	}
}

func (h *agentWorkHub) notify(agentID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for w := range h.waiters[agentID] {
		w.send(wakeNotified)
	}
}

func (h *agentWorkHub) wakeAll() {
	h.mu.Lock()
	sink := h.chatSink
	for _, set := range h.waiters {
		for w := range set {
			w.send(wakeResync)
		}
	}
	h.mu.Unlock()
	if sink != nil {
		sink.Resync()
	}
}

// setChatSink registers the chat stream sink and starts the listener.
func (h *agentWorkHub) setChatSink(sink ChatStreamSink) {
	h.mu.Lock()
	h.chatSink = sink
	h.mu.Unlock()
	h.startOnce.Do(h.start)
}

func (h *agentWorkHub) deliverChat(payload string) {
	h.mu.Lock()
	sink := h.chatSink
	h.mu.Unlock()
	if sink != nil {
		sink.Deliver(payload)
	}
}

// send never blocks. When the buffer is full, a pending wakeResync is
// replaced by wakeNotified (the stronger signal); otherwise the pending wake
// already makes the waiter look again.
func (w *agentWorkWaiter) send(kind agentWorkWake) {
	select {
	case w.C <- kind:
		return
	default:
	}
	if kind != wakeNotified {
		return
	}
	select {
	case <-w.C:
	default:
	}
	select {
	case w.C <- kind:
	default:
	}
}

func (h *agentWorkHub) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.done = make(chan struct{})
	go func() {
		defer close(h.done)
		h.run(ctx)
	}()
}

// close stops the listener, if it was started, and waits for it.
func (h *agentWorkHub) close() {
	h.startOnce.Do(func() {
		// Nothing to run: taking the Once here keeps a hub that was never
		// used from starting after close.
	})
	if h.cancel == nil {
		return
	}
	h.cancel()
	<-h.done
}

func (h *agentWorkHub) run(ctx context.Context) {
	backoff := h.minBackoff
	for ctx.Err() == nil {
		src, err := h.connect(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("agent work listener: connect failed; retrying", "error", err, "backoff", backoff)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, h.maxBackoff)
			continue
		}
		backoff = h.minBackoff
		h.wakeAll()
		err = h.drain(ctx, src)
		_ = src.Close(context.Background())
		if ctx.Err() != nil {
			return
		}
		slog.Warn("agent work listener: connection lost; reconnecting", "error", err)
	}
}

// drain delivers notifications until the connection fails or ctx ends.
func (h *agentWorkHub) drain(ctx context.Context, src notificationSource) error {
	for {
		n, err := src.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		switch n.Channel {
		case agentWorkNotifyChannel:
			h.notify(n.Payload)
		case chatStreamNotifyChannel:
			h.deliverChat(n.Payload)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

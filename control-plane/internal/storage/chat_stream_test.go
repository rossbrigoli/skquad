package storage

// ADR-0031 (S-477): chat stream storage. The listener carries the chat
// channel next to agent work, NotifyChatStream reaches the sink in order,
// and IsLiveChatTurn follows the S-175 live-turn rule, except that an
// interim reply does not end the turn.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// recSink records what the hub hands it.
type recSink struct {
	mu       sync.Mutex
	payloads []string
	resyncs  int
	changed  chan struct{}
}

func newRecSink() *recSink { return &recSink{changed: make(chan struct{}, 64)} }

func (s *recSink) Deliver(p string) {
	s.mu.Lock()
	s.payloads = append(s.payloads, p)
	s.mu.Unlock()
	s.changed <- struct{}{}
}

func (s *recSink) Resync() {
	s.mu.Lock()
	s.resyncs++
	s.mu.Unlock()
	s.changed <- struct{}{}
}

func (s *recSink) snapshot() ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.payloads...), s.resyncs
}

// waitFor waits until cond holds on the sink.
func (s *recSink) waitFor(t *testing.T, what string, cond func(payloads []string, resyncs int) bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		if p, r := s.snapshot(); cond(p, r) {
			return
		}
		select {
		case <-s.changed:
		case <-deadline:
			p, r := s.snapshot()
			t.Fatalf("waiting for %s: payloads=%q resyncs=%d", what, p, r)
		}
	}
}

func TestAgentWorkHubCarriesTheChatChannel(t *testing.T) {
	c := newFakeConnector()
	h := newTestHub(t, c)
	waiter := h.subscribe("agent-a")
	sink := newRecSink()
	h.setChatSink(sink)

	first := newFakeSource()
	c.give(first)
	sink.waitFor(t, "resync on connect", func(_ []string, r int) bool { return r == 1 })
	expectWake(t, waiter, wakeResync)

	first.ch <- &pgconn.Notification{Channel: chatStreamNotifyChannel, Payload: `{"n":1}`}
	first.ch <- &pgconn.Notification{Channel: chatStreamNotifyChannel, Payload: `{"n":2}`}
	sink.waitFor(t, "two payloads", func(p []string, _ int) bool { return len(p) == 2 })
	if p, _ := sink.snapshot(); p[0] != `{"n":1}` || p[1] != `{"n":2}` {
		t.Fatalf("payloads out of order: %q", p)
	}
	expectNoWake(t, waiter) // chat payloads do not wake work waiters

	// A reconnect tells the sink it may have missed payloads.
	close(first.ch)
	c.give(newFakeSource())
	sink.waitFor(t, "resync on reconnect", func(_ []string, r int) bool { return r == 2 })
}

func TestAgentWorkHubWithoutChatSinkDropsChatPayloads(t *testing.T) {
	c := newFakeConnector()
	h := newTestHub(t, c)
	w := h.subscribe("agent-a")
	src := newFakeSource()
	c.give(src)
	expectWake(t, w, wakeResync)
	src.ch <- &pgconn.Notification{Channel: chatStreamNotifyChannel, Payload: "x"}
	src.notify("agent-a")
	expectWake(t, w, wakeNotified)
}

func TestMemoryStoreNotifyChatStream(t *testing.T) {
	m := NewMemoryStore()
	if err := m.NotifyChatStream(context.Background(), []string{"lost"}); err != nil {
		t.Fatalf("notify without a sink: %v", err)
	}
	sink := newRecSink()
	m.SetChatStreamSink(sink)
	if err := m.NotifyChatStream(context.Background(), []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if p, _ := sink.snapshot(); len(p) != 2 || p[0] != "a" || p[1] != "b" {
		t.Fatalf("payloads = %q", p)
	}
}

// liveTurnStore is what the live-turn check needs from either store.
type liveTurnStore interface {
	ChatStreamStore
	CreateMessage(ctx context.Context, m *domain.Message) (*domain.Message, error)
	CancelChatTurn(ctx context.Context, agentID, messageID string) (*domain.Message, error)
	ResetAgentChat(ctx context.Context, agentID, squadID, transcript string, metadata json.RawMessage, embedding []float64, embeddingModel string) (int, time.Time, error)
}

func checkIsLiveChatTurn(t *testing.T, store liveTurnStore, userID, squadID, agentID, otherAgentID string) {
	t.Helper()
	ctx := context.Background()
	send := func(text string) *domain.Message {
		msg, err := store.CreateMessage(ctx, &domain.Message{
			FromType: "user", FromID: userID, ToAgentID: agentID, SquadID: squadID,
			Type: domain.MessagePing, Payload: json.RawMessage(fmt.Sprintf(`{"message":%q}`, text)),
			Status: domain.MessagePending, MaxAttempts: 3,
		})
		if err != nil {
			t.Fatalf("create user message: %v", err)
		}
		return msg
	}
	reply := func(turn string, payload string) {
		if _, err := store.CreateMessage(ctx, &domain.Message{
			FromType: "agent", FromID: agentID, ToAgentID: agentID, SquadID: squadID,
			Type: domain.MessageReply, Payload: json.RawMessage(payload),
			Status: domain.MessagePending, CorrelationID: turn, MaxAttempts: 3,
		}); err != nil {
			t.Fatalf("create reply: %v", err)
		}
	}
	expect := func(what, agent, turn string, want bool) {
		t.Helper()
		got, err := store.IsLiveChatTurn(ctx, agent, turn)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got != want {
			t.Fatalf("%s: live = %v, want %v", what, got, want)
		}
	}

	turn := send("hello")
	expect("a new user message", agentID, turn.ID, true)
	expect("another agent's turn", otherAgentID, turn.ID, false)
	expect("not a uuid", agentID, "nope", false)
	expect("an unknown message", agentID, "99999999-9999-9999-9999-999999999999", false)

	reply(turn.ID, `{"message":"working on it","interim":true}`)
	expect("after an interim reply", agentID, turn.ID, true)
	reply(turn.ID, `{"message":"done"}`)
	expect("after the final reply", agentID, turn.ID, false)

	cancelled := send("stop me")
	if _, err := store.CancelChatTurn(ctx, agentID, ""); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	expect("a cancelled turn", agentID, cancelled.ID, false)

	before := send("before the reset")
	time.Sleep(10 * time.Millisecond) // created_at must fall before the reset
	if _, _, err := store.ResetAgentChat(ctx, agentID, squadID, "", json.RawMessage(`{}`), nil, ""); err != nil {
		t.Fatalf("reset: %v", err)
	}
	expect("a turn from before the reset", agentID, before.ID, false)
	time.Sleep(10 * time.Millisecond)
	after := send("after the reset")
	expect("a turn after the reset", agentID, after.ID, true)
}

func TestMemoryStoreIsLiveChatTurn(t *testing.T) {
	m := NewMemoryStore()
	ctx := context.Background()
	user, err := m.UpsertUser(ctx, &domain.User{OIDCIssuer: "https://i.test", OIDCSubject: "s", Email: "u@example.test", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := m.CreateSquad(ctx, &domain.Squad{Name: "squad", OwnerID: user.ID, Status: domain.SquadActive})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := m.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "a", Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "b", Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	checkIsLiveChatTurn(t, m, user.ID, squad.ID, agent.ID, other.ID)
	if live, _ := m.IsLiveChatTurn(ctx, "no-such-agent", "x"); live {
		t.Fatal("an unknown agent has no live turn")
	}
}

func TestPostgresIsLiveChatTurn(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	other, err := store.CreateAgent(context.Background(), &domain.Agent{SquadID: f.squad.ID, Name: "other-" + f.agent.Name, Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	checkIsLiveChatTurn(t, store, f.user.ID, f.squad.ID, f.agent.ID, other.ID)
	if live, err := store.IsLiveChatTurn(context.Background(), "not-a-uuid", f.agent.ID); err != nil || live {
		t.Fatalf("bad agent id: live=%v err=%v", live, err)
	}
}

func TestPostgresNotifyChatStreamReachesTheSinkInOrder(t *testing.T) {
	store := postgresTestStore(t)
	sink := newRecSink()
	store.SetChatStreamSink(sink)
	sink.waitFor(t, "the listener", func(_ []string, r int) bool { return r >= 1 })

	if err := store.NotifyChatStream(context.Background(), nil); err != nil {
		t.Fatalf("empty notify: %v", err)
	}
	var want []string
	for i := range 20 {
		want = append(want, fmt.Sprintf(`{"i":%d}`, i))
	}
	if err := store.NotifyChatStream(context.Background(), want); err != nil {
		t.Fatalf("notify: %v", err)
	}
	sink.waitFor(t, "20 payloads", func(p []string, _ int) bool { return len(p) >= 20 })
	got, _ := sink.snapshot()
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("payload %d = %q, want %q (all: %q)", i, got[i], want[i], got)
		}
	}
	// Postgres refuses a payload of 8000 bytes or more.
	big := make([]byte, 8000)
	for i := range big {
		big[i] = 'x'
	}
	if err := store.NotifyChatStream(context.Background(), []string{string(big)}); err == nil {
		t.Fatal("an 8000-byte payload must fail")
	}
}

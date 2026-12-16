// ADR-0031 D3 (S-477): agent publishes reach the open chat streams, and
// the control plane ends turns with done/ended. These tests shorten the
// stream timing vars, so they must not call t.Parallel.

package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const pathMyChatStream = "/api/v1/agents/me/chat/stream"

type chatPublishFixture struct {
	s       *Server
	handler http.Handler
	srv     *httptest.Server
	agent   domain.Agent
	cred    string
	other   domain.Agent
	otherCr string
}

func newChatPublishFixture(t *testing.T, streaming bool) *chatPublishFixture {
	t.Helper()
	shortenChatStreamTimings(t, time.Hour, time.Hour, 0)
	cfg := testConfig()
	cfg.ChatStreaming = streaming
	crWriter := &fakeCRWriter{}
	s := buildServer(cfg, storage.NewMemoryStore(), serverDeps{crWriter: crWriter})
	handler := s.publicRouter()

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "Publish Squad"}, http.StatusCreated, &squad)
	f := &chatPublishFixture{s: s, handler: handler}
	for _, a := range []struct {
		name  string
		agent *domain.Agent
		cred  *string
	}{{"Streamer", &f.agent, &f.cred}, {"Other", &f.other, &f.otherCr}} {
		doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": a.name}, http.StatusCreated, a.agent)
		var identity domain.AgentIdentity
		doJSON(t, handler, http.MethodPost, pathAgentsPrefix+a.agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
		*a.cred = crWriter.credentialTokens[identity.CredentialRef]
		require.NotEmpty(t, *a.cred)
	}
	f.srv = httptest.NewServer(handler)
	t.Cleanup(f.srv.Close)
	return f
}

// sendChat posts a user chat message and returns its id (the turn).
func (f *chatPublishFixture) sendChat(t *testing.T, text string) string {
	t.Helper()
	var msg domain.Message
	doJSON(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agent.ID+"/chat", map[string]any{"message": text}, http.StatusCreated, &msg)
	return msg.ID
}

func (f *chatPublishFixture) publish(t *testing.T, agentID, cred, turn string, events ...chatStreamEvent) *httptest.ResponseRecorder {
	t.Helper()
	return doAgentRequest(t, f.handler, agentID, cred, http.MethodPost, pathMyChatStream, map[string]any{"turn": turn, "events": events})
}

func (f *chatPublishFixture) reply(t *testing.T, turn, text string, interim bool) domain.Message {
	t.Helper()
	body := map[string]any{"to_agent_id": f.agent.ID, "type": "reply", "message": text, "correlation_id": turn}
	if interim {
		body["payload"] = map[string]any{"message": text, "interim": true}
	}
	var msg domain.Message
	doAgentJSON(t, f.handler, f.agent.ID, f.cred, http.MethodPost, pathMyMessages, body, http.StatusCreated, &msg)
	return msg
}

// openStream opens the agent's chat stream and returns its events (the
// ": connected" preamble and pings are skipped).
func (f *chatPublishFixture) openStream(t *testing.T) <-chan hubFrame {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+pathAgentsPrefix+f.agent.ID+"/chat/stream", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	out := make(chan hubFrame, 64)
	ready := make(chan struct{})
	go func() {
		defer close(out)
		defer resp.Body.Close()
		rd := bufio.NewReader(resp.Body)
		var block []string
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			if line != "" {
				block = append(block, line)
				continue
			}
			if len(block) > 0 && strings.HasPrefix(block[len(block)-1], ": connected") {
				close(ready)
			} else if len(block) > 0 && !strings.HasPrefix(block[0], ":") {
				out <- parseFrame(t, strings.Join(block, "\n")+"\n\n")
			}
			block = nil
		}
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not start")
	}
	// The hub follows the agent before the stream says it is open, so a
	// publish right after this point always arrives as a delta.
	f.s.chatHub.mu.Lock()
	subs := len(f.s.chatHub.subs[f.agent.ID])
	f.s.chatHub.mu.Unlock()
	require.Positive(t, subs, "the stream opened before it subscribed")
	return out
}

func next(t *testing.T, frames <-chan hubFrame) hubFrame {
	t.Helper()
	select {
	case f, ok := <-frames:
		require.True(t, ok, "stream closed")
		return f
	case <-time.After(2 * time.Second):
		t.Fatal("no event within 2s")
		return hubFrame{}
	}
}

func TestChatPublishOffAnswers404(t *testing.T) {
	f := newChatPublishFixture(t, false)
	turn := f.sendChat(t, "hi")
	rec := f.publish(t, f.agent.ID, f.cred, turn, delta(1, "x"))
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestChatPublishEndToEnd(t *testing.T) {
	f := newChatPublishFixture(t, true)
	turn := f.sendChat(t, "what is the weather?")
	frames := f.openStream(t)

	rec := f.publish(t, f.agent.ID, f.cred, turn,
		delta(1, "Let me "),
		chatStreamEvent{Seq: 2, Type: chatEventTool, Step: intp(1), Name: "web_search", State: "started"},
	)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"accepted":2}`, rec.Body.String())
	ev := next(t, frames)
	require.Equal(t, "delta", ev.Event)
	require.Equal(t, turn+":1", ev.ID)
	require.Equal(t, "Let me ", ev.Data["text"])
	ev = next(t, frames)
	require.Equal(t, "tool", ev.Event)
	require.Equal(t, "web_search", ev.Data["name"])

	// A page that connects now gets a snapshot first.
	late := f.openStream(t)
	snap := next(t, late)
	require.Equal(t, "snapshot", snap.Event)
	require.Equal(t, "Let me ", snap.Data["text"])

	// An interim reply keeps the turn live.
	interim := f.reply(t, turn, "Searching…", true)
	ev = next(t, frames)
	require.Equal(t, "done", ev.Event)
	require.Equal(t, interim.ID, ev.Data["message_id"])
	require.Equal(t, true, ev.Data["interim"])
	require.Equal(t, http.StatusAccepted, f.publish(t, f.agent.ID, f.cred, turn, delta(3, "Sunny.")).Code)
	require.Equal(t, "Sunny.", next(t, frames).Data["text"])

	// The final reply ends it; later publishes are refused.
	final := f.reply(t, turn, "Sunny.", false)
	ev = next(t, frames)
	require.Equal(t, "done", ev.Event)
	require.Equal(t, final.ID, ev.Data["message_id"])
	require.NotContains(t, ev.Data, "interim")
	rec = f.publish(t, f.agent.ID, f.cred, turn, delta(4, "late"))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
}

func TestChatPublishRefusesTurnsThatAreNotLive(t *testing.T) {
	f := newChatPublishFixture(t, true)
	// Not a message at all.
	rec := f.publish(t, f.agent.ID, f.cred, "99999999-9999-9999-9999-999999999999", delta(1, "x"))
	require.Equal(t, http.StatusConflict, rec.Code)

	// Another agent's turn.
	turn := f.sendChat(t, "for Streamer")
	rec = f.publish(t, f.other.ID, f.otherCr, turn, delta(1, "x"))
	require.Equal(t, http.StatusConflict, rec.Code)

	// A cancelled turn: the stream gets "ended" at once.
	frames := f.openStream(t)
	var cancelled struct {
		Cancelled bool `json:"cancelled"`
	}
	doJSON(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agent.ID+"/chat/cancel", nil, http.StatusOK, &cancelled)
	require.True(t, cancelled.Cancelled)
	ev := next(t, frames)
	require.Equal(t, "ended", ev.Event)
	require.Equal(t, turn, ev.Data["turn"])
	require.Equal(t, "cancelled", ev.Data["reason"])
	rec = f.publish(t, f.agent.ID, f.cred, turn, delta(1, "x"))
	require.Equal(t, http.StatusConflict, rec.Code)
}

func TestChatPublishLiveTurnIsCached(t *testing.T) {
	f := newChatPublishFixture(t, true)
	turn := f.sendChat(t, "hi")
	require.Equal(t, http.StatusAccepted, f.publish(t, f.agent.ID, f.cred, turn, delta(1, "a")).Code)
	live, ok := f.s.chatPublish.cachedLive(f.agent.ID + "/" + turn)
	require.True(t, ok)
	require.True(t, live)

	now := time.Now()
	f.s.chatPublish.now = func() time.Time { return now.Add(chatLiveTurnTTL + time.Second) }
	_, ok = f.s.chatPublish.cachedLive(f.agent.ID + "/" + turn)
	require.False(t, ok, "the cache entry expires")
}

func TestChatResetEndsEveryStreamedTurn(t *testing.T) {
	f := newChatPublishFixture(t, true)
	turn := f.sendChat(t, "hi")
	frames := f.openStream(t)
	require.Equal(t, http.StatusAccepted, f.publish(t, f.agent.ID, f.cred, turn, delta(1, "a")).Code)
	next(t, frames)
	doJSONNoBody(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agent.ID+"/chat/reset", nil, http.StatusOK)
	ev := next(t, frames)
	require.Equal(t, "ended", ev.Event)
	require.Equal(t, "reset", ev.Data["reason"])
	require.Equal(t, turn, ev.Data["turn"])
}

func TestChatPublishRateLimit(t *testing.T) {
	f := newChatPublishFixture(t, true)
	turn := f.sendChat(t, "hi")
	now := time.Now()
	f.s.chatPublish.now = func() time.Time { return now }
	for i := 1; i <= chatPublishPerSecond; i++ {
		rec := f.publish(t, f.agent.ID, f.cred, turn, delta(int64(i), "x"))
		require.Equal(t, http.StatusAccepted, rec.Code, "publish %d", i)
	}
	rec := f.publish(t, f.agent.ID, f.cred, turn, delta(int64(chatPublishPerSecond+1), "x"))
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "1", rec.Header().Get("Retry-After"))
	// Another agent has its own window.
	require.NotEqual(t, http.StatusTooManyRequests, f.publish(t, f.other.ID, f.otherCr, turn, delta(1, "x")).Code)
	// The next second opens a new window.
	f.s.chatPublish.now = func() time.Time { return now.Add(time.Second) }
	rec = f.publish(t, f.agent.ID, f.cred, turn, delta(int64(chatPublishPerSecond+1), "x"))
	require.Equal(t, http.StatusAccepted, rec.Code)
}

func TestChatPublishValidation(t *testing.T) {
	f := newChatPublishFixture(t, true)
	turn := f.sendChat(t, "hi")
	long := strings.Repeat("é", chatPublishMaxEventChars+1)
	cases := map[string]map[string]any{
		"turn not a uuid":     {"turn": "nope", "events": []chatStreamEvent{delta(1, "x")}},
		"no events":           {"turn": turn, "events": []chatStreamEvent{}},
		"seq zero":            {"turn": turn, "events": []chatStreamEvent{delta(0, "x")}},
		"seq not contiguous":  {"turn": turn, "events": []chatStreamEvent{delta(1, "x"), delta(3, "y")}},
		"empty delta":         {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventDelta}}},
		"delta too long":      {"turn": turn, "events": []chatStreamEvent{delta(1, long)}},
		"delta with tool bit": {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventDelta, Text: "x", Name: "exec"}}},
		"done from runtime":   {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventDone, MessageID: "m"}}},
		"unknown type":        {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: "snapshot", Text: "x"}}},
		"tool without step":   {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Name: "exec", State: "started"}}},
		"tool without name":   {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Step: intp(0), State: "started"}}},
		"tool bad state":      {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Step: intp(0), Name: "exec", State: "running"}}},
		"tool ok on start":    {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Step: intp(0), Name: "exec", State: "started", OK: boolp(true)}}},
		"tool with text":      {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Step: intp(0), Name: "exec", State: "started", Text: "x"}}},
		"tool name too long":  {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Step: intp(0), Name: strings.Repeat("n", 129), State: "started"}}},
		"step too large":      {"turn": turn, "events": []chatStreamEvent{{Seq: 1, Type: chatEventTool, Step: intp(10001), Name: "exec", State: "started"}}},
	}
	for name, body := range cases {
		rec := doAgentRequest(t, f.handler, f.agent.ID, f.cred, http.MethodPost, pathMyChatStream, body)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", name, rec.Body.String())
	}
	// Unknown fields are refused too (decodeJSON).
	rec := doAgentRequest(t, f.handler, f.agent.ID, f.cred, http.MethodPost, pathMyChatStream,
		map[string]any{"turn": turn, "events": []map[string]any{{"seq": 1, "type": "delta", "text": "x", "extra": 1}}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	// Exactly 2000 characters is fine.
	ok := strings.Repeat("é", chatPublishMaxEventChars)
	require.Equal(t, http.StatusAccepted, f.publish(t, f.agent.ID, f.cred, turn, delta(1, ok)).Code)
}

func TestPackChatNotices(t *testing.T) {
	agent, turn := "a1", "11111111-1111-1111-1111-111111111111"
	var events []chatStreamEvent
	for i := 1; i <= 40; i++ {
		events = append(events, delta(int64(i), strings.Repeat("y", 300)))
	}
	payloads, err := packChatNotices(agent, turn, events)
	require.NoError(t, err)
	require.Greater(t, len(payloads), 1)
	var seqs []int64
	for _, p := range payloads {
		require.LessOrEqual(t, len(p), chatNoticeTarget)
		var n chatStreamNotice
		require.NoError(t, json.Unmarshal([]byte(p), &n))
		require.Equal(t, agent, n.Agent)
		require.Equal(t, turn, n.Turn)
		for _, ev := range n.Events {
			seqs = append(seqs, ev.Seq)
		}
	}
	for i, s := range seqs {
		require.Equal(t, int64(i+1), s, "events stay whole and in order")
	}

	// One event over the target goes alone; control characters cost six
	// bytes each once escaped.
	big := delta(1, strings.Repeat("\u0001", 1000))
	payloads, err = packChatNotices(agent, turn, []chatStreamEvent{delta(1, "a"), big, delta(3, "c")})
	require.NoError(t, err)
	require.Len(t, payloads, 3)
	require.Greater(t, len(payloads[1]), chatNoticeTarget)
	require.Less(t, len(payloads[1]), 8000)

	// An event no payload can hold is refused.
	_, err = packChatNotices(agent, turn, []chatStreamEvent{delta(1, strings.Repeat("\u0001", 2000))})
	require.ErrorIs(t, err, errChatEventTooLarge)
}

func TestChatPublishTooLargeEvent(t *testing.T) {
	f := newChatPublishFixture(t, true)
	turn := f.sendChat(t, "hi")
	rec := f.publish(t, f.agent.ID, f.cred, turn, delta(1, strings.Repeat("\u0001", 2000)))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
}

func TestNotifyChatReplyIgnoresOtherMessages(t *testing.T) {
	f := newChatPublishFixture(t, true)
	sub, _ := f.s.chatHub.subscribe(f.agent.ID)
	f.s.notifyChatReply(context.Background(), f.agent.ID, nil)
	f.s.notifyChatReply(context.Background(), f.agent.ID, &domain.Message{Type: domain.MessageConsult, ToAgentID: f.agent.ID, CorrelationID: hubTurn})
	f.s.notifyChatReply(context.Background(), f.agent.ID, &domain.Message{Type: domain.MessageReply, ToAgentID: f.other.ID, CorrelationID: hubTurn})
	f.s.notifyChatReply(context.Background(), f.agent.ID, &domain.Message{Type: domain.MessageReply, ToAgentID: f.agent.ID})
	require.Empty(t, drain(t, sub))
}

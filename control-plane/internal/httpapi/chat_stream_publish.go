// ADR-0031 D3 (S-477): the agent side of the chat stream.
//
// POST /agents/me/chat/stream takes a batch of a live turn's events from
// the agent runtime and sends them to every replica with NOTIFY. Nothing
// is stored and nothing is audited: the events are copies of text that is
// stored and audited as the final reply.
//
// The control plane also adds the turn's end: "done" when the agent stores
// a reply to the turn, "ended" when the user cancels it or resets the chat.

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// Publish limits (ADR-0031 D2/D3).
const (
	chatPublishMaxBody       = 64 * 1024
	chatPublishMaxEvents     = 256
	chatPublishMaxEventChars = 2000
	chatPublishMaxNameChars  = 128
	chatPublishMaxStep       = 10000
	chatPublishPerSecond     = 20
	// chatNoticeTarget is the size NOTIFY payloads are packed to; one
	// event larger than that goes alone, up to chatNoticeMax (Postgres
	// refuses payloads of 8000 bytes or more).
	chatNoticeTarget = 4 * 1024
	chatNoticeMax    = 7900
	chatLiveTurnTTL  = 5 * time.Second
	// chatCacheMax bounds the per-replica rate and live-turn maps.
	chatCacheMax = 4096
)

var errChatEventTooLarge = errors.New("an event is too large for one notification")

type chatPublishRequest struct {
	Turn   string            `json:"turn"`
	Events []chatStreamEvent `json:"events"`
}

// chatPublishGuard holds the per-replica rate windows and the live-turn
// cache.
type chatPublishGuard struct {
	mu    sync.Mutex
	rate  map[string]rateWindow
	live  map[string]liveTurnEntry
	now   func() time.Time
	limit int
}

type rateWindow struct {
	start time.Time
	count int
}

type liveTurnEntry struct {
	live    bool
	expires time.Time
}

func newChatPublishGuard() *chatPublishGuard {
	return &chatPublishGuard{
		rate:  map[string]rateWindow{},
		live:  map[string]liveTurnEntry{},
		now:   time.Now,
		limit: chatPublishPerSecond,
	}
}

// allow counts one publish for agentID in the current one-second window.
func (g *chatPublishGuard) allow(agentID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	w := g.rate[agentID]
	if now.Sub(w.start) >= time.Second {
		if len(g.rate) >= chatCacheMax {
			for k, v := range g.rate {
				if now.Sub(v.start) >= time.Second {
					delete(g.rate, k)
				}
			}
		}
		w = rateWindow{start: now}
	}
	if w.count >= g.limit {
		g.rate[agentID] = w
		return false
	}
	w.count++
	g.rate[agentID] = w
	return true
}

// cachedLive returns the cached liveness of a turn, if still fresh.
func (g *chatPublishGuard) cachedLive(key string) (live, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	e, found := g.live[key]
	if !found || g.now().After(e.expires) {
		return false, false
	}
	return e.live, true
}

func (g *chatPublishGuard) storeLive(key string, live bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if len(g.live) >= chatCacheMax {
		for k, v := range g.live {
			if now.After(v.expires) {
				delete(g.live, k)
			}
		}
	}
	g.live[key] = liveTurnEntry{live: live, expires: now.Add(chatLiveTurnTTL)}
}

func (g *chatPublishGuard) forget(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.live, key)
}

// initChatStreaming sets up the open stream limits, the hub and the
// publish guard; the hub listens only when streaming is on.
func (s *Server) initChatStreaming(cfg *config.Config, store Store) {
	s.chatStreams = newChatStreamLimiter(chatStreamMaxPerReplica, chatStreamMaxPerAgentUser)
	s.chatHub = newChatStreamHub()
	s.chatPublish = newChatPublishGuard()
	if cfg != nil && cfg.ChatStreaming {
		store.SetChatStreamSink(s.chatHub)
	}
}

// publishAgentChatStream handles POST /agents/me/chat/stream.
// 202 {"accepted": n}. 404 when streaming is off, 409 when the turn is not
// a live chat turn of the calling agent, 429 past 20 requests a second.
func (s *Server) publishAgentChatStream(w http.ResponseWriter, r *http.Request) {
	if s.cfg == nil || !s.cfg.ChatStreaming {
		writeError(w, http.StatusNotFound, "not_found", "chat streaming is off")
		return
	}
	agentID := currentAgent(r.Context()).Agent.ID
	if !s.chatPublish.allow(agentID) {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many chat stream publishes; drop this batch")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, chatPublishMaxBody)
	var req chatPublishRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if msg := validateChatPublish(&req); msg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	live, err := s.chatTurnIsLive(r.Context(), agentID, req.Turn)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !live {
		writeError(w, http.StatusConflict, "turn_not_live", "turn is not an unanswered chat message to this agent")
		return
	}
	payloads, err := packChatNotices(agentID, req.Turn, req.Events)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "event_too_large", err.Error())
		return
	}
	if err := s.store.NotifyChatStream(r.Context(), payloads); err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": len(req.Events)})
}

func (s *Server) chatTurnIsLive(ctx context.Context, agentID, turn string) (bool, error) {
	key := agentID + "/" + turn
	if live, ok := s.chatPublish.cachedLive(key); ok {
		return live, nil
	}
	live, err := s.store.IsLiveChatTurn(ctx, agentID, turn)
	if err != nil {
		return false, err
	}
	s.chatPublish.storeLive(key, live)
	return live, nil
}

// validateChatPublish checks a batch; "" means valid. Only delta and tool
// events come from the runtime, with contiguous seqs.
func validateChatPublish(req *chatPublishRequest) string {
	if !isUUID(req.Turn) {
		return "turn must be the id of the user's chat message"
	}
	if len(req.Events) == 0 || len(req.Events) > chatPublishMaxEvents {
		return "events must hold 1 to 256 events"
	}
	for i := range req.Events {
		ev := &req.Events[i]
		if ev.Seq < 1 || (i > 0 && ev.Seq != req.Events[i-1].Seq+1) {
			return "event seq must start at 1 or more and be contiguous"
		}
		if msg := validateChatEvent(ev); msg != "" {
			return msg
		}
	}
	return ""
}

func validateChatEvent(ev *chatStreamEvent) string {
	if ev.MessageID != "" || ev.Interim || ev.Reason != "" {
		return "done and ended events come from the control plane"
	}
	switch ev.Type {
	case chatEventDelta:
		return validateChatDelta(ev)
	case chatEventTool:
		return validateChatTool(ev)
	default:
		return `event type must be "delta" or "tool"`
	}
}

func validateChatDelta(ev *chatStreamEvent) string {
	if ev.Step != nil || ev.Name != "" || ev.Call != "" || ev.State != "" || ev.OK != nil {
		return "a delta carries text and reasoning only"
	}
	n := utf8.RuneCountInString(ev.Text) + utf8.RuneCountInString(ev.Reasoning)
	if n == 0 || n > chatPublishMaxEventChars {
		return "a delta carries 1 to 2000 characters"
	}
	return ""
}

func validateChatTool(ev *chatStreamEvent) string {
	switch {
	case ev.Text != "" || ev.Reasoning != "":
		return "a tool event carries no text"
	case ev.Step == nil || *ev.Step < 0 || *ev.Step > chatPublishMaxStep:
		return "a tool event needs a step from 0 to 10000"
	case ev.Name == "" || utf8.RuneCountInString(ev.Name) > chatPublishMaxNameChars ||
		utf8.RuneCountInString(ev.Call) > chatPublishMaxNameChars:
		return "a tool event needs a name (at most 128 characters)"
	case ev.State != "started" && ev.State != "finished":
		return `a tool event's state is "started" or "finished"`
	case ev.OK != nil && ev.State != "finished":
		return "only a finished tool event carries ok"
	}
	return ""
}

// packChatNotices packs whole events, in order, into NOTIFY payloads of
// about chatNoticeTarget bytes. An event is never split, so a lost payload
// always shows as a seq gap.
func packChatNotices(agentID, turn string, events []chatStreamEvent) ([]string, error) {
	head := []byte(`{"agent":` + chatJSONString(agentID) + `,"turn":` + chatJSONString(turn) + `,"events":[`)
	const tail = "]}"
	var out []string
	var cur bytes.Buffer
	n := 0
	flush := func() {
		if n > 0 {
			cur.WriteString(tail)
			out = append(out, cur.String())
		}
		cur.Reset()
		n = 0
	}
	for i := range events {
		enc, err := encodeChatEvent(&events[i])
		if err != nil {
			return nil, err
		}
		if len(head)+len(enc)+len(tail) > chatNoticeMax {
			return nil, errChatEventTooLarge
		}
		if n > 0 && cur.Len()+1+len(enc)+len(tail) > chatNoticeTarget {
			flush()
		}
		if n == 0 {
			cur.Write(head)
		} else {
			cur.WriteByte(',')
		}
		cur.Write(enc)
		n++
	}
	flush()
	return out, nil
}

func encodeChatEvent(ev *chatStreamEvent) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ev); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func chatJSONString(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// notifyChatTurnEvent sends one control-plane event of a turn (done or
// ended). Best effort: the stored reply or status is the record and the
// page's poll finds it, so a failure is only logged.
func (s *Server) notifyChatTurnEvent(ctx context.Context, agentID, turn string, ev chatStreamEvent) {
	if s.cfg == nil || !s.cfg.ChatStreaming {
		return
	}
	if turn != "" {
		s.chatPublish.forget(agentID + "/" + turn)
	}
	payloads, err := packChatNotices(agentID, turn, []chatStreamEvent{ev})
	if err == nil {
		err = s.store.NotifyChatStream(context.WithoutCancel(ctx), payloads)
	}
	if err != nil {
		slog.Warn("chat stream: could not send a turn event", "type", ev.Type, "agent_id", agentID, "error", err)
	}
}

// notifyChatReply sends "done" when an agent stores a reply to one of its
// chat turns: a self-addressed reply whose correlation id is the turn.
func (s *Server) notifyChatReply(ctx context.Context, principalAgentID string, msg *domain.Message) {
	if msg == nil || msg.Type != domain.MessageReply || msg.ToAgentID != principalAgentID || !isUUID(msg.CorrelationID) {
		return
	}
	s.notifyChatTurnEvent(ctx, principalAgentID, msg.CorrelationID, chatStreamEvent{
		Type:      chatEventDone,
		MessageID: msg.ID,
		Interim:   isInterimReply(msg.Payload),
	})
}

// isInterimReply reports an S-195 interim reply (payload interim=true).
func isInterimReply(payload json.RawMessage) bool {
	var p struct {
		Interim bool `json:"interim"`
	}
	return json.Unmarshal(payload, &p) == nil && p.Interim
}

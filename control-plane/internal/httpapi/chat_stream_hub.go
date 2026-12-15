// ADR-0031 D3 (S-477): the chat stream hub of one api-server replica.
//
// Every replica receives every chat stream notification (Postgres
// LISTEN/NOTIFY, storage.ChatStreamSink). The hub keeps the text so far of
// each live turn, so a page that connects mid-turn gets a snapshot, and
// fans each event out to the open streams of that agent on this replica.
//
// Correctness never depends on the stream: the stored reply is the record.
// When this replica cannot follow a turn (it missed an event, the turn is
// too big, too many turns are live) it sends "gap" and stops streaming
// that turn; the page then waits for "done" or its safety poll.

package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Hub limits (ADR-0031 D3).
const (
	chatHubMaxTurns     = 64
	chatHubMaxStubTurns = 4 * chatHubMaxTurns // gapped turns hold no text
	chatHubMaxTurnBytes = 256 * 1024
	chatHubTurnTTL      = 2 * time.Minute
	chatHubPruneEvery   = 15 * time.Second
	// chatHubSubBuffer frames per open stream; a stream that falls this
	// far behind is closed, and the page reconnects to a snapshot.
	chatHubSubBuffer = 256
)

// Event types on the wire (runtime → control plane → browser).
const (
	chatEventDelta    = "delta"
	chatEventTool     = "tool"
	chatEventDone     = "done"
	chatEventEnded    = "ended"
	chatEventGap      = "gap"
	chatEventSnapshot = "snapshot"
)

// chatStreamEvent is one event of a turn. Runtime events (delta, tool)
// carry a seq, contiguous per turn; control-plane events (done, ended)
// do not.
type chatStreamEvent struct {
	Seq       int64  `json:"seq,omitempty"`
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	Step      *int   `json:"step,omitempty"`
	Name      string `json:"name,omitempty"`
	Call      string `json:"call,omitempty"`
	State     string `json:"state,omitempty"`
	OK        *bool  `json:"ok,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Interim   bool   `json:"interim,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// chatStreamNotice is one NOTIFY payload: events of one turn, in order.
// An "ended" event with an empty Turn ends every turn of the agent (a chat
// reset).
type chatStreamNotice struct {
	Agent  string            `json:"agent"`
	Turn   string            `json:"turn"`
	Events []chatStreamEvent `json:"events"`
}

type chatToolState struct {
	Step  int    `json:"step"`
	Name  string `json:"name"`
	Call  string `json:"call,omitempty"`
	State string `json:"state"`
	OK    *bool  `json:"ok,omitempty"`
}

type chatTurnState struct {
	agentID   string
	seq       int64
	text      []byte
	reasoning []byte
	step      int
	tools     []chatToolState
	gapped    bool
	last      time.Time
}

func (t *chatTurnState) size() int { return len(t.text) + len(t.reasoning) }

// chatStreamSub is one open stream. C is closed when the hub drops it.
type chatStreamSub struct {
	agentID string
	C       chan string
	closed  bool
}

type chatStreamHub struct {
	mu    sync.Mutex
	turns map[string]*chatTurnState
	// finished remembers turns that ended, so a late event cannot bring
	// one back as a gapped stub.
	finished  map[string]time.Time
	subs      map[string]map[*chatStreamSub]struct{}
	now       func() time.Time
	lastPrune time.Time
}

func newChatStreamHub() *chatStreamHub {
	return &chatStreamHub{
		turns:    map[string]*chatTurnState{},
		finished: map[string]time.Time{},
		subs:     map[string]map[*chatStreamSub]struct{}{},
		now:      time.Now,
	}
}

// Deliver implements storage.ChatStreamSink.
func (h *chatStreamHub) Deliver(payload string) {
	var n chatStreamNotice
	if err := json.Unmarshal([]byte(payload), &n); err != nil || n.Agent == "" {
		slog.Warn("chat stream: dropping a malformed notification", "error", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	for _, ev := range n.Events {
		h.applyLocked(n.Agent, n.Turn, ev)
	}
}

// Resync implements storage.ChatStreamSink: the listener (re)connected and
// may have missed events, so no live turn can be trusted any more.
func (h *chatStreamHub) Resync() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for turn, st := range h.turns {
		h.gapLocked(turn, st)
	}
}

// subscribe opens a stream for agentID. It returns the frames that bring
// the page up to date (a snapshot or a gap per live turn), taken under the
// same lock so no event falls between them and the subscription.
func (h *chatStreamHub) subscribe(agentID string) (*chatStreamSub, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	sub := &chatStreamSub{agentID: agentID, C: make(chan string, chatHubSubBuffer)}
	set := h.subs[agentID]
	if set == nil {
		set = map[*chatStreamSub]struct{}{}
		h.subs[agentID] = set
	}
	set[sub] = struct{}{}

	type live struct {
		turn string
		st   *chatTurnState
	}
	var turns []live
	for turn, st := range h.turns {
		if st.agentID == agentID {
			turns = append(turns, live{turn, st})
		}
	}
	sort.Slice(turns, func(i, j int) bool { return turns[i].st.last.Before(turns[j].st.last) })
	frames := make([]string, 0, len(turns))
	for _, t := range turns {
		if t.st.gapped {
			frames = append(frames, sseFrame(chatEventGap, "", map[string]any{"turn": t.turn}))
			continue
		}
		frames = append(frames, sseFrame(chatEventSnapshot, chatEventID(t.turn, t.st.seq), map[string]any{
			"turn":      t.turn,
			"seq":       t.st.seq,
			"text":      string(t.st.text),
			"reasoning": string(t.st.reasoning),
			"step":      t.st.step,
			"tools":     append([]chatToolState{}, t.st.tools...),
		}))
	}
	return sub, frames
}

func (h *chatStreamHub) unsubscribe(sub *chatStreamSub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(sub)
}

func (h *chatStreamHub) dropLocked(sub *chatStreamSub) {
	set := h.subs[sub.agentID]
	delete(set, sub)
	if len(set) == 0 {
		delete(h.subs, sub.agentID)
	}
	if !sub.closed {
		sub.closed = true
		close(sub.C)
	}
}

// broadcastLocked never blocks: a stream whose buffer is full is closed.
func (h *chatStreamHub) broadcastLocked(agentID, frame string) {
	for sub := range h.subs[agentID] {
		select {
		case sub.C <- frame:
		default:
			h.dropLocked(sub)
		}
	}
}

func (h *chatStreamHub) applyLocked(agentID, turn string, ev chatStreamEvent) {
	switch ev.Type {
	case chatEventDone:
		h.doneLocked(agentID, turn, ev)
	case chatEventEnded:
		h.endedLocked(agentID, turn, ev.Reason)
	case chatEventDelta:
		if st := h.nextEventLocked(agentID, turn, ev.Seq); st != nil {
			h.deltaLocked(agentID, turn, st, ev)
		}
	case chatEventTool:
		if st := h.nextEventLocked(agentID, turn, ev.Seq); st != nil {
			h.toolLocked(agentID, turn, st, ev)
		}
	}
}

// nextEventLocked returns the followed turn that a runtime event with this
// seq extends, or nil when the event is not applied: a finished turn,
// another agent's turn, a turn not followed, a duplicate, or a missed
// event (which turns into a gap).
func (h *chatStreamHub) nextEventLocked(agentID, turn string, seq int64) *chatTurnState {
	if turn == "" {
		return nil
	}
	if _, over := h.finished[turn]; over {
		return nil
	}
	st := h.turns[turn]
	if st == nil {
		st = h.startTurnLocked(agentID, turn, seq)
		if st == nil || st.gapped {
			return nil
		}
	} else if st.agentID != agentID {
		return nil
	}
	st.last = h.now()
	if st.gapped || seq <= st.seq {
		return nil // following stopped, or a duplicate
	}
	if seq != st.seq+1 {
		h.gapLocked(turn, st)
		return nil
	}
	st.seq = seq
	return st
}

func (h *chatStreamHub) deltaLocked(agentID, turn string, st *chatTurnState, ev chatStreamEvent) {
	st.text = append(st.text, ev.Text...)
	st.reasoning = append(st.reasoning, ev.Reasoning...)
	if st.size() > chatHubMaxTurnBytes {
		h.gapLocked(turn, st)
		return
	}
	h.broadcastLocked(agentID, sseFrame(chatEventDelta, chatEventID(turn, ev.Seq), map[string]any{
		"turn":      turn,
		"seq":       ev.Seq,
		"text":      ev.Text,
		"reasoning": ev.Reasoning,
	}))
}

func (h *chatStreamHub) toolLocked(agentID, turn string, st *chatTurnState, ev chatStreamEvent) {
	step := 0
	if ev.Step != nil {
		step = *ev.Step
	}
	st.step = max(st.step, step)
	st.applyTool(chatToolState{Step: step, Name: ev.Name, Call: ev.Call, State: ev.State, OK: ev.OK})
	data := map[string]any{"turn": turn, "seq": ev.Seq, "step": step, "name": ev.Name, "state": ev.State}
	if ev.Call != "" {
		data["call"] = ev.Call
	}
	if ev.OK != nil {
		data["ok"] = *ev.OK
	}
	h.broadcastLocked(agentID, sseFrame(chatEventTool, chatEventID(turn, ev.Seq), data))
}

// startTurnLocked begins following a turn. A turn first seen past seq 1
// started before this replica was listening, so it is a gap from the
// start. Past the live-turn limit a turn is not followed either.
func (h *chatStreamHub) startTurnLocked(agentID, turn string, seq int64) *chatTurnState {
	if len(h.turns) >= chatHubMaxStubTurns {
		return nil
	}
	st := &chatTurnState{agentID: agentID, last: h.now()}
	h.turns[turn] = st
	if seq != 1 || h.liveTurnsLocked() > chatHubMaxTurns {
		h.gapLocked(turn, st)
	}
	return st
}

func (h *chatStreamHub) liveTurnsLocked() int {
	n := 0
	for _, st := range h.turns {
		if !st.gapped {
			n++
		}
	}
	return n
}

// gapLocked stops following a turn and tells its streams.
func (h *chatStreamHub) gapLocked(turn string, st *chatTurnState) {
	if st.gapped {
		return
	}
	st.gapped = true
	st.text, st.reasoning, st.tools = nil, nil, nil
	h.broadcastLocked(st.agentID, sseFrame(chatEventGap, "", map[string]any{"turn": turn}))
}

func (h *chatStreamHub) doneLocked(agentID, turn string, ev chatStreamEvent) {
	data := map[string]any{"turn": turn, "message_id": ev.MessageID}
	if ev.Interim {
		// An S-195 interim reply stores the text and the tool log so far;
		// the turn goes on.
		data["interim"] = true
		if st := h.turns[turn]; st != nil && st.agentID == agentID {
			st.text, st.reasoning, st.tools = nil, nil, nil
			st.last = h.now()
		}
	} else {
		h.finishLocked(turn)
	}
	h.broadcastLocked(agentID, sseFrame(chatEventDone, "", data))
}

func (h *chatStreamHub) endedLocked(agentID, turn, reason string) {
	if turn != "" {
		h.finishLocked(turn)
		h.broadcastLocked(agentID, sseFrame(chatEventEnded, "", map[string]any{"turn": turn, "reason": reason}))
		return
	}
	for t, st := range h.turns {
		if st.agentID == agentID {
			h.finishLocked(t)
			h.broadcastLocked(agentID, sseFrame(chatEventEnded, "", map[string]any{"turn": t, "reason": reason}))
		}
	}
}

func (h *chatStreamHub) finishLocked(turn string) {
	delete(h.turns, turn)
	h.finished[turn] = h.now()
}

// pruneLocked forgets turns with no event for chatHubTurnTTL, at most
// once per chatHubPruneEvery.
func (h *chatStreamHub) pruneLocked() {
	now := h.now()
	if now.Sub(h.lastPrune) < chatHubPruneEvery {
		return
	}
	h.lastPrune = now
	for turn, st := range h.turns {
		if now.Sub(st.last) > chatHubTurnTTL {
			delete(h.turns, turn)
		}
	}
	for turn, at := range h.finished {
		if now.Sub(at) > chatHubTurnTTL {
			delete(h.finished, turn)
		}
	}
}

// applyTool records a tool event: "finished" completes the newest matching
// "started" entry, anything else is a new line.
func (t *chatTurnState) applyTool(ev chatToolState) {
	if ev.State == "finished" {
		for i := len(t.tools) - 1; i >= 0; i-- {
			c := &t.tools[i]
			if c.State == "started" && c.Step == ev.Step && c.Name == ev.Name && c.Call == ev.Call {
				c.State, c.OK = ev.State, ev.OK
				return
			}
		}
	}
	t.tools = append(t.tools, ev)
}

func chatEventID(turn string, seq int64) string {
	return turn + ":" + strconv.FormatInt(seq, 10)
}

// sseFrame formats one Server-Sent Event. JSON never contains a raw
// newline, so data fits on one line.
func sseFrame(event, id string, data any) string {
	var buf bytes.Buffer
	if id != "" {
		buf.WriteString("id: " + id + "\n")
	}
	buf.WriteString("event: " + event + "\ndata: ")
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(data) // writes the trailing newline
	buf.WriteString("\n")
	return buf.String()
}

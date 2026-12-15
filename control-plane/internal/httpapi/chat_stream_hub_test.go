// ADR-0031 D3 (S-477): chat stream hub tests.

package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	hubAgent = "agent-1"
	hubTurn  = "11111111-1111-1111-1111-111111111111"
	hubTurn2 = "22222222-2222-2222-2222-222222222222"
)

type hubFrame struct {
	ID    string
	Event string
	Data  map[string]any
}

func parseFrame(t *testing.T, raw string) hubFrame {
	t.Helper()
	require.True(t, strings.HasSuffix(raw, "\n\n"), "a frame ends with a blank line: %q", raw)
	var f hubFrame
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n\n"), "\n") {
		key, val, ok := strings.Cut(line, ": ")
		require.True(t, ok, line)
		switch key {
		case "id":
			f.ID = val
		case "event":
			f.Event = val
		case "data":
			require.NoError(t, json.Unmarshal([]byte(val), &f.Data))
		default:
			t.Fatalf("unexpected field %q", key)
		}
	}
	return f
}

// drain reads every frame the sub has buffered.
func drain(t *testing.T, sub *chatStreamSub) []hubFrame {
	t.Helper()
	var out []hubFrame
	for {
		select {
		case raw, ok := <-sub.C:
			if !ok {
				return out
			}
			out = append(out, parseFrame(t, raw))
		default:
			return out
		}
	}
}

func deliver(h *chatStreamHub, agent, turn string, events ...chatStreamEvent) {
	b, _ := json.Marshal(chatStreamNotice{Agent: agent, Turn: turn, Events: events})
	h.Deliver(string(b))
}

func delta(seq int64, text string) chatStreamEvent {
	return chatStreamEvent{Seq: seq, Type: chatEventDelta, Text: text}
}

func intp(v int) *int    { return &v }
func boolp(v bool) *bool { return &v }

func TestChatHubStreamsDeltasAndTools(t *testing.T) {
	h := newChatStreamHub()
	sub, catchUp := h.subscribe(hubAgent)
	require.Empty(t, catchUp)

	deliver(h, hubAgent, hubTurn,
		delta(1, "Hel"),
		chatStreamEvent{Seq: 2, Type: chatEventDelta, Reasoning: "think"},
		chatStreamEvent{Seq: 3, Type: chatEventTool, Step: intp(1), Name: "web_search", Call: "c1", State: "started"},
		chatStreamEvent{Seq: 4, Type: chatEventTool, Step: intp(1), Name: "web_search", Call: "c1", State: "finished", OK: boolp(true)},
		delta(5, "lo"),
	)
	frames := drain(t, sub)
	require.Len(t, frames, 5)
	require.Equal(t, "delta", frames[0].Event)
	require.Equal(t, hubTurn+":1", frames[0].ID)
	require.Equal(t, "Hel", frames[0].Data["text"])
	require.Equal(t, "think", frames[1].Data["reasoning"])
	require.Equal(t, "tool", frames[2].Event)
	require.Equal(t, "started", frames[2].Data["state"])
	require.Equal(t, "c1", frames[2].Data["call"])
	require.NotContains(t, frames[2].Data, "ok")
	require.Equal(t, true, frames[3].Data["ok"])
	require.Equal(t, hubTurn+":5", frames[4].ID)

	// Another agent's streams see nothing.
	other, _ := h.subscribe("agent-2")
	deliver(h, hubAgent, hubTurn, delta(6, "!"))
	require.Empty(t, drain(t, other))
	require.Len(t, drain(t, sub), 1)
}

func TestChatHubSnapshotOnSubscribe(t *testing.T) {
	h := newChatStreamHub()
	deliver(h, hubAgent, hubTurn,
		delta(1, "Hello "),
		chatStreamEvent{Seq: 2, Type: chatEventDelta, Reasoning: "plan"},
		chatStreamEvent{Seq: 3, Type: chatEventTool, Step: intp(2), Name: "exec", State: "started"},
		delta(4, "world"),
	)
	_, catchUp := h.subscribe(hubAgent)
	require.Len(t, catchUp, 1)
	f := parseFrame(t, catchUp[0])
	require.Equal(t, "snapshot", f.Event)
	require.Equal(t, hubTurn+":4", f.ID)
	require.Equal(t, "Hello world", f.Data["text"])
	require.Equal(t, "plan", f.Data["reasoning"])
	require.EqualValues(t, 4, f.Data["seq"])
	require.EqualValues(t, 2, f.Data["step"])
	tools := f.Data["tools"].([]any)
	require.Len(t, tools, 1)
	require.Equal(t, "exec", tools[0].(map[string]any)["name"])
	require.Equal(t, "started", tools[0].(map[string]any)["state"])

	// The tool finishing updates the same line.
	deliver(h, hubAgent, hubTurn, chatStreamEvent{Seq: 5, Type: chatEventTool, Step: intp(2), Name: "exec", State: "finished", OK: boolp(false)})
	_, catchUp = h.subscribe(hubAgent)
	tools = parseFrame(t, catchUp[0]).Data["tools"].([]any)
	require.Len(t, tools, 1)
	require.Equal(t, "finished", tools[0].(map[string]any)["state"])
	require.Equal(t, false, tools[0].(map[string]any)["ok"])
}

func TestChatHubDuplicatesAndGaps(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	deliver(h, hubAgent, hubTurn, delta(1, "a"), delta(2, "b"))
	deliver(h, hubAgent, hubTurn, delta(2, "b")) // duplicate
	require.Len(t, drain(t, sub), 2)

	deliver(h, hubAgent, hubTurn, delta(4, "d")) // seq 3 lost
	frames := drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, "gap", frames[0].Event)
	require.Equal(t, hubTurn, frames[0].Data["turn"])

	// Following has stopped: later events are not streamed and a new
	// page gets a gap, not a snapshot.
	deliver(h, hubAgent, hubTurn, delta(5, "e"))
	require.Empty(t, drain(t, sub))
	_, catchUp := h.subscribe(hubAgent)
	require.Equal(t, "gap", parseFrame(t, catchUp[0]).Event)

	// done still reaches the page.
	deliver(h, hubAgent, hubTurn, chatStreamEvent{Type: chatEventDone, MessageID: "m1"})
	frames = drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, "done", frames[0].Event)
	require.Equal(t, "m1", frames[0].Data["message_id"])
}

func TestChatHubTurnFirstSeenMidwayIsAGap(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	deliver(h, hubAgent, hubTurn, delta(7, "late"))
	frames := drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, "gap", frames[0].Event)
}

func TestChatHubDoneInterimAndFinal(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	deliver(h, hubAgent, hubTurn,
		delta(1, "progress so far"),
		chatStreamEvent{Seq: 2, Type: chatEventTool, Step: intp(1), Name: "exec", State: "started"},
	)
	deliver(h, hubAgent, hubTurn, chatStreamEvent{Type: chatEventDone, MessageID: "interim-1", Interim: true})
	frames := drain(t, sub)
	require.Len(t, frames, 3)
	require.Equal(t, true, frames[2].Data["interim"])

	// The interim reply stored the text and the tool log so far; the
	// snapshot restarts.
	deliver(h, hubAgent, hubTurn, delta(3, "more"))
	_, catchUp := h.subscribe(hubAgent)
	snap := parseFrame(t, catchUp[0])
	require.Equal(t, "more", snap.Data["text"])
	require.Empty(t, snap.Data["tools"])

	deliver(h, hubAgent, hubTurn, chatStreamEvent{Type: chatEventDone, MessageID: "final-1"})
	frames = drain(t, sub)
	require.Equal(t, "done", frames[len(frames)-1].Event)
	require.NotContains(t, frames[len(frames)-1].Data, "interim")
	_, catchUp = h.subscribe(hubAgent)
	require.Empty(t, catchUp, "a finished turn is forgotten")

	// A late event cannot bring the finished turn back as a gap.
	deliver(h, hubAgent, hubTurn, delta(4, "late"))
	require.Empty(t, drain(t, sub))
	_, catchUp = h.subscribe(hubAgent)
	require.Empty(t, catchUp)
}

func TestChatHubEnded(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	deliver(h, hubAgent, hubTurn, delta(1, "a"))
	deliver(h, hubAgent, hubTurn2, delta(1, "b"))
	deliver(h, "agent-2", "33333333-3333-3333-3333-333333333333", delta(1, "c"))
	drain(t, sub)

	deliver(h, hubAgent, hubTurn, chatStreamEvent{Type: chatEventEnded, Reason: "cancelled"})
	frames := drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, "ended", frames[0].Event)
	require.Equal(t, "cancelled", frames[0].Data["reason"])

	// A reset (no turn) ends every turn of the agent, and only that agent.
	deliver(h, hubAgent, "", chatStreamEvent{Type: chatEventEnded, Reason: "reset"})
	frames = drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, hubTurn2, frames[0].Data["turn"])
	require.Equal(t, "reset", frames[0].Data["reason"])
	_, catchUp := h.subscribe("agent-2")
	require.Len(t, catchUp, 1)
}

func TestChatHubResyncGapsEveryLiveTurn(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	deliver(h, hubAgent, hubTurn, delta(1, "a"))
	deliver(h, hubAgent, hubTurn2, delta(1, "b"))
	drain(t, sub)
	h.Resync()
	frames := drain(t, sub)
	require.Len(t, frames, 2)
	for _, f := range frames {
		require.Equal(t, "gap", f.Event)
	}
	h.Resync() // already gapped: nothing new
	require.Empty(t, drain(t, sub))
}

func TestChatHubTurnSizeCap(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	chunk := strings.Repeat("x", 2000)
	seq := int64(0)
	for range chatHubMaxTurnBytes / 2000 {
		seq++
		deliver(h, hubAgent, hubTurn, delta(seq, chunk))
	}
	require.Len(t, drain(t, sub), int(seq))
	seq++
	deliver(h, hubAgent, hubTurn, delta(seq, chunk))
	frames := drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, "gap", frames[0].Event)
	require.Nil(t, h.turns[hubTurn].text, "a gapped turn holds no text")
}

func TestChatHubLiveTurnCap(t *testing.T) {
	h := newChatStreamHub()
	for i := range chatHubMaxTurns {
		deliver(h, hubAgent, turnID(i), delta(1, "x"))
	}
	sub, _ := h.subscribe(hubAgent)
	deliver(h, hubAgent, turnID(chatHubMaxTurns), delta(1, "one too many"))
	frames := drain(t, sub)
	require.Len(t, frames, 1)
	require.Equal(t, "gap", frames[0].Event)

	// Stubs are bounded too.
	for i := chatHubMaxTurns + 1; i < chatHubMaxStubTurns+10; i++ {
		deliver(h, hubAgent, turnID(i), delta(1, "x"))
	}
	require.LessOrEqual(t, len(h.turns), chatHubMaxStubTurns)
}

func turnID(i int) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
}

func TestChatHubDropsASlowStream(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	for i := 1; i <= chatHubSubBuffer+1; i++ {
		deliver(h, hubAgent, hubTurn, delta(int64(i), "x"))
	}
	n := 0
	for range sub.C {
		n++
	}
	require.Equal(t, chatHubSubBuffer, n, "the buffer drains, then the channel is closed")
	h.unsubscribe(sub) // a second close must not panic
}

func TestChatHubPrunesIdleTurns(t *testing.T) {
	h := newChatStreamHub()
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	deliver(h, hubAgent, hubTurn, delta(1, "a"))
	deliver(h, hubAgent, hubTurn2, delta(1, "b"))
	deliver(h, hubAgent, hubTurn2, chatStreamEvent{Type: chatEventDone, MessageID: "m"})
	require.Contains(t, h.finished, hubTurn2)

	now = now.Add(chatHubTurnTTL + time.Second)
	_, catchUp := h.subscribe(hubAgent)
	require.Empty(t, catchUp)
	require.Empty(t, h.turns)
	require.Empty(t, h.finished)
}

func TestChatHubIgnoresMalformedAndForeignEvents(t *testing.T) {
	h := newChatStreamHub()
	sub, _ := h.subscribe(hubAgent)
	h.Deliver("not json")
	h.Deliver(`{"turn":"x","events":[]}`) // no agent
	deliver(h, hubAgent, hubTurn, chatStreamEvent{Seq: 1, Type: "bogus"})
	deliver(h, hubAgent, "", delta(1, "no turn"))
	require.Empty(t, drain(t, sub))

	// An event naming another agent for a known turn is ignored.
	deliver(h, hubAgent, hubTurn, delta(1, "a"))
	deliver(h, "agent-2", hubTurn, delta(2, "spoof"))
	frames := drain(t, sub)
	require.Len(t, frames, 1)
	_, catchUp := h.subscribe(hubAgent)
	require.Equal(t, "a", parseFrame(t, catchUp[0]).Data["text"])
}

func TestSSEFrameKeepsHTMLAndNewlinesSafe(t *testing.T) {
	raw := sseFrame("delta", "t:1", map[string]any{"text": "<b>a\nb</b>"})
	require.Equal(t, "id: t:1\nevent: delta\ndata: {\"text\":\"<b>a\\nb</b>\"}\n\n", raw)
}

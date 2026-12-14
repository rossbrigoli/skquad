package domain

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

var teBase = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func mark(seq int, kind string) ToolEventMark {
	return ToolEventMark{Seq: seq, Kind: kind, ReceivedAt: teBase}
}

func callNaming(seq, start int) ToolEventMark {
	m := mark(seq, ToolEventCall)
	m.StartSeq = &start
	return m
}

func honestStream(calls int) []ToolEventMark {
	out := []ToolEventMark{mark(0, ToolEventOpen)}
	for i := 1; i <= calls; i++ {
		out = append(out, mark(i, ToolEventCall))
	}
	return append(out, mark(calls+1, ToolEventClose))
}

func TestClassifyToolEventsNotReported(t *testing.T) {
	t.Parallel()
	if v := ClassifyToolEvents(false, TaskExecutionCompleted, honestStream(3)); v.Status != ToolEventsNotReported || v.LastSeq != nil {
		t.Fatalf("disabled: %+v", v)
	}
	if v := ClassifyToolEvents(true, TaskExecutionExpired, nil); v.Status != ToolEventsNotReported || len(v.Reasons) != 0 {
		t.Fatalf("no rows must never be a gap: %+v", v)
	}
}

func TestClassifyToolEventsComplete(t *testing.T) {
	t.Parallel()
	v := ClassifyToolEvents(true, TaskExecutionCompleted, honestStream(3))
	if v.Status != ToolEventsComplete || len(v.Reasons) != 0 {
		t.Fatalf("honest stream: %+v", v)
	}
	if v.LastSeq == nil || *v.LastSeq != 3 || v.Calls != 3 || v.Received != 5 {
		t.Fatalf("counts: %+v", v)
	}
	// open + close with no calls.
	v = ClassifyToolEvents(true, TaskExecutionBlocked, honestStream(0))
	if v.Status != ToolEventsComplete || *v.LastSeq != 0 {
		t.Fatalf("empty task: %+v", v)
	}
}

func TestClassifyToolEventsMissingSeq(t *testing.T) {
	t.Parallel()
	events := honestStream(6)
	events = slices.DeleteFunc(events, func(m ToolEventMark) bool { return m.Seq == 2 || m.Seq == 4 || m.Seq == 5 })
	v := ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if v.Status != ToolEventsGap || !slices.Equal(v.Reasons, []string{ToolEventsReasonMissingSeq}) {
		t.Fatalf("verdict: %+v", v)
	}
	want := []SeqRange{{2, 2}, {4, 5}}
	if !slices.Equal(v.MissingRanges, want) || v.Missing != 3 {
		t.Fatalf("ranges = %v (%d), want %v", v.MissingRanges, v.Missing, want)
	}

	// No open is a gap too.
	v = ClassifyToolEvents(true, TaskExecutionCompleted, honestStream(2)[1:])
	if !slices.Equal(v.Reasons, []string{ToolEventsReasonMissingSeq}) {
		t.Fatalf("no open: %+v", v)
	}
}

func TestClassifyToolEventsKeepsAtMostTwentyRanges(t *testing.T) {
	t.Parallel()
	events := []ToolEventMark{mark(0, ToolEventOpen)}
	for i := 2; i <= 100; i += 2 { // every odd seq missing: 50 ranges
		events = append(events, mark(i, ToolEventCall))
	}
	events = append(events, mark(101, ToolEventClose))
	v := ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if len(v.MissingRanges) != ToolEventsMaxRanges || v.Missing != 50 {
		t.Fatalf("ranges kept %d, missing %d", len(v.MissingRanges), v.Missing)
	}
}

func TestClassifyToolEventsMissingClose(t *testing.T) {
	t.Parallel()
	events := honestStream(2)
	events = events[:len(events)-1]
	v := ClassifyToolEvents(true, TaskExecutionExpired, events)
	if v.Status != ToolEventsGap || !slices.Equal(v.Reasons, []string{ToolEventsReasonMissingClose}) || *v.LastSeq != 2 {
		t.Fatalf("verdict: %+v", v)
	}
	// Still running: no close is expected yet.
	if v := ClassifyToolEvents(true, TaskExecutionActive, events); v.Status != ToolEventsComplete {
		t.Fatalf("active: %+v", v)
	}
}

func TestClassifyToolEventsPostCloseActivity(t *testing.T) {
	t.Parallel()
	// A call above the close's seq.
	events := append(honestStream(2), mark(5, ToolEventCall))
	v := ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if !slices.Contains(v.Reasons, ToolEventsReasonPostCloseActivity) {
		t.Fatalf("above close: %+v", v)
	}
	// A start above the close's seq.
	events = append(honestStream(2), mark(5, ToolEventStart))
	v = ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if !slices.Contains(v.Reasons, ToolEventsReasonPostCloseActivity) {
		t.Fatalf("start above close: %+v", v)
	}
	// Below the close but stored after it: the D4a start of a call that
	// was in flight when a timed-out execution closed. Not a gap.
	events = honestStream(2)
	events[1].ReceivedAt = teBase.Add(time.Second)
	v = ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if v.Status != ToolEventsComplete || len(v.Reasons) != 0 {
		t.Fatalf("late below close: %+v", v)
	}
}

func TestClassifyToolEventsSeqCap(t *testing.T) {
	t.Parallel()
	// The close reports more calls than the cap: seqs above it were
	// never stored, and only 1..cap is checked for holes.
	events := []ToolEventMark{mark(0, ToolEventOpen)}
	for i := 1; i <= ToolEventsSeqCap; i++ {
		events = append(events, mark(i, ToolEventCall))
	}
	events = append(events, mark(ToolEventsSeqCap+6, ToolEventClose))
	v := ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if !slices.Equal(v.Reasons, []string{ToolEventsReasonSeqCap}) || v.PastCap != 5 {
		t.Fatalf("verdict: %+v", v)
	}
	// A stored start/call above the cap (never written by ingest) also
	// counts.
	v = ClassifyToolEvents(true, TaskExecutionActive, []ToolEventMark{mark(0, ToolEventOpen), mark(ToolEventsSeqCap+1, ToolEventCall)})
	if !slices.Contains(v.Reasons, ToolEventsReasonSeqCap) {
		t.Fatalf("stored past cap: %+v", v)
	}
}

func TestClassifyToolEventsStartRules(t *testing.T) {
	t.Parallel()
	// open, start 1, call 2 naming 1, start 3 never answered, close.
	events := []ToolEventMark{
		mark(0, ToolEventOpen), mark(1, ToolEventStart), callNaming(2, 1),
		mark(3, ToolEventStart), mark(4, ToolEventClose),
	}
	v := ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if v.Status != ToolEventsComplete || v.Abandoned != 1 || v.Calls != 1 || v.Invalid != 0 {
		t.Fatalf("a start without a call is abandoned, not a gap: %+v", v)
	}
	// A call naming a seq that is not a start is invalid.
	events = []ToolEventMark{mark(0, ToolEventOpen), mark(1, ToolEventCall), callNaming(2, 1), mark(3, ToolEventClose)}
	v = ClassifyToolEvents(true, TaskExecutionCompleted, events)
	if v.Invalid != 1 || v.Calls != 1 || v.Status != ToolEventsComplete {
		t.Fatalf("invalid call: %+v", v)
	}
	// Without a close, the last start counts towards L.
	events = []ToolEventMark{mark(0, ToolEventOpen), mark(1, ToolEventCall), mark(3, ToolEventStart)}
	v = ClassifyToolEvents(true, TaskExecutionExpired, events)
	if *v.LastSeq != 3 || !slices.Equal(v.Reasons, []string{ToolEventsReasonMissingSeq, ToolEventsReasonMissingClose}) {
		t.Fatalf("crash during exec: %+v", v)
	}
}

func TestToolEventStorable(t *testing.T) {
	t.Parallel()
	one, two := 1, 2
	big := maxInt32 + 1
	cases := []struct {
		name string
		e    *ToolEvent
		want string
	}{
		{"open", &ToolEvent{Seq: 0, Kind: ToolEventOpen, Origin: ToolEventOriginTask}, ToolEventStorableOK},
		{"call", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, StartSeq: &one, Fields: json.RawMessage(`{"a":1}`)}, ToolEventStorableOK},
		{"nil", nil, ToolEventStorableInvalid},
		{"negative seq", &ToolEvent{Seq: -1, Kind: ToolEventCall, Origin: ToolEventOriginTask}, ToolEventStorableInvalid},
		{"seq past int32", &ToolEvent{Seq: big, Kind: ToolEventClose, Origin: ToolEventOriginTask}, ToolEventStorableInvalid},
		{"bad kind", &ToolEvent{Seq: 1, Kind: "end", Origin: ToolEventOriginTask}, ToolEventStorableInvalid},
		{"open not 0", &ToolEvent{Seq: 1, Kind: ToolEventOpen, Origin: ToolEventOriginTask}, ToolEventStorableInvalid},
		{"call at 0", &ToolEvent{Seq: 0, Kind: ToolEventCall, Origin: ToolEventOriginTask}, ToolEventStorableInvalid},
		{"bad origin", &ToolEvent{Seq: 1, Kind: ToolEventCall, Origin: "chat"}, ToolEventStorableInvalid},
		{"parent not below", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, ParentSeq: &two}, ToolEventStorableInvalid},
		{"start_seq not below", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, StartSeq: &two}, ToolEventStorableInvalid},
		{"start_seq on start", &ToolEvent{Seq: 2, Kind: ToolEventStart, Origin: ToolEventOriginTask, StartSeq: &one}, ToolEventStorableInvalid},
		{"bytes past int32", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, ArgsBytes: &big}, ToolEventStorableInvalid},
		{"fields not object", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`[1]`)}, ToolEventStorableInvalid},
		{"NUL in tool", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Tool: "a\x00b"}, ToolEventStorableInvalid},
		{"NUL in call_id", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, CallID: "a\x00"}, ToolEventStorableInvalid},
		{"invalid UTF-8 in error_class", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, ErrorClass: "a\xffb"}, ToolEventStorableInvalid},
		{"fields with a NUL escape", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`{"path":"a\u0000b"}`)}, ToolEventStorableInvalid},
		{"fields with a NUL escape in a key", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`{"a\u0000":1}`)}, ToolEventStorableInvalid},
		{"fields with a lone high surrogate", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`{"p":"\ud800x"}`)}, ToolEventStorableInvalid},
		{"fields with a lone low surrogate", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`{"p":"\udc00"}`)}, ToolEventStorableInvalid},
		{"fields with invalid UTF-8", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage("{\"p\":\"a\xffb\"}")}, ToolEventStorableInvalid},
		{"fields with an escaped backslash before u0000", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`{"p":"a\\u0000b"}`)}, ToolEventStorableOK},
		{"fields with a surrogate pair", &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: json.RawMessage(`{"p":"\ud83d\ude00 \u00e9"}`)}, ToolEventStorableOK},
		{"call past cap", &ToolEvent{Seq: ToolEventsSeqCap + 1, Kind: ToolEventCall, Origin: ToolEventOriginTask}, ToolEventStorableCapped},
		{"close past cap", &ToolEvent{Seq: ToolEventsSeqCap + 1, Kind: ToolEventClose, Origin: ToolEventOriginTask}, ToolEventStorableOK},
	}
	for _, tc := range cases {
		if got := ToolEventStorable(tc.e); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

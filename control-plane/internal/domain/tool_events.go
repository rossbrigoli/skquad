package domain

import (
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// In-pod tool-call events (ADR-0024). The agent runtime reports every tool
// call of a task execution; the control plane stores them in
// task_tool_events and, once the execution has ended, a reaper step
// classifies the sequence (ClassifyToolEvents) and writes the verdict onto
// the execution. Every event is a claim by the agent pod, never verified.

// Tool event kinds (task_tool_events.kind).
const (
	ToolEventOpen  = "open"
	ToolEventStart = "start"
	ToolEventCall  = "call"
	ToolEventClose = "close"
)

// Tool event origins (task_tool_events.origin).
const (
	ToolEventOriginTask          = "task"
	ToolEventOriginTaskSubagent  = "task_subagent"
	ToolEventOriginSpawnSubagent = "spawn_subagent"
)

// Values of task_executions.tool_events_status. ToolEventsPending (the empty string) is
// an execution the check has not looked at yet; rows that existed before
// migration 0078 read as not_reported and are never checked.
const (
	ToolEventsPending     = ""
	ToolEventsComplete    = "complete"
	ToolEventsGap         = "gap"
	ToolEventsNotReported = "not_reported"
)

// Gap reasons (ADR-0024 D6).
const (
	ToolEventsReasonMissingSeq        = "missing_seq"
	ToolEventsReasonMissingClose      = "missing_close"
	ToolEventsReasonPostCloseActivity = "post_close_activity"
	ToolEventsReasonSeqCap            = "seq_cap"
)

// Limits (ADR-0024 D5/D6). They are code constants on purpose: the runtime
// has none of its own.
const (
	// ToolEventsSeqCap is the highest seq a start or call event may carry;
	// later ones are skipped as capped. An execution holds at most
	// ToolEventsSeqCap+2 rows (open, calls, close).
	ToolEventsSeqCap = 20000
	// ToolEventsMaxRanges bounds the missing ranges a verdict keeps.
	ToolEventsMaxRanges = 20
	// ToolEventsCheckGrace is how long after an execution ended the check
	// waits before classifying it, so the runtime's final flush lands.
	ToolEventsCheckGrace = 2 * time.Minute
	// ToolEventsAuditAction is the audit_log action of a gap verdict.
	ToolEventsAuditAction = "task.tool_events_gap"
	// ToolEventsAuditActorLabel names the system actor of that row.
	ToolEventsAuditActorLabel = "tool-events-check"
)

// ToolEvent is one row of task_tool_events. Nullable integer columns are
// pointers so "not reported" stays distinct from zero.
type ToolEvent struct {
	ExecutionID string          `json:"execution_id"`
	Seq         int             `json:"seq"`
	Kind        string          `json:"kind"`
	Tool        string          `json:"tool,omitempty"`
	CallID      string          `json:"call_id,omitempty"`
	Origin      string          `json:"origin"`
	ParentSeq   *int            `json:"parent_seq,omitempty"`
	StartSeq    *int            `json:"start_seq,omitempty"`
	StartedAt   *time.Time      `json:"started_at,omitempty"`
	DurationMS  *int            `json:"duration_ms,omitempty"`
	OK          *bool           `json:"ok,omitempty"`
	ErrorClass  string          `json:"error_class,omitempty"`
	ArgsBytes   *int            `json:"args_bytes,omitempty"`
	ResultBytes *int            `json:"result_bytes,omitempty"`
	Fields      json.RawMessage `json:"fields"`
	ReceivedAt  time.Time       `json:"received_at"`
}

// ToolEventMark is the part of a stored event the classifier reads.
type ToolEventMark struct {
	Seq        int
	Kind       string
	StartSeq   *int
	ReceivedAt time.Time
}

// SeqRange is an inclusive range of sequence numbers.
type SeqRange struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// ToolEventsVerdict is the result of ClassifyToolEvents.
type ToolEventsVerdict struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons"`
	// LastSeq is L: the close's last_seq, or else the highest start/call
	// seq (0 when the execution reported none). Nil for not_reported.
	LastSeq *int `json:"last_seq,omitempty"`
	// Received counts stored rows of every kind.
	Received int `json:"received"`
	// Calls counts call events, Abandoned starts no call names, Invalid
	// calls whose start_seq names an event that is not a start.
	Calls     int `json:"calls"`
	Abandoned int `json:"abandoned"`
	Invalid   int `json:"invalid"`
	// MissingRanges holds at most ToolEventsMaxRanges ranges; Missing is
	// the full count of absent seqs in 1..min(L, cap).
	MissingRanges []SeqRange `json:"missing_ranges"`
	Missing       int        `json:"missing"`
	// PastCap counts calls beyond ToolEventsSeqCap that were not recorded.
	PastCap int `json:"past_cap"`
}

// ClassifyToolEvents turns an execution's stored events into a verdict
// (ADR-0024 D6, with the D4a start/call rules). It is pure: the check and
// the read route both call it.
//
//   - enabled=false: not_reported, events not read.
//   - no rows: not_reported (older runtime, endpoint absent, chat-path
//     execution). Never a gap.
//   - gap when any of: missing_seq (no open, or a seq in 1..min(L, cap)
//     absent), missing_close (the execution ended without a close),
//     post_close_activity (a start or call above the close's seq),
//     seq_cap (L above the cap, or a start/call stored
//     above it).
//   - otherwise complete.
//
// A start no call names is counted as abandoned: the close already
// reports it, so it adds no reason. A call naming a seq that is not a
// start is counted as invalid and not as a recorded call.
func ClassifyToolEvents(enabled bool, executionStatus TaskExecutionStatus, events []ToolEventMark) ToolEventsVerdict {
	if !enabled || len(events) == 0 {
		return ToolEventsVerdict{Status: ToolEventsNotReported, Reasons: []string{}, MissingRanges: []SeqRange{}}
	}
	v := ToolEventsVerdict{Received: len(events), Reasons: []string{}, MissingRanges: []SeqRange{}}

	kinds := make(map[int]string, len(events))
	var closeEv *ToolEventMark
	hasOpen := false
	highest := 0
	for i := range events {
		e := &events[i]
		kinds[e.Seq] = e.Kind
		switch e.Kind {
		case ToolEventOpen:
			hasOpen = true
		case ToolEventClose:
			if closeEv == nil || e.Seq < closeEv.Seq {
				closeEv = e
			}
		case ToolEventStart, ToolEventCall:
			if e.Seq > highest {
				highest = e.Seq
			}
		}
	}

	named := map[int]bool{}
	pastCapStored := false
	for i := range events {
		e := &events[i]
		if e.Kind != ToolEventCall && e.Kind != ToolEventStart {
			continue
		}
		if e.Seq > ToolEventsSeqCap {
			pastCapStored = true
		}
		if e.Kind != ToolEventCall {
			continue
		}
		if e.StartSeq != nil {
			if kinds[*e.StartSeq] != ToolEventStart {
				v.Invalid++
				continue
			}
			named[*e.StartSeq] = true
		}
		v.Calls++
	}
	for seq, kind := range kinds {
		if kind == ToolEventStart && !named[seq] {
			v.Abandoned++
		}
	}

	last := highest
	if closeEv != nil {
		last = closeEv.Seq - 1
	}
	v.LastSeq = &last

	reasons := map[string]bool{}
	upper := min(last, ToolEventsSeqCap)
	v.MissingRanges, v.Missing = missingSeqRanges(kinds, upper)
	if !hasOpen || v.Missing > 0 {
		reasons[ToolEventsReasonMissingSeq] = true
	}
	if closeEv == nil && executionStatus != TaskExecutionActive {
		reasons[ToolEventsReasonMissingClose] = true
	}
	if closeEv != nil && postCloseActivity(events, closeEv) {
		reasons[ToolEventsReasonPostCloseActivity] = true
	}
	if last > ToolEventsSeqCap || pastCapStored {
		reasons[ToolEventsReasonSeqCap] = true
		v.PastCap = max(last-ToolEventsSeqCap, 0)
	}

	for _, r := range []string{
		ToolEventsReasonMissingSeq, ToolEventsReasonMissingClose,
		ToolEventsReasonPostCloseActivity, ToolEventsReasonSeqCap,
	} {
		if reasons[r] {
			v.Reasons = append(v.Reasons, r)
		}
	}
	if len(v.Reasons) > 0 {
		v.Status = ToolEventsGap
	} else {
		v.Status = ToolEventsComplete
	}
	return v
}

// missingSeqRanges returns the absent seqs in 1..upper as at most
// ToolEventsMaxRanges ranges, plus the full count.
func missingSeqRanges(kinds map[int]string, upper int) ([]SeqRange, int) {
	ranges := []SeqRange{}
	missing := 0
	if upper < 1 {
		return ranges, 0
	}
	present := make([]int, 0, len(kinds))
	for seq := range kinds {
		if seq >= 1 && seq <= upper {
			present = append(present, seq)
		}
	}
	sort.Ints(present)
	next := 1
	add := func(from, to int) {
		missing += to - from + 1
		if len(ranges) < ToolEventsMaxRanges {
			ranges = append(ranges, SeqRange{From: from, To: to})
		}
	}
	for _, seq := range present {
		if seq > next {
			add(next, seq-1)
		}
		next = seq + 1
	}
	if next <= upper {
		add(next, upper)
	}
	return ranges, missing
}

// postCloseActivity reports a start or call above the close's seq. An
// honest runtime never sends one: its close names last_seq after every
// begin, and begin is refused once closed. Arrival time is not used: a
// D4a synchronous POST that was in flight when a timed-out execution
// closed can be stored after the close, with a seq below it, by an
// honest runtime. A late event below the close either duplicates a row
// the close batch stored (ignored) or fills a hole, which needs the
// agent credential and the fence (the subverted-pod case ADR-0024 does
// not claim to catch).
func postCloseActivity(events []ToolEventMark, closeEv *ToolEventMark) bool {
	for _, e := range events {
		if e.Kind != ToolEventCall && e.Kind != ToolEventStart {
			continue
		}
		if e.Seq > closeEv.Seq {
			return true
		}
	}
	return false
}

// ToolEventsExecution is one execution's tool-event state for the read
// route (task_executions columns plus identity).
type ToolEventsExecution struct {
	ExecutionID     string              `json:"execution_id"`
	AgentID         string              `json:"agent_id"`
	ExecutionStatus TaskExecutionStatus `json:"execution_status"`
	StartedAt       time.Time           `json:"started_at"`
	CompletedAt     *time.Time          `json:"completed_at,omitempty"`
	Status          string              `json:"tool_events_status"`
	LastSeq         *int                `json:"tool_events_last_seq,omitempty"`
	CheckedAt       *time.Time          `json:"tool_events_checked_at,omitempty"`
}

// ToolEventsCheck reports one execution the check classified.
type ToolEventsCheck struct {
	ExecutionID string
	TaskID      string
	Status      string
	Reasons     []string
}

// Storability of one event as the store sees it (ToolEventStorable).
const (
	ToolEventStorableOK      = ""
	ToolEventStorableInvalid = "invalid"
	ToolEventStorableCapped  = "capped"
)

const maxInt32 = 1<<31 - 1

// ToolEventStorable is the store's last guard before the INSERT: it
// rejects anything a task_tool_events CHECK, an integer column, a text
// column (NUL, invalid UTF-8) or the jsonb column (invalid UTF-8, a
// \u0000 escape, an unpaired surrogate escape) would refuse, so one bad
// event can never fail a batch and both stores accept the same events. The
// ingest normaliser applies the full ADR-0024 D5 rules first; this only
// repeats the ones the table depends on, and marks start/call events past
// ToolEventsSeqCap as capped.
func ToolEventStorable(e *ToolEvent) string {
	if e == nil || e.Seq < 0 || e.Seq > maxInt32 {
		return ToolEventStorableInvalid
	}
	switch e.Kind {
	case ToolEventOpen, ToolEventStart, ToolEventCall, ToolEventClose:
	default:
		return ToolEventStorableInvalid
	}
	if (e.Kind == ToolEventOpen) != (e.Seq == 0) {
		return ToolEventStorableInvalid
	}
	switch e.Origin {
	case ToolEventOriginTask, ToolEventOriginTaskSubagent, ToolEventOriginSpawnSubagent:
	default:
		return ToolEventStorableInvalid
	}
	if e.ParentSeq != nil && (*e.ParentSeq < 1 || *e.ParentSeq >= e.Seq) {
		return ToolEventStorableInvalid
	}
	if e.StartSeq != nil && (e.Kind != ToolEventCall || *e.StartSeq < 0 || *e.StartSeq >= e.Seq) {
		return ToolEventStorableInvalid
	}
	for _, n := range []*int{e.DurationMS, e.ArgsBytes, e.ResultBytes} {
		if n != nil && (*n < 0 || *n > maxInt32) {
			return ToolEventStorableInvalid
		}
	}
	for _, text := range []string{e.Tool, e.CallID, e.ErrorClass} {
		if !storableText(text) {
			return ToolEventStorableInvalid
		}
	}
	if len(e.Fields) > 0 && (!json.Valid(e.Fields) || e.Fields[0] != '{' || !utf8.Valid(e.Fields) || !jsonbEscapesOK(e.Fields)) {
		return ToolEventStorableInvalid
	}
	if (e.Kind == ToolEventStart || e.Kind == ToolEventCall) && e.Seq > ToolEventsSeqCap {
		return ToolEventStorableCapped
	}
	return ToolEventStorableOK
}

// storableText reports whether Postgres accepts s in a text column: valid
// UTF-8 without NUL.
func storableText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// jsonbEscapesOK reports whether the \u escapes of a valid JSON document
// are ones jsonb accepts: no \u0000 and no unpaired surrogate. Outside
// strings valid JSON has no backslash, so the bytes can be scanned
// without tracking string boundaries.
func jsonbEscapesOK(doc []byte) bool {
	for i := 0; i < len(doc); i++ {
		if doc[i] != '\\' {
			continue
		}
		if i+1 >= len(doc) || doc[i+1] != 'u' {
			i++ // a two-byte escape such as \\ or \"
			continue
		}
		r, ok := hexEscape(doc, i)
		if !ok || r == 0 {
			return false
		}
		switch {
		case r >= 0xDC00 && r <= 0xDFFF:
			return false
		case r >= 0xD800 && r <= 0xDBFF:
			lo, ok := hexEscape(doc, i+6)
			if !ok || lo < 0xDC00 || lo > 0xDFFF {
				return false
			}
			i += 6
		}
		i += 5
	}
	return true
}

// hexEscape decodes the \uXXXX escape at doc[i:].
func hexEscape(doc []byte, i int) (rune, bool) {
	if i+6 > len(doc) || doc[i] != '\\' || doc[i+1] != 'u' {
		return 0, false
	}
	var b [2]byte
	if _, err := hex.Decode(b[:], doc[i+2:i+6]); err != nil {
		return 0, false
	}
	// Four hex digits are exactly 16 bits: widening, no overflow.
	return rune(uint16(b[0])<<8 | uint16(b[1])), true
}

package storage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// ToolEventStore persists in-pod tool-call events per task execution and
// the gap check's verdict (ADR-0024, migration 0078).
type ToolEventStore interface {
	// RecordToolEvents stores one ingest batch in one transaction. It
	// locks the execution row FOR KEY SHARE (heartbeats still run; the
	// gap check's FOR UPDATE waits), then checks it: ErrNotFound when the
	// execution is unknown or belongs to another task or agent,
	// ErrToolEventsFence when the fencing token differs (constant-time
	// compare), ErrToolEventsClosed once the execution has ended and been
	// checked. Each event passes domain.ToolEventStorable; the rest are
	// inserted with ON CONFLICT DO NOTHING, so a resend is idempotent and
	// the first write wins. Any other error is a store failure.
	RecordToolEvents(ctx context.Context, batch ToolEventBatch) (*ToolEventsRecorded, error)
	// ListToolEvents returns an execution's events with seq > afterSeq,
	// by seq, at most limit.
	ListToolEvents(ctx context.Context, executionID string, afterSeq int, limit int) ([]*domain.ToolEvent, error)
	// ListToolEventMarks returns what the classifier reads (seq, kind,
	// start_seq, received_at) for every event of an execution, by seq.
	ListToolEventMarks(ctx context.Context, executionID string) ([]domain.ToolEventMark, error)
	// ListToolEventStatuses returns a task's executions with their
	// tool-event columns, newest first, at most 20.
	ListToolEventStatuses(ctx context.Context, taskID string) ([]domain.ToolEventsExecution, error)
	// GetToolEventStatus returns one execution of a task with its
	// tool-event columns, however old: the read route names executions
	// past the newest 20. ErrNotFound unless the execution belongs to the
	// task.
	GetToolEventStatus(ctx context.Context, taskID, executionID string) (*domain.ToolEventsExecution, error)
	// CheckEndedToolEvents classifies up to limit ended executions whose
	// status is still pending and that ended before cutoff, oldest first.
	// Each one gets its own short transaction: the row is taken FOR
	// UPDATE SKIP LOCKED (so concurrent replicas never check the same
	// execution), classified, its three columns written and, for a gap,
	// the task.tool_events_gap audit row inserted in the same
	// transaction. enabled=false marks them not_reported without reading
	// their events. Returns what it classified.
	CheckEndedToolEvents(ctx context.Context, cutoff time.Time, limit int, enabled bool) ([]domain.ToolEventsCheck, error)
}

// ToolEventBatch is one ingest request after normalisation.
type ToolEventBatch struct {
	ExecutionID  string
	TaskID       string
	AgentID      string
	FencingToken string
	Events       []*domain.ToolEvent
}

// ToolEventsRecorded is RecordToolEvents' answer. Stored and Duplicates
// list seqs so a fail-closed runtime can see its start event either way.
type ToolEventsRecorded struct {
	Stored     []int
	Duplicates []int
	Invalid    int
	Capped     int
}

// ErrToolEventsClosed: the execution ended and its tool events were
// already checked; nothing may land under the verdict (HTTP 410).
var ErrToolEventsClosed = errors.New("storage: tool events closed")

// ErrToolEventsFence: the fencing token does not match the execution
// (HTTP 409).
var ErrToolEventsFence = fmt.Errorf("%w: fence mismatch", ErrConflict)

// storableToolEvents runs domain.ToolEventStorable over a batch and
// returns the events to insert sorted by seq (stable, so the first of two
// events with one seq still wins), with the invalid and capped counts.
// Both stores insert in this order: two overlapping batches then take
// their insert locks in the same order and cannot deadlock, whatever order
// the runtime listed them in.
func storableToolEvents(events []*domain.ToolEvent) (ordered []*domain.ToolEvent, invalid, capped int) {
	ordered = make([]*domain.ToolEvent, 0, len(events))
	for _, e := range events {
		switch domain.ToolEventStorable(e) {
		case domain.ToolEventStorableInvalid:
			invalid++
		case domain.ToolEventStorableCapped:
			capped++
		default:
			ordered = append(ordered, e)
		}
	}
	slices.SortStableFunc(ordered, func(a, b *domain.ToolEvent) int { return cmp.Compare(a.Seq, b.Seq) })
	return ordered, invalid, capped
}

// maxToolEventStatuses bounds ListToolEventStatuses.
const maxToolEventStatuses = 20

// toolEventsGapAudit builds the audit row of a gap verdict (ADR-0024 D6):
// a system actor (nil UUID, labelled), resource the task, no gate,
// reason or outcome key so the audit views read it as a plain change.
func toolEventsGapAudit(executionID, taskID, agentID, squadID string, execStatus domain.TaskExecutionStatus, v domain.ToolEventsVerdict) (*domain.AuditEntry, error) {
	md := map[string]any{
		"actor_label":      domain.ToolEventsAuditActorLabel,
		"execution_id":     executionID,
		"agent_id":         agentID,
		"execution_status": string(execStatus),
		"reasons":          v.Reasons,
		"last_seq":         v.LastSeq,
		"received":         v.Received,
		"missing_ranges":   v.MissingRanges,
	}
	if v.PastCap > 0 {
		md["past_cap"] = v.PastCap
	}
	raw, err := json.Marshal(md)
	if err != nil {
		return nil, err
	}
	return &domain.AuditEntry{
		ActorType:    "system",
		ActorID:      uuid.Nil.String(),
		Action:       domain.ToolEventsAuditAction,
		ResourceType: "task",
		ResourceID:   taskID,
		SquadID:      squadID,
		Metadata:     raw,
	}, nil
}

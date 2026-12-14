package storage

// ADR-0024: in-memory ToolEventStore. Mirrors postgres_tool_events.go;
// the store lock held across each method stands in for the row locks.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type memToolEvents struct {
	status    string
	lastSeq   *int
	checkedAt *time.Time
	events    map[int]*domain.ToolEvent
	hasClose  bool
}

func (m *MemoryStore) toolEventsLocked(executionID string) *memToolEvents {
	st, ok := m.toolEvents[executionID]
	if !ok {
		st = &memToolEvents{events: map[int]*domain.ToolEvent{}}
		m.toolEvents[executionID] = st
	}
	return st
}

func (m *MemoryStore) dropTaskToolEventsLocked(taskID string) {
	for id, exec := range m.taskExecs {
		if exec.TaskID == taskID {
			delete(m.toolEvents, id)
		}
	}
}

func cloneToolEvent(e *domain.ToolEvent) *domain.ToolEvent {
	out := *e
	out.Fields = append(json.RawMessage(nil), e.Fields...)
	return &out
}

// RecordToolEvents implements ToolEventStore.
func (m *MemoryStore) RecordToolEvents(_ context.Context, b ToolEventBatch) (*ToolEventsRecorded, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exec, ok := m.taskExecs[b.ExecutionID]
	if !ok {
		return nil, ErrNotFound
	}
	if _, ok := m.tasks[exec.TaskID]; !ok {
		return nil, ErrNotFound
	}
	st := m.toolEventsLocked(b.ExecutionID)
	if err := checkToolEventExecution(b, exec.TaskID, exec.AgentID, exec.FencingToken, exec.Status, st.status); err != nil {
		return nil, err
	}
	ordered, invalid, capped := storableToolEvents(b.Events)
	res := &ToolEventsRecorded{Stored: []int{}, Duplicates: []int{}, Invalid: invalid, Capped: capped}
	now := time.Now().UTC()
	for _, e := range ordered {
		if _, dup := st.events[e.Seq]; dup || (e.Kind == domain.ToolEventClose && st.hasClose) {
			res.Duplicates = append(res.Duplicates, e.Seq)
			continue
		}
		stored := cloneToolEvent(e)
		stored.ExecutionID = b.ExecutionID
		if len(stored.Fields) == 0 {
			stored.Fields = json.RawMessage(`{}`)
		}
		stored.ReceivedAt = now
		st.events[e.Seq] = stored
		if e.Kind == domain.ToolEventClose {
			st.hasClose = true
		}
		res.Stored = append(res.Stored, e.Seq)
	}
	return res, nil
}

func (st *memToolEvents) sorted() []*domain.ToolEvent {
	out := make([]*domain.ToolEvent, 0, len(st.events))
	for _, e := range st.events {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b *domain.ToolEvent) int { return a.Seq - b.Seq })
	return out
}

// ListToolEvents implements ToolEventStore.
func (m *MemoryStore) ListToolEvents(_ context.Context, executionID string, afterSeq int, limit int) ([]*domain.ToolEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := []*domain.ToolEvent{}
	st, ok := m.toolEvents[executionID]
	if !ok {
		return out, nil
	}
	for _, e := range st.sorted() {
		if e.Seq <= afterSeq {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, cloneToolEvent(e))
	}
	return out, nil
}

// ListToolEventMarks implements ToolEventStore.
func (m *MemoryStore) ListToolEventMarks(_ context.Context, executionID string) ([]domain.ToolEventMark, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.toolEventMarksLocked(executionID), nil
}

func (m *MemoryStore) toolEventMarksLocked(executionID string) []domain.ToolEventMark {
	out := []domain.ToolEventMark{}
	st, ok := m.toolEvents[executionID]
	if !ok {
		return out
	}
	for _, e := range st.sorted() {
		mark := domain.ToolEventMark{Seq: e.Seq, Kind: e.Kind, ReceivedAt: e.ReceivedAt}
		if e.StartSeq != nil {
			v := *e.StartSeq
			mark.StartSeq = &v
		}
		out = append(out, mark)
	}
	return out
}

// ListToolEventStatuses implements ToolEventStore.
func (m *MemoryStore) ListToolEventStatuses(_ context.Context, taskID string) ([]domain.ToolEventsExecution, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []domain.ToolEventsExecution{}
	for _, exec := range m.taskExecs {
		if exec.TaskID != taskID {
			continue
		}
		out = append(out, m.toolEventsExecutionLocked(exec))
	}
	slices.SortFunc(out, func(a, b domain.ToolEventsExecution) int {
		if !a.StartedAt.Equal(b.StartedAt) {
			return b.StartedAt.Compare(a.StartedAt)
		}
		return strings.Compare(a.ExecutionID, b.ExecutionID)
	})
	if len(out) > maxToolEventStatuses {
		out = out[:maxToolEventStatuses]
	}
	return out, nil
}

// GetToolEventStatus implements ToolEventStore.
func (m *MemoryStore) GetToolEventStatus(_ context.Context, taskID, executionID string) (*domain.ToolEventsExecution, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	exec, ok := m.taskExecs[executionID]
	if !ok || exec.TaskID != taskID {
		return nil, ErrNotFound
	}
	x := m.toolEventsExecutionLocked(exec)
	return &x, nil
}

func (m *MemoryStore) toolEventsExecutionLocked(exec *domain.TaskExecution) domain.ToolEventsExecution {
	x := domain.ToolEventsExecution{
		ExecutionID:     exec.ID,
		AgentID:         exec.AgentID,
		ExecutionStatus: exec.Status,
		StartedAt:       exec.StartedAt,
	}
	if !exec.CompletedAt.IsZero() {
		at := exec.CompletedAt
		x.CompletedAt = &at
	}
	if st, ok := m.toolEvents[exec.ID]; ok {
		x.Status, x.LastSeq, x.CheckedAt = st.status, st.lastSeq, st.checkedAt
	}
	return x
}

// CheckEndedToolEvents implements ToolEventStore.
func (m *MemoryStore) CheckEndedToolEvents(ctx context.Context, cutoff time.Time, limit int, enabled bool) ([]domain.ToolEventsCheck, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending := m.uncheckedEndedExecsLocked(cutoff)
	out := []domain.ToolEventsCheck{}
	for _, exec := range pending {
		if len(out) >= limit {
			break
		}
		check, err := m.checkToolEventsLocked(ctx, exec, enabled)
		if err != nil {
			return out, err
		}
		out = append(out, check)
	}
	return out, nil
}

// uncheckedEndedExecsLocked returns the executions of existing tasks that
// ended before cutoff and whose tool events are not yet classified,
// oldest completion first.
func (m *MemoryStore) uncheckedEndedExecsLocked(cutoff time.Time) []*domain.TaskExecution {
	pending := []*domain.TaskExecution{}
	for _, exec := range m.taskExecs {
		if exec.Status == domain.TaskExecutionActive || exec.CompletedAt.IsZero() || !exec.CompletedAt.Before(cutoff) {
			continue
		}
		if st, ok := m.toolEvents[exec.ID]; ok && st.status != domain.ToolEventsPending {
			continue
		}
		if _, ok := m.tasks[exec.TaskID]; !ok {
			continue
		}
		pending = append(pending, exec)
	}
	slices.SortFunc(pending, func(a, b *domain.TaskExecution) int { return a.CompletedAt.Compare(b.CompletedAt) })
	return pending
}

// checkToolEventsLocked classifies one ended execution, stores the
// verdict and, for a gap, records the audit entry.
func (m *MemoryStore) checkToolEventsLocked(ctx context.Context, exec *domain.TaskExecution, enabled bool) (domain.ToolEventsCheck, error) {
	var marks []domain.ToolEventMark
	if enabled {
		marks = m.toolEventMarksLocked(exec.ID)
	}
	v := domain.ClassifyToolEvents(enabled, exec.Status, marks)
	st := m.toolEventsLocked(exec.ID)
	now := time.Now().UTC()
	st.status, st.lastSeq, st.checkedAt = v.Status, v.LastSeq, &now
	if v.Status == domain.ToolEventsGap {
		task := m.tasks[exec.TaskID]
		entry, err := toolEventsGapAudit(exec.ID, exec.TaskID, exec.AgentID, task.SquadID, exec.Status, v)
		if err != nil {
			return domain.ToolEventsCheck{}, err
		}
		m.drainPendingAuditsLocked(WithPendingAudit(ctx, entry), exec.TaskID)
	}
	return domain.ToolEventsCheck{ExecutionID: exec.ID, TaskID: exec.TaskID, Status: v.Status, Reasons: v.Reasons}, nil
}

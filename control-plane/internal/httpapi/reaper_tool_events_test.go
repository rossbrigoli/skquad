package httpapi

// ADR-0024 D6: the tool-event gap check as a reaper step.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// reapFailStore fails every reap and counts gap checks.
type reapFailStore struct {
	*storage.MemoryStore
	checks  atomic.Int32
	enabled atomic.Bool
}

func (s *reapFailStore) ReapExpiredTaskExecutions(context.Context, time.Time) ([]domain.ReapedExecution, error) {
	return nil, errors.New("reap failed")
}

func (s *reapFailStore) CheckEndedToolEvents(ctx context.Context, cutoff time.Time, limit int, enabled bool) ([]domain.ToolEventsCheck, error) {
	s.checks.Add(1)
	s.enabled.Store(enabled)
	return s.MemoryStore.CheckEndedToolEvents(ctx, cutoff, limit, enabled)
}

// endedExecution seeds a claimed task with the given events and ends it
// (complete=false leaves no close and expires nothing: the caller decides).
func endedExecution(t *testing.T, store *storage.MemoryStore, raws ...string) (*domain.Task, *domain.Task) {
	t.Helper()
	ctx := context.Background()
	owner, err := store.UpsertUser(ctx, &domain.User{OIDCIssuer: "i", OIDCSubject: t.Name(), Email: "o@example.com", Name: "O"})
	require.NoError(t, err)
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "reaper-te", OwnerID: owner.ID, Status: domain.SquadActive})
	require.NoError(t, err)
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "a", Status: domain.AgentIdle})
	require.NoError(t, err)
	board, err := store.GetBoard(ctx, squad.ID)
	require.NoError(t, err)
	task, err := store.CreateTask(ctx, &domain.Task{BoardID: board.ID, SquadID: squad.ID, Title: "t", Status: domain.TaskTodo,
		AssigneeAgentID: agent.ID, CreatedByType: "user", CreatedByID: owner.ID})
	require.NoError(t, err)
	claimed, err := store.ClaimNextTask(ctx, agent.ID, "w", time.Minute)
	require.NoError(t, err)
	var events []*domain.ToolEvent
	for _, raw := range raws {
		e, ok := normaliseToolEvent(json.RawMessage(raw))
		require.True(t, ok, raw)
		events = append(events, e)
	}
	_, err = store.RecordToolEvents(ctx, storage.ToolEventBatch{ExecutionID: claimed.ExecutionID, TaskID: task.ID,
		AgentID: agent.ID, FencingToken: claimed.FencingToken, Events: events})
	require.NoError(t, err)
	_, err = store.CompleteTaskExecution(ctx, agent.ID, task.ID, claimed.ExecutionID, claimed.FencingToken, domain.TaskInReview, "done")
	require.NoError(t, err)
	return task, claimed
}

func gapAuditRows(t *testing.T, store *storage.MemoryStore, squadID string) []*domain.AuditEntry {
	t.Helper()
	entries, err := store.ListAudit(context.Background(), squadID, 100)
	require.NoError(t, err)
	out := []*domain.AuditEntry{}
	for _, e := range entries {
		if e.Action == domain.ToolEventsAuditAction {
			out = append(out, e)
		}
	}
	return out
}

func TestReaperTickChecksToolEventsWhenReapFails(t *testing.T) {
	store := &reapFailStore{MemoryStore: storage.NewMemoryStore()}
	runReaperTick(context.Background(), store, 0, true, time.Now())
	require.Equal(t, int32(1), store.checks.Load())
	require.True(t, store.enabled.Load())
	runReaperTick(context.Background(), store, 0, false, time.Now())
	require.Equal(t, int32(2), store.checks.Load())
	require.False(t, store.enabled.Load())
}

func TestReaperTickToolEventsGraceAndVerdict(t *testing.T) {
	store := storage.NewMemoryStore()
	task, claimed := endedExecution(t, store, `{"seq":0,"kind":"open"}`,
		`{"seq":1,"kind":"call","tool":"read","call_id":"`+teCallID+`"}`)
	gapsBefore := readCounter(t, metrics.ToolEventsChecks, domain.ToolEventsGap)

	// Inside the 2-minute grace: not checked yet.
	runReaperTick(context.Background(), store, 0, true, time.Now())
	statuses, err := store.ListToolEventStatuses(context.Background(), task.ID)
	require.NoError(t, err)
	require.Equal(t, domain.ToolEventsPending, statuses[0].Status)

	// Past the grace: a gap (no close), one audit row, counted once.
	later := time.Now().Add(domain.ToolEventsCheckGrace + time.Second)
	runReaperTick(context.Background(), store, 0, true, later)
	runReaperTick(context.Background(), store, 0, true, later)
	statuses, err = store.ListToolEventStatuses(context.Background(), task.ID)
	require.NoError(t, err)
	require.Equal(t, domain.ToolEventsGap, statuses[0].Status)
	require.Equal(t, 1, *statuses[0].LastSeq)
	require.Equal(t, gapsBefore+1, readCounter(t, metrics.ToolEventsChecks, domain.ToolEventsGap))

	rows := gapAuditRows(t, store, task.SquadID)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, "system", row.ActorType)
	require.Equal(t, "00000000-0000-0000-0000-000000000000", row.ActorID)
	require.Equal(t, "task", row.ResourceType)
	require.Equal(t, task.ID, row.ResourceID)
	var md map[string]any
	require.NoError(t, json.Unmarshal(row.Metadata, &md))
	require.Equal(t, domain.ToolEventsAuditActorLabel, md["actor_label"])
	require.Equal(t, claimed.ExecutionID, md["execution_id"])
	require.Equal(t, "completed", md["execution_status"])
	require.Equal(t, []any{domain.ToolEventsReasonMissingClose}, md["reasons"])
	for _, k := range []string{"gate", "reason", "outcome"} {
		require.NotContains(t, md, k)
	}
}

func TestReaperTickToolEventsDisabledMarksNotReported(t *testing.T) {
	store := storage.NewMemoryStore()
	task, _ := endedExecution(t, store, `{"seq":0,"kind":"open"}`)
	runReaperTick(context.Background(), store, 0, false, time.Now().Add(time.Hour))
	statuses, err := store.ListToolEventStatuses(context.Background(), task.ID)
	require.NoError(t, err)
	require.Equal(t, domain.ToolEventsNotReported, statuses[0].Status)
	require.Nil(t, statuses[0].LastSeq)
	require.Empty(t, gapAuditRows(t, store, task.SquadID))
}

func TestReaperTickConcurrentCheckersWriteOneAuditRow(t *testing.T) {
	store := storage.NewMemoryStore()
	task, _ := endedExecution(t, store, `{"seq":0,"kind":"open"}`)
	later := time.Now().Add(time.Hour)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runReaperTick(context.Background(), store, 0, true, later)
		}()
	}
	wg.Wait()
	require.Len(t, gapAuditRows(t, store, task.SquadID), 1)
}

// ADR-0024: ToolEventStore contract, run against the memory store and
// (when SKQUAD_TEST_DATABASE_URL is set) a throwaway Postgres database so
// the two implementations stay identical. The Postgres-only tests cover
// what the memory store cannot: row locks, transactions and migration
// 0078 on existing rows.

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type toolEventParityStore interface {
	ToolEventStore
	UpsertUser(ctx context.Context, u *domain.User) (*domain.User, error)
	CreateSquad(ctx context.Context, s *domain.Squad) (*domain.Squad, error)
	CreateAgent(ctx context.Context, a *domain.Agent) (*domain.Agent, error)
	GetBoard(ctx context.Context, squadID string) (*domain.Board, error)
	CreateTask(ctx context.Context, t *domain.Task) (*domain.Task, error)
	ClaimNextTask(ctx context.Context, agentID string, workerID string, leaseFor time.Duration) (*domain.Task, error)
	CompleteTaskExecution(ctx context.Context, agentID string, taskID string, executionID string, fencingToken string, status domain.TaskStatus, summary string) (*domain.Task, error)
	DeleteTask(ctx context.Context, id string) error
	ListAudit(ctx context.Context, squadID string, limit int) ([]*domain.AuditEntry, error)
}

type teFixture struct {
	squadID, agentID, taskID, execID, fence string
}

func newTEFixture(t *testing.T, store toolEventParityStore) teFixture {
	t.Helper()
	ctx := context.Background()
	tag := uuid.NewString()[:8]
	user, err := store.UpsertUser(ctx, &domain.User{OIDCIssuer: "https://issuer.test", OIDCSubject: "te-" + tag,
		Email: "te-" + tag + "@example.test", Name: "TE"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "te-" + tag, OwnerID: user.ID, Status: domain.SquadActive})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "te-agent-" + tag, Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	board, err := store.GetBoard(ctx, squad.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, &domain.Task{BoardID: board.ID, SquadID: squad.ID, Title: "te", Status: domain.TaskTodo,
		AssigneeAgentID: agent.ID, CreatedByType: "user", CreatedByID: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNextTask(ctx, agent.ID, "w", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return teFixture{squadID: squad.ID, agentID: agent.ID, taskID: task.ID, execID: claimed.ExecutionID, fence: claimed.FencingToken}
}

func (f teFixture) batch(events ...*domain.ToolEvent) ToolEventBatch {
	return ToolEventBatch{ExecutionID: f.execID, TaskID: f.taskID, AgentID: f.agentID, FencingToken: f.fence, Events: events}
}

func (f teFixture) complete(t *testing.T, store toolEventParityStore) {
	t.Helper()
	if _, err := store.CompleteTaskExecution(context.Background(), f.agentID, f.taskID, f.execID, f.fence, domain.TaskInReview, "done"); err != nil {
		t.Fatal(err)
	}
}

func teOpen() *domain.ToolEvent {
	return &domain.ToolEvent{Seq: 0, Kind: domain.ToolEventOpen, Origin: domain.ToolEventOriginTask, Fields: json.RawMessage(`{"runtime_version":"0.1"}`)}
}

func teCall(seq int) *domain.ToolEvent {
	ok := true
	n := 12
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	return &domain.ToolEvent{Seq: seq, Kind: domain.ToolEventCall, Tool: "read", CallID: strings.Repeat("a", 32),
		Origin: domain.ToolEventOriginTask, OK: &ok, ArgsBytes: &n, StartedAt: &at, Fields: json.RawMessage(`{"path":"a.txt"}`)}
}

func teClose(seq int) *domain.ToolEvent {
	return &domain.ToolEvent{Seq: seq, Kind: domain.ToolEventClose, Origin: domain.ToolEventOriginTask,
		Fields: json.RawMessage(fmt.Sprintf(`{"last_seq":%d,"reason":"complete"}`, seq-1))}
}

func mustRecord(t *testing.T, store ToolEventStore, b ToolEventBatch) *ToolEventsRecorded {
	t.Helper()
	res, err := store.RecordToolEvents(context.Background(), b)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	return res
}

func teStatus(t *testing.T, store ToolEventStore, taskID, execID string) domain.ToolEventsExecution {
	t.Helper()
	list, err := store.ListToolEventStatuses(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.ExecutionID == execID {
			return x
		}
	}
	t.Fatalf("execution %s not listed", execID)
	return domain.ToolEventsExecution{}
}

func teGapRows(t *testing.T, store toolEventParityStore, squadID string) []*domain.AuditEntry {
	t.Helper()
	all, err := store.ListAudit(context.Background(), squadID, 500)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(e *domain.AuditEntry) bool { return e.Action != domain.ToolEventsAuditAction })
}

// checkAll runs the check with a cutoff past every ended execution.
func checkAll(t *testing.T, store ToolEventStore, enabled bool) []domain.ToolEventsCheck {
	t.Helper()
	checks, err := store.CheckEndedToolEvents(context.Background(), time.Now().Add(time.Minute), 50, enabled)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	return checks
}

func runToolEventContract(t *testing.T, store toolEventParityStore) {
	ctx := context.Background()

	t.Run("idempotent resend and second close", func(t *testing.T) {
		f := newTEFixture(t, store)
		res := mustRecord(t, store, f.batch(teOpen(), teCall(1), teClose(2)))
		if !slices.Equal(res.Stored, []int{0, 1, 2}) || len(res.Duplicates) != 0 {
			t.Fatalf("first: %+v", res)
		}
		res = mustRecord(t, store, f.batch(teOpen(), teCall(1), teClose(2)))
		if len(res.Stored) != 0 || !slices.Equal(res.Duplicates, []int{0, 1, 2}) {
			t.Fatalf("resend: %+v", res)
		}
		// A differing resend keeps the first write; a second close at
		// another seq is ignored.
		changed := teCall(1)
		changed.Tool = "write"
		res = mustRecord(t, store, f.batch(changed, teClose(4)))
		if len(res.Stored) != 0 || !slices.Equal(res.Duplicates, []int{1, 4}) {
			t.Fatalf("second close: %+v", res)
		}
		events, err := store.ListToolEvents(ctx, f.execID, -1, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[1].Tool != "read" || events[1].ExecutionID != f.execID {
			t.Fatalf("events: %+v", events)
		}
		e := events[1]
		if e.OK == nil || !*e.OK || e.ArgsBytes == nil || *e.ArgsBytes != 12 || e.StartedAt == nil || e.ReceivedAt.IsZero() {
			t.Fatalf("columns round-trip: %+v", e)
		}
		var fields map[string]any
		if err := json.Unmarshal(events[2].Fields, &fields); err != nil || fields["last_seq"] != float64(1) {
			t.Fatalf("close fields: %s", events[2].Fields)
		}
		// Paging.
		page, err := store.ListToolEvents(ctx, f.execID, 0, 1)
		if err != nil || len(page) != 1 || page[0].Seq != 1 {
			t.Fatalf("page: %+v %v", page, err)
		}
	})

	t.Run("invalid and capped", func(t *testing.T) {
		f := newTEFixture(t, store)
		bad := teCall(3)
		bad.Origin = "chat"
		res := mustRecord(t, store, f.batch(teCall(domain.ToolEventsSeqCap), teCall(domain.ToolEventsSeqCap+1), bad, teCall(2)))
		if res.Invalid != 1 || res.Capped != 1 || !slices.Equal(res.Stored, []int{2, domain.ToolEventsSeqCap}) {
			t.Fatalf("result: %+v", res)
		}
		// What Postgres would refuse (NUL in text or jsonb, invalid
		// UTF-8, an unpaired surrogate escape) is invalid in both stores
		// and never fails the rest of the batch.
		nulTool, nulField, surrogate, badUTF8 := teCall(4), teCall(5), teCall(6), teCall(7)
		nulTool.Tool = "a\x00b"
		nulField.Fields = json.RawMessage(`{"path":"a\u0000b"}`)
		surrogate.Fields = json.RawMessage(`{"path":"\ud800"}`)
		badUTF8.Tool = "a\xffb"
		literal := teCall(8)
		literal.Fields = json.RawMessage(`{"path":"a\\u0000b"}`)
		res = mustRecord(t, store, f.batch(nulTool, nulField, surrogate, badUTF8, literal))
		if res.Invalid != 4 || !slices.Equal(res.Stored, []int{8}) {
			t.Fatalf("unstorable text: %+v", res)
		}
	})

	t.Run("execution checks", func(t *testing.T) {
		f := newTEFixture(t, store)
		other := newTEFixture(t, store)
		cases := map[string]struct {
			mutate func(*ToolEventBatch)
			want   error
		}{
			"unknown":     {func(b *ToolEventBatch) { b.ExecutionID = uuid.NewString() }, ErrNotFound},
			"other task":  {func(b *ToolEventBatch) { b.TaskID = other.taskID }, ErrNotFound},
			"other agent": {func(b *ToolEventBatch) { b.AgentID = other.agentID }, ErrNotFound},
			"fence":       {func(b *ToolEventBatch) { b.FencingToken = other.fence }, ErrToolEventsFence},
		}
		for name, tc := range cases {
			b := f.batch(teOpen())
			tc.mutate(&b)
			if _, err := store.RecordToolEvents(ctx, b); !errors.Is(err, tc.want) {
				t.Errorf("%s: err = %v, want %v", name, err, tc.want)
			}
		}
		// One execution by id, only under its own task.
		x, err := store.GetToolEventStatus(ctx, f.taskID, f.execID)
		if err != nil || x.ExecutionID != f.execID || x.AgentID != f.agentID || x.ExecutionStatus != domain.TaskExecutionActive || x.Status != domain.ToolEventsPending {
			t.Fatalf("get: %+v %v", x, err)
		}
		if _, err := store.GetToolEventStatus(ctx, other.taskID, f.execID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("get under another task: %v", err)
		}
		if _, err := store.GetToolEventStatus(ctx, f.taskID, uuid.NewString()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("get unknown: %v", err)
		}
	})

	t.Run("complete after end then closed", func(t *testing.T) {
		f := newTEFixture(t, store)
		mustRecord(t, store, f.batch(teOpen(), teCall(1)))
		f.complete(t, store)
		// Ended but unchecked: the final flush still lands.
		mustRecord(t, store, f.batch(teClose(2)))
		if x := teStatus(t, store, f.taskID, f.execID); x.Status != domain.ToolEventsPending || x.ExecutionStatus != domain.TaskExecutionCompleted {
			t.Fatalf("before check: %+v", x)
		}
		checkAll(t, store, true)
		x := teStatus(t, store, f.taskID, f.execID)
		if x.Status != domain.ToolEventsComplete || x.LastSeq == nil || *x.LastSeq != 1 || x.CheckedAt == nil {
			t.Fatalf("after check: %+v", x)
		}
		if _, err := store.RecordToolEvents(ctx, f.batch(teCall(3))); !errors.Is(err, ErrToolEventsClosed) {
			t.Fatalf("after check err = %v", err)
		}
		if rows := teGapRows(t, store, f.squadID); len(rows) != 0 {
			t.Fatalf("complete wrote %d gap rows", len(rows))
		}
	})

	t.Run("gap writes one audit row", func(t *testing.T) {
		f := newTEFixture(t, store)
		mustRecord(t, store, f.batch(teOpen(), teCall(1), teCall(3)))
		f.complete(t, store)
		checkAll(t, store, true)
		checkAll(t, store, true)
		x := teStatus(t, store, f.taskID, f.execID)
		if x.Status != domain.ToolEventsGap || *x.LastSeq != 3 {
			t.Fatalf("status: %+v", x)
		}
		rows := teGapRows(t, store, f.squadID)
		if len(rows) != 1 {
			t.Fatalf("gap rows = %d", len(rows))
		}
		r := rows[0]
		if r.ActorType != "system" || r.ActorID != uuid.Nil.String() || r.ResourceType != "task" || r.ResourceID != f.taskID || r.SquadID != f.squadID {
			t.Fatalf("row: %+v", r)
		}
		var md struct {
			ActorLabel      string            `json:"actor_label"`
			ExecutionID     string            `json:"execution_id"`
			AgentID         string            `json:"agent_id"`
			ExecutionStatus string            `json:"execution_status"`
			Reasons         []string          `json:"reasons"`
			LastSeq         int               `json:"last_seq"`
			Received        int               `json:"received"`
			MissingRanges   []domain.SeqRange `json:"missing_ranges"`
		}
		if err := json.Unmarshal(r.Metadata, &md); err != nil {
			t.Fatal(err)
		}
		if md.ActorLabel != domain.ToolEventsAuditActorLabel || md.ExecutionID != f.execID || md.AgentID != f.agentID ||
			md.ExecutionStatus != "completed" || md.LastSeq != 3 || md.Received != 3 ||
			!slices.Equal(md.Reasons, []string{domain.ToolEventsReasonMissingSeq, domain.ToolEventsReasonMissingClose}) ||
			!slices.Equal(md.MissingRanges, []domain.SeqRange{{From: 2, To: 2}}) {
			t.Fatalf("metadata: %s", r.Metadata)
		}
	})

	t.Run("no rows and disabled are not_reported", func(t *testing.T) {
		silent := newTEFixture(t, store)
		silent.complete(t, store)
		off := newTEFixture(t, store)
		mustRecord(t, store, off.batch(teOpen()))
		off.complete(t, store)
		checkAll(t, store, true)
		if x := teStatus(t, store, silent.taskID, silent.execID); x.Status != domain.ToolEventsNotReported {
			t.Fatalf("no rows: %+v", x)
		}
		// off was classified with the rest (gap: no close); a fresh one
		// with the kill switch on is not read at all.
		killed := newTEFixture(t, store)
		mustRecord(t, store, killed.batch(teOpen()))
		killed.complete(t, store)
		checkAll(t, store, false)
		if x := teStatus(t, store, killed.taskID, killed.execID); x.Status != domain.ToolEventsNotReported || x.LastSeq != nil {
			t.Fatalf("disabled: %+v", x)
		}
		if len(teGapRows(t, store, killed.squadID)) != 0 || len(teGapRows(t, store, silent.squadID)) != 0 {
			t.Fatal("not_reported wrote a gap row")
		}
	})

	t.Run("active and recent executions are not checked", func(t *testing.T) {
		f := newTEFixture(t, store)
		mustRecord(t, store, f.batch(teOpen()))
		checkAll(t, store, true)
		if x := teStatus(t, store, f.taskID, f.execID); x.Status != domain.ToolEventsPending {
			t.Fatalf("active: %+v", x)
		}
		f.complete(t, store)
		if _, err := store.CheckEndedToolEvents(ctx, time.Now().Add(-domain.ToolEventsCheckGrace), 50, true); err != nil {
			t.Fatal(err)
		}
		if x := teStatus(t, store, f.taskID, f.execID); x.Status != domain.ToolEventsPending {
			t.Fatalf("inside grace: %+v", x)
		}
	})

	t.Run("cascade with the task", func(t *testing.T) {
		f := newTEFixture(t, store)
		mustRecord(t, store, f.batch(teOpen(), teCall(1)))
		if err := store.DeleteTask(ctx, f.taskID); err != nil {
			t.Fatal(err)
		}
		events, err := store.ListToolEvents(ctx, f.execID, -1, 10)
		if err != nil || len(events) != 0 {
			t.Fatalf("after delete: %d events, %v", len(events), err)
		}
	})
}

func TestMemoryToolEventStore(t *testing.T) {
	t.Parallel()
	runToolEventContract(t, NewMemoryStore())
}

// teThrowawayStore opens a Postgres store on a fresh database: the check
// sweeps every pending execution, so it must not see other tests' rows.
func teThrowawayStore(t *testing.T) *PostgresStore {
	t.Helper()
	baseDSN := os.Getenv("SKQUAD_TEST_DATABASE_URL")
	if baseDSN == "" {
		baseDSN = os.Getenv("DATABASE_URL")
	}
	if baseDSN == "" {
		t.Skip("SKQUAD_TEST_DATABASE_URL (or DATABASE_URL) is required for Postgres store tests")
	}
	dsn := createThrowawayDB(t, baseDSN)
	t.Cleanup(func() { dropThrowawayDB(baseDSN, dsn) })
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	store, err := NewPostgresStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

func TestPostgresToolEventStore(t *testing.T) {
	runToolEventContract(t, teThrowawayStore(t))
}

func TestPostgresToolEventsLocking(t *testing.T) {
	store := teThrowawayStore(t)
	ctx := context.Background()

	t.Run("ingest does not block heartbeats", func(t *testing.T) {
		f := newTEFixture(t, store)
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT 1 FROM task_executions WHERE id = $1 FOR KEY SHARE`, f.execID); err != nil {
			t.Fatal(err)
		}
		hbCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := store.HeartbeatTaskExecution(hbCtx, f.agentID, f.execID, f.fence, time.Minute); err != nil {
			t.Fatalf("heartbeat under FOR KEY SHARE: %v", err)
		}
	})

	t.Run("ingest waits for a running check, then 410", func(t *testing.T) {
		f := newTEFixture(t, store)
		mustRecord(t, store, f.batch(teOpen()))
		f.complete(t, store)
		// Stand in for the check: hold the row FOR UPDATE.
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT 1 FROM task_executions WHERE id = $1 FOR UPDATE`, f.execID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := store.RecordToolEvents(ctx, f.batch(teCall(1)))
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("ingest did not wait for the check: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if _, err := tx.Exec(ctx, `UPDATE task_executions SET tool_events_status = 'gap', tool_events_checked_at = now() WHERE id = $1`, f.execID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrToolEventsClosed) {
			t.Fatalf("ingest after check: %v", err)
		}
		events, _ := store.ListToolEvents(ctx, f.execID, -1, 10)
		if len(events) != 1 {
			t.Fatalf("an event landed under the verdict: %d rows", len(events))
		}
	})

	t.Run("overlapping batches in opposite orders do not deadlock", func(t *testing.T) {
		// The synchronous start POST and the flusher can send the same
		// seqs; emission order is not seq order, so the store must take
		// its insert locks in one order whatever the batch lists.
		for range 10 {
			f := newTEFixture(t, store)
			asc, desc := []*domain.ToolEvent{}, []*domain.ToolEvent{}
			for seq := 1; seq <= 60; seq++ {
				asc = append(asc, teCall(seq))
				desc = append([]*domain.ToolEvent{teCall(seq)}, desc...)
			}
			errs := make(chan error, 2)
			var wg sync.WaitGroup
			for _, events := range [][]*domain.ToolEvent{asc, desc} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := store.RecordToolEvents(ctx, f.batch(events...))
					errs <- err
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatalf("concurrent batch: %v", err)
				}
			}
			if events, _ := store.ListToolEvents(ctx, f.execID, -1, 100); len(events) != 60 {
				t.Fatalf("stored %d events, want 60", len(events))
			}
		}
	})

	t.Run("concurrent checkers write one audit row each", func(t *testing.T) {
		fixtures := make([]teFixture, 6)
		for i := range fixtures {
			fixtures[i] = newTEFixture(t, store)
			mustRecord(t, store, fixtures[i].batch(teOpen()))
			fixtures[i].complete(t, store)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		checked := map[string]int{}
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				checks, err := store.CheckEndedToolEvents(ctx, time.Now().Add(time.Minute), 50, true)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				defer mu.Unlock()
				for _, c := range checks {
					checked[c.ExecutionID]++
				}
			}()
		}
		wg.Wait()
		for _, f := range fixtures {
			if checked[f.execID] != 1 {
				t.Errorf("execution %s checked %d times", f.execID, checked[f.execID])
			}
			if rows := teGapRows(t, store, f.squadID); len(rows) != 1 {
				t.Errorf("squad %s: %d gap rows", f.squadID, len(rows))
			}
		}
	})

	t.Run("status and audit row commit together", func(t *testing.T) {
		f := newTEFixture(t, store)
		mustRecord(t, store, f.batch(teOpen()))
		f.complete(t, store)
		if _, err := store.pool.Exec(ctx, `
			CREATE FUNCTION te_fail_audit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'audit insert refused'; END $$;
			CREATE TRIGGER te_fail_audit BEFORE INSERT ON audit_log
			FOR EACH ROW WHEN (NEW.action = 'task.tool_events_gap') EXECUTE FUNCTION te_fail_audit();
		`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CheckEndedToolEvents(ctx, time.Now().Add(time.Minute), 50, true); err == nil {
			t.Fatal("check succeeded although its audit row failed")
		}
		if x := teStatus(t, store, f.taskID, f.execID); x.Status != domain.ToolEventsPending || x.CheckedAt != nil {
			t.Fatalf("status committed without its audit row: %+v", x)
		}
		if _, err := store.pool.Exec(ctx, `DROP TRIGGER te_fail_audit ON audit_log; DROP FUNCTION te_fail_audit();`); err != nil {
			t.Fatal(err)
		}
		checkAll(t, store, true)
		if x := teStatus(t, store, f.taskID, f.execID); x.Status != domain.ToolEventsGap {
			t.Fatalf("retry: %+v", x)
		}
		if len(teGapRows(t, store, f.squadID)) != 1 {
			t.Fatal("retry did not write the audit row")
		}
	})
}

// TestPostgresToolEventsMigrationExistingRows re-applies 0078 to a schema
// whose executions predate it: they read not_reported and are never
// picked by the check; executions inserted afterwards start pending.
func TestPostgresToolEventsMigrationExistingRows(t *testing.T) {
	store := teThrowawayStore(t)
	ctx := context.Background()
	old := newTEFixture(t, store)
	old.complete(t, store)

	if _, err := store.pool.Exec(ctx, `
		DROP TABLE task_tool_events;
		DROP INDEX idx_task_exec_tool_events_pending;
		ALTER TABLE task_executions
			DROP COLUMN tool_events_status,
			DROP COLUMN tool_events_last_seq,
			DROP COLUMN tool_events_checked_at;
	`); err != nil {
		t.Fatal(err)
	}
	migrations, err := readMigrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(migrations, func(m migrationFile) bool { return m.Version == "0078_task_tool_events.sql" })
	if idx < 0 {
		t.Fatal("0078 not embedded")
	}
	if _, err := store.pool.Exec(ctx, migrations[idx].SQL); err != nil {
		t.Fatal(err)
	}

	if x := teStatus(t, store, old.taskID, old.execID); x.Status != domain.ToolEventsNotReported {
		t.Fatalf("pre-0078 execution: %+v", x)
	}
	fresh := newTEFixture(t, store)
	fresh.complete(t, store)
	if x := teStatus(t, store, fresh.taskID, fresh.execID); x.Status != domain.ToolEventsPending {
		t.Fatalf("new execution: %+v", x)
	}
	checks := checkAll(t, store, true)
	if len(checks) != 1 || checks[0].ExecutionID != fresh.execID {
		t.Fatalf("checked: %+v", checks)
	}
	if x := teStatus(t, store, old.taskID, old.execID); x.Status != domain.ToolEventsNotReported || x.CheckedAt != nil {
		t.Fatalf("pre-0078 execution was checked: %+v", x)
	}
}

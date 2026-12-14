package storage

// S-432: a to-do blocked by an unfinished dependency is not ready work.
// The work wait used to count it, so it returned at once while the claim
// (S-278) found nothing: the runtime looped about 20 times a second and
// each pass re-mirrored the agent as "blocked".

import (
	"context"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func TestMemoryWaitForAgentWorkSkipsDependencyBlockedTodo(t *testing.T) {
	ctx := context.Background()
	store, agent := memoryOutboxAgent(t)
	board, err := store.GetBoard(ctx, agent.SquadID)
	if err != nil {
		t.Fatal(err)
	}
	newTask := func(title string, status domain.TaskStatus) *domain.Task {
		task, err := store.CreateTask(ctx, &domain.Task{
			BoardID: board.ID, SquadID: agent.SquadID, Title: title, Status: status,
			AssigneeAgentID: agent.ID, CreatedByType: "user", CreatedByID: agent.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	upstream := newTask("upstream", domain.TaskInReview)
	downstream := newTask("downstream", domain.TaskTodo)
	if _, err := store.AddTaskDependency(ctx, downstream.ID, upstream.ID, "user", agent.ID); err != nil {
		t.Fatal(err)
	}

	if ready, err := store.WaitForAgentWork(ctx, agent.ID, 0); err != nil || ready {
		t.Fatalf("ready = %v (%v), want false: the only to-do waits on an unfinished task", ready, err)
	}
	if _, err := store.ClaimNextTask(ctx, agent.ID, "w", 0); err != ErrNotFound {
		t.Fatalf("claim = %v, want ErrNotFound (wait and claim must agree)", err)
	}

	store.mu.Lock()
	store.tasks[upstream.ID].Status = domain.TaskDone
	store.mu.Unlock()
	if ready, err := store.WaitForAgentWork(ctx, agent.ID, 0); err != nil || !ready {
		t.Fatalf("ready = %v (%v), want true once the dependency is done", ready, err)
	}
}

func TestPostgresWaitForAgentWorkSkipsDependencyBlockedTodo(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	upstream := f.newTask(t, store, "s432 upstream")
	downstream := f.newTask(t, store, "s432 downstream")
	if _, err := store.pool.Exec(ctx, `UPDATE tasks SET status = 'in-review' WHERE id = $1`, upstream.ID); err != nil {
		t.Fatal(err)
	}
	// S-432: this used to fail after the commit (4 scan targets for the
	// 5 taskDepRefColumns since S-300), so the API answered 500.
	ref, err := store.AddTaskDependency(ctx, downstream.ID, upstream.ID, "user", f.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ref.TaskID != upstream.ID || ref.AssigneeAgentID != f.agent.ID {
		t.Fatalf("dependency ref = %+v, want the upstream task and its assignee", ref)
	}

	if ready, err := store.WaitForAgentWork(ctx, f.agent.ID, 0); err != nil || ready {
		t.Fatalf("ready = %v (%v), want false: the only to-do waits on an unfinished task", ready, err)
	}
	if _, err := store.ClaimNextTask(ctx, f.agent.ID, "w", 0); err != ErrNotFound {
		t.Fatalf("claim = %v, want ErrNotFound (wait and claim must agree)", err)
	}

	if _, err := store.pool.Exec(ctx, `UPDATE tasks SET status = 'done' WHERE id = $1`, upstream.ID); err != nil {
		t.Fatal(err)
	}
	if ready, err := store.WaitForAgentWork(ctx, f.agent.ID, 0); err != nil || !ready {
		t.Fatalf("ready = %v (%v), want true once the dependency is done", ready, err)
	}
}

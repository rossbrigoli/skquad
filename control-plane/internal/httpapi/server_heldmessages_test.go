package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// T-15: attaching an image (or posting any thread message) to a task
// that the assignee has not claimed yet must NOT reach the agent's chat
// or pending inbox. The message is held until the agent claims the task.

// postTaskAttachment mirrors the board modal's attach flow: upload an
// image into the squad, then post a thread message carrying it.
func postTaskAttachment(t *testing.T, h http.Handler, squadID, taskID, filename string) domain.Message {
	t.Helper()
	rec := doUpload(t, h, "", "?squad_id="+squadID, filename, pngBytes)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var up uploadResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &up))

	var sent domain.Message
	doJSON(t, h, http.MethodPost, pathTasksPrefix+taskID+pathMessages, map[string]any{
		"message":     "📎 Screenshot attached: " + up.Filename,
		"attachments": []string{up.ID},
	}, http.StatusCreated, &sent)
	return sent
}

func TestTaskMessageHeldWhileBacklogAndReleasedOnClaim(t *testing.T) {
	f := newDelegationFixture(t)
	h := f.handler

	// A backlog task with an assignee — the exact creation flow the board
	// modal uses when a user attaches an image.
	var task domain.Task
	doJSON(t, h, http.MethodPost, pathSquadsPrefix+f.squadID+"/board/tasks", map[string]any{
		"title":             "attach screenshot",
		"assignee_agent_id": f.workerID,
		"status":            "backlog",
	}, http.StatusCreated, &task)

	sent := postTaskAttachment(t, h, f.squadID, task.ID, "shot.png")
	require.Equal(t, domain.MessageHeld, sent.Status, "message on an unclaimed backlog task must be held")

	// The task page thread still shows it (humans see the full card).
	var thread []domain.Message
	doJSON(t, h, http.MethodGet, pathTasksPrefix+task.ID+pathMessages, nil, http.StatusOK, &thread)
	require.Len(t, thread, 1)
	require.Equal(t, sent.ID, thread[0].ID)
	require.Equal(t, domain.MessageHeld, thread[0].Status)

	// The agent's chat window must NOT show it.
	var chat []domain.Message
	doJSON(t, h, http.MethodGet, pathSquadsPrefix+f.squadID+"/agents/"+f.workerID+"/chat", nil, http.StatusOK, &chat)
	for _, msg := range chat {
		require.NotEqual(t, sent.ID, msg.ID, "held message must not leak into the agent chat view")
	}

	// The agent's pending inbox must NOT contain it.
	var pending []domain.Message
	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Empty(t, pending)

	// A human prioritises the card: backlog -> to-do. Still held: the
	// agent has not claimed yet.
	var moved domain.Task
	doJSON(t, h, http.MethodPost, pathTasksPrefix+task.ID+"/move", map[string]any{"status": "todo"}, http.StatusOK, &moved)
	require.Equal(t, domain.TaskTodo, moved.Status)
	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Empty(t, pending, "promotion alone must not deliver the message")

	// The agent claims the task — the held message is released to pending.
	claimed := f.claim(t)
	require.Equal(t, task.ID, claimed.ID)

	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Len(t, pending, 1)
	require.Equal(t, sent.ID, pending[0].ID)
	require.Equal(t, domain.MessagePending, pending[0].Status)

	// And now it is visible in the chat view too.
	doJSON(t, h, http.MethodGet, pathSquadsPrefix+f.squadID+"/agents/"+f.workerID+"/chat", nil, http.StatusOK, &chat)
	var found bool
	for _, msg := range chat {
		if msg.ID == sent.ID {
			found = true
		}
	}
	require.True(t, found, "released message must appear in the chat view after claim")
}

func TestTaskMessageHeldOnTodoUntilClaimed(t *testing.T) {
	f := newDelegationFixture(t)
	h := f.handler

	// Default creation lands in To-Do (the claimable column) with an
	// assignee. A composer message there is still pre-claim, so it is
	// held until the agent claims.
	task := createBoardTask(t, h, f.squadID, "todo card note")
	assignTask(t, h, task.ID, f.workerID)

	sent := postTaskAttachment(t, h, f.squadID, task.ID, "note.png")
	require.Equal(t, domain.MessageHeld, sent.Status)

	var pending []domain.Message
	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Empty(t, pending)

	claimed := f.claim(t)
	require.Equal(t, task.ID, claimed.ID)

	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Len(t, pending, 1)
	require.Equal(t, sent.ID, pending[0].ID)
}

func TestTaskMessagePendingAfterClaim(t *testing.T) {
	f := newDelegationFixture(t)
	h := f.handler

	task := createBoardTask(t, h, f.squadID, "already working")
	assignTask(t, h, task.ID, f.workerID)
	claimed := f.claim(t)
	require.Equal(t, task.ID, claimed.ID)

	// The agent is working the task — a new composer message must be
	// delivered immediately (pending), exactly as before T-15.
	sent := postTaskAttachment(t, h, f.squadID, task.ID, "followup.png")
	require.Equal(t, domain.MessagePending, sent.Status)

	var pending []domain.Message
	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	var found bool
	for _, msg := range pending {
		if msg.ID == sent.ID {
			found = true
		}
	}
	require.True(t, found, "post-claim composer message must be immediately pending")
}

func TestHeldMessagesNotArchivedByChatReset(t *testing.T) {
	f := newDelegationFixture(t)
	h := f.handler

	var task domain.Task
	doJSON(t, h, http.MethodPost, pathSquadsPrefix+f.squadID+"/board/tasks", map[string]any{
		"title":             "held across reset",
		"assignee_agent_id": f.workerID,
		"status":            "backlog",
	}, http.StatusCreated, &task)
	postTaskAttachment(t, h, f.squadID, task.ID, "preclaim.png")

	// Reset the worker's chat while the message is held: the held message
	// is not part of the visible chat, so it must not be archived and it
	// must survive the reset boundary to be released on claim.
	doJSONNoBody(t, h, http.MethodPost, pathSquadsPrefix+f.squadID+"/agents/"+f.workerID+"/chat/reset", nil, http.StatusOK)

	// Prioritise the card so it becomes claimable, then claim.
	var moved domain.Task
	doJSON(t, h, http.MethodPost, pathTasksPrefix+task.ID+"/move", map[string]any{"status": "todo"}, http.StatusOK, &moved)

	claimed := f.claim(t)
	require.Equal(t, task.ID, claimed.ID)

	var pending []domain.Message
	doAgentJSON(t, h, f.workerID, f.workerCred, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Len(t, pending, 1, "held message must survive a chat reset and release on claim")
	var payload map[string]any
	require.NoError(t, json.Unmarshal(pending[0].Payload, &payload))
	require.Equal(t, task.ID, payload["task_id"])
}

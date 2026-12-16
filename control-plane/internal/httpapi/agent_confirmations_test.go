package httpapi

// ADR-0028 D5 (S-457 PR 4b-1): the agent's confirmations for its chat,
// and who answered each one.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func agentConfirmationsPath(agentID string) string {
	return pathAgentsPrefix + agentID + "/confirmations"
}

func (e *execConfEnv) chatConfirmations(t *testing.T, who string) (agentConfirmationsResponse, *httptest.ResponseRecorder) {
	t.Helper()
	rec := rawCall(t, e.handler, http.MethodGet, agentConfirmationsPath(e.agentID), "", who, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out agentConfirmationsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out, rec
}

// grantRead gives authToolsOther read access to the env's squad.
func (e *execConfEnv) grantRead(t *testing.T) {
	t.Helper()
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathSquadsPrefix+e.squadID+"/access-grants",
		map[string]any{"grantee_type": "user", "grantee_id": mustUserID(t, e.handler, authToolsOther), "permissions": "read"},
		http.StatusCreated, &map[string]any{})
}

func TestAgentConfirmationsForTheOwner(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	first := e.ask(t, gitPushMain)
	second := e.ask(t, []string{"make", "deploy"})

	got, rec := e.chatConfirmations(t, authUser)
	require.Equal(t, "private, no-cache", rec.Header().Get("Cache-Control"))
	require.Equal(t, `"`+got.ETag+`"`, rec.Header().Get("ETag"))
	require.Equal(t, e.agentID, got.AgentID)
	require.Len(t, got.Confirmations, 2)
	require.Equal(t, first.ConfirmationID, got.Confirmations[0].ID, "oldest first")
	one := got.Confirmations[0]
	require.True(t, one.CanDecide)
	require.Equal(t, domain.ConfirmationPending, one.State)
	require.Equal(t, gitPushMain, one.ExecArgv)
	require.Equal(t, "Run: git push origin main\nProgram: /usr/bin/git", one.Display)
	require.Equal(t, storage.SystemExecResourceName, one.ResourceName)
	require.NotEmpty(t, one.ArgsHash)
	require.Nil(t, one.DecidedAt)
	require.Empty(t, one.DecidedByName)

	e.decide(t, authUser, first.ConfirmationID, "approve-once", nil, http.StatusOK)
	e.decide(t, authUser, second.ConfirmationID, "deny", map[string]any{"reason": "not today"}, http.StatusOK)
	got, _ = e.chatConfirmations(t, authUser)
	approved, denied := got.Confirmations[0], got.Confirmations[1]
	require.Equal(t, domain.ConfirmationApprovedOnce, approved.State)
	require.Equal(t, "Owner", approved.DecidedByName)
	require.NotNil(t, approved.DecidedAt)
	require.Equal(t, domain.ConfirmationDenied, denied.State)
	require.Equal(t, "Owner", denied.DecidedByName)
	require.NotNil(t, denied.DecidedAt)
	require.Equal(t, "not today", denied.DeniedReason)

	// The stored row carries the decider, and the Inbox list names them.
	conf, err := e.store.GetPendingConfirmation(context.Background(), first.ConfirmationID)
	require.NoError(t, err)
	require.Equal(t, e.ownerID, conf.DecidedBy)
	require.Equal(t, conf.ApprovedAt, conf.DecidedAt)
	var inbox []domain.PendingConfirmation
	doJSONAuth(t, e.handler, authUser, http.MethodGet, "/api/v1/confirmations?mine=true", nil, http.StatusOK, &inbox)
	for _, c := range inbox {
		require.Equal(t, "Owner", c.DecidedByName, c.ID)
	}
}

func TestAgentConfirmationsStandingRecordsTheDecider(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	res := e.ask(t, gitPushMain)
	e.decide(t, authUser, res.ConfirmationID, "approve-standing", map[string]any{"scope": "family"}, http.StatusOK)
	got, _ := e.chatConfirmations(t, authUser)
	require.Equal(t, domain.ConfirmationApprovedStanding, got.Confirmations[0].State)
	require.Equal(t, "Owner", got.Confirmations[0].DecidedByName)
	require.NotNil(t, got.Confirmations[0].DecidedAt)
}

// Readers who cannot decide see that something was asked and how it
// ended, not the command.
func TestAgentConfirmationsForOtherReaders(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	res := e.ask(t, gitPushMain)
	e.decide(t, authUser, res.ConfirmationID, "deny", map[string]any{"reason": "secret plan"}, http.StatusOK)

	rec := rawCall(t, e.handler, http.MethodGet, agentConfirmationsPath(e.agentID), "", authToolsOther, "")
	require.Equal(t, http.StatusForbidden, rec.Code, "no access to the squad: no list")

	e.grantRead(t)
	for _, who := range []string{authToolsOther, authAdmin} {
		got, _ := e.chatConfirmations(t, who)
		require.Len(t, got.Confirmations, 1, who)
		v := got.Confirmations[0]
		require.False(t, v.CanDecide, who)
		require.Equal(t, "exec#git", v.Tool)
		require.Equal(t, domain.ConfirmationDenied, v.State)
		require.Equal(t, "Owner", v.DecidedByName)
		require.Equal(t, "squad_owner", v.Approver, who)
		require.Equal(t, "Owner", v.ApproverName, who)
		require.Empty(t, v.ExecArgv, who)
		require.Empty(t, v.Display, who)
		require.Empty(t, v.ArgsHash, who)
		require.Empty(t, v.DeniedReason, who)
	}
}

// A TG-8 confirmation is decided by the resource owner or an admin.
func TestAgentConfirmationsTG8Authority(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	ctx := context.Background()
	res, err := e.store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResMCP, Name: "Owner's bucket", OwnerUserID: e.ownerID,
		Manifest: json.RawMessage(`{}`), EndpointConfig: json.RawMessage(`{}`),
	})
	require.NoError(t, err)
	_, err = e.store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: res.ID, AgentID: e.agentID, Tool: "write_object", ArgsHash: confArgsHash,
		State: domain.ConfirmationPending, RequestedBy: e.ownerID, Display: "put a.txt",
	})
	require.NoError(t, err)
	e.grantRead(t)
	for who, want := range map[string]bool{authUser: true, authAdmin: true, authToolsOther: false} {
		got, _ := e.chatConfirmations(t, who)
		require.Len(t, got.Confirmations, 1)
		require.Equal(t, want, got.Confirmations[0].CanDecide, who)
		require.Equal(t, "Owner's bucket", got.Confirmations[0].ResourceName)
		require.Equal(t, "resource_owner", got.Confirmations[0].Approver, who)
		require.Equal(t, "Owner", got.Confirmations[0].ApproverName, who)
		if want {
			require.Equal(t, "put a.txt", got.Confirmations[0].Display)
		}
	}
}

func TestAgentConfirmationsETag(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	res := e.ask(t, gitPushMain)
	e.grantRead(t)
	owner, rec := e.chatConfirmations(t, authUser)
	etag := rec.Header().Get("ETag")

	req := httptest.NewRequest(http.MethodGet, agentConfirmationsPath(e.agentID), nil)
	req.Header.Set("Authorization", authUser)
	req.Header.Set("If-None-Match", etag)
	notModified := httptest.NewRecorder()
	e.handler.ServeHTTP(notModified, req)
	require.Equal(t, http.StatusNotModified, notModified.Code)
	require.Empty(t, notModified.Body.String())

	// Another reader of the same rows gets another version (their body
	// differs), so a 304 can never hand them the owner's buttons.
	other, _ := e.chatConfirmations(t, authToolsOther)
	require.NotEqual(t, owner.ETag, other.ETag)
	req = httptest.NewRequest(http.MethodGet, agentConfirmationsPath(e.agentID), nil)
	req.Header.Set("Authorization", authToolsOther)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// A decision changes the version.
	e.decide(t, authUser, res.ConfirmationID, "approve-once", nil, http.StatusOK)
	after, _ := e.chatConfirmations(t, authUser)
	require.NotEqual(t, owner.ETag, after.ETag)
}

func TestAgentConfirmationsAfterChatReset(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	e.ask(t, gitPushMain)
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathAgentsPrefix+e.agentID+"/chat/reset", nil, http.StatusOK, &map[string]any{})
	got, _ := e.chatConfirmations(t, authUser)
	require.Empty(t, got.Confirmations, "a reset chat starts without the old cards")
	next := e.ask(t, []string{"make"})
	got, _ = e.chatConfirmations(t, authUser)
	require.Len(t, got.Confirmations, 1)
	require.Equal(t, next.ConfirmationID, got.Confirmations[0].ID)
}

func TestAgentConfirmationsNewestFifty(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	ctx := context.Background()
	ids := make([]string, 0, confirmationChatLimit+5)
	for range confirmationChatLimit + 5 {
		c, err := e.store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
			ResourceID: storage.SystemExecResourceID, AgentID: e.agentID, Tool: "exec#x", ArgsHash: confArgsHash,
			State: domain.ConfirmationExpired, RequestedBy: e.ownerID,
		})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	got, _ := e.chatConfirmations(t, authUser)
	require.Len(t, got.Confirmations, confirmationChatLimit)
	gotIDs := make([]string, 0, len(got.Confirmations))
	for _, v := range got.Confirmations {
		gotIDs = append(gotIDs, v.ID)
	}
	require.Equal(t, ids[5:], gotIDs, "the newest fifty, oldest first")
}

// The Inbox card loads the confirmation its message asks about in any
// state, so an answer given in the chat shows there too.
func TestListConfirmationsByInboxMessage(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	first := e.ask(t, gitPushMain)
	e.ask(t, []string{"make", "deploy"})
	conf, err := e.store.GetPendingConfirmation(context.Background(), first.ConfirmationID)
	require.NoError(t, err)
	require.NotEmpty(t, conf.InboxMessageID)
	e.decide(t, authUser, first.ConfirmationID, "approve-once", nil, http.StatusOK)

	var got []domain.PendingConfirmation
	doJSONAuth(t, e.handler, authUser, http.MethodGet,
		"/api/v1/confirmations?mine=true&inbox_message_id="+conf.InboxMessageID, nil, http.StatusOK, &got)
	require.Len(t, got, 1)
	require.Equal(t, first.ConfirmationID, got[0].ID)
	require.Equal(t, domain.ConfirmationApprovedOnce, got[0].State)
	require.Equal(t, "Owner", got[0].DecidedByName)

	rec := rawCall(t, e.handler, http.MethodGet, "/api/v1/confirmations?mine=true&inbox_message_id=nope", "", authUser, "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

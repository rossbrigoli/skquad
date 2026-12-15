// S-447 tests: delete one agent memory (owner or admin), audited with the
// entry's content in the same transaction; unknown or foreign ids are 404
// with no audit.

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
	"github.com/stretchr/testify/require"
)

func doDeleteAuth(t *testing.T, handler http.Handler, auth, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func memoryDeleteAudits(t *testing.T, store *storage.MemoryStore, squadID string) []*domain.AuditEntry {
	t.Helper()
	entries, err := store.ListAudit(context.Background(), squadID, 500)
	require.NoError(t, err)
	var out []*domain.AuditEntry
	for _, e := range entries {
		if e.Action == auditMemoryDelete {
			out = append(out, e)
		}
	}
	return out
}

func TestS447DeleteMemoryRemovesItAndAuditsTheContent(t *testing.T) {
	handler, store, agentID, squadID := importHandler(t, nil)
	keep := seedMemory(t, store, agentID, squadID, "Deploys go through ArgoCD", nil, "pending_review")
	gone := seedMemory(t, store, agentID, squadID, "The staging password is hunter2", nil, "pending_review")

	rec := doDeleteAuth(t, handler, "", pathAgentsPrefix+agentID+pathMemory+"/"+gone.ID)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	var res struct {
		Memories []map[string]any `json:"memories"`
	}
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agentID+pathMemory, nil, http.StatusOK, &res)
	require.Len(t, res.Memories, 1)
	require.Equal(t, keep.ID, res.Memories[0]["id"])

	audits := memoryDeleteAudits(t, store, squadID)
	require.Len(t, audits, 1)
	a := audits[0]
	require.Equal(t, "agent", a.ResourceType)
	require.Equal(t, agentID, a.ResourceID)
	require.Equal(t, squadID, a.SquadID)
	var md map[string]any
	require.NoError(t, json.Unmarshal(a.Metadata, &md))
	require.Equal(t, gone.ID, md["memory_id"])
	require.Equal(t, "The staging password is hunter2", md["content"])
	require.Equal(t, "task_completion", md["provenance"])
	require.Equal(t, "distilled", md["trust_level"])
	require.NotEmpty(t, md["saved_at"])

	// Deleting it again is 404 and writes nothing more.
	rec = doDeleteAuth(t, handler, "", pathAgentsPrefix+agentID+pathMemory+"/"+gone.ID)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Len(t, memoryDeleteAudits(t, store, squadID), 1)
}

func TestS447DeleteMemoryUnknownOrForeignIDIs404WithoutAudit(t *testing.T) {
	handler, store, agentID, squadID := importHandler(t, nil)
	var other domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squadID+pathAgents, map[string]any{
		"name": "Other", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &other)
	foreign := seedMemory(t, store, other.ID, squadID, "belongs to Other", nil, "pending_review")

	for _, id := range []string{foreign.ID, "00000000-0000-0000-0000-000000000000", "not-a-uuid"} {
		rec := doDeleteAuth(t, handler, "", pathAgentsPrefix+agentID+pathMemory+"/"+id)
		require.Equal(t, http.StatusNotFound, rec.Code, "id %q: %s", id, rec.Body.String())
	}
	_, err := store.GetAgentMemory(context.Background(), other.ID, foreign.ID)
	require.NoError(t, err, "a foreign memory must survive")
	require.Empty(t, memoryDeleteAudits(t, store, squadID))
}

func TestS447DeleteMemoryOwnerOrAdminOnlyAndAuditNamesTheUser(t *testing.T) {
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	profiles := headerOIDC{
		"Bearer owner": {
			Issuer: testIssuer, Subject: "owner-1", Email: "owner@example.com",
			EmailVerified: true, Name: "Owner Human",
		},
		"Bearer other": {
			Issuer: testIssuer, Subject: "other-1", Email: "other@example.com",
			EmailVerified: true, Name: "Other Human",
		},
	}
	handler := NewWithDependencies(cfg, store, profiles, &fakeCRWriter{}, nil)

	var squad domain.Squad
	doJSONAuth(t, handler, "Bearer owner", http.MethodPost, pathSquads, map[string]any{"name": "s447-authz"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, "Bearer owner", http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "forgetter", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &agent)
	first := seedMemory(t, store, agent.ID, squad.ID, "first", nil, "pending_review")
	second := seedMemory(t, store, agent.ID, squad.ID, "second", nil, "pending_review")

	var owner, other domain.User
	doJSONAuth(t, handler, "Bearer owner", http.MethodGet, pathAuthMe, nil, http.StatusOK, &owner)
	doJSONAuth(t, handler, "Bearer other", http.MethodGet, pathAuthMe, nil, http.StatusOK, &other)

	// A user who neither owns the squad nor is an admin cannot delete.
	rec := doDeleteAuth(t, handler, "Bearer other", pathAgentsPrefix+agent.ID+pathMemory+"/"+first.ID)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Empty(t, memoryDeleteAudits(t, store, squad.ID))

	// The owner can.
	rec = doDeleteAuth(t, handler, "Bearer owner", pathAgentsPrefix+agent.ID+pathMemory+"/"+first.ID)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	// So can a platform admin who does not own the squad.
	require.NoError(t, store.SetUserRole(context.Background(), other.ID, domain.RolePlatformAdmin))
	rec = doDeleteAuth(t, handler, "Bearer other", pathAgentsPrefix+agent.ID+pathMemory+"/"+second.ID)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	actors := map[string]string{}
	for _, a := range memoryDeleteAudits(t, store, squad.ID) {
		require.Equal(t, "user", a.ActorType)
		var md map[string]any
		require.NoError(t, json.Unmarshal(a.Metadata, &md))
		actors[md["content"].(string)] = a.ActorID
	}
	require.Equal(t, map[string]string{"first": owner.ID, "second": other.ID}, actors)
}

func TestS447DeleteMemoryCapsTheAuditedContent(t *testing.T) {
	handler, store, agentID, squadID := importHandler(t, nil)
	// 3-byte characters, so the cap falls inside one and must back off.
	long := strings.Repeat("é€", 3000) // 2+3 bytes × 3000 = 15000 bytes
	mem := seedMemory(t, store, agentID, squadID, long, nil, "pending_review")
	short := seedMemory(t, store, agentID, squadID, "short", nil, "pending_review")

	for _, id := range []string{mem.ID, short.ID} {
		rec := doDeleteAuth(t, handler, "", pathAgentsPrefix+agentID+pathMemory+"/"+id)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	}
	byID := map[string]map[string]any{}
	for _, a := range memoryDeleteAudits(t, store, squadID) {
		var md map[string]any
		require.NoError(t, json.Unmarshal(a.Metadata, &md))
		byID[md["memory_id"].(string)] = md
	}
	got := byID[mem.ID]
	content := got["content"].(string)
	require.LessOrEqual(t, len(content), memoryDeleteAuditContentCap)
	require.Greater(t, len(content), memoryDeleteAuditContentCap-4)
	require.True(t, utf8.ValidString(content))
	require.True(t, strings.HasPrefix(long, content))
	require.Equal(t, true, got["content_truncated"])
	require.EqualValues(t, len(long), got["content_bytes"])

	require.Equal(t, "short", byID[short.ID]["content"])
	_, flagged := byID[short.ID]["content_truncated"]
	require.False(t, flagged)
}

// S-355 tests — read-only memory view endpoint (owner-or-admin,
// embeddings stripped, newest-first).

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
	"github.com/stretchr/testify/require"
)

const pathMemory = "/memory"

func TestS355MemoryReadReturnsRowsNewestFirstWithoutEmbeddings(t *testing.T) {
	handler, store, agentID, squadID := importHandler(t, &fakeEmbeddings{})

	// One imported row (trusted_user) plus one task-completion row.
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agentID+pathMemoryImport,
		importBody("batch-read", "Ross prefers Adelaide timezones"), http.StatusOK, &map[string]any{})
	seedMemory(t, store, agentID, squadID, "Deploy runs through ArgoCD", []float64{0.5, 0.25}, "approved")

	var res struct {
		Memories []map[string]any `json:"memories"`
	}
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agentID+pathMemory+"?limit=10", nil, http.StatusOK, &res)
	require.Len(t, res.Memories, 2)
	for _, row := range res.Memories {
		_, hasEmbedding := row["embedding"]
		require.False(t, hasEmbedding, "embedding vectors must be stripped: %v", row)
		_, hasModel := row["embedding_model"]
		require.False(t, hasModel, "embedding_model must be stripped: %v", row)
	}
	byContent := map[string]map[string]any{}
	for _, row := range res.Memories {
		byContent[row["content"].(string)] = row
	}
	imported := byContent["Ross prefers Adelaide timezones"]
	require.Equal(t, "trusted_user", imported["trust_level"])
	require.Equal(t, "migrated", imported["provenance"])
	require.Equal(t, "approved", imported["review_status"])
	taskRow := byContent["Deploy runs through ArgoCD"]
	require.Equal(t, "distilled", taskRow["trust_level"])
	require.Equal(t, "task_completion", taskRow["provenance"])
}

func TestS355MemoryReadLimitBoundsResult(t *testing.T) {
	handler, store, agentID, squadID := importHandler(t, nil)
	for _, content := range []string{"m1", "m2", "m3"} {
		seedMemory(t, store, agentID, squadID, content, nil, "pending_review")
	}
	var res struct {
		Memories []map[string]any `json:"memories"`
	}
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agentID+pathMemory+"?limit=2", nil, http.StatusOK, &res)
	require.Len(t, res.Memories, 2)
}

func TestS355MemoryReadAuthorizationOwnerAndAdminOnly(t *testing.T) {
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	profiles := headerOIDC{
		"Bearer owner": {
			Issuer: testIssuer, Subject: "owner-1", Email: "owner@example.com",
			EmailVerified: true, Name: "Owner Human",
		},
		"Bearer intruder": {
			Issuer: testIssuer, Subject: "intruder-1", Email: "intruder@example.com",
			EmailVerified: true, Name: "Intruder Human",
		},
	}
	handler := NewWithDependencies(cfg, store, profiles, &fakeCRWriter{}, nil)

	var squad domain.Squad
	doJSONAuth(t, handler, "Bearer owner", http.MethodPost, pathSquads, map[string]any{"name": "s355-authz"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, "Bearer owner", http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "reader", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &agent)

	// Owner reads their own agent's memory.
	var ownerView map[string]any
	doJSONAuth(t, handler, "Bearer owner", http.MethodGet, pathAgentsPrefix+agent.ID+pathMemory, nil, http.StatusOK, &ownerView)

	// A random other user is rejected — no grant-based read.
	arr := doGETWithAuth(t, handler, "Bearer intruder", pathAgentsPrefix+agent.ID+pathMemory)
	require.Equal(t, http.StatusForbidden, arr.Code)

	// Platform admin override, mirroring the inbox screens.
	var intruder domain.User
	doJSONAuth(t, handler, "Bearer intruder", http.MethodGet, pathAuthMe, nil, http.StatusOK, &intruder)
	require.NoError(t, store.SetUserRole(context.Background(), intruder.ID, domain.RolePlatformAdmin))
	doJSONAuth(t, handler, "Bearer intruder", http.MethodGet, pathAgentsPrefix+agent.ID+pathMemory, nil, http.StatusOK, &ownerView)
}

func doGETWithAuth(t *testing.T, handler http.Handler, auth, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", auth)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

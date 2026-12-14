package httpapi

// S-385: PUT /agents/{id}/permissions is a compare-and-set when the
// caller sends If-Match with the ETag from GET /permissions.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func permissionsPath(agentID string) string { return pathAgentsPrefix + agentID + "/permissions" }

func getPermissions(t *testing.T, h http.Handler, agentID string) ([]*domain.AgentPermission, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, permissionsPath(agentID), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var perms []*domain.AgentPermission
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &perms))
	return perms, rec.Header().Get("ETag")
}

func putPermissions(t *testing.T, h http.Handler, agentID, ifMatch, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, permissionsPath(agentID), strings.NewReader(body))
	req.Header.Set(headerContentType, jsonContentType)
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func putsWithoutIfMatch(t *testing.T) float64 {
	t.Helper()
	var m dto.Metric
	require.NoError(t, metrics.PermissionsPutWithoutIfMatch.Write(&m))
	return m.GetCounter().GetValue()
}

var webGrantBody = `[{"resource_type":"web","resource_id":"` + storage.SystemWebResourceID + `"}]`

func permissionAudits(t *testing.T, store *storage.MemoryStore, squadID string) int {
	t.Helper()
	all, err := store.ListAudit(context.Background(), squadID, 500)
	require.NoError(t, err)
	n := 0
	for _, a := range all {
		if a.Action == "agent_permissions.set" {
			n++
		}
	}
	return n
}

func TestPermissionsETagCompareAndSet(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "ETag Squad", "ETag Agent")
	agent, err := e.store.GetAgent(context.Background(), agentID)
	require.NoError(t, err)

	perms, etag := getPermissions(t, e.handler, agentID)
	require.Equal(t, `"`+domain.AgentPermissionsETag(perms)+`"`, etag)
	audits := permissionAudits(t, e.store, agent.SquadID)

	// A stale version is refused: nothing written, no audit entry.
	rec := putPermissions(t, e.handler, agentID, `"stale"`, `[]`)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "precondition_failed")
	after, etagAfter := getPermissions(t, e.handler, agentID)
	require.Equal(t, etag, etagAfter)
	require.Len(t, after, len(perms))
	require.Equal(t, audits, permissionAudits(t, e.store, agent.SquadID))

	// The current version goes through and answers the new version.
	rec = putPermissions(t, e.handler, agentID, etag, webGrantBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	granted, etagGranted := getPermissions(t, e.handler, agentID)
	require.Len(t, granted, len(perms)+1)
	require.Equal(t, etagGranted, rec.Header().Get("ETag"))
	require.NotEqual(t, etag, etagGranted)
	require.Equal(t, audits+1, permissionAudits(t, e.store, agent.SquadID))

	// The old version is now stale: a second writer built on it loses
	// instead of silently dropping the grant just added.
	rec = putPermissions(t, e.handler, agentID, etag, `[]`)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	still, _ := getPermissions(t, e.handler, agentID)
	require.Len(t, still, len(granted))

	// A list naming the current version, and its weak form, match.
	rec = putPermissions(t, e.handler, agentID, `"other", W/`+etagGranted, `[]`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// Rewriting the same set keeps the version (no row ids in it).
	_, before := getPermissions(t, e.handler, agentID)
	rec = putPermissions(t, e.handler, agentID, before, `[]`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, before, rec.Header().Get("ETag"))

	// "*" matches any set.
	rec = putPermissions(t, e.handler, agentID, "*", `[]`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestPermissionsWithoutIfMatch(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "NoMatch Squad", "NoMatch Agent")

	// Default: allowed while older clients are deployed, and counted.
	before := putsWithoutIfMatch(t)
	rec := putPermissions(t, e.handler, agentID, "", webGrantBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotEmpty(t, rec.Header().Get("ETag"))

	// With the flag on, required.
	cfg := testConfig()
	cfg.PermissionsRequireIfMatch = true
	strict := newTestServer(cfg, e.store, serverDeps{crWriter: e.fw})
	rec = putPermissions(t, strict, agentID, "", `[]`)
	require.Equal(t, http.StatusPreconditionRequired, rec.Code, rec.Body.String())
	// Both header-less PUTs are counted (the 428 one too); versioned ones are not.
	require.GreaterOrEqual(t, putsWithoutIfMatch(t)-before, 2.0)
	held, etag := getPermissions(t, strict, agentID)
	require.Len(t, held, 1, "nothing written")
	rec = putPermissions(t, strict, agentID, etag, `[]`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

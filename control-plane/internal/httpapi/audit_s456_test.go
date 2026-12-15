package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// S-456: a per-agent credential lives in a Secret, outside the database.
// Its audit entry is written first; when that write fails, the credential
// is neither set nor deleted.
func TestPerAgentCredentialUnchangedWhenAuditFails(t *testing.T) {
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	base := storage.NewMemoryStore()
	secrets := newFakeResourceSecretStore()
	handler := newTestServer(cfg, failingAuditStore{MemoryStore: base}, serverDeps{
		oidcAuth: headerOIDC{
			authOwner: {Email: "s456-owner@example.com", Name: "Owner"},
			authAdmin: {Email: "s456-admin@example.com", Name: "Admin", Groups: []string{platformAdminGroup}},
		},
		resourceSecrets: secrets,
	})
	var squad domain.Squad
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquads, map[string]any{"name": "S456 Squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "S456 Agent"}, http.StatusCreated, &agent)
	res := createBYORestResourceAuthed(t, handler, "s456-api")
	grantAgentOn(t, base, agent.ID, res)
	secretName := kube.ResourceAgentSecretName(res.ID, agent.ID)

	var out map[string]map[string]string
	doJSONAuth(t, handler, authOwner, http.MethodPut, paPath(res.ID, agent.ID),
		map[string]any{"auth": map[string]string{"token": paAgentToken}}, http.StatusInternalServerError, &out)
	require.Equal(t, "internal", out["error"]["code"])
	_, stored := secrets.get(secretName)
	require.False(t, stored, "the credential must not be set without its audit entry")

	// An existing credential is not deleted either.
	require.NoError(t, secrets.EnsureResourceSecret(t.Context(), secretName, map[string]string{"token": paAgentToken}))
	req := httptest.NewRequest(http.MethodDelete, paPath(res.ID, agent.ID), nil)
	req.Header.Set("Authorization", authOwner)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.NotContains(t, secrets.deletedNames(), secretName)
}

// S-456: an audit write that still happens after the fact (here an
// access denial) does not fail the request, but it is counted, not lost.
func TestAfterFactAuditFailureIsCounted(t *testing.T) {
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	handler := NewWithOIDCAuthenticator(cfg, failingAuditStore{MemoryStore: storage.NewMemoryStore()}, headerOIDC{
		authOwner:  {Email: "s456-owner2@example.com", Name: "Owner"},
		authViewer: {Email: "s456-viewer2@example.com", Name: "Viewer"},
	})
	var squad domain.Squad
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquads, map[string]any{"name": "S456 Denied"}, http.StatusCreated, &squad)

	before := auditFailureCount(t, auditAccessDenied)
	var denied map[string]map[string]string
	doJSONAuth(t, handler, authViewer, http.MethodGet, pathSquadsPrefix+squad.ID, nil, http.StatusForbidden, &denied)
	require.GreaterOrEqual(t, auditFailureCount(t, auditAccessDenied), before+1)
}

func auditFailureCount(t *testing.T, action string) float64 {
	t.Helper()
	var m dto.Metric
	require.NoError(t, metrics.AuditWriteFailures.WithLabelValues(action).Write(&m))
	return m.GetCounter().GetValue()
}

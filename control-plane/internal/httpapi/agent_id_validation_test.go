// Probe noise fix (2026-12-08): malformed agent ids (e.g. the tool-gateway
// reachability probe's literal "probe") must be rejected with 400
// invalid_agent_id BEFORE hitting the store — otherwise Postgres raises
// `invalid input syntax for type uuid` and the CP logs "unexpected storage
// error" on every probe tick (8,640×/day).
package httpapi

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

// getAgentSpyStore wraps a Store and fails the test if GetAgent is called.
type getAgentSpyStore struct {
	Store
	t *testing.T
}

func (s getAgentSpyStore) GetAgent(ctx context.Context, id string) (*domain.Agent, error) {
	s.t.Errorf("store.GetAgent must not be called for malformed agent id %q", id)
	return s.Store.GetAgent(ctx, id)
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.Error.Code
}

func TestMalformedAgentIDRejectedBeforeStore(t *testing.T) {
	spy := getAgentSpyStore{Store: storage.NewMemoryStore(), t: t}
	handler := newTestServer(testConfig(), spy, serverDeps{})

	// 1. Gateway policy snapshot endpoint (probe path): ?agent=probe
	rec := doRawNoAuth(t, handler, http.MethodGet, "/internal/v1/policy?agent=probe", "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "invalid_agent_id", errorCode(t, rec))

	// 2. Agent-authenticated endpoint: X-Skquad-Agent-ID: probe
	rec = doAgentRaw(t, handler, "probe", "sometoken", http.MethodGet, "/api/v1/agents/me/resources")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "invalid_agent_id", errorCode(t, rec))

	// 3. A valid-but-unknown uuid must keep its existing behavior (404,
	// store consulted) — the guard only rejects malformed ids.
	// (Fresh spy not used here: 404 requires a store lookup.)
	plain := newTestServer(testConfig(), storage.NewMemoryStore(), serverDeps{})
	rec = doRawNoAuth(t, plain, http.MethodGet, "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000", "")
	require.Equal(t, http.StatusNotFound, rec.Code)
}

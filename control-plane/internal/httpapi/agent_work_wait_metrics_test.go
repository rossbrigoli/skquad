package httpapi

// Chat wake-on-message, step 1: the work long-poll is measured.

import (
	"errors"
	"net/http"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func workWaits(t *testing.T, outcome string) (count float64, observed uint64) {
	t.Helper()
	var c, h dto.Metric
	require.NoError(t, metrics.AgentWorkWaits.WithLabelValues(outcome).Write(&c))
	hist, ok := metrics.AgentWorkWaitSeconds.WithLabelValues(outcome).(interface{ Write(*dto.Metric) error })
	require.True(t, ok)
	require.NoError(t, hist.Write(&h))
	return c.GetCounter().GetValue(), h.GetHistogram().GetSampleCount()
}

// Not parallel: the counters are process-wide.
func TestAgentWorkWaitIsCountedByOutcome(t *testing.T) {
	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)
	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "Wake Metrics"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "Waiter"}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	timeouts, timeoutObs := workWaits(t, "timeout")
	works, workObs := workWaits(t, "work")
	var resp agentWorkWaitResponse
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, "/api/v1/agents/me/work/wait?timeout_seconds=0", nil, http.StatusOK, &resp)
	require.False(t, resp.WorkAvailable)
	c, o := workWaits(t, "timeout")
	require.Equal(t, timeouts+1, c)
	require.Equal(t, timeoutObs+1, o)

	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title": "Wake", "assignee_agent_id": agent.ID,
	}, http.StatusCreated, &domain.Task{})
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, "/api/v1/agents/me/work/wait?timeout_seconds=0", nil, http.StatusOK, &resp)
	require.True(t, resp.WorkAvailable)
	c, o = workWaits(t, "work")
	require.Equal(t, works+1, c)
	require.Equal(t, workObs+1, o)

	errs, errObs := workWaits(t, "error")
	recordAgentWorkWait(false, errors.New("listen failed"), 3*time.Second)
	c, o = workWaits(t, "error")
	require.Equal(t, errs+1, c)
	require.Equal(t, errObs+1, o)
}

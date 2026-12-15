package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func TestAgentReportingLifecycle(t *testing.T) {
	t.Parallel()
	handler := New(testConfig(), storage.NewMemoryStore())
	squad, manager := createSquadAndAgent(t, handler, "", "Team", "Project Manager")
	path := pathSquadsPrefix + squad.ID + pathAgents

	var engineer domain.Agent
	doJSON(t, handler, http.MethodPost, path, map[string]any{
		"name": "Backend Engineer", "reports_to_agent_id": manager.ID,
	}, http.StatusCreated, &engineer)
	require.Equal(t, manager.ID, engineer.ReportsToAgentID)
	require.Empty(t, engineer.AIModelID)
	require.Empty(t, engineer.IdentityID)

	var listed []domain.Agent
	doJSON(t, handler, http.MethodGet, path, nil, http.StatusOK, &listed)
	require.Len(t, listed, 2)
	require.Equal(t, engineer.ID, listed[0].ID)
	require.Equal(t, manager.ID, listed[0].ReportsToAgentID)
	require.Empty(t, listed[1].ReportsToAgentID)

	patch := func(body map[string]any) domain.Agent {
		t.Helper()
		var agent domain.Agent
		doJSON(t, handler, http.MethodPatch, pathAgentsPrefix+engineer.ID, body, http.StatusOK, &agent)
		return agent
	}
	require.Equal(t, manager.ID, patch(map[string]any{"role": "developer"}).ReportsToAgentID)
	require.Empty(t, patch(map[string]any{"reports_to_agent_id": ""}).ReportsToAgentID)
	require.Equal(t, manager.ID, patch(map[string]any{"reports_to_agent_id": manager.ID}).ReportsToAgentID)

	doJSONNoBody(t, handler, http.MethodDelete, pathAgentsPrefix+manager.ID, nil, http.StatusNoContent)
	var detached domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+engineer.ID, nil, http.StatusOK, &detached)
	require.Empty(t, detached.ReportsToAgentID)
	require.Equal(t, "developer", detached.Role)
}

func TestAgentReportingRejectsInvalidLinks(t *testing.T) {
	t.Parallel()
	handler := New(testConfig(), storage.NewMemoryStore())
	squad, lead := createSquadAndAgent(t, handler, "", "Team", "Lead")
	_, outsider := createSquadAndAgent(t, handler, "", "Other team", "Outsider")
	path := pathSquadsPrefix + squad.ID + pathAgents
	for _, id := range []string{"invalid", "00000000-0000-4000-8000-000000000000", outsider.ID} {
		requireErrorCode(t, handler, http.MethodPost, path, map[string]any{
			"name": "Manager", "reports_to_agent_id": id,
		}, http.StatusBadRequest, "invalid_agent_manager")
	}
	var manager, engineer domain.Agent
	doJSON(t, handler, http.MethodPost, path, map[string]any{
		"name": "Manager", "reports_to_agent_id": lead.ID,
	}, http.StatusCreated, &manager)
	doJSON(t, handler, http.MethodPost, path, map[string]any{
		"name": "Engineer", "reports_to_agent_id": manager.ID,
	}, http.StatusCreated, &engineer)
	for _, id := range []string{lead.ID, manager.ID, engineer.ID} {
		requireErrorCode(t, handler, http.MethodPatch, pathAgentsPrefix+lead.ID, map[string]any{
			"reports_to_agent_id": id,
		}, http.StatusBadRequest, "agent_reporting_cycle")
	}
	requireErrorCode(t, handler, http.MethodPatch, pathAgentsPrefix+manager.ID, map[string]any{
		"reports_to_agent_id": outsider.ID,
	}, http.StatusBadRequest, "invalid_agent_manager")
	var unchanged domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+manager.ID, nil, http.StatusOK, &unchanged)
	require.Equal(t, lead.ID, unchanged.ReportsToAgentID)
}

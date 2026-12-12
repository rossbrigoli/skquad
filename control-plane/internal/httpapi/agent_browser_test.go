package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type fakeBrowserStates struct {
	states map[string]domain.AgentBrowser
	err    error
	calls  int
	squads []string
}

func (f *fakeBrowserStates) SquadBrowserStates(_ context.Context, squadID string) (map[string]domain.AgentBrowser, error) {
	f.calls++
	f.squads = append(f.squads, squadID)
	return f.states, f.err
}

func seedBrowserSquad(t *testing.T, handler http.Handler) (string, string, string) {
	t.Helper()
	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "Browser Squad"}, http.StatusCreated, &squad)
	var a, b domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Surfer", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &a)
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Writer", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &b)
	return squad.ID, a.ID, b.ID
}

func TestAgentBrowserStateOnListAndGet(t *testing.T) {
	store := storage.NewMemoryStore()
	squadID, surfer, writer := seedBrowserSquad(t, New(testConfig(), store))

	fake := &fakeBrowserStates{states: map[string]domain.AgentBrowser{
		surfer: {State: domain.AgentBrowserStateError, Reason: "quota"},
	}}
	handler := NewWithBrowserStates(testConfig(), store, fake)

	var list []map[string]any
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squadID+pathAgents, nil, http.StatusOK, &list)
	require.Len(t, list, 2)
	require.Equal(t, 1, fake.calls, "one CR read per list, not one per agent")
	byID := map[string]any{}
	for _, a := range list {
		byID[a["id"].(string)] = a["browser"]
	}
	require.Equal(t, map[string]any{"state": "error", "reason": "quota"}, byID[surfer])
	require.Equal(t, map[string]any{"state": "none"}, byID[writer], "an agent without a CR entry reports none")

	var one map[string]any
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+surfer, nil, http.StatusOK, &one)
	require.Equal(t, map[string]any{"state": "error", "reason": "quota"}, one["browser"])
	require.Equal(t, []string{squadID, squadID}, fake.squads)
}

func TestAgentBrowserStateOmittedWhenOffOrUnreadable(t *testing.T) {
	store := storage.NewMemoryStore()
	squadID, surfer, _ := seedBrowserSquad(t, New(testConfig(), store))

	// Mode off: no reader, no field.
	var list []map[string]any
	doJSON(t, New(testConfig(), store), http.MethodGet, pathSquadsPrefix+squadID+pathAgents, nil, http.StatusOK, &list)
	for _, a := range list {
		require.NotContains(t, a, "browser")
	}

	// Cluster read fails: the field is left off, the request still works.
	handler := NewWithBrowserStates(testConfig(), store, &fakeBrowserStates{err: errors.New("apiserver down")})
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squadID+pathAgents, nil, http.StatusOK, &list)
	for _, a := range list {
		require.NotContains(t, a, "browser")
	}
	var one map[string]any
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+surfer, nil, http.StatusOK, &one)
	require.NotContains(t, one, "browser")
}

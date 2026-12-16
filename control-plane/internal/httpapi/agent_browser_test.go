package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type fakeBrowserStates struct {
	states  map[string]domain.AgentBrowser
	runtime map[string]domain.AgentRuntime
	err     error
	calls   int
	squads  []string
}

func (f *fakeBrowserStates) SquadAgentStates(_ context.Context, squadID string) (map[string]kube.AgentStates, error) {
	f.calls++
	f.squads = append(f.squads, squadID)
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]kube.AgentStates{}
	for id, b := range f.states {
		st := out[id]
		st.Browser = b
		out[id] = st
	}
	for id, r := range f.runtime {
		st := out[id]
		st.Runtime = r
		out[id] = st
	}
	return out, nil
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
	require.NotContains(t, one, "runtime")
}

func TestAgentRuntimeStateOnListAndGet(t *testing.T) {
	store := storage.NewMemoryStore()
	squadID, surfer, writer := seedBrowserSquad(t, New(testConfig(), store))

	fake := &fakeBrowserStates{runtime: map[string]domain.AgentRuntime{
		surfer: {State: domain.AgentRuntimeStarting},
	}}
	handler := NewWithBrowserStates(testConfig(), store, fake)

	var list []map[string]any
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squadID+pathAgents, nil, http.StatusOK, &list)
	require.Len(t, list, 2)
	require.Equal(t, 1, fake.calls, "runtime and browser come from one CR read")
	byID := map[string]map[string]any{}
	for _, a := range list {
		byID[a["id"].(string)] = a
	}
	require.Equal(t, map[string]any{"state": "starting"}, byID[surfer]["runtime"])
	require.NotContains(t, byID[writer], "runtime", "an agent without a CR reports no runtime")

	var one map[string]any
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+surfer, nil, http.StatusOK, &one)
	require.Equal(t, map[string]any{"state": "starting"}, one["runtime"])
}

func TestResolveAgentCRStates(t *testing.T) {
	fake := &fakeBrowserStates{}
	reader, show := resolveAgentCRStates(nil, fake)
	require.Same(t, fake, reader)
	require.True(t, show, "an explicit test reader also reports the browser")

	for _, cfg := range []*config.Config{
		nil,
		{K8sEnabled: false, K8sAPIBase: "https://k8s", K8sTokenFile: "/token"},
		{K8sEnabled: true, K8sTokenFile: "/token"},
		{K8sEnabled: true, K8sAPIBase: "https://k8s"},
	} {
		reader, show = resolveAgentCRStates(cfg, nil)
		require.Nil(t, reader)
		require.False(t, show)
	}

	// Cluster access configured but the token cannot be read.
	reader, show = resolveAgentCRStates(&config.Config{K8sEnabled: true, K8sAPIBase: "https://k8s", K8sTokenFile: t.TempDir() + "/missing"}, nil)
	require.Nil(t, reader)
	require.False(t, show)
}

func TestAttachAgentStatesHidesBrowserOutsidePerAgentMode(t *testing.T) {
	store := storage.NewMemoryStore()
	squadID, surfer, _ := seedBrowserSquad(t, New(testConfig(), store))
	s := &Server{agentStates: &fakeBrowserStates{
		states:  map[string]domain.AgentBrowser{surfer: {State: domain.AgentBrowserStateOnline}},
		runtime: map[string]domain.AgentRuntime{surfer: {State: domain.AgentRuntimeOnline}},
	}}
	agent := &domain.Agent{ID: surfer}
	s.attachBrowserStates(context.Background(), squadID, agent)
	require.Nil(t, agent.Browser, "browser mode off: no browser field")
	require.Equal(t, &domain.AgentRuntime{State: domain.AgentRuntimeOnline}, agent.Runtime)
}

func TestDashboardAgentsCarryRuntimeFromOneRead(t *testing.T) {
	store := storage.NewMemoryStore()
	squadID, surfer, writer := seedBrowserSquad(t, New(testConfig(), store))
	fake := &fakeBrowserStates{runtime: map[string]domain.AgentRuntime{
		surfer: {State: domain.AgentRuntimeOffline},
	}}
	handler := NewWithBrowserStates(testConfig(), store, fake)

	var payload DashboardPayload
	doJSON(t, handler, http.MethodGet, pathDashboard, nil, http.StatusOK, &payload)
	require.Equal(t, []string{""}, fake.squads, "one read of every Agent CR")
	var found int
	for _, sq := range payload.Squads {
		if sq.ID != squadID {
			continue
		}
		for _, a := range sq.Agents {
			switch a.ID {
			case surfer:
				require.Equal(t, &domain.AgentRuntime{State: domain.AgentRuntimeOffline}, a.Runtime)
				found++
			case writer:
				require.Nil(t, a.Runtime, "no CR, no runtime")
				found++
			}
		}
	}
	require.Equal(t, 2, found)

	// A failed read leaves the dashboard working, without runtime.
	failing := NewWithBrowserStates(testConfig(), store, &fakeBrowserStates{err: errors.New("apiserver down")})
	var degraded DashboardPayload
	doJSON(t, failing, http.MethodGet, pathDashboard, nil, http.StatusOK, &degraded)
	for _, sq := range degraded.Squads {
		for _, a := range sq.Agents {
			require.Nil(t, a.Runtime)
		}
	}
	require.Nil(t, (&Server{}).agentRuntimes(context.Background()), "no reader, no runtimes")
}

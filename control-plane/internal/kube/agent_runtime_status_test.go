package kube

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func TestRuntimeStateFromCR(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   crRuntimeStatus
		want domain.AgentRuntime
	}{
		{"scaled to zero", crRuntimeStatus{Ready: true, Phase: "Ready", Reason: "ScaledToZero"}, domain.AgentRuntime{State: "offline"}},
		{"ready with no replicas", crRuntimeStatus{Ready: true, Phase: "Ready"}, domain.AgentRuntime{State: "offline"}},
		{"pod ready", crRuntimeStatus{Replicas: 1, Ready: true, Phase: "Ready", Reason: "DeploymentReady"}, domain.AgentRuntime{State: "online"}},
		{"not reconciled yet", crRuntimeStatus{}, domain.AgentRuntime{State: "starting"}},
		{"pod starting", crRuntimeStatus{Replicas: 1, Phase: "Progressing", Reason: "PodNotReady"}, domain.AgentRuntime{State: "starting"}},
		{"readiness check failed", crRuntimeStatus{Replicas: 1, Phase: "Progressing", Reason: "ReadinessCheckFailed"}, domain.AgentRuntime{State: "starting"}},
		{"workspace pending", crRuntimeStatus{Replicas: 1, Phase: "Progressing", Reason: "WorkspacePending"}, domain.AgentRuntime{State: "error", Reason: "workspace"}},
		{"no credential", crRuntimeStatus{Replicas: 1, Phase: "Progressing", Reason: "CredentialNotProvisioned"}, domain.AgentRuntime{State: "error", Reason: "credential"}},
		{"virtual key missing", crRuntimeStatus{Replicas: 1, Phase: "Progressing", Reason: "VirtualKeySecretMissing"}, domain.AgentRuntime{State: "error", Reason: "credential"}},
		{"orphaned", crRuntimeStatus{Phase: "Orphaned", Reason: "SquadNamespaceGone"}, domain.AgentRuntime{State: "error", Reason: "orphaned"}},
		{"unknown reason", crRuntimeStatus{Replicas: 1, Phase: "Progressing", Reason: "Something new"}, domain.AgentRuntime{State: "starting", Reason: "unknown"}},
	}
	for _, c := range cases {
		if got := runtimeStateFromCR(c.in); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestSquadAgentStatesReadsBrowserAndRuntime(t *testing.T) {
	t.Parallel()

	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"items":[
 {"metadata":{"labels":{"skquad.io/agent-id":"a-up"}},"spec":{},"status":{"replicas":1,"ready":true,"phase":"Ready","reason":"DeploymentReady"}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-down"}},"spec":{},"status":{"ready":true,"phase":"Ready","reason":"ScaledToZero"}}
]}`))
	}))
	defer server.Close()

	reader := &BrowserStatusReader{baseURL: server.URL, namespace: testNamespace, groupVersion: testAPIVersion, token: testToken, client: server.Client()}
	states, err := reader.SquadAgentStates(context.Background(), "sq-1")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want one LIST", calls)
	}
	if states["a-up"].Runtime.State != "online" || states["a-down"].Runtime.State != "offline" {
		t.Fatalf("runtime states = %+v", states)
	}
	if states["a-up"].Browser.State != "none" {
		t.Fatalf("browser state = %+v, want none (no spec.browser)", states["a-up"].Browser)
	}
}

func TestSquadAgentStatesReportsErrors(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("labelSelector"), "bad-json") {
			_, _ = w.Write([]byte(`{"items":`))
			return
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer server.Close()
	reader := &BrowserStatusReader{baseURL: server.URL, namespace: testNamespace, groupVersion: testAPIVersion, token: testToken, client: server.Client()}
	if _, err := reader.SquadAgentStates(context.Background(), "sq-1"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want an HTTP 403 error", err)
	}
	if _, err := reader.SquadAgentStates(context.Background(), "bad-json"); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("err = %v, want a decode error", err)
	}
}

func TestSquadAgentStatesWithoutSquadListsEveryAgent(t *testing.T) {
	t.Parallel()

	var rawQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer server.Close()
	reader := &BrowserStatusReader{baseURL: server.URL, namespace: testNamespace, groupVersion: testAPIVersion, token: testToken, client: server.Client()}
	if _, err := reader.SquadAgentStates(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if rawQuery != "resourceVersion=0" {
		t.Fatalf("query = %q, want no label selector", rawQuery)
	}
}

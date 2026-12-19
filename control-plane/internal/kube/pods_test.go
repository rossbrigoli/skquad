package kube

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skquad-ai/skquad/control-plane/internal/config"
)

// S-189 coverage: pod restart helper (S-162).

func newTestRestarter(t *testing.T, h http.HandlerFunc) *PodRestarter {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return &PodRestarter{
		baseURL:      server.URL,
		namespace:    testNamespace,
		groupVersion: testAPIVersion,
		token:        testToken,
		client:       server.Client(),
	}
}

func TestRestartAgentPodsCountsDeleted(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath, gotAuth string
	p := newTestRestarter(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"PodList","items":[{"metadata":{"name":"agent-a-xyz"}},{"metadata":{"name":"agent-a-abc"}}]}`))
	})

	n, err := p.RestartAgentPods(context.Background(), "agent-a")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("deleted = %d, want 2", n)
	}
	if gotMethod != http.MethodDelete {
		t.Fatalf("method = %s", gotMethod)
	}
	want := fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s%%3D%s", testNamespace, LabelAgentID, "agent-a")
	if gotPath != want {
		t.Fatalf("path = %q, want %q", gotPath, want)
	}
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("auth = %q", gotAuth)
	}
}

func TestRestartAgentPodsEmptyAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("no matching pods is zero not error", func(t *testing.T) {
		p := newTestRestarter(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		n, err := p.RestartAgentPods(context.Background(), "ghost")
		if err != nil || n != 0 {
			t.Fatalf("n=%d err=%v, want 0/<nil>", n, err)
		}
	})

	t.Run("empty item list", func(t *testing.T) {
		p := newTestRestarter(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"items":[]}`))
		})
		n, err := p.RestartAgentPods(context.Background(), "agent-b")
		if err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})

	t.Run("non-200 propagates", func(t *testing.T) {
		p := newTestRestarter(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
		if _, err := p.RestartAgentPods(context.Background(), "agent-c"); err == nil {
			t.Fatal("401 must error")
		}
	})

	t.Run("unparsable response propagates", func(t *testing.T) {
		p := newTestRestarter(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("not json"))
		})
		if _, err := p.RestartAgentPods(context.Background(), "agent-d"); err == nil {
			t.Fatal("bad JSON must error")
		}
	})
}

func TestNewPodRestarterConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tokFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokFile, []byte(" pod-token\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := NewPodRestarter(&config.Config{
		K8sAPIBase:   "https://api.test/",
		K8sNamespace: "skquad-system",
		K8sTokenFile: tokFile,
		K8sInsecure:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.token != "pod-token" {
		t.Fatalf("token = %q (must be trimmed)", p.token)
	}
	if p.baseURL != "https://api.test" {
		t.Fatalf("baseURL = %q", p.baseURL)
	}

	if _, err := NewPodRestarter(&config.Config{K8sTokenFile: filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("missing token file must error")
	}
}

// WS-NS: agent pods live in the squad namespace, not the control-plane
// namespace. Both pod consumers must resolve the workload namespace from
// the Agent CR (status.workloadNamespace, stamped by the operator).

func TestRestartAgentPodsUsesWorkloadNamespaceFromCR(t *testing.T) {
	t.Parallel()

	var crPath, deletePath string
	p := newTestRestarter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			crPath = r.URL.RequestURI()
			_, _ = w.Write([]byte(`{"status":{"workloadNamespace":"squad-alpha"}}`))
			return
		}
		deletePath = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-a-xyz"}}]}`))
	})

	n, err := p.RestartAgentPods(context.Background(), "a")
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	wantCR := fmt.Sprintf("/apis/%s/namespaces/%s/agents/agent-a", testAPIVersion, testNamespace)
	if crPath != wantCR {
		t.Fatalf("cr path = %q, want %q", crPath, wantCR)
	}
	wantDelete := fmt.Sprintf("/api/v1/namespaces/squad-alpha/pods?labelSelector=%s%%3D%s", LabelAgentID, "a")
	if deletePath != wantDelete {
		t.Fatalf("delete path = %q, want %q", deletePath, wantDelete)
	}
}

func TestRestartAgentPodsFallsBackWithoutWorkloadNamespace(t *testing.T) {
	t.Parallel()

	var deletePath string
	p := newTestRestarter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound) // operator predates the field
			return
		}
		deletePath = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"items":[]}`))
	})

	if _, err := p.RestartAgentPods(context.Background(), "agent-a"); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s%%3D%s", testNamespace, LabelAgentID, "agent-a")
	if deletePath != want {
		t.Fatalf("delete path = %q, want fallback %q", deletePath, want)
	}
}

func newTestPodExec(t *testing.T, h http.HandlerFunc) *AgentPodExec {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return &AgentPodExec{
		baseURL:      server.URL,
		namespace:    testNamespace,
		groupVersion: testAPIVersion,
		token:        testToken,
		client:       server.Client(),
	}
}

func TestRunningPodForAgentResolvesWorkloadNamespace(t *testing.T) {
	t.Parallel()

	var listPath string
	p := newTestPodExec(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/agents/") {
			_, _ = w.Write([]byte(`{"status":{"workloadNamespace":"squad-beta"}}`))
			return
		}
		listPath = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-b-1"},"status":{"phase":"Running"}}]}`))
	})

	ns, pod, err := p.RunningPodForAgent(context.Background(), "agent-b")
	if err != nil {
		t.Fatal(err)
	}
	if ns != "squad-beta" || pod != "agent-b-1" {
		t.Fatalf("ns=%q pod=%q, want squad-beta/agent-b-1", ns, pod)
	}
	want := fmt.Sprintf("/api/v1/namespaces/squad-beta/pods?labelSelector=%s%%3D%s", LabelAgentID, "agent-b")
	if listPath != want {
		t.Fatalf("list path = %q, want %q", listPath, want)
	}
}

func TestRunningPodForAgentNoRunningPod(t *testing.T) {
	t.Parallel()

	p := newTestPodExec(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/agents/") {
			_, _ = w.Write([]byte(`{"status":{"workloadNamespace":"squad-beta"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-b-1"},"status":{"phase":"Pending"}}]}`))
	})

	if _, _, err := p.RunningPodForAgent(context.Background(), "agent-b"); !errors.Is(err, ErrNoRunningPod) {
		t.Fatalf("err = %v, want ErrNoRunningPod", err)
	}
}

// ADR-0030 D6: with browser pods in squad namespaces, workspace exec and
// restart must still find agent pods only. They list pods by
// skquad.io/agent-id; the operator labels a browser pod with
// skquad.io/browser-agent-id instead and never with skquad.io/agent-id
// (operator pod_roles_s468_test.go), so a browser pod never matches.
func TestWorkspaceExecSelectorNeverMatchesBrowserPods(t *testing.T) {
	if LabelAgentID != "skquad.io/agent-id" {
		t.Fatalf("LabelAgentID = %q; the operator sets skquad.io/agent-id on agent pods only", LabelAgentID)
	}
	browserPod := map[string]string{
		"app.kubernetes.io/component": "browser-service",
		"skquad.io/browser-agent-id":  "agent-b",
		"skquad.io/browser-mode":      "per-agent",
	}
	if _, ok := browserPod[LabelAgentID]; ok {
		t.Fatal("a browser pod would match the workspace exec selector")
	}
}

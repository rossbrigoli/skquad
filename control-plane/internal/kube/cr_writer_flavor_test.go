package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-294: the CR writer resolves the agent's flavor to its image. The
// flavor map is the allowlist: unknown/unset flavors (and base) always
// fall back to the platform default agentImage.

func TestResolveAgentImage(t *testing.T) {
	w := &CRWriter{
		agentImage: "ghcr.io/rossbrigoli/skquad-agent-runtime:0.1.0",
		agentFlavors: map[string]string{
			"node-dev": "ghcr.io/rossbrigoli/skquad-agent-node-dev@sha256:aaaa",
		},
	}
	cases := []struct{ flavor, want string }{
		{"", "ghcr.io/rossbrigoli/skquad-agent-runtime:0.1.0"},
		{"base", "ghcr.io/rossbrigoli/skquad-agent-runtime:0.1.0"},
		{"node-dev", "ghcr.io/rossbrigoli/skquad-agent-node-dev@sha256:aaaa"},
		{"NODE-DEV", "ghcr.io/rossbrigoli/skquad-agent-node-dev@sha256:aaaa"}, // normalized
		{"ghost-dev", "ghcr.io/rossbrigoli/skquad-agent-runtime:0.1.0"},       // unknown → default
	}
	for _, tc := range cases {
		if got := w.resolveAgentImage(tc.flavor); got != tc.want {
			t.Errorf("resolveAgentImage(%q) = %q, want %q", tc.flavor, got, tc.want)
		}
	}
}

func TestUpsertAgentWritesFlavorResolvedImage(t *testing.T) {
	t.Parallel()

	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	writer := &CRWriter{
		baseURL:      server.URL,
		namespace:    testNamespace,
		groupVersion: testAPIVersion,
		agentImage:   runtimeImageRef,
		agentFlavors: map[string]string{
			"python-dev": "ghcr.io/rossbrigoli/skquad-agent-python-dev@sha256:cccc",
		},
		token:  testToken,
		client: server.Client(),
	}
	agent := &domain.Agent{ID: "agent-flavor", SquadID: testSquadName, Flavor: "python-dev", IdleTimeoutSec: 300}
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	spec := gotBody["spec"].(map[string]any)
	if got := spec["image"]; got != "ghcr.io/rossbrigoli/skquad-agent-python-dev@sha256:cccc" {
		t.Fatalf("spec.image = %v, want the flavor image", got)
	}

	// Base (and legacy agents with no flavor) keep the platform default.
	agent.Flavor = ""
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	if got := gotBody["spec"].(map[string]any)["image"]; got != runtimeImageRef {
		t.Fatalf("spec.image = %v, want the platform default %q", got, runtimeImageRef)
	}
}

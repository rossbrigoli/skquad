package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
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

// GP-0: flavor→resource-class resolution and CR emission, plus the
// configurable default flavor for unset agent flavors.

func TestResolveAgentResources(t *testing.T) {
	w := &CRWriter{
		agentFlavorResources: map[string]config.FlavorResources{
			"full": {CPURequest: "250m", MemoryRequest: "1Gi", CPULimit: "2", MemoryLimit: "2Gi"},
			"tiny": {}, // configured but empty = no tier
		},
		agentDefaultFlavor: "full",
	}
	if res, ok := w.resolveAgentResources("full"); !ok || res.CPURequest != "250m" || res.MemoryLimit != "2Gi" {
		t.Fatalf("full tier = %+v %v", res, ok)
	}
	// Unset flavor falls to the default flavor (full) — GP-0 intent.
	if res, ok := w.resolveAgentResources(""); !ok || res.MemoryRequest != "1Gi" {
		t.Fatalf("default-flavor tier = %+v %v", res, ok)
	}
	// Explicit base stays base even when default flavor is raised.
	if _, ok := w.resolveAgentResources("base"); ok {
		t.Fatal("explicit base must not inherit the raised default flavor")
	}
	if _, ok := w.resolveAgentResources("tiny"); ok {
		t.Fatal("empty tier must resolve to not-ok")
	}
	if _, ok := w.resolveAgentResources("ghost"); ok {
		t.Fatal("unknown flavor must resolve to not-ok")
	}
}

func TestDefaultFlavorResolvesImage(t *testing.T) {
	w := &CRWriter{
		agentImage:         runtimeImageRef,
		agentFlavors:       map[string]string{"full": "fullimg"},
		agentDefaultFlavor: "full",
	}
	if got := w.resolveAgentImage(""); got != "fullimg" {
		t.Fatalf("unset flavor with raised default = %q, want fullimg", got)
	}
	if got := w.resolveAgentImage("base"); got != runtimeImageRef {
		t.Fatalf("explicit base = %q, want platform default", got)
	}
}

func TestUpsertAgentWritesFlavorResources(t *testing.T) {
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
			"full": "fullimg",
		},
		agentFlavorResources: map[string]config.FlavorResources{
			"full": {CPURequest: "250m", MemoryRequest: "1Gi", CPULimit: "2", MemoryLimit: "2Gi"},
		},
		agentDefaultFlavor: "full",
		token:              testToken,
		client:             server.Client(),
	}
	agent := &domain.Agent{ID: "agent-res", SquadID: testSquadName, Flavor: "full", IdleTimeoutSec: 300}
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	spec := gotBody["spec"].(map[string]any)
	for k, want := range map[string]string{
		"resourceCpuRequest":    "250m",
		"resourceMemoryRequest": "1Gi",
		"resourceCpuLimit":      "2",
		"resourceMemoryLimit":   "2Gi",
	} {
		if spec[k] != want {
			t.Fatalf("spec[%s] = %v, want %q", k, spec[k], want)
		}
	}

	// A flavor without a tier emits no resource fields.
	writer.agentDefaultFlavor = ""
	agent.Flavor = ""
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	spec = gotBody["spec"].(map[string]any)
	if _, ok := spec["resourceCpuRequest"]; ok {
		t.Fatal("unflavored agent must not carry resource fields")
	}
}

package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-439: spec.chatMaxToolSteps is emitted only when the agent carries a
// per-agent chat tool budget; absent means the operator's platform default.
func TestUpsertAgentEmitsChatMaxToolStepsOnlyWhenSet(t *testing.T) {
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
		token:        testToken,
		client:       server.Client(),
	}
	agent := &domain.Agent{ID: "agent-chat-budget", SquadID: testSquadName, Role: "coder"}

	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	spec := gotBody["spec"].(map[string]any)
	if _, present := spec["chatMaxToolSteps"]; present {
		t.Fatalf("spec.chatMaxToolSteps must be absent without an override, got %v", spec["chatMaxToolSteps"])
	}

	steps := 24
	agent.ChatMaxToolSteps = &steps
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	spec = gotBody["spec"].(map[string]any)
	if got, ok := spec["chatMaxToolSteps"].(float64); !ok || got != 24 {
		t.Fatalf("spec.chatMaxToolSteps = %v, want 24", spec["chatMaxToolSteps"])
	}
}

package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Workspace browse lease (WS-LEASE). The control-plane refreshes this
// annotation on the Agent CR on every workspace API request; the
// operator treats a fresh lease as "keep the pod at 1 replica" even when
// the agent is not busy — a human is browsing its workspace. The lease
// never starts an LLM session: it only affects pod replicas.
//
// The annotation key must stay in sync with the operator's
// workspaceLeaseAnnotation (agent_controller.go).
const WorkspaceLeaseAnnotation = "skquad.io/workspace-lease-until"

// PatchWorkspaceLease stamps skquad.io/workspace-lease-until on the
// agent's CR with a plain merge-patch. A merge-patch (not SSA) keeps the
// field out of the CR writer's field-manager ownership, so subsequent
// UpsertAgent applies never clear it.
func (p *AgentPodExec) PatchWorkspaceLease(ctx context.Context, agentID string, until time.Time) error {
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]string{
				WorkspaceLeaseAnnotation: until.UTC().Format(time.RFC3339),
			},
		},
	})
	if err != nil {
		return fmt.Errorf("podexec: marshal lease: %w", err)
	}
	url := fmt.Sprintf("%s/apis/%s/namespaces/%s/agents/agent-%s",
		p.baseURL, p.groupVersion, p.namespace, agentID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("podexec: build lease patch: %w", err)
	}
	req.Header.Set("Authorization", bearerPrefix+p.token)
	req.Header.Set("Content-Type", "application/merge-patch+json")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("podexec: patch lease: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("podexec: patch lease: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	return nil
}

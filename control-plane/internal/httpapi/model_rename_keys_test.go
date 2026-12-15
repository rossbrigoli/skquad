package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const renamedModelTwo = "cascade/two-renamed"

type renameResponse struct {
	domain.AIModel
	KeyConvergence *struct {
		Operation      string             `json:"operation"`
		AffectedAgents int                `json:"affected_agents"`
		KeyActions     []cascadeKeyAction `json:"key_actions"`
		Failures       []cascadeFailure   `json:"failures"`
	} `json:"key_convergence"`
}

// S-458: renaming a model rewrites the keys of the agents bound to it at
// once. Without it the keys allow only the old name, which the gateway no
// longer routes, until an admin reconcile or a credential rotation.
func TestRenameModelConvergesBoundAgentKeys(t *testing.T) {
	f := newCascadeFixture(t)
	fbToken, soloToken, otherToken := f.token(t, f.agentFB.ID), f.token(t, f.agentSolo.ID), f.token(t, f.agentOther.ID)
	require.True(t, f.gateway.canCall(soloToken, modelTwoName))

	pendingBefore := f.pendingAgentUpserts(t)

	var resp renameResponse
	doJSON(t, f.handler, http.MethodPatch, pathAIModels+"/"+f.modelTwo.ID, map[string]any{
		"model_name": renamedModelTwo,
	}, http.StatusOK, &resp)
	require.Equal(t, renamedModelTwo, resp.ModelName)
	require.NotNil(t, resp.KeyConvergence)
	require.Equal(t, "rename", resp.KeyConvergence.Operation)
	require.Equal(t, 2, resp.KeyConvergence.AffectedAgents, "the fallback-bound and the primary-bound agent")
	require.Empty(t, resp.KeyConvergence.Failures)
	require.Len(t, resp.KeyConvergence.KeyActions, 2)

	for _, token := range []string{fbToken, soloToken} {
		require.True(t, f.gateway.canCall(token, renamedModelTwo), "bound key must allow the new name")
		require.False(t, f.gateway.canCall(token, modelTwoName), "bound key must not keep the old name")
	}
	require.True(t, f.gateway.canCall(otherToken, modelOneName), "an agent not bound to the model is untouched")
	require.Contains(t, f.auditActions(t), "aimodel.cascade.rename")

	// The bound agents' CRs (which carry the model name) are re-published.
	after := f.pendingAgentUpserts(t)
	require.Greater(t, after[f.agentFB.ID], pendingBefore[f.agentFB.ID])
	require.Greater(t, after[f.agentSolo.ID], pendingBefore[f.agentSolo.ID])
	require.Equal(t, pendingBefore[f.agentOther.ID], after[f.agentOther.ID])
}

// A failed key update does not undo the rename (already live at the
// gateway); it is reported so the admin can run the key reconcile.
func TestRenameModelReportsKeyFailures(t *testing.T) {
	f := newCascadeFixture(t)
	f.gateway.mu.Lock()
	f.gateway.failUpdate = true
	f.gateway.mu.Unlock()

	var resp renameResponse
	doJSON(t, f.handler, http.MethodPatch, pathAIModels+"/"+f.modelTwo.ID, map[string]any{
		"model_name": renamedModelTwo,
	}, http.StatusOK, &resp)
	require.Equal(t, renamedModelTwo, resp.ModelName)
	require.NotNil(t, resp.KeyConvergence)
	require.Len(t, resp.KeyConvergence.Failures, 2)
	require.Equal(t, "converge", resp.KeyConvergence.Failures[0].Stage)
}

// An update that keeps the name answers with the plain model.
func TestModelUpdateWithoutRenameHasNoKeyConvergence(t *testing.T) {
	f := newCascadeFixture(t)
	var resp renameResponse
	doJSON(t, f.handler, http.MethodPatch, pathAIModels+"/"+f.modelTwo.ID, map[string]any{
		"display_name": "Two, relabelled",
	}, http.StatusOK, &resp)
	require.Nil(t, resp.KeyConvergence)
	require.NotContains(t, f.auditActions(t), "aimodel.cascade.rename")
}

// pendingAgentUpserts counts pending upsert_agent outbox events per agent.
func (f *cascadeFixture) pendingAgentUpserts(t *testing.T) map[string]int {
	t.Helper()
	events, err := f.store.ListKubernetesOutbox(context.Background(), domain.KubernetesOutboxPending, 10000)
	require.NoError(t, err)
	out := map[string]int{}
	for _, e := range events {
		if e.Operation == domain.KubernetesOpUpsertAgent {
			out[e.AggregateID]++
		}
	}
	return out
}

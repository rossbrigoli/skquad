package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-458 (remediation plan 2.5): an agent's LLM gateway virtual key allows
// model *names* (ADR-0010 D5). Binding changes, grant revokes, deprecations
// and deletes already converge the affected keys at once. A rename did
// not: the gateway deployment moved to the new name while every bound
// agent's key still allowed only the old one, so those agents could not
// call their model until an admin reconcile or a credential rotation. The
// store re-publishes the bound agents' CRs in the rename transaction (the
// CR carries the name); this converges their keys right after it.

// aiModelUpdateResponse is the PATCH answer when the model was renamed:
// the model, plus what happened to the bound agents' keys.
type aiModelUpdateResponse struct {
	*domain.AIModel
	KeyConvergence *cascadeReport `json:"key_convergence"`
}

// convergeKeysAfterModelRename rewrites the virtual key of every agent
// bound to model (either slot). Failures do not undo the rename, which is
// already stored and live at the gateway; they are reported in the
// response, audited and logged, and the admin key reconcile repairs them.
func (s *Server) convergeKeysAfterModelRename(r *http.Request, model *domain.AIModel, oldName string) *cascadeReport {
	report := &cascadeReport{ModelID: model.ID, Operation: "rename", KeyActions: []cascadeKeyAction{}, Failures: []cascadeFailure{}}
	agents, err := s.modelBoundAgents(r.Context(), model.ID, "")
	if err != nil {
		report.Failures = append(report.Failures, cascadeFailure{Stage: "enumerate", Error: err.Error()})
		s.finishRenameConvergence(r, report, oldName, model.ModelName)
		return report
	}
	report.AffectedAgents = len(agents)
	for _, agent := range agents {
		action, err := s.syncAgentGatewayKey(r.Context(), agent)
		if err != nil {
			report.Failures = append(report.Failures, cascadeFailure{
				AgentID: agent.ID, AgentName: agent.Name, SquadID: agent.SquadID,
				Stage: "converge", Error: err.Error(),
			})
			continue
		}
		if action != "none" {
			report.KeyActions = append(report.KeyActions, cascadeKeyAction{
				AgentID: agent.ID, AgentName: agent.Name, SquadID: agent.SquadID, Action: action,
			})
		}
	}
	s.finishRenameConvergence(r, report, oldName, model.ModelName)
	return report
}

func (s *Server) finishRenameConvergence(r *http.Request, report *cascadeReport, oldName, newName string) {
	if report.AffectedAgents == 0 && !report.hasFailures() {
		return
	}
	s.recordUserAudit(r, "aimodel.cascade.rename", "ai_model", report.ModelID, "", report.metadata())
	if report.hasFailures() {
		slog.Error("model rename: agent keys not converged; run the gateway key reconcile",
			"model_id", report.ModelID, "old_name", oldName, "new_name", newName, "failures", len(report.Failures))
	}
}

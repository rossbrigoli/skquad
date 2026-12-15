package kube

import (
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// AgentStates is what one Agent CR says about an agent: its browser pod
// (S-375) and its own runtime pod (S-473).
type AgentStates struct {
	Browser domain.AgentBrowser
	Runtime domain.AgentRuntime
}

// crRuntimeStatus is the slice of the operator-written Agent status that
// describes the agent's own Deployment (operator setAgentReadyStatus).
type crRuntimeStatus struct {
	Replicas int32  `json:"replicas"`
	Ready    bool   `json:"ready"`
	Phase    string `json:"phase"`
	Reason   string `json:"reason"`
}

// runtimeStateFromCR maps the operator's readiness fields to online,
// starting, offline or error. The operator reports "ScaledToZero" as
// ready with no replicas, so offline is checked before online. Reasons are
// reduced to short codes: raw readiness messages name namespaces and
// secrets, which squad members should not see (same rule as S-375).
func runtimeStateFromCR(st crRuntimeStatus) domain.AgentRuntime {
	switch {
	case st.Phase == "Orphaned":
		return domain.AgentRuntime{State: domain.AgentRuntimeError, Reason: "orphaned"}
	case st.Reason == "ScaledToZero" || (st.Ready && st.Replicas == 0):
		return domain.AgentRuntime{State: domain.AgentRuntimeOffline}
	case st.Ready:
		return domain.AgentRuntime{State: domain.AgentRuntimeOnline}
	case st.Phase == "" && st.Reason == "":
		// The operator has not reconciled this agent yet.
		return domain.AgentRuntime{State: domain.AgentRuntimeStarting}
	case st.Reason == "PodNotReady" || st.Reason == "ReadinessCheckFailed":
		return domain.AgentRuntime{State: domain.AgentRuntimeStarting}
	case strings.HasPrefix(st.Reason, "Workspace"):
		return domain.AgentRuntime{State: domain.AgentRuntimeError, Reason: "workspace"}
	case strings.HasPrefix(st.Reason, "Credential"), strings.HasPrefix(st.Reason, "VirtualKey"):
		return domain.AgentRuntime{State: domain.AgentRuntimeError, Reason: "credential"}
	default:
		return domain.AgentRuntime{State: domain.AgentRuntimeStarting, Reason: "unknown"}
	}
}

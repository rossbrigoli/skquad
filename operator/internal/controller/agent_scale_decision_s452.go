package controller

import (
	"strings"
	"time"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

// agentWakeRequestedAtAnnotation mirrors the control-plane CR writer's
// wakeRequestedAtAnnotation (control-plane/internal/kube/cr_writer.go):
// stamped on an activated Agent CR with the outbox event's insert time.
// Keep both constants in sync.
const agentWakeRequestedAtAnnotation = "skquad.io/wake-requested-at"

// scaleDecisionFields (S-452) renders one structured log line per actual
// replica-count transition so every cold-wake scale-up is observable. The
// operator previously emitted ZERO scale-decision lines at any log level.
//
// Fields carried:
//   - trigger:  why the desired count moved (wake-desiredActive,
//     workspace-lease, idle-timeout, inactive)
//   - outcome:  scale-up | scale-down
//   - pending_work_age_ms / insert_to_decision_ms: age of the pending work
//     at the decision, derived from the wake-requested-at annotation (equal
//     by construction: the annotation IS the insert time of the wake that
//     caused this decision). Omitted when the annotation is absent or
//     unparseable — never an error.
//
// Returns nil when there is no transition (from < 0 guards a mutate that
// never ran; from == to is steady state and stays silent by design).
func scaleDecisionFields(agent *skquadv1.Agent, workloadNamespace string, from, to int32, now time.Time) []any {
	if from < 0 || from == to {
		return nil
	}
	outcome := "scale-up"
	trigger := "wake-desiredActive"
	switch {
	case to == 0:
		outcome = "scale-down"
		trigger = "inactive"
		timeout := idleTimeout(agent)
		if timeout > 0 && !agent.Status.IdleSince.IsZero() && now.Sub(agent.Status.IdleSince.Time) >= timeout {
			trigger = "idle-timeout"
		}
	case agent.Spec.DesiredActive:
		trigger = "wake-desiredActive"
	case workspaceLeaseActive(agent, now):
		trigger = "workspace-lease"
	}
	fields := []any{
		"agent", agent.Namespace + "/" + agent.Name,
		"workload_namespace", workloadNamespace,
		"outcome", outcome,
		"trigger", trigger,
		"replicas_from", from,
		"replicas_to", to,
	}
	if raw := strings.TrimSpace(agent.Annotations[agentWakeRequestedAtAnnotation]); raw != "" {
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil && !ts.IsZero() {
			age := now.Sub(ts)
			fields = append(fields,
				"wake_requested_at", raw,
				"pending_work_age_ms", age.Milliseconds(),
				"insert_to_decision_ms", age.Milliseconds(),
			)
		}
	}
	return fields
}

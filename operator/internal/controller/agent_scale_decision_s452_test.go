package controller

// S-452: scale-decision log fields. Pure-function coverage for the four
// spec'd observations: trigger source, pending-work age at decision,
// decision outcome, and insert->decision latency.

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

func s452Agent(annotations map[string]string, desiredActive bool, idleSince time.Time, idleTimeoutSpec string) *skquadv1.Agent {
	a := &skquadv1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-s452", Namespace: "skquad-system", Annotations: annotations},
		Spec:       skquadv1.AgentSpec{DesiredActive: desiredActive, IdleTimeout: idleTimeoutSpec},
	}
	if !idleSince.IsZero() {
		a.Status.IdleSince = metav1.NewTime(idleSince)
	}
	return a
}

func fieldMap(fields []any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(fields); i += 2 {
		m[fields[i].(string)] = fields[i+1]
	}
	return m
}

func TestScaleDecisionFieldsSteadyStateSilent(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 46, 0, 0, time.UTC)
	agent := s452Agent(nil, true, time.Time{}, "900s")
	if got := scaleDecisionFields(agent, "squad-ns", 1, 1, now); got != nil {
		t.Fatalf("steady state must produce no line, got %v", got)
	}
	if got := scaleDecisionFields(agent, "squad-ns", 0, 0, now); got != nil {
		t.Fatalf("zero steady state must produce no line, got %v", got)
	}
	if got := scaleDecisionFields(agent, "squad-ns", -1, 1, now); got != nil {
		t.Fatalf("unset pre-state must produce no line, got %v", got)
	}
}

func TestScaleDecisionFieldsWakeUpCarriesAllSpecFields(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 45, 47, 0, time.UTC)
	wake := now.Add(-3600 * time.Millisecond)
	agent := s452Agent(map[string]string{
		agentWakeRequestedAtAnnotation: wake.Format(time.RFC3339Nano),
	}, true, time.Time{}, "900s")

	got := fieldMap(scaleDecisionFields(agent, "squad-ns", 0, 1, now))
	if got["outcome"] != "scale-up" {
		t.Fatalf("outcome = %v, want scale-up", got["outcome"])
	}
	if got["trigger"] != "wake-desiredActive" {
		t.Fatalf("trigger = %v, want wake-desiredActive", got["trigger"])
	}
	if got["replicas_from"] != int32(0) || got["replicas_to"] != int32(1) {
		t.Fatalf("replicas = %v->%v, want 0->1", got["replicas_from"], got["replicas_to"])
	}
	if got["insert_to_decision_ms"] != int64(3600) {
		t.Fatalf("insert_to_decision_ms = %v, want 3600", got["insert_to_decision_ms"])
	}
	if got["pending_work_age_ms"] != int64(3600) {
		t.Fatalf("pending_work_age_ms = %v, want 3600", got["pending_work_age_ms"])
	}
	if got["wake_requested_at"] != wake.Format(time.RFC3339Nano) {
		t.Fatalf("wake_requested_at = %v", got["wake_requested_at"])
	}
	if got["workload_namespace"] != "squad-ns" {
		t.Fatalf("workload_namespace = %v", got["workload_namespace"])
	}
}

func TestScaleDecisionFieldsWakeUpWithoutUsableAnnotation(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 45, 47, 0, time.UTC)
	for name, annotations := range map[string]map[string]string{
		"absent":  nil,
		"garbage": {agentWakeRequestedAtAnnotation: "not-a-timestamp"},
		"blank":   {agentWakeRequestedAtAnnotation: "   "},
	} {
		annotations := annotations
		t.Run(name, func(t *testing.T) {
			agent := s452Agent(annotations, true, time.Time{}, "900s")
			got := fieldMap(scaleDecisionFields(agent, "squad-ns", 0, 1, now))
			if got["outcome"] != "scale-up" {
				t.Fatalf("decision line must still be emitted, got %v", got)
			}
			if _, present := got["insert_to_decision_ms"]; present {
				t.Fatalf("insert_to_decision_ms must be omitted when annotation unusable")
			}
			if _, present := got["wake_requested_at"]; present {
				t.Fatalf("wake_requested_at must be omitted when annotation unusable")
			}
		})
	}
}

func TestScaleDecisionFieldsScaleDownTriggers(t *testing.T) {
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)

	idle := s452Agent(nil, false, now.Add(-time.Hour), "900s")
	got := fieldMap(scaleDecisionFields(idle, "squad-ns", 1, 0, now))
	if got["outcome"] != "scale-down" || got["trigger"] != "idle-timeout" {
		t.Fatalf("idle scale-down = %v/%v, want scale-down/idle-timeout", got["outcome"], got["trigger"])
	}

	inactive := s452Agent(nil, false, now.Add(-time.Minute), "900s")
	got = fieldMap(scaleDecisionFields(inactive, "squad-ns", 1, 0, now))
	if got["outcome"] != "scale-down" || got["trigger"] != "inactive" {
		t.Fatalf("pre-timeout scale-down = %v/%v, want scale-down/inactive", got["outcome"], got["trigger"])
	}
}

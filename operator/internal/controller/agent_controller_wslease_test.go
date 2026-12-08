// WS-LEASE tests: a fresh skquad.io/workspace-lease-until annotation on
// the Agent CR keeps the pod at 1 replica (a human is browsing the
// workspace) even when the agent is not busy, resets the idle timer, and
// schedules a re-evaluation tick at lease expiry.

package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1 "k8s.io/api/apps/v1"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

func wsLeaseAgent(t *testing.T, lease string) *skquadv1.Agent {
	t.Helper()
	agent := &skquadv1.Agent{}
	agent.Name = "agent-leasey"
	agent.Spec.DesiredActive = false
	agent.Spec.IdleTimeout = "10m"
	if lease != "" {
		agent.Annotations = map[string]string{workspaceLeaseAnnotation: lease}
	}
	return agent
}

func TestWorkspaceLeaseKeepsReplicas(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	idleSince := metav1.NewTime(now.Add(-time.Hour)) // long past idle timeout

	tests := []struct {
		name  string
		lease string
		want  int32
	}{
		{"no lease, idle past timeout", "", 0},
		{"fresh lease overrides idle timeout", now.Add(5 * time.Minute).Format(time.RFC3339), 1},
		{"expired lease does not", now.Add(-time.Minute).Format(time.RFC3339), 0},
		{"garbage lease ignored", "not-a-time", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			agent := wsLeaseAgent(t, tc.lease)
			agent.Status.IdleSince = idleSince
			one := int32(1)
			dep := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &one}}
			if got := desiredReplicas(agent, dep, func() time.Time { return now }); got != tc.want {
				t.Fatalf("desiredReplicas = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestWorkspaceLeaseResetsIdleSince(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	agent := wsLeaseAgent(t, now.Add(5*time.Minute).Format(time.RFC3339))
	agent.Status.IdleSince = metav1.NewTime(now.Add(-time.Hour))
	updateIdleSince(agent, func() time.Time { return now })
	if !agent.Status.IdleSince.IsZero() {
		t.Fatalf("lease-active must clear IdleSince, got %v", agent.Status.IdleSince)
	}
}

func TestWorkspaceLeaseRequeuesAtExpiry(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	agent := wsLeaseAgent(t, now.Add(3*time.Minute).Format(time.RFC3339))
	// IdleSince zero (lease was active) — the plain idle path would not
	// requeue at all; the lease must schedule the expiry tick.
	res := idleRequeue(agent, 1, func() time.Time { return now })
	if res.RequeueAfter != 3*time.Minute {
		t.Fatalf("idleRequeue = %v, want 3m", res.RequeueAfter)
	}
	// Expired lease with zero IdleSince: no requeue (idle timer restarts
	// via updateIdleSince on the next reconcile).
	expired := wsLeaseAgent(t, now.Add(-time.Minute).Format(time.RFC3339))
	if res := idleRequeue(expired, 1, func() time.Time { return now }); res.RequeueAfter != 0 {
		t.Fatalf("expired lease requeue = %v, want none", res.RequeueAfter)
	}
}

package controller

// Orphaned per-agent browser objects (S-375). An Agent force-deleted past
// its finalizer, or a CR restore, can leave a browser Deployment, Service
// and token Secret behind in the browser namespace. The sweep removes any
// set whose agent id matches no Agent CR, and any set of a live agent whose
// name is not the current prefix + agent id (left by a prefix change).
//
// Guards: only the configured browser namespace; only objects labelled
// skquad.io/browser-mode=per-agent and managed by the operator; never the
// shared browser-service (it carries neither label). Secrets cannot be
// listed (ADR-0009), so their names come from the Deployments and Services.

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

// OrphanBrowserGC sweeps per-agent browser objects without an Agent.
type OrphanBrowserGC struct {
	client.Client
	Namespace string
	// NamePrefix is the current prefix. An object of a live agent under
	// another name (left by a prefix change) is an orphan too.
	NamePrefix string
}

// Sweep runs one pass and returns how many sets it removed.
func (g *OrphanBrowserGC) Sweep(ctx context.Context) (int, error) {
	if g.Namespace == "" {
		return 0, nil
	}
	var agents skquadv1.AgentList
	if err := g.List(ctx, &agents); err != nil {
		return 0, fmt.Errorf("list agents: %w", err)
	}
	live := agentIDSet(&agents)
	selector := client.MatchingLabels{LabelBrowserMode: browserModePerAgent, labelManagedBy: managedBy}

	orphans := map[string]struct{}{}
	var deps appsv1.DeploymentList
	if err := g.List(ctx, &deps, client.InNamespace(g.Namespace), selector); err != nil {
		return 0, fmt.Errorf("list browser deployments: %w", err)
	}
	for i := range deps.Items {
		g.collectOrphan(orphans, live, &deps.Items[i].ObjectMeta)
	}
	var svcs corev1.ServiceList
	if err := g.List(ctx, &svcs, client.InNamespace(g.Namespace), selector); err != nil {
		return 0, fmt.Errorf("list browser services: %w", err)
	}
	for i := range svcs.Items {
		g.collectOrphan(orphans, live, &svcs.Items[i].ObjectMeta)
	}
	for name := range orphans {
		if err := deleteBrowserObjects(ctx, g.Client, g.Namespace, name); err != nil {
			return 0, err
		}
	}
	return len(orphans), nil
}

// agentIDSet is the set of agent ids that still have an Agent CR.
func agentIDSet(agents *skquadv1.AgentList) map[string]struct{} {
	live := make(map[string]struct{}, len(agents.Items))
	for i := range agents.Items {
		if id := agents.Items[i].Spec.AgentID; id != "" {
			live[id] = struct{}{}
		}
	}
	return live
}

// collectOrphan adds the browser object's name to orphans when its agent
// is gone.
func (g *OrphanBrowserGC) collectOrphan(orphans, live map[string]struct{}, meta *metav1.ObjectMeta) {
	if g.orphaned(live, meta.Name, meta.Labels[LabelBrowserAgentID]) {
		orphans[meta.Name] = struct{}{}
	}
}

func (g *OrphanBrowserGC) orphaned(live map[string]struct{}, name, agentID string) bool {
	if _, ok := live[agentID]; !ok {
		return true
	}
	return name != browserObjectName(BrowserConfig{NamePrefix: g.NamePrefix}, agentID)
}

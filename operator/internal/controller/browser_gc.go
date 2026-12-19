package controller

// Orphaned per-agent browser objects (S-375). An Agent force-deleted past
// its finalizer, or a CR restore, can leave a browser Deployment, Service
// and token Secret behind. The sweep removes any set whose agent id matches
// no Agent CR, any set of a live agent whose name is not the current
// prefix + agent id (left by a prefix change), and any set of a live agent
// outside the namespace the mode puts it in (ADR-0030 D7: left by a
// browser/squad namespace switch).
//
// Guards: only the browser namespace and squad namespaces; only objects
// labelled skquad.io/browser-mode=per-agent and managed by the operator;
// never the shared browser-service (it carries neither label). Secrets
// cannot be listed (ADR-0009), so their names come from the Deployments
// and Services. Services are listed per namespace: in a squad namespace
// the operator may list them only where the squad binding grants it, and
// a namespace it may not list is skipped.

import (
	"context"
	"fmt"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
)

// OrphanBrowserGC sweeps per-agent browser objects without an Agent.
type OrphanBrowserGC struct {
	client.Client
	Namespace string
	// NamePrefix is the current prefix. An object of a live agent under
	// another name (left by a prefix change) is an orphan too.
	NamePrefix string
	// InSquadNamespace: browser sets belong in each agent's squad
	// namespace, not in Namespace (ADR-0030).
	InSquadNamespace bool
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
	var squads skquadv1.SquadList
	if err := g.List(ctx, &squads); err != nil {
		return 0, fmt.Errorf("list squads: %w", err)
	}
	expected, scope := g.expectedNamespaces(&agents, &squads)
	selector := client.MatchingLabels{LabelBrowserMode: browserModePerAgent, labelManagedBy: managedBy}

	orphans := map[types.NamespacedName]struct{}{}
	// Deployments are listed cluster-wide (the operator holds list on
	// them) and kept only in scope.
	var deps appsv1.DeploymentList
	if err := g.List(ctx, &deps, selector); err != nil {
		return 0, fmt.Errorf("list browser deployments: %w", err)
	}
	listServicesIn := map[string]bool{g.Namespace: true}
	for i := range deps.Items {
		meta := &deps.Items[i].ObjectMeta
		if !scope[meta.Namespace] {
			continue
		}
		listServicesIn[meta.Namespace] = true
		g.collectOrphan(orphans, expected, meta)
	}
	if g.InSquadNamespace {
		for ns := range scope {
			listServicesIn[ns] = true
		}
	}
	for _, ns := range sortedKeys(listServicesIn) {
		var svcs corev1.ServiceList
		err := g.List(ctx, &svcs, client.InNamespace(ns), selector)
		if err != nil && apierrors.IsForbidden(err) && ns != g.Namespace {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("list browser services in %s: %w", ns, err)
		}
		for i := range svcs.Items {
			g.collectOrphan(orphans, expected, &svcs.Items[i].ObjectMeta)
		}
	}
	for key := range orphans {
		if err := deleteBrowserObjects(ctx, g.Client, key.Namespace, key.Name); err != nil {
			return 0, err
		}
	}
	return len(orphans), nil
}

// expectedNamespaces maps each live agent id to the namespace its browser
// set belongs in, and returns the namespaces the sweep may touch: the
// browser namespace and every squad namespace.
func (g *OrphanBrowserGC) expectedNamespaces(agents *skquadv1.AgentList, squads *skquadv1.SquadList) (map[string]string, map[string]bool) {
	scope := map[string]bool{g.Namespace: true}
	squadNS := map[string]string{} // CR namespace + "/" + squadId -> namespace
	for i := range squads.Items {
		sq := &squads.Items[i]
		ns := SquadNamespace(sq)
		scope[ns] = true
		squadNS[sq.Namespace+"/"+sq.Spec.SquadID] = ns
	}
	expected := make(map[string]string, len(agents.Items))
	for i := range agents.Items {
		a := &agents.Items[i]
		if a.Spec.AgentID == "" {
			continue
		}
		if !g.InSquadNamespace {
			expected[a.Spec.AgentID] = g.Namespace
			continue
		}
		ns, ok := squadNS[a.Namespace+"/"+a.Spec.SquadID]
		if !ok && a.Spec.SquadID != "" {
			// The operator's fallback for agents without a Squad resource.
			ns = "squad-" + a.Spec.SquadID
		}
		if ns != "" {
			scope[ns] = true
		}
		expected[a.Spec.AgentID] = ns
	}
	return expected, scope
}

// collectOrphan adds the browser object to orphans when its agent is gone,
// its name is stale, or it is outside its agent's namespace.
func (g *OrphanBrowserGC) collectOrphan(orphans map[types.NamespacedName]struct{}, expected map[string]string, meta *metav1.ObjectMeta) {
	if g.orphaned(expected, meta.Namespace, meta.Name, meta.Labels[LabelBrowserAgentID]) {
		orphans[types.NamespacedName{Namespace: meta.Namespace, Name: meta.Name}] = struct{}{}
	}
}

func (g *OrphanBrowserGC) orphaned(expected map[string]string, namespace, name, agentID string) bool {
	want, ok := expected[agentID]
	if !ok {
		return true
	}
	return namespace != want || name != browserObjectName(BrowserConfig{NamePrefix: g.NamePrefix}, agentID)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

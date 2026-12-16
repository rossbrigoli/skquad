package controller

// Orphaned Agent CRs (S-377). An Agent CR can outlive its squad: no Squad
// resource has its squadId any more and the squad namespace is gone. Every
// create in that namespace then fails, so before this the controller logged
// a reconcile error forever and left a stale Ready status on the CR.
//
// Now the controller reports phase Orphaned, Ready=False and an Orphaned
// condition, then looks again on a long interval. It creates nothing in the
// squad namespace and deletes nothing: removing the CR is left to a person.
// A Squad resource that (re)appears with the agent's squadId wakes the
// agent at once.

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

const (
	// orphanRequeue is how long an orphaned agent waits before the next
	// look. Long on purpose: nothing changes until a person acts, and a
	// returning Squad resource wakes the agent through the Squad watch.
	orphanRequeue = 10 * time.Minute
	// conditionOrphaned is the condition type set True on an orphaned
	// agent and removed once its squad is found again.
	conditionOrphaned = "Orphaned"
	// reasonSquadNotFound is the status and condition reason of an
	// orphaned agent.
	reasonSquadNotFound = "SquadNotFound"
)

// squadNamespaceGone reports whether the squad namespace is missing or
// being deleted. It reads past the cache when it can, so a lagging cache
// never makes a live agent look orphaned. detail says which case it was.
func (r *AgentReconciler) squadNamespaceGone(ctx context.Context, namespace string) (bool, string, error) {
	var reader client.Reader = r.Client
	if r.APIReader != nil {
		reader = r.APIReader
	}
	var ns corev1.Namespace
	if err := reader.Get(ctx, client.ObjectKey{Name: namespace}, &ns); err != nil {
		if apierrors.IsNotFound(err) {
			return true, "does not exist", nil
		}
		return false, "", err
	}
	if !ns.DeletionTimestamp.IsZero() {
		return true, "is being deleted", nil
	}
	return false, "", nil
}

// markAgentOrphaned writes the Orphaned status and schedules the next look.
// It never reports Ready and never creates or deletes anything.
func (r *AgentReconciler) markAgentOrphaned(ctx context.Context, agent *skquadv1.Agent, namespace, detail string, browser browserResult) (ctrl.Result, error) {
	wasOrphaned := agent.Status.Phase == skquadv1.AgentPhaseOrphaned
	message := fmt.Sprintf("no Squad resource has squadId %s and namespace %s %s; the operator creates and deletes nothing for this agent. Delete the Agent if its squad is gone for good",
		agent.Spec.SquadID, namespace, detail)

	agent.Status.Ready = false
	agent.Status.Phase = skquadv1.AgentPhaseOrphaned
	agent.Status.Reason = reasonSquadNotFound
	agent.Status.Replicas = 0
	agent.Status.UpdatedAt = metav1.Now()
	setCondition(&agent.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		Reason:             reasonSquadNotFound,
		Message:            message,
		ObservedGeneration: agent.Generation,
	})
	setCondition(&agent.Status.Conditions, metav1.Condition{
		Type:               conditionOrphaned,
		Status:             metav1.ConditionTrue,
		Reason:             reasonSquadNotFound,
		Message:            message,
		ObservedGeneration: agent.Generation,
	})
	applyBrowserStatus(agent, browser)

	if err := r.Status().Update(ctx, agent); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: readinessRequeue}, nil
		}
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	}
	if !wasOrphaned {
		// Once per transition, not on every look.
		ctrl.LoggerFrom(ctx).Info("agent is orphaned: its squad is gone", "agent", agent.Name, "squadId", agent.Spec.SquadID, "namespace", namespace)
		r.eventf(agent, corev1.EventTypeWarning, reasonSquadNotFound, "%s", message)
	}
	next := orphanRequeue
	if browser.status != nil {
		// Keep a browser status fresh, as on the normal path.
		next = minRequeue(next, browser.requeue)
	}
	return ctrl.Result{RequeueAfter: next}, nil
}

// mapSquadToOrphanedAgents wakes the orphaned agents of a Squad resource
// that appears (or changes), so they recover without waiting for
// orphanRequeue. Agents that are not orphaned are left alone.
// mapSquadToAgents enqueues the squad's orphaned agents, or all of them
// while agent egress is on (ADR-0029 D5).
func (r *AgentReconciler) mapSquadToAgents(ctx context.Context, obj client.Object) []reconcile.Request {
	if !r.Egress.Enabled() {
		return r.mapSquadToOrphanedAgents(ctx, obj)
	}
	squad, ok := obj.(*skquadv1.Squad)
	if !ok || squad.Spec.SquadID == "" {
		return nil
	}
	var agents skquadv1.AgentList
	if err := r.List(ctx, &agents, client.InNamespace(squad.Namespace)); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range agents.Items {
		if agents.Items[i].Spec.SquadID == squad.Spec.SquadID {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&agents.Items[i])})
		}
	}
	return requests
}

func (r *AgentReconciler) mapSquadToOrphanedAgents(ctx context.Context, obj client.Object) []reconcile.Request {
	squad, ok := obj.(*skquadv1.Squad)
	if !ok || squad.Spec.SquadID == "" {
		return nil
	}
	var agents skquadv1.AgentList
	if err := r.List(ctx, &agents, client.InNamespace(squad.Namespace)); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range agents.Items {
		a := &agents.Items[i]
		if a.Spec.SquadID == squad.Spec.SquadID && a.Status.Phase == skquadv1.AgentPhaseOrphaned {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
		}
	}
	return requests
}

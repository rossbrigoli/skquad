package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

const (
	orphanSquadID = "37737737-0000-0000-0000-000000000001"
	orphanAgentID = "37737737-0000-0000-0000-0000000000a1"
)

func testSquadNamespace(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

// orphanTestAgent is an agent whose CR still says Ready from before its
// squad was deleted: the stale state the S-377 drill tripped over.
func orphanTestAgent(name string) *skquadv1.Agent {
	return &skquadv1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Finalizers: []string{agentFinalizer}},
		Spec: skquadv1.AgentSpec{
			AgentID:          orphanAgentID,
			SquadID:          orphanSquadID,
			CredentialSecret: "agent-cred",
			Storage:          &skquadv1.AgentStorage{Enabled: true},
		},
		Status: skquadv1.AgentStatus{
			Ready:  true,
			Phase:  skquadv1.AgentPhaseReady,
			Reason: "ScaledToZero",
			Conditions: []metav1.Condition{{
				Type: "Ready", Status: metav1.ConditionTrue, Reason: "ScaledToZero", Message: "stale",
			}},
		},
	}
}

func newOrphanTestEnv(t *testing.T, objects ...client.Object) (client.Client, *AgentReconciler, *record.FakeRecorder) {
	t.Helper()
	k8sClient := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(objects...).
		WithStatusSubresource(&skquadv1.Agent{}, &skquadv1.Squad{}).
		Build()
	recorder := record.NewFakeRecorder(10)
	return k8sClient, &AgentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}, recorder
}

func reconcileAgentByName(t *testing.T, r *AgentReconciler, name string) (ctrl.Result, error) {
	t.Helper()
	return r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: testNamespace}})
}

func getAgent(t *testing.T, c client.Client, name string) skquadv1.Agent {
	t.Helper()
	var agent skquadv1.Agent
	if err := c.Get(context.Background(), client.ObjectKey{Name: name, Namespace: testNamespace}, &agent); err != nil {
		t.Fatal(err)
	}
	return agent
}

func assertOrphaned(t *testing.T, agent skquadv1.Agent, wantDetail string) {
	t.Helper()
	if agent.Status.Phase != skquadv1.AgentPhaseOrphaned || agent.Status.Ready || agent.Status.Reason != reasonSquadNotFound {
		t.Fatalf("status = phase %q ready %v reason %q, want Orphaned/false/%s", agent.Status.Phase, agent.Status.Ready, agent.Status.Reason, reasonSquadNotFound)
	}
	ready := findCondition(agent.Status.Conditions, "Ready")
	if ready == nil || ready.Status != metav1.ConditionFalse || ready.Reason != reasonSquadNotFound {
		t.Fatalf("Ready condition = %+v, want False/%s", ready, reasonSquadNotFound)
	}
	orphaned := findCondition(agent.Status.Conditions, conditionOrphaned)
	if orphaned == nil || orphaned.Status != metav1.ConditionTrue || orphaned.Reason != reasonSquadNotFound {
		t.Fatalf("Orphaned condition = %+v, want True/%s", orphaned, reasonSquadNotFound)
	}
	if !strings.Contains(orphaned.Message, wantDetail) || !strings.Contains(orphaned.Message, orphanSquadID) {
		t.Fatalf("Orphaned message = %q, want squadId and %q", orphaned.Message, wantDetail)
	}
}

// assertNothingCreated checks the orphan path wrote nothing into the squad
// namespace. The fake client does not enforce namespace existence, so a
// create here would succeed and show up.
func assertNothingCreated(t *testing.T, c client.Client) {
	t.Helper()
	var deps appsv1.DeploymentList
	if err := c.List(context.Background(), &deps); err != nil {
		t.Fatal(err)
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := c.List(context.Background(), &pvcs); err != nil {
		t.Fatal(err)
	}
	if len(deps.Items) != 0 || len(pvcs.Items) != 0 {
		t.Fatalf("orphan reconcile created %d Deployments and %d PVCs, want none", len(deps.Items), len(pvcs.Items))
	}
}

func TestAgentOrphanedWhenSquadAndNamespaceGone(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-orphan")
	c, r, recorder := newOrphanTestEnv(t, agent)

	for pass := 1; pass <= 2; pass++ {
		result, err := reconcileAgentByName(t, r, agent.Name)
		if err != nil {
			t.Fatalf("pass %d: reconcile error %v, want none (no error loop)", pass, err)
		}
		if result.RequeueAfter != orphanRequeue || result.Requeue {
			t.Fatalf("pass %d: result = %+v, want RequeueAfter %v", pass, result, orphanRequeue)
		}
		assertOrphaned(t, getAgent(t, c, agent.Name), "does not exist")
		assertNothingCreated(t, c)
	}
	if orphanRequeue < 5*time.Minute {
		t.Fatalf("orphanRequeue = %v, want a long interval", orphanRequeue)
	}
	// One warning event for the transition, not one per look.
	if got := len(recorder.Events); got != 1 {
		t.Fatalf("events = %d, want 1", got)
	}
	if ev := <-recorder.Events; !strings.Contains(ev, "Warning "+reasonSquadNotFound) {
		t.Fatalf("event = %q, want a %s warning", ev, reasonSquadNotFound)
	}
	// The CR and its finalizer stay: deleting it is a person's call.
	if got := getAgent(t, c, agent.Name); got.DeletionTimestamp != nil || len(got.Finalizers) != 1 {
		t.Fatalf("agent deletion %v finalizers %v, want untouched", got.DeletionTimestamp, got.Finalizers)
	}
}

func TestAgentOrphanedWhenSquadGoneAndNamespaceTerminating(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-orphan-terminating")
	ns := testSquadNamespace(squadPrefix + orphanSquadID)
	now := metav1.Now()
	ns.DeletionTimestamp = &now
	ns.Finalizers = []string{"kubernetes"}
	c, r, _ := newOrphanTestEnv(t, agent, ns)

	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	assertOrphaned(t, getAgent(t, c, agent.Name), "is being deleted")
	assertNothingCreated(t, c)
}

// A Squad resource whose namespace is not there yet (the squad controller
// has not caught up) is a new squad, not an orphan.
func TestAgentNotOrphanedWhileSquadExists(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-new-squad")
	squad := &skquadv1.Squad{
		ObjectMeta: metav1.ObjectMeta{Name: "squad-new", Namespace: testNamespace},
		Spec:       skquadv1.SquadSpec{SquadID: orphanSquadID},
	}
	c, r, _ := newOrphanTestEnv(t, agent, squad)

	result, err := reconcileAgentByName(t, r, agent.Name)
	if err != nil {
		t.Fatal(err)
	}
	got := getAgent(t, c, agent.Name)
	if got.Status.Phase == skquadv1.AgentPhaseOrphaned || findCondition(got.Status.Conditions, conditionOrphaned) != nil {
		t.Fatalf("status = %+v, want not orphaned while the Squad resource exists", got.Status)
	}
	if result.RequeueAfter == orphanRequeue {
		t.Fatalf("result = %+v, want the normal requeue", result)
	}
}

// The squad-<squadId> fallback with a live namespace (agents older than
// Squad resources) keeps its old behaviour.
func TestAgentNotOrphanedWhenFallbackNamespaceExists(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-legacy")
	agent.Spec.Storage = nil
	c, r, _ := newOrphanTestEnv(t, agent, testSquadNamespace(squadPrefix+orphanSquadID))

	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	if got := getAgent(t, c, agent.Name); got.Status.Phase == skquadv1.AgentPhaseOrphaned {
		t.Fatalf("phase = %q, want not orphaned", got.Status.Phase)
	}
	var dep appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey{Name: agent.Name, Namespace: squadPrefix + orphanSquadID}, &dep); err != nil {
		t.Fatalf("deployment not created in the fallback namespace: %v", err)
	}
}

func TestAgentOrphanRecoversWhenSquadReturns(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-recover")
	other := orphanTestAgent("agent-other-squad")
	other.Spec.SquadID = "37737737-0000-0000-0000-000000000002"
	c, r, _ := newOrphanTestEnv(t, agent, other)

	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcileAgentByName(t, r, other.Name); err != nil {
		t.Fatal(err)
	}
	healthy := orphanTestAgent("agent-healthy")
	if err := c.Create(context.Background(), healthy); err != nil {
		t.Fatal(err)
	}
	healthy.Status = skquadv1.AgentStatus{Phase: skquadv1.AgentPhaseReady}
	if err := c.Status().Update(context.Background(), healthy); err != nil {
		t.Fatal(err)
	}

	squad := &skquadv1.Squad{
		ObjectMeta: metav1.ObjectMeta{Name: "squad-back", Namespace: testNamespace},
		Spec:       skquadv1.SquadSpec{SquadID: orphanSquadID},
	}
	if err := c.Create(context.Background(), squad); err != nil {
		t.Fatal(err)
	}
	// The Squad watch wakes only this squad's orphaned agents.
	requests := r.mapSquadToOrphanedAgents(context.Background(), squad)
	if len(requests) != 1 || requests[0].Name != agent.Name {
		t.Fatalf("requests = %v, want only %s", requests, agent.Name)
	}

	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	got := getAgent(t, c, agent.Name)
	if got.Status.Phase == skquadv1.AgentPhaseOrphaned || findCondition(got.Status.Conditions, conditionOrphaned) != nil {
		t.Fatalf("status = %+v, want orphan state cleared once the squad is back", got.Status)
	}
}

// A person deletes an orphan: the finalizer still comes off, nothing errors.
func TestOrphanedAgentDeletionStillCompletes(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-orphan-delete")
	c, r, _ := newOrphanTestEnv(t, agent)
	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	var gone skquadv1.Agent
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(agent), &gone); !apierrors.IsNotFound(err) {
		t.Fatalf("get after delete = %v, want not found", err)
	}
}

type namespaceReader struct {
	client.Reader
	err error
	ns  *corev1.Namespace
}

func (n namespaceReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if n.err != nil {
		return n.err
	}
	if out, ok := obj.(*corev1.Namespace); ok && n.ns != nil && key.Name == n.ns.Name {
		n.ns.DeepCopyInto(out)
		return nil
	}
	return n.Reader.Get(ctx, key, obj, opts...)
}

// The namespace check reads past the cache: a namespace the cache has not
// seen yet must not make the agent look orphaned.
func TestOrphanCheckUsesUncachedReader(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-uncached")
	agent.Spec.Storage = nil
	c, r, _ := newOrphanTestEnv(t, agent)
	r.APIReader = namespaceReader{Reader: c, ns: testSquadNamespace(squadPrefix + orphanSquadID)}

	if _, err := reconcileAgentByName(t, r, agent.Name); err != nil {
		t.Fatal(err)
	}
	if got := getAgent(t, c, agent.Name); got.Status.Phase == skquadv1.AgentPhaseOrphaned {
		t.Fatal("agent marked orphaned although the uncached read found its namespace")
	}
}

// A failed namespace read is an error to retry, never an orphan verdict.
func TestOrphanCheckReadErrorIsNotOrphaned(t *testing.T) {
	t.Parallel()
	agent := orphanTestAgent("agent-read-error")
	c, r, _ := newOrphanTestEnv(t, agent)
	r.APIReader = namespaceReader{Reader: c, err: errors.New("apiserver unavailable")}

	if _, err := reconcileAgentByName(t, r, agent.Name); err == nil {
		t.Fatal("reconcile error = nil, want the read error")
	}
	if got := getAgent(t, c, agent.Name); got.Status.Phase == skquadv1.AgentPhaseOrphaned {
		t.Fatal("agent marked orphaned on a read error")
	}
}

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

const (
	brNS      = "skquad-browser"
	brAgentID = "0b3f5f3e-7a51-4c55-9a0e-2f7b1d6c9a10"
	brSquadID = "5a5a5a5a-1111-2222-3333-444444444444"
	brKey     = "0123456789abcdef0123456789abcdef"
)

func brConfig() BrowserConfig {
	return BrowserConfig{
		Namespace:    brNS,
		Enabled:      true,
		NamePrefix:   "browser-",
		ServiceImage: "skquad/browser-service:test",
		// S-376: the shared browser-proxy Service (canonical form).
		SharedProxyURL: "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888",
		PullPolicy:     corev1.PullIfNotPresent,
		Port:           8090,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
		},
		PriorityClassName: "skquad-browser-low",
		MaxPerSquad:       3,
		IdleCap:           15 * time.Minute,
		MaxLifetime:       4 * time.Hour,
		Key:               []byte(brKey),
	}
}

func brAgent(name, agentID string, active bool) *skquadv1.Agent {
	return &skquadv1.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  testNamespace,
			Labels:     map[string]string{LabelAgentID: agentID},
			Finalizers: []string{agentFinalizer},
		},
		Spec: skquadv1.AgentSpec{
			AgentID:       agentID,
			SquadID:       brSquadID,
			Role:          "worker",
			Image:         testAgentImageRef,
			IdleTimeout:   "600s",
			DesiredActive: active,
			Browser:       &skquadv1.AgentBrowserSpec{},
		},
	}
}

func brEnv(t *testing.T, cfg BrowserConfig, objects ...client.Object) (client.Client, *AgentReconciler) {
	t.Helper()
	scheme := testScheme(t)
	squad := &skquadv1.Squad{
		ObjectMeta: metav1.ObjectMeta{Name: "squad-br", Namespace: testNamespace},
		Spec:       skquadv1.SquadSpec{SquadID: brSquadID, Namespace: "squad-br-ns"},
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&skquadv1.Agent{}, &skquadv1.Squad{}, &appsv1.Deployment{}).
		WithObjects(append([]client.Object{squad}, objects...)...).
		Build()
	return c, &AgentReconciler{Client: c, Scheme: scheme, Browser: cfg}
}

func brGet(t *testing.T, c client.Client, name string, obj client.Object) error {
	t.Helper()
	return c.Get(context.Background(), client.ObjectKey{Namespace: brNS, Name: name}, obj)
}

func brStatus(t *testing.T, c client.Client, agent *skquadv1.Agent) skquadv1.Agent {
	t.Helper()
	return getAgentStatus(t, c, types.NamespacedName{Name: agent.Name, Namespace: agent.Namespace})
}

func findCondition(conds []metav1.Condition, typ string) *metav1.Condition {
	for i := range conds {
		if conds[i].Type == typ {
			return &conds[i]
		}
	}
	return nil
}

// The gateway derives the same token; keep this vector in both test suites.
func TestBrowserPodTokenVector(t *testing.T) {
	t.Parallel()
	if got := BrowserPodToken([]byte(brKey), brAgentID); got != "31e596040ee8ad308a3d88bf9bfa68d2f781a9ad13d492671ebdb9b3fdbb413e" {
		t.Fatalf("token = %s", got)
	}
	if got := browserKeyFingerprint([]byte(brKey)); got != "abcb262755c825f6" {
		t.Fatalf("fingerprint = %s", got)
	}
	if BrowserPodToken([]byte(brKey), "other") == BrowserPodToken([]byte(brKey), brAgentID) {
		t.Fatal("tokens must differ per agent")
	}
}

func TestBrowserConfigValidate(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*BrowserConfig){
		"namespace": func(c *BrowserConfig) { c.Namespace = "" },
		"image":     func(c *BrowserConfig) { c.ServiceImage = " " },
		"port":      func(c *BrowserConfig) { c.Port = 0 },
		"proxy URL": func(c *BrowserConfig) { c.SharedProxyURL = "" },
		"short key": func(c *BrowserConfig) { c.Key = []byte("short") },
		"empty key": func(c *BrowserConfig) { c.Key = nil },
	}
	if err := brConfig().Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	for name, mutate := range cases {
		cfg := brConfig()
		mutate(&cfg)
		if cfg.Validate() == nil {
			t.Errorf("%s: Validate() = nil, want an error", name)
		}
	}
}

// Every hardening field of the shared browser-service Deployment, and the
// per-agent specifics (docs/browser-per-agent.md §3.2).
func TestBrowserDeploymentSpecHardening(t *testing.T) {
	t.Parallel()
	r := &AgentReconciler{Browser: brConfig()}
	agent := brAgent("agent-h", brAgentID, true)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())

	if dep.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Fatalf("strategy = %q, want Recreate", dep.Spec.Strategy.Type)
	}
	if *dep.Spec.RevisionHistoryLimit != 1 || *dep.Spec.ProgressDeadlineSeconds != 120 || *dep.Spec.Replicas != 1 {
		t.Fatal("revisionHistoryLimit/progressDeadline/replicas wrong")
	}
	if dep.Labels[LabelAgentID] != brAgentID || dep.Labels[labelSquadID] != brSquadID {
		t.Fatalf("deployment labels = %v", dep.Labels)
	}
	pod := dep.Spec.Template
	if _, ok := pod.Labels[LabelAgentID]; ok {
		t.Fatal("browser pods must not carry skquad.io/agent-id")
	}
	if _, ok := pod.Labels["app.kubernetes.io/instance"]; ok {
		t.Fatal("operator objects must not carry app.kubernetes.io/instance")
	}
	want := map[string]string{labelComponent: browserComponent, LabelBrowserMode: browserModePerAgent, LabelBrowserAgentID: brAgentID, labelManagedBy: managedBy}
	for k, v := range want {
		if pod.Labels[k] != v || dep.Spec.Selector.MatchLabels[k] != v {
			t.Fatalf("pod label/selector %s = %q/%q, want %q", k, pod.Labels[k], dep.Spec.Selector.MatchLabels[k], v)
		}
	}
	ps := pod.Spec
	if ps.AutomountServiceAccountToken == nil || *ps.AutomountServiceAccountToken {
		t.Fatal("automountServiceAccountToken must be false")
	}
	if ps.SecurityContext == nil || !*ps.SecurityContext.RunAsNonRoot || *ps.SecurityContext.RunAsUser != 1000 ||
		*ps.SecurityContext.RunAsGroup != 1000 || ps.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("pod security context is not the hardened one")
	}
	if ps.PriorityClassName != "skquad-browser-low" {
		t.Fatalf("priorityClassName = %q", ps.PriorityClassName)
	}
	if len(ps.Containers) != 1 || ps.Containers[0].Name != "browser-service" {
		t.Fatal("the only container must be browser-service (no proxy sidecar since S-376; the drills key on the name)")
	}
	for _, c := range ps.Containers {
		sc := c.SecurityContext
		if sc == nil || *sc.AllowPrivilegeEscalation || !*sc.ReadOnlyRootFilesystem || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
			t.Fatalf("%s: container security context is not hardened", c.Name)
		}
		if c.ReadinessProbe == nil || c.LivenessProbe == nil {
			t.Fatalf("%s: probes missing", c.Name)
		}
	}
	svc := ps.Containers[0]
	if svc.ReadinessProbe.HTTPGet == nil || svc.ReadinessProbe.HTTPGet.Path != "/healthz" || svc.LivenessProbe.HTTPGet == nil {
		t.Fatal("browser-service probes must be HTTP /healthz (a frozen Node fails them)")
	}
	env := map[string]corev1.EnvVar{}
	for _, e := range svc.Env {
		env[e.Name] = e
	}
	for k, v := range map[string]string{"POOL_SIZE": "1", "BROWSER_POOL_WARM": "0", "BROWSER_AGENT_ID": brAgentID, "BROWSER_PROXY": "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888", "HOME": "/tmp", "PORT": "8090"} {
		if env[k].Value != v {
			t.Fatalf("env %s = %q, want %q", k, env[k].Value, v)
		}
	}
	tok := env["BROWSER_INTERNAL_TOKEN"].ValueFrom
	if tok == nil || tok.SecretKeyRef == nil || tok.SecretKeyRef.Name != "browser-"+brAgentID || tok.SecretKeyRef.Key != "token" {
		t.Fatal("BROWSER_INTERNAL_TOKEN must come from the pod's own Secret")
	}
	if svc.Resources.Limits.Memory().Cmp(resource.MustParse("1Gi")) != 0 {
		t.Fatal("resources not applied")
	}
	vols := map[string]corev1.Volume{}
	for _, v := range ps.Volumes {
		vols[v.Name] = v
	}
	if vols["tmp"].EmptyDir == nil || vols["shm"].EmptyDir == nil || vols["shm"].EmptyDir.Medium != corev1.StorageMediumMemory {
		t.Fatal("/tmp and memory-backed /dev/shm emptyDirs required")
	}
	ann := pod.Annotations
	if ann[annBrowserKeyFingerprint] != "abcb262755c825f6" || ann[annBrowserIncarnation] == "" {
		t.Fatalf("template annotations = %v", ann)
	}
	if strings.Contains(strings.Join(func() []string {
		out := []string{}
		for _, v := range ann {
			out = append(out, v)
		}
		return out
	}(), ","), BrowserPodToken([]byte(brKey), brAgentID)) {
		t.Fatal("the token must never appear in an annotation")
	}
}

func TestBrowserReplicas(t *testing.T) {
	t.Parallel()
	cfg := brConfig()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	idle := func(idleFor time.Duration, timeout string) *skquadv1.Agent {
		a := brAgent("a", brAgentID, false)
		a.Spec.IdleTimeout = timeout
		if idleFor >= 0 {
			since := metav1.NewTime(now.Add(-idleFor))
			a.Status.Browser = &skquadv1.AgentBrowserStatus{IdleSince: &since}
		}
		return a
	}
	cases := []struct {
		name    string
		agent   *skquadv1.Agent
		current int32
		want    int32
	}{
		{"active", brAgent("a", brAgentID, true), 0, 1},
		{"idle, already stopped", idle(time.Minute, "600s"), 0, 0},
		{"just went idle", idle(-1, "600s"), 1, 1},
		{"idle within the agent timeout", idle(5*time.Minute, "600s"), 1, 1},
		{"idle past the agent timeout", idle(11*time.Minute, "600s"), 1, 0},
		{"long agent timeout is capped", idle(16*time.Minute, "24h"), 1, 0},
		{"within the cap", idle(14*time.Minute, "24h"), 1, 1},
		{"zero timeout stops with the agent", idle(0, ""), 1, 0},
	}
	for _, tc := range cases {
		if got := browserReplicas(tc.agent, cfg, tc.current, now); got != tc.want {
			t.Errorf("%s: replicas = %d, want %d", tc.name, got, tc.want)
		}
	}
	// A workspace lease neither wakes nor keeps the browser.
	leased := idle(16*time.Minute, "24h")
	leased.Annotations = map[string]string{workspaceLeaseAnnotation: now.Add(time.Hour).Format(time.RFC3339)}
	if got := browserReplicas(leased, cfg, 1, now); got != 0 {
		t.Fatalf("leased idle agent: replicas = %d, want 0", got)
	}
}

func TestBrowserTemplateAnnotations(t *testing.T) {
	t.Parallel()
	cfg := brConfig()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	agent := brAgent("a", brAgentID, true)
	agent.Spec.Browser.Epoch = "2026-12-12T08:30:00Z"
	stamp := func(age time.Duration) map[string]string {
		return map[string]string{annBrowserIncarnation: now.Add(-age).Format(time.RFC3339), "other": "kept"}
	}

	got := browserTemplateAnnotations(agent, cfg, stamp(time.Hour), 1, 1, now)
	if got[annBrowserEpoch] != agent.Spec.Browser.Epoch || got["other"] != "kept" {
		t.Fatalf("annotations = %v", got)
	}
	if got[annBrowserIncarnation] != now.Add(-time.Hour).Format(time.RFC3339) {
		t.Fatal("a young running pod keeps its incarnation")
	}
	if got := browserTemplateAnnotations(agent, cfg, stamp(time.Hour), 1, 0, now); got[annBrowserIncarnation] != now.Format(time.RFC3339) {
		t.Fatal("starting from zero resets the lifetime clock")
	}
	if got := browserTemplateAnnotations(agent, cfg, stamp(5*time.Hour), 1, 1, now); got[annBrowserIncarnation] == now.Format(time.RFC3339) {
		t.Fatal("an active agent's pod is not replaced before twice the lifetime")
	}
	if got := browserTemplateAnnotations(agent, cfg, stamp(9*time.Hour), 1, 1, now); got[annBrowserIncarnation] != now.Format(time.RFC3339) {
		t.Fatal("past twice the lifetime the pod is replaced regardless")
	}
	idleAgent := brAgent("a", brAgentID, false)
	if got := browserTemplateAnnotations(idleAgent, cfg, stamp(5*time.Hour), 1, 1, now); got[annBrowserIncarnation] != now.Format(time.RFC3339) {
		t.Fatal("an idle agent's pod past the lifetime is replaced")
	}
	if _, ok := browserTemplateAnnotations(idleAgent, cfg, map[string]string{annBrowserEpoch: "old"}, 1, 1, now)[annBrowserEpoch]; ok {
		t.Fatal("no epoch in the spec removes the annotation")
	}
	other := cfg
	other.Key = []byte("ffffffffffffffffffffffffffffffff")
	if browserTemplateAnnotations(agent, other, nil, 1, 1, now)[annBrowserKeyFingerprint] == browserTemplateAnnotations(agent, cfg, nil, 1, 1, now)[annBrowserKeyFingerprint] {
		t.Fatal("a new key must change the fingerprint (rolls the pod)")
	}
}

func TestReconcileBrowserLifecycle(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-br", brAgentID, true)
	c, r := brEnv(t, brConfig(), agent)
	name := "browser-" + brAgentID

	res := reconcileAgent(t, r, agent)
	if res.RequeueAfter <= 0 || res.RequeueAfter > browserStatusRefresh {
		t.Fatalf("requeueAfter = %v, want a short browser poll", res.RequeueAfter)
	}
	var secret corev1.Secret
	if err := brGet(t, c, name, &secret); err != nil {
		t.Fatal(err)
	}
	if string(secret.Data["token"]) != BrowserPodToken([]byte(brKey), brAgentID) {
		t.Fatal("secret token is not the derived token")
	}
	var svc corev1.Service
	if err := brGet(t, c, name, &svc); err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP || svc.Spec.Selector[LabelBrowserAgentID] != brAgentID || svc.Spec.Ports[0].Port != 8090 {
		t.Fatalf("service spec = %+v", svc.Spec)
	}
	var dep appsv1.Deployment
	if err := brGet(t, c, name, &dep); err != nil {
		t.Fatal(err)
	}
	got := brStatus(t, c, agent)
	if got.Status.Browser == nil || got.Status.Browser.Phase != skquadv1.BrowserPhaseStarting || got.Status.Browser.ObservedAt == nil {
		t.Fatalf("status.browser = %+v, want Starting with observedAt", got.Status.Browser)
	}
	if cond := findCondition(got.Status.Conditions, "BrowserReady"); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Fatalf("BrowserReady = %+v", cond)
	}

	// Pod ready on the current spec: Online.
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.ReadyReplicas = 1
	dep.Status.UpdatedReplicas = 1
	if err := c.Status().Update(context.Background(), &dep); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r, &got)
	got = brStatus(t, c, agent)
	if got.Status.Browser.Phase != skquadv1.BrowserPhaseOnline || !got.Status.Browser.Ready {
		t.Fatalf("status.browser = %+v, want Online", got.Status.Browser)
	}
	if cond := findCondition(got.Status.Conditions, "BrowserReady"); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("BrowserReady = %+v", cond)
	}

	// A tampered Service is put back.
	svc.Spec.Selector = map[string]string{"app": "evil"}
	svc.Spec.ExternalIPs = []string{"203.0.113.9"}
	if err := c.Update(context.Background(), &svc); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r, &got)
	if err := brGet(t, c, name, &svc); err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Selector[LabelBrowserAgentID] != brAgentID || len(svc.Spec.ExternalIPs) != 0 {
		t.Fatalf("service not restored: %+v", svc.Spec)
	}

	// Revoke: spec.browser removed, everything goes.
	got = brStatus(t, c, agent)
	got.Spec.Browser = nil
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r, &got)
	for _, obj := range []client.Object{&corev1.Secret{}, &corev1.Service{}, &appsv1.Deployment{}} {
		if err := brGet(t, c, name, obj); !apierrors.IsNotFound(err) {
			t.Fatalf("%T after revoke: err = %v, want NotFound", obj, err)
		}
	}
	got = brStatus(t, c, agent)
	if got.Status.Browser != nil || findCondition(got.Status.Conditions, "BrowserReady") != nil {
		t.Fatal("status.browser and BrowserReady must be cleared after a revoke")
	}
}

func TestReconcileBrowserIdleAndChatReset(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-idle", brAgentID, true)
	c, r := brEnv(t, brConfig(), agent)
	name := "browser-" + brAgentID
	reconcileAgent(t, r, agent)

	var dep appsv1.Deployment
	if err := brGet(t, c, name, &dep); err != nil {
		t.Fatal(err)
	}
	firstIncarnation := dep.Spec.Template.Annotations[annBrowserIncarnation]

	// Chat reset: a new epoch changes the pod template (Recreate rolls it).
	got := brStatus(t, c, agent)
	got.Spec.Browser = &skquadv1.AgentBrowserSpec{Epoch: "2026-12-12T09:00:00Z"}
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r, &got)
	if err := brGet(t, c, name, &dep); err != nil {
		t.Fatal(err)
	}
	if dep.Spec.Template.Annotations[annBrowserEpoch] != "2026-12-12T09:00:00Z" {
		t.Fatal("epoch not on the pod template")
	}
	if dep.Spec.Template.Annotations[annBrowserIncarnation] != firstIncarnation {
		t.Fatal("a running pod keeps its incarnation on a normal pass")
	}

	// Agent goes idle: the browser's own idle timer starts.
	got = brStatus(t, c, agent)
	got.Spec.DesiredActive = false
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r, &got)
	got = brStatus(t, c, agent)
	if got.Status.Browser == nil || got.Status.Browser.IdleSince == nil {
		t.Fatal("browser idleSince not set when the agent went idle")
	}
	if err := brGet(t, c, name, &dep); err != nil {
		t.Fatal(err)
	}
	if dep.Annotations[annBrowserIdleSince] == "" {
		t.Fatal("idle start not persisted on the Deployment")
	}
	if _, ok := dep.Spec.Template.Annotations[annBrowserIdleSince]; ok {
		t.Fatal("idle start must not be on the pod template (it would roll the pod)")
	}

	// Past the cap: scaled to zero and Asleep. The Deployment annotation
	// is the timer of record; a lost status write cannot reset it.
	dep.Annotations[annBrowserIdleSince] = time.Now().Add(-20 * time.Minute).UTC().Format(time.RFC3339)
	if err := c.Update(context.Background(), &dep); err != nil {
		t.Fatal(err)
	}
	got = brStatus(t, c, agent)
	got.Status.Browser.IdleSince = nil
	if err := c.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r, &got)
	if err := brGet(t, c, name, &dep); err != nil {
		t.Fatal(err)
	}
	if *dep.Spec.Replicas != 0 {
		t.Fatalf("replicas = %d, want 0 past the idle cap", *dep.Spec.Replicas)
	}
	got = brStatus(t, c, agent)
	if got.Status.Browser.Phase != skquadv1.BrowserPhaseAsleep {
		t.Fatalf("phase = %q, want Asleep", got.Status.Browser.Phase)
	}
}

func TestReconcileBrowserConfigMissingFailsClosed(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-nocfg", brAgentID, true)
	c, r := brEnv(t, BrowserConfig{Namespace: brNS}, agent)
	reconcileAgent(t, r, agent)
	if err := brGet(t, c, "browser-"+brAgentID, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("no Deployment without config, err = %v", err)
	}
	got := brStatus(t, c, agent)
	if got.Status.Browser == nil || got.Status.Browser.Phase != skquadv1.BrowserPhaseError || got.Status.Browser.Reason != "config" {
		t.Fatalf("status.browser = %+v, want Error/config", got.Status.Browser)
	}
}

func TestReconcileBrowserNoNamespaceDoesNothing(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-nons", brAgentID, true)
	c, r := brEnv(t, BrowserConfig{}, agent)
	reconcileAgent(t, r, agent)
	if got := brStatus(t, c, agent); got.Status.Browser != nil {
		t.Fatalf("status.browser = %+v, want nil without a browser namespace", got.Status.Browser)
	}
}

func TestReconcileBrowserPerSquadCap(t *testing.T) {
	t.Parallel()
	one := int32(1)
	zero := int32(0)
	others := []client.Object{}
	for i, id := range []string{"aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002", "aaaaaaaa-0000-0000-0000-000000000003", "aaaaaaaa-0000-0000-0000-000000000004"} {
		replicas := &one
		if i == 3 {
			replicas = &zero // asleep: does not count
		}
		others = append(others, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "browser-" + id, Namespace: brNS, Labels: map[string]string{
				LabelBrowserMode: browserModePerAgent, labelSquadID: brSquadID, LabelAgentID: id,
			}},
			Spec: appsv1.DeploymentSpec{Replicas: replicas},
		})
	}
	agent := brAgent("agent-cap", brAgentID, true)
	c, r := brEnv(t, brConfig(), append(others, agent)...)
	reconcileAgent(t, r, agent)
	if err := brGet(t, c, "browser-"+brAgentID, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("over the cap no Deployment is created, err = %v", err)
	}
	got := brStatus(t, c, agent)
	if got.Status.Browser == nil || got.Status.Browser.Phase != skquadv1.BrowserPhaseError || got.Status.Browser.Reason != "quota" {
		t.Fatalf("status.browser = %+v, want Error/quota", got.Status.Browser)
	}

	// Another squad's browsers do not count.
	cfg := brConfig()
	cfg.MaxPerSquad = 4
	_, r2 := brEnv(t, cfg, append(others, brAgent("agent-cap2", brAgentID, true))...)
	if got := r2.Browser.MaxPerSquad; got != 4 {
		t.Fatal("config not applied")
	}
}

func TestBrowserFailureReasons(t *testing.T) {
	t.Parallel()
	cond := func(typ appsv1.DeploymentConditionType, status corev1.ConditionStatus, reason, msg string) *appsv1.Deployment {
		return &appsv1.Deployment{Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{Type: typ, Status: status, Reason: reason, Message: msg}}}}
	}
	for _, tc := range []struct {
		dep    *appsv1.Deployment
		reason string
		failed bool
	}{
		{cond(appsv1.DeploymentReplicaFailure, corev1.ConditionTrue, "FailedCreate", "pods \"x\" is forbidden: exceeded quota: browser-pods, used: pods=10"), "quota", true},
		{cond(appsv1.DeploymentReplicaFailure, corev1.ConditionTrue, "FailedCreate", "pods \"x\" is forbidden: violates PodSecurity"), "config", true},
		{cond(appsv1.DeploymentReplicaFailure, corev1.ConditionTrue, "FailedCreate", "something else"), "unknown", true},
		{cond(appsv1.DeploymentProgressing, corev1.ConditionFalse, "ProgressDeadlineExceeded", ""), browserReasonDeadline, true},
		{cond(appsv1.DeploymentProgressing, corev1.ConditionTrue, "NewReplicaSetAvailable", ""), "", false},
	} {
		reason, failed := deploymentFailure(tc.dep)
		if reason != tc.reason || failed != tc.failed {
			t.Errorf("deploymentFailure = %q/%v, want %q/%v", reason, failed, tc.reason, tc.failed)
		}
	}
	if conditionReason("Error_quota") != "ErrorQuota" || conditionReason("Online") != "Online" {
		t.Fatal("conditionReason")
	}
}

func TestReconcileBrowserImagePullIsAnError(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "browser-pod", Namespace: brNS, Labels: browserPodLabels(brAgentID)},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name:  "browser-service",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
		}}},
	}
	agent := brAgent("agent-pull", brAgentID, true)
	c, r := brEnv(t, brConfig(), pod, agent)
	reconcileAgent(t, r, agent)
	got := brStatus(t, c, agent)
	if got.Status.Browser == nil || got.Status.Browser.Phase != skquadv1.BrowserPhaseError || got.Status.Browser.Reason != "image" {
		t.Fatalf("status.browser = %+v, want Error/image", got.Status.Browser)
	}
}

func TestCleanupAgentDeletesBrowserObjects(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-del", brAgentID, true)
	c, r := brEnv(t, brConfig(), agent)
	reconcileAgent(t, r, agent)
	if err := brGet(t, c, "browser-"+brAgentID, &appsv1.Deployment{}); err != nil {
		t.Fatal(err)
	}
	if err := r.cleanupAgent(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	for _, obj := range []client.Object{&corev1.Secret{}, &corev1.Service{}, &appsv1.Deployment{}} {
		if err := brGet(t, c, "browser-"+brAgentID, obj); !apierrors.IsNotFound(err) {
			t.Fatalf("%T after agent delete: err = %v", obj, err)
		}
	}
}

func TestMapBrowserDeploymentToAgent(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-map", brAgentID, true)
	_, r := brEnv(t, brConfig(), agent)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS, Labels: browserDeploymentLabels(agent)}}
	reqs := r.mapAgentLabeledResource(context.Background(), dep)
	if len(reqs) != 1 || reqs[0].Name != agent.Name {
		t.Fatalf("requests = %v, want the agent", reqs)
	}
}

func TestOrphanBrowserGC(t *testing.T) {
	t.Parallel()
	live := brAgent("agent-live", brAgentID, true)
	deadID := "dddddddd-0000-0000-0000-000000000001"
	labels := func(id string) map[string]string {
		return map[string]string{LabelBrowserMode: browserModePerAgent, labelManagedBy: managedBy, LabelBrowserAgentID: id}
	}
	objs := []client.Object{
		live,
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS, Labels: labels(brAgentID)}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + deadID, Namespace: brNS, Labels: labels(deadID)}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + deadID, Namespace: brNS, Labels: labels(deadID)}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + deadID, Namespace: brNS}},
		// A lone leftover Service (Deployment already gone).
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "browser-eeee", Namespace: brNS, Labels: labels("eeee")}},
		// The shared service carries neither label: never touched.
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "skquad-browser-service", Namespace: brNS, Labels: map[string]string{labelComponent: browserComponent}}},
	}
	c, _ := brEnv(t, brConfig(), objs...)
	gc := &OrphanBrowserGC{Client: c, Namespace: brNS}
	removed, err := gc.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed %d sets, want 2", removed)
	}
	for _, name := range []string{"browser-" + deadID, "browser-eeee"} {
		for _, obj := range []client.Object{&corev1.Secret{}, &corev1.Service{}, &appsv1.Deployment{}} {
			if err := brGet(t, c, name, obj); !apierrors.IsNotFound(err) {
				t.Fatalf("%s %T survived: %v", name, obj, err)
			}
		}
	}
	if err := brGet(t, c, "browser-"+brAgentID, &appsv1.Deployment{}); err != nil {
		t.Fatal("a live agent's browser was removed")
	}
	if err := brGet(t, c, "skquad-browser-service", &corev1.Service{}); err != nil {
		t.Fatal("the shared service was removed")
	}
	if n, err := (&OrphanBrowserGC{Client: c}).Sweep(context.Background()); n != 0 || err != nil {
		t.Fatal("no namespace: no sweep")
	}
}

func TestBrowserConfigFromEnv(t *testing.T) {
	t.Parallel()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	cfg, err := BrowserConfigFromEnv(env(map[string]string{}))
	if err != nil || cfg.Namespace != "" || cfg.Enabled {
		t.Fatalf("empty env: %+v %v", cfg, err)
	}
	cfg, err = BrowserConfigFromEnv(env(map[string]string{EnvBrowserNamespace: brNS}))
	if err != nil || cfg.Namespace != brNS || cfg.Enabled {
		t.Fatalf("namespace only (mode off): %+v %v", cfg, err)
	}
	full := map[string]string{
		EnvBrowserNamespace:      brNS,
		EnvBrowserPerAgent:       "true",
		EnvBrowserServiceImage:   "svc:1",
		EnvBrowserSharedProxyURL: "http://proxy.skquad-browser.svc:8888",
		EnvBrowserTokenKey:       brKey,
		EnvBrowserResources:      `{"requests":{"memory":"1Gi"},"limits":{"memory":"1Gi"}}`,
		EnvBrowserNodeSelector:   `{"skquad.io/browser":"true"}`,
		EnvBrowserTolerations:    `[{"key":"browser","operator":"Exists","effect":"NoSchedule"}]`,
		EnvBrowserMaxPerSquad:    "2",
		EnvBrowserIdleCapMinutes: "10",
		EnvBrowserMaxLifetimeH:   "6",
		EnvBrowserPriorityClass:  "low",
	}
	cfg, err = BrowserConfigFromEnv(env(full))
	if err != nil || !cfg.Enabled {
		t.Fatalf("full env: %+v %v", cfg, err)
	}
	if cfg.Port != 8090 || cfg.SharedProxyURL != "http://proxy.skquad-browser.svc:8888" || cfg.NamePrefix != "browser-" || cfg.MaxPerSquad != 2 ||
		cfg.IdleCap != 10*time.Minute || cfg.MaxLifetime != 6*time.Hour || cfg.NodeSelector["skquad.io/browser"] != "true" ||
		len(cfg.Tolerations) != 1 || cfg.Resources.Limits.Memory().String() != "1Gi" || cfg.PullPolicy != corev1.PullIfNotPresent {
		t.Fatalf("parsed config = %+v", cfg)
	}
	for name, mutate := range map[string]func(map[string]string){
		"missing key":   func(m map[string]string) { delete(m, EnvBrowserTokenKey) },
		"short key":     func(m map[string]string) { m[EnvBrowserTokenKey] = "short" },
		"bad port":      func(m map[string]string) { m[EnvBrowserPort] = "http" },
		"bad resources": func(m map[string]string) { m[EnvBrowserResources] = "{" },
		"no image":      func(m map[string]string) { delete(m, EnvBrowserServiceImage) },
		"no proxy URL":  func(m map[string]string) { delete(m, EnvBrowserSharedProxyURL) },
	} {
		m := map[string]string{}
		for k, v := range full {
			m[k] = v
		}
		mutate(m)
		cfg, err := BrowserConfigFromEnv(env(m))
		if err == nil || cfg.Enabled || cfg.Namespace != brNS || len(cfg.Key) != 0 {
			t.Errorf("%s: want disabled with the namespace kept and no key, got %+v %v", name, cfg.Enabled, err)
		}
	}
}

// TestBrowserConfigFromChartDefaults feeds the env exactly as the chart
// renders it with browserService.perAgent.enabled and default values
// (scripts/check_browser_per_agent_template.sh checks the chart side).
func TestBrowserConfigFromChartDefaults(t *testing.T) {
	t.Parallel()
	chart := map[string]string{
		EnvBrowserNamespace:      "skquad-browser",
		EnvBrowserPerAgent:       "true",
		EnvBrowserNamePrefix:     "browser-",
		EnvBrowserServiceImage:   "ghcr.io/rossbrigoli/skquad-browser-service:0.1.0",
		EnvBrowserSharedProxyURL: "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888",
		EnvBrowserPullPolicy:     "IfNotPresent",
		EnvBrowserPort:           "8090",
		EnvBrowserExecutable:     "",
		EnvBrowserResources:      `{"limits":{"cpu":"1","memory":"1Gi"},"requests":{"cpu":"100m","memory":"1Gi"}}`,
		EnvBrowserNodeSelector:   "{}",
		EnvBrowserTolerations:    "[]",
		EnvBrowserPriorityClass:  "skquad-browser-low",
		EnvBrowserRuntimeClass:   "",
		EnvBrowserMaxPerSquad:    "3",
		EnvBrowserIdleCapMinutes: "15",
		EnvBrowserMaxLifetimeH:   "4",
		EnvBrowserTokenKey:       brKey,
	}
	cfg, err := BrowserConfigFromEnv(func(k string) string { return chart[k] })
	if err != nil || !cfg.Enabled {
		t.Fatalf("chart defaults: %+v %v", cfg, err)
	}
	if cfg.MaxPerSquad != 3 || cfg.IdleCap != 15*time.Minute || cfg.MaxLifetime != 4*time.Hour ||
		cfg.PriorityClassName != "skquad-browser-low" || cfg.RuntimeClassName != "" || cfg.BrowserExecutable != "" {
		t.Fatalf("chart defaults parsed wrong: %+v", cfg)
	}
	if got := cfg.Resources.Limits.Memory().String(); got != "1Gi" {
		t.Fatalf("browser memory limit = %s", got)
	}
	if cfg.SharedProxyURL != chart[EnvBrowserSharedProxyURL] {
		t.Fatalf("shared proxy URL = %q", cfg.SharedProxyURL)
	}
	if len(cfg.NodeSelector) != 0 || len(cfg.Tolerations) != 0 {
		t.Fatalf("empty selector/tolerations parsed as %v %v", cfg.NodeSelector, cfg.Tolerations)
	}

	// The Secret is optional in the chart: a missing K must disable create,
	// not crash the operator, and keep the namespace for cleanup.
	delete(chart, EnvBrowserTokenKey)
	cfg, err = BrowserConfigFromEnv(func(k string) string { return chart[k] })
	if err == nil || cfg.Enabled || cfg.Namespace != "skquad-browser" {
		t.Fatalf("missing K: %+v %v", cfg, err)
	}
}

// Review fixes (PR #430): a config error is requeued so observedAt stays
// fresh, and later passes neither re-delete nor emit BrowserRemoved.
func TestReconcileBrowserConfigErrorRequeuesQuietly(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-cfgq", brAgentID, true)
	c, r := brEnv(t, BrowserConfig{Namespace: brNS, NamePrefix: "browser-"}, agent)
	rec := record.NewFakeRecorder(20)
	r.Recorder = rec
	res := reconcileAgent(t, r, agent)
	if res.RequeueAfter <= 0 || res.RequeueAfter > browserStatusRefresh {
		t.Fatalf("config error requeue = %v, want (0, %v]", res.RequeueAfter, browserStatusRefresh)
	}
	got := brStatus(t, c, agent)
	direct, err := r.reconcileBrowser(context.Background(), &got)
	if err != nil || direct.requeue != browserStatusRefresh {
		t.Fatalf("reconcileBrowser requeue = %v, %v; want %v", direct.requeue, err, browserStatusRefresh)
	}
	reconcileAgent(t, r, &got)
	reconcileAgent(t, r, &got)
	close(rec.Events)
	for e := range rec.Events {
		if strings.Contains(e, "BrowserRemoved") {
			t.Fatalf("unexpected event %q with nothing to remove", e)
		}
	}
}

// A custom prefix survives the mode being turned off, so cleanup finds
// the objects; an invalid prefix falls back to the default and disables
// create.
func TestBrowserConfigPrefixWithModeOff(t *testing.T) {
	t.Parallel()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cfg, err := BrowserConfigFromEnv(env(map[string]string{EnvBrowserNamespace: brNS, EnvBrowserNamePrefix: "b-"}))
	if err != nil || cfg.Enabled || cfg.NamePrefix != "b-" {
		t.Fatalf("mode off keeps the prefix: %+v %v", cfg, err)
	}
	for _, bad := range []string{"B-", "-b", "b.", "evil.example.com.", strings.Repeat("a", 28)} {
		cfg, err = BrowserConfigFromEnv(env(map[string]string{EnvBrowserNamespace: brNS, EnvBrowserNamePrefix: bad}))
		if err == nil || cfg.NamePrefix != defaultBrowserNamePrefix {
			t.Fatalf("bad prefix %q (mode off): %+v %v", bad, cfg, err)
		}
		on := map[string]string{
			EnvBrowserNamespace: brNS, EnvBrowserPerAgent: "true", EnvBrowserNamePrefix: bad,
			EnvBrowserServiceImage: "s:1", EnvBrowserSharedProxyURL: "http://proxy:8888", EnvBrowserTokenKey: brKey,
		}
		cfg, err = BrowserConfigFromEnv(env(on))
		if err == nil || cfg.Enabled || cfg.NamePrefix != defaultBrowserNamePrefix {
			t.Fatalf("bad prefix %q (mode on) must disable create: %+v %v", bad, cfg, err)
		}
	}
	// disabled() keeps the prefix for cleanup.
	cfg, err = BrowserConfigFromEnv(env(map[string]string{
		EnvBrowserNamespace: brNS, EnvBrowserPerAgent: "true", EnvBrowserNamePrefix: "b-",
	}))
	if err == nil || cfg.Enabled || cfg.NamePrefix != "b-" {
		t.Fatalf("disabled config keeps the prefix: %+v %v", cfg, err)
	}
}

// Past the progress deadline with no pod failure reason is starting, not
// crashloop (a slow first image pull).
func TestReconcileBrowserDeadlineWithoutPodReasonIsStarting(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-dl", brAgentID, true)
	c, r := brEnv(t, brConfig(), agent)
	reconcileAgent(t, r, agent)
	var dep appsv1.Deployment
	if err := brGet(t, c, "browser-"+brAgentID, &dep); err != nil {
		t.Fatal(err)
	}
	dep.Status.Conditions = []appsv1.DeploymentCondition{{
		Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
	}}
	if err := c.Status().Update(context.Background(), &dep); err != nil {
		t.Fatal(err)
	}
	got := brStatus(t, c, agent)
	reconcileAgent(t, r, &got)
	got = brStatus(t, c, agent)
	if got.Status.Browser.Phase != skquadv1.BrowserPhaseStarting {
		t.Fatalf("phase = %q/%q, want Starting", got.Status.Browser.Phase, got.Status.Browser.Reason)
	}
}

// The sweeper removes a live agent's set left under an old prefix.
func TestOrphanBrowserGCRemovesOldPrefix(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-gcp", brAgentID, true)
	labels := browserDeploymentLabels(agent)
	old := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "b-" + brAgentID, Namespace: brNS, Labels: labels}}
	cur := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS, Labels: labels}}
	c, _ := brEnv(t, brConfig(), agent, old, cur)
	gc := &OrphanBrowserGC{Client: c, Namespace: brNS, NamePrefix: "browser-"}
	n, err := gc.Sweep(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d, %v; want 1", n, err)
	}
	if err := brGet(t, c, "b-"+brAgentID, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("old-prefix Deployment still present: %v", err)
	}
	if err := brGet(t, c, "browser-"+brAgentID, &appsv1.Deployment{}); err != nil {
		t.Fatalf("current Deployment removed: %v", err)
	}
}

// S-412: browserRequeue is the browser refresh, or the time left on the
// browser idle timer when that is sooner; an asleep browser has no timer.
func TestBrowserRequeue(t *testing.T) {
	r := &AgentReconciler{Browser: BrowserConfig{IdleCap: 15 * time.Minute}}
	awake := browserResult{status: &skquadv1.AgentBrowserStatus{Phase: skquadv1.BrowserPhaseOnline}, requeue: browserStatusRefresh}
	asleep := browserResult{status: &skquadv1.AgentBrowserStatus{Phase: skquadv1.BrowserPhaseAsleep}, requeue: browserStatusRefresh}
	agentIdleFor := func(idle time.Duration) *skquadv1.Agent {
		a := &skquadv1.Agent{Spec: skquadv1.AgentSpec{IdleTimeout: "10m"}}
		if idle >= 0 {
			since := metav1.NewTime(time.Now().Add(-idle))
			a.Status.Browser = &skquadv1.AgentBrowserStatus{IdleSince: &since}
		}
		return a
	}

	if got := r.browserRequeue(agentIdleFor(-1), awake); got != browserStatusRefresh {
		t.Fatalf("not idle: got %v, want %v", got, browserStatusRefresh)
	}
	if got := r.browserRequeue(agentIdleFor(9*time.Minute+50*time.Second), awake); got <= 0 || got > 10*time.Second {
		t.Fatalf("timer nearly out: got %v, want at most 10s", got)
	}
	if got := r.browserRequeue(agentIdleFor(time.Minute), awake); got != browserStatusRefresh {
		t.Fatalf("timer far off: got %v, want %v", got, browserStatusRefresh)
	}
	if got := r.browserRequeue(agentIdleFor(20*time.Minute), awake); got != browserStatusRefresh {
		t.Fatalf("timer expired: got %v, want %v", got, browserStatusRefresh)
	}
	if got := r.browserRequeue(agentIdleFor(9*time.Minute+50*time.Second), asleep); got != browserStatusRefresh {
		t.Fatalf("asleep: got %v, want %v", got, browserStatusRefresh)
	}
}

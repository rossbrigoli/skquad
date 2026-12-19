package controller

// ADR-0030: per-agent browser pods in the agent's squad namespace.

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
)

// brSquadNS is the squad namespace brEnv's Squad resource names.
const brSquadNS = "squad-br-ns"

var brProxyPodLabels = map[string]string{"app.kubernetes.io/name": "skquad", "app.kubernetes.io/component": "http-proxy"}

func brSquadConfig() BrowserConfig {
	c := brConfig()
	c.InSquadNamespace = true
	c.ProxyNamespace = "skquad-egress"
	c.ProxyPodLabels = brProxyPodLabels
	c.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
	}
	return c
}

func perAgentLabels(agentID string) map[string]string {
	return map[string]string{LabelBrowserMode: browserModePerAgent, labelManagedBy: managedBy, LabelBrowserAgentID: agentID}
}

// browserSet is a per-agent Deployment, Service and token Secret.
func browserSet(namespace, agentID string) []client.Object {
	meta := func() metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: "browser-" + agentID, Namespace: namespace, Labels: perAgentLabels(agentID)}
	}
	return []client.Object{
		&appsv1.Deployment{ObjectMeta: meta()},
		&corev1.Service{ObjectMeta: meta()},
		&corev1.Secret{ObjectMeta: meta()},
	}
}

func getIn(c client.Client, namespace, name string, obj client.Object) error {
	return c.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, obj)
}

func requireSet(t *testing.T, c client.Client, namespace, name string, present bool) {
	t.Helper()
	for _, obj := range []client.Object{&appsv1.Deployment{}, &corev1.Service{}, &corev1.Secret{}} {
		err := getIn(c, namespace, name, obj)
		switch {
		case present && err != nil:
			t.Fatalf("%T %s/%s: %v", obj, namespace, name, err)
		case !present && !apierrors.IsNotFound(err):
			t.Fatalf("%T %s/%s survived: %v", obj, namespace, name, err)
		}
	}
}

func TestBrowserConfigValidateSquadModeNeedsResources(t *testing.T) {
	t.Parallel()
	if err := brSquadConfig().Validate(); err != nil {
		t.Fatalf("valid squad config: %v", err)
	}
	for name, mutate := range map[string]func(*corev1.ResourceRequirements){
		"no cpu request":     func(r *corev1.ResourceRequirements) { delete(r.Requests, corev1.ResourceCPU) },
		"no memory limit":    func(r *corev1.ResourceRequirements) { delete(r.Limits, corev1.ResourceMemory) },
		"zero cpu limit":     func(r *corev1.ResourceRequirements) { r.Limits[corev1.ResourceCPU] = resource.MustParse("0") },
		"no requests at all": func(r *corev1.ResourceRequirements) { r.Requests = nil },
	} {
		cfg := brSquadConfig()
		mutate(&cfg.Resources)
		if cfg.Validate() == nil {
			t.Errorf("%s: Validate() = nil, want an error", name)
		}
	}
	// Browser mode keeps today's rule: memory only is fine.
	if err := brConfig().Validate(); err != nil {
		t.Fatalf("browser mode: %v", err)
	}
}

func TestBrowserConfigFromEnvNamespaceMode(t *testing.T) {
	t.Parallel()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	full := func() map[string]string {
		return map[string]string{
			EnvBrowserNamespace:         brNS,
			EnvBrowserPerAgent:          "true",
			EnvBrowserServiceImage:      "svc:1",
			EnvBrowserSharedProxyURL:    "http://skquad-http-proxy.skquad-egress.svc.cluster.local:8888",
			EnvBrowserTokenKey:          brKey,
			EnvBrowserResources:         `{"requests":{"cpu":"100m","memory":"1Gi"},"limits":{"cpu":"1","memory":"1Gi"}}`,
			EnvBrowserPerAgentNamespace: "squad",
			EnvBrowserProxyNamespace:    "skquad-egress",
			EnvBrowserProxyPodLabels:    `{"app.kubernetes.io/name":"skquad","app.kubernetes.io/component":"http-proxy"}`,
		}
	}
	cfg, err := BrowserConfigFromEnv(env(full()))
	if err != nil || !cfg.Enabled || !cfg.InSquadNamespace || cfg.ProxyNamespace != "skquad-egress" || cfg.ProxyPodLabels["app.kubernetes.io/component"] != "http-proxy" {
		t.Fatalf("squad mode: %+v %v", cfg, err)
	}

	m := full()
	m[EnvBrowserPerAgentNamespace] = "browser"
	delete(m, EnvBrowserProxyNamespace)
	delete(m, EnvBrowserProxyPodLabels)
	if cfg, err := BrowserConfigFromEnv(env(m)); err != nil || !cfg.Enabled || cfg.InSquadNamespace {
		t.Fatalf("browser mode needs no proxy selection: %+v %v", cfg, err)
	}
	delete(m, EnvBrowserPerAgentNamespace)
	if cfg, err := BrowserConfigFromEnv(env(m)); err != nil || cfg.InSquadNamespace {
		t.Fatalf("unset mode is browser mode: %+v %v", cfg, err)
	}

	for name, mutate := range map[string]func(map[string]string){
		"unknown mode": func(m map[string]string) { m[EnvBrowserPerAgentNamespace] = "Squad" },
		"no proxy ns":  func(m map[string]string) { delete(m, EnvBrowserProxyNamespace) },
		"bad proxy ns": func(m map[string]string) { m[EnvBrowserProxyNamespace] = "skquad.egress" },
		"no labels":    func(m map[string]string) { m[EnvBrowserProxyPodLabels] = "{}" },
		"bad labels":   func(m map[string]string) { m[EnvBrowserProxyPodLabels] = `{"a b":"c"}` },
		"cpu not set": func(m map[string]string) {
			m[EnvBrowserResources] = `{"requests":{"memory":"1Gi"},"limits":{"memory":"1Gi"}}`
		},
		"labels not json": func(m map[string]string) { m[EnvBrowserProxyPodLabels] = "component=http-proxy" },
	} {
		m := full()
		mutate(m)
		cfg, err := BrowserConfigFromEnv(env(m))
		if err == nil || cfg.Enabled {
			t.Errorf("%s: %+v %v, want create disabled with an error", name, cfg, err)
		}
		if cfg.Namespace != brNS {
			t.Errorf("%s: disabled config lost the browser namespace (cleanup)", name)
		}
	}

	// With per-agent mode off the mode is still read, for cleanup.
	cfg, err = BrowserConfigFromEnv(env(map[string]string{EnvBrowserNamespace: brNS, EnvBrowserPerAgentNamespace: "squad"}))
	if err != nil || cfg.Enabled || !cfg.InSquadNamespace {
		t.Fatalf("mode off, squad namespace mode: %+v %v", cfg, err)
	}
	cfg, err = BrowserConfigFromEnv(env(map[string]string{EnvBrowserNamespace: brNS, EnvBrowserPerAgentNamespace: "nope"}))
	if err == nil || cfg.Enabled {
		t.Fatalf("mode off, bad namespace mode: %+v %v", cfg, err)
	}
}

func TestBrowserSquadModeCreatesInSquadNamespaceAndRemovesOldSet(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-sq", brAgentID, true)
	objs := append([]client.Object{agent}, browserSet(brNS, brAgentID)...)
	c, r := brEnv(t, brSquadConfig(), objs...)
	reconcileAgent(t, r, agent)

	name := "browser-" + brAgentID
	requireSet(t, c, brSquadNS, name, true)
	requireSet(t, c, brNS, name, false)

	var dep appsv1.Deployment
	if err := getIn(c, brSquadNS, name, &dep); err != nil {
		t.Fatal(err)
	}
	if got := dep.Spec.Template.Labels[labelComponent]; got != browserComponent {
		t.Fatalf("browser pod role label = %q", got)
	}
	if _, ok := dep.Spec.Template.Labels[agentPodNameLabel]; ok {
		t.Fatal("a browser pod in the squad namespace carries the agent role label")
	}
	if dep.Spec.Template.Spec.AutomountServiceAccountToken == nil || *dep.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Fatal("browser pod mounts a ServiceAccount token")
	}
	var svc corev1.Service
	if err := getIn(c, brSquadNS, name, &svc); err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Selector[LabelBrowserAgentID] != brAgentID || svc.Spec.Selector[labelComponent] != browserComponent {
		t.Fatalf("service selector = %v", svc.Spec.Selector)
	}
}

func TestBrowserModeRemovesSetLeftInSquadNamespace(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-br", brAgentID, true)
	objs := append([]client.Object{agent}, browserSet(brSquadNS, brAgentID)...)
	c, r := brEnv(t, brConfig(), objs...)
	reconcileAgent(t, r, agent)

	name := "browser-" + brAgentID
	requireSet(t, c, brNS, name, true)
	requireSet(t, c, brSquadNS, name, false)
}

func TestBrowserRevokeRemovesSetInBothNamespaces(t *testing.T) {
	t.Parallel()
	for _, cfg := range []BrowserConfig{brConfig(), brSquadConfig()} {
		agent := brAgent("agent-rv", brAgentID, true)
		agent.Spec.Browser = nil
		objs := append([]client.Object{agent}, browserSet(brNS, brAgentID)...)
		objs = append(objs, browserSet(brSquadNS, brAgentID)...)
		c, r := brEnv(t, cfg, objs...)
		reconcileAgent(t, r, agent)
		name := "browser-" + brAgentID
		requireSet(t, c, brNS, name, false)
		requireSet(t, c, brSquadNS, name, false)
	}
}

func TestBrowserRemovalLeavesForeignObjectInSquadNamespace(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-fx", brAgentID, true)
	agent.Spec.Browser = nil
	foreign := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brSquadNS}}
	c, r := brEnv(t, brConfig(), agent, foreign)
	reconcileAgent(t, r, agent)
	if err := getIn(c, brSquadNS, foreign.Name, &appsv1.Deployment{}); err != nil {
		t.Fatalf("a same-named Deployment without the per-agent labels was removed: %v", err)
	}
}

func TestBrowserSquadModeCapCountsSquadNamespace(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-cap", brAgentID, true)
	one := int32(1)
	objs := []client.Object{agent}
	for _, id := range []string{"aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002", "aaaaaaaa-0000-0000-0000-000000000003"} {
		l := perAgentLabels(id)
		l[labelSquadID] = brSquadID
		l[LabelAgentID] = id
		objs = append(objs, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "browser-" + id, Namespace: brSquadNS, Labels: l},
			Spec:       appsv1.DeploymentSpec{Replicas: &one},
		})
	}
	c, r := brEnv(t, brSquadConfig(), objs...)
	reconcileAgent(t, r, agent)
	got := brStatus(t, c, agent)
	if got.Status.Browser == nil || got.Status.Browser.Reason != "quota" {
		t.Fatalf("browser status = %+v, want error quota", got.Status.Browser)
	}
	if err := getIn(c, brSquadNS, "browser-"+brAgentID, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a browser over the squad cap was created: %v", err)
	}
}

func TestOrphanBrowserGCSquadMode(t *testing.T) {
	t.Parallel()
	live := brAgent("agent-live", brAgentID, true)
	deadID := "dddddddd-0000-0000-0000-000000000001"
	objs := []client.Object{live}
	// The live agent's set: kept in the squad namespace, orphaned in the
	// browser namespace (left by the switch).
	objs = append(objs, browserSet(brSquadNS, brAgentID)...)
	objs = append(objs, browserSet(brNS, brAgentID)...)
	objs = append(objs, browserSet(brSquadNS, deadID)...)
	// Outside the browser and squad namespaces: never touched.
	outside := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + deadID, Namespace: "kube-system", Labels: perAgentLabels(deadID)}}
	objs = append(objs, outside)

	c, _ := brEnv(t, brSquadConfig(), objs...)
	gc := &OrphanBrowserGC{Client: c, Namespace: brNS, NamePrefix: "browser-", InSquadNamespace: true}
	removed, err := gc.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed %d sets, want 2", removed)
	}
	requireSet(t, c, brSquadNS, "browser-"+brAgentID, true)
	requireSet(t, c, brNS, "browser-"+brAgentID, false)
	requireSet(t, c, brSquadNS, "browser-"+deadID, false)
	if err := getIn(c, "kube-system", outside.Name, &appsv1.Deployment{}); err != nil {
		t.Fatalf("a Deployment outside the browser and squad namespaces was removed: %v", err)
	}
}

func TestOrphanBrowserGCBrowserModeRemovesSquadNamespaceSet(t *testing.T) {
	t.Parallel()
	live := brAgent("agent-live", brAgentID, true)
	objs := append([]client.Object{live}, browserSet(brSquadNS, brAgentID)...)
	objs = append(objs, browserSet(brNS, brAgentID)...)
	c, _ := brEnv(t, brConfig(), objs...)
	gc := &OrphanBrowserGC{Client: c, Namespace: brNS, NamePrefix: "browser-"}
	removed, err := gc.Sweep(context.Background())
	if err != nil || removed != 1 {
		t.Fatalf("removed %d, %v; want 1", removed, err)
	}
	requireSet(t, c, brNS, "browser-"+brAgentID, true)
	requireSet(t, c, brSquadNS, "browser-"+brAgentID, false)
}

// Squad reconciler side.

func operatorBrowserClusterRoleObj() *rbacv1.ClusterRole {
	return &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: operatorBrowserClusterRole}}
}

func browserTestSquad() *skquadv1.Squad {
	return &skquadv1.Squad{
		ObjectMeta: metav1.ObjectMeta{Name: "squad-bq", Namespace: testNamespace},
		Spec: skquadv1.SquadSpec{
			SquadID:   "22222222-2222-2222-2222-222222222222",
			OwnerRef:  "owner-id",
			Namespace: "squad-bq-ns",
			Status:    "active",
		},
	}
}

func reconcileSquadTwiceErr(t *testing.T, r *SquadReconciler, squad *skquadv1.Squad) error {
	t.Helper()
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: squad.Name, Namespace: squad.Namespace}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		return err
	}
	_, err := r.Reconcile(context.Background(), req)
	return err
}

func TestSquadReconcilerBrowserSquadMode(t *testing.T) {
	t.Parallel()
	squad := browserTestSquad()
	c, r := newSquadTestEnv(t, squad, operatorBrowserClusterRoleObj())
	r.Browser = brSquadConfig()
	r.OperatorServiceAccountName = "skquad-operator"
	if err := reconcileSquadTwiceErr(t, r, squad); err != nil {
		t.Fatal(err)
	}
	ns := squad.Spec.Namespace

	var ingress networkingv1.NetworkPolicy
	if err := getIn(c, ns, browserIngressPolicyName, &ingress); err != nil {
		t.Fatal(err)
	}
	if ingress.Spec.PodSelector.MatchLabels[labelComponent] != browserComponent || len(ingress.Spec.PolicyTypes) != 1 || ingress.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress {
		t.Fatalf("ingress policy spec = %+v", ingress.Spec)
	}
	if len(ingress.Spec.Ingress) != 1 || len(ingress.Spec.Ingress[0].From) != 1 {
		t.Fatalf("ingress rules = %+v", ingress.Spec.Ingress)
	}
	from := ingress.Spec.Ingress[0].From[0]
	if from.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != testNamespace || from.PodSelector.MatchLabels[labelComponent] != toolGatewayComponent {
		t.Fatalf("ingress peer = %+v", from)
	}
	if p := ingress.Spec.Ingress[0].Ports; len(p) != 1 || p[0].Port.StrVal != "http" {
		t.Fatalf("ingress ports = %+v", p)
	}

	var egress networkingv1.NetworkPolicy
	if err := getIn(c, ns, browserProxyEgressPolicyName, &egress); err != nil {
		t.Fatal(err)
	}
	if egress.Spec.PodSelector.MatchLabels[labelComponent] != browserComponent || len(egress.Spec.Egress) != 1 || len(egress.Spec.Egress[0].To) != 1 {
		t.Fatalf("egress policy spec = %+v", egress.Spec)
	}
	to := egress.Spec.Egress[0].To[0]
	if to.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "skquad-egress" || to.PodSelector.MatchLabels["app.kubernetes.io/component"] != "http-proxy" || to.IPBlock != nil {
		t.Fatalf("egress peer = %+v", to)
	}
	if p := egress.Spec.Egress[0].Ports; len(p) != 1 || p[0].Port.IntValue() != 8888 {
		t.Fatalf("egress ports = %+v", p)
	}

	var binding rbacv1.RoleBinding
	if err := getIn(c, ns, operatorBrowserBinding, &binding); err != nil {
		t.Fatal(err)
	}
	if binding.RoleRef.Kind != "ClusterRole" || binding.RoleRef.Name != operatorBrowserClusterRole {
		t.Fatalf("roleRef = %+v", binding.RoleRef)
	}
	if len(binding.Subjects) != 1 || binding.Subjects[0].Name != "skquad-operator" || binding.Subjects[0].Namespace != testNamespace || binding.Subjects[0].Kind != rbacv1.ServiceAccountKind {
		t.Fatalf("subjects = %+v", binding.Subjects)
	}

	var quota corev1.ResourceQuota
	if err := getIn(c, ns, defaultSquadQuotaName, &quota); err != nil {
		t.Fatal(err)
	}
	want := map[corev1.ResourceName]string{
		corev1.ResourcePods:           "23",
		corev1.ResourceRequestsCPU:    "4300m",
		corev1.ResourceRequestsMemory: "11Gi",
		corev1.ResourceLimitsCPU:      "11",
		corev1.ResourceLimitsMemory:   "19Gi",
	}
	for name, w := range want {
		got := quota.Spec.Hard[name]
		if got.Cmp(resource.MustParse(w)) != 0 {
			t.Errorf("quota %s = %s, want %s", name, got.String(), w)
		}
	}
}

func TestSquadReconcilerBrowserModeAddsNothing(t *testing.T) {
	t.Parallel()
	squad := browserTestSquad()
	ns := squad.Spec.Namespace
	// Left over from squad mode: removed in browser mode.
	stale := []client.Object{
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: browserIngressPolicyName, Namespace: ns}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: browserProxyEgressPolicyName, Namespace: ns}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: operatorBrowserBinding, Namespace: ns}},
	}
	c, r := newSquadTestEnv(t, append([]client.Object{squad}, stale...)...)
	r.Browser = brConfig()
	if err := reconcileSquadTwiceErr(t, r, squad); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{browserIngressPolicyName, browserProxyEgressPolicyName} {
		if err := getIn(c, ns, name, &networkingv1.NetworkPolicy{}); !apierrors.IsNotFound(err) {
			t.Fatalf("%s kept in browser mode: %v", name, err)
		}
	}
	if err := getIn(c, ns, operatorBrowserBinding, &rbacv1.RoleBinding{}); !apierrors.IsNotFound(err) {
		t.Fatalf("operator browser binding kept in browser mode: %v", err)
	}
	var quota corev1.ResourceQuota
	if err := getIn(c, ns, defaultSquadQuotaName, &quota); err != nil {
		t.Fatal(err)
	}
	if got := quota.Spec.Hard[corev1.ResourcePods]; got.Cmp(resource.MustParse(defaultSquadPodQuota)) != 0 {
		t.Fatalf("quota pods = %s in browser mode", got.String())
	}
}

func TestSquadReconcilerBrowserModeKeepsBindingForLeftoverSet(t *testing.T) {
	t.Parallel()
	squad := browserTestSquad()
	ns := squad.Spec.Namespace
	leftover := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: ns, Labels: perAgentLabels(brAgentID)}}
	c, r := newSquadTestEnv(t, squad, leftover, operatorBrowserClusterRoleObj())
	r.Browser = brConfig()
	if err := reconcileSquadTwiceErr(t, r, squad); err != nil {
		t.Fatal(err)
	}
	if err := getIn(c, ns, operatorBrowserBinding, &rbacv1.RoleBinding{}); err != nil {
		t.Fatalf("binding removed while a per-agent browser is left in the squad namespace: %v", err)
	}
}

func TestSquadReconcilerBrowserSquadModeNeedsClusterRole(t *testing.T) {
	t.Parallel()
	squad := browserTestSquad()
	_, r := newSquadTestEnv(t, squad)
	r.Browser = brSquadConfig()
	if err := reconcileSquadTwiceErr(t, r, squad); err == nil {
		t.Fatal("squad mode without the chart's ClusterRole reconciled without an error")
	}
}

func TestSquadReconcilerNoBrowsersNoBrowserObjects(t *testing.T) {
	t.Parallel()
	squad := browserTestSquad()
	c, r := newSquadTestEnv(t, squad)
	if err := reconcileSquadTwiceErr(t, r, squad); err != nil {
		t.Fatal(err)
	}
	ns := squad.Spec.Namespace
	for _, name := range []string{browserIngressPolicyName, browserProxyEgressPolicyName} {
		if err := getIn(c, ns, name, &networkingv1.NetworkPolicy{}); !apierrors.IsNotFound(err) {
			t.Fatalf("%s created without browsers: %v", name, err)
		}
	}
}

func TestBrowserPodSelectorSelectsBrowsersOnly(t *testing.T) {
	t.Parallel()
	agent := &skquadv1.Agent{Spec: skquadv1.AgentSpec{AgentID: "a1", SquadID: "s1"}}
	if !selects(t, browserPodSelector(), browserTemplateLabels(browserPodLabels("a1"))) {
		t.Fatal("browser pod selector does not match a browser pod")
	}
	if selects(t, browserPodSelector(), agentLabels(agent)) {
		t.Fatal("browser pod selector matches an agent pod")
	}
}

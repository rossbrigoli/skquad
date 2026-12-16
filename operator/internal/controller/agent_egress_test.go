package controller

// ADR-0029 D5/D6 tests: the agent egress setting, the proxy env on agent
// pods of squads with hosts, the allow-http-proxy-egress policy, the
// PublicEgressGrant condition and the squad-to-agents mapping.

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

func egressEnv(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

func testEgressConfig(t *testing.T) AgentEgressConfig {
	t.Helper()
	cfg, err := AgentEgressConfigFromEnv(egressEnv(map[string]string{
		EnvAgentEgressProxyURL:       "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:3128",
		EnvAgentEgressProxyNamespace: "skquad-browser",
		EnvAgentEgressProxyPodLabels: `{"app.kubernetes.io/component":"browser-proxy","app.kubernetes.io/name":"skquad"}`,
		"SKQUAD_TOOL_GATEWAY_URL":    "http://skquad-tool-gateway.skquad-system.svc.cluster.local:8080",
	}))
	if err != nil || !cfg.Enabled() {
		t.Fatalf("config: %+v, %v", cfg, err)
	}
	return cfg
}

func TestAgentEgressConfigFromEnv(t *testing.T) {
	t.Parallel()
	cfg, err := AgentEgressConfigFromEnv(egressEnv(map[string]string{EnvPublicEgressGrantRemovalRelease: "0.3.0"}))
	if err != nil || cfg.Enabled() || cfg.RemovalRelease != "0.3.0" {
		t.Fatalf("unset: %+v, %v", cfg, err)
	}
	got := testEgressConfig(t)
	if got.Port != 3128 || got.Namespace != "skquad-browser" || got.PodLabels["app.kubernetes.io/component"] != "browser-proxy" {
		t.Fatalf("parsed: %+v", got)
	}
	valid := map[string]string{
		EnvAgentEgressProxyURL:       "http://proxy.ns.svc:3128",
		EnvAgentEgressProxyNamespace: "ns",
		EnvAgentEgressProxyPodLabels: `{"app":"proxy"}`,
	}
	for name, change := range map[string][2]string{
		"https url":       {EnvAgentEgressProxyURL, "https://proxy.ns.svc:3128"},
		"no port":         {EnvAgentEgressProxyURL, "http://proxy.ns.svc"},
		"ip host":         {EnvAgentEgressProxyURL, "http://10.0.0.1:3128"},
		"no namespace":    {EnvAgentEgressProxyNamespace, ""},
		"bad namespace":   {EnvAgentEgressProxyNamespace, "Not_A_Namespace"},
		"no labels":       {EnvAgentEgressProxyPodLabels, ""},
		"empty labels":    {EnvAgentEgressProxyPodLabels, "{}"},
		"bad label value": {EnvAgentEgressProxyPodLabels, `{"app":"has space"}`},
	} {
		env := map[string]string{}
		for k, v := range valid {
			env[k] = v
		}
		env[change[0]] = change[1]
		cfg, err := AgentEgressConfigFromEnv(egressEnv(env))
		if err == nil || cfg.Enabled() {
			t.Errorf("%s: want an error and egress off, got %+v, %v", name, cfg, err)
		}
	}
}

func TestAgentProxyEnv(t *testing.T) {
	t.Parallel()
	cfg := testEgressConfig(t)
	agent := &skquadv1.Agent{Spec: skquadv1.AgentSpec{
		ControlPlaneURL: "http://skquad-api-server.skquad-system.svc.cluster.local",
		LLMGatewayURL:   "http://llm-gw:4000",
	}}
	env := map[string]string{}
	for _, e := range cfg.agentProxyEnv(agent) {
		env[e.Name] = e.Value
	}
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		if env[name] != cfg.ProxyURL {
			t.Fatalf("%s = %q, want %q", name, env[name], cfg.ProxyURL)
		}
	}
	want := ".svc,.cluster.local,localhost,skquad-api-server.skquad-system.svc.cluster.local,llm-gw,skquad-tool-gateway.skquad-system.svc.cluster.local"
	if env["NO_PROXY"] != want || env["no_proxy"] != want {
		t.Fatalf("NO_PROXY = %q, want %q", env["NO_PROXY"], want)
	}
}

func TestSquadUsesProxy(t *testing.T) {
	t.Parallel()
	cfg := testEgressConfig(t)
	with := squadWithEgress(t, `{"egress":{"hosts":["pypi.org"]}}`)
	without := squadWithEgress(t, `{"egress":{"hosts":[],"allow":[{"cidr":"10.0.0.0/8"}]}}`)
	malformed := squadWithEgress(t, `{"egress":{"hosts":"pypi.org"}}`)
	if !cfg.squadUsesProxy(with) || cfg.squadUsesProxy(without) || cfg.squadUsesProxy(malformed) || cfg.squadUsesProxy(nil) {
		t.Fatal("squadUsesProxy: want only the squad with hosts")
	}
	if (AgentEgressConfig{}).squadUsesProxy(with) {
		t.Fatal("squadUsesProxy with the setting off: want false")
	}
}

func getHTTPProxyPolicy(t *testing.T, c client.Client, namespace string) (*networkingv1.NetworkPolicy, bool) {
	t.Helper()
	var policy networkingv1.NetworkPolicy
	err := c.Get(context.Background(), client.ObjectKey{Name: httpProxyEgressPolicyName, Namespace: namespace}, &policy)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return &policy, true
}

func TestSquadReconcilerHTTPProxyEgressPolicy(t *testing.T) {
	t.Parallel()
	squad := squadWithEgress(t, `{"egress":{"hosts":["pypi.org"]}}`)
	k8sClient, reconciler := newSquadTestEnv(t, squad)
	reconciler.Egress = testEgressConfig(t)
	reconcileSquadTwice(t, reconciler, squad)

	policy, ok := getHTTPProxyPolicy(t, k8sClient, squad.Spec.Namespace)
	if !ok {
		t.Fatal("allow-http-proxy-egress missing for a squad with hosts")
	}
	requireAgentPodSelector(t, policy.Spec.PodSelector, httpProxyEgressPolicyName)
	if len(policy.Spec.Egress) != 1 || len(policy.Spec.Egress[0].To) != 1 || len(policy.Spec.Egress[0].Ports) != 1 {
		t.Fatalf("egress = %#v", policy.Spec.Egress)
	}
	peer := policy.Spec.Egress[0].To[0]
	if peer.IPBlock != nil || peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "skquad-browser" ||
		peer.PodSelector.MatchLabels["app.kubernetes.io/component"] != "browser-proxy" {
		t.Fatalf("peer = %#v", peer)
	}
	if port := policy.Spec.Egress[0].Ports[0]; port.Port.IntVal != 3128 || *port.Protocol != corev1.ProtocolTCP {
		t.Fatalf("port = %#v", port)
	}

	// Emptying the host list removes the policy.
	var stored skquadv1.Squad
	if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(squad), &stored); err != nil {
		t.Fatal(err)
	}
	stored.Spec.OperatingModel = apiextensionsv1.JSON{Raw: []byte(`{"egress":{"hosts":[]}}`)}
	if err := k8sClient.Update(context.Background(), &stored); err != nil {
		t.Fatal(err)
	}
	reconcileSquadTwice(t, reconciler, squad)
	if _, ok := getHTTPProxyPolicy(t, k8sClient, squad.Spec.Namespace); ok {
		t.Fatal("allow-http-proxy-egress kept after the host list emptied")
	}
}

func TestSquadReconcilerNoHTTPProxyPolicyWhenOff(t *testing.T) {
	t.Parallel()
	squad := squadWithEgress(t, `{"egress":{"hosts":["pypi.org"]}}`)
	k8sClient, reconciler := newSquadTestEnv(t, squad)
	reconcileSquadTwice(t, reconciler, squad)
	if _, ok := getHTTPProxyPolicy(t, k8sClient, squad.Spec.Namespace); ok {
		t.Fatal("allow-http-proxy-egress rendered with the setting off")
	}
}

// newSquadStatusTestEnv is newSquadTestEnv with the Squad status
// subresource, so Status().Update persists conditions.
func newSquadStatusTestEnv(t *testing.T, squad *skquadv1.Squad) (client.Client, *SquadReconciler) {
	t.Helper()
	_, base := newSquadTestEnv(t)
	k8sClient := fake.NewClientBuilder().
		WithScheme(base.Scheme).
		WithStatusSubresource(&skquadv1.Squad{}).
		WithObjects(workspaceExecClusterRole(), squad).
		Build()
	base.Client = k8sClient
	return k8sClient, base
}

func squadCondition(t *testing.T, c client.Client, squad *skquadv1.Squad, condType string) metav1.Condition {
	t.Helper()
	var stored skquadv1.Squad
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(squad), &stored); err != nil {
		t.Fatal(err)
	}
	for _, cond := range stored.Status.Conditions {
		if cond.Type == condType {
			return cond
		}
	}
	t.Fatalf("condition %s missing: %#v", condType, stored.Status.Conditions)
	return metav1.Condition{}
}

func TestSquadReconcilerPublicEgressGrantCondition(t *testing.T) {
	t.Parallel()
	public := squadWithEgress(t, `{"egress":{"allow":[{"cidr":"10.1.0.0/16"},{"cidr":"140.82.112.0/20"},{"cidr":"0.0.0.0/0"}]}}`)
	k8sClient, reconciler := newSquadStatusTestEnv(t, public)
	reconciler.Egress = AgentEgressConfig{RemovalRelease: "0.3.0"}
	reconcileSquadTwice(t, reconciler, public)
	cond := squadCondition(t, k8sClient, public, ConditionPublicEgressGrant)
	if cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "140.82.112.0/20, 0.0.0.0/0") ||
		!strings.Contains(cond.Message, "release 0.3.0") || strings.Contains(cond.Message, "10.1.0.0/16") {
		t.Fatalf("condition = %#v", cond)
	}
	// Still rendered for now.
	var policy networkingv1.NetworkPolicy
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: grantedEgressPolicyName, Namespace: public.Spec.Namespace}, &policy); err != nil || len(policy.Spec.Egress) != 3 {
		t.Fatalf("granted policy: %v, %#v", err, policy.Spec.Egress)
	}

	private := squadWithEgress(t, `{"egress":{"allow":[{"cidr":"192.168.10.0/24"},{"cidr":"fd00::/8"}]}}`)
	k8sClient, reconciler = newSquadStatusTestEnv(t, private)
	reconcileSquadTwice(t, reconciler, private)
	if cond := squadCondition(t, k8sClient, private, ConditionPublicEgressGrant); cond.Status != metav1.ConditionFalse {
		t.Fatalf("private grants: condition = %#v", cond)
	}
	unnamed := (AgentEgressConfig{}).publicEgressGrantCondition(public)
	if !strings.Contains(unnamed.Message, "a later release") {
		t.Fatalf("no release set: %q", unnamed.Message)
	}
}

func egressTestAgent(squad *skquadv1.Squad) *skquadv1.Agent {
	return &skquadv1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-egress", Namespace: testNamespace},
		Spec: skquadv1.AgentSpec{
			AgentID:         "44444444-4444-4444-4444-444444444444",
			SquadID:         squad.Spec.SquadID,
			Role:            "worker",
			Image:           testAgentImageRef,
			ControlPlaneURL: "http://skquad-api-server.skquad-system.svc.cluster.local",
			LLMGatewayURL:   "http://skquad-llm-gateway.skquad-system.svc.cluster.local:4000",
			DesiredActive:   true,
		},
	}
}

func agentContainerEnv(t *testing.T, c client.Client, agent *skquadv1.Agent, namespace string) map[string]string {
	t.Helper()
	var deployment appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey{Name: deploymentNameFor(agent), Namespace: namespace}, &deployment); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range deployment.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	return env
}

func TestAgentReconcilerProxyEnv(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		model string
		on    bool
		want  bool
	}{
		{"hosts, setting on", `{"egress":{"hosts":["pypi.org"]}}`, true, true},
		{"no hosts, setting on", `{"egress":{"allow":[{"cidr":"10.0.0.0/8"}]}}`, true, false},
		{"hosts, setting off", `{"egress":{"hosts":["pypi.org"]}}`, false, false},
	} {
		squad := squadWithEgress(t, tc.model)
		agent := egressTestAgent(squad)
		k8sClient, reconciler := newAgentTestEnv(t, squad, agent)
		if tc.on {
			reconciler.Egress = testEgressConfig(t)
		}
		reconcileAgent(t, reconciler, agent)
		reconcileAgent(t, reconciler, agent)
		env := agentContainerEnv(t, k8sClient, agent, squad.Spec.Namespace)
		_, hasProxy := env["HTTPS_PROXY"]
		_, hasNoProxy := env["NO_PROXY"]
		if hasProxy != tc.want || hasNoProxy != tc.want {
			t.Errorf("%s: HTTPS_PROXY present %v, NO_PROXY present %v, want %v", tc.name, hasProxy, hasNoProxy, tc.want)
		}
		if tc.want && !strings.Contains(env["NO_PROXY"], "skquad-api-server.skquad-system.svc.cluster.local") {
			t.Errorf("%s: NO_PROXY = %q", tc.name, env["NO_PROXY"])
		}
	}
}

func TestMapSquadToAgents(t *testing.T) {
	t.Parallel()
	squad := squadWithEgress(t, `{"egress":{"hosts":["pypi.org"]}}`)
	running := egressTestAgent(squad)
	orphaned := egressTestAgent(squad)
	orphaned.Name = "agent-orphaned"
	orphaned.Status.Phase = skquadv1.AgentPhaseOrphaned
	other := egressTestAgent(squad)
	other.Name = "agent-other-squad"
	other.Spec.SquadID = "55555555-5555-5555-5555-555555555555"
	_, reconciler := newAgentTestEnv(t, squad, running, orphaned, other)

	names := func() []string {
		out := []string{}
		for _, req := range reconciler.mapSquadToAgents(context.Background(), squad) {
			out = append(out, req.Name)
		}
		return out
	}
	if got := names(); len(got) != 1 || got[0] != "agent-orphaned" {
		t.Fatalf("setting off: %v, want the orphaned agent only", got)
	}
	reconciler.Egress = testEgressConfig(t)
	if got := strings.Join(names(), ","); got != "agent-egress,agent-orphaned" && got != "agent-orphaned,agent-egress" {
		t.Fatalf("setting on: %v, want both agents of the squad", got)
	}
}

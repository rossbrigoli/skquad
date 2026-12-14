package controller

import (
	"reflect"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// S-376: per-agent browser pods behind the shared browser-proxy.

const brSharedProxyURL = "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888"

func brSharedConfig() BrowserConfig {
	cfg := brConfig()
	cfg.SharedProxyURL = brSharedProxyURL
	cfg.ProxyImage = ""
	cfg.ProxyPort = 0
	return cfg
}

func browserEnv(dep *appsv1.Deployment) map[string]string {
	out := map[string]string{}
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		out[e.Name] = e.Value
	}
	return out
}

func TestBrowserDeploymentSpecSharedProxy(t *testing.T) {
	t.Parallel()
	r := &AgentReconciler{Browser: brSharedConfig()}
	agent := brAgent("agent-s", brAgentID, true)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())

	cs := dep.Spec.Template.Spec.Containers
	if len(cs) != 1 || cs[0].Name != browserContainerName {
		t.Fatalf("shared proxy: want only the browser-service container, got %d", len(cs))
	}
	if got := browserEnv(dep)["BROWSER_PROXY"]; got != brSharedProxyURL {
		t.Fatalf("BROWSER_PROXY = %q, want the shared Service", got)
	}
	if dep.Spec.Template.Labels[LabelBrowserEgress] != browserEgressProxy {
		t.Fatalf("pod template must carry %s=%s, got %v", LabelBrowserEgress, browserEgressProxy, dep.Spec.Template.Labels)
	}
	if !reflect.DeepEqual(dep.Spec.Selector.MatchLabels, browserPodLabels(brAgentID)) {
		t.Fatalf("selector changed: %v", dep.Spec.Selector.MatchLabels)
	}
	for k, v := range dep.Spec.Selector.MatchLabels {
		if dep.Spec.Template.Labels[k] != v {
			t.Fatalf("template labels must still match the selector (%s)", k)
		}
	}
}

func TestBrowserDeploymentSpecSidecarUnchanged(t *testing.T) {
	t.Parallel()
	r := &AgentReconciler{Browser: brConfig()}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	r.applyBrowserDeploymentSpec(brAgent("agent-l", brAgentID, true), dep, 1, time.Now())

	if _, ok := dep.Spec.Template.Labels[LabelBrowserEgress]; ok {
		t.Fatal("legacy sidecar pods must not carry the egress label (the chart keeps their direct egress)")
	}
	if !reflect.DeepEqual(dep.Spec.Template.Labels, browserPodLabels(brAgentID)) {
		t.Fatalf("legacy template labels changed: %v", dep.Spec.Template.Labels)
	}
	if got := browserEnv(dep)["BROWSER_PROXY"]; got != "http://127.0.0.1:8888" {
		t.Fatalf("legacy BROWSER_PROXY = %q", got)
	}
}

// An existing sidecar Deployment moves to the shared proxy in place: the
// immutable selector stays byte-equal, the sidecar goes, the label comes.
// And back again on rollback.
func TestBrowserDeploymentSidecarToSharedInPlace(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-m", brAgentID, true)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	(&AgentReconciler{Browser: brConfig()}).applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	before := dep.Spec.Selector.DeepCopy()

	(&AgentReconciler{Browser: brSharedConfig()}).applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	if !reflect.DeepEqual(before, dep.Spec.Selector) {
		t.Fatalf("selector changed on the move: %v -> %v", before, dep.Spec.Selector)
	}
	if len(dep.Spec.Template.Spec.Containers) != 1 || dep.Spec.Template.Labels[LabelBrowserEgress] != browserEgressProxy {
		t.Fatal("move to the shared proxy did not drop the sidecar or add the label")
	}

	(&AgentReconciler{Browser: brConfig()}).applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	if !reflect.DeepEqual(before, dep.Spec.Selector) {
		t.Fatal("selector changed on rollback")
	}
	if len(dep.Spec.Template.Spec.Containers) != 2 {
		t.Fatal("rollback did not restore the sidecar")
	}
	if _, ok := dep.Spec.Template.Labels[LabelBrowserEgress]; ok {
		t.Fatal("rollback kept the egress label")
	}
}

// The template label map must not alias the selector map.
func TestBrowserTemplateLabelsDoNotAliasSelector(t *testing.T) {
	t.Parallel()
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	(&AgentReconciler{Browser: brSharedConfig()}).applyBrowserDeploymentSpec(brAgent("agent-a", brAgentID, true), dep, 1, time.Now())
	dep.Spec.Template.Labels["probe"] = "x"
	if _, ok := dep.Spec.Selector.MatchLabels["probe"]; ok {
		t.Fatal("template labels alias the selector map")
	}
	if _, ok := dep.Spec.Selector.MatchLabels[LabelBrowserEgress]; ok {
		t.Fatal("the egress label leaked into the selector")
	}
}

func TestBrowserConfigValidateSharedProxy(t *testing.T) {
	t.Parallel()
	if err := brSharedConfig().Validate(); err != nil {
		t.Fatalf("shared proxy without sidecar image/port must be valid: %v", err)
	}
	bad := map[string]string{
		"https":       "https://proxy.skquad-browser.svc:8888",
		"no port":     "http://proxy.skquad-browser.svc",
		"credentials": "http://u:p@proxy.skquad-browser.svc:8888",
		"path":        "http://proxy.skquad-browser.svc:8888/x",
		"query":       "http://proxy.skquad-browser.svc:8888?a=b",
		"loopback":    "http://127.0.0.1:8888",
		"loopback v6": "http://[::1]:8888",
		"localhost":   "http://LocalHost:8888",
		"port zero":   "http://proxy:0",
		"port range":  "http://proxy:70000",
		"no host":     "http://:8888",
		"garbage":     "http://%zz",
		"opaque":      "http:proxy:8888",
	}
	for name, raw := range bad {
		cfg := brSharedConfig()
		cfg.SharedProxyURL = raw
		if cfg.Validate() == nil {
			t.Errorf("%s (%q): Validate() = nil, want an error", name, raw)
		}
	}
	ok := brSharedConfig()
	ok.SharedProxyURL = "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888/"
	if err := ok.Validate(); err != nil {
		t.Fatalf("trailing slash should be accepted: %v", err)
	}
	// Sidecar mode still needs the proxy image and port.
	legacy := brConfig()
	legacy.ProxyImage = ""
	if legacy.Validate() == nil {
		t.Fatal("sidecar mode without a proxy image must be invalid")
	}
}

func TestBrowserConfigFromEnvSharedProxy(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		EnvBrowserNamespace:      brNS,
		EnvBrowserPerAgent:       "true",
		EnvBrowserServiceImage:   "svc:1",
		EnvBrowserProxyImage:     "proxy:1",
		EnvBrowserTokenKey:       brKey,
		EnvBrowserSharedProxyURL: "  " + brSharedProxyURL + " ",
	}
	cfg, err := BrowserConfigFromEnv(func(k string) string { return base[k] })
	if err != nil || !cfg.Enabled || cfg.SharedProxyURL != brSharedProxyURL {
		t.Fatalf("shared proxy env: %+v %v", cfg.SharedProxyURL, err)
	}
	base[EnvBrowserSharedProxyURL] = "http://127.0.0.1:8888"
	cfg, err = BrowserConfigFromEnv(func(k string) string { return base[k] })
	if err == nil || cfg.Enabled || cfg.Namespace != brNS || cfg.SharedProxyURL != "" {
		t.Fatalf("invalid shared proxy URL must fail closed with the namespace kept: %+v %v", cfg.Enabled, err)
	}
}

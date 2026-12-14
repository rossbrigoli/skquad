package controller

import (
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// S-376: per-agent browser pods behind the shared browser-proxy. Since
// S-433 that is the only egress path: the per-pod sidecar is gone.

const brSharedProxyURL = "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888"

func brSharedConfig() BrowserConfig {
	cfg := brConfig()
	cfg.SharedProxyURL = brSharedProxyURL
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

// A Deployment an older operator built (proxy sidecar, loopback proxy, no
// egress label) moves to the shared proxy in place: the immutable selector
// stays byte-equal, the sidecar goes and the label comes.
func TestBrowserDeploymentSidecarToSharedInPlace(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-m", brAgentID, true)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	r := &AgentReconciler{Browser: brSharedConfig()}
	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	// Rebuild the legacy shape on top: what the S-375 operator wrote.
	dep.Spec.Template.Labels = browserPodLabels(brAgentID)
	dep.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "BROWSER_PROXY", Value: "http://127.0.0.1:8888"}}
	dep.Spec.Template.Spec.Containers = append(dep.Spec.Template.Spec.Containers, corev1.Container{
		Name: "browser-proxy", Image: "skquad/browser-proxy:old",
		Ports: []corev1.ContainerPort{{Name: "proxy", ContainerPort: 8888}},
	})
	before := dep.Spec.Selector.DeepCopy()

	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	if !reflect.DeepEqual(before, dep.Spec.Selector) {
		t.Fatalf("selector changed on the move: %v -> %v", before, dep.Spec.Selector)
	}
	cs := dep.Spec.Template.Spec.Containers
	if len(cs) != 1 || cs[0].Name != browserContainerName {
		t.Fatalf("move to the shared proxy kept %d containers", len(cs))
	}
	if dep.Spec.Template.Labels[LabelBrowserEgress] != browserEgressProxy {
		t.Fatal("move to the shared proxy did not add the egress label")
	}
	if got := browserEnv(dep)["BROWSER_PROXY"]; got != brSharedProxyURL {
		t.Fatalf("BROWSER_PROXY = %q after the move", got)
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
		// Review fix: every form that reaches the pod itself, and
		// every IP literal (the chart renders a Service DNS name).
		"unspecified":     "http://0.0.0.0:8888",
		"unspecified v6":  "http://[::]:8888",
		"short loopback":  "http://127.1:8888",
		"localhost dot":   "http://localhost.:8888",
		"sub localhost":   "http://foo.localhost:8888",
		"public ip":       "http://93.184.216.34:8888",
		"zone":            "http://[fe80::1%25eth0]:8888",
		"empty query":     "http://proxy:8888?",
		"empty fragment":  "http://proxy:8888#",
		"encoded host":    "http://pr%C3%A9xy:8888",
		"underscore host": "http://bad_host:8888",
	}
	for name, raw := range bad {
		cfg := brSharedConfig()
		cfg.SharedProxyURL = raw
		if cfg.Validate() == nil {
			t.Errorf("%s (%q): Validate() = nil, want an error", name, raw)
		}
		if _, err := canonicalSharedProxyURL(raw); err == nil {
			t.Errorf("%s (%q): canonicalSharedProxyURL accepted it", name, raw)
		}
	}
	// Review fix: Chromium drops a proxy rule with a trailing "/", so the
	// URL is canonicalised before it reaches BROWSER_PROXY, and Validate
	// refuses a non-canonical value set directly.
	for raw, want := range map[string]string{
		"http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888/": brSharedProxyURL,
		"HTTP://Skquad-Browser-Proxy.skquad-browser.svc.cluster.local:08888": brSharedProxyURL,
	} {
		got, err := canonicalSharedProxyURL(raw)
		if err != nil || got != want {
			t.Errorf("canonical(%q) = %q, %v; want %q", raw, got, err, want)
		}
		cfg := brSharedConfig()
		cfg.SharedProxyURL = raw
		if cfg.Validate() == nil {
			t.Errorf("Validate accepted the non-canonical %q", raw)
		}
	}
	// Errors never echo the input (it could carry a password).
	if _, err := canonicalSharedProxyURL("http://user:s3cret@proxy:bad"); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error must not echo the URL: %v", err)
	}
	// S-433: there is no sidecar to fall back to.
	none := brSharedConfig()
	none.SharedProxyURL = ""
	if err := none.Validate(); err == nil || !strings.Contains(err.Error(), "shared proxy URL is not set") {
		t.Fatalf("no shared proxy URL: Validate() = %v, want 'not set'", err)
	}
}

func TestBrowserConfigFromEnvSharedProxy(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		EnvBrowserNamespace:      brNS,
		EnvBrowserPerAgent:       "true",
		EnvBrowserServiceImage:   "svc:1",
		EnvBrowserTokenKey:       brKey,
		EnvBrowserSharedProxyURL: "  " + brSharedProxyURL + " ",
		// The sidecar env an S-376 chart still rendered is ignored.
		"SKQUAD_BROWSER_PROXY_IMAGE":     "proxy:1",
		"SKQUAD_BROWSER_PROXY_PORT":      "not-a-port",
		"SKQUAD_BROWSER_PROXY_RESOURCES": "{",
	}
	cfg, err := BrowserConfigFromEnv(func(k string) string { return base[k] })
	if err != nil || !cfg.Enabled || cfg.SharedProxyURL != brSharedProxyURL {
		t.Fatalf("shared proxy env: %+v %v", cfg.SharedProxyURL, err)
	}
	// The env value is canonicalised: a trailing slash would make
	// Chromium drop the proxy rule.
	base[EnvBrowserSharedProxyURL] = brSharedProxyURL + "/"
	cfg, err = BrowserConfigFromEnv(func(k string) string { return base[k] })
	if err != nil || !cfg.Enabled || cfg.SharedProxyURL != brSharedProxyURL {
		t.Fatalf("trailing slash: want the canonical URL, got %q %v", cfg.SharedProxyURL, err)
	}
	base[EnvBrowserSharedProxyURL] = "http://127.0.0.1:8888"
	cfg, err = BrowserConfigFromEnv(func(k string) string { return base[k] })
	if err == nil || cfg.Enabled || cfg.Namespace != brNS || cfg.SharedProxyURL != "" {
		t.Fatalf("invalid shared proxy URL must fail closed with the namespace kept: %+v %v", cfg.Enabled, err)
	}
	// S-433: a chart from before S-376 (sidecar env, no proxy URL) must
	// not get sidecar pods back: create stays off, cleanup keeps working.
	delete(base, EnvBrowserSharedProxyURL)
	base["SKQUAD_BROWSER_PROXY_PORT"] = "8888"
	base["SKQUAD_BROWSER_PROXY_RESOURCES"] = `{"limits":{"memory":"128Mi"}}`
	cfg, err = BrowserConfigFromEnv(func(k string) string { return base[k] })
	if err == nil || !strings.Contains(err.Error(), "shared proxy URL is not set") || cfg.Enabled || cfg.Namespace != brNS {
		t.Fatalf("no shared proxy URL must fail closed with the namespace kept: %+v %v", cfg.Enabled, err)
	}
}

package controller

// S-419 (plan item 2.6): optional sandboxed RuntimeClass for agent pods and
// per-agent browser pods.

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAgentRuntimeClassFromEnv(t *testing.T) {
	t.Parallel()
	valid := map[string]string{
		"":                "",
		"   ":             "",
		"gvisor":          "gvisor",
		"runsc":           "runsc",
		"kata-qemu":       "kata-qemu",
		" kata ":          "kata",
		"sandbox.example": "sandbox.example",
		"k8s-1":           "k8s-1",
		"0runsc":          "0runsc",
	}
	for raw, want := range valid {
		got, err := AgentRuntimeClassFromEnv(func(k string) string {
			if k == EnvAgentRuntimeClass {
				return raw
			}
			return ""
		})
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q, nil", raw, got, err, want)
		}
	}
	invalid := []string{
		"gVisor",                 // upper case
		"runsc_sandbox",          // underscore
		"-gvisor",                // leading dash
		"gvisor-",                // trailing dash
		"kata..qemu",             // empty label
		"kata/qemu",              // slash
		"kata qemu",              // inner space
		strings.Repeat("a", 254), // longer than 253
	}
	for _, raw := range invalid {
		got, err := AgentRuntimeClassFromEnv(func(k string) string {
			if k == EnvAgentRuntimeClass {
				return raw
			}
			return ""
		})
		if err == nil {
			t.Errorf("%q: got %q, want an error", raw, got)
			continue
		}
		if got != "" {
			t.Errorf("%q: an invalid value must not be returned, got %q", raw, got)
		}
		if !strings.Contains(err.Error(), EnvAgentRuntimeClass) || !strings.Contains(err.Error(), "DNS-1123") {
			t.Errorf("%q: error %q must name the env var and the rule", raw, err)
		}
	}
}

func applyRuntimeClassSpec(t *testing.T, r *AgentReconciler, deployment *appsv1.Deployment) *appsv1.Deployment {
	t.Helper()
	agent := guardTestAgent()
	if deployment == nil {
		deployment = &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: deploymentNameFor(agent), Namespace: agent.Namespace},
		}
	}
	r.applyAgentDeploymentSpec(context.TODO(), agent, deployment, nil)
	return deployment
}

func TestAgentDeploymentRuntimeClassUnsetByDefault(t *testing.T) {
	t.Parallel()
	dep := applyRuntimeClassSpec(t, &AgentReconciler{}, nil)
	if rc := dep.Spec.Template.Spec.RuntimeClassName; rc != nil {
		t.Fatalf("runtimeClassName = %q, want unset when not configured", *rc)
	}
}

func TestAgentDeploymentRuntimeClassSet(t *testing.T) {
	t.Parallel()
	dep := applyRuntimeClassSpec(t, &AgentReconciler{RuntimeClassName: "gvisor"}, nil)
	ps := dep.Spec.Template.Spec
	if ps.RuntimeClassName == nil || *ps.RuntimeClassName != "gvisor" {
		t.Fatalf("runtimeClassName = %v, want gvisor", ps.RuntimeClassName)
	}
	// The RuntimeClass changes nothing else about the pod: the netpol-guard
	// init container and the agent container's hardening stay as they are.
	base := applyRuntimeClassSpec(t, &AgentReconciler{}, nil).Spec.Template.Spec
	if len(ps.InitContainers) != len(base.InitContainers) || len(ps.Containers) != 1 {
		t.Fatalf("containers changed: init %d (want %d), main %d", len(ps.InitContainers), len(base.InitContainers), len(ps.Containers))
	}
	if ps.HostNetwork || ps.HostPID || ps.HostIPC {
		t.Fatal("agent pods must not use host namespaces")
	}
}

// Removing the setting must take agents back to the default runtime: the
// operator clears a runtimeClassName it set earlier.
func TestAgentDeploymentRuntimeClassCleared(t *testing.T) {
	t.Parallel()
	dep := applyRuntimeClassSpec(t, &AgentReconciler{RuntimeClassName: "kata"}, nil)
	if dep.Spec.Template.Spec.RuntimeClassName == nil {
		t.Fatal("precondition: runtimeClassName should be set")
	}
	dep = applyRuntimeClassSpec(t, &AgentReconciler{}, dep)
	if rc := dep.Spec.Template.Spec.RuntimeClassName; rc != nil {
		t.Fatalf("runtimeClassName = %q after the setting was removed, want unset", *rc)
	}
}

func TestBrowserDeploymentRuntimeClass(t *testing.T) {
	t.Parallel()
	agent := brAgent("agent-rc", brAgentID, true)

	r := &AgentReconciler{Browser: brConfig()}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "browser-" + brAgentID, Namespace: brNS}}
	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	if rc := dep.Spec.Template.Spec.RuntimeClassName; rc != nil {
		t.Fatalf("browser runtimeClassName = %q, want unset by default", *rc)
	}

	cfg := brConfig()
	cfg.RuntimeClassName = "gvisor"
	r = &AgentReconciler{Browser: cfg}
	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	if rc := dep.Spec.Template.Spec.RuntimeClassName; rc == nil || *rc != "gvisor" {
		t.Fatalf("browser runtimeClassName = %v, want gvisor", rc)
	}

	// The agent setting does not leak into browser pods, nor the reverse.
	r = &AgentReconciler{Browser: brConfig(), RuntimeClassName: "kata"}
	r.applyBrowserDeploymentSpec(agent, dep, 1, time.Now())
	if rc := dep.Spec.Template.Spec.RuntimeClassName; rc != nil {
		t.Fatalf("browser runtimeClassName = %q, want unset (agent setting must not apply)", *rc)
	}
	agentDep := applyRuntimeClassSpec(t, &AgentReconciler{Browser: cfg}, nil)
	if rc := agentDep.Spec.Template.Spec.RuntimeClassName; rc != nil {
		t.Fatalf("agent runtimeClassName = %q, want unset (browser setting must not apply)", *rc)
	}
}

// A browser RuntimeClass that is not a valid name disables per-agent create
// (the browser config's fail-closed path) with a reason that names it.
func TestBrowserConfigRejectsInvalidRuntimeClass(t *testing.T) {
	t.Parallel()
	cfg := brConfig()
	cfg.RuntimeClassName = "gVisor"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "RuntimeClass") {
		t.Fatalf("Validate() = %v, want a RuntimeClass error", err)
	}
	cfg.RuntimeClassName = "gvisor"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid RuntimeClass rejected: %v", err)
	}

	env := map[string]string{
		EnvBrowserNamespace:      brNS,
		EnvBrowserPerAgent:       "true",
		EnvBrowserServiceImage:   "skquad/browser-service:test",
		EnvBrowserSharedProxyURL: "http://skquad-browser-proxy.skquad-browser.svc.cluster.local:8888",
		EnvBrowserRuntimeClass:   "kata_qemu",
		EnvBrowserTokenKey:       brKey,
	}
	got, err := BrowserConfigFromEnv(func(k string) string { return env[k] })
	if err == nil || got.Enabled {
		t.Fatalf("invalid browser RuntimeClass: Enabled=%v err=%v, want disabled with an error", got.Enabled, err)
	}
	if got.Namespace != brNS {
		t.Fatalf("cleanup namespace lost: %+v", got)
	}
	env[EnvBrowserRuntimeClass] = "kata-qemu"
	got, err = BrowserConfigFromEnv(func(k string) string { return env[k] })
	if err != nil || !got.Enabled || got.RuntimeClassName != "kata-qemu" {
		t.Fatalf("valid browser RuntimeClass: %+v %v", got.RuntimeClassName, err)
	}
}

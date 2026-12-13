package main

import (
	"flag"
	"fmt"
	"os"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

const (
	testNamespace = "skquad-operator-test"
)

func TestFlagDefaults(t *testing.T) {
	cfg := &config{}
	fs := flag.NewFlagSet(testNamespace, flag.ContinueOnError)
	registerFlags(fs, cfg, newZapOptionsForTest(t))

	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse default flags: %v", err)
	}
	if cfg.metricsAddr != ":8080" {
		t.Errorf("metrics-bind-address default = %q, want :8080", cfg.metricsAddr)
	}
	if cfg.probeAddr != ":8081" {
		t.Errorf("health-probe-bind-address default = %q, want :8081", cfg.probeAddr)
	}
	if cfg.leaderElection {
		t.Error("leader-elect must default to false; a single-replica operator should not require a lease")
	}
}

func TestFlagOverrides(t *testing.T) {
	cfg := &config{}
	fs := flag.NewFlagSet(testNamespace, flag.ContinueOnError)
	registerFlags(fs, cfg, newZapOptionsForTest(t))

	args := []string{
		"-metrics-bind-address=127.0.0.1:18080",
		"-health-probe-bind-address=127.0.0.1:18081",
		"-leader-elect=true",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse overrides %v: %v", args, err)
	}
	if cfg.metricsAddr != "127.0.0.1:18080" {
		t.Errorf("metrics-bind-address = %q, want 127.0.0.1:18080", cfg.metricsAddr)
	}
	if cfg.probeAddr != "127.0.0.1:18081" {
		t.Errorf("health-probe-bind-address = %q, want 127.0.0.1:18081", cfg.probeAddr)
	}
	if !cfg.leaderElection {
		t.Error("leader-elect override not applied")
	}
}

// TestZapFlagsRegistered asserts the logging flags are wired to the same flag
// set. If they drift, `-zap-log-level` in the Deployment silently does nothing
// and operators cannot turn up verbosity during an incident.
func TestZapFlagsRegistered(t *testing.T) {
	cfg := &config{}
	fs := flag.NewFlagSet(testNamespace, flag.ContinueOnError)
	registerFlags(fs, cfg, newZapOptionsForTest(t))

	for _, name := range []string{"zap-log-level", "zap-devel"} {
		if fs.Lookup(name) == nil {
			t.Errorf("flag -%s is not registered", name)
		}
	}
	for _, name := range []string{"metrics-bind-address", "health-probe-bind-address", "leader-elect"} {
		if fs.Lookup(name) == nil {
			t.Errorf("flag -%s is not registered", name)
		}
	}
}

func TestManagerOptions(t *testing.T) {
	cfg := config{metricsAddr: "127.0.0.1:9999", probeAddr: "127.0.0.1:9998", leaderElection: true}
	opts := managerOptions(cfg)

	if opts.Scheme != scheme {
		t.Error("manager options did not use the package scheme")
	}
	if got := opts.Metrics.BindAddress; got != cfg.metricsAddr {
		t.Errorf("Metrics.BindAddress = %q, want %q", got, cfg.metricsAddr)
	}
	if opts.HealthProbeBindAddress != cfg.probeAddr {
		t.Errorf("HealthProbeBindAddress = %q, want %q", opts.HealthProbeBindAddress, cfg.probeAddr)
	}
	if !opts.LeaderElection {
		t.Error("LeaderElection not propagated")
	}
	if opts.LeaderElectionID != "skquad-operator.skquad.io" {
		t.Errorf("LeaderElectionID = %q, want skquad-operator.skquad.io", opts.LeaderElectionID)
	}
}

// TestResourceNamesScopedTypesBypassCache guards the ADR-0009 invariant: every
// type RBAC restricts via resourceNames (and Secrets, whose list/watch is
// deliberately withheld) must be in Client.Cache.DisableFor. A cached read of
// such a type starts a cluster-scoped informer that can never sync under this
// RBAC, blocking the reconcile worker forever (incident 2026-09-24: the QA
// agent's deployment never received its credential mounts).
func TestResourceNamesScopedTypesBypassCache(t *testing.T) {
	opts := managerOptions(config{})
	if opts.Client.Cache == nil {
		t.Fatal("Client.Cache must be configured with DisableFor for resourceNames-scoped types")
	}

	disabled := map[string]bool{}
	for _, obj := range opts.Client.Cache.DisableFor {
		disabled[fmt.Sprintf("%T", obj)] = true
	}

	required := []client.Object{
		&corev1.Secret{},
		&corev1.ServiceAccount{},
		&rbacv1.Role{},
		&rbacv1.RoleBinding{},
		&networkingv1.NetworkPolicy{},
		&corev1.ResourceQuota{},
		// S-375: browser Services and Pods are only readable in the
		// browser namespace.
		&corev1.Service{},
		&corev1.Pod{},
	}
	for _, obj := range required {
		if !disabled[fmt.Sprintf("%T", obj)] {
			t.Errorf("%T must be in Client.Cache.DisableFor; cached reads would demand cluster-wide list/watch that RBAC withholds", obj)
		}
	}
}

func newZapOptionsForTest(t *testing.T) *zap.Options {
	t.Helper()
	opts := zap.Options{Development: true}
	return &opts
}

// TestSchemeHasRequiredKinds guards the init() registration. A kind missing from
// the scheme does not fail at startup; it fails on the first reconcile with a
// confusing "no kind is registered" error, so assert it here instead.
func TestSchemeHasRequiredKinds(t *testing.T) {
	required := []schema.GroupVersionKind{
		{Group: skquadv1.Group, Version: skquadv1.Version, Kind: "Squad"},
		{Group: skquadv1.Group, Version: skquadv1.Version, Kind: "SquadList"},
		{Group: skquadv1.Group, Version: skquadv1.Version, Kind: "Agent"},
		{Group: skquadv1.Group, Version: skquadv1.Version, Kind: "AgentList"},
		corev1.SchemeGroupVersion.WithKind("Namespace"),
		corev1.SchemeGroupVersion.WithKind("Secret"),
		corev1.SchemeGroupVersion.WithKind("ServiceAccount"),
		corev1.SchemeGroupVersion.WithKind("ResourceQuota"),
		appsv1.SchemeGroupVersion.WithKind("Deployment"),
		networkingv1.SchemeGroupVersion.WithKind("NetworkPolicy"),
		rbacv1.SchemeGroupVersion.WithKind("Role"),
		rbacv1.SchemeGroupVersion.WithKind("RoleBinding"),
	}
	for _, gvk := range required {
		if !scheme.Recognizes(gvk) {
			t.Errorf("manager scheme does not recognize %s; reconciles will fail at runtime", gvk)
		}
	}
}

func TestEnvOrDefault(t *testing.T) {
	const key = "SKQUAD_TEST_ENV_OR_DEFAULT"
	t.Cleanup(func() { _ = os.Unsetenv(key) })

	if err := os.Setenv(key, "set-value"); err != nil {
		t.Fatalf("set env: %v", err)
	}
	if got := envOrDefault(key, "fallback"); got != "set-value" {
		t.Errorf("envOrDefault with set env = %q, want set-value", got)
	}

	// An empty value must fall back: the Helm chart renders optional overrides as
	// empty strings, and an empty ServiceAccount name would break RBAC.
	if err := os.Setenv(key, ""); err != nil {
		t.Fatalf("set env: %v", err)
	}
	if got := envOrDefault(key, "fallback"); got != "fallback" {
		t.Errorf("envOrDefault with empty env = %q, want fallback", got)
	}

	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset env: %v", err)
	}
	if got := envOrDefault(key, "fallback"); got != "fallback" {
		t.Errorf("envOrDefault with unset env = %q, want fallback", got)
	}
}

// TestAPIServerServiceAccountEnvName pins the environment variable name the Helm
// chart sets on the operator Deployment.
func TestAPIServerServiceAccountEnvName(t *testing.T) {
	if envAPIServerServiceAccount != "SKQUAD_API_SERVER_SERVICE_ACCOUNT_NAME" {
		t.Errorf("env var name = %q; the chart and operator must agree", envAPIServerServiceAccount)
	}
}

// TestAgentReconcilerFromEnvRuntimeClass pins the last link of the S-419
// wiring: SKQUAD_AGENT_RUNTIME_CLASS must reach the AgentReconciler main
// registers, unset must leave it empty, and an invalid name must fail.
func TestAgentReconcilerFromEnvRuntimeClass(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name == "SKQUAD_AGENT_RUNTIME_CLASS" {
				return value
			}
			return ""
		}
	}

	r, err := agentReconcilerFromEnv(env("gvisor"))
	if err != nil {
		t.Fatalf("agentReconcilerFromEnv(gvisor) error: %v", err)
	}
	if r.RuntimeClassName != "gvisor" {
		t.Errorf("RuntimeClassName = %q, want gvisor", r.RuntimeClassName)
	}

	r, err = agentReconcilerFromEnv(env(""))
	if err != nil {
		t.Fatalf("agentReconcilerFromEnv(unset) error: %v", err)
	}
	if r.RuntimeClassName != "" {
		t.Errorf("RuntimeClassName = %q with the env unset, want empty", r.RuntimeClassName)
	}

	if _, err := agentReconcilerFromEnv(env("Not_Valid")); err == nil {
		t.Error("agentReconcilerFromEnv(Not_Valid) = nil error, want a DNS-1123 error")
	}
}

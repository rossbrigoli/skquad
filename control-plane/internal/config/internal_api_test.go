package config

// S-359 (ADR-0021 release N): internal/metrics listener and workload
// role-map settings.

import (
	"strings"
	"testing"
)

const gatewaySA = "system:serviceaccount:skquad-system:skquad-tool-gateway"

func TestInternalListenerDefaults(t *testing.T) {
	clearEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf(loadErrFormat, err)
	}
	if cfg.InternalAddr != ":8081" || cfg.MetricsAddr != ":9091" {
		t.Fatalf("InternalAddr/MetricsAddr = %q/%q, want :8081/:9091", cfg.InternalAddr, cfg.MetricsAddr)
	}
	if cfg.InternalAudience != "" {
		t.Fatalf("InternalAudience = %q, want empty (chart renders it)", cfg.InternalAudience)
	}
	if len(cfg.InternalWorkloadRoles) != 0 {
		t.Fatalf("InternalWorkloadRoles = %v, want empty", cfg.InternalWorkloadRoles)
	}
}

func TestInternalListenerOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_INTERNAL_ADDR", "127.0.0.1:18081")
	t.Setenv("SKQUAD_METRICS_ADDR", "127.0.0.1:19091")
	t.Setenv("SKQUAD_INTERNAL_AUDIENCE", " skquad-api-server.skquad-system.svc/internal ")
	t.Setenv("SKQUAD_INTERNAL_WORKLOAD_ROLES", gatewaySA+"=gateway, system:serviceaccount:skquad-terminal:drift=drift")

	cfg, err := Load()
	if err != nil {
		t.Fatalf(loadErrFormat, err)
	}
	if cfg.InternalAddr != "127.0.0.1:18081" || cfg.MetricsAddr != "127.0.0.1:19091" {
		t.Fatalf("addrs = %q/%q", cfg.InternalAddr, cfg.MetricsAddr)
	}
	if cfg.InternalAudience != "skquad-api-server.skquad-system.svc/internal" {
		t.Fatalf("InternalAudience = %q", cfg.InternalAudience)
	}
	want := map[string]string{gatewaySA: "gateway", "system:serviceaccount:skquad-terminal:drift": "drift"}
	if len(cfg.InternalWorkloadRoles) != len(want) {
		t.Fatalf("roles = %v", cfg.InternalWorkloadRoles)
	}
	for u, r := range want {
		if cfg.InternalWorkloadRoles[u] != r {
			t.Fatalf("roles[%s] = %q, want %q", u, cfg.InternalWorkloadRoles[u], r)
		}
	}
	if got := WorkloadRolesString(cfg.InternalWorkloadRoles); got != gatewaySA+"=gateway,system:serviceaccount:skquad-terminal:drift=drift" &&
		got != "system:serviceaccount:skquad-terminal:drift=drift,"+gatewaySA+"=gateway" {
		t.Fatalf("WorkloadRolesString = %q", got)
	}
}

func TestInternalListenerAddressesMustDiffer(t *testing.T) {
	for _, tc := range []struct{ key, val string }{
		{"SKQUAD_INTERNAL_ADDR", ":8080"},
		{"SKQUAD_METRICS_ADDR", ":8081"},
		{"SKQUAD_METRICS_ADDR", ":8080"},
	} {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "different addresses") {
				t.Fatalf("Load() error = %v, want a duplicate-address error", err)
			}
		})
	}
}

func TestValidateListenersRejectsEmpty(t *testing.T) {
	c := &Config{Addr: ":8080", InternalAddr: " ", MetricsAddr: ":9091"}
	if err := c.validateListeners(); err == nil || !strings.Contains(err.Error(), "SKQUAD_INTERNAL_ADDR must not be empty") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseWorkloadRolesRejectsBadEntries(t *testing.T) {
	for name, raw := range map[string]string{
		"no role":          gatewaySA,
		"empty role":       gatewaySA + "=",
		"empty user":       "=gateway",
		"unknown role":     gatewaySA + "=admin",
		"wildcard name":    "system:serviceaccount:skquad-system:*=gateway",
		"wildcard ns":      "system:serviceaccount:*:skquad-tool-gateway=gateway",
		"group":            "system:serviceaccounts:skquad-system=gateway",
		"plain user":       "alice=gateway",
		"missing name":     "system:serviceaccount:skquad-system=gateway",
		"empty name":       "system:serviceaccount:skquad-system:=gateway",
		"upper-case ns":    "system:serviceaccount:Skquad:gw=gateway",
		"extra colon name": "system:serviceaccount:skquad-system:gw:x=gateway",
		"duplicate":        gatewaySA + "=gateway," + gatewaySA + "=drift",
		"default SA":       "system:serviceaccount:skquad-system:default=gateway",
	} {
		t.Run(name, func(t *testing.T) {
			if roles, err := ParseWorkloadRoles(raw); err == nil {
				t.Fatalf("ParseWorkloadRoles(%q) = %v, want error", raw, roles)
			}
		})
	}
}

func TestParseWorkloadRolesSkipsEmptyEntries(t *testing.T) {
	roles, err := ParseWorkloadRoles(" ," + gatewaySA + "=gateway,, ")
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) != 1 || roles[gatewaySA] != "gateway" {
		t.Fatalf("roles = %v", roles)
	}
}

func TestLoadFailsOnBadWorkloadRoles(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_INTERNAL_WORKLOAD_ROLES", "system:serviceaccount:skquad-system:*=gateway")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "wildcards") {
		t.Fatalf("Load() error = %v, want a wildcard error", err)
	}
}

// S-359: the internal audience must not be a kube-apiserver audience, or
// the gateway's projected token would also work against the Kubernetes
// API.
func TestLoadRejectsKubeAPIServerInternalAudience(t *testing.T) {
	for _, aud := range []string{"https://kubernetes.default.svc", "https://kubernetes.default.svc.cluster.local/", "K3S", "rke2"} {
		t.Run(aud, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_INTERNAL_AUDIENCE", aud)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "kube-apiserver audience") {
				t.Fatalf("Load() error = %v, want a kube-apiserver audience error", err)
			}
		})
	}
	clearEnv(t)
	t.Setenv("SKQUAD_INTERNAL_AUDIENCE", "skquad-api-server.skquad-system.svc/internal")
	if _, err := Load(); err != nil {
		t.Fatalf("Load() = %v for a unique audience", err)
	}
}

// TestLoadIgnoresRemovedLegacyInternalSettings: release N+1 deleted the
// PR-1b source-IP guard. A chart or values file that still sets its env
// vars (an older chart rendered against a newer image) must not stop the
// control plane from starting, whatever the values are, including ones
// the old validation rejected.
func TestLoadIgnoresRemovedLegacyInternalSettings(t *testing.T) {
	cases := map[string]map[string]string{
		"old valid values": {
			"SKQUAD_INTERNAL_IP_GUARD":             "enabled",
			"SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS": "5",
			"SKQUAD_INTERNAL_IP_GUARD_SELECTOR":    "app.kubernetes.io/component=tool-gateway",
		},
		"values the old validation rejected": {
			"SKQUAD_INTERNAL_IP_GUARD":             "maybe",
			"SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS": "999",
			"SKQUAD_INTERNAL_IP_GUARD_SELECTOR":    "",
		},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			// "enabled" used to require SKQUAD_K8S_ENABLED=true.
			t.Setenv("SKQUAD_K8S_ENABLED", "false")
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err != nil {
				t.Fatalf("Load() with leftover %v: %v", env, err)
			}
		})
	}
}

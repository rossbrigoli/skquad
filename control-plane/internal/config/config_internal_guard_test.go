package config

// S-359 PR-1b: internal source-IP guard settings.

import (
	"strings"
	"testing"
	"time"
)

func TestInternalIPGuardDefaults(t *testing.T) {
	clearEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf(loadErrFormat, err)
	}
	if cfg.InternalIPGuard != "" {
		t.Fatalf("InternalIPGuard = %q, want auto (empty)", cfg.InternalIPGuard)
	}
	if cfg.InternalIPGuardActive() {
		t.Fatal("guard must be off by default without Kubernetes (dev/memory mode)")
	}
	if cfg.InternalIPGuardTTL != 5*time.Second {
		t.Fatalf("InternalIPGuardTTL = %s, want 5s", cfg.InternalIPGuardTTL)
	}
	if cfg.InternalIPGuardSelector != "app.kubernetes.io/component=tool-gateway" {
		t.Fatalf("InternalIPGuardSelector = %q", cfg.InternalIPGuardSelector)
	}
}

func TestInternalIPGuardAutoOnWithKubernetes(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_K8S_ENABLED", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf(loadErrFormat, err)
	}
	if !cfg.InternalIPGuardActive() {
		t.Fatal("guard must default to enabled when Kubernetes is enabled")
	}
}

func TestInternalIPGuardExplicitModes(t *testing.T) {
	cases := []struct {
		name, mode, k8s string
		wantActive      bool
		wantErr         string
	}{
		{name: "disabled with k8s", mode: "disabled", k8s: "true", wantActive: false},
		{name: "enabled with k8s", mode: "Enabled", k8s: "true", wantActive: true},
		{name: "enabled without k8s", mode: "enabled", k8s: "false", wantErr: "requires SKQUAD_K8S_ENABLED"},
		{name: "unknown mode", mode: "maybe", k8s: "true", wantErr: "unknown SKQUAD_INTERNAL_IP_GUARD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_K8S_ENABLED", tc.k8s)
			t.Setenv("SKQUAD_INTERNAL_IP_GUARD", tc.mode)
			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf(loadErrFormat, err)
			}
			if cfg.InternalIPGuardActive() != tc.wantActive {
				t.Fatalf("active = %v, want %v", cfg.InternalIPGuardActive(), tc.wantActive)
			}
		})
	}
}

func TestInternalIPGuardTTLAndSelectorValidation(t *testing.T) {
	for _, ttl := range []string{"0", "11", "60"} {
		t.Run("ttl "+ttl, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_K8S_ENABLED", "true")
			t.Setenv("SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS", ttl)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "TTL_SECONDS") {
				t.Fatalf("err = %v, want TTL range error", err)
			}
		})
	}
	t.Run("ttl 10 accepted", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("SKQUAD_K8S_ENABLED", "true")
		t.Setenv("SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS", "10")
		t.Setenv("SKQUAD_INTERNAL_IP_GUARD_SELECTOR", "app.kubernetes.io/component=tool-gateway,app.kubernetes.io/instance=skquad")
		cfg, err := Load()
		if err != nil {
			t.Fatalf(loadErrFormat, err)
		}
		if cfg.InternalIPGuardTTL != 10*time.Second {
			t.Fatalf("ttl = %s", cfg.InternalIPGuardTTL)
		}
		if !strings.Contains(cfg.InternalIPGuardSelector, "instance=skquad") {
			t.Fatalf("selector = %q", cfg.InternalIPGuardSelector)
		}
	})
	t.Run("guard off ignores ttl", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS", "0")
		if _, err := Load(); err != nil {
			t.Fatalf("guard off must not validate its TTL: %v", err)
		}
	})
}

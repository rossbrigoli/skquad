package kube

// S-359 PR-1b: tool-gateway pod-IP lister behind the internal source-IP
// guard.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

const gatewaySelector = "app.kubernetes.io/component=tool-gateway"

func newTestPodIPLister(t *testing.T, h http.HandlerFunc) (*PodIPLister, string) {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{K8sAPIBase: server.URL, K8sNamespace: testNamespace, K8sTokenFile: tokenFile}
	l, err := NewPodIPLister(cfg, gatewaySelector)
	if err != nil {
		t.Fatal(err)
	}
	return l, tokenFile
}

func TestPodIPListerFiltersRunningNonHostNetworkPods(t *testing.T) {
	t.Parallel()

	var gotPath, gotQuery, gotAuth string
	l, _ := newTestPodIPLister(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"kind":"PodList","items":[
			{"metadata":{"name":"gw-a"},"status":{"phase":"Running","podIP":"10.42.0.5","podIPs":[{"ip":"10.42.0.5"},{"ip":"fd00::5"}]}},
			{"metadata":{"name":"gw-pending"},"status":{"phase":"Pending","podIP":"10.42.0.6"}},
			{"metadata":{"name":"gw-hostnet"},"spec":{"hostNetwork":true},"status":{"phase":"Running","podIP":"192.168.1.10"}},
			{"metadata":{"name":"gw-noip"},"status":{"phase":"Running"}}
		]}`))
	})

	ips, err := l.RunningPodIPs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"10.42.0.5": "gw-a", "fd00::5": "gw-a"}
	if len(ips) != len(want) {
		t.Fatalf("ips = %v, want %v", ips, want)
	}
	for ip, pod := range want {
		if ips[ip] != pod {
			t.Fatalf("ips[%s] = %q, want %q (all: %v)", ip, ips[ip], pod, ips)
		}
	}
	if gotPath != "/api/v1/namespaces/"+testNamespace+"/pods" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "fieldSelector=status.phase%3DRunning&labelSelector=app.kubernetes.io%2Fcomponent%3Dtool-gateway" {
		t.Fatalf("query = %q", gotQuery)
	}
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("auth = %q", gotAuth)
	}
}

func TestPodIPListerRereadsRotatedToken(t *testing.T) {
	t.Parallel()

	var gotAuth string
	l, tokenFile := newTestPodIPLister(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	if err := os.WriteFile(tokenFile, []byte("rotated-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	ips, err := l.RunningPodIPs(context.Background())
	if err != nil || len(ips) != 0 {
		t.Fatalf("ips=%v err=%v, want empty/<nil>", ips, err)
	}
	if gotAuth != "Bearer rotated-token" {
		t.Fatalf("auth = %q, want the rotated token", gotAuth)
	}
}

func TestPodIPListerErrors(t *testing.T) {
	t.Parallel()

	t.Run("forbidden is an error", func(t *testing.T) {
		l, _ := newTestPodIPLister(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
		if _, err := l.RunningPodIPs(context.Background()); err == nil {
			t.Fatal("want error on HTTP 403")
		}
	})
	t.Run("malformed body is an error", func(t *testing.T) {
		l, _ := newTestPodIPLister(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{not json`))
		})
		if _, err := l.RunningPodIPs(context.Background()); err == nil {
			t.Fatal("want decode error")
		}
	})
	t.Run("token removed is an error", func(t *testing.T) {
		l, tokenFile := newTestPodIPLister(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"items":[]}`))
		})
		if err := os.Remove(tokenFile); err != nil {
			t.Fatal(err)
		}
		if _, err := l.RunningPodIPs(context.Background()); err == nil {
			t.Fatal("want error when the token file disappears")
		}
	})
}

func TestNewPodIPListerValidation(t *testing.T) {
	t.Parallel()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(testToken), 0o600); err != nil {
		t.Fatal(err)
	}
	base := config.Config{K8sAPIBase: "https://kubernetes.default.svc", K8sNamespace: testNamespace, K8sTokenFile: tokenFile}

	if _, err := NewPodIPLister(&base, ""); err == nil {
		t.Fatal("empty selector must fail")
	}
	noNS := base
	noNS.K8sNamespace = ""
	if _, err := NewPodIPLister(&noNS, gatewaySelector); err == nil {
		t.Fatal("empty namespace must fail")
	}
	noToken := base
	noToken.K8sTokenFile = filepath.Join(t.TempDir(), "missing")
	if _, err := NewPodIPLister(&noToken, gatewaySelector); err == nil {
		t.Fatal("unreadable token must fail")
	}
	if _, err := NewPodIPLister(&base, gatewaySelector); err != nil {
		t.Fatalf("valid config: %v", err)
	}
}

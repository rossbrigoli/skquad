package kube

// S-359 (ADR-0021 release N): TokenReview client.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

const reviewedToken = "caller.jwt.token" // #nosec G101 -- test fixture

func newTestTokenReviewClient(t *testing.T, h http.HandlerFunc) (*TokenReviewClient, string) {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewTokenReviewClient(&config.Config{K8sAPIBase: server.URL + "/", K8sTokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	return c, tokenFile
}

func TestTokenReviewClientAuthenticated(t *testing.T) {
	t.Parallel()

	var gotPath, gotMethod, gotAuth string
	var gotBody tokenReviewBody
	c, _ := newTestTokenReviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotAuth = r.URL.Path, r.Method, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenReview","status":{
			"authenticated":true,
			"user":{"username":"system:serviceaccount:skquad-system:skquad-tool-gateway","uid":"u-1"},
			"audiences":["skquad-api-server.skquad-system.svc/internal"]}}`))
	})

	st, err := c.Review(context.Background(), reviewedToken, []string{"skquad-api-server.skquad-system.svc/internal"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Authenticated || st.Username != "system:serviceaccount:skquad-system:skquad-tool-gateway" || st.UID != "u-1" {
		t.Fatalf("status = %+v", st)
	}
	if len(st.Audiences) != 1 || st.Audiences[0] != "skquad-api-server.skquad-system.svc/internal" {
		t.Fatalf("audiences = %v", st.Audiences)
	}
	if gotMethod != http.MethodPost || gotPath != "/apis/authentication.k8s.io/v1/tokenreviews" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("auth = %q (the CP's own token must authenticate the review)", gotAuth)
	}
	if gotBody.Kind != "TokenReview" || gotBody.APIVersion != "authentication.k8s.io/v1" ||
		gotBody.Spec.Token != reviewedToken || len(gotBody.Spec.Audiences) != 1 {
		t.Fatalf("body = %+v", gotBody)
	}
}

func TestTokenReviewClientUnauthenticatedIsNotAnError(t *testing.T) {
	t.Parallel()

	c, _ := newTestTokenReviewClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":{"authenticated":false,"error":"token audiences don't match"}}`))
	})
	st, err := c.Review(context.Background(), reviewedToken, []string{"aud"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Authenticated || st.Error == "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestTokenReviewClientErrors(t *testing.T) {
	t.Parallel()

	for name, h := range map[string]http.HandlerFunc{
		"forbidden": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"bad json":  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{`)) },
		"no status": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{}`)) },
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newTestTokenReviewClient(t, h)
			_, err := c.Review(context.Background(), reviewedToken, []string{"aud"})
			if err == nil {
				t.Fatal("want error")
			}
			if strings.Contains(err.Error(), reviewedToken) {
				t.Fatalf("error leaks the reviewed token: %v", err)
			}
		})
	}
}

func TestTokenReviewClientTransportAndTokenFileErrors(t *testing.T) {
	t.Parallel()

	c, tokenFile := newTestTokenReviewClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Review(context.Background(), reviewedToken, nil); err == nil {
		t.Fatal("missing own token file must be an error")
	}

	dead := &TokenReviewClient{baseURL: "http://127.0.0.1:1", tokenFile: writeTempToken(t), client: http.DefaultClient}
	if _, err := dead.Review(context.Background(), reviewedToken, nil); err == nil {
		t.Fatal("transport failure must be an error")
	}
}

func TestNewTokenReviewClientNeedsTokenFile(t *testing.T) {
	t.Parallel()
	if _, err := NewTokenReviewClient(&config.Config{K8sAPIBase: "http://x", K8sTokenFile: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("want error for a missing token file")
	}
}

func TestTokenReviewClientRereadsRotatedToken(t *testing.T) {
	t.Parallel()

	var gotAuth string
	c, tokenFile := newTestTokenReviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":{"authenticated":false}}`))
	})
	if err := os.WriteFile(tokenFile, []byte("rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Review(context.Background(), reviewedToken, nil); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer rotated" {
		t.Fatalf("auth = %q, want the rotated token", gotAuth)
	}
}

func writeTempToken(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(testToken), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Package kube: TokenReview client for the S-359 internal listener
// (ADR-0021 release N).
//
// The control plane validates the projected ServiceAccount tokens that
// internal callers (the tool gateway) present on :8081 by creating a
// TokenReview (authentication.k8s.io/v1) with the install's internal
// audience. Needs the cluster-scoped `tokenreviews: create` permission
// (charts/skquad/templates/api-server-tokenreview-rbac.yaml). Same raw-
// HTTP + re-read projected-token transport as the other clients here,
// no client-go.
//
// The reviewed token is sent only to kube-apiserver in the request body.
// It is never logged, and errors never include it.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

// tokenReviewResponseCap bounds the TokenReview response body.
const tokenReviewResponseCap = 1 << 20

// TokenReviewStatus is the subset of TokenReview.status the control
// plane uses.
type TokenReviewStatus struct {
	Authenticated bool
	Username      string
	UID           string
	// Audiences is the audience set the apiserver reports the token is
	// valid for (the intersection with the requested audiences).
	Audiences []string
	// Error is the apiserver's explanation for an unauthenticated token.
	// It may be logged; it never contains the token.
	Error string
}

// TokenReviewClient creates TokenReviews against kube-apiserver.
type TokenReviewClient struct {
	baseURL   string
	tokenFile string
	client    *http.Client
}

// NewTokenReviewClient builds a client from the shared K8s connection
// config. The CP's own token file must be readable now; it is re-read
// on every review so a rotated projected token is picked up.
func NewTokenReviewClient(cfg *config.Config) (*TokenReviewClient, error) {
	if _, err := readToken(cfg.K8sTokenFile); err != nil {
		return nil, fmt.Errorf("tokenreview: %w", err)
	}
	client, err := newK8sHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	return &TokenReviewClient{
		baseURL:   strings.TrimRight(cfg.K8sAPIBase, "/"),
		tokenFile: cfg.K8sTokenFile,
		client:    client,
	}, nil
}

// readToken reads the CP's own (projected) ServiceAccount token. It is
// re-read on every call so kubelet rotation is picked up.
func readToken(path string) (string, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- operator-configured token path
	if err != nil {
		return "", fmt.Errorf("kube: read token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("kube: empty token file %s", path)
	}
	return token, nil
}

type tokenReviewBody struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Spec       tokenReviewSpec `json:"spec"`
	Status     *struct {
		Authenticated bool `json:"authenticated"`
		User          struct {
			Username string `json:"username"`
			UID      string `json:"uid"`
		} `json:"user"`
		Audiences []string `json:"audiences"`
		Error     string   `json:"error"`
	} `json:"status,omitempty"`
}

type tokenReviewSpec struct {
	Token     string   `json:"token,omitempty"`
	Audiences []string `json:"audiences,omitempty"`
}

// Review asks kube-apiserver whether token is valid for audiences. A
// non-nil error means the review itself could not be performed
// (transport, non-2xx, undecodable response): callers must fail closed
// and must not treat it as "unauthenticated". An invalid token is a nil
// error with Authenticated=false.
func (c *TokenReviewClient) Review(ctx context.Context, token string, audiences []string) (TokenReviewStatus, error) {
	own, err := readToken(c.tokenFile)
	if err != nil {
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: %w", err)
	}
	payload, err := json.Marshal(tokenReviewBody{
		APIVersion: "authentication.k8s.io/v1",
		Kind:       "TokenReview",
		Spec:       tokenReviewSpec{Token: token, Audiences: audiences},
	})
	if err != nil {
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(payload))
	if err != nil {
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+own)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: create: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: create: HTTP %d", resp.StatusCode)
	}
	var out tokenReviewBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, tokenReviewResponseCap)).Decode(&out); err != nil {
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: decode response: %w", err)
	}
	if out.Status == nil {
		return TokenReviewStatus{}, fmt.Errorf("tokenreview: response has no status")
	}
	return TokenReviewStatus{
		Authenticated: out.Status.Authenticated,
		Username:      out.Status.User.Username,
		UID:           out.Status.User.UID,
		Audiences:     out.Status.Audiences,
		Error:         out.Status.Error,
	}, nil
}

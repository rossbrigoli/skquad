// Test harness for the internal API after S-359 release N+1.
//
// The tool gateway's /internal/v1 routes (policy, credentials,
// confirmation, resource-usage) and the drift routes exist only on the
// internal listener (:8081). Tests that exercise those handlers build
// one Server with newTestServer and get a handler that routes requests
// the way the cluster does: /internal/* to the internal listener,
// everything else to the public listener. The public listener alone
// (newServer, New, NewWith*) answers 404 on /internal/v1.
//
// The internal listener authenticates the test gateway for real: a
// static TokenReviewer (testGatewayReviewer) knows exactly one token,
// testGatewayWorkloadToken, and reports it as testGatewaySA for
// testAudience. testConfig() maps testGatewaySA to the gateway role and
// testDriftSA to the drift role. The request helpers (rawCall, doRaw,
// doJSONAuth, internalCall) call setTestGatewayToken, which presents
// that token on gateway routes, so those tests act as the gateway.
// Tests of the authentication itself use the listener fixture and call
// helpers instead (internal_listener_s359_test.go).
package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
)

// testGatewayWorkloadToken stands in for the gateway's projected
// ServiceAccount token: JWT-shaped with the test audience and a far exp,
// so the authenticator's unverified pre-check passes and the review
// decides.
var testGatewayWorkloadToken = jwtWithExp(time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), "test-gateway-workload-token")

// testGatewayReviewer authenticates testGatewayWorkloadToken as the
// gateway ServiceAccount, for the test audience only. Anything else is
// unauthenticated.
type testGatewayReviewer struct{}

func (testGatewayReviewer) Review(_ context.Context, token string, audiences []string) (kube.TokenReviewStatus, error) {
	if token != testGatewayWorkloadToken || len(audiences) != 1 || audiences[0] != testAudience {
		return kube.TokenReviewStatus{Authenticated: false, Error: "unknown token"}, nil
	}
	return kube.TokenReviewStatus{Authenticated: true, Username: testGatewaySA, Audiences: []string{testAudience}}, nil
}

// testWorkloadRoles is testConfig()'s SKQUAD_INTERNAL_WORKLOAD_ROLES.
func testWorkloadRoles() map[string]string {
	return map[string]string{testGatewaySA: config.WorkloadRoleGateway, testDriftSA: config.WorkloadRoleDrift}
}

// testGatewayActor is the audit actor of a request the test gateway
// made through the internal listener.
func testGatewayActor() string {
	return fmt.Sprintf(internalCallerWorkloadFmt, config.WorkloadRoleGateway, testGatewaySA)
}

// newTestServer builds one Server and serves both of its client-facing
// listeners from one handler: /internal/* on the internal listener,
// everything else on the public one. Unless deps injects one, the
// internal listener reviews tokens with testGatewayReviewer.
func newTestServer(cfg *config.Config, store Store, deps serverDeps) http.Handler {
	if deps.tokenReviewer == nil {
		deps.tokenReviewer = testGatewayReviewer{}
	}
	h := newHandlers(cfg, store, deps)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") {
			h.Internal.ServeHTTP(w, r)
			return
		}
		h.Public.ServeHTTP(w, r)
	})
}

// driftRoutePaths are the internal routes that keep the drift runner's
// static bearer (ADR-0021 §2) instead of a workload token.
var driftRoutePaths = map[string]bool{
	"/internal/v1/drift-reports":      true,
	"/internal/v1/artifact-resources": true,
}

// setTestGatewayToken makes req a call from the test gateway: on a
// gateway route under /internal/v1 it sets Authorization to the test
// gateway's workload token, replacing any user credential a test passed
// (those routes never read user credentials). Drift routes keep the
// test's own Authorization (their bearer). Other paths are untouched.
func setTestGatewayToken(req *http.Request) {
	if !strings.HasPrefix(req.URL.Path, "/internal/v1/") || driftRoutePaths[req.URL.Path] {
		return
	}
	req.Header.Set("Authorization", "Bearer "+testGatewayWorkloadToken)
}

// S-359 (ADR-0021): the control plane's three listeners.
//
//	| listener | default | serves                                        |
//	|----------|---------|-----------------------------------------------|
//	| public   | :8080   | /healthz, /api/v1/*                           |
//	| internal | :8081   | /healthz, /internal/v1/*, /internal/v1/whoami |
//	| metrics  | :9091   | /metrics                                      |
//
// The internal listener authenticates gateway routes with projected
// ServiceAccount tokens only (workload_auth.go): it never reads the
// shared X-Skquad-Internal-Token. The drift routes keep their static
// bearer (requireDriftIngestToken, ADR-0021 §2). Release N+1 removed
// the legacy copies of these routes, the source-IP guard and the
// inbound shared-token check from the public listener, and /metrics
// from it: there /internal/v1/* and /metrics answer 404.
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/grantlint"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
)

// Handlers are the per-listener HTTP handlers of one control plane.
type Handlers struct {
	Public   http.Handler // SKQUAD_ADDR (:8080)
	Internal http.Handler // SKQUAD_INTERNAL_ADDR (:8081)
	Metrics  http.Handler // SKQUAD_METRICS_ADDR (:9091)
}

// NewHandlersWithGrantLinting is the production constructor: the same
// dependency set as NewWithGrantLinting, returning all three listeners'
// handlers backed by one Server.
func NewHandlersWithGrantLinting(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, crWriter CRWriter, providerKeys ProviderKeyStore) Handlers {
	return newHandlers(cfg, store, serverDeps{oidcAuth: oidcAuth, crWriter: crWriter, providerKeys: providerKeys, grantLinter: grantlint.LintChange})
}

func newHandlers(cfg *config.Config, store Store, deps serverDeps) Handlers {
	s := buildServer(cfg, store, deps)
	return Handlers{Public: s.publicRouter(), Internal: s.internalRouter(), Metrics: metricsRouter()}
}

// metricsHandler serves the control-plane Prometheus registry.
func metricsHandler() http.Handler {
	return promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{})
}

// metricsRouter is the metrics listener: /metrics only.
func metricsRouter() http.Handler {
	r := chi.NewRouter()
	r.Handle("/metrics", metricsHandler())
	return r
}

// internalRouter is the internal listener. EVERY route except /healthz
// declares its guard here; TestInternalRouterEveryRouteIsGuarded walks
// this router and fails on a route that answers without credentials.
func (s *Server) internalRouter() http.Handler {
	gateway := s.requireWorkloadRole(config.WorkloadRoleGateway)
	r := chi.NewRouter()
	r.Get("/healthz", s.health)
	r.Route("/internal/v1", func(r chi.Router) {
		// Any configured workload role may ask who it is.
		r.With(s.requireWorkloadRole(config.WorkloadRoleGateway, config.WorkloadRoleDrift)).Get("/whoami", s.internalWhoami)

		// Tool gateway (role gateway).
		r.With(gateway).Get("/policy", s.internalPolicy)
		r.With(gateway).Get("/credentials", s.internalCredentials)
		r.With(gateway).Post("/confirmation/check", s.confirmationCheckHandler)
		r.With(gateway).Post("/confirmation/consume", s.confirmationConsumeHandler)
		r.With(gateway).Post("/resource-usage", s.ingestResourceUsage)

		// Terminal drift runner: static bearer for now (ADR-0021 §2).
		r.With(s.requireDriftIngestToken).Post("/drift-reports", s.handleDriftIngest)
		r.With(s.requireDriftIngestToken).Get("/artifact-resources", s.listDriftArtifactResources)
	})
	return r
}

// Audit/caller description of an /internal/v1 request that reached a
// handler without passing requireWorkloadRole (unit tests calling a
// handler directly). Production internal routes always pass the guard,
// which records the authenticated ServiceAccount instead.
const internalCallerUnauthenticated = "internal caller (no workload identity)"

// internalCaller records how an /internal/v1 request was admitted, for
// audit rows (S-359: audit the real caller, never a claimed identity).
type internalCaller struct {
	actor      string // internalCallerWorkloadFmt, or internalCallerUnauthenticated
	remoteAddr string // r.RemoteAddr as seen by the server
	// workload / role: the TokenReview-authenticated ServiceAccount
	// username and its role.
	workload string
	role     string
}

type internalCallerKey struct{}

// internalCallerFrom returns the admission record for r.
func internalCallerFrom(r *http.Request) internalCaller {
	if c, ok := r.Context().Value(internalCallerKey{}).(internalCaller); ok {
		return c
	}
	return internalCaller{actor: internalCallerUnauthenticated, remoteAddr: r.RemoteAddr}
}

// S-359 (ADR-0021 release N): the control plane's three listeners.
//
//	| listener | default | serves                                           |
//	|----------|---------|--------------------------------------------------|
//	| public   | :8080   | /healthz, /api/v1/*; legacy /metrics and legacy  |
//	|          |         | /internal/v1/* until release N+1                 |
//	| internal | :8081   | /healthz, /internal/v1/*, /internal/v1/whoami    |
//	| metrics  | :9091   | /metrics                                         |
//
// The internal listener authenticates gateway routes with projected
// ServiceAccount tokens only (workload_auth.go): it never reads the
// shared X-Skquad-Internal-Token and has no source-IP guard. The drift
// routes keep their static bearer (requireDriftIngestToken), as on the
// public listener (ADR-0021 §2). The handlers are the same functions as
// on the public listener, so the PR-1 grant checks apply identically.
package httpapi

import (
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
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

		// Tool gateway (role gateway). Same handlers as the legacy routes.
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

// countLegacyInternal counts every request to the legacy /internal/v1
// routes on the public listener (metrics.InternalLegacyRequests). It is
// the outermost middleware of that group, so rejected requests count
// too.
func countLegacyInternal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		route := "other"
		if rc := chi.RouteContext(r.Context()); rc != nil {
			if p := rc.RoutePattern(); slices.Contains(metrics.InternalLegacyRoutes, p) {
				route = p
			}
		}
		metrics.InternalLegacyRequests.WithLabelValues(route, legacyOutcome(ww.Status())).Inc()
	})
}

func legacyOutcome(status int) string {
	switch {
	case status == 0 || status < 400:
		return "served"
	case status == http.StatusUnauthorized:
		return "unauthenticated"
	case status == http.StatusForbidden:
		return "forbidden"
	case status < 500:
		return "client_error"
	default:
		return "server_error"
	}
}

// Package metrics holds the control-plane's Prometheus registry and the
// shared metric definitions (S-203 WP3-R3, plan WI-9).
//
// The control-plane previously exposed no metrics plumbing; this package
// is the minimal registry described in the remediation plan, served at
// GET /metrics on the main HTTP router (internal trust class — same
// reachability assumptions as /healthz; do not route it through the
// public ingress).
//
// Budget enforcement metrics are the observability half of the
// fail-closed posture: a money control that fails closed without
// counters fails mysteriously. See docs/adr/0017-budget-admission-
// control.md for what each series means operationally.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Registry is the control-plane's Prometheus registry. The HTTP layer
// exposes it at /metrics; instrumentation code registers collectors
// here via init() below.
var Registry = prometheus.NewRegistry()

// Budget enforcement series (S-203 WP3-R3 / plan WI-9).
//
// Label vocabularies:
//   - source: "user" | "platform" (the two block sources); "unknown"
//     is used only where the source cannot be resolved at low cost.
//   - site (rejections): "send" | "wake" | "chokepoint".
//   - site (check errors): "admission" (control-plane start paths) |
//     "crsync" (outbox worker CR apply / idle-timeout override).
var (
	// BudgetBlocksCreated counts newly created budget blocks
	// (transitions into blocked, per source). Each block is a hard
	// stop at turn granularity for every agent of the affected users.
	BudgetBlocksCreated = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "budget_blocks_created_total",
		Help: "New budget blocks created, by source (user|platform). A block stops the affected users' agents at end of the current turn.",
	}, []string{"source"})

	// TurnsRejectedBudget counts confirmed-block refusals of a turn
	// start at each rejection site. Verification failures are NOT
	// counted here — they are counted by BudgetCheckErrors (a rejected
	// turn whose cause is an outage belongs to the error series).
	TurnsRejectedBudget = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "turns_rejected_budget_total",
		Help: "Turn starts refused for a confirmed budget block, by source (user|platform|unknown) and site (send|wake|chokepoint).",
	}, []string{"source", "site"})

	// BudgetCheckErrors counts budget-check failures at both
	// fail-closed sites. Sustained non-zero means users are being
	// blocked by a system outage, not by their budget — page-worthy.
	BudgetCheckErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "budget_check_errors_total",
		Help: "Budget check failures, by site (admission|crsync). Both sites fail closed; sustained non-zero = outage-driven blocking, not budget exhaustion.",
	}, []string{"site"})

	// BudgetOverrunDollars observes the accepted overrun (spend beyond
	// the cap at block creation) in USD. Overrun is a bounded trade —
	// cap + one turn's cost — reported, never prevented or clamped.
	BudgetOverrunDollars = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "budget_overrun_dollars",
		Help:    "Accepted overrun beyond the cap at block creation, USD, by source (user|platform). Reported, never prevented.",
		Buckets: []float64{0.5, 1, 2.5, 5, 10, 25, 50, 100, 250, 1000},
	}, []string{"source"})

	// BudgetFanoutRemirrorDuration times the block/resume fan-out
	// (remirrorUserAgents: re-enqueue CR upserts across every squad
	// the user owns). Long tails here mean enforcement latency after a
	// budget change.
	BudgetFanoutRemirrorDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "budget_fanout_remirror_duration_seconds",
		Help:    "Duration of the block/resume CR fan-out (remirrorUserAgents) across a user's squads.",
		Buckets: prometheus.DefBuckets,
	})
)

// S-359 PR-1b: legacy source-IP guard on the /internal/v1 routes.
//
// Label vocabularies:
//   - decision: "allowed" | "denied".
//   - reason (allowed): "gateway_pod".
//   - reason (denied): "not_gateway_pod" (source IP not in the
//     tool-gateway pod set), "list_error" (pod list failed — fail
//     closed), "empty_set" (no Running gateway pod), "bad_remote_addr".
//
// A sustained denied{reason="list_error"} means the guard is blocking
// the gateway because the control plane cannot list pods (RBAC or
// apiserver outage) — every governed call fails closed meanwhile.
var InternalIPGuardDecisions = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "internal_ip_guard_decisions_total",
	Help: "Source-IP guard decisions on /internal/v1 (S-359 PR-1b), by decision (allowed|denied) and reason.",
}, []string{"decision", "reason"})

// InternalIPGuardReasons maps every decision to its finite reason
// vocabulary (pre-initialized at zero, same rationale as the budget
// series below).
var InternalIPGuardReasons = map[string][]string{
	"allowed": {"gateway_pod"},
	"denied":  {"not_gateway_pod", "list_error", "empty_set", "bad_remote_addr"},
}

// S-359 PR-1c: interim internal-token check on the gateway-facing
// /internal/v1 routes (X-Skquad-Internal-Token). Runs before the
// source-IP guard, independent of it.
//
// decision vocabulary: "allowed" | "missing" (no header) | "invalid"
// (wrong token) | "unconfigured" (the CP has no token: fail closed, 503).
//
// Any sustained "missing"/"invalid" from a gateway pod means the gateway
// does not send the token (rollout order: gateway first). "invalid" from
// elsewhere is someone guessing. "unconfigured" means every governed
// call is failing: set SKQUAD_GATEWAY_INTERNAL_TOKEN on the api-server.
// ADR-0021 PR-2 deletes this check together with the metric.
var InternalTokenDecisions = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "internal_token_decisions_total",
	Help: "Internal-token decisions on /internal/v1 (S-359 PR-1c), by decision (allowed|missing|invalid|unconfigured).",
}, []string{"decision"})

// InternalTokenDecisionValues is the finite decision vocabulary
// (pre-initialized at zero).
var InternalTokenDecisionValues = []string{"allowed", "missing", "invalid", "unconfigured"}

// S-359 (ADR-0021 release N): legacy-hit counter on the /internal/v1
// routes still served on the public listener (:8080). Every request to
// those routes is counted, whatever the outcome, so the release N soak
// can show that nothing uses them any more before release N+1 deletes
// them. Alert (k3s-cluster prometheus-rules-skquad): after the gateway
// cut-over, any increase is a caller that was missed.
//
// route: the matched legacy route pattern (InternalLegacyRoutes) or
// "other" (no route matched under /internal/v1).
// outcome: "served" (<400), "unauthenticated" (401), "forbidden" (403),
// "client_error" (other 4xx), "server_error" (5xx).
var InternalLegacyRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "internal_legacy_requests_total",
	Help: "Requests to the legacy /internal/v1 routes on the public listener (:8080; S-359 release N), by route and outcome. Must stay at 0 before release N+1 removes them.",
}, []string{"route", "outcome"})

// InternalLegacyRoutes is the finite route vocabulary of
// InternalLegacyRequests (pre-initialized at zero).
var InternalLegacyRoutes = []string{
	"/internal/v1/policy",
	"/internal/v1/credentials",
	"/internal/v1/confirmation/check",
	"/internal/v1/confirmation/consume",
	"/internal/v1/resource-usage",
	"/internal/v1/drift-reports",
	"/internal/v1/artifact-resources",
	"other",
}

// InternalLegacyOutcomes is the finite outcome vocabulary.
var InternalLegacyOutcomes = []string{"served", "unauthenticated", "forbidden", "client_error", "server_error"}

// S-359 (ADR-0021 release N): workload-identity decisions on the
// internal listener (:8081).
//
// decision: "allowed"; "missing" (no bearer); "invalid" (TokenReview
// says unauthenticated, wrong audience, or the token is malformed);
// "forbidden" (authenticated but the ServiceAccount has no role, or not
// the route's role); "unavailable" (TokenReview failed: fail closed,
// 503); "unconfigured" (no audience or no TokenReview client: 503).
//
// Sustained "unavailable" means kube-apiserver is unreachable from the
// CP for longer than the cache TTL: governed tool calls are failing.
var InternalWorkloadAuthDecisions = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "internal_workload_auth_decisions_total",
	Help: "Workload-identity decisions on the internal listener (S-359 release N), by decision (allowed|missing|invalid|forbidden|unavailable|unconfigured).",
}, []string{"decision"})

// InternalWorkloadAuthDecisionValues is the finite decision vocabulary.
var InternalWorkloadAuthDecisionValues = []string{"allowed", "missing", "invalid", "forbidden", "unavailable", "unconfigured"}

// InternalTokenReviews counts TokenReview calls by result (cache misses
// only; cache hits never reach kube-apiserver).
//
// result: "authenticated" | "unauthenticated" | "error" | "throttled"
// (the per-source or global TokenReview rate limit refused the review:
// no apiserver call was made and the caller got 503).
var InternalTokenReviews = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "internal_tokenreviews_total",
	Help: "TokenReview requests made by the control plane for the internal listener (S-359 release N), by result (authenticated|unauthenticated|error|throttled; throttled = refused by the rate limit, no apiserver call).",
}, []string{"result"})

// InternalTokenReviewResults is the finite result vocabulary.
var InternalTokenReviewResults = []string{"authenticated", "unauthenticated", "error", "throttled"}

// InitBudgetSeries pre-initializes every known label combination of
// the four budget counters/histograms at zero (S-323).
//
// client_golang omits a Vec family from /metrics while it has no
// children, so a freshly started control-plane would expose NO budget
// series until the first event. Alert rules such as
// BudgetCheckErrorsSustained then cannot distinguish "no errors
// happened" (healthy) from "the endpoint is down / never emitted"
// (blind). Materializing the series at 0 at process start makes
// absent() mean "scrape broken" and "== 0" mean "quiet".
//
// The label combinations below are the finite vocabulary actually used
// by call sites in internal/httpapi and internal/kube (grep for
// WithLabelValues on these metrics): source is user|platform
// (unknown only appears on rejections when the source chain cannot be
// resolved), rejection sites are send|wake|chokepoint, check-error
// sites are admission|crsync. No other combinations are emitted
// today; if new sites/sources are added, extend this list.
func InitBudgetSeries() {
	// Counters: Add(0) creates the child without changing its value.
	for _, source := range []string{"user", "platform"} {
		BudgetBlocksCreated.WithLabelValues(source).Add(0)
		BudgetOverrunDollars.WithLabelValues(source) // histogram child exists at count=0
	}
	for _, source := range []string{"user", "platform", "unknown"} {
		for _, site := range []string{"send", "wake", "chokepoint"} {
			TurnsRejectedBudget.WithLabelValues(source, site).Add(0)
		}
	}
	for _, site := range []string{"admission", "crsync"} {
		BudgetCheckErrors.WithLabelValues(site).Add(0)
	}
}

// OutboxStaleUpsertsConverted counts Kubernetes outbox upserts whose
// squad or agent row was already gone, which the worker applied as a
// delete instead (S-377). Each one is an Agent or Squad CR that would
// otherwise have been left orphaned.
var OutboxStaleUpsertsConverted = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "outbox_stale_upserts_converted_total",
	Help: "Kubernetes outbox upserts applied as deletes because the squad/agent row was gone, by aggregate (squad|agent).",
}, []string{"aggregate"})

func init() {
	Registry.MustRegister(
		OutboxStaleUpsertsConverted,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		BudgetBlocksCreated,
		TurnsRejectedBudget,
		BudgetCheckErrors,
		BudgetOverrunDollars,
		BudgetFanoutRemirrorDuration,
		InternalIPGuardDecisions,
		InternalTokenDecisions,
		InternalLegacyRequests,
		InternalWorkloadAuthDecisions,
		InternalTokenReviews,
	)
	InitBudgetSeries()
	for _, aggregate := range []string{"squad", "agent"} {
		OutboxStaleUpsertsConverted.WithLabelValues(aggregate).Add(0)
	}
	for decision, reasons := range InternalIPGuardReasons {
		for _, reason := range reasons {
			InternalIPGuardDecisions.WithLabelValues(decision, reason).Add(0)
		}
	}
	for _, decision := range InternalTokenDecisionValues {
		InternalTokenDecisions.WithLabelValues(decision).Add(0)
	}
	for _, route := range InternalLegacyRoutes {
		for _, outcome := range InternalLegacyOutcomes {
			InternalLegacyRequests.WithLabelValues(route, outcome).Add(0)
		}
	}
	for _, decision := range InternalWorkloadAuthDecisionValues {
		InternalWorkloadAuthDecisions.WithLabelValues(decision).Add(0)
	}
	for _, result := range InternalTokenReviewResults {
		InternalTokenReviews.WithLabelValues(result).Add(0)
	}
}

package metrics

// S-323: the budget Vec families must be present in /metrics at 0 from
// process start, so alerting can tell "no events" (series == 0) apart
// from "endpoint down / never emitted" (series absent). This test runs
// in a fresh process that has emitted no budget events, scrapes the
// promhttp handler, and asserts every known series is present at 0.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
)

func TestBudgetSeriesPreinitializedAtZero(t *testing.T) {
	// Sanity: nothing in this test binary has incremented the budget
	// metrics before this point; the init() in metrics.go must have
	// materialized the series instead.
	srv := httptest.NewServer(promhttp.HandlerFor(Registry, promhttp.HandlerOpts{}))
	defer srv.Close()

	resp, err := http.Get(srv.URL) //nolint:noctx // local test server
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	text := string(body)

	// family{labels} value
	line := func(family, labels string) *regexp.Regexp {
		return regexp.MustCompile("(?m)^" + family + "\\{" + labels + "\\} 0(\\.0+)?$")
	}

	known := []struct{ family, labels string }{
		{`budget_blocks_created_total`, `source="user"`},
		{`budget_blocks_created_total`, `source="platform"`},
		{`turns_rejected_budget_total`, `site="send",source="user"`},
		{`turns_rejected_budget_total`, `site="wake",source="user"`},
		{`turns_rejected_budget_total`, `site="chokepoint",source="user"`},
		{`turns_rejected_budget_total`, `site="send",source="platform"`},
		{`turns_rejected_budget_total`, `site="wake",source="platform"`},
		{`turns_rejected_budget_total`, `site="chokepoint",source="platform"`},
		{`turns_rejected_budget_total`, `site="send",source="unknown"`},
		{`turns_rejected_budget_total`, `site="wake",source="unknown"`},
		{`turns_rejected_budget_total`, `site="chokepoint",source="unknown"`},
		{`budget_check_errors_total`, `site="admission"`},
		{`budget_check_errors_total`, `site="crsync"`},
		// S-359 PR-1b guard decisions.
		{`internal_ip_guard_decisions_total`, `decision="allowed",reason="gateway_pod"`},
		{`internal_ip_guard_decisions_total`, `decision="denied",reason="not_gateway_pod"`},
		{`internal_ip_guard_decisions_total`, `decision="denied",reason="list_error"`},
		{`internal_ip_guard_decisions_total`, `decision="denied",reason="empty_set"`},
		{`internal_ip_guard_decisions_total`, `decision="denied",reason="bad_remote_addr"`},
		// S-359 PR-1c internal-token decisions.
		{`internal_token_decisions_total`, `decision="allowed"`},
		{`internal_token_decisions_total`, `decision="missing"`},
		{`internal_token_decisions_total`, `decision="invalid"`},
		{`internal_token_decisions_total`, `decision="unconfigured"`},
		// S-359 release N: legacy-hit counter, workload auth, TokenReview.
		{`internal_legacy_requests_total`, `outcome="served",route="/internal/v1/policy"`},
		{`internal_legacy_requests_total`, `outcome="unauthenticated",route="/internal/v1/credentials"`},
		{`internal_legacy_requests_total`, `outcome="server_error",route="/internal/v1/drift-reports"`},
		{`internal_legacy_requests_total`, `outcome="client_error",route="other"`},
		{`internal_workload_auth_decisions_total`, `decision="allowed"`},
		{`internal_workload_auth_decisions_total`, `decision="unavailable"`},
		{`internal_tokenreviews_total`, `result="error"`},
		{`internal_tokenreviews_total`, `result="throttled"`},
	}
	for _, route := range InternalLegacyRoutes {
		for _, outcome := range InternalLegacyOutcomes {
			known = append(known, struct{ family, labels string }{
				`internal_legacy_requests_total`, `outcome="` + outcome + `",route="` + regexp.QuoteMeta(route) + `"`,
			})
		}
	}
	for _, d := range InternalWorkloadAuthDecisionValues {
		known = append(known, struct{ family, labels string }{`internal_workload_auth_decisions_total`, `decision="` + d + `"`})
	}
	for _, k := range known {
		require.Regexp(t, line(k.family, k.labels), text,
			"series %s{%s} must exist at 0 before any event", k.family, k.labels)
	}

	// Histogram: the pre-initialized children must expose their
	// _count series at 0 (a histogram child with no observations).
	for _, source := range []string{"user", "platform"} {
		require.Regexp(t, line(`budget_overrun_dollars_count`, `source="`+source+`"`), text,
			"histogram budget_overrun_dollars_count{source=%q} must exist at 0", source)
	}
}

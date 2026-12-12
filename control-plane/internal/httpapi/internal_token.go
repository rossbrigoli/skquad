// S-359 PR-1c: interim internal token on the gateway-facing
// /internal/v1 routes.
//
// Why the source-IP guard (internal_ip_guard.go) is not enough: the
// guard admits any request whose TCP source is a tool-gateway pod. The
// gateway's own drivers (web fetch, REST, MCP) make outbound HTTP
// requests on an agent's behalf, from that same pod IP. An agent with a
// private-network web grant could ask the gateway to fetch
// http://<api-server>/internal/v1/credentials?resource=R&agent=B; the
// guard would admit it, and agent= is not bound to the caller, so the
// agent could read another agent's BYO secret (confused deputy). The
// token closes that path: the gateway sends it only from its CP
// clients (policy, credentials, confirmation, usage), never through a
// driver, and an agent never sees it.
//
// Rules:
//   - Header X-Skquad-Internal-Token, compared in constant time
//     (sha256 digests through crypto/subtle, so the length does not
//     leak either) against SKQUAD_GATEWAY_INTERNAL_TOKEN. Missing or
//     wrong ⇒ 401 internal_token_invalid. The token is never logged or
//     echoed.
//   - No token configured on the CP ⇒ 503 internal_auth_unconfigured on
//     every guarded route (fail closed), logged once at startup.
//   - INDEPENDENT of the source-IP guard: SKQUAD_INTERNAL_IP_GUARD=
//     disabled, dev/memory mode or a missing pod lister never turn this
//     check off. It runs first (outermost) on the guarded group, so a
//     caller without the token never triggers a gateway pod list.
//
// Interim: ADR-0021 PR-2 (projected ServiceAccount token + TokenReview)
// DELETES this token path. There is no dual acceptance after PR-2: the
// CP will not accept the shared token as an alternative to the SA token.
package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
)

// internalTokenHeader carries the interim internal token on
// gateway→CP /internal/v1 calls. Same header the CP sends to the
// gateway's MCP enumerate endpoint (mcpInternalAuthHeader).
const internalTokenHeader = "X-Skquad-Internal-Token" // #nosec G101 -- HTTP header name, not a credential

// internalTokenCheck holds the sha256 of the configured token; the raw
// token is not kept on the Server.
type internalTokenCheck struct {
	configured bool
	digest     [sha256.Size]byte
}

func newInternalTokenCheck(token string) internalTokenCheck {
	token = strings.TrimSpace(token)
	if token == "" {
		return internalTokenCheck{}
	}
	return internalTokenCheck{configured: true, digest: sha256.Sum256([]byte(token))}
}

// decide returns the metrics decision for a presented header value.
func (c internalTokenCheck) decide(presented string) string {
	switch {
	case !c.configured:
		return "unconfigured"
	case presented == "":
		return "missing"
	}
	got := sha256.Sum256([]byte(presented))
	if subtle.ConstantTimeCompare(got[:], c.digest[:]) != 1 {
		return "invalid"
	}
	return "allowed"
}

// requireInternalToken is the PR-1c middleware on every gateway-facing
// /internal/v1 route. It never consults s.internalGuard.
func (s *Server) requireInternalToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decision := s.internalToken.decide(r.Header.Get(internalTokenHeader))
		metrics.InternalTokenDecisions.WithLabelValues(decision).Inc()
		switch decision {
		case "allowed":
			next.ServeHTTP(w, r)
		case "unconfigured":
			writeError(w, http.StatusServiceUnavailable, "internal_auth_unconfigured",
				"internal API authentication is not configured on the control plane")
		default:
			// Rate-limited: a deputy loop through the gateway must not be able
			// to flood the log. The counter above records every rejection.
			if suppressed, ok := internalTokenRejectLog.allow(time.Now()); ok {
				slog.Warn("internal token rejected",
					"remote_addr", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "reason", decision,
					"suppressed_since_last", suppressed)
			}
			writeError(w, http.StatusUnauthorized, "internal_token_invalid", "missing or invalid internal token")
		}
	})
}

// internalTokenWarnOnce keeps the "no token" startup error to one line
// per process (newServer runs many times in tests).
var internalTokenWarnOnce sync.Once

// resolveInternalToken builds the token check for newServer and logs
// loudly when the CP has none (every guarded route will answer 503).
func resolveInternalToken(cfg *config.Config) internalTokenCheck {
	var token string
	if cfg != nil {
		token = cfg.GatewayInternalToken
	}
	check := newInternalTokenCheck(token)
	if !check.configured {
		internalTokenWarnOnce.Do(func() {
			slog.Error("S-359: SKQUAD_GATEWAY_INTERNAL_TOKEN is not set — every gateway-facing /internal/v1 route answers 503 internal_auth_unconfigured, so every governed tool call fails closed. Set the same token on the api-server and the tool-gateway.")
		})
	}
	return check
}

// rejectLogLimiter allows one log line per interval and counts the rest.
type rejectLogLimiter struct {
	mu         sync.Mutex
	interval   time.Duration
	last       time.Time
	suppressed int
}

var internalTokenRejectLog = &rejectLogLimiter{interval: 10 * time.Second}

// allow reports whether to log now and how many lines were suppressed
// since the last one that was logged.
func (l *rejectLogLimiter) allow(now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.last.IsZero() && now.Sub(l.last) < l.interval {
		l.suppressed++
		return 0, false
	}
	n := l.suppressed
	l.last, l.suppressed = now, 0
	return n, true
}

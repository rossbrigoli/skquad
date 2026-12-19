// S-359 (ADR-0021 release N): workload identity on the internal
// listener (:8081).
//
// Internal callers (the tool gateway) present a projected
// ServiceAccount token whose audience is unique to the install
// (cfg.InternalAudience, default "<api>.<ns>.svc/internal").
// kube-apiserver itself rejects that audience, so the token is useless
// against the Kubernetes API. The CP validates it with a TokenReview and
// maps the authenticated ServiceAccount username to a role through an
// exact-match table (cfg.InternalWorkloadRoles; no wildcards).
//
// Rules (ADR-0021 §2):
//   - The cache key is sha256(token); the token itself is never stored,
//     logged or echoed.
//   - Before any TokenReview, the unverified JWT payload must carry an
//     exp that is not long past and an aud that contains the configured
//     audience. A projected token always does. This check can only
//     reject (401), never authenticate: TokenReview still decides.
//   - Positive results are cached for at most workloadPositiveTTL (60s)
//     and never past the token's own exp (read from the same unverified
//     payload: it only shortens the cache).
//   - Negative results (unauthenticated, audience missing from the
//     review's status) are cached for workloadNegativeTTL (5s) in their
//     own, smaller cache that evicts its oldest entry when full, so a
//     flood of junk tokens can never keep a positive result out.
//   - Concurrent misses for the same token share one TokenReview
//     (singleflight, keyed by the token's hash), run on a context
//     detached from any one request.
//   - TokenReviews for cache misses are rate limited per source IP and
//     globally, so an unauthenticated caller cannot turn the listener
//     into a TokenReview flood against kube-apiserver. Over the limit
//     the caller gets 503 without a TokenReview; cached results are
//     still served.
//   - TokenReview errors fail closed with 503 and are never cached.
//   - The shared X-Skquad-Internal-Token is NEVER accepted here: the
//     only credential this guard reads is Authorization: Bearer, and it
//     is validated only by TokenReview. No route accepts both.
package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/singleflight"

	"github.com/skquad-ai/skquad/control-plane/internal/config"
	"github.com/skquad-ai/skquad/control-plane/internal/kube"
	"github.com/skquad-ai/skquad/control-plane/internal/metrics"
)

const (
	workloadPositiveTTL = 60 * time.Second
	workloadNegativeTTL = 5 * time.Second
	// workloadReviewTimeout bounds one TokenReview.
	workloadReviewTimeout = 5 * time.Second
	// workloadMaxTokenBytes rejects absurd bearer values without a
	// TokenReview (projected tokens are ~1 KiB).
	workloadMaxTokenBytes = 16 << 10
	// workloadExpLeeway: a token whose unverified exp is further in the
	// past than this is rejected without a TokenReview (clock skew
	// allowance; the kubelet rotates projected tokens long before exp).
	workloadExpLeeway = 60 * time.Second
	// workloadPositiveCacheMax bounds the positive cache. When full,
	// expired entries are swept; if it is still full the new result is
	// not cached. Only tokens TokenReview authenticated for the
	// configured audience land here.
	workloadPositiveCacheMax = 4096
	// workloadNegativeCacheMax bounds the negative cache, which evicts
	// its oldest entry when full.
	workloadNegativeCacheMax = 1024

	// TokenReview budget for cache misses: a token bucket per source IP
	// and one shared by all sources. A gateway pod needs about one
	// review a minute (60s positive TTL, token rotation).
	workloadReviewRate       = 20.0 // per second, all sources
	workloadReviewBurst      = 40.0
	workloadSourceReviewRate = 1.0 // per second, per source IP
	workloadSourceBurst      = 10.0
	// workloadSourcesMax bounds the per-source table. Sources beyond it
	// are limited by the global bucket only.
	workloadSourcesMax = 1024

	codeWorkloadTokenMissing  = "workload_token_missing"
	codeWorkloadTokenInvalid  = "workload_token_invalid"
	codeWorkloadForbidden     = "workload_not_authorized"
	codeWorkloadUnavailable   = "internal_auth_unavailable"
	codeWorkloadUnconfigured  = "internal_auth_unconfigured"
	internalCallerWorkloadFmt = "%s (serviceaccount %s, tokenreview)"
)

var (
	// errWorkloadUnauthenticated: TokenReview says the token is not
	// valid for the audience (or it is malformed). 401.
	errWorkloadUnauthenticated = errors.New("workload token not authenticated")
	// errWorkloadUnavailable: the TokenReview could not be performed.
	// 503, fail closed.
	errWorkloadUnavailable = errors.New("token review unavailable")
	// errWorkloadThrottled: the TokenReview budget is exhausted. It is an
	// errWorkloadUnavailable (503) and is never cached.
	errWorkloadThrottled = fmt.Errorf("%w: TokenReview rate limit reached", errWorkloadUnavailable)
)

// TokenReviewer validates a bearer token for a set of audiences. The
// production implementation is *kube.TokenReviewClient; tests inject
// fakes through serverDeps.tokenReviewer.
type TokenReviewer interface {
	Review(ctx context.Context, token string, audiences []string) (kube.TokenReviewStatus, error)
}

type workloadCacheEntry struct {
	username string
	expires  time.Time
}

type workloadCacheKey = [sha256.Size]byte

// workloadAuthenticator authenticates projected ServiceAccount tokens.
// Authorization (username → role) is done by the middleware.
type workloadAuthenticator struct {
	reviewer TokenReviewer
	audience string
	now      func() time.Time
	// surface names what the tokens sign in to, for logs; reviews counts
	// its TokenReviews.
	surface string
	reviews *prometheus.CounterVec
	// limiter caps TokenReviews for cache misses (nil = unlimited; tests
	// only).
	limiter *reviewLimiter

	mu       sync.Mutex
	positive map[workloadCacheKey]workloadCacheEntry
	negative map[workloadCacheKey]time.Time
	// negRing remembers negative keys in insertion order; the slot at
	// negNext is the oldest once the ring is full.
	negRing   [workloadNegativeCacheMax]workloadCacheKey
	negNext   int
	negFilled int
	group     singleflight.Group
}

func newWorkloadAuthenticator(reviewer TokenReviewer, audience string, now func() time.Time) *workloadAuthenticator {
	if now == nil {
		now = time.Now
	}
	return &workloadAuthenticator{
		reviewer: reviewer,
		audience: audience,
		now:      now,
		surface:  "internal listener",
		reviews:  metrics.InternalTokenReviews,
		limiter:  newReviewLimiter(),
		positive: map[workloadCacheKey]workloadCacheEntry{},
		negative: map[workloadCacheKey]time.Time{},
	}
}

// authenticate returns the ServiceAccount username for token, or
// errWorkloadUnauthenticated / errWorkloadUnavailable. source is the
// caller's IP, used only to rate limit TokenReviews.
// cachedWorkloadResult turns a cache hit into authenticate's answer: the
// user, or unauthenticated for a cached rejection.
func cachedWorkloadResult(user string, ok bool) (string, error) {
	if !ok {
		return "", errWorkloadUnauthenticated
	}
	return user, nil
}

// plausibleClaims reads the token's claims WITHOUT verifying them, to
// reject an expired or wrong-audience token before any TokenReview. A
// true result never authenticates anything.
func (a *workloadAuthenticator) plausibleClaims(token string) (jwtClaims, bool) {
	claims, ok := unverifiedJWTClaims(token)
	if !ok || !a.now().Before(claims.exp.Add(workloadExpLeeway)) || !slices.Contains(claims.aud, a.audience) {
		return claims, false
	}
	return claims, true
}

func (a *workloadAuthenticator) authenticate(ctx context.Context, source, token string) (string, error) {
	if token == "" || len(token) > workloadMaxTokenBytes {
		return "", errWorkloadUnauthenticated
	}
	key := sha256.Sum256([]byte(token))
	if user, ok, hit := a.cached(key); hit {
		return cachedWorkloadResult(user, ok)
	}
	// Cheap reject before any TokenReview. It never authenticates.
	claims, ok := a.plausibleClaims(token)
	if !ok {
		return "", errWorkloadUnauthenticated
	}
	// One flight per token: the key is the token's own hash, so a flight
	// can only ever hand its result to callers holding the same token.
	ch := a.group.DoChan(hex.EncodeToString(key[:]), func() (any, error) {
		// A caller that joined after the previous flight finished may
		// find the result cached already.
		if user, ok, hit := a.cached(key); hit {
			return cachedWorkloadResult(user, ok)
		}
		if a.limiter != nil && !a.limiter.allow(source, a.now()) {
			a.reviews.WithLabelValues("throttled").Inc()
			logWorkloadThrottled(a.surface, source)
			return "", errWorkloadThrottled
		}
		return a.review(ctx, key, token, claims.exp)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	case <-ctx.Done():
		return "", errWorkloadUnavailable
	}
}

// review performs one TokenReview and caches its outcome. It runs on a
// context detached from the request that started it, so one aborted
// request cannot fail the other callers sharing the flight.
func (a *workloadAuthenticator) review(ctx context.Context, key workloadCacheKey, token string, exp time.Time) (string, error) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workloadReviewTimeout)
	defer cancel()
	st, err := a.reviewer.Review(rctx, token, []string{a.audience})
	if err != nil {
		a.reviews.WithLabelValues("error").Inc()
		slog.Warn("TokenReview failed; failing closed (503)", "surface", a.surface, "error", err)
		return "", errWorkloadUnavailable
	}
	now := a.now()
	if !st.Authenticated || st.Username == "" || !slices.Contains(st.Audiences, a.audience) {
		a.reviews.WithLabelValues("unauthenticated").Inc()
		a.storeNegative(key, now.Add(workloadNegativeTTL))
		return "", errWorkloadUnauthenticated
	}
	a.reviews.WithLabelValues("authenticated").Inc()
	// Positive cache: min(now+60s, exp). An exp not in the future (within
	// the skew leeway) ⇒ do not cache (the next call reviews again).
	if exp.After(now) {
		expires := now.Add(workloadPositiveTTL)
		if exp.Before(expires) {
			expires = exp
		}
		a.storePositive(key, workloadCacheEntry{username: st.Username, expires: expires})
	}
	return st.Username, nil
}

// cached returns (username, positive, hit) for a live cache entry.
func (a *workloadAuthenticator) cached(key workloadCacheKey) (string, bool, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if e, found := a.positive[key]; found {
		if now.Before(e.expires) {
			return e.username, true, true
		}
		delete(a.positive, key)
	}
	if expires, found := a.negative[key]; found {
		if now.Before(expires) {
			return "", false, true
		}
		delete(a.negative, key)
	}
	return "", false, false
}

func (a *workloadAuthenticator) storePositive(key workloadCacheKey, e workloadCacheEntry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.positive) >= workloadPositiveCacheMax {
		now := a.now()
		for k, v := range a.positive {
			if !now.Before(v.expires) {
				delete(a.positive, k)
			}
		}
		if len(a.positive) >= workloadPositiveCacheMax {
			return
		}
	}
	a.positive[key] = e
}

// storeNegative caches a negative result, evicting the oldest negative
// entry when the ring is full. O(1); it never touches the positive
// cache.
func (a *workloadAuthenticator) storeNegative(key workloadCacheKey, expires time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, found := a.negative[key]; found {
		a.negative[key] = expires
		return
	}
	if a.negFilled == workloadNegativeCacheMax {
		// The slot may name a key that already expired, or that was
		// stored again later: deleting it only costs a cache miss.
		delete(a.negative, a.negRing[a.negNext])
	} else {
		a.negFilled++
	}
	a.negRing[a.negNext] = key
	a.negNext = (a.negNext + 1) % workloadNegativeCacheMax
	a.negative[key] = expires
}

// tokenBucket is a plain token bucket on an injected clock.
type tokenBucket struct {
	tokens float64
	last   time.Time
}

func (b *tokenBucket) refill(now time.Time, rate, burst float64) {
	if b.last.IsZero() {
		b.tokens, b.last = burst, now
		return
	}
	if now.After(b.last) {
		b.tokens = min(burst, b.tokens+now.Sub(b.last).Seconds()*rate)
		b.last = now
	}
}

// reviewLimiter caps TokenReviews for cache misses: per source IP (one
// noisy caller cannot use up the budget of the gateway pods) and in
// total (kube-apiserver protection).
type reviewLimiter struct {
	mu      sync.Mutex
	global  tokenBucket
	sources map[string]*tokenBucket
}

func newReviewLimiter() *reviewLimiter {
	return &reviewLimiter{sources: map[string]*tokenBucket{}}
}

// allow takes one token from the source's bucket and the global one,
// or from neither.
func (l *reviewLimiter) allow(source string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.global.refill(now, workloadReviewRate, workloadReviewBurst)
	src := l.source(source, now)
	if src != nil {
		src.refill(now, workloadSourceReviewRate, workloadSourceBurst)
	}
	if l.global.tokens < 1 || (src != nil && src.tokens < 1) {
		return false
	}
	l.global.tokens--
	if src != nil {
		src.tokens--
	}
	return true
}

// source returns the bucket for key, or nil when the table is full of
// sources that are still spending (those callers then share only the
// global bucket).
func (l *reviewLimiter) source(key string, now time.Time) *tokenBucket {
	if b, ok := l.sources[key]; ok {
		return b
	}
	if len(l.sources) >= workloadSourcesMax {
		// A bucket that has refilled completely carries no state.
		for k, b := range l.sources {
			b.refill(now, workloadSourceReviewRate, workloadSourceBurst)
			if b.tokens >= workloadSourceBurst {
				delete(l.sources, k)
			}
		}
		if len(l.sources) >= workloadSourcesMax {
			return nil
		}
	}
	b := &tokenBucket{}
	l.sources[key] = b
	return b
}

var workloadThrottleLog = &rejectLogLimiter{interval: 10 * time.Second}

func logWorkloadThrottled(surface, source string) {
	if suppressed, ok := workloadThrottleLog.allow(time.Now()); ok {
		slog.Warn("TokenReview rate limit reached; answering 503 without a review",
			"surface", surface, "source", source, "suppressed_since_last", suppressed)
	}
}

// remoteIP is the host part of r.RemoteAddr (the direct peer; the
// internal listener sits behind no proxy).
func remoteIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// jwtClaims are the unverified claims the authenticator reads before a
// TokenReview.
type jwtClaims struct {
	exp time.Time
	aud []string
}

// unverifiedJWTClaims reads exp and aud of a compact JWS WITHOUT
// verifying the signature. Use it only to reject early and to bound a
// cache lifetime, never to authenticate. ok is false unless the token
// has three parts and a positive integer exp.
func unverifiedJWTClaims(token string) (jwtClaims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return jwtClaims{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return jwtClaims{}, false
	}
	var raw struct {
		Exp *json.Number    `json:"exp"`
		Aud json.RawMessage `json:"aud"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil || raw.Exp == nil {
		return jwtClaims{}, false
	}
	secs, err := raw.Exp.Int64()
	if err != nil || secs <= 0 {
		return jwtClaims{}, false
	}
	out := jwtClaims{exp: time.Unix(secs, 0)}
	// aud is a string or an array of strings (RFC 7519 §4.1.3).
	var one string
	if err := json.Unmarshal(raw.Aud, &one); err == nil {
		out.aud = []string{one}
	} else {
		_ = json.Unmarshal(raw.Aud, &out.aud)
	}
	return out, true
}

// requireWorkloadRole is the internal-listener guard: the caller must
// present a projected ServiceAccount token (TokenReview, configured
// audience) whose username maps to one of roles. Every gateway route on
// the internal router declares its role through this middleware; the
// router-walk test fails on any route without a guard.
func (s *Server) requireWorkloadRole(roles ...string) func(http.Handler) http.Handler {
	if len(roles) == 0 {
		panic("requireWorkloadRole: a route must declare at least one role")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.workloadAuth == nil {
				metrics.InternalWorkloadAuthDecisions.WithLabelValues("unconfigured").Inc()
				writeError(w, http.StatusServiceUnavailable, codeWorkloadUnconfigured,
					"internal API workload authentication is not configured on the control plane")
				return
			}
			token := bearerToken(strings.TrimSpace(r.Header.Get("Authorization")))
			if token == "" {
				metrics.InternalWorkloadAuthDecisions.WithLabelValues("missing").Inc()
				writeError(w, http.StatusUnauthorized, codeWorkloadTokenMissing, "a ServiceAccount bearer token is required")
				return
			}
			user, err := s.workloadAuth.authenticate(r.Context(), remoteIP(r), token)
			switch {
			case errors.Is(err, errWorkloadUnavailable):
				metrics.InternalWorkloadAuthDecisions.WithLabelValues("unavailable").Inc()
				writeError(w, http.StatusServiceUnavailable, codeWorkloadUnavailable, "token review is unavailable")
				return
			case err != nil:
				metrics.InternalWorkloadAuthDecisions.WithLabelValues("invalid").Inc()
				s.logWorkloadReject(r, "invalid", "")
				writeError(w, http.StatusUnauthorized, codeWorkloadTokenInvalid, "invalid ServiceAccount token")
				return
			}
			role := s.workloadRoles[user]
			if role == "" || !slices.Contains(roles, role) {
				metrics.InternalWorkloadAuthDecisions.WithLabelValues("forbidden").Inc()
				s.logWorkloadReject(r, "forbidden", user)
				writeError(w, http.StatusForbidden, codeWorkloadForbidden, "this ServiceAccount may not call this internal route")
				return
			}
			metrics.InternalWorkloadAuthDecisions.WithLabelValues("allowed").Inc()
			caller := internalCaller{
				actor:      fmt.Sprintf(internalCallerWorkloadFmt, role, user),
				remoteAddr: r.RemoteAddr,
				workload:   user,
				role:       role,
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), internalCallerKey{}, caller)))
		})
	}
}

// workloadRejectLog rate-limits rejection logs: a flood of bad tokens
// must not flood the log (the decision counter records every one).
var workloadRejectLog = &rejectLogLimiter{interval: 10 * time.Second}

// rejectLogLimiter allows one log line per interval and counts the rest.
type rejectLogLimiter struct {
	mu         sync.Mutex
	interval   time.Duration
	last       time.Time
	suppressed int
}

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

func (s *Server) logWorkloadReject(r *http.Request, reason, user string) {
	if suppressed, ok := workloadRejectLog.allow(time.Now()); ok {
		slog.Warn("internal listener rejected workload caller",
			"remote_addr", r.RemoteAddr, "method", r.Method, "path", r.URL.Path,
			"reason", reason, "serviceaccount", user, "suppressed_since_last", suppressed)
	}
}

// whoami reports the authenticated workload identity (S-359 release N
// cut-over check: the gateway, or an operator with the gateway's
// projected token, can confirm the CP sees the expected identity).
func (s *Server) internalWhoami(w http.ResponseWriter, r *http.Request) {
	c := internalCallerFrom(r)
	writeJSON(w, http.StatusOK, map[string]string{"username": c.workload, "role": c.role})
}

var workloadAuthWarnOnce sync.Once

// resolveWorkloadAuth builds the internal-listener authenticator:
//   - an injected reviewer (tests) wins;
//   - no audience, or no Kubernetes ⇒ nil (every workload-guarded
//     route answers 503 internal_auth_unconfigured), logged once;
//   - the TokenReview client cannot be built ⇒ an authenticator whose
//     reviewer always errors (503 internal_auth_unavailable).
func resolveWorkloadAuth(cfg *config.Config, deps serverDeps) *workloadAuthenticator {
	audience := ""
	if cfg != nil {
		audience = cfg.InternalAudience
	}
	if deps.tokenReviewer != nil {
		return newWorkloadAuthenticator(deps.tokenReviewer, audience, deps.workloadNow)
	}
	if cfg == nil || audience == "" || !cfg.K8sEnabled {
		workloadAuthWarnOnce.Do(func() {
			slog.Warn("S-359: internal listener workload authentication is OFF (no SKQUAD_INTERNAL_AUDIENCE or Kubernetes disabled): every workload-guarded /internal/v1 route answers 503, so every governed tool call fails closed.")
		})
		return nil
	}
	client, err := kube.NewTokenReviewClient(cfg)
	if err != nil {
		slog.Error("S-359: cannot build the TokenReview client; internal listener failing closed (503)", "error", err)
		return newWorkloadAuthenticator(failingReviewer{err: err}, audience, deps.workloadNow)
	}
	slog.Info("S-359: internal listener workload authentication enabled",
		"audience", audience, "roles", config.WorkloadRolesString(cfg.InternalWorkloadRoles))
	return newWorkloadAuthenticator(client, audience, deps.workloadNow)
}

type failingReviewer struct{ err error }

func (f failingReviewer) Review(context.Context, string, []string) (kube.TokenReviewStatus, error) {
	return kube.TokenReviewStatus{}, f.err
}

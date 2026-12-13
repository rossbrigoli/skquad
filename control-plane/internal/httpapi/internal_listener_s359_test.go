// S-359 (ADR-0021) tests: the internal listener (:8081) with projected
// ServiceAccount tokens + TokenReview, the metrics listener (:9091), and
// (release N+1) a public listener that serves no internal route and no
// /metrics.
//
// The TokenReview client is replaced by fakeReviewer (serverDeps.
// tokenReviewer); the authenticator's cache clock by fakeClock
// (serverDeps.workloadNow). Tokens are unsigned JWT-shaped strings whose
// payload carries exp: the CP reads exp only to bound its cache, and
// fakeReviewer decides validity.
package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	testAudience  = "skquad-api-server.skquad-system.svc/internal"
	testGatewaySA = "system:serviceaccount:skquad-system:skquad-tool-gateway"
	testDriftSA   = "system:serviceaccount:skquad-terminal:skquad-drift"
	testOtherSA   = "system:serviceaccount:skquad-system:default"
	pathWhoami    = "/internal/v1/whoami"
	pathPolicy0   = "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000"
	testSource    = "10.42.0.7"
)

// ── fakes ────────────────────────────────────────────────────────────────

// fakeReviewer is an injectable TokenReviewer: known tokens map to a
// status, unknown tokens are unauthenticated.
type fakeReviewer struct {
	mu        sync.Mutex
	tokens    map[string]kube.TokenReviewStatus
	err       error
	audiences [][]string
	calls     atomic.Int32
	// block, when non-nil, holds reviews until closed (or until the
	// review's context ends, like a real apiserver call). With
	// blockToken set, only reviews of that token are held.
	block      chan struct{}
	blockToken string
}

func newFakeReviewer() *fakeReviewer {
	return &fakeReviewer{tokens: map[string]kube.TokenReviewStatus{}}
}

func (f *fakeReviewer) Review(ctx context.Context, token string, audiences []string) (kube.TokenReviewStatus, error) {
	f.calls.Add(1)
	if f.block != nil && (f.blockToken == "" || token == f.blockToken) {
		select {
		case <-f.block:
		case <-ctx.Done():
			return kube.TokenReviewStatus{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audiences = append(f.audiences, audiences)
	if f.err != nil {
		return kube.TokenReviewStatus{}, f.err
	}
	if st, ok := f.tokens[token]; ok {
		return st, nil
	}
	return kube.TokenReviewStatus{Authenticated: false, Error: "invalid bearer token"}, nil
}

// issue registers a valid token for username with the test audience.
func (f *fakeReviewer) issue(username string, exp time.Time) string {
	return f.issueFor(username, exp, []string{testAudience})
}

var tokenSeq atomic.Int64

// issueFor registers a token the reviewer authenticates as username
// with the given status audiences.
func (f *fakeReviewer) issueFor(username string, exp time.Time, audiences []string) string {
	tok := jwtWithExp(exp, fmt.Sprintf("%s#%d", username, tokenSeq.Add(1)))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[tok] = kube.TokenReviewStatus{Authenticated: true, Username: username, Audiences: audiences}
	return tok
}

func (f *fakeReviewer) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// jwtWithExp builds an unsigned JWT-shaped token with an exp claim
// (zero exp ⇒ no exp claim).
func jwtWithExp(exp time.Time, sub string) string {
	enc := base64.RawURLEncoding
	claims := map[string]any{"sub": sub, "aud": []string{testAudience}}
	if !exp.IsZero() {
		claims["exp"] = exp.Unix()
	}
	payload, _ := json.Marshal(claims)
	return enc.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`)) + "." + enc.EncodeToString(payload) + ".c2ln"
}

// ── fixture ──────────────────────────────────────────────────────────────

type listenerFixture struct {
	h        Handlers
	store    *storage.MemoryStore
	reviewer *fakeReviewer
	clock    *fakeClock
	secrets  *fakeResourceSecretStore
	gwToken  string // valid gateway SA token, exp in 10 minutes
}

func listenerTestConfig() *config.Config {
	cfg := testConfig()
	cfg.InternalAudience = testAudience
	cfg.InternalWorkloadRoles = map[string]string{testGatewaySA: config.WorkloadRoleGateway, testDriftSA: config.WorkloadRoleDrift}
	cfg.DriftIngestToken = driftTestToken
	return cfg
}

func newListenerFixture(t *testing.T) listenerFixture {
	t.Helper()
	store := storage.NewMemoryStore()
	secrets := newFakeResourceSecretStore()
	rev := newFakeReviewer()
	clock := &fakeClock{now: time.Unix(1_900_000_000, 0)}
	h := newHandlers(listenerTestConfig(), store, serverDeps{
		tokenReviewer: rev, workloadNow: clock.Now, resourceSecrets: secrets,
	})
	return listenerFixture{
		h: h, store: store, reviewer: rev, clock: clock, secrets: secrets,
		gwToken: rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute)),
	}
}

// call issues a request; bearer "" sends no Authorization header and
// headers adds extra request headers.
func call(t *testing.T, h http.Handler, method, path, body, bearer string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func workloadCounter(t *testing.T, decision string) float64 {
	t.Helper()
	return guardCounter(t, metrics.InternalWorkloadAuthDecisions.WithLabelValues(decision))
}

// ── authenticator unit tests ─────────────────────────────────────────────

func newTestAuthenticator() (*workloadAuthenticator, *fakeReviewer, *fakeClock) {
	rev := newFakeReviewer()
	clock := &fakeClock{now: time.Unix(1_900_000_000, 0)}
	return newWorkloadAuthenticator(rev, testAudience, clock.Now), rev, clock
}

func TestS359NAuthenticatorValidToken(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))

	user, err := a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	require.Equal(t, testGatewaySA, user)
	require.Equal(t, [][]string{{testAudience}}, rev.audiences, "the review must request exactly the configured audience")
}

func TestS359NAuthenticatorWrongAudienceRejected(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	// The apiserver authenticated the token, but not for our audience
	// (status.audiences lacks it): must be rejected, never cached as ok.
	tok := rev.issueFor(testGatewaySA, clock.Now().Add(10*time.Minute), []string{"https://kubernetes.default.svc"})
	_, err := a.authenticate(context.Background(), testSource, tok)
	require.ErrorIs(t, err, errWorkloadUnauthenticated)

	empty := rev.issueFor(testGatewaySA, clock.Now().Add(10*time.Minute), nil)
	_, err = a.authenticate(context.Background(), testSource, empty)
	require.ErrorIs(t, err, errWorkloadUnauthenticated, "an empty status.audiences must not pass")
}

func TestS359NAuthenticatorUnauthenticatedAndMalformed(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()

	// JWT-shaped, right audience, but the apiserver does not know it.
	_, err := a.authenticate(context.Background(), testSource, jwtWithExp(clock.Now().Add(time.Minute), "unknown"))
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
	require.EqualValues(t, 1, rev.calls.Load())

	_, err = a.authenticate(context.Background(), testSource, "")
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
	_, err = a.authenticate(context.Background(), testSource, strings.Repeat("a", workloadMaxTokenBytes+1))
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
	require.EqualValues(t, 1, rev.calls.Load(), "empty and oversized tokens never reach TokenReview")

	// Authenticated but no username: reject.
	nouser := jwtWithExp(clock.Now().Add(time.Minute), "nouser")
	rev.mu.Lock()
	rev.tokens[nouser] = kube.TokenReviewStatus{Authenticated: true, Audiences: []string{testAudience}}
	rev.mu.Unlock()
	_, err = a.authenticate(context.Background(), testSource, nouser)
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
}

func TestS359NAuthenticatorAPIErrorFailsClosedAndIsNotCached(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))
	rev.setErr(errors.New("apiserver down"))

	for i := 0; i < 2; i++ {
		_, err := a.authenticate(context.Background(), testSource, tok)
		require.ErrorIs(t, err, errWorkloadUnavailable)
	}
	require.EqualValues(t, 2, rev.calls.Load(), "errors must not be cached")

	rev.setErr(nil)
	user, err := a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	require.Equal(t, testGatewaySA, user)
}

func TestS359NAuthenticatorPositiveCacheAtMost60s(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))

	for i := 0; i < 3; i++ {
		_, err := a.authenticate(context.Background(), testSource, tok)
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, rev.calls.Load(), "cache hit within the TTL")

	clock.Advance(59 * time.Second)
	_, err := a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	require.EqualValues(t, 1, rev.calls.Load())

	clock.Advance(time.Second)
	_, err = a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	require.EqualValues(t, 2, rev.calls.Load(), "a positive result is never cached for more than 60s")
}

func TestS359NAuthenticatorCacheNeverOutlivesTokenExp(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(20*time.Second))

	_, err := a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	clock.Advance(19 * time.Second)
	_, err = a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	require.EqualValues(t, 1, rev.calls.Load())

	// Past exp (but well within 60s): the cache must not answer; the
	// apiserver now says the token is expired.
	clock.Advance(2 * time.Second)
	rev.mu.Lock()
	delete(rev.tokens, tok)
	rev.mu.Unlock()
	_, err = a.authenticate(context.Background(), testSource, tok)
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
	require.EqualValues(t, 2, rev.calls.Load())
}

// jwtClaimsToken builds an unsigned JWT-shaped token with the given raw
// claims JSON.
func jwtClaimsToken(claims string) string {
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + enc.EncodeToString([]byte(claims)) + ".c2ln"
}

// The unverified pre-check rejects, before any TokenReview, what can
// never be a projected token for our audience. It never authenticates:
// every token it lets through still needs TokenReview.
func TestS359NAuthenticatorPrecheckRejectsWithoutTokenReview(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	future := clock.Now().Add(10 * time.Minute).Unix()
	register := func(tok string) string {
		rev.mu.Lock()
		defer rev.mu.Unlock()
		// Even if the apiserver would authenticate it, the pre-check
		// must not let it through.
		rev.tokens[tok] = kube.TokenReviewStatus{Authenticated: true, Username: testGatewaySA, Audiences: []string{testAudience}}
		return tok
	}
	for name, tok := range map[string]string{
		"opaque":            register("opaque"),
		"two parts":         register("a.b"),
		"no exp":            register(jwtWithExp(time.Time{}, "no-exp")),
		"expired long ago":  register(jwtWithExp(clock.Now().Add(-workloadExpLeeway-time.Second), "old")),
		"no aud":            register(jwtClaimsToken(fmt.Sprintf(`{"exp":%d}`, future))),
		"other aud":         register(jwtClaimsToken(fmt.Sprintf(`{"exp":%d,"aud":["https://kubernetes.default.svc"]}`, future))),
		"aud prefix only":   register(jwtClaimsToken(fmt.Sprintf(`{"exp":%d,"aud":%q}`, future, testAudience+"x"))),
		"aud wrong type":    register(jwtClaimsToken(fmt.Sprintf(`{"exp":%d,"aud":7}`, future))),
		"shared token-like": register(testInternalToken),
	} {
		_, err := a.authenticate(context.Background(), testSource, tok)
		require.ErrorIs(t, err, errWorkloadUnauthenticated, name)
	}
	require.Zero(t, rev.calls.Load(), "the pre-check rejects without a TokenReview")

	// aud as a single string is valid JWT and passes to TokenReview.
	single := register(jwtClaimsToken(fmt.Sprintf(`{"exp":%d,"aud":%q}`, future, testAudience)))
	user, err := a.authenticate(context.Background(), testSource, single)
	require.NoError(t, err)
	require.Equal(t, testGatewaySA, user)
	require.EqualValues(t, 1, rev.calls.Load())

	// exp just past but within the skew leeway: reviewed (the apiserver
	// decides), and never cached as positive.
	recent := register(jwtWithExp(clock.Now().Add(-time.Second), "recent"))
	for i := 0; i < 2; i++ {
		_, err = a.authenticate(context.Background(), testSource, recent)
		require.NoError(t, err)
	}
	require.EqualValues(t, 3, rev.calls.Load(), "an exp not in the future is not cached")
}

func TestS359NAuthenticatorNegativeCache5s(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	bad := jwtWithExp(clock.Now().Add(10*time.Minute), "bad")

	for i := 0; i < 3; i++ {
		_, err := a.authenticate(context.Background(), testSource, bad)
		require.ErrorIs(t, err, errWorkloadUnauthenticated)
	}
	require.EqualValues(t, 1, rev.calls.Load(), "negative result cached")

	clock.Advance(4 * time.Second)
	_, err := a.authenticate(context.Background(), testSource, bad)
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
	require.EqualValues(t, 1, rev.calls.Load())

	// After 5s the negative entry expires: a token that has since become
	// valid is accepted.
	clock.Advance(time.Second)
	rev.mu.Lock()
	rev.tokens[bad] = kube.TokenReviewStatus{Authenticated: true, Username: testGatewaySA, Audiences: []string{testAudience}}
	rev.mu.Unlock()
	user, err := a.authenticate(context.Background(), testSource, bad)
	require.NoError(t, err)
	require.Equal(t, testGatewaySA, user)
	require.EqualValues(t, 2, rev.calls.Load())
}

func TestS359NAuthenticatorCacheKeyIsTokenHash(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))
	_, err := a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)

	bad := jwtWithExp(clock.Now().Add(10*time.Minute), "bad")
	_, err = a.authenticate(context.Background(), testSource, bad)
	require.ErrorIs(t, err, errWorkloadUnauthenticated)

	a.mu.Lock()
	defer a.mu.Unlock()
	require.Len(t, a.positive, 1)
	_, ok := a.positive[sha256.Sum256([]byte(tok))]
	require.True(t, ok, "the positive cache key is sha256(token)")
	for _, e := range a.positive {
		require.NotContains(t, fmt.Sprintf("%+v", e), tok, "the cache never stores the token")
	}
	require.Len(t, a.negative, 1)
	_, ok = a.negative[sha256.Sum256([]byte(bad))]
	require.True(t, ok, "the negative cache key is sha256(token)")
}

func TestS359NAuthenticatorSingleflight(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))
	rev.block = make(chan struct{})

	const n = 16
	var wg sync.WaitGroup
	users := make([]string, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			users[i], errs[i] = a.authenticate(context.Background(), testSource, tok)
		}(i)
	}
	require.Eventually(t, func() bool { return rev.calls.Load() == 1 }, 2*time.Second, time.Millisecond)
	// Give the other callers time to join the in-flight review.
	time.Sleep(50 * time.Millisecond)
	close(rev.block)
	wg.Wait()
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i])
		require.Equal(t, testGatewaySA, users[i])
	}
	require.EqualValues(t, 1, rev.calls.Load(), "concurrent misses share one TokenReview")
}

func TestS359NAuthenticatorCancelledWaiterFailsClosed(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))
	rev.block = make(chan struct{})
	defer close(rev.block)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := a.authenticate(ctx, testSource, tok); done <- err }()
	require.Eventually(t, func() bool { return rev.calls.Load() == 1 }, 2*time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, errWorkloadUnavailable)
}

func TestS359NAuthenticatorCacheBounded(t *testing.T) {
	t.Parallel()
	a, _, clock := newTestAuthenticator()
	for i := 0; i < workloadPositiveCacheMax; i++ {
		a.storePositive(sha256.Sum256([]byte(fmt.Sprint(i))), workloadCacheEntry{username: "u", expires: clock.Now().Add(time.Minute)})
	}
	a.storePositive(sha256.Sum256([]byte("full")), workloadCacheEntry{username: "u", expires: clock.Now().Add(time.Minute)})
	require.Len(t, a.positive, workloadPositiveCacheMax, "a full positive cache of live entries does not grow")

	clock.Advance(2 * time.Minute)
	a.storePositive(sha256.Sum256([]byte("after")), workloadCacheEntry{username: "u", expires: clock.Now().Add(time.Minute)})
	require.Len(t, a.positive, 1, "expired entries are swept when the positive cache is full")

	// The negative cache is bounded on its own and evicts its oldest
	// entry: the newest negatives are kept.
	key := func(i int) workloadCacheKey { return sha256.Sum256([]byte(fmt.Sprint("neg", i))) }
	for i := 0; i < workloadNegativeCacheMax+10; i++ {
		a.storeNegative(key(i), clock.Now().Add(time.Minute))
	}
	require.Len(t, a.negative, workloadNegativeCacheMax)
	for i := 0; i < 10; i++ {
		require.NotContains(t, a.negative, key(i), "oldest negatives are evicted first")
	}
	require.Contains(t, a.negative, key(workloadNegativeCacheMax+9), "the newest negative is kept")
	// Storing a key again refreshes it without taking a second slot.
	a.storeNegative(key(workloadNegativeCacheMax+9), clock.Now().Add(2*time.Minute))
	require.Len(t, a.negative, workloadNegativeCacheMax)
	require.Len(t, a.positive, 1, "negatives never touch the positive cache")
}

// A flood of distinct junk tokens (each costing one TokenReview and
// leaving a negative entry) must never keep the gateway's token out of
// the positive cache. The limiter is off here to model the worst case.
func TestS359NAuthenticatorNegativeFloodDoesNotEvictPositives(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	a.limiter = nil
	exp := clock.Now().Add(10 * time.Minute)
	for i := 0; i < 4*workloadPositiveCacheMax; i++ {
		_, err := a.authenticate(context.Background(), testSource, jwtWithExp(exp, fmt.Sprint("junk-", i)))
		require.ErrorIs(t, err, errWorkloadUnauthenticated)
	}
	junkReviews := rev.calls.Load()

	gw := rev.issue(testGatewaySA, exp)
	for i := 0; i < 10; i++ {
		user, err := a.authenticate(context.Background(), testSource, gw)
		require.NoError(t, err)
		require.Equal(t, testGatewaySA, user)
	}
	require.Equal(t, junkReviews+1, rev.calls.Load(), "the gateway token is reviewed once and then served from the cache")
}

// A singleflight flight belongs to one token: a different token that
// arrives while another token's review is in flight gets its own review
// and never the other token's result.
func TestS359NAuthenticatorSingleflightIsPerToken(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	exp := clock.Now().Add(10 * time.Minute)
	gw := rev.issue(testGatewaySA, exp)
	rev.block, rev.blockToken = make(chan struct{}), gw

	gwDone := make(chan error, 1)
	go func() { _, err := a.authenticate(context.Background(), testSource, gw); gwDone <- err }()
	require.Eventually(t, func() bool { return rev.calls.Load() == 1 }, 2*time.Second, time.Millisecond)

	type result struct {
		user string
		err  error
	}
	forged := make(chan result, 1)
	go func() {
		user, err := a.authenticate(context.Background(), "10.42.9.9", jwtWithExp(exp, "attacker"))
		forged <- result{user, err}
	}()
	// Release the gateway's review shortly after: a forged token that
	// had joined its flight would now receive the gateway's username.
	time.Sleep(50 * time.Millisecond)
	close(rev.block)
	got := <-forged
	require.ErrorIs(t, got.err, errWorkloadUnauthenticated)
	require.Empty(t, got.user)
	require.NoError(t, <-gwDone)
	require.EqualValues(t, 2, rev.calls.Load(), "each token gets its own TokenReview")
}

// The shared review runs on a context detached from the request that
// started it: the leader giving up must not fail a joiner whose own
// request is still live, and the result is cached.
func TestS359NAuthenticatorSingleflightSurvivesLeaderCancel(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	tok := rev.issue(testGatewaySA, clock.Now().Add(10*time.Minute))
	rev.block = make(chan struct{})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() { _, err := a.authenticate(leaderCtx, testSource, tok); leader <- err }()
	require.Eventually(t, func() bool { return rev.calls.Load() == 1 }, 2*time.Second, time.Millisecond)

	type result struct {
		user string
		err  error
	}
	joiner := make(chan result, 1)
	go func() {
		user, err := a.authenticate(context.Background(), testSource, tok)
		joiner <- result{user, err}
	}()
	time.Sleep(50 * time.Millisecond) // let the joiner join the flight
	cancelLeader()
	require.ErrorIs(t, <-leader, errWorkloadUnavailable, "the leader's own request ended")
	time.Sleep(50 * time.Millisecond) // a review tied to the leader's context would fail now
	close(rev.block)

	got := <-joiner
	require.NoError(t, got.err, "the joiner must not inherit the leader's cancellation")
	require.Equal(t, testGatewaySA, got.user)
	_, err := a.authenticate(context.Background(), testSource, tok)
	require.NoError(t, err)
	require.EqualValues(t, 1, rev.calls.Load(), "the shared review's result is cached")
}

// TokenReviews for cache misses are rate limited per source: a noisy
// source is throttled (503, no review) while another source (the
// gateway pod) still gets its review.
// Not parallel: it asserts an exact delta on the process-wide
// internal_tokenreviews_total{result="throttled"} counter, which the
// parallel rate-limit tests also increment. Go runs a non-parallel
// top-level test while every parallel test is paused, so nothing else
// can bump the counter between the two reads.
func TestS359NAuthenticatorPerSourceReviewLimit(t *testing.T) {
	a, rev, clock := newTestAuthenticator()
	exp := clock.Now().Add(10 * time.Minute)
	const noisy = "10.42.9.9"
	for i := 0; i < int(workloadSourceBurst); i++ {
		_, err := a.authenticate(context.Background(), noisy, jwtWithExp(exp, fmt.Sprint("junk-", i)))
		require.ErrorIs(t, err, errWorkloadUnauthenticated)
	}
	require.EqualValues(t, workloadSourceBurst, rev.calls.Load())

	before := guardCounter(t, metrics.InternalTokenReviews.WithLabelValues("throttled"))
	over := jwtWithExp(exp, "junk-over")
	_, err := a.authenticate(context.Background(), noisy, over)
	require.ErrorIs(t, err, errWorkloadUnavailable, "over the per-source budget: 503")
	require.ErrorIs(t, err, errWorkloadThrottled)
	require.EqualValues(t, workloadSourceBurst, rev.calls.Load(), "a throttled miss makes no TokenReview")
	require.Equal(t, before+1, guardCounter(t, metrics.InternalTokenReviews.WithLabelValues("throttled")))

	gw := rev.issue(testGatewaySA, exp)
	user, err := a.authenticate(context.Background(), testSource, gw)
	require.NoError(t, err, "another source keeps its own budget")
	require.Equal(t, testGatewaySA, user)

	// The throttled result was not cached: once the bucket refills, the
	// same token is reviewed.
	clock.Advance(time.Second)
	_, err = a.authenticate(context.Background(), noisy, over)
	require.ErrorIs(t, err, errWorkloadUnauthenticated)
	require.EqualValues(t, workloadSourceBurst+2, rev.calls.Load())
}

// The global budget caps TokenReviews across all sources; cached
// results are still served while it is exhausted.
func TestS359NAuthenticatorGlobalReviewLimit(t *testing.T) {
	t.Parallel()
	a, rev, clock := newTestAuthenticator()
	exp := clock.Now().Add(10 * time.Minute)
	gw := rev.issue(testGatewaySA, exp)
	_, err := a.authenticate(context.Background(), testSource, gw)
	require.NoError(t, err)

	for i := 1; i < int(workloadReviewBurst); i++ {
		_, err := a.authenticate(context.Background(), fmt.Sprintf("10.43.0.%d", i), jwtWithExp(exp, fmt.Sprint("junk-", i)))
		require.ErrorIs(t, err, errWorkloadUnauthenticated)
	}
	require.EqualValues(t, workloadReviewBurst, rev.calls.Load())
	_, err = a.authenticate(context.Background(), "10.43.1.1", jwtWithExp(exp, "junk-fresh-source"))
	require.ErrorIs(t, err, errWorkloadThrottled, "a fresh source is still bound by the global budget")
	require.EqualValues(t, workloadReviewBurst, rev.calls.Load())

	user, err := a.authenticate(context.Background(), testSource, gw)
	require.NoError(t, err, "a cached positive is served while the budget is exhausted")
	require.Equal(t, testGatewaySA, user)

	clock.Advance(time.Second)
	_, err = a.authenticate(context.Background(), "10.43.1.1", jwtWithExp(exp, "junk-fresh-source"))
	require.ErrorIs(t, err, errWorkloadUnauthenticated, "the global bucket refills")
}

func TestS359NReviewLimiterSourceTableBounded(t *testing.T) {
	t.Parallel()
	l := newReviewLimiter()
	now := time.Unix(1_900_000_000, 0)
	for i := 0; i < workloadSourcesMax; i++ {
		l.sources[fmt.Sprint("busy-", i)] = &tokenBucket{tokens: 0, last: now}
	}
	l.global = tokenBucket{tokens: workloadReviewBurst, last: now}
	require.True(t, l.allow("overflow", now), "a source past the table is limited by the global bucket only")
	require.Len(t, l.sources, workloadSourcesMax)

	// Idle (fully refilled) sources are dropped to make room.
	later := now.Add(time.Duration(workloadSourceBurst/workloadSourceReviewRate) * time.Second)
	require.True(t, l.allow("new", later))
	require.Len(t, l.sources, 1)
	require.Contains(t, l.sources, "new")
}

func TestS359NUnverifiedJWTClaims(t *testing.T) {
	t.Parallel()
	exp := time.Unix(1_900_000_600, 0)
	got, ok := unverifiedJWTClaims(jwtWithExp(exp, "x"))
	require.True(t, ok)
	require.True(t, got.exp.Equal(exp))
	require.Equal(t, []string{testAudience}, got.aud)

	got, ok = unverifiedJWTClaims(jwtClaimsToken(`{"exp":1900000600,"aud":"one"}`))
	require.True(t, ok)
	require.Equal(t, []string{"one"}, got.aud)

	enc := base64.RawURLEncoding
	for name, tok := range map[string]string{
		"two parts":    "a.b",
		"bad base64":   "a.!!!.c",
		"bad json":     "a." + enc.EncodeToString([]byte("{")) + ".c",
		"no exp":       jwtWithExp(time.Time{}, "x"),
		"string exp":   "a." + enc.EncodeToString([]byte(`{"exp":"soon"}`)) + ".c",
		"negative exp": "a." + enc.EncodeToString([]byte(`{"exp":-1}`)) + ".c",
		"float exp":    "a." + enc.EncodeToString([]byte(`{"exp":1.5}`)) + ".c",
	} {
		_, ok := unverifiedJWTClaims(tok)
		require.False(t, ok, name)
	}
}

// ── internal listener: middleware + role map ─────────────────────────────

func TestS359NInternalListenerRoleMapExactMatch(t *testing.T) {
	f := newListenerFixture(t)
	exp := f.clock.Now().Add(10 * time.Minute)

	// The configured gateway SA: whoami reports the identity.
	rec := call(t, f.h.Internal, http.MethodGet, pathWhoami, "", f.gwToken, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"username":"`+testGatewaySA+`","role":"gateway"}`, rec.Body.String())

	// Authenticated ServiceAccounts that are not exactly in the map: 403.
	for _, user := range []string{
		testOtherSA,
		testGatewaySA + "x",
		strings.ToUpper(testGatewaySA),
		"system:serviceaccount:other-ns:skquad-tool-gateway",
	} {
		tok := f.reviewer.issue(user, exp)
		before := workloadCounter(t, "forbidden")
		rec := call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", tok, nil)
		requireRecErrorCode(t, rec, http.StatusForbidden, codeWorkloadForbidden)
		require.Equal(t, before+1, workloadCounter(t, "forbidden"))
	}

	// The drift role may not call gateway routes, but may ask whoami.
	drift := f.reviewer.issue(testDriftSA, exp)
	requireRecErrorCode(t, call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", drift, nil), http.StatusForbidden, codeWorkloadForbidden)
	rec = call(t, f.h.Internal, http.MethodGet, pathWhoami, "", drift, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"username":"`+testDriftSA+`","role":"drift"}`, rec.Body.String())
}

func TestS359NInternalListenerRejectsSharedToken(t *testing.T) {
	f := newListenerFixture(t)
	shared := map[string]string{sharedTokenHeader: testInternalToken}

	// The shared token alone, in its own header: no SA token ⇒ 401.
	before := workloadCounter(t, "missing")
	rec := call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", "", shared)
	requireRecErrorCode(t, rec, http.StatusUnauthorized, codeWorkloadTokenMissing)
	require.Equal(t, before+1, workloadCounter(t, "missing"))

	// The shared token presented as a bearer: TokenReview rejects it.
	rec = call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", testInternalToken, nil)
	requireRecErrorCode(t, rec, http.StatusUnauthorized, codeWorkloadTokenInvalid)

	// Both: the shared header is ignored, the SA token decides.
	rec = call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", f.gwToken, map[string]string{sharedTokenHeader: "wrong"})
	require.NotEqual(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	require.NotEqual(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Other schemes are not a bearer.
	rec = call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", "", map[string]string{"Authorization": "Basic " + f.gwToken})
	requireRecErrorCode(t, rec, http.StatusUnauthorized, codeWorkloadTokenMissing)
}

func TestS359NInternalListenerTokenReviewErrorIs503(t *testing.T) {
	f := newListenerFixture(t)
	f.reviewer.setErr(errors.New("connection refused"))
	before := workloadCounter(t, "unavailable")
	rec := call(t, f.h.Internal, http.MethodGet, pathPolicy0, "", f.gwToken, nil)
	requireRecErrorCode(t, rec, http.StatusServiceUnavailable, codeWorkloadUnavailable)
	require.Equal(t, before+1, workloadCounter(t, "unavailable"))
	require.NotContains(t, rec.Body.String(), f.gwToken)
}

func TestS359NInternalListenerUnconfiguredFailsClosed(t *testing.T) {
	// No injected reviewer, Kubernetes disabled (testConfig): no
	// authenticator ⇒ 503 on every workload-guarded route.
	cfg := listenerTestConfig()
	h := newHandlers(cfg, storage.NewMemoryStore(), serverDeps{})
	before := workloadCounter(t, "unconfigured")
	rec := call(t, h.Internal, http.MethodGet, pathPolicy0, "", "any", map[string]string{sharedTokenHeader: testInternalToken})
	requireRecErrorCode(t, rec, http.StatusServiceUnavailable, codeWorkloadUnconfigured)
	require.Equal(t, before+1, workloadCounter(t, "unconfigured"))

	// Kubernetes enabled but no audience: same.
	cfg = listenerTestConfig()
	cfg.InternalAudience = ""
	cfg.K8sEnabled = true
	h = newHandlers(cfg, storage.NewMemoryStore(), serverDeps{})
	requireRecErrorCode(t, call(t, h.Internal, http.MethodGet, pathWhoami, "", "any", nil), http.StatusServiceUnavailable, codeWorkloadUnconfigured)
}

func TestS359NInternalListenerTokenReviewClientCannotBeBuilt(t *testing.T) {
	cfg := listenerTestConfig()
	cfg.K8sEnabled = true
	cfg.K8sTokenFile = filepath.Join(t.TempDir(), "missing-token")
	h := newHandlers(cfg, storage.NewMemoryStore(), serverDeps{})
	tok := jwtWithExp(time.Now().Add(10*time.Minute), "any")
	requireRecErrorCode(t, call(t, h.Internal, http.MethodGet, pathWhoami, "", tok, nil), http.StatusServiceUnavailable, codeWorkloadUnavailable)
}

// TestS359NInternalListenerRealTokenReviewClient wires the production
// kube.TokenReviewClient against a fake kube-apiserver.
func TestS359NInternalListenerRealTokenReviewClient(t *testing.T) {
	gwTok := jwtWithExp(time.Now().Add(10*time.Minute), "gw")
	otherTok := jwtWithExp(time.Now().Add(10*time.Minute), "other")
	var reviews atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reviews.Add(1)
		var body struct {
			Spec struct {
				Token     string   `json:"token"`
				Audiences []string `json:"audiences"`
			} `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		if body.Spec.Token == gwTok && len(body.Spec.Audiences) == 1 && body.Spec.Audiences[0] == testAudience {
			_, _ = fmt.Fprintf(w, `{"status":{"authenticated":true,"user":{"username":%q},"audiences":[%q]}}`, testGatewaySA, testAudience)
			return
		}
		_, _ = w.Write([]byte(`{"status":{"authenticated":false}}`))
	}))
	defer api.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("cp-own-token"), 0o600))

	cfg := listenerTestConfig()
	cfg.K8sEnabled = true
	cfg.K8sAPIBase = api.URL
	cfg.K8sTokenFile = tokenFile
	cfg.K8sCAFile = ""
	h := newHandlers(cfg, storage.NewMemoryStore(), serverDeps{})

	rec := call(t, h.Internal, http.MethodGet, pathWhoami, "", gwTok, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	requireRecErrorCode(t, call(t, h.Internal, http.MethodGet, pathWhoami, "", otherTok, nil), http.StatusUnauthorized, codeWorkloadTokenInvalid)
	require.EqualValues(t, 2, reviews.Load())
}

// TestS359NInternalRouterEveryRouteIsGuarded walks the internal router:
// every route must declare its guard in wantGuard (an undeclared route
// fails), and every guarded route must reject requests without the
// right credential before its handler runs.
func TestS359NInternalRouterEveryRouteIsGuarded(t *testing.T) {
	f := newListenerFixture(t)
	exp := f.clock.Now().Add(10 * time.Minute)
	tokens := map[string]string{
		config.WorkloadRoleGateway: f.gwToken,
		config.WorkloadRoleDrift:   f.reviewer.issue(testDriftSA, exp),
	}
	unknownSA := f.reviewer.issue(testOtherSA, exp)

	const (
		guardNone        = "none"
		guardDriftBearer = "drift-bearer"
	)
	// Route → guard: a role list ("gateway", "gateway,drift"), the drift
	// static bearer, or none (health only).
	wantGuard := map[string]string{
		"GET /healthz":                           guardNone,
		"GET /internal/v1/whoami":                "gateway,drift",
		"GET /internal/v1/policy":                "gateway",
		"GET /internal/v1/credentials":           "gateway",
		"POST /internal/v1/confirmation/check":   "gateway",
		"POST /internal/v1/confirmation/consume": "gateway",
		"POST /internal/v1/resource-usage":       "gateway",
		"POST /internal/v1/drift-reports":        guardDriftBearer,
		"GET /internal/v1/artifact-resources":    guardDriftBearer,
	}
	guardCodes := map[string]bool{
		codeWorkloadTokenMissing: true, codeWorkloadTokenInvalid: true, codeWorkloadForbidden: true,
		codeWorkloadUnavailable: true, codeWorkloadUnconfigured: true, "unauthorized": true,
	}
	errCode := func(rec *httptest.ResponseRecorder) string {
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body.Error.Code
	}
	shared := map[string]string{sharedTokenHeader: testInternalToken}

	routes, ok := f.h.Internal.(chi.Routes)
	require.True(t, ok)
	seen := map[string]bool{}
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		guard, declared := wantGuard[key]
		if !declared {
			return fmt.Errorf("internal route %s declares no guard in this test: add it with its required role", key)
		}
		seen[key] = true
		send := func(bearer string, headers map[string]string) *httptest.ResponseRecorder {
			return call(t, f.h.Internal, method, route, `{}`, bearer, headers)
		}
		expect := func(rec *httptest.ResponseRecorder, status int, code, what string) error {
			if rec.Code != status || errCode(rec) != code {
				return fmt.Errorf("%s %s: got %d %q, want %d %q", key, what, rec.Code, errCode(rec), status, code)
			}
			return nil
		}
		passes := func(rec *httptest.ResponseRecorder, what string) error {
			if guardCodes[errCode(rec)] {
				return fmt.Errorf("%s %s: rejected by the guard (%d %s)", key, what, rec.Code, rec.Body.String())
			}
			return nil
		}
		switch guard {
		case guardNone:
			return nil
		case guardDriftBearer:
			for what, rec := range map[string]*httptest.ResponseRecorder{
				"without credentials":     send("", nil),
				"with the shared token":   send("", shared),
				"with a gateway SA token": send(tokens[config.WorkloadRoleGateway], nil),
			} {
				if err := expect(rec, http.StatusUnauthorized, "unauthorized", what); err != nil {
					return err
				}
			}
			return passes(send(driftTestToken, nil), "with the drift bearer")
		default:
			if err := expect(send("", nil), http.StatusUnauthorized, codeWorkloadTokenMissing, "without credentials"); err != nil {
				return err
			}
			if err := expect(send("", shared), http.StatusUnauthorized, codeWorkloadTokenMissing, "with only the shared token"); err != nil {
				return err
			}
			if err := expect(send(testInternalToken, nil), http.StatusUnauthorized, codeWorkloadTokenInvalid, "with the shared token as bearer"); err != nil {
				return err
			}
			if err := expect(send(unknownSA, shared), http.StatusForbidden, codeWorkloadForbidden, "with an unmapped SA (+ shared token)"); err != nil {
				return err
			}
			allowed := strings.Split(guard, ",")
			for role, tok := range tokens {
				rec := send(tok, nil)
				if slices.Contains(allowed, role) {
					if err := passes(rec, "as role "+role); err != nil {
						return err
					}
				} else if err := expect(rec, http.StatusForbidden, codeWorkloadForbidden, "as role "+role); err != nil {
					return err
				}
			}
			return nil
		}
	})
	require.NoError(t, err)
	for key := range wantGuard {
		require.True(t, seen[key], "declared route %s is not served on the internal listener", key)
	}
}

// ── grant checks apply identically on :8081 ──────────────────────────────

func TestS359NInternalListenerCredentialGrantChecksAndAudit(t *testing.T) {
	f := newListenerFixture(t)
	res := createBYORestResource(t, f.h.Public, "s359n-api")
	granted := seedGrantedAgent(t, f.store, "n-granted", res)
	ungranted := seedAgent(t, f.store, "n-ungranted")

	rec := call(t, f.h.Internal, http.MethodGet, credPathFor(res.ID, granted.ID), "", f.gwToken, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), byoFakeToken)

	rec = call(t, f.h.Internal, http.MethodGet, credPathFor(res.ID, ungranted.ID), "", f.gwToken, nil)
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")

	audits := credentialAudits(t, f.store)
	require.Len(t, audits, 2)
	wantActor := fmt.Sprintf(internalCallerWorkloadFmt, config.WorkloadRoleGateway, testGatewaySA)
	outcomes := map[string]bool{}
	for _, md := range audits {
		require.Equal(t, wantActor, md["actor"], "the audit names the authenticated ServiceAccount")
		require.Empty(t, md["caller_pod"])
		require.NotEmpty(t, md["remote_addr"])
		outcomes[md["outcome"]] = true
	}
	require.Equal(t, map[string]bool{"served": true, "denied": true}, outcomes)
	require.NotContains(t, mustMarshalString(t, audits), f.gwToken)
}

func TestS359NInternalListenerConfirmationAndUsageChecks(t *testing.T) {
	f := newListenerFixture(t)
	res := createBYORestResource(t, f.h.Public, "s359n-conf")
	agent := seedAgent(t, f.store, "n-conf")

	body := fmt.Sprintf(`{"resource_id":%q,"agent_id":%q,"tool":"write_object","args_hash":%q}`, res.ID, agent.ID, confArgsHash)
	rec := call(t, f.h.Internal, http.MethodPost, pathConfCheck, body, f.gwToken, nil)
	requireRecErrorCode(t, rec, http.StatusForbidden, "resource_not_granted")
	pending, err := f.store.ListPendingConfirmations(context.Background(), storage.ConfirmationFilter{})
	require.NoError(t, err)
	require.Empty(t, pending)

	usage := fmt.Sprintf(`{"resource_id":%q,"agent_id":%q,"count":1001}`, res.ID, agent.ID)
	requireRecErrorCode(t, call(t, f.h.Internal, http.MethodPost, pathUsage, usage, f.gwToken, nil), http.StatusBadRequest, "invalid_count")
}

// ── drift routes on :8081 ────────────────────────────────────────────────

func TestS359NInternalListenerDriftRoutesKeepStaticBearer(t *testing.T) {
	f := newListenerFixture(t)
	rec := call(t, f.h.Internal, http.MethodGet, "/internal/v1/artifact-resources", "", driftTestToken, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	requireRecErrorCode(t, call(t, f.h.Internal, http.MethodGet, "/internal/v1/artifact-resources", "", f.gwToken, nil), http.StatusUnauthorized, "unauthorized")

	report := `{"resource_id":"00000000-0000-4000-8000-000000000001","host_group":"web","playbook":"site.yml","git_rev":"abc","drifted_hosts":[]}`
	rec = call(t, f.h.Internal, http.MethodPost, "/internal/v1/drift-reports", report, driftTestToken, nil)
	require.NotEqual(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
}

// ── listeners: metrics, health, separation (release N+1) ───────────────

// formerLegacyRoutes are the /internal/v1 routes the public listener
// served until release N+1 (gateway and drift), plus whoami.
// requireRouterNotFound asserts the router's own 404 (no route), not a
// handler's JSON 404 (e.g. an unknown agent): a route that still exists
// would otherwise pass for the wrong reason.
func requireRouterNotFound(t *testing.T, rec *httptest.ResponseRecorder, msgAndArgs ...any) {
	t.Helper()
	require.Equal(t, http.StatusNotFound, rec.Code, msgAndArgs...)
	require.Equal(t, "404 page not found\n", rec.Body.String(), msgAndArgs...)
}

var formerLegacyRoutes = []struct{ method, path string }{
	{http.MethodGet, pathPolicy0},
	{http.MethodGet, pathCredentials + "?resource=00000000-0000-4000-8000-000000000001&agent=00000000-0000-4000-8000-000000000002"},
	{http.MethodPost, pathConfCheck},
	{http.MethodPost, "/internal/v1/confirmation/consume"},
	{http.MethodPost, pathUsage},
	{http.MethodPost, "/internal/v1/drift-reports"},
	{http.MethodGet, "/internal/v1/artifact-resources"},
	{http.MethodGet, pathWhoami},
}

// TestS359N1PublicRouterServesNoInternalRoutes walks the public router:
// agent pods reach this listener, so it must not register anything under
// /internal or /metrics (ADR-0021 release N+1).
func TestS359N1PublicRouterServesNoInternalRoutes(t *testing.T) {
	f := newListenerFixture(t)
	for name, h := range map[string]http.Handler{
		"newHandlers().Public": f.h.Public,
		"newServer()":          newServer(listenerTestConfig(), storage.NewMemoryStore(), serverDeps{}),
	} {
		routes, ok := h.(chi.Routes)
		require.True(t, ok, "%s must be the chi router", name)
		var walked int
		err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			walked++
			if strings.HasPrefix(route, "/internal") || strings.HasPrefix(route, "/metrics") {
				return fmt.Errorf("%s: the public listener registers %s %s", name, method, route)
			}
			return nil
		})
		require.NoError(t, err)
		require.Greater(t, walked, 100, "%s: the walk must see the public API", name)
	}
}

// TestS359N1PublicListenerAnswers404OnFormerInternalRoutes: whatever the
// caller presents (nothing, the gateway's SA token, the shared token, the
// drift bearer), the public listener answers 404 on every former
// internal route, and the same request on the internal listener reaches
// its guard or handler instead.
func TestS359N1PublicListenerAnswers404OnFormerInternalRoutes(t *testing.T) {
	f := newListenerFixture(t)
	creds := map[string]struct {
		bearer  string
		headers map[string]string
	}{
		"no credential":     {},
		"gateway SA token":  {bearer: f.gwToken},
		"shared token":      {headers: map[string]string{sharedTokenHeader: testInternalToken}},
		"drift bearer":      {bearer: driftTestToken},
		"SA + shared token": {bearer: f.gwToken, headers: map[string]string{sharedTokenHeader: testInternalToken}},
	}
	for _, rt := range formerLegacyRoutes {
		for name, c := range creds {
			rec := call(t, f.h.Public, rt.method, rt.path, `{}`, c.bearer, c.headers)
			requireRouterNotFound(t, rec, "%s %s with %s on :8080", rt.method, rt.path, name)
		}
		// Sanity: the route exists on the internal listener.
		rec := call(t, f.h.Internal, rt.method, rt.path, `{}`, "", nil)
		require.NotEqual(t, http.StatusNotFound, rec.Code, "%s %s must be served on :8081", rt.method, rt.path)
	}
}

func TestS359N1MetricsOnlyOnMetricsListener(t *testing.T) {
	f := newListenerFixture(t)
	rec := call(t, f.h.Metrics, http.MethodGet, "/metrics", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	b, _ := io.ReadAll(rec.Body)
	require.Contains(t, string(b), "internal_workload_auth_decisions_total")
	require.NotContains(t, string(b), "internal_legacy_requests_total", "the legacy-hit counter went with the legacy routes")

	// /metrics is not served on the public or internal listener, and the
	// metrics listener serves nothing else.
	requireRouterNotFound(t, call(t, f.h.Public, http.MethodGet, "/metrics", "", "", nil))
	requireRouterNotFound(t, call(t, f.h.Internal, http.MethodGet, "/metrics", "", "", nil))
	require.Equal(t, http.StatusNotFound, call(t, f.h.Metrics, http.MethodGet, "/healthz", "", "", nil).Code)
	require.Equal(t, http.StatusNotFound, call(t, f.h.Metrics, http.MethodGet, pathPolicy0, "", f.gwToken, nil).Code)
	// Health on public and internal (kubelet probes use public).
	require.Equal(t, http.StatusOK, call(t, f.h.Public, http.MethodGet, "/healthz", "", "", nil).Code)
	require.Equal(t, http.StatusOK, call(t, f.h.Internal, http.MethodGet, "/healthz", "", "", nil).Code)
}

// The grant used by seedGrantedAgent must be visible to the handlers on
// the internal listener while the resource was created through the
// public one (same Server, same store).
func TestS359NListenersShareOneServer(t *testing.T) {
	f := newListenerFixture(t)
	res := createBYORestResource(t, f.h.Public, "s359n-shared")
	agent := seedGrantedAgent(t, f.store, "n-shared", res)
	internal := call(t, f.h.Internal, http.MethodGet, credPathFor(res.ID, agent.ID), "", f.gwToken, nil)
	require.Equal(t, http.StatusOK, internal.Code, internal.Body.String())
	require.Contains(t, internal.Body.String(), byoFakeToken)
}

// ── CP→gateway: the shared token stays (TG-5) ────────────────────────────

// TestS359N1MCPEnumerateSendsSharedTokenToGateway: release N+1 removed
// the shared token only in the gateway→CP direction. The CP still sends
// it, and nothing else, on POST /internal/mcp/enumerate to the gateway.
func TestS359N1MCPEnumerateSendsSharedTokenToGateway(t *testing.T) {
	var seen atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/internal/mcp/enumerate" ||
			r.Header.Get(sharedTokenHeader) != testInternalToken || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"resource_id":"r","tools":[],"hash":%q}`, strings.Repeat("a", 64))
	}))
	defer gw.Close()

	cfg := testConfig()
	cfg.ToolGatewayURL = gw.URL
	s := buildServer(cfg, storage.NewMemoryStore(), serverDeps{})
	require.NotNil(t, s.mcpEnumerate, "gateway URL + shared token must wire the enumerate client")
	res, err := s.mcpEnumerate.Enumerate(context.Background(), "r", "https://mcp.example/mcp", "upstream-FAKE", false)
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("a", 64), res.Hash)
	require.EqualValues(t, 1, seen.Load())

	// Without the shared token the CP has no enumerate client (MCP
	// registration answers 503), never an unauthenticated one.
	cfg = testConfig()
	cfg.ToolGatewayURL = gw.URL
	cfg.GatewayInternalToken = ""
	require.Nil(t, buildServer(cfg, storage.NewMemoryStore(), serverDeps{}).mcpEnumerate)
}

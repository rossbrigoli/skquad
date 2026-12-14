package httpapi

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeCheck counts calls and answers with the latency it is told to.
type fakeCheck struct {
	calls   atomic.Int32
	latency atomic.Int64
	gate    chan struct{} // when non-nil, each call waits on it
}

func (f *fakeCheck) check(ctx context.Context) probeResult {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return probeResult{reason: testReasonTimeout, err: "timeout"}
		}
	}
	return probeResult{online: true, reason: testReasonConnected, latencyMS: f.latency.Load()}
}

type probeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *probeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *probeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestProbeCache() (*providerProbeCache, *probeClock) {
	clock := &probeClock{now: time.Unix(1_700_000_000, 0)}
	c := newProviderProbeCache()
	c.now = clock.Now
	return c, clock
}

func TestProviderProbeCacheServesFreshResultWithoutChecking(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{}
	fc.latency.Store(120)
	c, clock := newTestProbeCache()
	key := providerProbeKey("p1", "openai", "https://api.example.test")

	first := c.get(context.Background(), key, fc.check)
	require.True(t, first.online)
	require.Equal(t, testReasonConnected, first.reason)
	require.Equal(t, int64(120), first.latencyMS)
	require.Equal(t, int32(1), fc.calls.Load())

	clock.Advance(providerProbeTTL / 2)
	second := c.get(context.Background(), key, fc.check)
	require.Equal(t, first, second)
	require.Equal(t, int32(1), fc.calls.Load(), "a fresh result is served without a check")

	// Another provider is checked on its own.
	c.get(context.Background(), providerProbeKey("p2", "openai", "https://api.example.test"), fc.check)
	require.Equal(t, int32(2), fc.calls.Load())
}

func TestProviderProbeCacheServesStaleResultAndRefreshesInBackground(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{}
	fc.latency.Store(100)
	c, clock := newTestProbeCache()
	key := providerProbeKey("p1", "openai", "https://api.example.test")

	c.get(context.Background(), key, fc.check)
	require.Equal(t, int32(1), fc.calls.Load())

	// Stale: the next reads answer at once from the old result while one
	// background check runs (held on the gate).
	clock.Advance(providerProbeTTL + time.Second)
	fc.gate = make(chan struct{})
	fc.latency.Store(300)
	stale := c.get(context.Background(), key, fc.check)
	require.Equal(t, int64(100), stale.latencyMS)
	again := c.get(context.Background(), key, fc.check)
	require.Equal(t, int64(100), again.latencyMS)
	require.Eventually(t, func() bool { return fc.calls.Load() == 2 }, time.Second, 5*time.Millisecond,
		"one background refresh, however many stale reads")

	close(fc.gate)
	require.Eventually(t, func() bool {
		return c.get(context.Background(), key, fc.check).latencyMS == 300
	}, time.Second, 5*time.Millisecond, "the refreshed result replaces the stale one")
	require.Equal(t, int32(2), fc.calls.Load())
}

// A caller whose request ends gets a failure for itself alone; the shared
// first check carries on and caches the provider's real answer.
func TestProviderProbeCacheCancelledCallerDoesNotCacheFailure(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{gate: make(chan struct{})}
	c, _ := newTestProbeCache()
	key := providerProbeKey("p1", "openai", "https://api.example.test")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res := c.get(ctx, key, fc.check)
	require.False(t, res.online)

	close(fc.gate)
	res = c.get(context.Background(), key, fc.check)
	require.True(t, res.online, "the cancelled caller's failure was not cached")
	require.Equal(t, int32(1), fc.calls.Load(), "the later reader shared the first check")
}

// S-429: readers that arrive while a key's first check runs wait for it,
// so a burst of dashboards calls the provider once.
func TestProviderProbeCacheConcurrentFirstReadersShareOneCheck(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{gate: make(chan struct{})}
	c, _ := newTestProbeCache()
	key := providerProbeKey("p1", "openai", "https://api.example.test")

	const readers = 20
	results := make(chan probeResult, readers)
	for range readers {
		go func() { results <- c.get(context.Background(), key, fc.check) }()
	}
	require.Eventually(t, func() bool { return fc.calls.Load() == 1 }, time.Second, 5*time.Millisecond)
	close(fc.gate)
	for range readers {
		require.True(t, (<-results).online)
	}
	require.Equal(t, int32(1), fc.calls.Load())
}

// A provider edited while its first check runs: the old configuration's
// answer still reaches the waiters but is not cached.
func TestProviderProbeCacheForgetDropsFirstCheckInFlight(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{gate: make(chan struct{})}
	c, _ := newTestProbeCache()
	key := providerProbeKey("p1", "openai", "https://api.example.test")

	done := make(chan probeResult, 1)
	go func() { done <- c.get(context.Background(), key, fc.check) }()
	require.Eventually(t, func() bool { return fc.calls.Load() == 1 }, time.Second, 5*time.Millisecond)

	c.forget("p1")
	close(fc.gate)
	require.True(t, (<-done).online)
	c.mu.Lock()
	_, cached := c.entries[key]
	c.mu.Unlock()
	require.False(t, cached, "the old configuration's first check was not cached")
}

// S-429: editing a provider forgets its entries, and a refresh that was
// running for the old configuration does not bring them back.
func TestProviderProbeCacheForgetDropsEntriesAndInFlightRefresh(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{}
	c, clock := newTestProbeCache()
	key := providerProbeKey("p1", "openai", "https://api.example.test")
	other := providerProbeKey("p2", "openai", "https://api.example.test")
	c.get(context.Background(), key, fc.check)
	c.get(context.Background(), other, fc.check)

	clock.Advance(providerProbeTTL + time.Second)
	fc.gate = make(chan struct{})
	c.get(context.Background(), key, fc.check) // starts a refresh, held
	require.Eventually(t, func() bool { return fc.calls.Load() == 3 }, time.Second, 5*time.Millisecond)

	c.forget("p1")
	close(fc.gate)
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.refreshing[key]
	}, time.Second, 5*time.Millisecond)
	c.mu.Lock()
	_, hasKey := c.entries[key]
	_, hasOther := c.entries[other]
	c.mu.Unlock()
	require.False(t, hasKey, "the old configuration's refresh was discarded")
	require.True(t, hasOther, "other providers keep their entries")
}

func TestProviderProbeCachePutReplacesAndNilIsSafe(t *testing.T) {
	t.Parallel()
	fc := &fakeCheck{}
	c, _ := newTestProbeCache()
	key := providerProbeKey("p1", "anthropic", "https://api.anthropic.test/v1")
	c.get(context.Background(), key, fc.check)
	c.put(key, probeResult{reason: testReasonAuthFailed, err: "provider rejected the API key"})
	got := c.get(context.Background(), key, fc.check)
	require.False(t, got.online)
	require.Equal(t, testReasonAuthFailed, got.reason)
	require.Equal(t, int32(1), fc.calls.Load())

	var none *providerProbeCache
	none.put(key, probeResult{})
	none.forget("p1")
}

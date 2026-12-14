package httpapi

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeProbe counts calls and answers with the latency it is told to.
type fakeProbe struct {
	calls   atomic.Int32
	latency atomic.Int64
	gate    chan struct{} // when non-nil, each call waits on it
}

func (f *fakeProbe) probe(ctx context.Context, _ string) (bool, int64, string) {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return false, 0, "unreachable"
		}
	}
	return true, f.latency.Load(), ""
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

func TestProviderProbeCacheServesFreshResultWithoutProbing(t *testing.T) {
	t.Parallel()
	fp := &fakeProbe{}
	fp.latency.Store(120)
	clock := &probeClock{now: time.Unix(1_700_000_000, 0)}
	c := newProviderProbeCache(fp.probe)
	c.now = clock.Now

	first := c.get(context.Background(), "https://api.example.test")
	require.True(t, first.online)
	require.Equal(t, int64(120), first.latencyMS)
	require.Equal(t, int32(1), fp.calls.Load())

	clock.Advance(providerProbeTTL / 2)
	second := c.get(context.Background(), "https://api.example.test")
	require.Equal(t, first, second)
	require.Equal(t, int32(1), fp.calls.Load(), "a fresh result is served without a probe")

	// Another URL is probed on its own.
	c.get(context.Background(), "https://other.example.test")
	require.Equal(t, int32(2), fp.calls.Load())
}

func TestProviderProbeCacheServesStaleResultAndRefreshesInBackground(t *testing.T) {
	t.Parallel()
	fp := &fakeProbe{}
	fp.latency.Store(100)
	clock := &probeClock{now: time.Unix(1_700_000_000, 0)}
	c := newProviderProbeCache(fp.probe)
	c.now = clock.Now
	url := "https://api.example.test"

	c.get(context.Background(), url)
	require.Equal(t, int32(1), fp.calls.Load())

	// Stale: the next reads answer at once from the old result while one
	// background probe runs (held on the gate).
	clock.Advance(providerProbeTTL + time.Second)
	fp.gate = make(chan struct{})
	fp.latency.Store(300)
	stale := c.get(context.Background(), url)
	require.Equal(t, int64(100), stale.latencyMS)
	again := c.get(context.Background(), url)
	require.Equal(t, int64(100), again.latencyMS)
	require.Eventually(t, func() bool { return fp.calls.Load() == 2 }, time.Second, 5*time.Millisecond,
		"one background refresh, however many stale reads")

	close(fp.gate)
	require.Eventually(t, func() bool {
		return c.get(context.Background(), url).latencyMS == 300
	}, time.Second, 5*time.Millisecond, "the refreshed result replaces the stale one")
	require.Equal(t, int32(2), fp.calls.Load())
}

func TestProviderProbeCacheDoesNotCacheCancelledProbe(t *testing.T) {
	t.Parallel()
	fp := &fakeProbe{gate: make(chan struct{})}
	c := newProviderProbeCache(fp.probe)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res := c.get(ctx, "https://api.example.test")
	require.False(t, res.online)

	close(fp.gate)
	fp.gate = nil
	res = c.get(context.Background(), "https://api.example.test")
	require.True(t, res.online, "a cancelled request's failure was not cached")
	require.Equal(t, int32(2), fp.calls.Load())
}

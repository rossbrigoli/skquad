package httpapi

import (
	"context"
	"sync"
	"time"
)

// S-427: provider liveness probes are cached per base URL.
//
// GET /dashboard used to probe every active provider on each call. The
// probe is an HTTP GET to the provider's host (api.anthropic.com,
// api.openai.com, ...), so every dashboard read waited for the slowest
// provider: about 240 ms, and up to dashboardProbeTimeout when one was
// slow. The Agents, Squads and Dashboard pages all read /dashboard, some
// on a poll.
//
// The cache answers from the last result. A result older than the TTL is
// still served, and one background probe per URL refreshes it, so a
// request only waits when a URL has never been probed (the first
// dashboard read after start-up, or a provider whose URL just changed).
// The dashboard's online badge can therefore lag reality by about one TTL.

// providerProbeTTL is how long a probe result counts as fresh.
const providerProbeTTL = 60 * time.Second

type probeFunc func(ctx context.Context, url string) (online bool, latencyMS int64, probeErr string)

type probeResult struct {
	online    bool
	latencyMS int64
	err       string
	at        time.Time
}

type providerProbeCache struct {
	mu         sync.Mutex
	entries    map[string]probeResult
	refreshing map[string]bool
	ttl        time.Duration
	now        func() time.Time
	probe      probeFunc
}

func newProviderProbeCache(probe probeFunc) *providerProbeCache {
	return &providerProbeCache{
		entries:    map[string]probeResult{},
		refreshing: map[string]bool{},
		ttl:        providerProbeTTL,
		now:        time.Now,
		probe:      probe,
	}
}

// get returns the probe result for url. A cached result is returned at
// once; when it is stale a background refresh starts (at most one per
// URL). With no cached result it probes inline, bound to ctx.
func (c *providerProbeCache) get(ctx context.Context, url string) probeResult {
	c.mu.Lock()
	cached, ok := c.entries[url]
	if ok {
		if c.now().Sub(cached.at) >= c.ttl && !c.refreshing[url] {
			c.refreshing[url] = true
			// The refresh outlives the request that noticed the stale
			// entry: keep the request's values, drop its cancellation.
			go c.refresh(context.WithoutCancel(ctx), url)
		}
		c.mu.Unlock()
		return cached
	}
	c.mu.Unlock()

	res := c.run(ctx, url)
	// A cancelled request must not cache "unreachable" for a live
	// provider: keep the answer for this caller only.
	if ctx.Err() == nil {
		c.store(url, res)
	}
	return res
}

// refresh re-probes url on a context without the request's cancellation:
// the request that noticed the stale entry has usually finished by the
// time this runs. The probe timeout still bounds it.
func (c *providerProbeCache) refresh(parent context.Context, url string) {
	ctx, cancel := context.WithTimeout(parent, dashboardProbeTimeout)
	defer cancel()
	res := c.run(ctx, url)
	c.mu.Lock()
	c.entries[url] = res
	delete(c.refreshing, url)
	c.mu.Unlock()
}

func (c *providerProbeCache) run(ctx context.Context, url string) probeResult {
	online, latency, probeErr := c.probe(ctx, url)
	return probeResult{online: online, latencyMS: latency, err: probeErr, at: c.now()}
}

func (c *providerProbeCache) store(url string, res probeResult) {
	c.mu.Lock()
	c.entries[url] = res
	c.mu.Unlock()
}

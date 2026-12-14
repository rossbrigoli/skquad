package httpapi

import (
	"context"
	"strings"
	"sync"
	"time"
)

// S-427: provider health checks for the dashboard are cached.
//
// GET /dashboard used to check every active provider on each call, so
// every dashboard read waited for the slowest provider: about 240 ms, and
// up to dashboardProbeTimeout when one was slow. The Agents, Squads and
// Dashboard pages all read /dashboard, some on a poll.
//
// The cache answers from the last result. A result older than the TTL is
// still served, and one background check per key refreshes it, so a
// request only waits when a key has never been checked (the first
// dashboard read after start-up, or a provider just edited). The
// dashboard's health badge can therefore lag reality by about one TTL.
// Each key has at most one check running: readers that arrive while a
// key's first check runs wait for that check, so concurrent dashboards
// never call a provider more than once per key per TTL.
//
// S-429: the check is the credential check (the provider's model list
// with its stored key, as Settings > AI Models runs it), not a bare GET,
// which counted any answer, a 401 included, as healthy. Entries are keyed
// per provider (providerProbeKey); editing a provider forgets its entries,
// and a Settings recheck of the stored configuration replaces them.

// providerProbeTTL is how long a check result counts as fresh.
const providerProbeTTL = 60 * time.Second

// providerCheck runs one health check, bound to ctx.
type providerCheck func(ctx context.Context) probeResult

type probeResult struct {
	online    bool
	reason    string // testReason* value, or "" for a check that never ran
	latencyMS int64
	err       string
	at        time.Time
}

type providerProbeCache struct {
	mu         sync.Mutex
	entries    map[string]probeResult
	refreshing map[string]bool
	first      map[string]*probeCall // a key's first check, while it runs
	ttl        time.Duration
	now        func() time.Time
}

// probeCall is one running first check; done closes once res is set.
type probeCall struct {
	done chan struct{}
	res  probeResult
}

func newProviderProbeCache() *providerProbeCache {
	return &providerProbeCache{
		entries:    map[string]probeResult{},
		refreshing: map[string]bool{},
		first:      map[string]*probeCall{},
		ttl:        providerProbeTTL,
		now:        time.Now,
	}
}

// providerProbeKey keys a provider's check by everything it depends on
// that is stored on the provider row. The provider id leads, so forget
// can drop every entry of one provider.
func providerProbeKey(providerID, kind, baseURL string) string {
	return providerID + "\x00" + strings.ToLower(strings.TrimSpace(kind)) + "\x00" + strings.TrimSpace(baseURL)
}

// get returns the check result for key. A cached result is returned at
// once; when it is stale a background refresh runs check (at most one per
// key). With no cached result the caller waits for the key's first check,
// starting it if none runs, or until ctx ends.
func (c *providerProbeCache) get(ctx context.Context, key string, check providerCheck) probeResult {
	c.mu.Lock()
	cached, ok := c.entries[key]
	if ok {
		if c.now().Sub(cached.at) >= c.ttl && !c.refreshing[key] {
			c.refreshing[key] = true
			// The refresh outlives the request that noticed the stale
			// entry: keep the request's values, drop its cancellation.
			go c.refresh(context.WithoutCancel(ctx), key, check)
		}
		c.mu.Unlock()
		return cached
	}
	call, running := c.first[key]
	if !running {
		call = &probeCall{done: make(chan struct{})}
		c.first[key] = call
		// Shared by every waiter, so the caller that started it must not
		// cancel it: a cancelled request would otherwise hand the others
		// a failure for a healthy provider.
		go c.runFirst(context.WithoutCancel(ctx), key, call, check)
	}
	c.mu.Unlock()

	select {
	case <-call.done:
		return call.res
	case <-ctx.Done():
		// Not cached: only this caller sees it.
		return probeResult{reason: testReasonTimeout, err: "request ended before the check finished", at: c.now()}
	}
}

// runFirst runs a key's first check and caches it, unless forget dropped
// the call meanwhile (the provider was edited).
func (c *providerProbeCache) runFirst(parent context.Context, key string, call *probeCall, check providerCheck) {
	ctx, cancel := context.WithTimeout(parent, dashboardProbeTimeout)
	defer cancel()
	res := c.run(ctx, check)
	c.mu.Lock()
	if c.first[key] == call {
		c.entries[key] = res
		delete(c.first, key)
	}
	call.res = res
	c.mu.Unlock()
	close(call.done)
}

// refresh re-runs check on a context without the request's cancellation:
// the request that noticed the stale entry has usually finished by the
// time this runs. The probe timeout still bounds it.
func (c *providerProbeCache) refresh(parent context.Context, key string, check providerCheck) {
	ctx, cancel := context.WithTimeout(parent, dashboardProbeTimeout)
	defer cancel()
	res := c.run(ctx, check)
	c.mu.Lock()
	// A forget() while this ran (the provider was edited) wins: the
	// result describes the old configuration.
	if c.refreshing[key] {
		c.entries[key] = res
		delete(c.refreshing, key)
	}
	c.mu.Unlock()
}

func (c *providerProbeCache) run(ctx context.Context, check providerCheck) probeResult {
	res := check(ctx)
	res.at = c.now()
	return res
}

// put stores a result for key, stamped now. A nil cache (a Server built
// without buildServer) ignores it, as forget does.
func (c *providerProbeCache) put(key string, res probeResult) {
	if c == nil {
		return
	}
	res.at = c.now()
	c.mu.Lock()
	c.entries[key] = res
	c.mu.Unlock()
}

// forget drops every entry of one provider (after an edit, a delete or a
// deprecation), including a check in flight: its result is not cached.
func (c *providerProbeCache) forget(providerID string) {
	if c == nil {
		return
	}
	prefix := providerID + "\x00"
	c.mu.Lock()
	for key := range c.entries {
		if strings.HasPrefix(key, prefix) {
			delete(c.entries, key)
		}
	}
	for key := range c.refreshing {
		if strings.HasPrefix(key, prefix) {
			delete(c.refreshing, key)
		}
	}
	for key := range c.first {
		if strings.HasPrefix(key, prefix) {
			delete(c.first, key)
		}
	}
	c.mu.Unlock()
}

// Package policy implements the gateway-side cache client for the control
// plane's internal policy read API (design §5.1.5 / §5.2):
//
//	GET {CP}/internal/v1/policy?agent=<id>   (ETag / If-None-Match)
//
// The cache is FAIL-CLOSED: an entry is served only while it is within TTL;
// once expired, a fetch failure denies (ErrPolicyUnavailable) — the gateway
// never serves a stale grant set and never defaults to allow.
package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/skquad-ai/skquad/tool-gateway/internal/cpclient"
)

// ErrPolicyUnavailable means the policy for an agent could not be resolved
// (CP unreachable/error and no fresh cache entry). Callers must DENY.
var ErrPolicyUnavailable = errors.New("policy_unavailable")

// Grant is a single effective grant surfaced by the CP policy API
// (TG-2 wire shape: control-plane/internal/httpapi policyGrant). Typed
// drivers (web/rest/mcp/git) enforce on Config (resource floor),
// Ceiling and Constraints.
type Grant struct {
	ResourceID   string          `json:"resource_id"`
	ResourceType string          `json:"resource_type"`
	Config       json.RawMessage `json:"config,omitempty"`
	Constraints  json.RawMessage `json:"constraints,omitempty"`
	Ceiling      json.RawMessage `json:"ceiling,omitempty"`
	RiskTier     string          `json:"risk_tier,omitempty"`
	EgressClass  string          `json:"egress_class,omitempty"`
}

// Snapshot is the CP's answer for one agent: identity material needed to
// verify the bearer credential plus the effective grant set.
// CredentialHash is base64(std sha256(token)) — the same encoding the
// control plane uses (httpapi.hashCredential). The raw credential never
// leaves the CP.
//
// GitGatedRepos (optional, ADR-0025 D2) lists the push approval gates of
// every git resource, granted to this agent or not, so a push through an
// ungated resource for a gated repo is still held:
//
//	"git_gated_repos": [{"base_url": "https://github.com",
//	                     "repos": ["acme/api", "acme/*"],
//	                     "push_refs_confirm": ["refs/heads/main"]}]
//
// It stays raw so a malformed value gates pushes (the git driver reads
// it fail-closed) instead of failing the whole snapshot, which would
// deny every call. Absent, null or [] changes nothing.
type Snapshot struct {
	AgentID        string          `json:"agent_id"`
	CredentialHash string          `json:"credential_hash"`
	Grants         []Grant         `json:"grants"`
	GitGatedRepos  json.RawMessage `json:"git_gated_repos,omitempty"`
	// SquadNamespace (ADR-0030) is the agent's squad namespace, where its
	// per-agent browser pod runs in squad-namespace mode.
	SquadNamespace string    `json:"squad_namespace,omitempty"`
	FetchedAt      time.Time `json:"-"`
}

// Lookup returns the fresh-or-fetched snapshot for an agent, or
// ErrPolicyUnavailable when it must be denied.
type Lookup interface {
	Get(ctx context.Context, agentID string) (*Snapshot, error)
}

type entry struct {
	snapshot *Snapshot
	etag     string
	fetched  time.Time
}

// Client is a TTL+ETag cache over the CP policy endpoint. It is safe for
// concurrent use.
type Client struct {
	baseURL string
	ttl     time.Duration
	http    *http.Client

	mu        sync.Mutex
	entries   map[string]*entry
	inflight  map[string]*call // S-368: one CP fetch per agent at a time
	reachable bool             // any non-transport-error response since last failure
}

// call is one in-flight fetch shared by every concurrent Get for the
// same agent (single-flight, S-368).
type call struct {
	done chan struct{}
	snap *Snapshot
	err  error
}

// NewClient builds a policy cache client for cpBaseURL that attaches no
// credential (tests against a fake CP). The gateway uses
// NewEndpointClient with cpclient.WorkloadEndpoint; the CP's internal
// listener refuses calls without that token. timeout bounds each CP call.
func NewClient(cpBaseURL string, ttl, timeout time.Duration) *Client {
	return NewEndpointClient(cpclient.Endpoint{BaseURL: cpBaseURL}, ttl, timeout)
}

// NewEndpointClient builds a policy cache client for a CP endpoint
// (cpclient.WorkloadEndpoint in the gateway).
func NewEndpointClient(ep cpclient.Endpoint, ttl, timeout time.Duration) *Client {
	return &Client{
		baseURL:  ep.BaseURL,
		ttl:      ttl,
		http:     cpclient.NewEndpointClient(ep, timeout),
		entries:  make(map[string]*entry),
		inflight: make(map[string]*call),
	}
}

// Get resolves a snapshot for agentID. Fresh cache entries are served
// without a network call; stale/missing entries trigger a fetch. On fetch
// failure the result is always ErrPolicyUnavailable (fail-closed).
//
// S-368: concurrent misses for the same agent share ONE fetch (no
// stampede on TTL expiry). The shared fetch runs on a context detached
// from any single caller's cancellation (the HTTP client timeout still
// bounds it), so one aborted request can neither fail the others nor mark
// the control plane unreachable. Each caller still stops waiting when its
// own context ends.
func (c *Client) Get(ctx context.Context, agentID string) (*Snapshot, error) {
	if ctx == nil {
		return nil, fmt.Errorf("%w: nil context", ErrPolicyUnavailable)
	}
	c.mu.Lock()
	e := c.entries[agentID]
	if e != nil && time.Since(e.fetched) < c.ttl {
		c.mu.Unlock()
		return e.snapshot, nil
	}
	cl, joined := c.inflight[agentID]
	if !joined {
		cl = &call{done: make(chan struct{})}
		c.inflight[agentID] = cl
		fetchCtx := context.WithoutCancel(ctx)
		go func() {
			snap, err := c.fetch(fetchCtx, agentID, e)
			c.mu.Lock()
			delete(c.inflight, agentID)
			c.mu.Unlock()
			cl.snap, cl.err = snap, err
			close(cl.done)
		}()
	}
	c.mu.Unlock()

	select {
	case <-cl.done:
		return cl.snap, cl.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: request ended before policy resolved: %v", ErrPolicyUnavailable, ctx.Err())
	}
}

func (c *Client) fetch(ctx context.Context, agentID string, cached *entry) (*Snapshot, error) {
	u, err := url.Parse(c.baseURL + "/internal/v1/policy")
	if err != nil {
		return nil, fmt.Errorf("%w: bad CP base URL: %v", ErrPolicyUnavailable, err)
	}
	q := u.Query()
	q.Set("agent", agentID)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPolicyUnavailable, err)
	}
	if cached != nil && cached.etag != "" {
		req.Header.Set("If-None-Match", cached.etag)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		c.setReachable(false)
		// Fail-closed: expired/missing entry + CP error => deny. Never serve
		// stale grants, never allow.
		return nil, fmt.Errorf("%w: control plane unreachable: %v", ErrPolicyUnavailable, err)
	}
	defer resp.Body.Close()
	if err := c.checkIdentityAccepted(resp); err != nil {
		return nil, err
	}
	c.setReachable(true)

	switch resp.StatusCode {
	case http.StatusOK:
		return c.storeSnapshot(resp, agentID)
	case http.StatusNotModified:
		if cached == nil || cached.snapshot == nil {
			return nil, fmt.Errorf("%w: 304 without cached entry", ErrPolicyUnavailable)
		}
		// Refresh the TTL on the cached entry; content is unchanged.
		c.mu.Lock()
		c.entries[agentID] = &entry{snapshot: cached.snapshot, etag: cached.etag, fetched: time.Now()}
		c.mu.Unlock()
		return cached.snapshot, nil
	default:
		return nil, fmt.Errorf("%w: CP returned status %d", ErrPolicyUnavailable, resp.StatusCode)
	}
}

// checkIdentityAccepted fails when the CP refused the gateway's workload
// identity.
func (c *Client) checkIdentityAccepted(resp *http.Response) error {
	switch cpclient.ClassifyIdentityRejection(resp.StatusCode, resp.Body) {
	case cpclient.RejectedConfig:
		// S-359 (ADR-0021): the CP's internal listener answered but
		// refuses the gateway's identity for a reason that will not fix
		// itself (token missing or invalid, SA not mapped to the gateway
		// role, TokenReview not configured). Nothing will work until that
		// is fixed, so this is not "reachable": a misconfigured cut-over
		// keeps new pods NotReady instead of replacing working ones.
		c.setReachable(false)
		return fmt.Errorf("%w: control plane refused the gateway's workload identity (status %d)", ErrPolicyUnavailable, resp.StatusCode)
	case cpclient.RejectedTransient:
		// The CP could not check the identity right now (TokenReview
		// failed or was rate limited). Leave readiness as it was: a pod
		// the CP has already accepted stays in the Service, so a brief
		// kube-apiserver hiccup does not empty it, and a new pod that has
		// never been accepted stays NotReady. The call itself still fails
		// closed (the caller serves a fresh cached entry or denies).
		return fmt.Errorf("%w: control plane could not verify the gateway's workload identity (status %d)", ErrPolicyUnavailable, resp.StatusCode)
	default:
		return nil
	}
}

// storeSnapshot decodes a 200 policy answer for agentID and caches it.
func (c *Client) storeSnapshot(resp *http.Response, agentID string) (*Snapshot, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB cap
	if err != nil {
		return nil, fmt.Errorf("%w: reading policy: %v", ErrPolicyUnavailable, err)
	}
	var snap Snapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		return nil, fmt.Errorf("%w: decoding policy: %v", ErrPolicyUnavailable, err)
	}
	if snap.AgentID == "" {
		return nil, fmt.Errorf("%w: policy missing agent_id", ErrPolicyUnavailable)
	}
	if snap.AgentID != agentID {
		// S-368: never cache or serve another agent's snapshot.
		return nil, fmt.Errorf("%w: policy is for a different agent", ErrPolicyUnavailable)
	}
	snap.FetchedAt = time.Now()
	c.mu.Lock()
	c.entries[agentID] = &entry{snapshot: &snap, etag: resp.Header.Get("ETag"), fetched: snap.FetchedAt}
	c.mu.Unlock()
	return &snap, nil
}

// Reachable reports whether the CP answered the last attempted call at all
// (any HTTP status, except the internal listener refusing the gateway's
// workload identity: cpclient.ClassifyIdentityRejection; a transient
// refusal leaves the previous value). Used only for the readiness gate;
// it never widens a policy decision.
func (c *Client) Reachable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reachable
}

func (c *Client) setReachable(v bool) {
	c.mu.Lock()
	c.reachable = v
	c.mu.Unlock()
}

// Probe performs a best-effort policy fetch whose result is discarded; it
// exists to keep the reachability signal fresh between agent requests.
func (c *Client) Probe(ctx context.Context, agentID string) {
	_, _ = c.Get(ctx, agentID)
}

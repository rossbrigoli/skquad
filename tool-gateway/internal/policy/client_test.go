// Policy snapshot cache client tests (TTL + ETag, fail-closed). Fake
// credential hashes only.
package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const snapJSON = `{"agent_id":"agent-1","credential_hash":"ZmFrZS1oYXNoLURPLU5PVC1VU0U=","grants":[` +
	`{"resource_id":"res-1","resource_type":"rest","config":{"base_url":"https://example.test"},` +
	`"constraints":{"methods":["GET"]},"ceiling":{"require_confirmation":true},"risk_tier":"high","egress_class":"public"}]}`

// recorder is a small httptest handler wrapper capturing every request.
type recorder struct {
	mu       sync.Mutex
	calls    int32
	requests []*http.Request
}

func (r *recorder) record(req *http.Request) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req.Clone(context.Background()))
	return int(atomic.AddInt32(&r.calls, 1))
}

func (r *recorder) count() int { return int(atomic.LoadInt32(&r.calls)) }

func (r *recorder) last() *http.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[len(r.requests)-1]
}

// expire backdates an agent's cache entry so the next Get sees it as stale
// without sleeping.
func expire(t *testing.T, c *Client, agentID string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[agentID]
	require.True(t, ok, "expected cache entry for %q", agentID)
	e.fetched = time.Now().Add(-2 * c.ttl)
}

func TestNewClient(t *testing.T) {
	c := NewClient("http://cp.test", 30*time.Second, 2*time.Second)
	require.Equal(t, "http://cp.test", c.baseURL)
	require.Equal(t, 30*time.Second, c.ttl)
	require.NotNil(t, c.http)
	require.Equal(t, 2*time.Second, c.http.Timeout)
	require.NotNil(t, c.entries)
	require.Empty(t, c.entries)
	require.False(t, c.Reachable(), "a fresh client has not reached the CP yet")

	var _ Lookup = c // Client satisfies Lookup.
}

func TestGetHappyPathDecodesSnapshot(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/internal/v1/policy", r.URL.Path)
		require.Equal(t, "agent-1", r.URL.Query().Get("agent"))
		require.Empty(t, r.Header.Get("If-None-Match"), "first fetch must be unconditional")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	before := time.Now()
	s, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, 1, rec.count())
	require.Equal(t, "agent-1", s.AgentID)
	require.Equal(t, "ZmFrZS1oYXNoLURPLU5PVC1VU0U=", s.CredentialHash)
	require.Len(t, s.Grants, 1)
	g := s.Grants[0]
	require.Equal(t, "res-1", g.ResourceID)
	require.Equal(t, "rest", g.ResourceType)
	require.JSONEq(t, `{"base_url":"https://example.test"}`, string(g.Config))
	require.JSONEq(t, `{"methods":["GET"]}`, string(g.Constraints))
	require.JSONEq(t, `{"require_confirmation":true}`, string(g.Ceiling))
	require.Equal(t, "high", g.RiskTier)
	require.Equal(t, "public", g.EgressClass)
	require.False(t, s.FetchedAt.Before(before), "FetchedAt must be stamped at fetch time")
	require.True(t, c.Reachable())

	c.mu.Lock()
	e := c.entries["agent-1"]
	c.mu.Unlock()
	require.NotNil(t, e)
	require.Equal(t, `"v1"`, e.etag)
	require.Same(t, s, e.snapshot)
	require.Equal(t, s.FetchedAt, e.fetched)
}

func TestGetServesCacheWithinTTL(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Hour, 2*time.Second)
	first, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		s, err := c.Get(context.Background(), "agent-1")
		require.NoError(t, err)
		require.Same(t, first, s, "fresh entry must be served from cache")
	}
	require.Equal(t, 1, rec.count(), "only one upstream call within TTL")
}

func TestGetCacheIsPerAgent(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		id := r.URL.Query().Get("agent")
		_, _ = w.Write([]byte(`{"agent_id":"` + id + `","credential_hash":"h","grants":[]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Hour, 2*time.Second)
	a, err := c.Get(context.Background(), "agent-a")
	require.NoError(t, err)
	b, err := c.Get(context.Background(), "agent-b")
	require.NoError(t, err)
	require.Equal(t, "agent-a", a.AgentID)
	require.Equal(t, "agent-b", b.AgentID)
	require.Equal(t, 2, rec.count())

	_, err = c.Get(context.Background(), "agent-a")
	require.NoError(t, err)
	_, err = c.Get(context.Background(), "agent-b")
	require.NoError(t, err)
	require.Equal(t, 2, rec.count(), "each agent cached independently")
}

func TestGetZeroTTLAlwaysFetches(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 0, 2*time.Second)
	for i := 0; i < 3; i++ {
		_, err := c.Get(context.Background(), "agent-1")
		require.NoError(t, err)
	}
	require.Equal(t, 3, rec.count(), "TTL 0 disables caching")
}

func TestGetRefreshesAfterTTLWith200(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := rec.record(r)
		if n == 1 {
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte(`{"agent_id":"agent-1","credential_hash":"h1","grants":[]}`))
			return
		}
		require.Equal(t, `"v1"`, r.Header.Get("If-None-Match"))
		// Content changed: respond with a fresh body + new ETag.
		w.Header().Set("ETag", `"v2"`)
		_, _ = w.Write([]byte(`{"agent_id":"agent-1","credential_hash":"h2","grants":[{"resource_id":"r"}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	s1, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, "h1", s1.CredentialHash)

	expire(t, c, "agent-1")
	s2, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, 2, rec.count())
	require.Equal(t, "h2", s2.CredentialHash)
	require.Len(t, s2.Grants, 1)
	require.NotSame(t, s1, s2)

	c.mu.Lock()
	require.Equal(t, `"v2"`, c.entries["agent-1"].etag, "new ETag must replace old")
	c.mu.Unlock()

	// Fresh again: no third call.
	_, err = c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, 2, rec.count())
}

func TestGetNotModifiedReusesCachedSnapshot(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := rec.record(r)
		if n == 1 {
			w.Header().Set("ETag", `W/"abc"`)
			_, _ = w.Write([]byte(snapJSON))
			return
		}
		require.Equal(t, `W/"abc"`, r.Header.Get("If-None-Match"))
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	s1, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)

	expire(t, c, "agent-1")
	c.mu.Lock()
	staleFetched := c.entries["agent-1"].fetched
	c.mu.Unlock()

	s2, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Same(t, s1, s2, "304 must reuse the cached snapshot pointer")
	require.Equal(t, 2, rec.count())
	require.True(t, c.Reachable())

	c.mu.Lock()
	e := c.entries["agent-1"]
	c.mu.Unlock()
	require.Equal(t, `W/"abc"`, e.etag, "ETag preserved across 304")
	require.True(t, e.fetched.After(staleFetched), "304 must refresh the TTL")
	// FetchedAt on the snapshot itself reflects the original 200, not the 304.
	require.Equal(t, s1.FetchedAt, s2.FetchedAt)

	// TTL refreshed: served from cache, no third call.
	s3, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Same(t, s1, s3)
	require.Equal(t, 2, rec.count())
}

func TestGetNoETagMeansNoConditionalRequest(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	expire(t, c, "agent-1")
	_, err = c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, 2, rec.count())
	_, has := rec.last().Header["If-None-Match"]
	require.False(t, has, "no ETag cached => no If-None-Match header")
}

func TestGetNotModifiedWithoutCacheFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "304 without cached entry")
	require.Nil(t, s)
	require.True(t, c.Reachable(), "CP answered, so it is reachable")
	c.mu.Lock()
	require.Empty(t, c.entries)
	c.mu.Unlock()
}

func TestGetNotModifiedWithNilCachedSnapshotFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	// Defensive branch: an entry exists but has no snapshot.
	_, err := c.fetch(context.Background(), "agent-1", &entry{etag: `"x"`})
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "304 without cached entry")
}

func TestGetNon200StatusesFailClosed(t *testing.T) {
	for _, code := range []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusNoContent,
		http.StatusFound,
	} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// A body that would decode as a valid snapshot must still be
				// rejected for any non-200 status.
				if code == http.StatusFound {
					w.Header().Set("Location", "/elsewhere")
				}
				w.WriteHeader(code)
				_, _ = w.Write([]byte(snapJSON))
			}))
			defer srv.Close()

			c := NewClient(srv.URL, time.Minute, 2*time.Second)
			c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			s, err := c.Get(context.Background(), "agent-1")
			require.ErrorIs(t, err, ErrPolicyUnavailable)
			require.Nil(t, s)
			require.True(t, c.Reachable(), "any HTTP status counts as reachable")
		})
	}
}

func TestGetExpiredEntryAndUpstreamErrorDoesNotServeStale(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)

	fail.Store(true)
	expire(t, c, "agent-1")
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "status 500")
	require.Nil(t, s, "stale snapshot must never be served")

	// Repeated calls keep failing closed (stale entry not resurrected).
	_, err = c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)

	// Recovery: once the CP is healthy again, a 200 repopulates the cache.
	fail.Store(false)
	s, err = c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, "agent-1", s.AgentID)
}

func TestGetExpiredEntryAndTransportErrorFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(snapJSON))
	}))
	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.True(t, c.Reachable())

	srv.Close() // CP goes away.
	expire(t, c, "agent-1")
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "control plane unreachable")
	require.Nil(t, s)
	require.False(t, c.Reachable())
}

func TestGetFreshEntryServedEvenIfCPDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(snapJSON))
	}))
	c := NewClient(srv.URL, time.Hour, 2*time.Second)
	first, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	srv.Close()

	s, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err, "within TTL no network call is made")
	require.Same(t, first, s)
	require.True(t, c.Reachable(), "cache hit does not touch reachability")
}

func TestGetMalformedBodiesFailClosed(t *testing.T) {
	cases := map[string]string{
		"not json":         `not-json`,
		"empty body":       ``,
		"missing agent_id": `{"credential_hash":"h","grants":[]}`,
		"empty agent_id":   `{"agent_id":"","credential_hash":"h"}`,
		"wrong type":       `{"agent_id":42}`,
		"grants not array": `{"agent_id":"agent-1","grants":{}}`,
		"json null":        `null`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", `"v1"`)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			c := NewClient(srv.URL, time.Minute, 2*time.Second)
			s, err := c.Get(context.Background(), "agent-1")
			require.ErrorIs(t, err, ErrPolicyUnavailable)
			require.Nil(t, s)
			c.mu.Lock()
			require.Empty(t, c.entries, "a bad body must not be cached")
			c.mu.Unlock()
		})
	}
}

func TestGetMalformedRefreshDoesNotServeStale(t *testing.T) {
	var bad atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if bad.Load() {
			_, _ = w.Write([]byte(`{`))
			return
		}
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	bad.Store(true)
	expire(t, c, "agent-1")
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "decoding policy")
	require.Nil(t, s)
}

func TestGetBodyOverOneMiBIsRejected(t *testing.T) {
	// A valid JSON document whose size exceeds the 1 MiB cap is truncated
	// by the LimitReader and therefore fails to decode.
	pad := strings.Repeat("a", 1<<20)
	body := `{"agent_id":"agent-1","credential_hash":"` + pad + `","grants":[]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "decoding policy")
}

func TestGetBodyExactlyOneMiBIsAccepted(t *testing.T) {
	// The cap is inclusive of 1 MiB: a valid document of exactly 1<<20
	// bytes decodes; one byte more is truncated and rejected.
	build := func(size int) string {
		const head = `{"agent_id":"agent-1","credential_hash":"`
		const tail = `","grants":[]}`
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
	}
	for _, tc := range []struct {
		name string
		size int
		ok   bool
	}{
		{"exactly 1 MiB", 1 << 20, true},
		{"1 MiB plus one byte", 1<<20 + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := build(tc.size)
			require.Len(t, body, tc.size)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			s, err := NewClient(srv.URL, time.Minute, 2*time.Second).Get(context.Background(), "agent-1")
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, "agent-1", s.AgentID)
				require.Len(t, s.CredentialHash, tc.size-len(`{"agent_id":"agent-1","credential_hash":"","grants":[]}`))
				return
			}
			require.ErrorIs(t, err, ErrPolicyUnavailable)
			require.Contains(t, err.Error(), "decoding policy")
		})
	}
}

func TestGetBodyReadErrorFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Promise more bytes than are sent, then hijack and close the
		// connection so the client sees an unexpected EOF mid-body.
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"agent_id":"agent-1"`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		hj, ok := w.(http.Hijacker)
		require.True(t, ok)
		conn, _, err := hj.Hijack()
		require.NoError(t, err)
		_ = conn.Close()
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "reading policy")
	require.True(t, c.Reachable(), "headers were received, so CP is reachable")
}

func TestGetRejectsSnapshotForDifferentAgentID(t *testing.T) {
	// S-368: a snapshot for another agent is never served or cached.
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		_, _ = w.Write([]byte(`{"agent_id":"someone-else","credential_hash":"h"}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "different agent")
	require.Nil(t, s)
	_, err = c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Equal(t, 2, rec.count(), "the mismatched snapshot must not be cached")
	_, err = c.Get(context.Background(), "someone-else")
	require.NoError(t, err, "...and it is fine for the agent it belongs to")
}

func TestGetQueryEscapesAgentID(t *testing.T) {
	ids := []string{
		"agent with spaces",
		"a&agent=evil",
		"a/b?c=d#frag",
		"ünïcødé",
		"100%",
		"",
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			rec := &recorder{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				writeEcho(w, r)
			}))
			defer srv.Close()

			c := NewClient(srv.URL, time.Minute, 2*time.Second)
			_, err := c.Get(context.Background(), id)
			if id == "" {
				// The echoed snapshot has no agent_id: fail closed.
				require.ErrorIs(t, err, ErrPolicyUnavailable)
			} else {
				require.NoError(t, err)
			}
			r := rec.last()
			require.Equal(t, "/internal/v1/policy", r.URL.Path, "agent id must not leak into the path")
			q := r.URL.Query()
			require.Equal(t, []string{id}, q["agent"], "agent id must round-trip exactly as one value")
			require.Len(t, q, 1, "no injected query parameters")
		})
	}
}

func TestGetRawQueryEncoding(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "a b&c=d")
	require.NoError(t, err)
	require.Equal(t, "agent=a+b%26c%3Dd", rec.last().URL.RawQuery)
}

func TestGetBaseURLWithPathPrefix(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/cp", time.Minute, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, "/cp/internal/v1/policy", rec.last().URL.Path)
}

func TestGetBaseURLTrailingSlashYieldsDoubleSlash(t *testing.T) {
	// Documents current behavior: baseURL is concatenated verbatim, so a
	// trailing slash produces "//internal/v1/policy".
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/", time.Minute, 2*time.Second)
	_, _ = c.Get(context.Background(), "agent-1")
	require.Equal(t, 1, rec.count())
	require.Equal(t, "//internal/v1/policy", rec.last().URL.Path)
}

func TestGetBadBaseURL(t *testing.T) {
	c := NewClient("://not a url", time.Minute, time.Second)
	c.setReachable(true)
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "bad CP base URL")
	require.Nil(t, s)
	require.True(t, c.Reachable(), "URL parse failure does not touch reachability")
}

func TestGetUnsupportedSchemeIsTransportError(t *testing.T) {
	c := NewClient("ftp://cp.invalid", time.Minute, time.Second)
	c.setReachable(true)
	_, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "control plane unreachable")
	require.False(t, c.Reachable())
}

func TestGetNilContextFailsClosed(t *testing.T) {
	c := NewClient("http://cp.invalid", time.Minute, time.Second)
	// A nil context exercises the NewRequestWithContext error branch.
	var nilCtx context.Context
	_, err := c.Get(nilCtx, "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
}

func TestGetCanceledContextFailsClosed(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 2*time.Second)
	c.setReachable(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Get(ctx, "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.ErrorContains(t, err, "request ended before policy resolved")
	// S-368: a caller-side cancellation says nothing about the CP.
	require.True(t, c.Reachable())
	// The detached fetch still completes and warms the cache.
	require.Eventually(t, func() bool { return rec.count() == 1 }, 2*time.Second, time.Millisecond)
	require.Eventually(t, func() bool {
		_, err := c.Get(context.Background(), "agent-1")
		return err == nil
	}, 2*time.Second, time.Millisecond)
	require.Equal(t, 1, rec.count())
}

func TestGetTimeoutFailsClosed(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	c := NewClient(srv.URL, time.Minute, 50*time.Millisecond)
	_, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Contains(t, err.Error(), "control plane unreachable")
	require.False(t, c.Reachable())
}

func TestReachableTransitions(t *testing.T) {
	var mode atomic.Int32 // 0 = 200, 1 = 503
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if mode.Load() == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(snapJSON))
	}))
	c := NewClient(srv.URL, 0, 2*time.Second) // TTL 0: every Get hits the CP.
	require.False(t, c.Reachable(), "initially unknown => false")

	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.True(t, c.Reachable(), "200 => reachable")

	mode.Store(1)
	_, err = c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.True(t, c.Reachable(), "5xx still means the CP answered")

	srv.Close()
	_, err = c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.False(t, c.Reachable(), "transport error => unreachable")

	// Back up on a new server: reachability recovers.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(snapJSON))
	}))
	defer srv2.Close()
	c.baseURL = srv2.URL
	_, err = c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.True(t, c.Reachable())
}

func TestSetReachable(t *testing.T) {
	c := NewClient("http://cp.test", time.Minute, time.Second)
	c.setReachable(true)
	require.True(t, c.Reachable())
	c.setReachable(true)
	require.True(t, c.Reachable())
	c.setReachable(false)
	require.False(t, c.Reachable())
}

func TestProbe(t *testing.T) {
	rec := &recorder{}
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Hour, 2*time.Second)
	require.False(t, c.Reachable())
	c.Probe(context.Background(), "probe-agent")
	require.Equal(t, 1, rec.count())
	require.Equal(t, "probe-agent", rec.last().URL.Query().Get("agent"))
	require.True(t, c.Reachable())

	// Probe goes through the cache: a fresh entry means no network call.
	c.Probe(context.Background(), "probe-agent")
	require.Equal(t, 1, rec.count())

	// Probe swallows errors (no panic, no return) but still updates state.
	down.Store(true)
	c.Probe(context.Background(), "other-agent")
	require.Equal(t, 2, rec.count())
	require.True(t, c.Reachable())
}

func TestProbeUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	srv.Close()

	c := NewClient(srv.URL, time.Minute, time.Second)
	c.setReachable(true)
	c.Probe(context.Background(), "agent-1")
	require.False(t, c.Reachable())
}

func TestGetConcurrentSafe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("agent")
		w.Header().Set("ETag", `"e-`+id+`"`)
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(`{"agent_id":"` + id + `"}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Millisecond, 2*time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := []string{"a", "b", "c", "d"}[i%4]
			for j := 0; j < 10; j++ {
				s, err := c.Get(context.Background(), id)
				if err != nil {
					t.Errorf("Get(%s): %v", id, err)
					return
				}
				if s.AgentID != id {
					t.Errorf("Get(%s) returned %s", id, s.AgentID)
					return
				}
				_ = c.Reachable()
			}
		}(i)
	}
	wg.Wait()
	require.True(t, c.Reachable())
}

// writeEcho answers with a minimal snapshot for the requested agent.
func writeEcho(w http.ResponseWriter, r *http.Request) {
	b, _ := json.Marshal(map[string]string{"agent_id": r.URL.Query().Get("agent")})
	_, _ = w.Write(b)
}

func TestGetSingleFlightPerAgent(t *testing.T) {
	// S-368: concurrent misses for one agent share one CP fetch.
	release := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 5*time.Second)
	const n = 32
	results := make(chan *Snapshot, 2*n)
	errs := make(chan error, 2*n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		for _, id := range []string{"agent-a", "agent-b"} {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				s, err := c.Get(context.Background(), id)
				if err != nil {
					errs <- err
					return
				}
				if s.AgentID != id {
					errs <- fmt.Errorf("got %s for %s", s.AgentID, id)
					return
				}
				results <- s
			}(id)
		}
	}
	require.Eventually(t, func() bool { return calls.Load() == 2 }, 2*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond) // give any stampede a chance to show
	close(release)
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Fatal(err)
	}
	require.Len(t, results, 2*n)
	require.EqualValues(t, 2, calls.Load(), "one fetch per agent, not one per caller")
}

func TestGetSingleFlightSharesFailureWithoutCachingIt(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 5*time.Second)
	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Get(context.Background(), "agent-1"); errors.Is(err, ErrPolicyUnavailable) {
				failed.Add(1)
			}
		}()
	}
	require.Eventually(t, func() bool { return calls.Load() == 1 }, 2*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	require.EqualValues(t, 8, failed.Load(), "every waiter sees the shared failure")
	require.EqualValues(t, 1, calls.Load())

	// The failure is not cached: the next Get fetches again.
	fail.Store(false)
	s, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, "agent-1", s.AgentID)
	require.EqualValues(t, 2, calls.Load())
}

func TestGetOneCallerCancelDoesNotFailOthers(t *testing.T) {
	// S-368: the leader's cancellation must not abort the shared fetch,
	// fail the other waiters, or mark the CP unreachable.
	release := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		writeEcho(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, time.Minute, 5*time.Second)
	c.setReachable(true)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := c.Get(leaderCtx, "agent-1")
		leaderErr <- err
	}()
	require.Eventually(t, func() bool { return calls.Load() == 1 }, 2*time.Second, time.Millisecond)

	followerRes := make(chan error, 1)
	go func() {
		s, err := c.Get(context.Background(), "agent-1")
		if err == nil && s.AgentID != "agent-1" {
			err = fmt.Errorf("wrong snapshot %s", s.AgentID)
		}
		followerRes <- err
	}()

	cancelLeader()
	select {
	case err := <-leaderErr:
		require.ErrorIs(t, err, ErrPolicyUnavailable)
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled caller must stop waiting")
	}
	require.True(t, c.Reachable(), "caller cancel must not mark the CP unreachable")

	close(release)
	select {
	case err := <-followerRes:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("follower never got the shared result")
	}
	require.EqualValues(t, 1, calls.Load())
	require.True(t, c.Reachable())
}

// TestGetDecodesGitGatedRepos: git_gated_repos (ADR-0025 D2) is optional
// and kept raw. An older control plane omits it; a malformed value still
// decodes (the git driver reads it fail-closed) instead of failing the
// whole snapshot; unknown fields such as the CP's generation are ignored.
func TestGetDecodesGitGatedRepos(t *testing.T) {
	const base = `{"agent_id":"agent-1","credential_hash":"ZmFrZS1oYXNoLURPLU5PVC1VU0U=","generation":7,"grants":[]`
	cases := []struct {
		name string
		body string
		want string
	}{
		{"absent", base + `}`, ""},
		{"null", base + `,"git_gated_repos":null}`, "null"},
		{"list", base + `,"git_gated_repos":[{"base_url":"https://github.com","repos":["acme/api"],"push_refs_confirm":["refs/heads/main"]}]}`,
			`[{"base_url":"https://github.com","repos":["acme/api"],"push_refs_confirm":["refs/heads/main"]}]`},
		{"malformed", base + `,"git_gated_repos":"oops"}`, `"oops"`},
		{"unknown field", base + `,"some_future_field":{"x":1}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			snap, err := NewClient(srv.URL, time.Minute, time.Second).Get(context.Background(), "agent-1")
			require.NoError(t, err)
			require.Equal(t, "agent-1", snap.AgentID)
			require.Equal(t, tc.want, string(snap.GitGatedRepos))
		})
	}
}

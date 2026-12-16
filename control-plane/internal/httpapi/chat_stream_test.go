// ADR-0031 (S-477): chat event stream tests. These run against a real
// HTTP server because the stream depends on flushing. They shorten the
// package timing vars, so they must not call t.Parallel.

package httpapi

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type chatStreamFixture struct {
	handler http.Handler
	srv     *httptest.Server
	squad   domain.Squad
	agent   domain.Agent
}

func newChatStreamFixture(t *testing.T, streaming bool) *chatStreamFixture {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	cfg.ChatStreaming = streaming
	handler := newTestServer(cfg, storage.NewMemoryStore(), serverDeps{oidcAuth: headerOIDC{
		authOwner: {Issuer: testIssuer, Subject: "own-1", Email: "owner@example.com", EmailVerified: true, Name: "Owner"},
		authAdmin: {Issuer: testIssuer, Subject: "adm-1", Email: adminEmail, EmailVerified: true, Name: "Admin", Groups: []string{platformAdminGroup}},
		authAlice: {Issuer: testIssuer, Subject: "alice-1", Email: aliceEmail, EmailVerified: true, Name: "Alice"},
	}, crWriter: &fakeCRWriter{}})
	squad, agent := createSquadWithAgent(t, handler, authOwner, "Stream Squad", "Streamer")
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &chatStreamFixture{handler: handler, srv: srv, squad: squad, agent: agent}
}

// shortenChatStreamTimings sets the stream timings for one test.
func shortenChatStreamTimings(t *testing.T, ping, maxAge, jitter time.Duration) {
	t.Helper()
	oldPing, oldAge, oldJitter := chatStreamPingInterval, chatStreamMaxAge, chatStreamMaxJitter
	chatStreamPingInterval, chatStreamMaxAge, chatStreamMaxJitter = ping, maxAge, jitter
	t.Cleanup(func() {
		chatStreamPingInterval, chatStreamMaxAge, chatStreamMaxJitter = oldPing, oldAge, oldJitter
	})
}

func (f *chatStreamFixture) open(t *testing.T, ctx context.Context, authorization string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		f.srv.URL+pathAgentsPrefix+f.agent.ID+"/chat/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Last-Event-ID", "some-turn:7") // accepted and ignored
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	return resp
}

func TestChatStreamOffAnswers404(t *testing.T) {
	f := newChatStreamFixture(t, false)
	resp := f.open(t, context.Background(), authOwner)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestChatStreamPingsThenClosesAtMaxAge(t *testing.T) {
	shortenChatStreamTimings(t, 20*time.Millisecond, 300*time.Millisecond, 0)
	f := newChatStreamFixture(t, true)

	started := time.Now()
	resp := f.open(t, context.Background(), authOwner)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	require.Equal(t, "no-cache, no-transform", resp.Header.Get("Cache-Control"))

	// The whole body ends when the server closes the stream at max age.
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.GreaterOrEqual(t, time.Since(started), 300*time.Millisecond)
	text := string(body)
	require.True(t, strings.HasPrefix(text, "retry: 3000\n: connected\n\n"), text)
	require.GreaterOrEqual(t, strings.Count(text, chatStreamPingFrame), 2, text)
	require.Eventually(t, func() bool { return metricValue(t, metrics.ChatStreamsOpen) == 0 },
		time.Second, 10*time.Millisecond, "the slot is released when the stream ends")
}

func TestChatStreamFirstChunkArrivesBeforeAnyPing(t *testing.T) {
	shortenChatStreamTimings(t, time.Hour, time.Hour, 0)
	f := newChatStreamFixture(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resp := f.open(t, ctx, authOwner)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	// Read the first event without waiting for the stream to end: it is
	// flushed at once, not buffered.
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "retry: 3000\n", line)
}

func TestChatStreamVisibility(t *testing.T) {
	shortenChatStreamTimings(t, time.Hour, 50*time.Millisecond, 0)
	f := newChatStreamFixture(t, true)

	// A platform admin can follow any agent's chat.
	resp := f.open(t, context.Background(), authAdmin)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// A user outside the squad is refused by the squad access check.
	resp = f.open(t, context.Background(), authAlice)
	resp.Body.Close()
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, resp.StatusCode)

	// A squad member with read access is still refused: agent replies are
	// for the owner and platform admins (the chat history's rule).
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, pathSquadsPrefix+f.squad.ID+"/access-grants",
		map[string]any{"grantee_type": "user", "grantee_id": mustUserID(t, f.handler, authAlice), "permissions": "read"},
		http.StatusCreated, &map[string]any{})
	resp = f.open(t, context.Background(), authAlice)
	resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestChatStreamPerAgentUserLimit(t *testing.T) {
	shortenChatStreamTimings(t, time.Hour, time.Hour, 0)
	f := newChatStreamFixture(t, true)
	before := metricValue(t, metrics.ChatStreamsRejected.WithLabelValues("agent_user"))

	ctx, cancel := context.WithCancel(context.Background())
	var open []*http.Response
	for range chatStreamMaxPerAgentUser {
		resp := f.open(t, ctx, authOwner)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		open = append(open, resp)
	}
	require.Equal(t, float64(chatStreamMaxPerAgentUser), metricValue(t, metrics.ChatStreamsOpen))

	resp := f.open(t, context.Background(), authOwner)
	resp.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.Equal(t, "30", resp.Header.Get("Retry-After"))
	require.Equal(t, before+1, metricValue(t, metrics.ChatStreamsRejected.WithLabelValues("agent_user")))

	// Another user (here an admin) has their own allowance.
	adminCtx, adminCancel := context.WithCancel(context.Background())
	adminResp := f.open(t, adminCtx, authAdmin)
	require.Equal(t, http.StatusOK, adminResp.StatusCode)
	adminCancel()
	adminResp.Body.Close()

	// Closing the client side (a closed tab) ends the server stream and
	// frees every slot.
	cancel()
	for _, r := range open {
		r.Body.Close()
	}
	require.Eventually(t, func() bool { return metricValue(t, metrics.ChatStreamsOpen) == 0 },
		2*time.Second, 10*time.Millisecond, "a closed client releases its slot")
}

func TestChatStreamLimiter(t *testing.T) {
	l := newChatStreamLimiter(3, 2)
	require.Equal(t, "", l.acquire("a/u"))
	require.Equal(t, "", l.acquire("a/u"))
	require.Equal(t, "agent_user", l.acquire("a/u"))
	require.Equal(t, "", l.acquire("b/u"))
	require.Equal(t, "replica", l.acquire("c/u"), "the replica cap wins over a free per-key slot")
	l.release("a/u")
	require.Equal(t, 1, l.perKey["a/u"])
	l.release("a/u")
	_, kept := l.perKey["a/u"]
	require.False(t, kept, "an empty key is dropped")
	require.Equal(t, "", l.acquire("c/u"))
	require.Equal(t, 2, l.total)
	// Undo the gauge changes this test made.
	l.release("b/u")
	l.release("c/u")
}

func TestChatStreamLifetimeJitter(t *testing.T) {
	shortenChatStreamTimings(t, time.Hour, 10*time.Minute, time.Minute)
	for range 50 {
		d := chatStreamLifetime()
		require.GreaterOrEqual(t, d, 10*time.Minute)
		require.Less(t, d, 11*time.Minute)
	}
	chatStreamMaxJitter = 0
	require.Equal(t, 10*time.Minute, chatStreamLifetime())
}

// metricValue reads a gauge or counter.
func metricValue(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var out dto.Metric
	require.NoError(t, m.Write(&out))
	if out.Gauge != nil {
		return out.Gauge.GetValue()
	}
	return out.Counter.GetValue()
}

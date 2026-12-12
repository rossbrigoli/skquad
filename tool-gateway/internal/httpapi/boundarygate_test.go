// S-364 follow-up: every tool dispatch route is gated on the cached
// boundary verifier result, not only /readyz. A kept-alive connection or
// a client dialling the pod IP directly must not be served while the
// egress fence is unconfirmed.
package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// toggleVerifier is a cached-state verifier the test flips.
type toggleVerifier struct {
	applied atomic.Bool
	calls   atomic.Int64
}

func (v *toggleVerifier) Verify(context.Context) boundary.FenceState {
	v.calls.Add(1)
	return boundary.FenceState{Applied: v.applied.Load(), Verifier: "toggle"}
}

// dispatchRoutes lists every tool dispatch route (all handlers that also
// honour the kill switch).
var dispatchRoutes = []struct {
	method, path, body string
}{
	{http.MethodPost, "/v1/echo", `{}`},
	{http.MethodPost, "/v1/web/fetch", `{"url":"https://example.com/"}`},
	{http.MethodPost, "/v1/rest/res-1", `{"method":"GET","path":"/"}`},
	{http.MethodPost, "/v1/mcp/res-1/call", `{"tool":"t","arguments":{}}`},
	{http.MethodPost, "/v1/ssh/res-1", `{"tool":"ssh_exec","host":"lab-1","command":"uptime"}`},
	{http.MethodPost, "/internal/mcp/enumerate", `{}`},
	{http.MethodGet, "/git/res-1/acme/repo.git/info/refs?service=git-upload-pack", ``},
	{http.MethodPost, "/git/res-1/acme/repo.git/git-upload-pack", `0000`},
}

func newGateServer(t *testing.T, v boundary.Verifier) (*Server, *cpStub, *strings.Builder) {
	t.Helper()
	st := newCPStub(t)
	st.set("agent-1", auth.HashCredential(testToken))
	pc := policy.NewClient(st.srv.URL, time.Hour, 2*time.Second, "")
	auditBuf := &strings.Builder{}
	enabled := &atomic.Bool{}
	enabled.Store(true)
	srv := New(Deps{
		Policy:        pc,
		PolicyClient:  pc,
		Boundary:      v,
		Audit:         audit.NewStdoutEmitter(auditBuf),
		Enabled:       enabled,
		Drivers:       map[string]drivers.Driver{"echo": drivers.Echo{}},
		InternalToken: "internal-token",
	})
	return srv, st, auditBuf
}

func doRoute(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Skquad-Agent-ID", "agent-1")
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Skquad-Internal-Token", "internal-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBoundaryGateRefusesEveryDispatchRoute(t *testing.T) {
	for name, v := range map[string]boundary.Verifier{
		"none":     boundary.NoneVerifier{},
		"nil":      nil, // unset verifier fails closed
		"unproven": &toggleVerifier{},
	} {
		t.Run(name, func(t *testing.T) {
			srv, st, auditBuf := newGateServer(t, v)
			for _, rt := range dispatchRoutes {
				rec := doRoute(srv, rt.method, rt.path, rt.body)
				if rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("%s %s: status %d, want 503 (body %s)", rt.method, rt.path, rec.Code, rec.Body.String())
				}
				var out map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatalf("%s %s: bad JSON %q: %v", rt.method, rt.path, rec.Body.String(), err)
				}
				if out["error"] != "boundary_unconfirmed" || out["message"] != msgBoundaryUnconfirmed {
					t.Fatalf("%s %s: body %v", rt.method, rt.path, out)
				}
				if !strings.Contains(auditBuf.String(), `"boundary_unconfirmed"`) {
					t.Fatalf("%s %s: refusal not audited: %s", rt.method, rt.path, auditBuf.String())
				}
			}
			// The gate runs before authn: no policy fetch for a refused call.
			if n := st.callCount(); n != 0 {
				t.Fatalf("CP called %d times while the fence was unconfirmed", n)
			}

			// Health, verify-boundary and readiness are not gated by it.
			if rec := get(t, srv, "/healthz"); rec.Code != http.StatusOK {
				t.Fatalf("/healthz = %d", rec.Code)
			}
			if rec := get(t, srv, "/internal/verify-boundary"); rec.Code != http.StatusOK {
				t.Fatalf("/internal/verify-boundary = %d", rec.Code)
			}
			rec := get(t, srv, "/readyz")
			if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "boundary_unconfirmed") ||
				!strings.Contains(rec.Body.String(), "fence not confirmed") {
				t.Fatalf("/readyz = %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestBoundaryGateFollowsVerifierState(t *testing.T) {
	v := &toggleVerifier{}
	v.applied.Store(true)
	srv, _, _ := newGateServer(t, v)

	// Applied: the gate passes and the call is served.
	if rec := doEcho(t, srv, "agent-1", testToken, `{"msg":"hi"}`); rec.Code != http.StatusOK {
		t.Fatalf("applied: status %d (%s)", rec.Code, rec.Body.String())
	}
	// Every other route gets past the gate too (it may fail later for
	// its own reasons, but never with boundary_unconfirmed).
	for _, rt := range dispatchRoutes {
		rec := doRoute(srv, rt.method, rt.path, rt.body)
		if strings.Contains(rec.Body.String(), "boundary_unconfirmed") {
			t.Fatalf("applied: %s %s refused by the gate: %s", rt.method, rt.path, rec.Body.String())
		}
	}

	// Fence lost (e.g. a long-lived keep-alive connection that readiness
	// cannot drain): refused on the next request.
	v.applied.Store(false)
	rec := doEcho(t, srv, "agent-1", testToken, `{}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "boundary_unconfirmed") {
		t.Fatalf("lost: status %d (%s)", rec.Code, rec.Body.String())
	}

	// Fence back: served again.
	v.applied.Store(true)
	if rec := doEcho(t, srv, "agent-1", testToken, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("restored: status %d", rec.Code)
	}
}

func TestBoundaryGateKillSwitchWinsAndStaticPasses(t *testing.T) {
	// Kill switch is checked first: its error, not the boundary one.
	st := newCPStub(t)
	st.set("agent-1", auth.HashCredential(testToken))
	srv, _, _ := newTestServer(t, st, time.Hour, false)
	srv.deps.Boundary = boundary.NoneVerifier{}
	if rec := doEcho(t, srv, "agent-1", testToken, `{}`); !strings.Contains(rec.Body.String(), "gateway_disabled") {
		t.Fatalf("kill switch should win: %s", rec.Body.String())
	}

	// static reports applied: behaviour unchanged.
	srv2, _, _ := newTestServer(t, st, time.Hour, true)
	if rec := doEcho(t, srv2, "agent-1", testToken, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("static verifier: status %d (%s)", rec.Code, rec.Body.String())
	}
}

// The gate reads the probe verifier's cached result: serving requests
// never dials the canary.
func TestBoundaryGateDoesNoIO(t *testing.T) {
	var dials atomic.Int64
	blocked := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	p, err := boundary.NewProbeVerifier(boundary.ProbeOptions{
		Canary:          "kubernetes.default.svc:443",
		RequiredBlocked: 3,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, blocked
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newGateServer(t, p)

	for i := 0; i < 20; i++ {
		if rec := doEcho(t, srv, "agent-1", testToken, `{}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("before any probe: status %d", rec.Code)
		}
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("requests dialled the canary %d times", n)
	}

	for i := 0; i < 3; i++ {
		p.ProbeOnce(context.Background())
	}
	for i := 0; i < 20; i++ {
		if rec := doEcho(t, srv, "agent-1", testToken, `{}`); rec.Code != http.StatusOK {
			t.Fatalf("after confirmation: status %d (%s)", rec.Code, rec.Body.String())
		}
	}
	if n := dials.Load(); n != 3 {
		t.Fatalf("dials = %d, want only the 3 background probes", n)
	}
}

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

type unavailableDriver struct{}

func (unavailableDriver) Name() string { return "browser" }
func (unavailableDriver) Handle(context.Context, *drivers.Request) (*drivers.Response, error) {
	return nil, drivers.Unavailable("browser_starting", 5*time.Second)
}

// S-375: a per-agent browser pod that is not reachable yet is a 503
// browser_starting with Retry-After, not a 502 mcp_failed, so the agent
// runtime can wait and retry.
func TestBrowserStartingIs503WithRetryAfter(t *testing.T) {
	cp := newFakeConfCP(policy.Snapshot{
		AgentID:        "agent-1",
		CredentialHash: auth.HashCredential(confTestToken),
		Grants: []policy.Grant{{
			ResourceID:   "res-1",
			ResourceType: "mcp",
			Config:       json.RawMessage(`{"driver":"browser"}`),
		}},
	})
	srv := httptest.NewServer(cp.handler())
	t.Cleanup(srv.Close)
	auditBuf := &bytes.Buffer{}
	gw := New(Deps{
		Policy:       policy.NewClient(srv.URL, time.Hour, 2*time.Second, ""),
		Boundary:     boundary.StaticVerifier{},
		Audit:        audit.NewStdoutEmitter(auditBuf),
		Confirmation: confirmation.NewClient(srv.URL, 2*time.Second, ""),
		Drivers:      map[string]drivers.Driver{"browser": unavailableDriver{}},
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/mcp/res-1/call", strings.NewReader(`{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`))
	req.Header.Set("X-Skquad-Agent-ID", "agent-1")
	req.Header.Set("Authorization", "Bearer "+confTestToken)
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}
	body := decodeErr(t, rec)
	if body["error"] != "browser_starting" {
		t.Fatalf("error = %q, want browser_starting", body["error"])
	}
	if !strings.Contains(auditBuf.String(), "browser_starting") {
		t.Fatal("audit event missing the browser_starting reason")
	}
}

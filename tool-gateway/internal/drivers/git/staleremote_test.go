package git

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

func snapWithGitGrants(grants ...policy.Grant) *policy.Snapshot {
	return &policy.Snapshot{AgentID: "a1", Grants: grants}
}

func TestFindStaleCandidate(t *testing.T) {
	snap := snapWithGitGrants(
		policy.Grant{ResourceID: "other-res", ResourceType: "rest"},
		policy.Grant{
			ResourceID:   "new-git-res",
			ResourceType: "git",
			Ceiling:      json.RawMessage(`{"allow_push":true,"repos_allow":["rossbrigoli/skquad"]}`),
			Config:       json.RawMessage(`{"base_url":"https://github.com"}`),
		},
	)
	c := FindStaleCandidate(snap, "rossbrigoli/skquad")
	if c.ResourceID != "new-git-res" {
		t.Fatalf("candidate = %+v, want new-git-res", c)
	}
	if c.BaseURL != "https://github.com" {
		t.Fatalf("base url = %q", c.BaseURL)
	}
	if c := FindStaleCandidate(snap, "rossbrigoli/other"); c.ResourceID != "" {
		t.Fatalf("unexpected candidate for unmatched repo: %+v", c)
	}
	if c := FindStaleCandidate(nil, "x/y"); c.ResourceID != "" {
		t.Fatal("nil snapshot must yield no candidate")
	}
	// Glob patterns work too (ceiling may use wildcards).
	glob := snapWithGitGrants(policy.Grant{
		ResourceID: "g", ResourceType: "git",
		Ceiling: json.RawMessage(`{"repos_allow":["rossbrigoli/*"]}`),
	})
	if c := FindStaleCandidate(glob, "rossbrigoli/anything"); c.ResourceID != "g" {
		t.Fatalf("glob candidate = %+v", c)
	}
}

func stalePkt(s string) string { return pkt(s) }

func TestRenderStaleErrorReceivePack(t *testing.T) {
	// Classic (v1) receive-pack command section: one ref.
	old := strings.Repeat("a", 40)
	new := strings.Repeat("b", 40)
	cmd := stalePkt(old + " " + new + " refs/heads/main\x00report-status\n")
	body := strings.NewReader(cmd)

	r := httptest.NewRequest(http.MethodPost, "/git/dead-res/rossbrigoli/skquad.git/git-receive-pack", body)
	r.Header.Set("Content-Encoding", "")
	w := httptest.NewRecorder()

	cand := StaleCandidate{ResourceID: "live-res", SetURL: "http://gw/git/live-res/rossbrigoli/skquad.git"}
	RenderStaleError(w, r, cand, "rossbrigoli/skquad", "git-receive-pack", false)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (protocol-level report)", w.Code)
	}
	if got := w.Header().Get("X-Skquad-Error"); got != "git_remote_stale" {
		t.Fatalf("X-Skquad-Error = %q", got)
	}
	b := w.Body.String()
	for _, want := range []string{"unpack ng", "ng refs/heads/main", "git_remote_stale", "git remote set-url origin http://gw/git/live-res/rossbrigoli/skquad.git", "0000"} {
		if !strings.Contains(b, want) {
			t.Fatalf("report-status missing %q in:\n%s", want, b)
		}
	}
	// Every reported line must be a well-formed pkt-line.
	for _, line := range strings.Split(strings.TrimSuffix(b, "0000"), "\n") {
		if line == "" {
			continue
		}
		if len(line) < 4 {
			t.Fatalf("short pkt-line %q", line)
		}
	}
}

func TestRenderStaleErrorV2ReceivePack(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/git/dead/rossbrigoli/skquad.git/git-receive-pack", nil)
	r.Header.Set("X-Git-Protocol", "version=2")
	w := httptest.NewRecorder()
	RenderStaleError(w, r, StaleCandidate{ResourceID: "live"}, "rossbrigoli/skquad", "git-receive-pack", false)
	if !strings.HasPrefix(w.Body.String(), "# v2 receive-pack responder\n") {
		t.Fatalf("v2 banner missing:\n%s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "unpack ng") {
		t.Fatal("v2 report must carry unpack ng")
	}
}

func TestRenderStaleErrorNoCandidate(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/git/dead/rossbrigoli/skquad.git/info/refs?service=git-upload-pack", nil)
	w := httptest.NewRecorder()
	RenderStaleError(w, r, StaleCandidate{}, "rossbrigoli/skquad", "git-upload-pack", true)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	if got := w.Header().Get("X-Skquad-Error"); got != "no_git_grant" {
		t.Fatalf("X-Skquad-Error = %q", got)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("content-type = %q, want text/plain (git prints it)", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "ERROR: skquad: no_git_grant") || !strings.Contains(body, "stale remote") {
		t.Fatalf("body = %q", body)
	}
}

func TestRenderStaleErrorDiscoveryPushIsTextPlain(t *testing.T) {
	// info/refs?service=git-receive-pack is DISCOVERY: must be 403 +
	// text/plain ERROR (git prints it), never a report-status (the
	// client would parse it as a malformed advertisement).
	r := httptest.NewRequest(http.MethodGet, "/git/dead/rossbrigoli/skquad.git/info/refs?service=git-receive-pack", nil)
	w := httptest.NewRecorder()
	cand := StaleCandidate{ResourceID: "live-res", SetURL: "http://gw/git/live-res/rossbrigoli/skquad.git"}
	RenderStaleError(w, r, cand, "rossbrigoli/skquad", "git-receive-pack", true)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "ERROR: skquad: git_remote_stale") || !strings.Contains(body, "set-url") {
		t.Fatalf("body = %q", body)
	}
	if strings.Contains(body, "unpack") {
		t.Fatal("discovery must not emit report-status")
	}
}

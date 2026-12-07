package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rossbrigoli/skquad/gitops-service/internal/authn"
	"github.com/rossbrigoli/skquad/gitops-service/internal/config"
	"github.com/rossbrigoli/skquad/gitops-service/internal/gh"
	"github.com/rossbrigoli/skquad/gitops-service/internal/promote"
)

const valuesFile = `image:
  toolGateway:
    tag: "0.1.390"
  web:
    tag: "0.1.388"
`

// fakeGitHub implements the subset of the API the service calls.
type fakeGitHub struct {
	mu          sync.Mutex
	fileContent string
	mergedPR    int
	committed   string // last committed file content
	nextPR      int
}

func (f *fakeGitHub) handler() http.Handler {
	fh := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /repos/o/r/contents/apps/app-skquad.yaml", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		fh(w, map[string]any{
			"encoding": "base64",
			"content":  base64.StdEncoding.EncodeToString([]byte(f.fileContent)),
			"sha":      "blobsha",
		})
	})
	mux2.HandleFunc("GET /repos/o/r/git/refs/heads/main", func(w http.ResponseWriter, r *http.Request) {
		fh(w, map[string]any{"object": map[string]string{"sha": "commit0"}})
	})
	mux2.HandleFunc("POST /repos/o/r/git/blobs", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content  string `json:"content"`
			Encoding string `json:"encoding"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		raw, _ := base64.StdEncoding.DecodeString(in.Content)
		f.mu.Lock()
		f.committed = string(raw)
		f.fileContent = string(raw) // merged-to-main simulation
		f.mu.Unlock()
		fh(w, map[string]string{"sha": "blob1"})
	})
	mux2.HandleFunc("GET /repos/o/r/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fh(w, map[string]any{"tree": map[string]string{"sha": "tree0"}})
	})
	mux2.HandleFunc("POST /repos/o/r/git/trees", func(w http.ResponseWriter, r *http.Request) {
		fh(w, map[string]string{"sha": "tree1"})
	})
	mux2.HandleFunc("POST /repos/o/r/git/commits", func(w http.ResponseWriter, r *http.Request) {
		fh(w, map[string]string{"sha": "commit1"})
	})
	mux2.HandleFunc("POST /repos/o/r/git/refs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	mux2.HandleFunc("POST /repos/o/r/pulls", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.nextPR++
		n := f.nextPR
		f.mu.Unlock()
		fh(w, map[string]any{"number": n, "html_url": fmt.Sprintf("http://pr/%d", n), "state": "open", "mergeable": true, "head": map[string]string{"sha": "commit1"}})
	})
	mux2.HandleFunc("GET /repos/o/r/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		fh(w, map[string]any{"number": 7, "html_url": "http://pr/7", "state": "open", "mergeable": true, "mergeable_state": "clean", "head": map[string]string{"sha": "commit1"}})
	})
	mux2.HandleFunc("PUT /repos/o/r/pulls/{n}/merge", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.mergedPR = 7
		f.mu.Unlock()
		fh(w, map[string]any{"merged": true})
	})
	return mux2
}

func setup(t *testing.T) (*httptest.Server, *fakeGitHub, http.Handler) {
	t.Helper()
	f := &fakeGitHub{fileContent: valuesFile, nextPR: 6}
	ghSrv := httptest.NewServer(f.handler())
	t.Cleanup(ghSrv.Close)

	dir := t.TempDir()
	prinPath := filepath.Join(dir, "principals.json")
	tok := "agent-token-1"
	prin := map[string]any{"principals": []map[string]any{{
		"id": "sherlock", "agent_id": "48da5ca3", "token_b64sha256": authn.HashToken(tok),
		"components_allow": []string{"tool-gateway", "web"}, "active": true,
	}}}
	raw, _ := json.Marshal(prin)
	if err := os.WriteFile(prinPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Listen: ":0", PrincipalsFile: prinPath, GitHubTokenFile: filepath.Join(dir, "tok"),
		GitHubOwner: "o", GitHubRepo: "r", BaseBranch: "main", APIBaseURL: ghSrv.URL,
		Components: map[string]config.Component{
			"tool-gateway": {File: "apps/app-skquad.yaml", Key: "toolGateway", AutoMerge: true},
			"web":          {File: "apps/app-skquad.yaml", Key: "web", AutoMerge: false},
		},
		Limits: config.Limits{MaxPerHourPerPrincipal: 50},
	}
	if err := os.WriteFile(cfg.GitHubTokenFile, []byte("pat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := authn.LoadStore(prinPath)
	if err != nil {
		t.Fatal(err)
	}
	val := promote.NewValidator(cfg.Components, cfg.Limits)
	orch := promote.NewOrchestrator(gh.New(ghSrv.URL, "pat", "o", "r"), cfg, val)
	srv := NewServer(Deps{Store: store, Val: val, Orch: orch})
	return ghSrv, f, srv.Handler()
}

func do(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPromoteFlow(t *testing.T) {
	_, f, h := setup(t)
	const tok = "agent-token-1"

	// Unauthenticated.
	if rec := do(h, "POST", "/promote", "", `{"component":"tool-gateway","tag":"0.1.413"}`); rec.Code != 401 {
		t.Fatalf("unauth: %d", rec.Code)
	}
	// Unknown component → 403 + deny audit (audit is Nop here; code checked).
	rec := do(h, "POST", "/promote", tok, `{"component":"argocd","tag":"1"}`)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "unknown_component") {
		t.Fatalf("unknown component: %d %s", rec.Code, rec.Body.String())
	}
	// Bad tag → 400.
	if rec := do(h, "POST", "/promote", tok, `{"component":"tool-gateway","tag":"bad tag"}`); rec.Code != 400 {
		t.Fatalf("bad tag: %d", rec.Code)
	}
	// Digest → 400 digest_unsupported.
	rec = do(h, "POST", "/promote", tok, `{"component":"tool-gateway","digest":"sha256:aa"}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "digest_unsupported") {
		t.Fatalf("digest: %d %s", rec.Code, rec.Body.String())
	}
	// Happy path: auto-merge component → merged.
	rec = do(h, "POST", "/promote", tok, `{"component":"tool-gateway","tag":"0.1.413"}`)
	if rec.Code != 201 {
		t.Fatalf("promote: %d %s", rec.Code, rec.Body.String())
	}
	var res promote.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.State != "merged" || res.PRNumber != 7 {
		t.Fatalf("result: %+v", res)
	}
	f.mu.Lock()
	committed := f.committed
	merged := f.mergedPR
	f.mu.Unlock()
	if merged != 7 || !strings.Contains(committed, `tag: "0.1.413"`) || !strings.Contains(committed, `web:`) {
		t.Fatalf("committed content wrong or PR not merged: merged=%d\n%s", merged, committed)
	}
	// Same tag again → no_change 400 (file on fake never changed).
	rec = do(h, "POST", "/promote", tok, `{"component":"tool-gateway","tag":"0.1.413"}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "no_change") {
		t.Fatalf("no_change: %d %s", rec.Code, rec.Body.String())
	}
	// Non-auto-merge component → awaiting_review.
	rec = do(h, "POST", "/promote", tok, `{"component":"web","tag":"0.9.9"}`)
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), "awaiting_review") {
		t.Fatalf("awaiting review: %d %s", rec.Code, rec.Body.String())
	}
	// Status endpoint.
	rec = do(h, "GET", "/status/7", tok, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"mergeable":true`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(h, "GET", "/status/abc", tok, ""); rec.Code != 400 {
		t.Fatalf("bad pr: %d", rec.Code)
	}
}

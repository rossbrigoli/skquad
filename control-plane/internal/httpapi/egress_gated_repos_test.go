// ADR-0025 D2 (PR 2): git_gated_repos in the agent policy snapshot.
package httpapi

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func gitResource(name, baseURL, ceiling string) *domain.RegistryResource {
	return &domain.RegistryResource{
		Type:           domain.ResGit,
		Name:           name,
		EndpointConfig: json.RawMessage(`{"base_url":"` + baseURL + `"}`),
		PolicyCeiling:  json.RawMessage(ceiling),
		RiskTier:       "medium",
		EgressClass:    "public",
	}
}

// seedUngranted writes a resource with no grant for the fixture agent.
func (f s386Fixture) seedUngranted(t *testing.T, res *domain.RegistryResource) *domain.RegistryResource {
	t.Helper()
	res.Status = domain.ResourceActive
	res.RegisteredBy = "test"
	if res.Manifest == nil {
		res.Manifest = json.RawMessage(`{}`)
	}
	created, err := f.store.CreateResource(ctxBackground(), res)
	require.NoError(t, err)
	return created
}

func TestPolicySnapshotGitGatedRepos(t *testing.T) {
	f := newS386Fixture(t)
	// The agent holds a grant only on an ungated resource for the repo.
	ungated := f.seed(t, gitResource("ungated", "https://github.com", `{"repos_allow":["acme/*"],"allow_push":true}`), `{"allow_push":true}`)
	// Gated resources the agent holds no grant on.
	gated := f.seedUngranted(t, gitResource("gated-main", "https://user:pat@GitHub.com/?q=1#frag",
		`{"repos_allow":["acme/api","acme/web"],"allow_push":true,"push_refs_confirm":["refs/heads/main","refs/tags/**"]}`))
	f.seedUngranted(t, gitResource("gated-other-host", "https://git.example.com:8443/scm/",
		`{"repos_allow":["team/*"],"push_refs_confirm":["refs/heads/release/**"]}`))
	// Same gate spelled twice: one entry.
	f.seedUngranted(t, gitResource("gated-dup", "https://git.example.com:8443/scm/",
		`{"repos_allow":["team/*"],"push_refs_confirm":["refs/heads/release/**"]}`))
	// No key, or an empty list: no entry.
	f.seedUngranted(t, gitResource("no-key", "https://github.com", `{"repos_allow":["acme/*"]}`))
	f.seedUngranted(t, gitResource("empty-key", "https://github.com", `{"repos_allow":["acme/*"],"push_refs_confirm":[]}`))
	f.seedUngranted(t, gitResource("null-key", "https://github.com", `{"repos_allow":["acme/*"],"push_refs_confirm":null}`))
	// Deprecated and deleted resources: no entry.
	deprecated := f.seedUngranted(t, gitResource("deprecated", "https://gitlab.com", `{"repos_allow":["x/*"],"push_refs_confirm":["refs/heads/main"]}`))
	require.NoError(t, f.store.DeprecateResource(ctxBackground(), domain.ResGit, deprecated.ID))
	deleted := f.seedUngranted(t, gitResource("deleted", "https://bitbucket.org", `{"repos_allow":["y/*"],"push_refs_confirm":["refs/heads/main"]}`))
	require.NoError(t, f.store.DeleteResource(ctxBackground(), domain.ResGit, deleted.ID))
	// A non-git resource with a look-alike key is not a git gate.
	f.seedUngranted(t, &domain.RegistryResource{Type: domain.ResRest, Name: "rest", EndpointConfig: json.RawMessage(`{"base_url":"https://api.example.com"}`),
		PolicyCeiling: json.RawMessage(`{"push_refs_confirm":["refs/heads/main"]}`)})

	snap, body, etag := f.policy(t)
	require.Len(t, snap.Grants, 1)
	require.Equal(t, ungated.ID, snap.Grants[0].ResourceID)
	require.Len(t, snap.GitGatedRepos, 2)

	var entries []map[string]json.RawMessage
	var doc map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	require.NoError(t, json.Unmarshal(doc["git_gated_repos"], &entries))
	require.JSONEq(t, `[
		{"base_url":"https://GitHub.com/","repos":["acme/api","acme/web"],"push_refs_confirm":["refs/heads/main","refs/tags/**"]},
		{"base_url":"https://git.example.com:8443/scm/","repos":["team/*"],"push_refs_confirm":["refs/heads/release/**"]}
	]`, string(doc["git_gated_repos"]))
	for _, e := range entries {
		require.Len(t, e, 3, "entries carry base_url, repos and push_refs_confirm only")
	}
	// No resource names or ids, no credentials from base_url.
	gatedJSON := string(doc["git_gated_repos"])
	require.NotContains(t, gatedJSON, gated.ID)
	require.NotContains(t, gatedJSON, "gated-main")
	require.NotContains(t, gatedJSON, "pat")
	require.NotContains(t, gatedJSON, "frag")

	// Stable: same body, same ETag.
	_, body2, etag2 := f.policy(t)
	require.Equal(t, body, body2)
	require.Equal(t, etag, etag2)
}

func TestPolicySnapshotGitGatedReposOmitted(t *testing.T) {
	t.Run("no gated resource", func(t *testing.T) {
		f := newS386Fixture(t)
		f.seed(t, gitResource("plain", "https://github.com", `{"repos_allow":["acme/*"]}`), "")
		_, body, _ := f.policy(t)
		require.NotContains(t, body, "git_gated_repos")
	})
	t.Run("agent without a git grant", func(t *testing.T) {
		f := newS386Fixture(t)
		f.seedUngranted(t, gitResource("gated", "https://github.com", `{"repos_allow":["acme/*"],"push_refs_confirm":["refs/heads/main"]}`))
		f.seedMCP(t)
		snap, body, _ := f.policy(t)
		require.Len(t, snap.Grants, 1)
		require.NotContains(t, body, "git_gated_repos")
	})
	t.Run("only a deprecated git grant", func(t *testing.T) {
		f := newS386Fixture(t)
		g := f.seed(t, gitResource("gated", "https://github.com", `{"repos_allow":["acme/*"],"push_refs_confirm":["refs/heads/main"]}`), "")
		require.NoError(t, f.store.DeprecateResource(ctxBackground(), domain.ResGit, g.ID))
		_, body, _ := f.policy(t)
		require.NotContains(t, body, "git_gated_repos")
	})
}

// The agent's own gated resource is listed too (the gateway unions, so
// the duplicate is harmless), and a ceiling value the gateway must read
// fail closed is passed through, never dropped.
func TestPolicySnapshotGitGatedReposFailClosedValues(t *testing.T) {
	f := newS386Fixture(t)
	f.seed(t, gitResource("own", "https://github.com", `{"repos_allow":["acme/api"],"push_refs_confirm":["refs/heads/main"]}`), "")
	// Planted directly (the API refuses this shape).
	f.seedUngranted(t, gitResource("bad-list", "https://github.com", `{"repos_allow":["acme/*"],"push_refs_confirm":"refs/heads/main"}`))
	f.seedUngranted(t, gitResource("no-repos", "https://gitlab.com", `{"push_refs_confirm":["refs/heads/main"]}`))

	_, body, _ := f.policy(t)
	var doc map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	require.JSONEq(t, `[
		{"base_url":"https://github.com","repos":["acme/*"],"push_refs_confirm":"refs/heads/main"},
		{"base_url":"https://github.com","repos":["acme/api"],"push_refs_confirm":["refs/heads/main"]},
		{"base_url":"https://gitlab.com","repos":null,"push_refs_confirm":["refs/heads/main"]}
	]`, string(doc["git_gated_repos"]))
}

// A gated resource whose base_url is not an http(s) URL with a host
// (planted directly: the API refuses it since ADR-0025 PR 2) cannot serve
// a push, and the gateway could not place its entry, which would hold
// every push of every agent with a git grant. It is left out.
func TestPolicySnapshotGitGatedReposDropsUnplaceableBaseURL(t *testing.T) {
	f := newS386Fixture(t)
	f.seed(t, gitResource("unrelated", "https://gitlab.example.org", `{"repos_allow":["team/*"],"allow_push":true}`), `{"allow_push":true}`)
	for i, base := range []string{"github.com/acme", "::not a url", "ftp://github.com", "https://", "", " https://github.com", "https://./", "https://.", "https://:443", "https://:0", "https://github.com:99999999999999999999999"} {
		f.seedUngranted(t, gitResource("bad-url-"+strconv.Itoa(i), base, `{"repos_allow":["api"],"push_refs_confirm":["refs/heads/main"]}`))
	}
	_, body, _ := f.policy(t)
	require.NotContains(t, body, "git_gated_repos")

	f.seedUngranted(t, gitResource("good", "https://github.com/acme", `{"repos_allow":["api"],"push_refs_confirm":["refs/heads/main"]}`))
	snap, _, _ := f.policy(t)
	require.Len(t, snap.GitGatedRepos, 1)
	require.Equal(t, "https://github.com/acme", snap.GitGatedRepos[0].BaseURL)

	// The API refuses such a base_url on write.
	rec := doRawNoAuth(t, f.handler, http.MethodPost, "/api/v1/registry/git",
		`{"name":"api-bad-url","endpoint_config":{"base_url":"github.com/acme"},"policy_ceiling":{"repos_allow":["api"],"push_refs_confirm":["refs/heads/main"]}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "endpoint_config.base_url")
}

// A resource the API accepts with the key round-trips into the snapshot
// (validation and snapshot agree on the key).
func TestPolicySnapshotGitGatedReposThroughAPI(t *testing.T) {
	f := newS386Fixture(t)
	f.seed(t, gitResource("own", "https://github.com", `{"repos_allow":["acme/web"]}`), "")
	var created domain.RegistryResource
	doJSON(t, f.handler, http.MethodPost, "/api/v1/registry/git", map[string]any{
		"name":            "api-gated",
		"endpoint_config": map[string]any{"base_url": "https://github.com"},
		"policy_ceiling":  map[string]any{"repos_allow": []string{"acme/api"}, "push_refs_confirm": []string{"refs/heads/main"}},
	}, http.StatusCreated, &created)
	rec := doRawNoAuth(t, f.handler, http.MethodPost, "/api/v1/registry/git",
		`{"name":"api-bad","endpoint_config":{"base_url":"https://github.com"},"policy_ceiling":{"repos_allow":["acme/api"],"push_refs_confirm":["main"]}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "refs/heads/main")

	snap, _, _ := f.policy(t)
	require.Len(t, snap.GitGatedRepos, 1)
	require.Equal(t, "https://github.com", snap.GitGatedRepos[0].BaseURL)
	require.JSONEq(t, `["acme/api"]`, string(snap.GitGatedRepos[0].Repos))
	require.JSONEq(t, `["refs/heads/main"]`, string(snap.GitGatedRepos[0].PushRefsConfirm))
}

// ── contract with the gateway ───────────────────────────────────────────

var gatewayRoot = filepath.Join("..", "..", "..", "tool-gateway", "internal")

// structJSONTags returns the json tag names of the fields of struct
// typeName declared in a Go source file.
func structJSONTags(t *testing.T, path, typeName string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	require.NoError(t, err, "gateway source must be readable from the repo checkout")
	var tags []string
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != typeName {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		require.True(t, ok)
		found = true
		for _, fld := range st.Fields.List {
			if fld.Tag == nil {
				continue
			}
			raw, err := strconv.Unquote(fld.Tag.Value)
			require.NoError(t, err)
			name := strings.Split(reflect.StructTag(raw).Get("json"), ",")[0]
			if name != "" && name != "-" {
				tags = append(tags, name)
			}
		}
		return false
	})
	require.True(t, found, "type %s not found in %s", typeName, path)
	return tags
}

func cpJSONTags(v any) []string {
	var tags []string
	rt := reflect.TypeOf(v)
	for i := 0; i < rt.NumField(); i++ {
		name := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			tags = append(tags, name)
		}
	}
	return tags
}

// TestGitGatedReposMatchesGatewayShape checks the CP's git_gated_repos
// wire shape against the gateway's decoder types: the snapshot field
// name (policy.Snapshot) and the entry fields (git driver's
// gatedRepoShape).
func TestGitGatedReposMatchesGatewayShape(t *testing.T) {
	snapTags := structJSONTags(t, filepath.Join(gatewayRoot, "policy", "client.go"), "Snapshot")
	require.Contains(t, snapTags, "git_gated_repos")
	require.Contains(t, cpJSONTags(policySnapshot{}), "git_gated_repos")
	for _, tag := range snapTags {
		require.Contains(t, cpJSONTags(policySnapshot{}), tag, "gateway Snapshot field %q missing from the CP snapshot", tag)
	}

	entryTags := structJSONTags(t, filepath.Join(gatewayRoot, "drivers", "git", "confirmgate.go"), "gatedRepoShape")
	require.ElementsMatch(t, entryTags, cpJSONTags(gitGatedRepo{}))
}

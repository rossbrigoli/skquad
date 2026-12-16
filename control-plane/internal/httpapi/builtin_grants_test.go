package httpapi

// S-390 (ADR-0023) handler tests: per-agent built-in grants (GET/PUT
// /agents/{id}/builtin-grants), their enforcement on /agents/me/tools and
// the web_search proxy, the system-web invariant and the owner tools view.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/search"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func builtinGrantsPath(agentID string) string {
	return pathAgentsPrefix + agentID + "/builtin-grants"
}

// putBuiltinGrantsRaw PUTs a grant set with an optional If-Match header.
func putBuiltinGrantsRaw(t *testing.T, handler http.Handler, authorization, agentID, ifMatch string, tools []string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{}`
	if tools != nil {
		raw, err := json.Marshal(map[string]any{"tools": tools})
		require.NoError(t, err)
		body = string(raw)
	}
	req := httptest.NewRequest(http.MethodPut, builtinGrantsPath(agentID), strings.NewReader(body))
	req.Header.Set(headerContentType, jsonContentType)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func getBuiltinGrants(t *testing.T, handler http.Handler, authorization, agentID string) builtinGrantsView {
	t.Helper()
	var v builtinGrantsView
	doJSONAuth(t, handler, authorization, http.MethodGet, builtinGrantsPath(agentID), nil, http.StatusOK, &v)
	return v
}

// setBuiltinGrants replaces the agent's granted set through the real
// read-then-PUT round (fresh etag) and returns the new view.
func setBuiltinGrants(t *testing.T, handler http.Handler, authorization, agentID string, tools []string) builtinGrantsView {
	t.Helper()
	cur := getBuiltinGrants(t, handler, authorization, agentID)
	rec := putBuiltinGrantsRaw(t, handler, authorization, agentID, `"`+cur.ETag+`"`, tools)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var v builtinGrantsView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	return v
}

// grantBuiltins adds tools to the agent's current set (dev auth).
func grantBuiltins(t *testing.T, handler http.Handler, agentID string, add ...string) builtinGrantsView {
	t.Helper()
	cur := getBuiltinGrants(t, handler, "", agentID)
	return setBuiltinGrants(t, handler, "", agentID, append(slices.Clone(cur.Granted), add...))
}

// revokeBuiltins removes tools from the agent's current set (dev auth).
func revokeBuiltins(t *testing.T, handler http.Handler, agentID string, remove ...string) builtinGrantsView {
	t.Helper()
	cur := getBuiltinGrants(t, handler, "", agentID)
	next := []string{}
	for _, n := range cur.Granted {
		if !slices.Contains(remove, n) {
			next = append(next, n)
		}
	}
	return setBuiltinGrants(t, handler, "", agentID, next)
}

// grantsEnv is a dev-auth server whose MemoryStore the test can reach.
type grantsEnv struct {
	handler http.Handler
	fw      *fakeCRWriter
	store   *storage.MemoryStore
}

func newGrantsEnv(t *testing.T, providers map[string]search.Provider) grantsEnv {
	t.Helper()
	fw := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	require.NoError(t, store.SeedSystemWeb(context.Background()))
	return grantsEnv{
		handler: newTestServer(testConfig(), store, serverDeps{crWriter: fw, searchProviders: providers}),
		fw:      fw,
		store:   store,
	}
}

func hasSystemWeb(t *testing.T, store storage.Store, agentID string) bool {
	t.Helper()
	held, err := store.AgentHasPermission(context.Background(), agentID, domain.ResWeb, storage.SystemWebResourceID)
	require.NoError(t, err)
	return held
}

func myToolsEnabled(t *testing.T, handler http.Handler, agentID, token string) (map[string]bool, string) {
	t.Helper()
	rec := doAgentRequest(t, handler, agentID, token, http.MethodGet, pathMyTools, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		AgentID string                 `json:"agent_id"`
		Tools   []builtinToolAgentView `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, agentID, resp.AgentID)
	out := map[string]bool{}
	for _, tool := range resp.Tools {
		out[tool.Name] = tool.Enabled
	}
	return out, rec.Header().Get("ETag")
}

func TestBuiltinGrantsDefaultsOnCreate(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Defaults Squad", "Defaults Agent")

	v := getBuiltinGrants(t, e.handler, "", agentID)
	require.Equal(t, agentID, v.AgentID)
	require.Equal(t, domain.DefaultNewAgentBuiltinGrants(), v.Granted)
	require.Equal(t, domain.BuiltinGrantsETag(v.Granted), v.ETag)

	var keys []string
	for _, g := range v.Groups {
		keys = append(keys, g.Key)
		for _, tool := range g.Tools {
			wantGranted := g.Key != domain.BuiltinGroupWeb && g.Key != domain.BuiltinGroupShell
			require.Equal(t, wantGranted, tool.Granted, tool.Name)
			require.Equal(t, domain.BuiltinToolDefaultEnabled(tool.Name), tool.Enabled, tool.Name)
		}
	}
	require.Equal(t, []string{"files", "memory", "scheduling", "sessions", "board", "messaging", "subagents", "web", "shell"}, keys)
	require.Equal(t, "File Permissions", v.Groups[0].Label)

	// New agents hold no web_fetch, so no system-web either — even though
	// the resource exists.
	require.False(t, hasSystemWeb(t, e.store, agentID))

	rec := rawCall(t, e.handler, http.MethodGet, builtinGrantsPath(agentID), "", "", "")
	require.Equal(t, `"`+v.ETag+`"`, rec.Header().Get("ETag"))
	require.Equal(t, "private, no-cache", rec.Header().Get("Cache-Control"))
}

func TestBuiltinGrantsAuth(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	path := builtinGrantsPath(e.agentID)
	owner := getBuiltinGrants(t, e.handler, authUser, e.agentID)
	ifMatch := `"` + owner.ETag + `"`

	rec := rawCall(t, e.handler, http.MethodGet, path, "", "", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	rec = putBuiltinGrantsRaw(t, e.handler, "", e.agentID, ifMatch, []string{})
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())

	var denied map[string]map[string]string
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, path, nil, http.StatusForbidden, &denied)
	require.Equal(t, "forbidden", denied["error"]["code"])
	// A platform admin who does not own the squad may read, not change.
	require.Equal(t, owner.Granted, getBuiltinGrants(t, e.handler, authAdmin, e.agentID).Granted)
	for _, who := range []string{authToolsOther, authAdmin} {
		rec = putBuiltinGrantsRaw(t, e.handler, who, e.agentID, ifMatch, []string{})
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	}

	missing := "00000000-0000-4000-8000-000000000000"
	var nf map[string]map[string]string
	doJSONAuth(t, e.handler, authUser, http.MethodGet, builtinGrantsPath(missing), nil, http.StatusNotFound, &nf)
	rec = putBuiltinGrantsRaw(t, e.handler, authUser, missing, ifMatch, []string{})
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	// Nothing the refused callers sent was written.
	require.Equal(t, owner.Granted, getBuiltinGrants(t, e.handler, authUser, e.agentID).Granted)
}

func TestBuiltinGrantsIfMatch(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "IfMatch Squad", "IfMatch Agent")
	cur := getBuiltinGrants(t, e.handler, "", agentID)
	next := []string{domain.BuiltinToolRead}

	for _, header := range []string{"", "*"} {
		rec := putBuiltinGrantsRaw(t, e.handler, "", agentID, header, next)
		require.Equal(t, http.StatusPreconditionRequired, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "precondition_required")
	}
	rec := putBuiltinGrantsRaw(t, e.handler, "", agentID, `"deadbeef"`, next)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "precondition_failed")
	require.Equal(t, cur.Granted, getBuiltinGrants(t, e.handler, "", agentID).Granted, "a refused PUT writes nothing")

	// Weak validator and comma lists are accepted, like If-None-Match.
	rec = putBuiltinGrantsRaw(t, e.handler, "", agentID, `"other", W/"`+cur.ETag+`"`, next)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var v builtinGrantsView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	require.Equal(t, next, v.Granted)
	require.Equal(t, domain.BuiltinGrantsETag(next), v.ETag)
	require.Equal(t, `"`+v.ETag+`"`, rec.Header().Get("ETag"))

	// The old etag is stale now.
	rec = putBuiltinGrantsRaw(t, e.handler, "", agentID, `"`+cur.ETag+`"`, cur.Granted)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
}

func TestBuiltinGrantsRejectsUnknownAndBrowser(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Reject Squad", "Reject Agent")
	ifMatch := `"` + getBuiltinGrants(t, e.handler, "", agentID).ETag + `"`

	for tools, code := range map[string]string{
		"not_a_tool": "unknown_builtin_tool",
		"browser":    "builtin_not_grantable",
	} {
		rec := putBuiltinGrantsRaw(t, e.handler, "", agentID, ifMatch, []string{domain.BuiltinToolRead, tools})
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), code)
	}
	// tools is required (an empty array is the explicit "revoke all").
	rec := putBuiltinGrantsRaw(t, e.handler, "", agentID, ifMatch, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	rec = putBuiltinGrantsRaw(t, e.handler, "", agentID, ifMatch, []string{})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Empty(t, getBuiltinGrants(t, e.handler, "", agentID).Granted)
}

func TestBuiltinGrantsAuditOnChangeOnly(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Audit Squad", "Audit Agent")
	agent, err := e.store.GetAgent(context.Background(), agentID)
	require.NoError(t, err)
	count := func() []*domain.AuditEntry {
		all, err := e.store.ListAudit(context.Background(), agent.SquadID, 500)
		require.NoError(t, err)
		out := []*domain.AuditEntry{}
		for _, a := range all {
			if a.Action == "agent_builtin_grants.set" {
				out = append(out, a)
			}
		}
		return out
	}

	cur := getBuiltinGrants(t, e.handler, "", agentID)
	setBuiltinGrants(t, e.handler, "", agentID, cur.Granted)
	require.Empty(t, count(), "an unchanged set writes no audit entry")

	next := append(slices.Clone(cur.Granted), domain.BuiltinToolExec)
	next = slices.DeleteFunc(next, func(n string) bool { return n == domain.BuiltinToolCron })
	setBuiltinGrants(t, e.handler, "", agentID, next)
	entries := count()
	require.Len(t, entries, 1)
	require.Equal(t, agentID, entries[0].ResourceID)
	require.Equal(t, "agent", entries[0].ResourceType)
	require.Equal(t, "user", entries[0].ActorType)
	var meta struct {
		Added   []string `json:"added"`
		Removed []string `json:"removed"`
		Granted []string `json:"granted"`
	}
	require.NoError(t, json.Unmarshal(entries[0].Metadata, &meta))
	require.Equal(t, []string{domain.BuiltinToolExec}, meta.Added)
	require.Equal(t, []string{domain.BuiltinToolCron}, meta.Removed)
	require.Equal(t, domain.CanonicalBuiltinGrants(next), meta.Granted)
}

func TestBuiltinGrantsSystemWebFollowsWebFetch(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Web Squad", "Web Agent")
	require.False(t, hasSystemWeb(t, e.store, agentID))

	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebSearch)
	require.False(t, hasSystemWeb(t, e.store, agentID), "web_search alone does not carry system-web")

	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	require.True(t, hasSystemWeb(t, e.store, agentID))
	perms, err := e.store.ListAgentPermissions(context.Background(), agentID)
	require.NoError(t, err)
	require.Len(t, perms, 1)
	require.Equal(t, storage.SystemWebUserID, perms[0].GrantedBy)

	revokeBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	require.False(t, hasSystemWeb(t, e.store, agentID))
}

func TestBuiltinGrantsUnknownStoredNameTolerated(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Future Squad", "Future Agent")
	e.store.InjectRawBuiltinGrant(agentID, "future_tool")

	v := getBuiltinGrants(t, e.handler, "", agentID)
	require.Equal(t, domain.DefaultNewAgentBuiltinGrants(), v.Granted, "unknown stored names are ignored on read")
	enabled, _ := myToolsEnabled(t, e.handler, agentID, token)
	require.NotContains(t, enabled, "future_tool")
	var tv agentToolsView
	doJSON(t, e.handler, http.MethodGet, pathAgentsPrefix+agentID+"/tools", nil, http.StatusOK, &tv)

	// A PUT that does not mention it keeps the row (rollback/skew safety).
	setBuiltinGrants(t, e.handler, "", agentID, []string{domain.BuiltinToolRead})
	raw, err := e.store.ListAgentBuiltinGrants(context.Background(), agentID)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"future_tool", domain.BuiltinToolRead}, raw)
}

func TestMyToolsArePerAgent(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentA, tokenA := agentWithCredential(t, e.handler, e.fw, "PerAgent Squad A", "Agent A")
	agentB, tokenB := agentWithCredential(t, e.handler, e.fw, "PerAgent Squad B", "Agent B")

	a, etagA := myToolsEnabled(t, e.handler, agentA, tokenA)
	b, etagB := myToolsEnabled(t, e.handler, agentB, tokenB)
	require.Equal(t, a, b, "identical grants give identical tool sets")
	require.NotEqual(t, etagA, etagB, "but the ETag is per agent")

	for _, name := range domain.BuiltinToolNames {
		want := domain.BuiltinToolDefaultEnabled(name) &&
			(name == domain.BuiltinToolBrowser || slices.Contains(domain.DefaultNewAgentBuiltinGrants(), name))
		require.Equal(t, want, a[name], name)
	}
	require.False(t, a[domain.BuiltinToolProcess], "process is platform-enabled but not granted by default")
	require.True(t, a[domain.BuiltinToolBrowser], "browser follows the platform flag only (its resource grant gates it)")

	// Revoking read from A changes A's view and ETag, not B's.
	revokeBuiltins(t, e.handler, agentA, domain.BuiltinToolRead)
	a2, etagA2 := myToolsEnabled(t, e.handler, agentA, tokenA)
	require.False(t, a2[domain.BuiltinToolRead])
	require.NotEqual(t, etagA, etagA2)
	b2, etagB2 := myToolsEnabled(t, e.handler, agentB, tokenB)
	require.True(t, b2[domain.BuiltinToolRead])
	require.Equal(t, etagB, etagB2)

	// The runtime's If-None-Match round still works per agent.
	req := newAgentRequest(agentB, tokenB, http.MethodGet, pathMyTools, nil)
	req.Header.Set("If-None-Match", etagB2)
	require.Equal(t, http.StatusNotModified, serve(e.handler, req).Code)
	req = newAgentRequest(agentB, tokenB, http.MethodGet, pathMyTools, nil)
	req.Header.Set("If-None-Match", etagA2)
	require.Equal(t, http.StatusOK, serve(e.handler, req).Code, "another agent's ETag never matches")
}

func TestWebSearchNotGrantedReturns403(t *testing.T) {
	t.Parallel()
	stub := &stubSearchProvider{results: []search.Result{{Title: "x", URL: "https://x", Snippet: "s"}}}
	e := newGrantsEnv(t, map[string]search.Provider{"duckduckgo": stub})
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Search Grant Squad", "Search Grant Agent")
	doJSON(t, e.handler, http.MethodPatch, pathAdminTools+"/web_search", map[string]any{"enabled": true}, http.StatusOK, &builtinToolAdminView{})

	var body map[string]map[string]string
	doAgentJSON(t, e.handler, agentID, token, http.MethodPost, pathWebSearch, map[string]any{"query": "q"}, http.StatusForbidden, &body)
	require.Equal(t, "tool_not_granted", body["error"]["code"])
	require.Empty(t, stub.lastQuery, "the provider is never called")

	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebSearch)
	doAgentJSON(t, e.handler, agentID, token, http.MethodPost, pathWebSearch, map[string]any{"query": "q"}, http.StatusOK, &struct {
		Results []search.Result `json:"results"`
	}{})
}

// S-390 (review condition on #446): the direct web_fetch path checks the
// agent's web_fetch grant — with WebFetchViaGateway off, this endpoint is
// the agent's only route to the internet.
func TestWebFetchNotGrantedReturns403(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Fetch Grant Squad", "Fetch Grant Agent")
	doJSON(t, e.handler, http.MethodPatch, pathAdminTools+"/web_fetch", map[string]any{"enabled": true}, http.StatusOK, &builtinToolAdminView{})

	var body map[string]map[string]string
	doAgentJSON(t, e.handler, agentID, token, http.MethodPost, pathWebFetch, map[string]any{"url": "https://example.com"}, http.StatusForbidden, &body)
	require.Equal(t, "tool_not_granted", body["error"]["code"], "new agents do not hold web_fetch")

	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	// Granted: the request passes the grant check and is validated next
	// (an invalid URL is rejected by validation, not by the grant check).
	body = nil
	doAgentJSON(t, e.handler, agentID, token, http.MethodPost, pathWebFetch, map[string]any{"url": "ftp://x"}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])
}

// permissionsAuditMeta returns the metadata of the latest
// agent_permissions.set audit entry for the agent's squad.
func permissionsAuditMeta(t *testing.T, store *storage.MemoryStore, agentID string) map[string]any {
	t.Helper()
	agent, err := store.GetAgent(context.Background(), agentID)
	require.NoError(t, err)
	all, err := store.ListAudit(context.Background(), agent.SquadID, 500)
	require.NoError(t, err)
	for _, a := range all { // newest first
		if a.Action == "agent_permissions.set" && a.ResourceID == agentID {
			meta := map[string]any{}
			require.NoError(t, json.Unmarshal(a.Metadata, &meta))
			return meta
		}
	}
	t.Fatal("no agent_permissions.set audit entry")
	return nil
}

func TestPermissionsPutSystemWebCarriesWebFetch(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Perms Web Squad", "Perms Web Agent")
	permsPath := pathAgentsPrefix + agentID + "/permissions"
	systemWeb := map[string]any{"resource_type": "web", "resource_id": storage.SystemWebResourceID}
	var perms []*domain.AgentPermission

	// The pre-S-390 grant UI (web 0.1.491) adds system-web through
	// /permissions: that grants web_fetch with it instead of failing.
	doJSON(t, e.handler, http.MethodPut, permsPath, []map[string]any{systemWeb}, http.StatusOK, &perms)
	require.True(t, hasSystemWeb(t, e.store, agentID))
	require.Contains(t, getBuiltinGrants(t, e.handler, "", agentID).Granted, domain.BuiltinToolWebFetch)
	require.Equal(t, "granted", permissionsAuditMeta(t, e.store, agentID)["builtin_web_fetch"])

	// Round-tripping it (here with narrowing constraints) keeps both.
	doJSON(t, e.handler, http.MethodPut, permsPath, []map[string]any{{
		"resource_type": "web", "resource_id": storage.SystemWebResourceID,
		"constraints": map[string]any{"deny_domains": []string{"example.com"}},
	}}, http.StatusOK, &perms)
	require.Len(t, perms, 1)
	require.Contains(t, string(perms[0].Constraints), "example.com")
	require.Contains(t, getBuiltinGrants(t, e.handler, "", agentID).Granted, domain.BuiltinToolWebFetch)
	require.NotContains(t, permissionsAuditMeta(t, e.store, agentID), "builtin_web_fetch")

	// Its Revoke button drops system-web: web_fetch goes with it.
	doJSON(t, e.handler, http.MethodPut, permsPath, []map[string]any{}, http.StatusOK, &perms)
	require.False(t, hasSystemWeb(t, e.store, agentID))
	require.NotContains(t, getBuiltinGrants(t, e.handler, "", agentID).Granted, domain.BuiltinToolWebFetch)
	require.Equal(t, "revoked", permissionsAuditMeta(t, e.store, agentID)["builtin_web_fetch"])

	// A stored divergence (skew) never blocks an unrelated write; the store
	// re-derives the row from web_fetch.
	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	require.NoError(t, e.store.RevokeAgentPermission(context.Background(), agentID, domain.ResWeb, storage.SystemWebResourceID))
	doJSON(t, e.handler, http.MethodPut, permsPath, []map[string]any{}, http.StatusOK, &perms)
	require.True(t, hasSystemWeb(t, e.store, agentID))
	require.Contains(t, getBuiltinGrants(t, e.handler, "", agentID).Granted, domain.BuiltinToolWebFetch)
}

func TestBuiltinGrantsWebFetchToggleKeepsSystemWebConstraints(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Toggle Squad", "Toggle Agent")
	permsPath := pathAgentsPrefix + agentID + "/permissions"
	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	var perms []*domain.AgentPermission
	doJSON(t, e.handler, http.MethodPut, permsPath, []map[string]any{{
		"resource_type": "web", "resource_id": storage.SystemWebResourceID,
		"constraints": map[string]any{"deny_domains": []string{"internal.example"}},
	}}, http.StatusOK, &perms)

	auditMeta := func() map[string]any {
		agent, err := e.store.GetAgent(context.Background(), agentID)
		require.NoError(t, err)
		all, err := e.store.ListAudit(context.Background(), agent.SquadID, 500)
		require.NoError(t, err)
		for _, a := range all {
			if a.Action == "agent_builtin_grants.set" {
				meta := map[string]any{}
				require.NoError(t, json.Unmarshal(a.Metadata, &meta))
				return meta
			}
		}
		t.Fatal("no agent_builtin_grants.set entry")
		return nil
	}

	revokeBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	require.False(t, hasSystemWeb(t, e.store, agentID))
	require.Contains(t, auditMeta(), "system_web_constraints_parked")

	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	got, err := e.store.ListAgentPermissions(context.Background(), agentID)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Contains(t, string(got[0].Constraints), "internal.example", "re-grant restores the owner's narrowing, never widens to {}")
	require.Contains(t, auditMeta(), "system_web_constraints_restored")
}

func TestPolicySnapshotSystemWebFollowsPlatformFlag(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Flag Squad", "Flag Agent")
	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolWebFetch)
	require.True(t, hasSystemWeb(t, e.store, agentID))

	snapGrants := func() []string {
		rec := doRawNoAuth(t, e.handler, http.MethodGet, "/internal/v1/policy?agent="+agentID, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var snap policySnapshot
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
		out := []string{}
		for _, g := range snap.Grants {
			out = append(out, g.ResourceID)
		}
		return out
	}
	setFlag := func(on bool) {
		doJSON(t, e.handler, http.MethodPatch, pathAdminTools+"/web_fetch", map[string]any{"enabled": on}, http.StatusOK, &builtinToolAdminView{})
	}

	// Platform web_fetch off: the stored grant is inert at the gateway.
	setFlag(false)
	require.NotContains(t, snapGrants(), storage.SystemWebResourceID)
	_, _, err := (&Server{store: e.store}).activeGrantFor(context.Background(), agentID, storage.SystemWebResourceID)
	require.ErrorIs(t, err, errGrantNotHeld)

	// On again: live without any re-derivation.
	setFlag(true)
	require.Contains(t, snapGrants(), storage.SystemWebResourceID)
}

func TestGrantRequestForSystemWebRefused(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "GR Web Squad", "GR Web Agent")
	var body map[string]map[string]string
	doJSON(t, e.handler, http.MethodPost, "/api/v1/grant-requests", map[string]any{
		"resource_id": storage.SystemWebResourceID, "agent_id": agentID,
	}, http.StatusConflict, &body)
	require.Equal(t, codeSystemWebFollowsWebFetch, body["error"]["code"])
	require.False(t, hasSystemWeb(t, e.store, agentID))
}

func TestAgentToolsViewGrantReasons(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	v := e.view(t)

	process := builtinByName(v, domain.BuiltinToolProcess)
	require.Equal(t, domain.BuiltinGroupShell, process.Group)
	require.True(t, process.Enabled)
	require.NotNil(t, process.Granted)
	require.False(t, *process.Granted)
	require.False(t, process.Available)
	require.Equal(t, toolReasonNotGranted, process.Reason)
	require.Equal(t, toolReasonKindNotGranted, process.ReasonKind)

	read := builtinByName(v, domain.BuiltinToolRead)
	require.Equal(t, domain.BuiltinGroupFiles, read.Group)
	require.True(t, *read.Granted)
	require.Empty(t, read.ReasonKind)

	// Platform-disabled wins over not granted.
	exec := builtinByName(v, domain.BuiltinToolExec)
	require.False(t, *exec.Granted)
	require.Equal(t, toolReasonDisabledByPlatform, exec.Reason)
	require.Equal(t, toolReasonKindDisabledByPlatform, exec.ReasonKind)

	browser := builtinByName(v, domain.BuiltinToolBrowser)
	require.Empty(t, browser.Group)
	require.Nil(t, browser.Granted, "browser has no built-in grant")
	require.Equal(t, toolReasonNeedsBrowserGrant, browser.Reason)
	require.Equal(t, toolReasonKindGatedByOtherGrant, browser.ReasonKind)

	require.Equal(t, toolReasonKindSquadPolicy, builtinByName(v, domain.BuiltinToolBoardApprove).ReasonKind)

	// Revoking a granted tool flips it to not_granted.
	setBuiltinGrants(t, e.handler, authUser, e.agentID, []string{domain.BuiltinToolWrite})
	v = e.view(t)
	read = builtinByName(v, domain.BuiltinToolRead)
	require.False(t, read.Available)
	require.Equal(t, toolReasonNotGranted, read.Reason)
	require.True(t, builtinByName(v, domain.BuiltinToolWrite).Available)
}

func TestAgentToolsViewWebFetchFollowsGrant(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	ctx := context.Background()
	enabled := true
	_, err := e.store.UpdateBuiltinTool(ctx, domain.BuiltinToolWebFetch, &enabled, nil, "test")
	require.NoError(t, err)

	// Platform-enabled but not granted: not_granted (no needs_web_grant —
	// system-web follows the grant now).
	wf := builtinByName(e.view(t), domain.BuiltinToolWebFetch)
	require.True(t, wf.Enabled)
	require.False(t, wf.Available)
	require.Equal(t, toolReasonNotGranted, wf.Reason)
	require.Equal(t, "web", wf.RequiresGrantType)

	// Granted, but the system-web resource is not registered in this
	// store yet: the defensive needs_web_grant gate.
	cur := getBuiltinGrants(t, e.handler, authUser, e.agentID)
	setBuiltinGrants(t, e.handler, authUser, e.agentID, append(slices.Clone(cur.Granted), domain.BuiltinToolWebFetch))
	require.True(t, hasSystemWeb(t, e.store, e.agentID))
	wf = builtinByName(e.view(t), domain.BuiltinToolWebFetch)
	require.False(t, wf.Available)
	require.Equal(t, toolReasonNeedsWebGrant, wf.Reason)
	require.Equal(t, toolReasonKindGatedByOtherGrant, wf.ReasonKind)

	// With the resource registered the grant is live.
	require.NoError(t, e.store.SeedSystemWeb(ctx))
	wf = builtinByName(e.view(t), domain.BuiltinToolWebFetch)
	require.True(t, wf.Available)
	require.Empty(t, wf.Reason)

	// Revoking web_fetch removes system-web with it.
	setBuiltinGrants(t, e.handler, authUser, e.agentID, cur.Granted)
	require.False(t, hasSystemWeb(t, e.store, e.agentID))
	require.Equal(t, toolReasonNotGranted, builtinByName(e.view(t), domain.BuiltinToolWebFetch).Reason)
}

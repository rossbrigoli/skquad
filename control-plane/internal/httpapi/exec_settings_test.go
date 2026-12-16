package httpapi

// S-457 (ADR-0028) handler tests: per-agent exec tier and allowlist
// (GET/PUT /agents/{id}/exec-settings), the platform floor, and the exec
// policy the runtime receives on /agents/me/tools.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func execSettingsPath(agentID string) string {
	return pathAgentsPrefix + agentID + "/exec-settings"
}

func putExecSettingsRaw(t *testing.T, handler http.Handler, authorization, agentID, ifMatch string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPut, execSettingsPath(agentID), strings.NewReader(string(raw)))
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

func getExecSettings(t *testing.T, handler http.Handler, authorization, agentID string) execSettingsView {
	t.Helper()
	var v execSettingsView
	doJSONAuth(t, handler, authorization, http.MethodGet, execSettingsPath(agentID), nil, http.StatusOK, &v)
	return v
}

// putExecSettings does the read-then-PUT round (dev auth) and returns the
// response.
func putExecSettings(t *testing.T, handler http.Handler, agentID, tier string, commands []string) *httptest.ResponseRecorder {
	t.Helper()
	cur := getExecSettings(t, handler, "", agentID)
	return putExecSettingsRaw(t, handler, "", agentID, `"`+cur.ETag+`"`,
		map[string]any{"tier": tier, "allowed_commands": commands})
}

func setExecMinTier(t *testing.T, e grantsEnv, tier string) {
	t.Helper()
	policy := json.RawMessage(`{"timeoutSeconds":60}`)
	if tier != "" {
		policy = json.RawMessage(`{"timeoutSeconds":60,"minTier":"` + tier + `"}`)
	}
	_, err := e.store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolExec, nil, policy, "admin")
	require.NoError(t, err)
}

// myExecPolicy returns the exec policy on /agents/me/tools.
func myExecPolicy(t *testing.T, handler http.Handler, agentID, token string) map[string]any {
	t.Helper()
	rec := doAgentRequest(t, handler, agentID, token, http.MethodGet, pathMyTools, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Tools []builtinToolAgentView `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	for _, tool := range resp.Tools {
		if tool.Name == domain.BuiltinToolExec {
			var p map[string]any
			require.NoError(t, json.Unmarshal(tool.Policy, &p))
			return p
		}
	}
	t.Fatal("exec missing from /agents/me/tools")
	return nil
}

func TestExecSettingsDefaultIsLow(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Exec Default Squad", "Exec Default Agent")

	v := getExecSettings(t, e.handler, "", agentID)
	require.Equal(t, domain.ExecTierLow, v.Tier)
	require.Equal(t, []string{}, v.AllowedCommands)
	require.Equal(t, "", v.MinTier)
	require.Equal(t, domain.ExecTierLow, v.EffectiveTier)
	require.False(t, v.ExecGranted, "new agents do not hold exec")
	require.Equal(t, []string{}, v.Warnings)
	require.Equal(t, domain.ExecSettingsETag(domain.DefaultExecSettings()), v.ETag)

	p := myExecPolicy(t, e.handler, agentID, token)
	require.Equal(t, domain.ExecTierLow, p["tier"])
	require.Equal(t, []any{}, p["allowedCommands"])
}

func TestExecSettingsSetAndRuntimeSeesThem(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Exec Set Squad", "Exec Set Agent")
	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolExec)
	setExecMinTier(t, e, "") // a platform policy with timeoutSeconds, no floor
	_, etagBefore := myToolsEnabled(t, e.handler, agentID, token)

	rec := putExecSettings(t, e.handler, agentID, domain.ExecTierMedium, []string{"git  status", "go test *", "git status"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var v execSettingsView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	require.Equal(t, domain.ExecTierMedium, v.Tier)
	require.Equal(t, []string{"git status", "go test *"}, v.AllowedCommands, "whitespace collapsed, duplicates dropped")
	require.True(t, v.ExecGranted)
	require.Equal(t, `"`+v.ETag+`"`, rec.Header().Get("ETag"))

	p := myExecPolicy(t, e.handler, agentID, token)
	require.Equal(t, domain.ExecTierMedium, p["tier"])
	require.Equal(t, []any{"git status", "go test *"}, p["allowedCommands"])
	require.EqualValues(t, 60, p["timeoutSeconds"], "the platform policy keys stay")
	_, etagAfter := myToolsEnabled(t, e.handler, agentID, token)
	require.NotEqual(t, etagBefore, etagAfter, "the runtime's cached tool set is invalidated")

	// Settings survive a revoke and re-grant of exec.
	revokeBuiltins(t, e.handler, agentID, domain.BuiltinToolExec)
	require.False(t, getExecSettings(t, e.handler, "", agentID).ExecGranted)
	grantBuiltins(t, e.handler, agentID, domain.BuiltinToolExec)
	require.Equal(t, domain.ExecTierMedium, getExecSettings(t, e.handler, "", agentID).Tier)
}

func TestExecSettingsValidation(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Exec Invalid Squad", "Exec Invalid Agent")

	for _, tc := range []struct {
		name     string
		tier     string
		commands []string
	}{
		{"unknown tier", "extreme", []string{}},
		{"empty tier", "", []string{}},
		{"pipe", domain.ExecTierMedium, []string{"ls | sh"}},
		{"command substitution", domain.ExecTierMedium, []string{"echo $(id)"}},
		{"variable", domain.ExecTierMedium, []string{"rm $HOME"}},
		{"chain", domain.ExecTierMedium, []string{"git status; rm -rf /"}},
		{"redirect", domain.ExecTierMedium, []string{"cat x > y"}},
		{"quotes", domain.ExecTierMedium, []string{`git commit -m "x"`}},
		{"relative program", domain.ExecTierMedium, []string{"./git status"}},
		{"wildcard program", domain.ExecTierMedium, []string{"* status"}},
		{"star in the middle", domain.ExecTierMedium, []string{"go * test"}},
		{"glob in a word", domain.ExecTierMedium, []string{"rm *.go"}},
		{"too long", domain.ExecTierMedium, []string{"echo " + strings.Repeat("a", domain.MaxExecAllowedCommandLen)}},
	} {
		rec := putExecSettings(t, e.handler, agentID, tc.tier, tc.commands)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", tc.name, rec.Body.String())
		require.Contains(t, rec.Body.String(), "invalid_exec_settings", tc.name)
	}
	tooMany := make([]string, domain.MaxExecAllowedCommands+1)
	for i := range tooMany {
		tooMany[i] = "echo " + strings.Repeat("x", i+1)
	}
	rec := putExecSettings(t, e.handler, agentID, domain.ExecTierMedium, tooMany)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	require.Equal(t, domain.ExecTierLow, getExecSettings(t, e.handler, "", agentID).Tier, "nothing was written")
}

func TestExecSettingsWarnings(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Exec Warn Squad", "Exec Warn Agent")

	rec := putExecSettings(t, e.handler, agentID, domain.ExecTierHigh, []string{"python3 *", "/usr/bin/bash", "npm test", "git *", "git status", "ls -la"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var v execSettingsView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	require.Len(t, v.Warnings, 4, v.Warnings)
	require.Contains(t, v.Warnings[0], "python3")
	require.Contains(t, v.Warnings[0], "from its arguments")
	require.Contains(t, v.Warnings[1], "/usr/bin/bash")
	require.Contains(t, v.Warnings[2], "npm test")
	require.Contains(t, v.Warnings[2], "files in the workspace")
	require.Contains(t, v.Warnings[3], "git *")
	require.Contains(t, v.Warnings[3], "any arguments")
	require.Len(t, getExecSettings(t, e.handler, "", agentID).Warnings, 4, "GET reports the same warnings")

	rec = putExecSettings(t, e.handler, agentID, domain.ExecTierMedium, []string{})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	require.Equal(t, []string{"allowed_commands is empty: at tier medium every command is refused"}, v.Warnings)
}

func TestExecSettingsPlatformFloor(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Exec Floor Squad", "Exec Floor Agent")
	setExecMinTier(t, e, domain.ExecTierMedium)

	v := getExecSettings(t, e.handler, "", agentID)
	require.Equal(t, domain.ExecTierLow, v.Tier)
	require.Equal(t, domain.ExecTierMedium, v.MinTier)
	require.Equal(t, domain.ExecTierMedium, v.EffectiveTier, "a stored tier below the floor is raised")
	p := myExecPolicy(t, e.handler, agentID, token)
	require.Equal(t, domain.ExecTierMedium, p["tier"])
	require.NotContains(t, p, "minTier", "the runtime gets the effective tier, not the floor")

	rec := putExecSettings(t, e.handler, agentID, domain.ExecTierLow, []string{})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "below_platform_min_tier")

	rec = putExecSettings(t, e.handler, agentID, domain.ExecTierHigh, []string{"npm test"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, domain.ExecTierHigh, myExecPolicy(t, e.handler, agentID, token)["tier"], "an owner may go above the floor")
}

func TestExecPlatformPolicyMinTierValidation(t *testing.T) {
	t.Parallel()
	require.Empty(t, domain.ValidateBuiltinPolicy(domain.BuiltinToolExec, json.RawMessage(`{"minTier":"high"}`)))
	require.NotEmpty(t, domain.ValidateBuiltinPolicy(domain.BuiltinToolExec, json.RawMessage(`{"minTier":"extreme"}`)))
	require.NotEmpty(t, domain.ValidateBuiltinPolicy(domain.BuiltinToolExec, json.RawMessage(`{"minTier":2}`)))
}

func TestExecSettingsIfMatchAndAudit(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, _ := agentWithCredential(t, e.handler, e.fw, "Exec Audit Squad", "Exec Audit Agent")
	agent, err := e.store.GetAgent(context.Background(), agentID)
	require.NoError(t, err)
	audits := func() []*domain.AuditEntry {
		all, err := e.store.ListAudit(context.Background(), agent.SquadID, 500)
		require.NoError(t, err)
		out := []*domain.AuditEntry{}
		for _, a := range all {
			if a.Action == "agent_exec_settings.set" {
				out = append(out, a)
			}
		}
		return out
	}
	body := map[string]any{"tier": domain.ExecTierMedium, "allowed_commands": []string{"npm test"}}
	cur := getExecSettings(t, e.handler, "", agentID)

	for _, header := range []string{"", "*"} {
		rec := putExecSettingsRaw(t, e.handler, "", agentID, header, body)
		require.Equal(t, http.StatusPreconditionRequired, rec.Code, rec.Body.String())
	}
	rec := putExecSettingsRaw(t, e.handler, "", agentID, `"stale"`, body)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	require.Empty(t, audits())

	rec = putExecSettingsRaw(t, e.handler, "", agentID, `"`+cur.ETag+`"`, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = putExecSettingsRaw(t, e.handler, "", agentID, `"`+cur.ETag+`"`, body)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, "the old etag is stale now")

	// An unchanged PUT writes nothing.
	rec = putExecSettings(t, e.handler, agentID, domain.ExecTierMedium, []string{"npm  test"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	entries := audits()
	require.Len(t, entries, 1)
	require.Equal(t, agentID, entries[0].ResourceID)
	require.Equal(t, "user", entries[0].ActorType)
	var meta struct {
		TierBefore string   `json:"tier_before"`
		Tier       string   `json:"tier"`
		Added      []string `json:"added"`
		Removed    []string `json:"removed"`
	}
	require.NoError(t, json.Unmarshal(entries[0].Metadata, &meta))
	require.Equal(t, domain.ExecTierLow, meta.TierBefore)
	require.Equal(t, domain.ExecTierMedium, meta.Tier)
	require.Equal(t, []string{"npm test"}, meta.Added)
	require.Equal(t, []string{}, meta.Removed)
}

func TestExecSettingsAuth(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	path := execSettingsPath(e.agentID)
	owner := getExecSettings(t, e.handler, authUser, e.agentID)
	ifMatch := `"` + owner.ETag + `"`
	body := map[string]any{"tier": domain.ExecTierHigh, "allowed_commands": []string{}}

	rec := rawCall(t, e.handler, http.MethodGet, path, "", "", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	var denied map[string]map[string]string
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, path, nil, http.StatusForbidden, &denied)
	// A platform admin who does not own the squad may read, not change.
	admin := getExecSettings(t, e.handler, authAdmin, e.agentID)
	require.Equal(t, owner.Tier, admin.Tier)
	for _, who := range []string{authToolsOther, authAdmin} {
		rec = putExecSettingsRaw(t, e.handler, who, e.agentID, ifMatch, body)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	}
	require.Equal(t, domain.ExecTierLow, getExecSettings(t, e.handler, authUser, e.agentID).Tier)
}

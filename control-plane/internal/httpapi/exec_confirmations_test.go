package httpapi

// ADR-0028 D3 (S-457 PR 3a) handler tests: the agent asks for the owner's
// approval of a command at tier high, the squad owner (only) decides, and
// the agent consumes the decision.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	pathMyExecConfirmations = "/api/v1/agents/me/exec/confirmations"
	execProgramGit          = "/usr/bin/git"
)

var gitPushMain = []string{"git", "push", "origin", "main"}

type execConfEnv struct {
	s       *Server
	handler http.Handler
	store   *storage.MemoryStore
	fw      *fakeCRWriter
	squadID string
	agentID string
	token   string
	ownerID string
}

// newExecConfEnv seeds, in OIDC mode, a squad and an agent owned by
// authUser, with the exec built-in granted and the tier set to high.
func newExecConfEnv(t *testing.T) *execConfEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	store := storage.NewMemoryStore()
	require.NoError(t, store.SeedSystemExec(context.Background()))
	fw := &fakeCRWriter{}
	s := buildServer(cfg, store, serverDeps{
		oidcAuth: headerOIDC{
			authUser:       {Email: "owner@example.com", Name: "Owner"},
			authToolsOther: {Email: "other@example.com", Name: "Other"},
			authAdmin:      {Email: adminEmail, Name: "Admin", Groups: []string{platformAdminGroup}},
		},
		crWriter:      fw,
		tokenReviewer: testGatewayReviewer{},
	})
	public, internal := s.publicRouter(), s.internalRouter()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") {
			internal.ServeHTTP(w, r)
			return
		}
		public.ServeHTTP(w, r)
	})
	e := &execConfEnv{s: s, handler: handler, store: store, fw: fw}
	enabled := true
	_, err := store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolExec, &enabled,
		json.RawMessage(`{"timeoutSeconds":60}`), "admin")
	require.NoError(t, err)
	var owner domain.User
	doJSONAuth(t, handler, authUser, http.MethodGet, pathAuthMe, nil, http.StatusOK, &owner)
	e.ownerID = owner.ID
	var other domain.User
	doJSONAuth(t, handler, authToolsOther, http.MethodGet, pathAuthMe, nil, http.StatusOK, &other)
	var admin domain.User
	doJSONAuth(t, handler, authAdmin, http.MethodGet, pathAuthMe, nil, http.StatusOK, &admin)

	var squad domain.Squad
	doJSONAuth(t, handler, authUser, http.MethodPost, pathSquads, map[string]any{"name": "Exec Squad"}, http.StatusCreated, &squad)
	e.squadID = squad.ID
	e.agentID, e.token = e.newAgent(t, "Builder")
	e.setTier(t, e.agentID, domain.ExecTierHigh)
	return e
}

// newAgent adds an agent to the squad with the exec built-in and returns
// its id and credential.
func (e *execConfEnv) newAgent(t *testing.T, name string) (string, string) {
	t.Helper()
	var agent domain.Agent
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathSquadsPrefix+e.squadID+pathAgents, map[string]any{
		"name": name, "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	tok, ok := e.fw.credentialTokens[identity.CredentialRef]
	require.True(t, ok)
	setBuiltinGrants(t, e.handler, authUser, agent.ID, []string{domain.BuiltinToolExec})
	return agent.ID, tok
}

func (e *execConfEnv) setTier(t *testing.T, agentID, tier string) {
	t.Helper()
	cur := getExecSettings(t, e.handler, authUser, agentID)
	rec := putExecSettingsRaw(t, e.handler, authUser, agentID, `"`+cur.ETag+`"`,
		map[string]any{"tier": tier, "allowed_commands": []string{}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func (e *execConfEnv) askAs(t *testing.T, agentID, token string, argv []string, program string, want int) (ConfirmationCheckResult, map[string]map[string]string) {
	t.Helper()
	rec := doAgentRequest(t, e.handler, agentID, token, http.MethodPost, pathMyExecConfirmations,
		map[string]any{"argv": argv, "program": program})
	require.Equal(t, want, rec.Code, rec.Body.String())
	var res ConfirmationCheckResult
	var errBody map[string]map[string]string
	if want == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	} else {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	}
	return res, errBody
}

func (e *execConfEnv) ask(t *testing.T, argv []string) ConfirmationCheckResult {
	t.Helper()
	res, _ := e.askAs(t, e.agentID, e.token, argv, execProgramGit, http.StatusOK)
	return res
}

func (e *execConfEnv) askErr(t *testing.T, argv []string, program string, want int) string {
	t.Helper()
	_, body := e.askAs(t, e.agentID, e.token, argv, program, want)
	return body["error"]["code"]
}

func (e *execConfEnv) consumeAs(t *testing.T, agentID, token, confID string, argv []string, want int) ConfirmationConsumeResult {
	t.Helper()
	rec := doAgentRequest(t, e.handler, agentID, token, http.MethodPost,
		pathMyExecConfirmations+"/"+confID+"/consume", map[string]any{"argv": argv})
	require.Equal(t, want, rec.Code, rec.Body.String())
	var res ConfirmationConsumeResult
	if want == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	}
	return res
}

func (e *execConfEnv) consume(t *testing.T, confID string, argv []string) ConfirmationConsumeResult {
	t.Helper()
	return e.consumeAs(t, e.agentID, e.token, confID, argv, http.StatusOK)
}

func (e *execConfEnv) decide(t *testing.T, who, confID, action string, body any, want int) map[string]any {
	t.Helper()
	raw := ""
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		raw = string(b)
	}
	rec := rawCall(t, e.handler, http.MethodPost, "/api/v1/confirmations/"+confID+"/"+action, raw, who, "")
	require.Equal(t, want, rec.Code, rec.Body.String())
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func (e *execConfEnv) setNow(now time.Time) {
	e.s.confirmationNow = func() time.Time { return now }
}

func TestExecConfirmApproveOnceFlow(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)

	first := e.ask(t, gitPushMain)
	require.Equal(t, "pending", first.Mode)
	require.NotEmpty(t, first.ConfirmationID)
	again := e.ask(t, gitPushMain)
	require.Equal(t, first.ConfirmationID, again.ConfirmationID, "the same ask reuses the pending row")

	// One owner message, addressed to the squad owner.
	msgs := actionRequired(ownerInbox(t, e.store, e.ownerID))
	require.Len(t, msgs, 1)
	require.Equal(t, "Allow Builder to run git?", msgs[0].Subject)
	require.Contains(t, msgs[0].Body, "git push origin main")
	conf, err := e.store.GetPendingConfirmation(context.Background(), first.ConfirmationID)
	require.NoError(t, err)
	require.Equal(t, storage.SystemExecResourceID, conf.ResourceID)
	require.Equal(t, e.ownerID, conf.RequestedBy)
	require.Equal(t, "exec#git", conf.Tool)
	require.Equal(t, gitPushMain, conf.ExecArgv)
	require.Equal(t, domain.ExecArgsHash(gitPushMain), conf.ArgsHash)
	require.Equal(t, "Run: git push origin main\nProgram: /usr/bin/git", conf.Display)

	// The owner's list shows it, with the argv.
	var mine []domain.PendingConfirmation
	doJSONAuth(t, e.handler, authUser, http.MethodGet, "/api/v1/confirmations?mine=true", nil, http.StatusOK, &mine)
	require.Len(t, mine, 1)
	require.Equal(t, gitPushMain, mine[0].ExecArgv)
	require.Equal(t, "Builder", mine[0].AgentName)

	require.Equal(t, "confirmation_pending", e.consume(t, first.ConfirmationID, gitPushMain).Reason)

	// Only the squad owner decides: not another user, not the admin.
	for _, who := range []string{authToolsOther, authAdmin} {
		e.decide(t, who, first.ConfirmationID, "approve-once", nil, http.StatusForbidden)
		e.decide(t, who, first.ConfirmationID, "deny", nil, http.StatusForbidden)
		e.decide(t, who, first.ConfirmationID, "approve-standing", nil, http.StatusForbidden)
	}
	e.decide(t, authUser, first.ConfirmationID, "approve-once", nil, http.StatusOK)

	// An agent that stopped waiting and asks again gets the approval.
	reask := e.ask(t, gitPushMain)
	require.Equal(t, ConfirmationCheckResult{Mode: "approved", ConfirmationID: first.ConfirmationID}, reask)

	require.Equal(t, "args_hash_mismatch", e.consume(t, first.ConfirmationID, []string{"git", "push", "origin", "dev"}).Reason)
	ok := e.consume(t, first.ConfirmationID, gitPushMain)
	require.True(t, ok.Allowed)
	require.Equal(t, "once", ok.Mode)
	require.Equal(t, "denied_replayed", e.consume(t, first.ConfirmationID, gitPushMain).Reason)

	// Consumed: the next run asks again.
	next := e.ask(t, gitPushMain)
	require.Equal(t, "pending", next.Mode)
	require.NotEqual(t, first.ConfirmationID, next.ConfirmationID)
}

func TestExecConfirmApprovalTTL(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	wall := time.Now().UTC()
	e.setNow(wall)
	res := e.ask(t, gitPushMain)
	e.decide(t, authUser, res.ConfirmationID, "approve-once", nil, http.StatusOK)

	e.setNow(wall.Add(confirmationOnceTTL + time.Minute))
	again := e.ask(t, gitPushMain)
	require.Equal(t, "pending", again.Mode, "an approval past its TTL is not reused")
	require.NotEqual(t, res.ConfirmationID, again.ConfirmationID)
	require.Equal(t, "approval_expired", e.consume(t, res.ConfirmationID, gitPushMain).Reason)
}

func TestExecConfirmDeny(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	res := e.ask(t, gitPushMain)
	e.decide(t, authUser, res.ConfirmationID, "deny", map[string]any{"reason": "not on main"}, http.StatusOK)
	got := e.consume(t, res.ConfirmationID, gitPushMain)
	require.False(t, got.Allowed)
	require.Equal(t, "denied_by_owner: not on main", got.Reason)
}

func TestExecConfirmStandingScopes(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	ctx := context.Background()

	res := e.ask(t, gitPushMain)
	e.decide(t, authUser, res.ConfirmationID, "approve-standing", map[string]any{"scope": "everything"}, http.StatusBadRequest)
	out := e.decide(t, authUser, res.ConfirmationID, "approve-standing", map[string]any{"scope": "family"}, http.StatusOK)
	grant := out["standing_grant"].(map[string]any)
	require.Equal(t, "exec*git push *", grant["tool"])
	require.Equal(t, storage.SystemExecResourceID, grant["resource_id"])

	got := e.consume(t, res.ConfirmationID, gitPushMain)
	require.True(t, got.Allowed)
	require.Equal(t, "standing", got.Mode)

	// The family covers other pushes, not other git commands.
	auto := e.ask(t, []string{"git", "push", "origin", "dev"})
	require.Equal(t, "auto", auto.Mode)
	require.Equal(t, grant["id"], auto.MatchedStandingGrantID)
	require.Equal(t, "pending", e.ask(t, []string{"git", "status"}).Mode)

	// A one-word command has no family; exact is the default scope.
	one := e.ask(t, []string{"make"})
	e.decide(t, authUser, one.ConfirmationID, "approve-standing", map[string]any{"scope": "family"}, http.StatusBadRequest)
	exact := e.decide(t, authUser, one.ConfirmationID, "approve-standing", nil, http.StatusOK)
	require.Equal(t, "exec=make", exact["standing_grant"].(map[string]any)["tool"])
	require.Equal(t, "auto", e.ask(t, []string{"make"}).Mode)
	require.Equal(t, "pending", e.ask(t, []string{"make", "clean"}).Mode)

	// The owner lists both grants; another user sees none.
	var grants []domain.StandingGrant
	doJSONAuth(t, e.handler, authUser, http.MethodGet, "/api/v1/standing-grants", nil, http.StatusOK, &grants)
	require.Len(t, grants, 2)
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, "/api/v1/standing-grants", nil, http.StatusOK, &grants)
	require.Empty(t, grants)

	// Only the owner revokes.
	grantID := grant["id"].(string)
	for _, who := range []string{authToolsOther, authAdmin} {
		rec := rawCall(t, e.handler, http.MethodDelete, "/api/v1/standing-grants/"+grantID, "", who, "")
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	}
	rec := rawCall(t, e.handler, http.MethodDelete, "/api/v1/standing-grants/"+grantID, "", authUser, "")
	require.Less(t, rec.Code, 300, rec.Body.String())
	require.Equal(t, "pending", e.ask(t, []string{"git", "push", "origin", "dev"}).Mode)
	require.Equal(t, "standing_grant_not_live", e.consume(t, res.ConfirmationID, gitPushMain).Reason)

	// A scope is for exec confirmations only.
	plain, err := e.store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: storage.SystemExecResourceID, AgentID: e.agentID, Tool: "exec#x", ArgsHash: confArgsHash,
		State: domain.ConfirmationPending, RequestedBy: e.ownerID,
	})
	require.NoError(t, err)
	e.decide(t, authUser, plain.ID, "approve-standing", map[string]any{"scope": "exact"}, http.StatusBadRequest)
}

func TestExecConfirmTier(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)

	res := e.ask(t, gitPushMain)
	e.decide(t, authUser, res.ConfirmationID, "approve-once", nil, http.StatusOK)

	// Below high there is nothing to ask, and an approval is not used.
	e.setTier(t, e.agentID, domain.ExecTierMedium)
	require.Equal(t, "exec_tier_not_high", e.askErr(t, gitPushMain, execProgramGit, http.StatusConflict))
	require.Equal(t, "exec_tier_changed", e.consume(t, res.ConfirmationID, gitPushMain).Reason)
	conf, err := e.store.GetPendingConfirmation(context.Background(), res.ConfirmationID)
	require.NoError(t, err)
	require.Nil(t, conf.ConsumedAt, "the approval is not claimed")

	// The platform floor raises the effective tier.
	setExecMinTier(t, grantsEnv{store: e.store}, domain.ExecTierHigh)
	require.True(t, e.consume(t, res.ConfirmationID, gitPushMain).Allowed)

	// Without the exec built-in the routes are closed.
	setBuiltinGrants(t, e.handler, authUser, e.agentID, []string{})
	e.askErr(t, gitPushMain, execProgramGit, http.StatusForbidden)
	e.consumeAs(t, e.agentID, e.token, res.ConfirmationID, gitPushMain, http.StatusForbidden)
}

func TestExecConfirmRejectsBadArgv(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	many := make([]string, domain.MaxExecConfirmArgs+1)
	for i := range many {
		many[i] = "x"
	}
	for name, argv := range map[string][]string{
		"empty":      {},
		"blank":      {"  "},
		"nul":        {"git", "a\x00b"},
		"newline":    {"git", "a\nb"},
		"escape":     {"git", "\x1b[2J"},
		"bidi":       {"git", "\u202e"},
		"zero-width": {"git", "\u200b"},
		"too many":   many,
		"too long":   {"git", strings.Repeat("a", domain.MaxExecConfirmArgBytes+1)},
	} {
		require.Equal(t, "invalid_exec_argv", e.askErr(t, argv, execProgramGit, http.StatusBadRequest), name)
	}
	for name, program := range map[string]string{
		"relative": "git",
		"empty":    "",
		"control":  "/usr/bin/gi\x1bt",
		"too long": "/" + strings.Repeat("a", domain.MaxExecProgramBytes),
	} {
		require.Equal(t, "invalid_exec_argv", e.askErr(t, gitPushMain, program, http.StatusBadRequest), name)
	}
	res := e.ask(t, gitPushMain)
	e.consumeAs(t, e.agentID, e.token, res.ConfirmationID, []string{"git", " "}, http.StatusBadRequest)
	require.Empty(t, actionRequired(ownerInbox(t, e.store, e.ownerID))[1:], "rejected asks send nothing")
}

func TestExecConfirmPendingCap(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	var first string
	for i := range execPendingCap {
		res := e.ask(t, []string{"echo", strings.Repeat("a", i+1)})
		require.Equal(t, "pending", res.Mode)
		if i == 0 {
			first = res.ConfirmationID
		}
	}
	require.Equal(t, "too_many_pending", e.askErr(t, []string{"echo", "one more"}, "/usr/bin/echo", http.StatusTooManyRequests))
	// An ask that matches a pending row is not refused.
	require.Equal(t, first, e.ask(t, []string{"echo", "a"}).ConfirmationID)
	// Deciding one frees a place.
	e.decide(t, authUser, first, "deny", nil, http.StatusOK)
	require.Equal(t, "pending", e.ask(t, []string{"echo", "one more"}).Mode)
	require.Len(t, actionRequired(ownerInbox(t, e.store, e.ownerID)), execPendingCap+1)
}

// The decider is the squad owner at decision time; an agent cannot use
// another agent's confirmation; the gateway cannot ask or release.
func TestExecConfirmBoundaries(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	res := e.ask(t, gitPushMain)

	otherID, otherToken := e.newAgent(t, "Other")
	e.setTier(t, otherID, domain.ExecTierHigh)
	e.consumeAs(t, otherID, otherToken, res.ConfirmationID, gitPushMain, http.StatusNotFound)
	e.consumeAs(t, e.agentID, e.token, "00000000-0000-4000-8000-000000000000", gitPushMain, http.StatusNotFound)
	// Each agent has its own rows.
	require.NotEqual(t, res.ConfirmationID, e.mustAskAs(t, otherID, otherToken).ConfirmationID)

	// Gateway check and consume refuse system-exec.
	var denied map[string]map[string]string
	doJSONAuth(t, e.handler, authBob, http.MethodPost, "/internal/v1/confirmation/check", map[string]any{
		"resource_id": storage.SystemExecResourceID, "agent_id": e.agentID, "tool": "exec#git",
		"args_hash": domain.ExecArgsHash(gitPushMain),
	}, http.StatusForbidden, &denied)
	e.decide(t, authUser, res.ConfirmationID, "approve-once", nil, http.StatusOK)
	doJSONAuth(t, e.handler, authBob, http.MethodPost, "/internal/v1/confirmation/consume", map[string]any{
		"id": res.ConfirmationID, "args_hash": domain.ExecArgsHash(gitPushMain),
	}, http.StatusNotFound, &denied)
	require.True(t, e.consume(t, res.ConfirmationID, gitPushMain).Allowed, "the gateway did not claim it")
}

func (e *execConfEnv) mustAskAs(t *testing.T, agentID, token string) ConfirmationCheckResult {
	t.Helper()
	res, _ := e.askAs(t, agentID, token, gitPushMain, execProgramGit, http.StatusOK)
	return res
}

// A squad without an owner who can be loaded has nobody to decide, so
// the ask is refused (design review, flag D). squads.owner_id is a
// NOT NULL foreign key, so this is a guard, reached here directly.
func TestExecConfirmNoDecider(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	ctx := context.Background()
	_, err := e.s.execSquadOwner(ctx, &domain.Agent{ID: e.agentID, SquadID: "00000000-0000-4000-8000-0000000000ff"})
	require.ErrorIs(t, err, errExecNoDecider)
	agent, err := e.store.GetAgent(ctx, e.agentID)
	require.NoError(t, err)
	agent.SquadID = "00000000-0000-4000-8000-0000000000ff"
	_, err = e.s.requestExecConfirmation(ctx, agent, gitPushMain, execProgramGit)
	require.ErrorIs(t, err, errExecNoDecider)
	owner, err := e.s.execSquadOwner(ctx, &domain.Agent{ID: e.agentID, SquadID: e.squadID})
	require.NoError(t, err)
	require.Equal(t, e.ownerID, owner)
}

// system-exec is never granted: not by a grant request, not directly.
func TestExecResourceNotGrantable(t *testing.T) {
	t.Parallel()
	e := newExecConfEnv(t)
	for _, who := range []string{authUser, authAdmin} {
		var body map[string]map[string]string
		doJSONAuth(t, e.handler, who, http.MethodPost, pathGrantRequests, map[string]any{
			"resource_id": storage.SystemExecResourceID, "agent_id": e.agentID,
		}, http.StatusConflict, &body)
		require.Equal(t, "system_exec_not_grantable", body["error"]["code"])
	}
	raw, err := json.Marshal([]map[string]any{{"resource_type": "exec", "resource_id": storage.SystemExecResourceID}})
	require.NoError(t, err)
	rec := rawCall(t, e.handler, http.MethodPut, pathAgentsPrefix+e.agentID+pathPermissions, string(raw), authUser, "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	held, err := e.store.AgentHasPermission(context.Background(), e.agentID, domain.ResExec, storage.SystemExecResourceID)
	require.NoError(t, err)
	require.False(t, held)
}

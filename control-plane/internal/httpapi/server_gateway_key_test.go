// WP3 tests: binding-derived virtual-key allow-lists, precise provisioning
// errors, the agent binding PATCH API, and bidirectional key convergence
// (ADR-0010 D4/D5/D6/D7). These replace the WP-era grant-union tests:
// no key provisioning path may derive models from ai_provider grants.

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// recordingGateway is a LiteLLM admin-API stand-in that records key lifecycle
// calls and can be told to fail a specific operation.
type recordingGateway struct {
	mu           sync.Mutex
	generated    []map[string]any
	updated      []map[string]any
	deleted      []string
	live         map[string][]string // token → current model allow-list (WP4 invariant)
	aliases      map[string]string   // key_alias → token (S-129 unique-alias enforcement)
	failGenerate bool
	failUpdate   bool
	failDelete   bool
	// unknownKeys404 makes /key/delete answer 404 "No keys found" for
	// tokens the fake never issued — mirroring LiteLLM (S-222). Off by
	// default so existing lenient lifecycle tests are unaffected.
	unknownKeys404 bool
	// enforceUniqueAlias makes /key/generate reject a duplicate alias with
	// 400 "already exists", mirroring LiteLLM. Off by default so existing
	// lifecycle tests keep their lenient stand-in.
	enforceUniqueAlias bool
	seq                int

	// S-GWREG model-deployment surface: records /model/* calls and
	// keeps a live model_name → deployment-id map so the control
	// plane's find/update/delete flows behave against the stand-in.
	modelDeployed   []map[string]any
	modelUpdated    []map[string]any
	modelDeleted    []string
	modelLive       map[string]string // model_name → deployment id
	failModelDeploy bool
	failModelUpdate bool
	failModelDelete bool
	// S-430: litellm_params per deployment id as LiteLLM stores them
	// (/model/update merges: an absent field keeps the stored value),
	// extra same-name deployments listed by /model/info (a deprecated
	// model's leftover, another provider's model), and a /model/info
	// failure switch.
	modelParams   map[string]map[string]any
	modelShadow   []shadowDeployment
	failModelInfo bool
}

// shadowDeployment is a gateway deployment outside modelLive's one id
// per name (S-430).
type shadowDeployment struct {
	Name   string
	ID     string
	Params map[string]any
}

func (g *recordingGateway) storeModelParams(id string, params map[string]any, merge bool) {
	if g.modelParams == nil {
		g.modelParams = map[string]map[string]any{}
	}
	stored := g.modelParams[id]
	if stored == nil || !merge {
		stored = map[string]any{}
	}
	for k, v := range params {
		if v != nil {
			stored[k] = v
		}
	}
	g.modelParams[id] = stored
}

// paramsOfDeployment returns the stored litellm_params of a deployment.
func (g *recordingGateway) paramsOfDeployment(id string) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]any{}
	for k, v := range g.modelParams[id] {
		out[k] = v
	}
	return out
}

// canCall reports whether the virtual key identified by token is still live
// AND allowed to call model. This simulates the gateway-side enforcement
// of the compiled allow-list: if key convergence is skipped, the live
// entry still contains the revoked model and canCall stays true — which
// is exactly what the WP4 invariant tests assert against.
func (g *recordingGateway) canCall(token, model string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.live == nil {
		return false
	}
	models, ok := g.live[token]
	if !ok {
		return false
	}
	for _, m := range models {
		if m == model {
			return true
		}
	}
	return false
}

func gatewayModelsField(body map[string]any) []string {
	raw, _ := body["models"].([]any)
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		if s, ok := m.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (g *recordingGateway) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.mu.Lock()
		defer g.mu.Unlock()
		switch r.URL.Path {
		case "/key/generate":
			g.handleGenerate(w, body)
		case "/key/update":
			g.handleUpdate(w, body)
		case "/key/delete":
			g.handleDelete(w, body)
		case "/key/list":
			g.handleList(w, r)
		case "/model/new":
			g.handleModelNew(w, body)
		case "/model/update":
			g.handleModelUpdate(w, body)
		case "/model/delete":
			g.handleModelDelete(w, body)
		case "/model/info":
			g.handleModelInfo(w)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// handleModelNew records a /model/new registration (S-GWREG).
func (g *recordingGateway) handleModelNew(w http.ResponseWriter, body map[string]any) {
	if g.failModelDeploy {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if g.modelLive == nil {
		g.modelLive = map[string]string{}
	}
	g.seq++
	id := fmt.Sprintf("dep-%d", g.seq)
	name, _ := body["model_name"].(string)
	// LiteLLM keys deployments by id: a second deployment with the same
	// name does not replace the first (S-437). Keep the earlier one
	// listed.
	if prev, ok := g.modelLive[name]; ok {
		g.modelShadow = append(g.modelShadow, shadowDeployment{Name: name, ID: prev})
	}
	g.modelLive[name] = id
	params, _ := body["litellm_params"].(map[string]any)
	g.storeModelParams(id, params, false)
	g.modelDeployed = append(g.modelDeployed, body)
	_ = json.NewEncoder(w).Encode(map[string]any{"model_info": map[string]any{"id": id}})
}

// handleModelUpdate records a /model/update (S-GWREG).
//
// It mimics the REAL LiteLLM contract discovered live in S-303: the
// deployment is located by model_info.id, and an update whose
// model_info.id is missing or does not match a live deployment id is
// rejected with 400 "Authentication Error, model not found". A fake
// that accepted any shape let a top-level-"id"-only bug ship; this
// guard makes that regression fail loudly in tests.
func (g *recordingGateway) handleModelUpdate(w http.ResponseWriter, body map[string]any) {
	if g.failModelUpdate {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var wantID string
	if mi, ok := body["model_info"].(map[string]any); ok {
		wantID, _ = mi["id"].(string)
	}
	found := false
	for _, id := range g.modelLive {
		if wantID != "" && id == wantID {
			found = true
			break
		}
	}
	for _, d := range g.modelShadow {
		if wantID != "" && d.ID == wantID {
			found = true
		}
	}
	if !found {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{"message": "Authentication Error, model not found"},
		})
		return
	}
	params, _ := body["litellm_params"].(map[string]any)
	g.storeModelParams(wantID, params, true)
	g.modelUpdated = append(g.modelUpdated, body)
	_ = json.NewEncoder(w).Encode(map[string]any{"updated": true})
}

// handleModelDelete records a /model/delete (S-GWREG).
func (g *recordingGateway) handleModelDelete(w http.ResponseWriter, body map[string]any) {
	if g.failModelDelete {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	id, _ := body["id"].(string)
	g.modelDeleted = append(g.modelDeleted, id)
	for name, depID := range g.modelLive {
		if depID == id {
			delete(g.modelLive, name)
		}
	}
	kept := g.modelShadow[:0]
	for _, d := range g.modelShadow {
		if d.ID != id {
			kept = append(kept, d)
		}
	}
	g.modelShadow = kept
	_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
}

// handleModelInfo serves GET /model/info from the live map (S-GWREG).
// Like LiteLLM it returns litellm_params without the api_key.
func (g *recordingGateway) handleModelInfo(w http.ResponseWriter) {
	if g.failModelInfo {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	redacted := func(params map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range params {
			if k != "api_key" {
				out[k] = v
			}
		}
		return out
	}
	data := []map[string]any{}
	for name, id := range g.modelLive {
		data = append(data, map[string]any{"model_name": name, "litellm_params": redacted(g.modelParams[id]), "model_info": map[string]any{"id": id}})
	}
	for _, d := range g.modelShadow {
		params := d.Params
		if stored := g.modelParams[d.ID]; stored != nil {
			params = stored
		}
		data = append(data, map[string]any{"model_name": d.Name, "litellm_params": redacted(params), "model_info": map[string]any{"id": d.ID}})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// modelNames returns the currently-live gateway model names (S-GWREG).
func (g *recordingGateway) modelNames() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.modelLive))
	for name := range g.modelLive {
		out = append(out, name)
	}
	return out
}

// handleList serves GET /key/list?key_alias=... — the lookup the control
// plane uses to adopt an existing key on alias collision (S-129).
func (g *recordingGateway) handleList(w http.ResponseWriter, r *http.Request) {
	alias := r.URL.Query().Get("key_alias")
	keys := []map[string]any{}
	if alias != "" {
		if token, ok := g.aliases[alias]; ok {
			keys = append(keys, map[string]any{"token": token, "key_alias": alias})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

// handleGenerate records a /key/generate call (S-126 / S3776 split).
func (g *recordingGateway) handleGenerate(w http.ResponseWriter, body map[string]any) {
	if g.failGenerate {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	alias, _ := body["key_alias"].(string)
	if g.enforceUniqueAlias && alias != "" {
		if _, exists := g.aliases[alias]; exists {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"message": fmt.Sprintf("Key with alias '%s' already exists. Unique key aliases across all keys are required.", alias),
				},
			})
			return
		}
	}
	g.seq++
	token := "tok-" + string(rune('a'+g.seq))
	if g.live == nil {
		g.live = map[string][]string{}
	}
	g.live[token] = gatewayModelsField(body)
	if g.aliases == nil {
		g.aliases = map[string]string{}
	}
	if alias != "" {
		g.aliases[alias] = token
	}
	g.generated = append(g.generated, body)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"key":   "sk-generated-" + string(rune('a'+g.seq)),
		"token": token,
	})
}

// handleUpdate records a /key/update call (S-126 / S3776 split).
func (g *recordingGateway) handleUpdate(w http.ResponseWriter, body map[string]any) {
	if g.failUpdate {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if token, ok := body["key"].(string); ok && g.live != nil {
		g.live[token] = gatewayModelsField(body)
	}
	g.updated = append(g.updated, body)
	_ = json.NewEncoder(w).Encode(map[string]any{"updated": true})
}

// handleDelete records a /key/delete call (S-126 / S3776 split).
// S-222: LiteLLM takes the tokens in a "keys" list — a body without it
// is rejected 422 exactly like the real gateway.
func (g *recordingGateway) handleDelete(w http.ResponseWriter, body map[string]any) {
	if g.failDelete {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	keys := gatewayKeyList(body["keys"])
	if len(keys) == 0 {
		// Faithful to LiteLLM's request validation (S-222).
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "At least one of 'keys' or 'key_aliases' must be provided.",
		})
		return
	}
	missing := 0
	for _, token := range keys {
		if g.live != nil {
			if _, ok := g.live[token]; !ok {
				missing++
				continue
			}
			delete(g.live, token)
		}
		// Faithful to LiteLLM: deleting a key frees its alias for reuse.
		if g.aliases != nil {
			for alias, tok := range g.aliases {
				if tok == token {
					delete(g.aliases, alias)
				}
			}
		}
		g.deleted = append(g.deleted, token)
	}
	if missing > 0 && missing == len(keys) && g.unknownKeys404 {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "No keys found."})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
}

// gatewayKeyList coerces a JSON-decoded "keys" body field to []string.
func gatewayKeyList(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (g *recordingGateway) counts() (gen, upd int, del []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.generated), len(g.updated), append([]string{}, g.deleted...)
}

// lookupAlias returns the token stored for a key alias (S-129 tests).
func (g *recordingGateway) lookupAlias(alias string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	token, ok := g.aliases[alias]
	return token, ok
}

// gatewayFixture wires a server to a recording gateway and returns the pieces
// needed to drive binding-based key-lifecycle scenarios: one squad (owned by
// the dev admin), one agent, and two granted AI models named modelOne
// and modelTwo plus a third model ("openai/three") that is deliberately
// NOT granted to the owner.
type gatewayFixture struct {
	handler      http.Handler
	store        *storage.MemoryStore
	gateway      *recordingGateway
	squadID      string
	ownerID      string
	agentID      string
	modelA       domain.AIModel
	modelB       domain.AIModel
	modelNoGrant domain.AIModel
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	gw := &recordingGateway{}
	server := httptest.NewServer(gw.handler())
	t.Cleanup(server.Close)

	cfg := testConfig()
	cfg.LiteLLMAdminURL = server.URL
	cfg.LiteLLMMasterKey = "sk-test-master"
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(cfg, store, &fakeCRWriter{})

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, "/api/v1/squads", map[string]any{"name": "Key Squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+"/agents", map[string]any{"name": "Key Agent"}, http.StatusCreated, &agent)
	provider := createTestProvider(t, handler, "gw-provider")
	modelA := createTestAIModel(t, handler, provider.ID, modelOne)
	modelB := createTestAIModel(t, handler, provider.ID, modelTwo)
	modelNoGrant := createTestAIModel(t, handler, provider.ID, "openai/three")

	// Grant A and B (but NOT modelNoGrant) to the squad owner.
	doJSON(t, handler, http.MethodPut, pathUsersPrefix+squad.OwnerID+pathModels,
		map[string]any{"model_ids": []string{modelA.ID, modelB.ID}}, http.StatusOK, &[]domain.AIModel{})

	return &gatewayFixture{
		handler:      handler,
		store:        store,
		gateway:      gw,
		squadID:      squad.ID,
		ownerID:      squad.OwnerID,
		agentID:      agent.ID,
		modelA:       modelA,
		modelB:       modelB,
		modelNoGrant: modelNoGrant,
	}
}

// bind sets the agent's primary/fallback through the public PATCH API.
// Empty strings clear the respective slot.
func (f *gatewayFixture) bind(t *testing.T, primary, fallback string) domain.Agent {
	t.Helper()
	var agent domain.Agent
	doJSON(t, f.handler, http.MethodPatch, pathAgentsPrefix+f.agentID, map[string]any{
		"ai_model_id":          primary,
		"fallback_ai_model_id": fallback,
	}, http.StatusOK, &agent)
	return agent
}

// seedBinding writes the binding directly to the store, bypassing PATCH
// validation and key convergence — used to exercise the provisioning-time
// error paths that the write API would normally block earlier.
func (f *gatewayFixture) seedBinding(t *testing.T, primary, fallback string) {
	t.Helper()
	agent, err := f.store.GetAgent(context.Background(), f.agentID)
	require.NoError(t, err)
	agent.AIModelID = primary
	agent.FallbackAIModelID = fallback
	_, err = f.store.UpdateAgent(context.Background(), agent)
	require.NoError(t, err)
}

func (f *gatewayFixture) identity(t *testing.T) *domain.AgentIdentity {
	t.Helper()
	identity, err := f.store.GetAgentIdentity(context.Background(), f.agentID)
	require.NoError(t, err)
	return identity
}

func (f *gatewayFixture) createIdentity(t *testing.T) {
	t.Helper()
	var identity domain.AgentIdentity
	doJSON(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil, http.StatusCreated, &identity)
	require.NotEmpty(t, identity.ID)
}

func requireErrorCode(t *testing.T, handler http.Handler, method, path string, body any, wantStatus int, wantCode string) {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
	errObj := errorEnvelope(t, rec)
	require.Equal(t, wantCode, errObj["code"])
	require.NotEmpty(t, errObj["message"])
}

// fallbacksOf extracts the router_settings.fallbacks mapping recorded on a
// key generate/update body.
func fallbacksOf(t *testing.T, body map[string]any) []any {
	t.Helper()
	rs, ok := body["router_settings"].(map[string]any)
	require.True(t, ok, "key request carried no router_settings: %v", body)
	fbs, ok := rs["fallbacks"].([]any)
	require.True(t, ok, "router_settings carried no fallbacks: %v", rs)
	return fbs
}

// ---------------------------------------------------------------------------
// THE CRITICAL INVARIANT (ADR-0010 D5)
// ---------------------------------------------------------------------------

func TestBoundKeyContainsPrimaryAndFallback(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)

	gen, _, _ := f.gateway.counts()
	require.Equal(t, 1, gen)
	keyReq := f.gateway.generated[0]

	// The invariant: the virtual key's allow-list MUST contain BOTH the
	// primary and the fallback. If it only contained the primary, the
	// fallback would fail authorisation at the gateway during a primary
	// outage — the exact moment it is needed.
	require.ElementsMatch(t, []any{modelOne, modelTwo}, keyReq["models"])

	// The gateway (not the runtime) owns the failover: the key carries a
	// primary→fallback router mapping.
	require.Equal(t, []any{map[string]any{modelOne: []any{modelTwo}}}, fallbacksOf(t, keyReq))

	// D7 failure-class policy travels with the key.
	rs := keyReq["router_settings"].(map[string]any)
	rp := rs["retry_policy"].(map[string]any)
	require.EqualValues(t, 0, rp["BadRequestErrorRetries"], "400-class must not be retried")
	require.EqualValues(t, 0, rp["AuthenticationErrorRetries"], "upstream auth failures must not be retried with the same dead key")
	require.Greater(t, rp["RateLimitErrorRetries"], float64(0), "429 gets retries before fallback")
	require.Greater(t, rp["TimeoutErrorRetries"], float64(0), "timeouts get retries before fallback")
}

func TestBoundKeyWithoutFallbackHasNoFallbackMapping(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, "")
	f.createIdentity(t)

	_, _, _ = f.gateway.counts()
	keyReq := f.gateway.generated[0]
	require.ElementsMatch(t, []any{modelOne}, keyReq["models"])
	require.Empty(t, fallbacksOf(t, keyReq))
}

// ---------------------------------------------------------------------------
// Precise provisioning errors (replaces the S-104 no_llm_models_granted)
// ---------------------------------------------------------------------------

func TestUnboundAgentIdentityRejected(t *testing.T) {
	f := newGatewayFixture(t)
	requireErrorCode(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil,
		http.StatusConflict, "model_not_bound")
}

func TestNotGrantedToOwnerRejectedOnProvision(t *testing.T) {
	f := newGatewayFixture(t)
	// Seed past the PATCH validation so the provisioning path itself is
	// what rejects the ungranted binding.
	f.seedBinding(t, f.modelNoGrant.ID, "")
	requireErrorCode(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil,
		http.StatusForbidden, "model_not_granted")
}

func TestUngrantedFallbackRejectedOnProvision(t *testing.T) {
	f := newGatewayFixture(t)
	f.seedBinding(t, f.modelA.ID, f.modelNoGrant.ID)
	requireErrorCode(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil,
		http.StatusForbidden, "model_not_granted")
}

func TestDeprecatedModelRejectedOnProvision(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	doAdminNoBody(t, f.handler, http.MethodPost, pathAIModelItem+f.modelB.ID+pathDeprecate, http.StatusOK) // WP4: 200 + cascade report
	// WP4's deprecate cascade cleared the fallback binding; re-seed it
	// out-of-band so provisioning-time rejection of a deprecated binding
	// (WP3) is still what fails here.
	f.seedBinding(t, f.modelA.ID, f.modelB.ID)
	requireErrorCode(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil,
		http.StatusConflict, "model_deprecated")
}

func TestDeprecatedFallbackRejectedOnProvision(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	doAdminNoBody(t, f.handler, http.MethodPost, pathAIModelItem+f.modelA.ID+pathDeprecate, http.StatusOK) // WP4: 200 + cascade report
	f.seedBinding(t, f.modelA.ID, f.modelB.ID)
	requireErrorCode(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil,
		http.StatusConflict, "model_deprecated")
}

func TestGatewayFailureStillSurfacesAsBadGateway(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.gateway.mu.Lock()
	f.gateway.failGenerate = true
	f.gateway.mu.Unlock()
	requireErrorCode(t, f.handler, http.MethodPost, pathAgentsPrefix+f.agentID+pathIdentity, nil,
		http.StatusBadGateway, "llm_gateway_unavailable")
}

// ---------------------------------------------------------------------------
// Agent binding PATCH API
// ---------------------------------------------------------------------------

func TestPatchBindingPersistsAndConvergesKey(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, "")
	f.createIdentity(t)
	token := f.identity(t).GatewayKeyToken

	agent := f.bind(t, f.modelA.ID, f.modelB.ID)
	require.Equal(t, f.modelA.ID, agent.AIModelID)
	require.Equal(t, f.modelB.ID, agent.FallbackAIModelID)

	gen, upd, del := f.gateway.counts()
	require.Equal(t, 1, gen)
	require.Equal(t, 1, upd, "binding change must converge the live key")
	require.Empty(t, del)
	require.Equal(t, token, f.gateway.updated[0]["key"])
	require.ElementsMatch(t, []any{modelOne, modelTwo}, f.gateway.updated[0]["models"])
	require.Equal(t, []any{map[string]any{modelOne: []any{modelTwo}}}, fallbacksOf(t, f.gateway.updated[0]))
}

func TestPatchFallbackEqualsPrimaryRejected(t *testing.T) {
	f := newGatewayFixture(t)
	requireErrorCode(t, f.handler, http.MethodPatch, pathAgentsPrefix+f.agentID, map[string]any{
		"ai_model_id":          f.modelA.ID,
		"fallback_ai_model_id": f.modelA.ID,
	}, http.StatusBadRequest, "fallback_same_as_primary")
}

func TestPatchUngrantedModelRejected(t *testing.T) {
	f := newGatewayFixture(t)
	requireErrorCode(t, f.handler, http.MethodPatch, pathAgentsPrefix+f.agentID, map[string]any{
		"ai_model_id": f.modelNoGrant.ID,
	}, http.StatusForbidden, "model_not_granted")
}

func TestPatchUnknownModelRejected(t *testing.T) {
	f := newGatewayFixture(t)
	requireErrorCode(t, f.handler, http.MethodPatch, pathAgentsPrefix+f.agentID, map[string]any{
		"ai_model_id": "00000000-0000-4000-8000-000000000000",
	}, http.StatusBadRequest, "model_not_found")
}

func TestPatchDeprecatedModelRejected(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, "")
	doAdminNoBody(t, f.handler, http.MethodPost, pathAIModelItem+f.modelB.ID+pathDeprecate, http.StatusOK) // WP4: 200 + cascade report
	requireErrorCode(t, f.handler, http.MethodPatch, pathAgentsPrefix+f.agentID, map[string]any{
		"fallback_ai_model_id": f.modelB.ID,
	}, http.StatusConflict, "model_deprecated")
}

func TestPatchFallbackWithoutPrimaryRejected(t *testing.T) {
	f := newGatewayFixture(t)
	requireErrorCode(t, f.handler, http.MethodPatch, pathAgentsPrefix+f.agentID, map[string]any{
		"ai_model_id":          "",
		"fallback_ai_model_id": f.modelB.ID,
	}, http.StatusBadRequest, "bad_request")
}

func TestPatchClearFallbackShrinksAllowList(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)

	agent := f.bind(t, f.modelA.ID, "")
	require.Empty(t, agent.FallbackAIModelID)

	_, upd, _ := f.gateway.counts()
	require.Equal(t, 1, upd)
	require.ElementsMatch(t, []any{modelOne}, f.gateway.updated[0]["models"])
	require.Empty(t, fallbacksOf(t, f.gateway.updated[0]), "cleared fallback must clear the router fallbacks mapping")
}

func TestGetAgentReturnsBindingFields(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	var agent domain.Agent
	doJSON(t, f.handler, http.MethodGet, pathAgentsPrefix+f.agentID, nil, http.StatusOK, &agent)
	require.Equal(t, f.modelA.ID, agent.AIModelID)
	require.Equal(t, f.modelB.ID, agent.FallbackAIModelID)
}

// ---------------------------------------------------------------------------
// Convergence: sync in both directions
// ---------------------------------------------------------------------------

func TestSyncPrimaryChangeUpdatesKey(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)

	f.bind(t, f.modelB.ID, f.modelA.ID)
	_, upd, del := f.gateway.counts()
	require.Equal(t, 1, upd)
	require.Empty(t, del)
	require.ElementsMatch(t, []any{modelTwo, modelOne}, f.gateway.updated[0]["models"])
	require.Equal(t, []any{map[string]any{modelTwo: []any{modelOne}}}, fallbacksOf(t, f.gateway.updated[0]))
}

func TestSyncUnbindRevokesKey(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)
	token := f.identity(t).GatewayKeyToken

	f.bind(t, "", "")
	_, _, del := f.gateway.counts()
	require.Equal(t, []string{token}, del)
	require.Equal(t, domain.GatewayKeyRevoked, f.identity(t).GatewayKeyStatus)
}

func TestSyncRebindReprovisionsKey(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, "")
	f.createIdentity(t)
	f.bind(t, "", "") // revoked
	genBefore, _, _ := f.gateway.counts()

	f.bind(t, f.modelB.ID, f.modelA.ID)
	genAfter, upd, _ := f.gateway.counts()
	require.Equal(t, genBefore+1, genAfter)
	require.Equal(t, 0, upd)
	require.Equal(t, domain.GatewayKeyActive, f.identity(t).GatewayKeyStatus)
}

func TestGatewayFailureSurfacesInReconcile(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)
	token := f.identity(t).GatewayKeyToken

	f.gateway.mu.Lock()
	f.gateway.failUpdate = true
	f.gateway.mu.Unlock()

	// Change the binding out-of-band so reconcile is what tries (and
	// fails) to converge the key.
	f.seedBinding(t, f.modelB.ID, f.modelA.ID)
	var summary map[string]any
	doJSON(t, f.handler, http.MethodPost, pathGatewayKeysReconcile, nil, http.StatusOK, &summary)
	require.EqualValues(t, 1, summary["errors"])
	require.Contains(t, summary, "failures")

	// Key state untouched: still active with the original token.
	identity := f.identity(t)
	require.Equal(t, domain.GatewayKeyActive, identity.GatewayKeyStatus)
	require.Equal(t, token, identity.GatewayKeyToken)
}

func TestReconcileGatewayKeysRepairsDrift(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)

	// Simulate drift: identity says revoked (token lost) but the binding is
	// active and the gateway still holds the agent's key under its alias —
	// the exact S-129 stuck state. Reconcile now ADOPTS the live key rather
	// than failing /key/generate on the duplicate alias.
	_, err := f.store.SetAgentIdentityGatewayKey(context.Background(), f.agentID, "tok-lost", domain.GatewayKeyRevoked)
	require.NoError(t, err)

	var summary map[string]any
	doJSON(t, f.handler, http.MethodPost, pathGatewayKeysReconcile, nil, http.StatusOK, &summary)
	require.EqualValues(t, 1, summary["adopted"])

	identity := f.identity(t)
	require.Equal(t, domain.GatewayKeyActive, identity.GatewayKeyStatus)
	require.NotEmpty(t, identity.GatewayKeyToken)
	require.NotEqual(t, "tok-lost", identity.GatewayKeyToken, "recovered the gateway's real key token")

	// Idempotent: second run re-converges without error and without
	// generating another key.
	var summary2 map[string]any
	doJSON(t, f.handler, http.MethodPost, pathGatewayKeysReconcile, nil, http.StatusOK, &summary2)
	require.EqualValues(t, 1, summary2["updated"])
}

func TestReconcileRevokesUnboundAgentKey(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)
	token := f.identity(t).GatewayKeyToken

	// Drift: binding cleared out-of-band but key still marked active.
	f.seedBinding(t, "", "")

	var summary map[string]any
	doJSON(t, f.handler, http.MethodPost, pathGatewayKeysReconcile, nil, http.StatusOK, &summary)
	require.EqualValues(t, 1, summary["revoked"])
	require.Equal(t, domain.GatewayKeyRevoked, f.identity(t).GatewayKeyStatus)
	_, _, del := f.gateway.counts()
	require.Equal(t, []string{token}, del)
}

func TestReconcileReportsUngrantedBindingAsError(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, "")
	f.createIdentity(t)

	// WP4 owns forced grant-revocation cascades (which clear bindings and
	// converge keys). WP3's sync must still REFUSE to converge a binding
	// that is not granted — seed the ungranted binding directly so the
	// reconcile path itself is what refuses.
	f.seedBinding(t, f.modelNoGrant.ID, "")
	var summary map[string]any
	doJSON(t, f.handler, http.MethodPost, pathGatewayKeysReconcile, nil, http.StatusOK, &summary)
	require.EqualValues(t, 1, summary["errors"])
	require.Equal(t, domain.GatewayKeyActive, f.identity(t).GatewayKeyStatus, "refused convergence must not mutate the key")
}

func TestDeleteAgentRevokesGatewayKey(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)
	token := f.identity(t).GatewayKeyToken

	doJSONNoBody(t, f.handler, http.MethodDelete, pathAgentsPrefix+f.agentID, nil, http.StatusNoContent)

	_, _, del := f.gateway.counts()
	require.Equal(t, []string{token}, del)
}

func TestDeleteSquadRevokesGatewayKeys(t *testing.T) {
	f := newGatewayFixture(t)
	f.bind(t, f.modelA.ID, f.modelB.ID)
	f.createIdentity(t)
	token := f.identity(t).GatewayKeyToken

	doJSONNoBody(t, f.handler, http.MethodDelete, pathSquadsPrefix+f.squadID, nil, http.StatusNoContent)

	_, _, del := f.gateway.counts()
	require.Equal(t, []string{token}, del)
}

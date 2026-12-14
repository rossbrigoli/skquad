package httpapi

// S-430: a provider key, base URL or kind change reaches the provider's
// LiteLLM deployments on the update itself, without a manual model
// reconcile.

import (
	"context"
	"net/http"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/stretchr/testify/require"
)

const pathModelReconcile = "/api/v1/admin/gateway/models/reconcile"

type providerUpdateResponse struct {
	ID            string               `json:"id"`
	APIKeyMasked  string               `json:"api_key_masked"`
	GatewayModels *providerGatewaySync `json:"gateway_models"`
}

func modelUpdatesFor(gw *recordingGateway) []map[string]any {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	out := make([]map[string]any, len(gw.modelUpdated))
	copy(out, gw.modelUpdated)
	return out
}

func setGateway(gw *recordingGateway, f func(g *recordingGateway)) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	f(gw)
}

func liveDeploymentID(gw *recordingGateway, name string) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return gw.modelLive[name]
}

func updatedDeploymentID(t *testing.T, body map[string]any) string {
	t.Helper()
	info, ok := body["model_info"].(map[string]any)
	require.True(t, ok)
	id, _ := info["id"].(string)
	return id
}

// fpFor is the deployment fingerprint a model of a provider with these
// values gets.
func fpFor(t *testing.T, kind, baseURL, key, model string) string {
	t.Helper()
	id, ok := providerDeploymentIdentity(&domain.AIProvider{Kind: kind, BaseURL: baseURL}, model)
	require.True(t, ok)
	return gatewayDeploymentFingerprint(id.LitellmModel, id.APIBase, key)
}

// keyedFP is fpFor for a createKeyedProvider provider.
func keyedFP(t *testing.T, providerName, key, model string) string {
	t.Helper()
	return fpFor(t, "openai", "http://"+providerName+".invalid/v1", key, model)
}

func patchProvider(t *testing.T, handler http.Handler, id string, body map[string]any) providerUpdateResponse {
	t.Helper()
	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+id, body, http.StatusOK, &resp)
	return resp
}

func reconcileModels(t *testing.T, handler http.Handler) gatewayModelReconcileReport {
	t.Helper()
	var report gatewayModelReconcileReport
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathModelReconcile, nil, http.StatusOK, &report)
	return report
}

func modelFP(t *testing.T, store interface {
	GetAIModel(context.Context, string) (*domain.AIModel, error)
}, id string) string {
	t.Helper()
	m, err := store.GetAIModel(context.Background(), id)
	require.NoError(t, err)
	return m.GatewayKeyFingerprint
}

func TestProviderKeyRotationRekeysItsGatewayModels(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-rotate")
	other := createKeyedProvider(t, handler, "s430-other")
	a := createTestAIModel(t, handler, provider.ID, "s430-a")
	b := createTestAIModel(t, handler, provider.ID, "s430-b")
	o := createTestAIModel(t, handler, other.ID, "s430-o")
	before := reloader.count()

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-rotated-key"})

	require.NotNil(t, resp.GatewayModels, "a key change reports the gateway sync")
	require.ElementsMatch(t, []string{"s430-a", "s430-b"}, resp.GatewayModels.Updated)
	require.Empty(t, resp.GatewayModels.Failed)
	require.Empty(t, resp.GatewayModels.Missing)
	require.Empty(t, resp.GatewayModels.Error)
	require.Equal(t, before+1, reloader.count(), "one gateway reload for the whole provider")

	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 2, "one /model/update per model of the provider, none for the other provider")
	for _, u := range updates {
		require.Equal(t, "sk-rotated-key", litellmParamsOf(t, u)["api_key"], "the deployment carries the new key")
		require.NotEqual(t, "s430-o", u["model_name"])
	}
	require.Equal(t, keyedFP(t, "s430-rotate", "sk-rotated-key", "s430-a"), modelFP(t, store, a.ID), "fingerprint re-stamped")
	require.Equal(t, keyedFP(t, "s430-rotate", "sk-rotated-key", "s430-b"), modelFP(t, store, b.ID))
	require.Equal(t, keyedFP(t, "s430-other", "sk-fake-provider-key", "s430-o"), modelFP(t, store, o.ID), "the other provider's model is untouched")

	report := reconcileModels(t, handler)
	require.Empty(t, report.Rekeyed, "a reconcile right after finds nothing left to rewrite")

	var audit []*domain.AuditEntry
	all, err := store.ListAudit(context.Background(), "", 500)
	require.NoError(t, err)
	for _, e := range all {
		if e.Action == "gateway.models.provider_sync" && e.ResourceID == provider.ID {
			audit = append(audit, e)
		}
	}
	require.Len(t, audit, 1, "the sync is audited")
}

func TestProviderSameKeyIsNoGatewayChange(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-same")
	createTestAIModel(t, handler, provider.ID, "s430-same-a")
	before := reloader.count()

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-fake-provider-key"})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s430-same-a"}, resp.GatewayModels.Unchanged)
	require.Empty(t, resp.GatewayModels.Updated)
	require.Empty(t, modelUpdatesFor(gw))
	require.Equal(t, before, reloader.count(), "nothing rewritten, no reload")
}

func TestProviderBaseURLChangeRewritesDeployments(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-url")
	createTestAIModel(t, handler, provider.ID, "s430-url-a")
	before := reloader.count()

	resp := patchProvider(t, handler, provider.ID, map[string]any{"base_url": "http://s430-moved.invalid/v1"})

	require.NotNil(t, resp.GatewayModels, "a base URL change reports the gateway sync")
	require.Equal(t, []string{"s430-url-a"}, resp.GatewayModels.Updated, "same key, but the base URL changed")
	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	require.Equal(t, "http://s430-moved.invalid/v1", litellmParamsOf(t, updates[0])["api_base"])
	require.Equal(t, "sk-fake-provider-key", litellmParamsOf(t, updates[0])["api_key"])
	require.Equal(t, before+1, reloader.count())
	require.Empty(t, reconcileModels(t, handler).Rekeyed)
}

func TestProviderKindChangeRewritesDeployments(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-kind")
	m := createTestAIModel(t, handler, provider.ID, "s430-kind-a")

	resp := patchProvider(t, handler, provider.ID, map[string]any{"kind": "anthropic"})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s430-kind-a"}, resp.GatewayModels.Updated)
	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	params := litellmParamsOf(t, updates[0])
	require.Equal(t, "anthropic/s430-kind-a", params["model"], "the kind's LiteLLM prefix")
	require.Equal(t, "http://s430-kind.invalid", params["api_base"], "anthropic bases drop the /v1")
	require.Equal(t, fpFor(t, "anthropic", "http://s430-kind.invalid/v1", "sk-fake-provider-key", "s430-kind-a"), modelFP(t, store, m.ID))
}

func TestProviderRenameDoesNotTouchTheGateway(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-name")
	createTestAIModel(t, handler, provider.ID, "s430-name-a")
	before := reloader.count()

	resp := patchProvider(t, handler, provider.ID, map[string]any{"name": "s430-renamed"})

	require.Nil(t, resp.GatewayModels, "a rename carries nothing the gateway uses")
	require.Empty(t, modelUpdatesFor(gw))
	require.Equal(t, before, reloader.count())
}

// LiteLLM's /model/update merges litellm_params, so a cleared key must be
// sent as "" or the deployment keeps the old one.
func TestProviderKeyClearReachesTheGateway(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-clear")
	m := createTestAIModel(t, handler, provider.ID, "s430-clear-a")
	dep := liveDeploymentID(gw, "s430-clear-a")
	require.Equal(t, "sk-fake-provider-key", gw.paramsOfDeployment(dep)["api_key"])

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": ""})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s430-clear-a"}, resp.GatewayModels.Updated)
	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	key, sent := litellmParamsOf(t, updates[0])["api_key"]
	require.True(t, sent, "the update names the key explicitly")
	require.Equal(t, "", key)
	require.Equal(t, "", gw.paramsOfDeployment(dep)["api_key"], "the gateway no longer holds the old key")
	require.Equal(t, keyedFP(t, "s430-clear", "", "s430-clear-a"), modelFP(t, store, m.ID))
}

func TestProviderSyncSkipsDeprecatedModels(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-depr")
	createTestAIModel(t, handler, provider.ID, "s430-depr-live")
	old := createTestAIModel(t, handler, provider.ID, "s430-depr-old")
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathAIModels+"/"+old.ID+"/deprecate", map[string]any{}, http.StatusOK, &map[string]any{})

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-rotated-key"})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s430-depr-live"}, resp.GatewayModels.Updated)
	for _, u := range modelUpdatesFor(gw) {
		require.NotEqual(t, "s430-depr-old", u["model_name"], "a deprecated model is not rewritten")
	}
}

// The key is already stored when the gateway refuses: the request still
// succeeds, the failure is reported, and the old fingerprint left on the
// row differs from the new key's, so the next reconcile rewrites it.
func TestProviderKeyRotationGatewayFailureIsRepairedByReconcile(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-fail")
	m := createTestAIModel(t, handler, provider.ID, "s430-fail-a")
	setGateway(gw, func(g *recordingGateway) { g.failModelUpdate = true })
	before := reloader.count()

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-rotated-key"})

	require.NotNil(t, resp.GatewayModels)
	require.Len(t, resp.GatewayModels.Failed, 1)
	require.Equal(t, "s430-fail-a", resp.GatewayModels.Failed[0].Model)
	require.Empty(t, resp.GatewayModels.Updated)
	require.Equal(t, before, reloader.count(), "nothing rewritten, no reload")
	require.Equal(t, keyedFP(t, "s430-fail", "sk-fake-provider-key", "s430-fail-a"), modelFP(t, store, m.ID), "the old fingerprint stays")
	p, err := store.GetAIProvider(context.Background(), provider.ID)
	require.NoError(t, err)
	require.Equal(t, "sk-rotated-key", p.APIKeyRef, "the new key is stored regardless (dev mode stores it literally)")

	setGateway(gw, func(g *recordingGateway) { g.failModelUpdate = false })
	require.Equal(t, []string{"s430-fail-a"}, reconcileModels(t, handler).Rekeyed)
	require.Equal(t, keyedFP(t, "s430-fail", "sk-rotated-key", "s430-fail-a"), modelFP(t, store, m.ID))
}

// A base URL change is part of the fingerprint, so a failed rewrite is
// repaired by reconcile like a key rotation, whatever step failed.
func TestProviderBaseURLChangeFailureIsRepairedByReconcile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fail func(g *recordingGateway, on bool)
	}{
		{"update refused", func(g *recordingGateway, on bool) { g.failModelUpdate = on }},
		{"deployment list unreadable", func(g *recordingGateway, on bool) { g.failModelInfo = on }},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gw := &recordingGateway{}
			handler, store, _ := newGWRegHarness(t, gw)
			name := []string{"s430-urlfail", "s430-infofail"}[i]
			provider := createKeyedProvider(t, handler, name)
			m := createTestAIModel(t, handler, provider.ID, name+"-a")
			setGateway(gw, func(g *recordingGateway) { tc.fail(g, true) })

			resp := patchProvider(t, handler, provider.ID, map[string]any{"base_url": "http://" + name + "-moved.invalid/v1"})
			require.NotNil(t, resp.GatewayModels)
			require.Empty(t, resp.GatewayModels.Updated)
			require.True(t, len(resp.GatewayModels.Failed) == 1 || resp.GatewayModels.Error != "", "the failure is reported")
			require.Equal(t, keyedFP(t, name, "sk-fake-provider-key", name+"-a"), modelFP(t, store, m.ID), "the row still describes the old deployment")

			setGateway(gw, func(g *recordingGateway) { tc.fail(g, false) })
			require.Contains(t, reconcileModels(t, handler).Rekeyed, name+"-a")
			updates := modelUpdatesFor(gw)
			require.NotEmpty(t, updates)
			require.Equal(t, "http://"+name+"-moved.invalid/v1", litellmParamsOf(t, updates[len(updates)-1])["api_base"])
			require.Empty(t, reconcileModels(t, handler).Rekeyed, "converged")
		})
	}
}

func TestProviderSyncWithoutDeploymentListIsAuditedAndReported(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-noinfo")
	createTestAIModel(t, handler, provider.ID, "s430-noinfo-a")
	setGateway(gw, func(g *recordingGateway) { g.failModelInfo = true })

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-rotated-key"})

	require.NotNil(t, resp.GatewayModels)
	require.Contains(t, resp.GatewayModels.Error, "could not list gateway model deployments")
	require.Empty(t, resp.GatewayModels.Failed, "no per-model entry for a sync that could not start")
	all, err := store.ListAudit(context.Background(), "", 500)
	require.NoError(t, err)
	found := false
	for _, e := range all {
		found = found || (e.Action == "gateway.models.provider_sync" && e.ResourceID == provider.ID)
	}
	require.True(t, found, "a sync that failed early is audited too")
}

// Re-pasting the same key still reports a model whose deployment is gone.
func TestProviderSyncReportsMissingDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-missing")
	createTestAIModel(t, handler, provider.ID, "s430-missing-a")
	setGateway(gw, func(g *recordingGateway) { delete(g.modelLive, "s430-missing-a") })

	for _, key := range []string{"sk-fake-provider-key", "sk-rotated-key"} {
		resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": key})
		require.NotNil(t, resp.GatewayModels)
		require.Equal(t, []string{"s430-missing-a"}, resp.GatewayModels.Missing, "no deployment: left to reconcile")
		require.Empty(t, resp.GatewayModels.Unchanged)
	}
	require.Empty(t, modelUpdatesFor(gw))
}

// Two providers can each serve an active model with the same name. A
// rotation of one provider's key must rewrite its own deployment, found
// by its LiteLLM model and base URL, never the other provider's.
func TestProviderSyncPicksItsOwnSameNameDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s430-dup-a")
	b := createKeyedProvider(t, handler, "s430-dup-b")
	createTestAIModel(t, handler, a.ID, "s430-dup")
	depA := liveDeploymentID(gw, "s430-dup")
	paramsA := gw.paramsOfDeployment(depA)
	createTestAIModel(t, handler, b.ID, "s430-dup")
	depB := liveDeploymentID(gw, "s430-dup")
	require.NotEqual(t, depA, depB)
	// The fake keeps one id per name; list A's deployment beside B's.
	setGateway(gw, func(g *recordingGateway) {
		g.modelShadow = append(g.modelShadow, shadowDeployment{Name: "s430-dup", ID: depA, Params: paramsA})
	})

	resp := patchProvider(t, handler, a.ID, map[string]any{"api_key": "sk-rotated-a"})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s430-dup"}, resp.GatewayModels.Updated)
	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	require.Equal(t, depA, updatedDeploymentID(t, updates[0]), "A's own deployment")
	require.Equal(t, "sk-rotated-a", gw.paramsOfDeployment(depA)["api_key"])
	require.Equal(t, "sk-fake-provider-key", gw.paramsOfDeployment(depB)["api_key"], "B's deployment keeps B's key")
	require.Equal(t, "http://s430-dup-b.invalid/v1", gw.paramsOfDeployment(depB)["api_base"])
}

// When same-name deployments cannot be told apart, nothing is rewritten:
// a guess could put this provider's key into another deployment.
func TestProviderSyncLeavesAmbiguousDeploymentsAlone(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-amb")
	m := createTestAIModel(t, handler, provider.ID, "s430-amb-a")
	dep := liveDeploymentID(gw, "s430-amb-a")
	setGateway(gw, func(g *recordingGateway) {
		g.modelShadow = append(g.modelShadow, shadowDeployment{Name: "s430-amb-a", ID: "dep-leftover", Params: g.modelParams[dep]})
	})
	before := reloader.count()

	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-rotated-key"})

	require.NotNil(t, resp.GatewayModels)
	require.Empty(t, resp.GatewayModels.Failed)
	require.Len(t, resp.GatewayModels.Ambiguous, 1)
	require.Contains(t, resp.GatewayModels.Ambiguous[0].Error, "2 deployment(s)")
	require.Empty(t, modelUpdatesFor(gw))
	require.Equal(t, before, reloader.count())
	require.Equal(t, keyedFP(t, "s430-amb", "sk-fake-provider-key", "s430-amb-a"), modelFP(t, store, m.ID))

	report := reconcileModels(t, handler)
	require.Len(t, report.Failed, 1, "reconcile does not guess either")
	require.Empty(t, report.Rekeyed)
	require.Empty(t, report.Registered, "a name with deployments is never registered again")
}

func TestPickGatewayDeployment(t *testing.T) {
	t.Parallel()
	own := gatewayDeploymentIdentity{LitellmModel: "openai/m", APIBase: "http://a.invalid/v1"}
	prev := gatewayDeploymentIdentity{LitellmModel: "openai/m", APIBase: "http://old.invalid/v1"}
	depA := GatewayModelDeployment{ModelName: "m", DeploymentID: "a", LitellmModel: "openai/m", APIBase: "http://a.invalid/v1/"}
	depOld := GatewayModelDeployment{ModelName: "m", DeploymentID: "old", LitellmModel: "openai/m", APIBase: "http://old.invalid/v1"}
	depB := GatewayModelDeployment{ModelName: "m", DeploymentID: "b", LitellmModel: "azure/m", APIBase: "http://b.invalid"}
	bare := GatewayModelDeployment{ModelName: "m", DeploymentID: "bare"}

	_, found, amb := pickGatewayDeployment(nil, false, own)
	require.False(t, found)
	require.Empty(t, amb, "no deployment is missing, not ambiguous")

	d, found, _ := pickGatewayDeployment([]GatewayModelDeployment{depB}, false, own)
	require.True(t, found, "a lone deployment is the model's own")
	require.Equal(t, "b", d.DeploymentID)

	_, found, amb = pickGatewayDeployment([]GatewayModelDeployment{depB}, true, own)
	require.False(t, found, "with a same-name model elsewhere, a lone deployment must match")
	require.NotEmpty(t, amb)

	d, _, amb = pickGatewayDeployment([]GatewayModelDeployment{depA, depB}, true, own)
	require.Empty(t, amb)
	require.Equal(t, "a", d.DeploymentID, "trailing slash ignored")

	d, _, amb = pickGatewayDeployment([]GatewayModelDeployment{depOld, depB}, false, own, prev)
	require.Empty(t, amb)
	require.Equal(t, "old", d.DeploymentID, "the previous base URL picks a deployment not yet moved")

	_, _, amb = pickGatewayDeployment([]GatewayModelDeployment{depA, depOld}, false, own, prev)
	require.NotEmpty(t, amb, "two matches")

	_, _, amb = pickGatewayDeployment([]GatewayModelDeployment{bare, depB}, false, own)
	require.NotEmpty(t, amb, "no litellm_params: never a match")
}

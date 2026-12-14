package httpapi

// S-430: a provider key, base URL or kind change reaches the provider's
// LiteLLM deployments on the update itself, without a manual model
// reconcile.

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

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

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"api_key": "sk-rotated-key"}, http.StatusOK, &resp)

	require.NotNil(t, resp.GatewayModels, "a key change reports the gateway sync")
	require.ElementsMatch(t, []string{"s430-a", "s430-b"}, resp.GatewayModels.Updated)
	require.Empty(t, resp.GatewayModels.Failed)
	require.Empty(t, resp.GatewayModels.Missing)
	require.Equal(t, before+1, reloader.count(), "one gateway reload for the whole provider")

	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 2, "one /model/update per model of the provider, none for the other provider")
	for _, u := range updates {
		require.Equal(t, "sk-rotated-key", litellmParamsOf(t, u)["api_key"], "the deployment carries the new key")
		require.NotEqual(t, "s430-o", u["model_name"])
	}
	wantFP := keyFingerprint("sk-rotated-key")
	for _, id := range []string{a.ID, b.ID} {
		got, err := store.GetAIModel(context.Background(), id)
		require.NoError(t, err)
		require.Equal(t, wantFP, got.GatewayKeyFingerprint, "fingerprint re-stamped, so reconcile sees no drift")
	}
	got, err := store.GetAIModel(context.Background(), o.ID)
	require.NoError(t, err)
	require.Equal(t, keyFingerprint("sk-fake-provider-key"), got.GatewayKeyFingerprint, "the other provider's model is untouched")

	// A reconcile right after finds nothing left to re-key.
	var report gatewayModelReconcileReport
	doJSONAuth(t, handler, authAdmin, http.MethodPost, "/api/v1/admin/gateway/models/reconcile", nil, http.StatusOK, &report)
	require.Empty(t, report.Rekeyed)
}

func TestProviderSameKeyIsNoGatewayChange(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-same")
	createTestAIModel(t, handler, provider.ID, "s430-same-a")
	before := reloader.count()

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"api_key": "sk-fake-provider-key"}, http.StatusOK, &resp)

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

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"base_url": "http://s430-moved.invalid/v1"}, http.StatusOK, &resp)

	require.NotNil(t, resp.GatewayModels, "a base URL change reports the gateway sync")
	require.Equal(t, []string{"s430-url-a"}, resp.GatewayModels.Updated, "same key, but the base URL changed")
	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	require.Equal(t, "http://s430-moved.invalid/v1", litellmParamsOf(t, updates[0])["api_base"])
	require.Equal(t, before+1, reloader.count())
}

func TestProviderRenameDoesNotTouchTheGateway(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-name")
	createTestAIModel(t, handler, provider.ID, "s430-name-a")
	before := reloader.count()

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"name": "s430-renamed"}, http.StatusOK, &resp)

	require.Nil(t, resp.GatewayModels, "a rename carries nothing the gateway uses")
	require.Empty(t, modelUpdatesFor(gw))
	require.Equal(t, before, reloader.count())
}

// The key is already stored when the gateway refuses: the request still
// succeeds, the failure is reported, and the stale fingerprint leaves the
// model for the next reconcile.
func TestProviderKeyRotationGatewayFailureIsReported(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-fail")
	m := createTestAIModel(t, handler, provider.ID, "s430-fail-a")
	gw.mu.Lock()
	gw.failModelUpdate = true
	gw.mu.Unlock()
	before := reloader.count()

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"api_key": "sk-rotated-key"}, http.StatusOK, &resp)

	require.NotNil(t, resp.GatewayModels)
	require.Len(t, resp.GatewayModels.Failed, 1)
	require.Equal(t, "s430-fail-a", resp.GatewayModels.Failed[0].Model)
	require.Empty(t, resp.GatewayModels.Updated)
	require.Equal(t, before, reloader.count(), "nothing rewritten, no reload")
	got, err := store.GetAIModel(context.Background(), m.ID)
	require.NoError(t, err)
	require.Equal(t, keyFingerprint("sk-fake-provider-key"), got.GatewayKeyFingerprint, "stale stamp kept, so reconcile re-keys it")
	p, err := store.GetAIProvider(context.Background(), provider.ID)
	require.NoError(t, err)
	require.Equal(t, "sk-rotated-key", p.APIKeyRef, "the new key is stored regardless (dev mode stores it literally)")
}

func TestProviderKeyRotationReportsMissingDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-missing")
	createTestAIModel(t, handler, provider.ID, "s430-missing-a")
	gw.mu.Lock()
	delete(gw.modelLive, "s430-missing-a")
	gw.mu.Unlock()

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"api_key": "sk-rotated-key"}, http.StatusOK, &resp)

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s430-missing-a"}, resp.GatewayModels.Missing, "no deployment: left to reconcile")
	require.Empty(t, modelUpdatesFor(gw))
}

// A failed base URL rewrite cannot be seen through the key fingerprint,
// so the model is marked stale and the next model reconcile rewrites it.
func TestProviderBaseURLChangeFailureIsRepairedByReconcile(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s430-urlfail")
	m := createTestAIModel(t, handler, provider.ID, "s430-urlfail-a")
	gw.mu.Lock()
	gw.failModelUpdate = true
	gw.mu.Unlock()

	var resp providerUpdateResponse
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathProviders+"/"+provider.ID,
		map[string]any{"base_url": "http://s430-urlfail-moved.invalid/v1"}, http.StatusOK, &resp)
	require.NotNil(t, resp.GatewayModels)
	require.Len(t, resp.GatewayModels.Failed, 1)
	got, err := store.GetAIModel(context.Background(), m.ID)
	require.NoError(t, err)
	require.Equal(t, gatewayFingerprintStale, got.GatewayKeyFingerprint, "marked for reconcile")

	gw.mu.Lock()
	gw.failModelUpdate = false
	gw.mu.Unlock()
	var report gatewayModelReconcileReport
	doJSONAuth(t, handler, authAdmin, http.MethodPost, "/api/v1/admin/gateway/models/reconcile", nil, http.StatusOK, &report)
	require.Contains(t, report.Rekeyed, "s430-urlfail-a")
	updates := modelUpdatesFor(gw)
	require.NotEmpty(t, updates)
	require.Equal(t, "http://s430-urlfail-moved.invalid/v1", litellmParamsOf(t, updates[len(updates)-1])["api_base"])
	got, err = store.GetAIModel(context.Background(), m.ID)
	require.NoError(t, err)
	require.Equal(t, keyFingerprint("sk-fake-provider-key"), got.GatewayKeyFingerprint, "re-stamped with the real fingerprint")
}

package httpapi

// S-437: each model's gateway deployment is found by its stored id, not
// by name, and leaves with the model.

import (
	"context"
	"net/http"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
	"github.com/stretchr/testify/require"
)

func getModel(t *testing.T, store *storage.MemoryStore, id string) *domain.AIModel {
	t.Helper()
	m, err := store.GetAIModel(context.Background(), id)
	require.NoError(t, err)
	return m
}

// forgetDeploymentID turns a row into one from before S-437.
func forgetDeploymentID(t *testing.T, store *storage.MemoryStore, id string) {
	t.Helper()
	m := getModel(t, store, id)
	require.NoError(t, store.SetAIModelGatewayDeployment(context.Background(), id, "", m.GatewayKeyFingerprint))
}

func deletedDeployments(gw *recordingGateway) []string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return append([]string(nil), gw.modelDeleted...)
}

func addStrayDeployment(gw *recordingGateway, name, id string, params map[string]any) {
	setGateway(gw, func(g *recordingGateway) {
		g.modelShadow = append(g.modelShadow, shadowDeployment{Name: name, ID: id, Params: params})
	})
}

func auditEntriesFor(t *testing.T, store *storage.MemoryStore, action string) []*domain.AuditEntry {
	t.Helper()
	all, err := store.ListAudit(context.Background(), "", 1000)
	require.NoError(t, err)
	var out []*domain.AuditEntry
	for _, e := range all {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func TestCreateAIModelStoresGatewayDeploymentID(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-create")
	m := createTestAIModel(t, handler, provider.ID, "s437-create-a")
	dep := liveDeploymentID(gw, "s437-create-a")
	require.NotEmpty(t, dep)
	require.Equal(t, dep, m.GatewayDeploymentID)
	require.Equal(t, dep, getModel(t, store, m.ID).GatewayDeploymentID)
}

// Two providers serve an active model with the same name: each one's
// key rotation and reconcile touch only its own deployment.
func TestSameNameModelsOnTwoProvidersUseTheirOwnDeployments(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-two-a")
	b := createKeyedProvider(t, handler, "s437-two-b")
	ma := createTestAIModel(t, handler, a.ID, "s437-two")
	mb := createTestAIModel(t, handler, b.ID, "s437-two")
	require.NotEqual(t, ma.GatewayDeploymentID, mb.GatewayDeploymentID)

	resp := patchProvider(t, handler, a.ID, map[string]any{"api_key": "sk-rotated-a"})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s437-two"}, resp.GatewayModels.Updated)
	require.Empty(t, resp.GatewayModels.Ambiguous)
	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	require.Equal(t, ma.GatewayDeploymentID, updatedDeploymentID(t, updates[0]))
	require.Equal(t, "sk-rotated-a", gw.paramsOfDeployment(ma.GatewayDeploymentID)["api_key"])
	require.Equal(t, "sk-fake-provider-key", gw.paramsOfDeployment(mb.GatewayDeploymentID)["api_key"], "B's deployment keeps B's key")
	require.Equal(t, "http://s437-two-b.invalid/v1", gw.paramsOfDeployment(mb.GatewayDeploymentID)["api_base"])

	report := reconcileModels(t, handler)
	require.ElementsMatch(t, []string{"s437-two", "s437-two"}, report.AlreadyPresent)
	require.Empty(t, report.Removed, "both deployments belong to an active model")
	require.Empty(t, report.Failed)
	require.Equal(t, ma.GatewayDeploymentID, getModel(t, store, ma.ID).GatewayDeploymentID)
}

// A row from before S-437 learns its deployment id when exactly one
// unclaimed deployment has its name, and that deployment is rewritten
// with the row's own settings even when the row's fingerprint matches:
// the fingerprint says what the row once wrote to some deployment of its
// name, not what this one carries.
func TestReconcileAdoptsAndRewritesTheDeploymentOfARowWithoutID(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	mine := createKeyedProvider(t, handler, "s437-adopt")
	other := createKeyedProvider(t, handler, "s437-adopt-other")
	inSync := createTestAIModel(t, handler, mine.ID, "s437-adopt-a")
	drifted := createTestAIModel(t, handler, mine.ID, "s437-adopt-b")
	forgetDeploymentID(t, store, inSync.ID)
	forgetDeploymentID(t, store, drifted.ID)
	require.NoError(t, store.SetAIModelGatewayDeployment(context.Background(), drifted.ID, "", "old-format-fp"))
	// inSync's only deployment now carries another provider's settings
	// (as a leftover of that provider would), while its row still
	// carries a matching fingerprint.
	setGateway(gw, func(g *recordingGateway) {
		g.modelParams[inSync.GatewayDeploymentID]["api_base"] = "http://s437-adopt-other.invalid/v1"
	})
	require.NotEmpty(t, other.ID)
	before := reloader.count()

	report := reconcileModels(t, handler)

	require.ElementsMatch(t, []string{"s437-adopt-a", "s437-adopt-b"}, report.Rekeyed)
	require.Empty(t, report.AlreadyPresent)
	require.Empty(t, report.Registered)
	require.Equal(t, inSync.GatewayDeploymentID, getModel(t, store, inSync.ID).GatewayDeploymentID)
	require.Equal(t, drifted.GatewayDeploymentID, getModel(t, store, drifted.ID).GatewayDeploymentID)
	require.Equal(t, "http://s437-adopt.invalid/v1", gw.paramsOfDeployment(inSync.GatewayDeploymentID)["api_base"], "the adopted deployment carries the row's own provider")
	require.Equal(t, before+1, reloader.count())

	again := reconcileModels(t, handler)
	require.ElementsMatch(t, []string{"s437-adopt-a", "s437-adopt-b"}, again.AlreadyPresent, "converged once adopted")
}

// The provider sync rewrites an adopted deployment too, even when the
// row's fingerprint matches its provider's settings.
func TestProviderSyncRewritesAnAdoptedDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-sadopt")
	m := createTestAIModel(t, handler, provider.ID, "s437-sadopt-a")
	forgetDeploymentID(t, store, m.ID)
	setGateway(gw, func(g *recordingGateway) {
		g.modelParams[m.GatewayDeploymentID]["api_base"] = "http://someone-else.invalid/v1"
	})

	// Saving the same key runs the sync without changing the settings.
	resp := patchProvider(t, handler, provider.ID, map[string]any{"api_key": "sk-fake-provider-key"})

	require.NotNil(t, resp.GatewayModels)
	require.Equal(t, []string{"s437-sadopt-a"}, resp.GatewayModels.Updated)
	require.Equal(t, "http://s437-sadopt.invalid/v1", gw.paramsOfDeployment(m.GatewayDeploymentID)["api_base"])
	require.Equal(t, m.GatewayDeploymentID, getModel(t, store, m.ID).GatewayDeploymentID)
}

// Two rows without an id share a name: nothing tells their deployments
// apart, so the provider sync writes nothing to them, and the reconcile
// gives each row a deployment of its own and then removes the old ones.
func TestReconcileGivesRowsWithoutIDSharingANameTheirOwnDeployments(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-amb-a")
	b := createKeyedProvider(t, handler, "s437-amb-b")
	ma := createTestAIModel(t, handler, a.ID, "s437-amb")
	mb := createTestAIModel(t, handler, b.ID, "s437-amb")
	forgetDeploymentID(t, store, ma.ID)
	forgetDeploymentID(t, store, mb.ID)

	resp := patchProvider(t, handler, a.ID, map[string]any{"api_key": "sk-rotated-a"})
	require.NotNil(t, resp.GatewayModels)
	require.Len(t, resp.GatewayModels.Ambiguous, 1)
	require.Contains(t, resp.GatewayModels.Ambiguous[0].Error, "has no recorded gateway deployment either")
	require.Empty(t, modelUpdatesFor(gw))
	before := reloader.count()

	report := reconcileModels(t, handler)

	require.Equal(t, []string{"s437-amb", "s437-amb"}, report.Registered)
	require.Empty(t, report.Failed)
	require.ElementsMatch(t, []gatewayModelExtra{
		{ModelName: "s437-amb", DeploymentID: ma.GatewayDeploymentID},
		{ModelName: "s437-amb", DeploymentID: mb.GatewayDeploymentID},
	}, report.Removed)
	require.Empty(t, modelUpdatesFor(gw), "nothing was written to a deployment it could not tell apart")
	require.Equal(t, before+1, reloader.count())
	idA := getModel(t, store, ma.ID).GatewayDeploymentID
	idB := getModel(t, store, mb.ID).GatewayDeploymentID
	require.NotEmpty(t, idA)
	require.NotEmpty(t, idB)
	require.NotEqual(t, idA, idB)
	require.Equal(t, "sk-rotated-a", gw.paramsOfDeployment(idA)["api_key"])
	require.Equal(t, "http://s437-amb-b.invalid/v1", gw.paramsOfDeployment(idB)["api_base"])

	again := reconcileModels(t, handler)
	require.Equal(t, []string{"s437-amb", "s437-amb"}, again.AlreadyPresent, "converged")
	require.Empty(t, again.Removed)
}

// Two rows without an id share a name that has no deployment at all:
// nothing is ambiguous. A PATCH of one is not refused, and reconcile
// registers the other.
func TestRowsWithoutIDWhoseNameHasNoDeploymentAreNotAmbiguous(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-none-a")
	b := createKeyedProvider(t, handler, "s437-none-b")
	c := createKeyedProvider(t, handler, "s437-none-c")
	ma := createTestAIModel(t, handler, a.ID, "s437-none")
	mb := createTestAIModel(t, handler, b.ID, "s437-none")
	forgetDeploymentID(t, store, ma.ID)
	forgetDeploymentID(t, store, mb.ID)
	setGateway(gw, func(g *recordingGateway) {
		delete(g.modelLive, "s437-none")
		g.modelShadow = nil
	})

	require.Equal(t, http.StatusOK, doAuthRaw(t, handler, authAdmin, http.MethodPatch, pathAIModelItem+ma.ID, map[string]any{"provider_id": c.ID}).Code)
	idA := getModel(t, store, ma.ID).GatewayDeploymentID
	require.NotEmpty(t, idA)

	report := reconcileModels(t, handler)

	require.Equal(t, []string{"s437-none"}, report.Registered)
	require.Equal(t, []string{"s437-none"}, report.AlreadyPresent)
	require.Empty(t, report.Failed)
	idB := getModel(t, store, mb.ID).GatewayDeploymentID
	require.NotEmpty(t, idB)
	require.NotEqual(t, idA, idB)
}

// A deployment a model left behind before S-437 shares the name of an
// active model whose own deployment is known: LiteLLM routes the name to
// both, so reconcile removes the stray one.
func TestReconcileRemovesStaleSameNameDeployments(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-stale")
	m := createTestAIModel(t, handler, provider.ID, "s437-stale-a")
	addStrayDeployment(gw, "s437-stale-a", "dep-left-behind", map[string]any{"model": "openai/s437-stale-a", "api_key": "sk-old"})
	addStrayDeployment(gw, "s437-no-model", "dep-extra", nil)
	before := reloader.count()

	report := reconcileModels(t, handler)

	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-stale-a", DeploymentID: "dep-left-behind"}}, report.Removed)
	require.Equal(t, []string{"dep-left-behind"}, deletedDeployments(gw))
	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-no-model", DeploymentID: "dep-extra"}}, report.Extras, "a name without an active model is reported, never removed")
	require.Equal(t, []string{"s437-stale-a"}, report.AlreadyPresent)
	require.Equal(t, before+1, reloader.count())
	require.Equal(t, m.GatewayDeploymentID, getModel(t, store, m.ID).GatewayDeploymentID)
	require.Empty(t, reconcileModels(t, handler).Removed, "converged")
}

// A row without an id and two deployments of its name: reconcile cannot
// tell which is the model's, so it registers a deployment of its own and
// then removes both. While that registration fails, nothing of the name
// is removed.
func TestReconcileGivesAnUnresolvedRowItsOwnDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-keep")
	m := createTestAIModel(t, handler, provider.ID, "s437-keep-a")
	forgetDeploymentID(t, store, m.ID)
	addStrayDeployment(gw, "s437-keep-a", "dep-left-behind", nil)

	setGateway(gw, func(g *recordingGateway) { g.failModelDeploy = true })
	report := reconcileModels(t, handler)
	require.Len(t, report.Failed, 1)
	require.Empty(t, report.Removed, "unresolved: nothing of the name is removed")
	require.Empty(t, deletedDeployments(gw))
	require.Empty(t, modelUpdatesFor(gw))
	require.Empty(t, getModel(t, store, m.ID).GatewayDeploymentID, "not adopted")

	setGateway(gw, func(g *recordingGateway) { g.failModelDeploy = false })
	report = reconcileModels(t, handler)
	require.Equal(t, []string{"s437-keep-a"}, report.Registered)
	require.ElementsMatch(t, []gatewayModelExtra{
		{ModelName: "s437-keep-a", DeploymentID: m.GatewayDeploymentID},
		{ModelName: "s437-keep-a", DeploymentID: "dep-left-behind"},
	}, report.Removed)
	newID := getModel(t, store, m.ID).GatewayDeploymentID
	require.NotEmpty(t, newID)
	require.Equal(t, newID, liveDeploymentID(gw, "s437-keep-a"))
	require.Empty(t, modelUpdatesFor(gw))
}

// A stored id the gateway no longer lists is missing: reconcile registers
// a new deployment, never adopts a same-name one, and the stray one is
// then stale.
func TestReconcileReplacesAStoredDeploymentThatIsGone(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-gone")
	m := createTestAIModel(t, handler, provider.ID, "s437-gone-a")
	setGateway(gw, func(g *recordingGateway) { delete(g.modelLive, "s437-gone-a") })
	addStrayDeployment(gw, "s437-gone-a", "dep-someone-elses", nil)

	report := reconcileModels(t, handler)

	require.Equal(t, []string{"s437-gone-a"}, report.Registered)
	newID := getModel(t, store, m.ID).GatewayDeploymentID
	require.NotEqual(t, m.GatewayDeploymentID, newID)
	require.NotEqual(t, "dep-someone-elses", newID)
	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-gone-a", DeploymentID: "dep-someone-elses"}}, report.Removed)
}

func TestDeprecateAIModelRemovesItsGatewayDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, reloader := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-depr-a")
	b := createKeyedProvider(t, handler, "s437-depr-b")
	ma := createTestAIModel(t, handler, a.ID, "s437-depr")
	mb := createTestAIModel(t, handler, b.ID, "s437-depr")
	before := reloader.count()

	var report map[string]any
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathAIModels+"/"+ma.ID+"/deprecate", map[string]any{}, http.StatusOK, &report)

	require.Equal(t, "removed", report["gateway_deployment"])
	require.Equal(t, []string{ma.GatewayDeploymentID}, deletedDeployments(gw), "only A's own deployment, never B's same-name one")
	require.Equal(t, before+1, reloader.count())
	got := getModel(t, store, ma.ID)
	require.Equal(t, domain.ResourceDeprecated, got.Status)
	require.Empty(t, got.GatewayDeploymentID)
	require.Equal(t, mb.GatewayDeploymentID, liveDeploymentID(gw, "s437-depr"))
	require.Len(t, auditEntriesFor(t, store, "gateway.models.remove"), 1)

	// Deleting the deprecated model later has nothing left to remove.
	require.Equal(t, http.StatusNoContent, doAuthRaw(t, handler, authAdmin, http.MethodDelete, pathAIModelItem+ma.ID, nil).Code)
	require.Len(t, deletedDeployments(gw), 1)
}

func TestDeleteAIModelRemovesItsGatewayDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-del")
	m := createTestAIModel(t, handler, provider.ID, "s437-del-a")

	require.Equal(t, http.StatusNoContent, doAuthRaw(t, handler, authAdmin, http.MethodDelete, pathAIModelItem+m.ID, nil).Code)

	require.Equal(t, []string{m.GatewayDeploymentID}, deletedDeployments(gw))
	require.NotContains(t, gw.modelNames(), "s437-del-a")
	entries := auditEntriesFor(t, store, "gateway.models.remove")
	require.Len(t, entries, 1)
	require.Contains(t, string(entries[0].Metadata), `"outcome":"removed"`)
}

// A row without an id that cannot be resolved keeps the deployments and
// says so; the deprecation itself stands.
func TestDeprecateKeepsAnAmbiguousDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-depamb")
	m := createTestAIModel(t, handler, provider.ID, "s437-depamb-a")
	forgetDeploymentID(t, store, m.ID)
	addStrayDeployment(gw, "s437-depamb-a", "dep-left-behind", nil)

	var report map[string]any
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathAIModels+"/"+m.ID+"/deprecate", map[string]any{}, http.StatusOK, &report)

	require.Contains(t, report["gateway_deployment"], `kept: the gateway deployments named "s437-depamb-a" cannot be told apart`)
	require.Empty(t, deletedDeployments(gw))
	require.Equal(t, domain.ResourceDeprecated, getModel(t, store, m.ID).Status)
}

// A row without an id that is no longer active is never matched by name
// on delete: the name may belong to another model's deployment now.
func TestDeleteDeprecatedRowWithoutIDNeverRemovesBySameName(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-old-a")
	b := createKeyedProvider(t, handler, "s437-old-b")
	old := createTestAIModel(t, handler, a.ID, "s437-old")
	require.NoError(t, store.DeprecateAIModel(context.Background(), old.ID))
	forgetDeploymentID(t, store, old.ID)
	setGateway(gw, func(g *recordingGateway) { delete(g.modelLive, "s437-old") })
	mb := createTestAIModel(t, handler, b.ID, "s437-old")

	require.Equal(t, http.StatusNoContent, doAuthRaw(t, handler, authAdmin, http.MethodDelete, pathAIModelItem+old.ID, nil).Code)

	require.Empty(t, deletedDeployments(gw))
	require.Equal(t, mb.GatewayDeploymentID, liveDeploymentID(gw, "s437-old"))
}

func TestUpdateAIModelRenameStoresTheNewDeploymentID(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-ren-a")
	b := createKeyedProvider(t, handler, "s437-ren-b")
	m := createTestAIModel(t, handler, a.ID, "s437-ren")
	other := createTestAIModel(t, handler, b.ID, "s437-ren")

	var renamed domain.AIModel
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathAIModelItem+m.ID, map[string]any{"model_name": "s437-ren-new"}, http.StatusOK, &renamed)

	require.Equal(t, []string{m.GatewayDeploymentID}, deletedDeployments(gw), "the model's own old deployment, not the other provider's")
	newID := liveDeploymentID(gw, "s437-ren-new")
	require.Equal(t, newID, renamed.GatewayDeploymentID)
	require.Equal(t, newID, getModel(t, store, m.ID).GatewayDeploymentID)
	require.Equal(t, other.GatewayDeploymentID, liveDeploymentID(gw, "s437-ren"))
}

func TestUpdateAIModelProviderChangeUpdatesItsOwnDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-mv-a")
	b := createKeyedProvider(t, handler, "s437-mv-b")
	c := createKeyedProvider(t, handler, "s437-mv-c")
	m := createTestAIModel(t, handler, a.ID, "s437-mv")
	other := createTestAIModel(t, handler, b.ID, "s437-mv")

	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathAIModelItem+m.ID, map[string]any{"provider_id": c.ID}, http.StatusOK, &map[string]any{})

	updates := modelUpdatesFor(gw)
	require.Len(t, updates, 1)
	require.Equal(t, m.GatewayDeploymentID, updatedDeploymentID(t, updates[0]))
	require.Equal(t, "http://s437-mv-c.invalid/v1", gw.paramsOfDeployment(m.GatewayDeploymentID)["api_base"])
	require.Equal(t, "http://s437-mv-b.invalid/v1", gw.paramsOfDeployment(other.GatewayDeploymentID)["api_base"])
	require.Equal(t, m.GatewayDeploymentID, getModel(t, store, m.ID).GatewayDeploymentID)
}

func TestUpdateAIModelRefusesAnAmbiguousDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-pamb")
	m := createTestAIModel(t, handler, provider.ID, "s437-pamb-a")
	forgetDeploymentID(t, store, m.ID)
	addStrayDeployment(gw, "s437-pamb-a", "dep-left-behind", nil)

	rec := doAuthRaw(t, handler, authAdmin, http.MethodPatch, pathAIModelItem+m.ID, map[string]any{"model_name": "s437-pamb-b"})
	require.Equal(t, http.StatusConflict, rec.Code, "a conflict with gateway state, not a gateway failure")
	require.Contains(t, rec.Body.String(), "gateway_deployment_ambiguous")
	require.Contains(t, rec.Body.String(), "run the model reconcile")

	require.Empty(t, deletedDeployments(gw))
	require.Equal(t, "s437-pamb-a", getModel(t, store, m.ID).ModelName, "the registry keeps the old name")
}

func TestUpdateDeprecatedAIModelDoesNotDeploy(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, _, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-pdep")
	m := createTestAIModel(t, handler, provider.ID, "s437-pdep-a")
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathAIModels+"/"+m.ID+"/deprecate", map[string]any{}, http.StatusOK, &map[string]any{})
	gw.mu.Lock()
	deployed := len(gw.modelDeployed)
	gw.mu.Unlock()

	doJSONAuth(t, handler, authAdmin, http.MethodPatch, pathAIModelItem+m.ID, map[string]any{"model_name": "s437-pdep-b"}, http.StatusOK, &map[string]any{})

	gw.mu.Lock()
	defer gw.mu.Unlock()
	require.Len(t, gw.modelDeployed, deployed, "a deprecated model gets no deployment back")
}

// Deprecating a model whose /model/delete fails keeps its deployment
// and its stored id. That deployment is never adopted by a row without
// an id of the same name, and the next reconcile removes it and clears
// the deprecated row.
func TestFailedDeprecateRemovalIsRepairedByReconcile(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	a := createKeyedProvider(t, handler, "s437-ret-a")
	b := createKeyedProvider(t, handler, "s437-ret-b")
	mb := createTestAIModel(t, handler, b.ID, "s437-ret")
	forgetDeploymentID(t, store, mb.ID)
	setGateway(gw, func(g *recordingGateway) { delete(g.modelLive, "s437-ret") }) // B's own deployment is gone
	ma := createTestAIModel(t, handler, a.ID, "s437-ret")

	setGateway(gw, func(g *recordingGateway) { g.failModelDelete = true })
	var cascade map[string]any
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathAIModels+"/"+ma.ID+"/deprecate", map[string]any{}, http.StatusOK, &cascade)
	require.Contains(t, cascade["gateway_deployment"], "kept: could not remove deployment "+ma.GatewayDeploymentID)
	require.Equal(t, ma.GatewayDeploymentID, getModel(t, store, ma.ID).GatewayDeploymentID, "a failed delete keeps the id")
	setGateway(gw, func(g *recordingGateway) { g.failModelDelete = false })

	report := reconcileModels(t, handler)

	require.Equal(t, []string{"s437-ret"}, report.Registered, "B gets its own deployment, not A's")
	require.Empty(t, report.Rekeyed)
	idB := getModel(t, store, mb.ID).GatewayDeploymentID
	require.NotEqual(t, ma.GatewayDeploymentID, idB)
	require.Equal(t, "http://s437-ret-b.invalid/v1", gw.paramsOfDeployment(idB)["api_base"])
	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-ret", DeploymentID: ma.GatewayDeploymentID}}, report.Removed)
	require.Empty(t, getModel(t, store, ma.ID).GatewayDeploymentID, "the deprecated row is cleared")

	require.Equal(t, http.StatusNoContent, doAuthRaw(t, handler, authAdmin, http.MethodDelete, pathAIModelItem+ma.ID, nil).Code)
	require.Equal(t, []string{ma.GatewayDeploymentID}, deletedDeployments(gw), "deleting A later removes nothing of B's")
	require.Equal(t, idB, liveDeploymentID(gw, "s437-ret"))
}

// A deprecated row whose stored id an active model also stores never
// removes that deployment.
func TestDeleteNeverRemovesADeploymentAnActiveModelStores(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarness(t, gw)
	provider := createKeyedProvider(t, handler, "s437-shared")
	old := createTestAIModel(t, handler, provider.ID, "s437-shared-a")
	active := createTestAIModel(t, handler, provider.ID, "s437-shared-b")
	require.NoError(t, store.DeprecateAIModel(context.Background(), old.ID))
	require.NoError(t, store.SetAIModelGatewayDeployment(context.Background(), old.ID, active.GatewayDeploymentID, "fp"))

	require.Equal(t, http.StatusNoContent, doAuthRaw(t, handler, authAdmin, http.MethodDelete, pathAIModelItem+old.ID, nil).Code)

	require.Empty(t, deletedDeployments(gw))
	require.Equal(t, active.GatewayDeploymentID, liveDeploymentID(gw, "s437-shared-b"))
}

// The memory embedder's deployment has no ai_models row. A model with
// the embedder's name never adopts it, and reconcile never removes it
// as stale.
func TestReconcileNeverTouchesTheEmbedderDeployment(t *testing.T) {
	t.Parallel()
	gw := &recordingGateway{}
	handler, store, _ := newGWRegHarnessWith(t, gw, func(c *config.Config) { c.MemoryEmbeddingModel = "s437-embed" })
	provider := createKeyedProvider(t, handler, "s437-embed-p")
	addStrayDeployment(gw, "s437-embed", "dep-embedder", map[string]any{"model": "openai/s437-embed"})

	report := reconcileModels(t, handler)
	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-embed", DeploymentID: "dep-embedder"}}, report.Extras)

	m := createTestAIModel(t, handler, provider.ID, "s437-embed")
	report = reconcileModels(t, handler)
	require.Empty(t, report.Removed, "the embedder's deployment is never stale")
	require.Equal(t, []string{"s437-embed"}, report.AlreadyPresent)
	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-embed", DeploymentID: "dep-embedder"}}, report.Extras,
		"unclaimed deployments of the embedder's name are reported even with an active model of that name")

	forgetDeploymentID(t, store, m.ID)
	setGateway(gw, func(g *recordingGateway) { delete(g.modelLive, "s437-embed") })
	report = reconcileModels(t, handler)
	require.Equal(t, []string{"s437-embed"}, report.Registered, "never adopts the embedder's deployment")
	require.Empty(t, report.Removed)
	require.Equal(t, []gatewayModelExtra{{ModelName: "s437-embed", DeploymentID: "dep-embedder"}}, report.Extras)
	require.Empty(t, deletedDeployments(gw))
	require.Empty(t, modelUpdatesFor(gw))
}

func TestGatewayDeploymentIndex(t *testing.T) {
	t.Parallel()
	deps := []GatewayModelDeployment{
		{ModelName: "x", DeploymentID: "x1"},
		{ModelName: "x", DeploymentID: "x2"},
		{ModelName: "y", DeploymentID: "y1"},
		{ModelName: "z", DeploymentID: "z1"},
		{ModelName: "w", DeploymentID: "w1"},
	}
	active := func(name, id string) *domain.AIModel {
		return &domain.AIModel{ModelName: name, GatewayDeploymentID: id, Status: domain.ResourceActive}
	}
	withID := active("x", "x2")
	legacyY := active("y", "")
	retiredW := &domain.AIModel{ID: "mw", ModelName: "w", GatewayDeploymentID: "w1", Status: domain.ResourceDeprecated}
	ix := newGatewayDeploymentIndex(deps, []*domain.AIModel{withID, legacyY, retiredW}, "")

	d, match, _ := ix.resolve(withID)
	require.Equal(t, deploymentByID, match)
	require.Equal(t, "x2", d.DeploymentID)

	d, match, _ = ix.resolve(legacyY)
	require.Equal(t, deploymentAdoptable, match)
	require.Equal(t, "y1", d.DeploymentID)

	_, match, _ = ix.resolve(active("x", "gone"))
	require.Equal(t, deploymentMissing, match, "a stored id that is gone is missing, not a same-name guess")

	require.Equal(t, []GatewayModelDeployment{{ModelName: "x", DeploymentID: "x1"}}, ix.stale(), "x2 is claimed; y is unresolved until claimed")
	require.Equal(t, []GatewayModelDeployment{{ModelName: "z", DeploymentID: "z1"}}, ix.extras(), "w1 is retired, not an extra")
	require.Equal(t, []retiredDeployment{{GatewayModelDeployment: GatewayModelDeployment{ModelName: "w", DeploymentID: "w1"}, modelID: "mw"}}, ix.retiredDeployments())

	_, match, _ = ix.resolve(active("w", ""))
	require.Equal(t, deploymentMissing, match, "a retired deployment is never adopted")

	ix.claim(legacyY, "y1")
	require.Equal(t, []GatewayModelDeployment{{ModelName: "x", DeploymentID: "x1"}}, ix.stale())

	two := newGatewayDeploymentIndex(deps, []*domain.AIModel{active("y", ""), active("y", "")}, "")
	_, match, reason := two.resolve(active("y", ""))
	require.Equal(t, deploymentAmbiguous, match)
	require.NotEmpty(t, reason)

	none := newGatewayDeploymentIndex(deps, []*domain.AIModel{active("v", ""), active("v", "")}, "")
	_, match, _ = none.resolve(active("v", ""))
	require.Equal(t, deploymentMissing, match, "no deployment of the name: nothing to tell apart")

	legacyX := newGatewayDeploymentIndex(deps, []*domain.AIModel{active("x", "")}, "")
	_, match, _ = legacyX.resolve(active("x", ""))
	require.Equal(t, deploymentAmbiguous, match, "two unclaimed deployments")
	require.Empty(t, legacyX.stale(), "an unresolved name is never cleaned")

	kept := newGatewayDeploymentIndex(deps, []*domain.AIModel{active("z", ""), active("x", "x1"), active("x", "x2")}, "z")
	_, match, _ = kept.resolve(active("z", ""))
	require.Equal(t, deploymentAmbiguous, match, "the embedder's name is never adopted")
	kept.claim(active("z", ""), "z-new")
	require.Empty(t, kept.stale(), "the embedder's deployment is never stale")
	require.Contains(t, kept.extras(), GatewayModelDeployment{ModelName: "z", DeploymentID: "z1"}, "reported under the embedder's name")
	require.True(t, kept.claimedByActive("x1"))
	require.False(t, kept.claimedByActive("w1"))
}

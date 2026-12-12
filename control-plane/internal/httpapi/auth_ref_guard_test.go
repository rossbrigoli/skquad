package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
	"github.com/stretchr/testify/require"
)

// S-381: the CP resolves only a resource's own managed credential.

func s381Setup(t *testing.T) (*storage.MemoryStore, *fakeResourceSecretStore, http.Handler) {
	t.Helper()
	store := storage.NewMemoryStore()
	secrets := newFakeResourceSecretStore()
	return store, secrets, newServer(testConfig(), store, serverDeps{resourceSecrets: secrets})
}

func s381Rest(t *testing.T, handler http.Handler, name string, auth map[string]any) domain.RegistryResource {
	t.Helper()
	body := map[string]any{
		"name":            name,
		"endpoint_config": map[string]any{"base_url": "https://api.example.com/v2", "auth_kind": "bearer"},
	}
	if auth != nil {
		body["auth"] = auth
	}
	var res domain.RegistryResource
	doJSON(t, handler, http.MethodPost, registryBase+"rest", body, http.StatusCreated, &res)
	return res
}

func TestS381CreateRejectsClientAuthRef(t *testing.T) {
	_, _, handler := s381Setup(t)
	for _, typ := range []string{"rest", "mcp", "git", "ssh"} {
		rec := doRawJSON(t, handler, http.MethodPost, registryBase+typ,
			`{"name":"x-`+typ+`","auth_ref":"k8s://skquad-system/skquad-browser-k","endpoint_config":{}}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, typ)
		require.Contains(t, rec.Body.String(), "auth_ref_not_allowed", typ)
	}
}

func TestS381UpdateAllowsEchoAndClearButNotRepoint(t *testing.T) {
	store, secrets, handler := s381Setup(t)
	res := s381Rest(t, handler, "echo-api", map[string]any{"token": byoFakeToken})
	row, err := store.GetResource(context.Background(), domain.ResRest, res.ID)
	require.NoError(t, err)
	managed := secrets.RefFor(custodySecretName(row))
	require.Equal(t, managed, row.AuthRef)

	path := registryBase + "rest/" + res.ID
	rec := doRawJSON(t, handler, http.MethodPatch, path, `{"auth_ref":"k8s://skquad-system/skquad-browser-k"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "auth_ref_not_allowed")

	rec = doRawJSON(t, handler, http.MethodPatch, path, `{"auth_ref":"`+managed+`","description":"same ref"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = doRawJSON(t, handler, http.MethodPatch, path, `{"auth_ref":""}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// An existing row pointing at some other Secret (pre-S-381) is refused at
// resolve time and the other Secret is never read.
func TestS381ResolveRefusesForeignSecret(t *testing.T) {
	store, secrets, handler := s381Setup(t)
	res := s381Rest(t, handler, "legacy-api", nil)
	require.NoError(t, secrets.EnsureResourceSecret(context.Background(), "skquad-browser-k", map[string]string{"token": "K-MUST-NOT-LEAK"}))
	require.NoError(t, secrets.EnsureResourceSecret(context.Background(), "skquad-rest-other", map[string]string{"token": "OTHER-MUST-NOT-LEAK"}))
	agent := seedGrantedAgent(t, store, "legacy-agent", res)

	for _, ref := range []string{
		"k8s://skquad-system/skquad-browser-k",
		"skquad-browser-k",
		"k8s://other-ns/" + kubeRestName(res.ID),
		"k8s://skquad-system/skquad-rest-other",
	} {
		row, err := store.GetResource(context.Background(), domain.ResRest, res.ID)
		require.NoError(t, err)
		row.AuthRef = ref
		_, err = store.UpdateResource(context.Background(), row)
		require.NoError(t, err)
		rec := doRawNoAuth(t, handler, http.MethodGet, credPathFor(res.ID, agent.ID), "")
		require.Equal(t, http.StatusNotFound, rec.Code, ref)
		require.NotContains(t, rec.Body.String(), "MUST-NOT-LEAK", ref)
	}
	require.Equal(t, 1, warnUnmanagedAuthRefs(context.Background(), store, secrets))
}

// The managed path still works end to end.
func TestS381ManagedCredentialStillServed(t *testing.T) {
	store, _, handler := s381Setup(t)
	res := s381Rest(t, handler, "managed-api", map[string]any{"token": byoFakeToken})
	agent := seedGrantedAgent(t, store, "managed-agent", res)
	rec := doRawNoAuth(t, handler, http.MethodGet, credPathFor(res.ID, agent.ID), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), byoFakeToken)
	require.Equal(t, 0, warnUnmanagedAuthRefs(context.Background(), store, newFakeResourceSecretStore()))
}

func kubeRestName(id string) string {
	return custodySecretName(&domain.RegistryResource{Type: domain.ResRest, ID: id})
}

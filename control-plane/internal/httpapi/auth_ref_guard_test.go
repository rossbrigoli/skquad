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
	return store, secrets, newTestServer(testConfig(), store, serverDeps{resourceSecrets: secrets})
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

// Review fix: a delete (or auth_kind=none) on a row whose auth_ref points
// at a foreign Secret unlinks it and never deletes that Secret.
func TestS381ClearNeverDeletesForeignSecret(t *testing.T) {
	store, secrets, handler := s381Setup(t)
	ctx := context.Background()
	for _, path := range []string{"delete", "auth_kind_none"} {
		res := s381Rest(t, handler, "foreign-"+path, nil)
		require.NoError(t, secrets.EnsureResourceSecret(ctx, "skquad-browser-k", map[string]string{"token": "K"}))
		row, err := store.GetResource(ctx, domain.ResRest, res.ID)
		require.NoError(t, err)
		row.AuthRef = "k8s://other/skquad-browser-k"
		_, err = store.UpdateResource(ctx, row)
		require.NoError(t, err)

		if path == "delete" {
			rec := doRawJSON(t, handler, http.MethodDelete, registryBase+"rest/"+res.ID, "")
			require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		} else {
			rec := doRawJSON(t, handler, http.MethodPatch, registryBase+"rest/"+res.ID,
				`{"endpoint_config":{"base_url":"https://api.example.com/v2","auth_kind":"none"},"auth":{}}`)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			row, err = store.GetResource(ctx, domain.ResRest, res.ID)
			require.NoError(t, err)
			require.Empty(t, row.AuthRef)
		}
		_, err = secrets.GetResourceSecret(ctx, "skquad-browser-k")
		require.NoError(t, err, path)
	}
}

// Review fix: the managed Secret is still deleted on the managed path.
func TestS381ClearDeletesOwnManagedSecret(t *testing.T) {
	_, secrets, handler := s381Setup(t)
	res := s381Rest(t, handler, "own-api", map[string]any{"token": byoFakeToken})
	rec := doRawJSON(t, handler, http.MethodDelete, registryBase+"rest/"+res.ID, "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	_, err := secrets.GetResourceSecret(context.Background(), kubeRestName(res.ID))
	require.Error(t, err)
}

// Review fix: an echo padded with whitespace, or a whitespace-only clear,
// stores the managed ref or "" — never the raw client string.
func TestS381UpdateNormalizesAuthRef(t *testing.T) {
	store, secrets, handler := s381Setup(t)
	res := s381Rest(t, handler, "pad-api", map[string]any{"token": byoFakeToken})
	managed := secrets.RefFor(kubeRestName(res.ID))
	path := registryBase + "rest/" + res.ID

	rec := doRawJSON(t, handler, http.MethodPatch, path, `{"auth_ref":"  `+managed+` "}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	row, err := store.GetResource(context.Background(), domain.ResRest, res.ID)
	require.NoError(t, err)
	require.Equal(t, managed, row.AuthRef)

	rec = doRawJSON(t, handler, http.MethodPatch, path, `{"auth_ref":"   "}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	row, err = store.GetResource(context.Background(), domain.ResRest, res.ID)
	require.NoError(t, err)
	require.Equal(t, "", row.AuthRef)
}

// Review fix: mcpStoredTokenFor (drift scanner, URL-change re-enumeration)
// reads only the resource's own managed Secret.
func TestS381MCPStoredTokenOnlyOwnManagedSecret(t *testing.T) {
	ctx := context.Background()
	secrets := newFakeResourceSecretStore()
	res := &domain.RegistryResource{Type: domain.ResMCP, ID: "11111111-1111-4111-8111-111111111111"}
	own := custodySecretName(res)
	other := custodySecretName(&domain.RegistryResource{Type: domain.ResMCP, ID: "22222222-2222-4222-8222-222222222222"})
	require.NoError(t, secrets.EnsureResourceSecret(ctx, own, map[string]string{"token": "own-token"}))
	require.NoError(t, secrets.EnsureResourceSecret(ctx, other, map[string]string{"token": "OTHER-MUST-NOT-LEAK"}))
	require.NoError(t, secrets.EnsureResourceSecret(ctx, "skquad-browser-k", map[string]string{"token": "K-MUST-NOT-LEAK"}))

	for _, ref := range []string{
		"k8s://skquad-system/skquad-browser-k",
		secrets.RefFor(other),
		secrets.RefFor(kubeRestName(res.ID)), // right id, wrong type prefix
		"k8s://other-ns/" + own,
	} {
		res.AuthRef = ref
		tok, err := mcpStoredTokenFor(ctx, secrets, res)
		require.Error(t, err, ref)
		require.Empty(t, tok, ref)
	}
	res.AuthRef = secrets.RefFor(own)
	tok, err := mcpStoredTokenFor(ctx, secrets, res)
	require.NoError(t, err)
	require.Equal(t, "own-token", tok)
}

const s381SSHKey = "-----BEGIN OPENSSH PRIVATE KEY-----\nfake\n-----END OPENSSH PRIVATE KEY-----\n" // #nosec G101 -- test fixture

func s381SSHBody(name, mode string, auth map[string]any) map[string]any {
	body := map[string]any{
		"name": name,
		"endpoint_config": map[string]any{
			"ssh_user":    "deploy",
			"known_hosts": "web1.example.com ssh-ed25519 AAAAkey",
			"auth_mode":   mode,
		},
		"policy_ceiling": map[string]any{"hosts_allow": []string{"web1.example.com"}},
	}
	if auth != nil {
		body["auth"] = auth
	}
	return body
}

// Review fix: ssh static_key resources get a resource-level key through
// `auth`, stored as the managed Secret and served to the gateway.
func TestS381SSHStaticKeyCustody(t *testing.T) {
	store, secrets, handler := s381Setup(t)
	ctx := context.Background()
	var res domain.RegistryResource
	doJSON(t, handler, http.MethodPost, registryBase+"ssh",
		s381SSHBody("ssh-static", "static_key", map[string]any{"private_key_pem": s381SSHKey}), http.StatusCreated, &res)
	row, err := store.GetResource(ctx, domain.ResSSH, res.ID)
	require.NoError(t, err)
	require.Equal(t, secrets.RefFor(custodySecretName(row)), row.AuthRef)

	agent := seedGrantedAgent(t, store, "ssh-agent", res)
	rec := doRawNoAuth(t, handler, http.MethodGet, credPathFor(res.ID, agent.ID), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "ssh_key")
	require.Contains(t, rec.Body.String(), "fake")

	// Rotate.
	rec = doRawJSON(t, handler, http.MethodPatch, registryBase+"ssh/"+res.ID,
		`{"auth":{"private_key_pem":"-----BEGIN OPENSSH PRIVATE KEY-----\nrotated\n-----END OPENSSH PRIVATE KEY-----\n"}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	fields, err := secrets.GetResourceSecret(ctx, custodySecretName(row))
	require.NoError(t, err)
	require.Contains(t, fields["private_key_pem"], "rotated")

	// Switching to CA mode drops the managed key.
	rec = doRawJSON(t, handler, http.MethodPatch, registryBase+"ssh/"+res.ID,
		`{"endpoint_config":{"ssh_user":"deploy","known_hosts":"web1.example.com ssh-ed25519 AAAAkey","auth_mode":"ca"}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	row, err = store.GetResource(ctx, domain.ResSSH, res.ID)
	require.NoError(t, err)
	require.Empty(t, row.AuthRef)
	_, err = secrets.GetResourceSecret(ctx, custodySecretName(row))
	require.Error(t, err)
}

func TestS381SSHAuthValidation(t *testing.T) {
	_, _, handler := s381Setup(t)
	// CA mode carries no secret.
	rec := doJSONRaw(t, handler, http.MethodPost, registryBase+"ssh",
		s381SSHBody("ssh-ca", "ca", map[string]any{"private_key_pem": s381SSHKey}))
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	// Unknown field for ssh_key.
	rec = doJSONRaw(t, handler, http.MethodPost, registryBase+"ssh",
		s381SSHBody("ssh-bad", "static_key", map[string]any{"token": "x"}))
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	// static_key with no resource key is allowed (per-agent keys).
	rec = doJSONRaw(t, handler, http.MethodPost, registryBase+"ssh", s381SSHBody("ssh-nokey", "static_key", nil))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
}

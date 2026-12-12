package httpapi

// S-381: the CP only resolves a resource's OWN managed credential Secret.
//
// For rest, git, mcp and ssh resources the CP reads the Secret behind
// auth_ref and serves its fields to the tool gateway
// (GET /internal/v1/credentials), which sends them to the resource's
// upstream. Before S-381 a platform admin could point auth_ref at any
// Secret in the release namespace, and that Secret's contents could then
// leave the cluster: provider keys, the gateway internal token, the
// per-agent browser key K (docs/browser-per-agent.md §4).
//
// The rule: the CP resolves auth_ref only when it is exactly the managed
// ref the CP itself writes for that resource (custodySecretName: the
// resource's type prefix plus its own id, in the CP's namespace).
//
//   - Resolve time: any other ref is refused (audit outcome
//     auth_ref_unmanaged) and never read.
//   - Create: a client-supplied auth_ref is rejected for these types; the
//     credential goes in `auth`, and the CP writes the ref.
//   - Update: auth_ref may be cleared or sent back unchanged, never
//     pointed somewhere new.
//   - Startup: existing rows with an unmanaged ref are logged (ids only).
//
// project_workspace resources are out of scope: the CP never reads their
// Secret, and the operator mounts it from the squad namespace.

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// cpResolvesAuthRef: types whose auth_ref Secret the CP reads and serves.
func cpResolvesAuthRef(t domain.ResourceType) bool {
	switch t {
	case domain.ResRest, domain.ResGit, domain.ResMCP, domain.ResSSH:
		return true
	}
	return false
}

// managedSecretNameFor returns the Secret name the CP may read for the
// resource's auth_ref, and false when auth_ref is not the resource's own
// managed ref.
func managedSecretNameFor(secrets ResourceSecretStore, resource *domain.RegistryResource) (string, bool) {
	if secrets == nil || resource == nil || resource.AuthRef == "" || !cpResolvesAuthRef(resource.Type) {
		return "", false
	}
	name := custodySecretName(resource)
	if name == "" || resource.AuthRef != secrets.RefFor(name) {
		return "", false
	}
	return name, true
}

const authRefManagedMsg = "auth_ref is managed by the platform for this resource type: supply the credential in `auth`"

// rejectClientAuthRefOnCreate refuses a client-supplied auth_ref for the
// CP-resolved types.
func rejectClientAuthRefOnCreate(w http.ResponseWriter, typ domain.ResourceType, authRef string) bool {
	if cpResolvesAuthRef(typ) && strings.TrimSpace(authRef) != "" {
		writeError(w, http.StatusBadRequest, "auth_ref_not_allowed", authRefManagedMsg)
		return true
	}
	return false
}

// rejectClientAuthRefOnUpdate allows clearing auth_ref or sending back the
// stored value, and refuses any new value for the CP-resolved types.
func rejectClientAuthRefOnUpdate(w http.ResponseWriter, resource *domain.RegistryResource, authRef *string) bool {
	if authRef == nil || !cpResolvesAuthRef(resource.Type) {
		return false
	}
	v := strings.TrimSpace(*authRef)
	if v == "" || v == resource.AuthRef {
		return false
	}
	writeError(w, http.StatusBadRequest, "auth_ref_not_allowed", authRefManagedMsg)
	return true
}

// updatedAuthRef is the auth_ref an update stores once
// rejectClientAuthRefOnUpdate has passed. For the CP-resolved types the
// client can only clear the ref or echo it, so the stored value is
// either "" or the existing ref: never the raw client string, whose
// stray whitespace would break managedSecretNameFor's exact match.
func updatedAuthRef(resource *domain.RegistryResource, requested string) string {
	if !cpResolvesAuthRef(resource.Type) {
		return requested
	}
	if strings.TrimSpace(requested) == "" {
		return ""
	}
	return resource.AuthRef
}

// WarnUnmanagedAuthRefs logs, once at startup, every CP-resolved resource
// whose auth_ref the CP will now refuse: ids and types only. Called from
// main in the background; returns how many it found.
func WarnUnmanagedAuthRefs(ctx context.Context, store Store, cfg *config.Config) int {
	secrets := resolveResourceSecrets(cfg, nil)
	if store == nil || secrets == nil {
		return 0
	}
	return warnUnmanagedAuthRefs(ctx, store, secrets)
}

func warnUnmanagedAuthRefs(ctx context.Context, store Store, secrets ResourceSecretStore) int {
	found := 0
	for _, t := range []domain.ResourceType{domain.ResRest, domain.ResGit, domain.ResMCP, domain.ResSSH} {
		resources, err := store.ListResources(ctx, t)
		if err != nil {
			slog.Warn("S-381 auth_ref check: list resources failed", "type", string(t), "error", err)
			continue
		}
		for _, res := range resources {
			if res.AuthRef == "" {
				continue
			}
			if _, ok := managedSecretNameFor(secrets, res); ok {
				continue
			}
			found++
			slog.Warn("S-381: resource auth_ref is not its managed credential; the CP will not resolve it. Re-enter the credential to fix.",
				"resource_id", res.ID, "type", string(t), "status", string(res.Status))
		}
	}
	return found
}

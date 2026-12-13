package httpapi

// S-381 / TG-10: resource-level custody for ssh static_key resources.
//
// An ssh resource with endpoint_config.auth_mode=static_key carries a
// private key. Before S-381 the only way to give one a resource-level key
// was to hand-set auth_ref to some Secret; S-381 removed that path, so the
// key now goes in the write-only `auth` payload ({private_key_pem}, kind
// ssh_key) and the CP stores it with setResourceSecret, exactly as for
// rest, git and mcp. CA-mode resources carry no secret: the
// terminal-service mints short-lived certificates.

import (
	"encoding/json"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
)

// authPayloadTypesMsg is the 400 message for an `auth` payload on a type
// with no resource-level custody.
const authPayloadTypesMsg = "auth payload is only valid for rest, git, mcp and ssh resources"

const sshStaticKeyMode = "static_key"

// sshAuthModeFromConfig returns endpoint_config.auth_mode, defaulting to
// "ca" as the ssh shape validator does.
func sshAuthModeFromConfig(endpointConfig json.RawMessage) string {
	var c struct {
		AuthMode string `json:"auth_mode"`
	}
	if len(endpointConfig) == 0 || json.Unmarshal(endpointConfig, &c) != nil || c.AuthMode == "" {
		return "ca"
	}
	return c.AuthMode
}

// parseSSHAuth validates an ssh `auth` payload for the given auth_mode.
// CA mode accepts no payload. static_key accepts {private_key_pem}; an
// empty payload is allowed (the key may come from per-agent credentials).
func parseSSHAuth(mode string, raw json.RawMessage) (map[string]string, egresspolicy.Violations) {
	if mode != sshStaticKeyMode {
		if !isEmptyJSONObject(raw) {
			return nil, egresspolicy.Violations{{Field: "auth", Code: "invalid_value", Message: "auth payload is only allowed with endpoint_config.auth_mode=static_key"}}
		}
		return nil, nil
	}
	return parseRestAuth(sshKeyAuthKind, raw)
}

// resolveSSHBYOAuthForCreate validates the optional static key on an ssh
// create. The Secret is written after the row exists (attachCreatedResourceSecret).
func (s *Server) resolveSSHBYOAuthForCreate(w http.ResponseWriter, req *createRegistryResourceReq) (map[string]string, bool) {
	fields, v := parseSSHAuth(sshAuthModeFromConfig(req.EndpointConfig), req.Auth)
	if len(v) > 0 {
		writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
		return nil, false
	}
	if len(fields) > 0 && s.resourceSecrets == nil {
		writeError(w, http.StatusServiceUnavailable, secretStoreUnavailableCode, byoRequiresKubeSecretStorageMsg)
		return nil, false
	}
	return fields, true
}

// rotateSSHCredential applies an ssh update's credential change. A
// static_key payload replaces the managed Secret (empty = keep). Moving
// to CA mode drops the resource's managed key, since CA mode never uses
// it. Returns false when the request was answered.
func (s *Server) rotateSSHCredential(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, newConfig json.RawMessage, authRaw *json.RawMessage) bool {
	var raw json.RawMessage
	if authRaw != nil {
		raw = *authRaw
	}
	mode := sshAuthModeFromConfig(newConfig)
	fields, v := parseSSHAuth(mode, raw)
	if len(v) > 0 {
		writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
		return false
	}
	if mode != sshStaticKeyMode {
		s.clearResourceSecret(r.Context(), resource)
		return true
	}
	if len(fields) == 0 {
		return true
	}
	if s.resourceSecrets == nil {
		writeError(w, http.StatusServiceUnavailable, secretStoreUnavailableCode, byoRequiresKubeSecretStorageMsg)
		return false
	}
	if err := s.setResourceSecret(r.Context(), resource, fields); err != nil {
		writeError(w, http.StatusBadGateway, "resource_secret_store_failed", resourceSecretStoreMsg)
		return false
	}
	return true
}

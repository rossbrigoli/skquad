package storage

import (
	"bytes"
	"encoding/json"
	"reflect"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// agentCRFieldsChanged reports whether a resource update changed a field
// that grant-derived Agent CR fields read (S-375): status, auth_ref and
// manifest (workspaceSecrets) and endpoint_config (the per-agent browser).
// Other edits, such as the MCP drift scan's tool snapshot, do not re-sync
// the grantees.
func agentCRFieldsChanged(before, after *domain.RegistryResource) bool {
	if before.Status != after.Status || before.AuthRef != after.AuthRef {
		return true
	}
	return !sameJSON(before.Manifest, after.Manifest) || !sameJSON(before.EndpointConfig, after.EndpointConfig)
}

// sameJSON compares two JSON documents by value; an empty document equals
// {}. Unparsable input compares by bytes.
func sameJSON(a, b json.RawMessage) bool {
	norm := func(raw json.RawMessage) (any, bool) {
		if len(bytes.TrimSpace(raw)) == 0 {
			return map[string]any{}, true
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, false
		}
		return v, true
	}
	va, okA := norm(a)
	vb, okB := norm(b)
	if !okA || !okB {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(va, vb)
}

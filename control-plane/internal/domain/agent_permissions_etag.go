package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// AgentPermissionsETag (S-385) is the version of an agent's grant set as
// GET /agents/{id}/permissions returns it: a hash over each grant's
// canonical resource type, resource id and compacted constraints (empty
// constraints count as {}), in sorted order. Row ids, timestamps and
// granted_by are left out, so a write that leaves the set as it was keeps
// the version. PUT /permissions compares If-Match against it.
func AgentPermissionsETag(perms []*AgentPermission) string {
	lines := make([]string, 0, len(perms))
	for _, p := range perms {
		if p == nil {
			continue
		}
		lines = append(lines, string(CanonicalResourceType(p.ResourceType))+"\x00"+p.ResourceID+"\x00"+compactConstraints(p.Constraints))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

func compactConstraints(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "{}"
	}
	// Re-marshal through a generic value so key order and spacing do not
	// matter (Postgres jsonb and the memory store format differently).
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	if m, ok := v.(map[string]any); ok && len(m) == 0 {
		return "{}"
	}
	out, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

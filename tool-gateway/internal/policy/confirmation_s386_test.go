// S-386: the TG-8 confirmation gate fires for per_tool rules whose tool
// name contains a denylisted substring (rotate_token, get_credentials,
// ...), given the exact bytes the control plane emits in
// /internal/v1/policy. testdata/s386_cp_policy_grant.json is written
// and checked by the control plane's
// TestPolicySnapshotMatchesGatewayContractFixture
// (control-plane/internal/httpapi/egress_strip_test.go), so a CP strip
// that drops these rules again fails one side or the other.
package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func loadS386Grant(t *testing.T) *Grant {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "s386_cp_policy_grant.json"))
	require.NoError(t, err)
	var g Grant
	require.NoError(t, json.Unmarshal(b, &g))
	require.Equal(t, "mcp", g.ResourceType)
	return &g
}

func TestConfirmationGateFiresForSecretLookingToolNamesFromCP(t *testing.T) {
	g := loadS386Grant(t)
	for _, tool := range []string{"rotate_token", "get_credentials", "refresh_api_key", "db_secret_fetch", "Authorization_check"} {
		required, malformed := ConfirmationRequirement(g, tool)
		require.True(t, required, tool)
		require.Empty(t, malformed, tool)
	}
	required, malformed := ConfirmationRequirement(g, "list_items")
	require.False(t, required)
	require.Empty(t, malformed)
}

// A scalar under a secret-looking per_tool name reaches the gateway as
// the CP's "[redacted]" marker. The gate must treat it as malformed and
// gate (fail closed), never as "no rule".
func TestConfirmationGateFailsClosedOnRedactedPerToolEntry(t *testing.T) {
	g := &Grant{Ceiling: json.RawMessage(`{"per_tool":{"api_key":"[redacted]"}}`)}
	required, malformed := ConfirmationRequirement(g, "api_key")
	require.True(t, required)
	require.NotEmpty(t, malformed)
}

// A secret-looking per_tool name outside the MCP tool-name grammar makes
// the CP redact the whole per_tool map, and a non-boolean flag under a
// secret-looking name becomes the marker. Both must gate, never read as
// "no rule".
func TestConfirmationGateFailsClosedOnRedactedPerToolMapOrFlag(t *testing.T) {
	g := &Grant{Ceiling: json.RawMessage(`{"per_tool":"[redacted]"}`)}
	required, malformed := ConfirmationRequirement(g, "list_items")
	require.True(t, required)
	require.NotEmpty(t, malformed)

	g = &Grant{Ceiling: json.RawMessage(`{"per_tool":{"rotate_token":{"requires_confirmation":"[redacted]","note":"[redacted]"}}}`)}
	required, malformed = ConfirmationRequirement(g, "rotate_token")
	require.True(t, required)
	require.NotEmpty(t, malformed)

	// Redacted non-flag fields next to a boolean flag do not disturb it.
	g = &Grant{Ceiling: json.RawMessage(`{"per_tool":{"get_token":{"requires_confirmation":true,"note":"[redacted]"}}}`)}
	required, malformed = ConfirmationRequirement(g, "get_token")
	require.True(t, required)
	require.Empty(t, malformed)
}

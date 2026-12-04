// S-331 tests: direct standing-grant creation (POST /standing-grants).
// Covers owner/admin authority (mirror of the confirmation gates),
// validation errors, default +90d expiry, explicit expiry, and the
// live-row upsert semantics.

package httpapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func sgHarness(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler, _ := grantHarness(t, nil)
	aliceID := userIDOf(t, handler, authAlice)
	res := createOwnedResource(t, handler, "sg-tool", "low", aliceID)
	agent := createAgentOf(t, handler, authAlice, "sg-squad")
	return handler, res.ID, agent.ID
}

func errCodeOf(out map[string]any) string {
	if e, ok := out["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

func TestStandingGrantCreateOwnerDefaults(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	before := time.Now().UTC()
	var grant domain.StandingGrant
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID,
		"agent_id":    agentID,
		"tool":        "deploy",
	}, http.StatusCreated, &grant)
	require.Equal(t, resID, grant.ResourceID)
	require.Equal(t, agentID, grant.AgentID)
	require.Equal(t, "deploy", grant.Tool)
	require.Nil(t, grant.RevokedAt)
	// Default expiry ≈ +90d (standingGrantDefaultExpiry), same as the
	// confirmation approve-standing default.
	require.WithinDuration(t, before.Add(standingGrantDefaultExpiry), grant.ExpiresAt, time.Minute)
}

func TestStandingGrantCreateExplicitExpiry(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	want := time.Now().UTC().Add(48 * time.Hour)
	var grant domain.StandingGrant
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID,
		"agent_id":    agentID,
		"tool":        "deploy",
		"expires_at":  want.Format(time.RFC3339),
	}, http.StatusCreated, &grant)
	require.WithinDuration(t, want, grant.ExpiresAt, time.Second)
}

func TestStandingGrantCreateRecreatesLiveRow(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	var first domain.StandingGrant
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID, "agent_id": agentID, "tool": "deploy",
	}, http.StatusCreated, &first)
	var second domain.StandingGrant
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID, "agent_id": agentID, "tool": "deploy",
	}, http.StatusCreated, &second)
	// Live-uniqueness: same triple refreshes the live row, never stacks.
	require.Equal(t, first.ID, second.ID)
	require.GreaterOrEqual(t, second.ExpiresAt.Unix(), first.ExpiresAt.Unix())
}

func TestStandingGrantCreateAdminOnForeignResource(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	var grant domain.StandingGrant
	doJSONAuth(t, handler, authAdmin, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID, "agent_id": agentID, "tool": "deploy",
	}, http.StatusCreated, &grant)
	require.NotEmpty(t, grant.ID)
}

func TestStandingGrantCreateForbiddenForNonOwner(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	var out map[string]any
	doJSONAuth(t, handler, authBob, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID, "agent_id": agentID, "tool": "deploy",
	}, http.StatusForbidden, &out)
	require.Equal(t, "forbidden", errCodeOf(out))
}

func TestStandingGrantCreateValidation(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"missing tool", map[string]any{"resource_id": resID, "agent_id": agentID}},
		{"blank tool", map[string]any{"resource_id": resID, "agent_id": agentID, "tool": "  "}},
		{"missing resource", map[string]any{"agent_id": agentID, "tool": "deploy"}},
		{"missing agent", map[string]any{"resource_id": resID, "tool": "deploy"}},
		{"past expiry", map[string]any{
			"resource_id": resID, "agent_id": agentID, "tool": "deploy",
			"expires_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out map[string]any
			doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", tc.body, http.StatusBadRequest, &out)
			require.Equal(t, "bad_request", errCodeOf(out))
		})
	}
}

func TestStandingGrantCreateUnknownRefs(t *testing.T) {
	handler, resID, agentID := sgHarness(t)
	var out map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": "nope", "agent_id": agentID, "tool": "deploy",
	}, http.StatusNotFound, &out)
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/standing-grants", map[string]any{
		"resource_id": resID, "agent_id": "nope", "tool": "deploy",
	}, http.StatusNotFound, &out)
}

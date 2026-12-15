// S-402: paged audit query with filters, names and decisions.

package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type auditPageResponse struct {
	Entries []struct {
		ID              string `json:"id"`
		Action          string `json:"action"`
		ActorDisplay    string `json:"actor_display"`
		ActorRole       string `json:"actor_role"`
		ActorDeleted    bool   `json:"actor_deleted"`
		AgentID         string `json:"agent_id"`
		AgentName       string `json:"agent_name"`
		AgentDeleted    bool   `json:"agent_deleted"`
		SquadName       string `json:"squad_name"`
		ResourceName    string `json:"resource_name"`
		ResourceDeleted bool   `json:"resource_deleted"`
		Decision        string `json:"decision"`
	} `json:"entries"`
	NextCursor string `json:"next_cursor"`
}

func TestAuditPagedQuery(t *testing.T) {
	t.Parallel()
	handler, store := newAIModelHarness(t)
	ctx := context.Background()

	var squad domain.Squad
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/squads", map[string]any{"name": "Platform team"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquadsPrefix+squad.ID+"/agents", map[string]any{"name": "release-manager"}, http.StatusCreated, &agent)
	api := seedRegistryResource(t, store, domain.ResRest, "ticketboard", "", true)
	users, err := store.ListUsers(ctx)
	require.NoError(t, err)
	var adminID string
	for _, u := range users {
		if u.Role == domain.RolePlatformAdmin {
			adminID = u.ID
		}
	}
	require.NotEmpty(t, adminID)

	base := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	goneAgent := uuid.NewString()
	seed := []*domain.AuditEntry{
		{ActorType: "agent", ActorID: agent.ID, Action: "confirmation.standing_match", ResourceType: "tool_resource", ResourceID: api.ID,
			SquadID: squad.ID, Metadata: []byte(`{"gate":"auto","tool":"POST /cards"}`)},
		{ActorType: "user", ActorID: adminID, Action: "agent.update", ResourceType: "agent", ResourceID: agent.ID, SquadID: squad.ID},
		{ActorType: "system", ActorID: uuid.Nil.String(), Action: "credentials.access", ResourceType: "rest", ResourceID: api.ID,
			Metadata: []byte(`{"agent":"` + agent.ID + `","outcome":"refused"}`)},
		{ActorType: "agent", ActorID: goneAgent, Action: "confirmation.denied", ResourceType: "rest", ResourceID: uuid.NewString(),
			Metadata: []byte(`{"reason":"confirmation_pending"}`)},
		{ActorType: "user", ActorID: adminID, Action: "access.denied", ResourceType: "squad", ResourceID: squad.ID, SquadID: squad.ID},
	}
	for i, e := range seed {
		e.Timestamp = base.Add(time.Duration(i) * time.Minute)
		require.NoError(t, store.RecordAudit(ctx, e))
	}

	get := func(auth string, params url.Values) auditPageResponse {
		t.Helper()
		params.Set("paged", "1")
		params.Set("since", base.Format(time.RFC3339))
		params.Set("until", base.Add(time.Hour).Format(time.RFC3339))
		var page auditPageResponse
		doJSONAuth(t, handler, auth, http.MethodGet, "/api/v1/audit?"+params.Encode(), nil, http.StatusOK, &page)
		return page
	}
	actions := func(p auditPageResponse) []string {
		out := []string{}
		for _, e := range p.Entries {
			out = append(out, e.Action)
		}
		return out
	}

	// Names, roles, deleted flags and decisions.
	all := get(authAdmin, url.Values{})
	require.Equal(t, []string{"access.denied", "confirmation.denied", "credentials.access", "agent.update", "confirmation.standing_match"}, actions(all))
	require.Empty(t, all.NextCursor)
	byAction := map[string]int{}
	for i, e := range all.Entries {
		byAction[e.Action] = i
	}
	match := all.Entries[byAction["confirmation.standing_match"]]
	require.Equal(t, "release-manager", match.ActorDisplay)
	require.Equal(t, "Platform team", match.SquadName)
	require.Equal(t, "ticketboard", match.ResourceName)
	require.Equal(t, "allow", match.Decision)
	update := all.Entries[byAction["agent.update"]]
	require.Equal(t, "Admin", update.ActorDisplay)
	require.Equal(t, "platform_admin", update.ActorRole)
	require.Equal(t, "release-manager", update.ResourceName)
	require.Empty(t, update.Decision, "a plain change has no gate decision")
	served := all.Entries[byAction["credentials.access"]]
	require.Equal(t, agent.ID, served.AgentID, "the agent the system acted for")
	require.Equal(t, "release-manager", served.AgentName)
	require.Equal(t, "Platform team", served.SquadName, "falls back to the agent's squad")
	require.Equal(t, "deny", served.Decision)
	gone := all.Entries[byAction["confirmation.denied"]]
	require.True(t, gone.ActorDeleted)
	require.True(t, gone.AgentDeleted)
	require.True(t, gone.ResourceDeleted)
	require.Equal(t, "pending", gone.Decision, "a pending reason code wins over the action name")

	// Cursor paging.
	first := get(authAdmin, url.Values{"limit": {"2"}})
	require.Equal(t, []string{"access.denied", "confirmation.denied"}, actions(first))
	require.NotEmpty(t, first.NextCursor)
	second := get(authAdmin, url.Values{"limit": {"2"}, "cursor": {first.NextCursor}})
	require.Equal(t, []string{"credentials.access", "agent.update"}, actions(second))
	third := get(authAdmin, url.Values{"limit": {"2"}, "cursor": {second.NextCursor}})
	require.Equal(t, []string{"confirmation.standing_match"}, actions(third))
	require.Empty(t, third.NextCursor)

	// Filters.
	require.Equal(t, []string{"access.denied", "credentials.access"}, actions(get(authAdmin, url.Values{"decision": {"deny"}})))
	require.Equal(t, []string{"confirmation.standing_match"}, actions(get(authAdmin, url.Values{"decision": {"allow"}})))
	require.Equal(t, []string{"confirmation.denied"}, actions(get(authAdmin, url.Values{"decision": {"pending"}})))
	require.Equal(t, []string{"credentials.access", "agent.update", "confirmation.standing_match"}, actions(get(authAdmin, url.Values{"agent_id": {agent.ID}})))
	require.Equal(t, []string{"credentials.access", "confirmation.standing_match"}, actions(get(authAdmin, url.Values{"resource_id": {api.ID}})))
	require.Equal(t, []string{"access.denied", "agent.update", "confirmation.standing_match"}, actions(get(authAdmin, url.Values{"squad_id": {squad.ID}})))
	require.Equal(t, []string{"credentials.access", "confirmation.standing_match"}, actions(get(authAdmin, url.Values{"q": {"ticket"}})), "names resolve to ids")
	require.Equal(t, []string{"access.denied", "agent.update"}, actions(get(authAdmin, url.Values{"q": {"admin@example"}})))

	// A decision filter with a small limit keeps a cursor to continue from.
	denyPage := get(authAdmin, url.Values{"decision": {"deny"}, "limit": {"1"}})
	require.Equal(t, []string{"access.denied"}, actions(denyPage))
	require.Equal(t, []string{"credentials.access"}, actions(get(authAdmin, url.Values{"decision": {"deny"}, "limit": {"1"}, "cursor": {denyPage.NextCursor}})))

	// The squad route is scoped to its squad; the owner may use it.
	var squadPage auditPageResponse
	doJSONAuth(t, handler, authAlice, http.MethodGet, pathSquadsPrefix+squad.ID+"/audit?paged=1&until="+url.QueryEscape(base.Add(time.Hour).Format(time.RFC3339)), nil, http.StatusOK, &squadPage)
	require.Equal(t, []string{"access.denied", "agent.update", "confirmation.standing_match"}, actions(squadPage))

	// Bad input is a 400; members cannot use the platform route.
	for _, bad := range []string{"agent_id=nope", "decision=maybe", "since=yesterday", "cursor=%25%25", "squad_id=x"} {
		var errBody map[string]any
		doJSONAuth(t, handler, authAdmin, http.MethodGet, "/api/v1/audit?paged=1&"+bad, nil, http.StatusBadRequest, &errBody)
	}
	var forbidden map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodGet, "/api/v1/audit?paged=1", nil, http.StatusForbidden, &forbidden)

	// Without paged the response is the plain array, as before.
	var plain []map[string]any
	doJSONAuth(t, handler, authAdmin, http.MethodGet, "/api/v1/audit?limit=500", nil, http.StatusOK, &plain)
	require.NotEmpty(t, plain)
	require.NotContains(t, plain[0], "decision")
}

// S-474: quiet=1 leaves routine bookkeeping out of the activity feeds.
func TestAuditPagedQueryQuiet(t *testing.T) {
	t.Parallel()
	handler, store := newAIModelHarness(t)
	ctx := context.Background()

	var squad domain.Squad
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/squads", map[string]any{"name": "Quiet team"}, http.StatusCreated, &squad)
	base := time.Date(2026, 1, 11, 9, 0, 0, 0, time.UTC)
	for i, action := range []string{"llm.metering.ingest", "agent.update", "message.ack", "resource.usage.ingest", "memory.delete"} {
		require.NoError(t, store.RecordAudit(ctx, &domain.AuditEntry{
			ActorType: "system", ActorID: uuid.Nil.String(), Action: action, ResourceType: "agent",
			ResourceID: uuid.NewString(), SquadID: squad.ID, Timestamp: base.Add(time.Duration(i) * time.Minute),
		}))
	}
	page := func(query string) []string {
		var p auditPageResponse
		doJSONAuth(t, handler, authAlice, http.MethodGet, pathSquadsPrefix+squad.ID+"/audit?paged=1&"+query, nil, http.StatusOK, &p)
		out := []string{}
		for _, e := range p.Entries {
			out = append(out, e.Action)
		}
		return out
	}
	// Creating the squad is activity too; the seeded rows are older.
	require.Equal(t, []string{"squad.create", "memory.delete", "agent.update"}, page("quiet=1"))
	require.Len(t, page(""), 6, "without quiet every row is listed")
}

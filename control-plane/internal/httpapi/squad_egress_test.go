package httpapi

// ADR-0029 handler tests: GET/PUT /squads/{id}/egress (owner writes,
// owner or admin reads, If-Match, validation, audit), and PATCH
// /squads/{id} and POST /squads keeping to the same rules.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func squadEgressPath(squadID string) string {
	return pathSquadsPrefix + squadID + "/egress"
}

func getSquadEgress(t *testing.T, handler http.Handler, authorization, squadID string) squadEgressView {
	t.Helper()
	var v squadEgressView
	doJSONAuth(t, handler, authorization, http.MethodGet, squadEgressPath(squadID), nil, http.StatusOK, &v)
	return v
}

func putSquadEgressRaw(t *testing.T, handler http.Handler, authorization, squadID, ifMatch string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPut, squadEgressPath(squadID), strings.NewReader(string(raw)))
	req.Header.Set(headerContentType, jsonContentType)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func putSquadEgress(t *testing.T, handler http.Handler, squadID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	cur := getSquadEgress(t, handler, authUser, squadID)
	return putSquadEgressRaw(t, handler, authUser, squadID, `"`+cur.ETag+`"`, body)
}

func storedOperatingModel(t *testing.T, e toolsViewEnv) map[string]json.RawMessage {
	t.Helper()
	squad, err := e.store.GetSquad(context.Background(), e.squadID)
	require.NoError(t, err)
	var model map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(squad.OperatingModel, &model))
	return model
}

func TestSquadEgressDefaultIsEmpty(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	v := getSquadEgress(t, e.handler, authUser, e.squadID)
	require.Equal(t, e.squadID, v.SquadID)
	require.Equal(t, []string{}, v.Hosts)
	require.Equal(t, []domain.EgressGrant{}, v.Allow)
	require.Equal(t, []string{}, v.Warnings)
	require.NotEmpty(t, v.ETag)
	ids := []string{}
	for _, p := range v.Presets {
		ids = append(ids, p.ID)
	}
	require.Equal(t, []string{"npm", "pypi", "go", "crates"}, ids)
}

func TestSquadEgressSetHostsAndGrants(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	rec := putSquadEgress(t, e.handler, e.squadID, map[string]any{
		"hosts": []string{" Registry.NPMjs.org. ", "github.com", "registry.npmjs.org"},
		"allow": []map[string]any{{"cidr": "10.20.0.0/16", "ports": []int{5432}, "description": "db"}},
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var v squadEgressView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	require.Equal(t, []string{"registry.npmjs.org", "github.com"}, v.Hosts)
	require.Len(t, v.Warnings, 1)
	require.Contains(t, v.Warnings[0], `"github.com"`)
	require.Equal(t, `"`+v.ETag+`"`, rec.Header().Get("ETag"))

	// Stored on the squad's operating model, as the Squad resource and
	// the proxy read it.
	model := storedOperatingModel(t, e)
	require.JSONEq(t, `{"hosts":["registry.npmjs.org","github.com"],"allow":[{"cidr":"10.20.0.0/16","ports":[5432],"description":"db"}]}`, string(model["egress"]))
	got := getSquadEgress(t, e.handler, authUser, e.squadID)
	require.Equal(t, v.ETag, got.ETag)
	require.Equal(t, v.Warnings, got.Warnings)

	// Clearing both removes the key.
	rec = putSquadEgress(t, e.handler, e.squadID, map[string]any{"hosts": []string{}, "allow": []any{}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, has := storedOperatingModel(t, e)["egress"]
	require.False(t, has)
}

func TestSquadEgressRefusals(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	cases := map[string]map[string]any{
		"bare *":                  {"hosts": []string{"*"}},
		"IP addresses":            {"hosts": []string{"1.2.3.4"}},
		"without scheme":          {"hosts": []string{"https://pypi.org"}},
		"internal names":          {"hosts": []string{"api.skquad-system.svc"}},
		"wholly inside a private": {"allow": []map[string]any{{"cidr": "0.0.0.0/0"}}},
	}
	for want, body := range cases {
		rec := putSquadEgress(t, e.handler, e.squadID, body)
		require.Equal(t, http.StatusBadRequest, rec.Code, want)
		require.Contains(t, rec.Body.String(), "invalid_egress", want)
		require.Contains(t, rec.Body.String(), want, want)
	}
	require.Equal(t, []string{}, getSquadEgress(t, e.handler, authUser, e.squadID).Hosts)
}

func TestSquadEgressStoredPublicGrantKept(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	// A public grant stored before ADR-0029 (written to the store directly).
	_, err := e.store.SetSquadEgress(context.Background(), e.squadID, domain.SquadEgress{Allow: []domain.EgressGrant{{CIDR: "8.8.8.0/24"}}}, domain.SquadEgressETag(domain.SquadEgress{}))
	require.NoError(t, err)

	v := getSquadEgress(t, e.handler, authUser, e.squadID)
	require.Len(t, v.Warnings, 1)
	require.Contains(t, v.Warnings[0], "8.8.8.0/24 is a public range")
	// Adding a host keeps it.
	rec := putSquadEgress(t, e.handler, e.squadID, map[string]any{"hosts": []string{"pypi.org"}, "allow": v.Allow})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	// Widening it is a new grant: refused.
	rec = putSquadEgress(t, e.handler, e.squadID, map[string]any{"hosts": []string{"pypi.org"}, "allow": []map[string]any{{"cidr": "8.8.0.0/16"}}})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

func TestSquadEgressIfMatchAndAudit(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	audits := func() []*domain.AuditEntry {
		all, err := e.store.ListAudit(context.Background(), e.squadID, 500)
		require.NoError(t, err)
		out := []*domain.AuditEntry{}
		for _, a := range all {
			if a.Action == "squad_egress.set" {
				out = append(out, a)
			}
		}
		return out
	}
	body := map[string]any{"hosts": []string{"pypi.org"}}
	cur := getSquadEgress(t, e.handler, authUser, e.squadID)
	for _, header := range []string{"", "*"} {
		rec := putSquadEgressRaw(t, e.handler, authUser, e.squadID, header, body)
		require.Equal(t, http.StatusPreconditionRequired, rec.Code, rec.Body.String())
	}
	rec := putSquadEgressRaw(t, e.handler, authUser, e.squadID, `"stale"`, body)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	require.Empty(t, audits())

	rec = putSquadEgressRaw(t, e.handler, authUser, e.squadID, `"`+cur.ETag+`"`, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = putSquadEgressRaw(t, e.handler, authUser, e.squadID, `"`+cur.ETag+`"`, body)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, "the old etag is stale now")
	// An unchanged PUT writes nothing.
	rec = putSquadEgress(t, e.handler, e.squadID, map[string]any{"hosts": []string{"PYPI.org"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	entries := audits()
	require.Len(t, entries, 1)
	require.Equal(t, e.squadID, entries[0].ResourceID)
	require.Equal(t, "user", entries[0].ActorType)
	var meta struct {
		Added   []string `json:"hosts_added"`
		Removed []string `json:"hosts_removed"`
	}
	require.NoError(t, json.Unmarshal(entries[0].Metadata, &meta))
	require.Equal(t, []string{"pypi.org"}, meta.Added)
	require.Equal(t, []string{}, meta.Removed)
}

func TestSquadEgressAuth(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	path := squadEgressPath(e.squadID)
	owner := getSquadEgress(t, e.handler, authUser, e.squadID)
	ifMatch := `"` + owner.ETag + `"`
	body := map[string]any{"hosts": []string{"pypi.org"}}

	rec := rawCall(t, e.handler, http.MethodGet, path, "", "", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	var denied map[string]map[string]string
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, path, nil, http.StatusForbidden, &denied)
	// A platform admin who does not own the squad may read, not change.
	admin := getSquadEgress(t, e.handler, authAdmin, e.squadID)
	require.Equal(t, owner.ETag, admin.ETag)
	for _, who := range []string{authToolsOther, authAdmin} {
		rec = putSquadEgressRaw(t, e.handler, who, e.squadID, ifMatch, body)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	}
	require.Equal(t, []string{}, getSquadEgress(t, e.handler, authUser, e.squadID).Hosts)
}

func TestSquadPatchKeepsStoredEgress(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	require.Equal(t, http.StatusOK, putSquadEgress(t, e.handler, e.squadID, map[string]any{"hosts": []string{"pypi.org"}}).Code)

	// A stale board save sends an operating model without the hosts, and
	// another sends its own egress: neither changes the stored egress.
	for _, model := range []string{
		`{"board":{"columns":[{"status":"todo"}]}}`,
		`{"board":{"columns":[]},"egress":{"hosts":["*"],"allow":[{"cidr":"0.0.0.0/0"}]}}`,
	} {
		var squad domain.Squad
		doJSONAuth(t, e.handler, authUser, http.MethodPatch, pathSquadsPrefix+e.squadID,
			map[string]any{"operating_model": json.RawMessage(model)}, http.StatusOK, &squad)
		stored := storedOperatingModel(t, e)
		require.JSONEq(t, `{"hosts":["pypi.org"],"allow":[]}`, string(stored["egress"]), model)
		require.Contains(t, string(stored["board"]), "columns")
	}
	// A squad with no egress gains none from a PATCH.
	require.Equal(t, http.StatusOK, putSquadEgress(t, e.handler, e.squadID, map[string]any{}).Code)
	var squad domain.Squad
	doJSONAuth(t, e.handler, authUser, http.MethodPatch, pathSquadsPrefix+e.squadID,
		map[string]any{"operating_model": json.RawMessage(`{"egress":{"hosts":["pypi.org"]}}`)}, http.StatusOK, &squad)
	_, has := storedOperatingModel(t, e)["egress"]
	require.False(t, has)

	var bad map[string]map[string]string
	doJSONAuth(t, e.handler, authUser, http.MethodPatch, pathSquadsPrefix+e.squadID,
		map[string]any{"operating_model": []int{1}}, http.StatusBadRequest, &bad)
}

func TestSquadCreateChecksEgress(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	var bad map[string]map[string]string
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathSquads, map[string]any{
		"name": "Public Grant Squad", "operating_model": map[string]any{"egress": map[string]any{"allow": []map[string]any{{"cidr": "0.0.0.0/0"}}}},
	}, http.StatusBadRequest, &bad)
	require.Equal(t, "invalid_egress", bad["error"]["code"])
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathSquads, map[string]any{
		"name": "Array Squad", "operating_model": []int{1},
	}, http.StatusBadRequest, &bad)

	var squad domain.Squad
	doJSONAuth(t, e.handler, authUser, http.MethodPost, pathSquads, map[string]any{
		"name": "Hosts Squad", "operating_model": map[string]any{"egress": map[string]any{"hosts": []string{"pypi.org"}, "allow": []map[string]any{{"cidr": "10.0.0.0/8"}}}},
	}, http.StatusCreated, &squad)
	v := getSquadEgress(t, e.handler, authUser, squad.ID)
	require.Equal(t, []string{"pypi.org"}, v.Hosts)
}

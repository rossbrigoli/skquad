package mcppolicy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestResolveRequiresBaseURL(t *testing.T) {
	_, err := Resolve(raw(`{}`), raw(`{}`), raw(`{}`), "")
	require.ErrorContains(t, err, "base_url")
}

func TestResolveMalformedLayersDeny(t *testing.T) {
	for name, layers := range map[string][3]string{
		"config":      {`{not json`, `{}`, `{}`},
		"ceiling":     {`{"url":"https://x.test"}`, `[1]`, `{}`},
		"constraints": {`{"url":"https://x.test"}`, `{}`, `{"tools_allow":"a"}`},
	} {
		_, err := Resolve(raw(layers[0]), raw(layers[1]), raw(layers[2]), "")
		require.ErrorContains(t, err, name+":", name)
	}
}

func TestResolveDefaults(t *testing.T) {
	p, err := Resolve(raw(`{"url":"https://mcp.example.com/"}`), nil, nil, "")
	require.NoError(t, err)
	require.Equal(t, "https://mcp.example.com", p.BaseURL, "trailing slash trimmed, url alias accepted")
	require.Equal(t, AuthBearer, p.AuthKind, "bearer is the default kind")
	require.Empty(t, p.ToolsAllow, "unset allow must default-deny")
	require.Equal(t, DefaultMaxArgsBytes, p.MaxArgsBytes)
	require.Zero(t, p.RatePerMin)
	require.False(t, p.Allowed("anything"))
	require.False(t, p.AllowPrivate)
}

func TestResolveFoldsTighter(t *testing.T) {
	ce := `{"tools_allow":["a","b","c"],"tools_deny":["b"],"max_args_bytes":1000,"rate_per_min":30}`
	con := `{"tools_allow":["a","c"],"tools_deny":["c"],"max_args_bytes":500,"rate_per_min":10,"egress_class":"internal"}`
	p, err := Resolve(raw(`{"base_url":"https://x.test/mcp","auth_kind":" bearer "}`), raw(ce), raw(con), "")
	require.NoError(t, err)
	require.Equal(t, AuthBearer, p.AuthKind)
	require.Equal(t, []string{"a", "c"}, p.ToolsAllow, "grant list wins")
	require.Equal(t, []string{"b", "c"}, p.ToolsDeny, "deny is union: grant can add, never remove")
	require.True(t, p.Allowed("a"))
	require.False(t, p.Allowed("b"))
	require.False(t, p.Allowed("c"), "deny wins over allow")
	require.Equal(t, 500, p.MaxArgsBytes, "min cap wins")
	require.Equal(t, 10, p.RatePerMin, "min rate wins")
	require.False(t, p.AllowPrivate, "internal requires BOTH layers")
}

func TestResolveToolsAllowLayers(t *testing.T) {
	cfg := raw(`{"url":"https://x.test"}`)
	ce := raw(`{"tools_allow":[" a ","b",""]}`)
	for name, tc := range map[string]struct {
		constraints string
		want        []string
	}{
		"grant absent: ceiling's list, trimmed": {`{}`, []string{"a", "b"}},
		"grant null: ceiling's list":            {`{"tools_allow":null}`, []string{"a", "b"}},
		"grant empty: deny all":                 {`{"tools_allow":[]}`, []string{}},
		"grant blank: deny all":                 {`{"tools_allow":[" "]}`, []string{}},
		"grant list wins":                       {`{"tools_allow":["b"]}`, []string{"b"}},
	} {
		p, err := Resolve(cfg, ce, raw(tc.constraints), "")
		require.NoError(t, err, name)
		require.Equal(t, tc.want, p.ToolsAllow, name)
	}
}

func TestResolveEgress(t *testing.T) {
	cfg := raw(`{"url":"https://x.test"}`)
	for name, tc := range map[string]struct {
		ceiling, constraints, column string
		want                         bool
	}{
		"both internal":             {`{"egress_class":"internal"}`, `{"egress_class":"internal"}`, "", true},
		"ceiling internal, inherit": {`{"egress_class":"internal"}`, `{}`, "", true},
		"column internal, inherit":  {`{}`, `{}`, "internal", true},
		"ceiling overrides column":  {`{"egress_class":"public"}`, `{}`, "internal", false},
		"grant forces public":       {`{"egress_class":"internal"}`, `{"egress_class":"public"}`, "", false},
		"grant cannot widen":        {`{}`, `{"egress_class":"internal"}`, "public", false},
		"case-insensitive internal": {`{"egress_class":"Internal"}`, `{"egress_class":"INTERNAL"}`, "", true},
	} {
		p, err := Resolve(cfg, raw(tc.ceiling), raw(tc.constraints), tc.column)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, p.AllowPrivate, name)
	}
}

func TestPerToolConfirmationSticky(t *testing.T) {
	p, err := Resolve(raw(`{"base_url":"https://x.test/mcp"}`),
		raw(`{"per_tool":{"t":{"requires_confirmation":true}}}`),
		raw(`{"per_tool":{"t":{"requires_confirmation":false},"u":{"requires_confirmation":true}}}`), "")
	require.NoError(t, err)
	require.True(t, p.RequiresConfirmation("t"), "confirmation is sticky-true across layers")
	require.True(t, p.RequiresConfirmation("u"), "a grant can add confirmation")
	require.False(t, p.RequiresConfirmation("other"))
}

func TestHardBlocked(t *testing.T) {
	cfg := raw(`{"url":"https://x.test"}`)
	ce := raw(`{"tools_allow":["a","b"],"per_tool":{"a":{"requires_confirmation":true}}}`)
	p, err := Resolve(cfg, ce, raw(`{"per_tool":{"a":{"requires_confirmation":true},"b":{"requires_confirmation":true}}}`), "")
	require.NoError(t, err)
	// a: the ceiling gates it too, so owner confirmation can satisfy it.
	require.False(t, p.HardBlocked(cfg, ce, "a"))
	// b: only the grant asks for confirmation; the gate never fires.
	require.True(t, p.HardBlocked(cfg, ce, "b"))
	// c: no confirmation asked at all.
	require.False(t, p.HardBlocked(cfg, ce, "c"))
}

func TestWildcardMatch(t *testing.T) {
	cases := []struct {
		pattern, s string
		want       bool
	}{
		{"get_*", "get_issue", true},
		{"*_delete", "row_delete", true},
		{"*_delete", "delete_row", false},
		{"*", "anything", true},
		{"exact", "exact", true},
		{"exact", "other", false},
		{"a*b*c", "aXXbYYc", true},
		{"a*b*c", "aXXcYY", false},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, WildcardMatch(tc.pattern, tc.s), "%s vs %s", tc.pattern, tc.s)
	}
}

func TestWildcardMatchEdges(t *testing.T) {
	require.True(t, WildcardMatch("a**", "a"))
	require.True(t, WildcardMatch("*a*", "xax"))
	require.False(t, WildcardMatch("ab*ba", "aba"), "prefix and suffix may not overlap")
	require.False(t, WildcardMatch("", "x"))
	require.True(t, WildcardMatch("", ""))
}

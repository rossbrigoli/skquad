// TG-8 slice C2: confirmation-gate accessor tests.
package policy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOrTrue(t *testing.T) {
	tr, fa := true, false
	require.False(t, orTrue(nil))
	require.False(t, orTrue(&fa))
	require.True(t, orTrue(&tr))
}

func TestConfirmationRequiredNilGrant(t *testing.T) {
	require.False(t, ConfirmationRequired(nil, "any"))
	require.False(t, ConfirmationRequired(nil, ""))
}

func TestConfirmationRequiredEmptyGrant(t *testing.T) {
	require.False(t, ConfirmationRequired(&Grant{}, "tool"))
	require.False(t, ConfirmationRequired(&Grant{Config: json.RawMessage{}, Ceiling: json.RawMessage{}}, "tool"))
}

func TestConfirmationRequired(t *testing.T) {
	type tc struct {
		config  string
		ceiling string
		tool    string
		want    bool
	}
	cases := map[string]tc{
		// Top-level flags, spec name and alias, in either layer.
		"config require true":         {config: `{"require_confirmation":true}`, tool: "t", want: true},
		"config requires alias true":  {config: `{"requires_confirmation":true}`, tool: "t", want: true},
		"ceiling require true":        {ceiling: `{"require_confirmation":true}`, tool: "t", want: true},
		"ceiling requires alias true": {ceiling: `{"requires_confirmation":true}`, tool: "t", want: true},
		"config require false":        {config: `{"require_confirmation":false}`, tool: "t", want: false},
		"config both false":           {config: `{"require_confirmation":false,"requires_confirmation":false}`, tool: "t", want: false},
		"require false alias true":    {config: `{"require_confirmation":false,"requires_confirmation":true}`, tool: "t", want: true},
		"require true alias false":    {config: `{"require_confirmation":true,"requires_confirmation":false}`, tool: "t", want: true},
		"null flag":                   {config: `{"require_confirmation":null}`, tool: "t", want: false},
		"empty object":                {config: `{}`, ceiling: `{}`, tool: "t", want: false},
		"unrelated keys":              {config: `{"base_url":"https://x","methods":["GET"]}`, tool: "t", want: false},
		"json null layer":             {config: `null`, ceiling: `null`, tool: "t", want: false},

		// Top-level true gates every tool, including the empty tool name.
		"top-level gates empty tool": {config: `{"require_confirmation":true}`, tool: "", want: true},

		// Per-tool shapes.
		"per_tool require true":      {config: `{"per_tool":{"t":{"require_confirmation":true}}}`, tool: "t", want: true},
		"per_tool requires true":     {config: `{"per_tool":{"t":{"requires_confirmation":true}}}`, tool: "t", want: true},
		"per_tool ceiling true":      {ceiling: `{"per_tool":{"t":{"requires_confirmation":true}}}`, tool: "t", want: true},
		"per_tool other tool":        {config: `{"per_tool":{"other":{"require_confirmation":true}}}`, tool: "t", want: false},
		"per_tool false":             {config: `{"per_tool":{"t":{"require_confirmation":false}}}`, tool: "t", want: false},
		"per_tool empty rule":        {config: `{"per_tool":{"t":{}}}`, tool: "t", want: false},
		"per_tool null rule":         {config: `{"per_tool":{"t":null}}`, tool: "t", want: false},
		"per_tool null map":          {config: `{"per_tool":null}`, tool: "t", want: false},
		"per_tool mixed false/true":  {config: `{"per_tool":{"t":{"require_confirmation":false,"requires_confirmation":true}}}`, tool: "t", want: true},
		"per_tool case sensitive":    {config: `{"per_tool":{"T":{"require_confirmation":true}}}`, tool: "t", want: false},
		"per_tool empty-name tool":   {config: `{"per_tool":{"":{"require_confirmation":true}}}`, tool: "", want: true},
		"per_tool unknown rule keys": {config: `{"per_tool":{"t":{"allow":true}}}`, tool: "t", want: false},

		// Top-level false does not cancel a per-tool true in the same layer.
		"top false per_tool true": {config: `{"require_confirmation":false,"per_tool":{"t":{"require_confirmation":true}}}`, tool: "t", want: true},
		// Per-tool false does not cancel a top-level true in the same layer.
		"top true per_tool false": {config: `{"require_confirmation":true,"per_tool":{"t":{"require_confirmation":false}}}`, tool: "t", want: true},

		// Sticky-true across layers: neither layer can loosen the other.
		"config false ceiling true":           {config: `{"require_confirmation":false}`, ceiling: `{"require_confirmation":true}`, tool: "t", want: true},
		"config true ceiling false":           {config: `{"require_confirmation":true}`, ceiling: `{"require_confirmation":false}`, tool: "t", want: true},
		"config per_tool false ceiling top":   {config: `{"per_tool":{"t":{"require_confirmation":false}}}`, ceiling: `{"requires_confirmation":true}`, tool: "t", want: true},
		"config top ceiling per_tool false":   {config: `{"require_confirmation":true}`, ceiling: `{"per_tool":{"t":{"requires_confirmation":false}}}`, tool: "t", want: true},
		"config per_tool true ceiling false":  {config: `{"per_tool":{"t":{"require_confirmation":true}}}`, ceiling: `{"require_confirmation":false}`, tool: "t", want: true},
		"both layers false":                   {config: `{"require_confirmation":false}`, ceiling: `{"requires_confirmation":false}`, tool: "t", want: false},
		"per_tool in each layer, other tools": {config: `{"per_tool":{"a":{"require_confirmation":true}}}`, ceiling: `{"per_tool":{"b":{"require_confirmation":true}}}`, tool: "c", want: false},
		"per_tool split across layers":        {config: `{"per_tool":{"a":{"require_confirmation":true}}}`, ceiling: `{"per_tool":{"b":{"require_confirmation":true}}}`, tool: "b", want: true},

		// Malformed layers are ignored but never un-gate the other layer.
		"malformed config, ceiling true":  {config: `{not json`, ceiling: `{"require_confirmation":true}`, tool: "t", want: true},
		"config true, malformed ceiling":  {config: `{"require_confirmation":true}`, ceiling: `[1,2,3]`, tool: "t", want: true},
		"both malformed":                  {config: `"string"`, ceiling: `42`, tool: "t", want: false},
		"array layer":                     {config: `[{"require_confirmation":true}]`, tool: "t", want: false},
		"string-typed flag":               {config: `{"require_confirmation":"true"}`, tool: "t", want: false},
		"numeric flag":                    {config: `{"require_confirmation":1}`, tool: "t", want: false},
		"per_tool wrong type":             {config: `{"per_tool":["t"]}`, tool: "t", want: false},
		"per_tool rule wrong type":        {config: `{"per_tool":{"t":true}}`, tool: "t", want: false},
		"type error drops whole layer":    {config: `{"require_confirmation":"yes","per_tool":{"t":{"require_confirmation":true}}}`, tool: "t", want: false},
		"type error layer, ceiling gates": {config: `{"require_confirmation":"yes"}`, ceiling: `{"per_tool":{"t":{"requires_confirmation":true}}}`, tool: "t", want: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			g := &Grant{ResourceID: "res-1"}
			if c.config != "" {
				g.Config = json.RawMessage(c.config)
			}
			if c.ceiling != "" {
				g.Ceiling = json.RawMessage(c.ceiling)
			}
			require.Equal(t, c.want, ConfirmationRequired(g, c.tool))
		})
	}
}

func TestConfirmationRequiredIgnoresConstraints(t *testing.T) {
	// Only Config and Ceiling are consulted; Constraints is not a gate layer.
	g := &Grant{Constraints: json.RawMessage(`{"require_confirmation":true}`)}
	require.False(t, ConfirmationRequired(g, "t"))
}

func TestConfirmationFlagLayerGated(t *testing.T) {
	tr, fa := true, false
	l := &confirmationFlagLayer{}
	require.False(t, l.gated("x"), "zero layer is ungated")

	l = &confirmationFlagLayer{RequireConfirmation: &fa, RequiresConfirmation: &fa}
	require.False(t, l.gated("x"))

	l = &confirmationFlagLayer{RequiresConfirmation: &tr}
	require.True(t, l.gated("x"))

	var parsed confirmationFlagLayer
	require.NoError(t, json.Unmarshal([]byte(`{"per_tool":{"x":{"requires_confirmation":true},"y":{"require_confirmation":false}}}`), &parsed))
	require.True(t, parsed.gated("x"))
	require.False(t, parsed.gated("y"))
	require.False(t, parsed.gated("z"))
}

func TestConfirmationRequiredFromDecodedSnapshot(t *testing.T) {
	// End-to-end through the wire shape: grants decoded from a CP snapshot.
	var s Snapshot
	require.NoError(t, json.Unmarshal([]byte(`{"agent_id":"a","grants":[
		{"resource_id":"r1","resource_type":"mcp","ceiling":{"per_tool":{"delete_repo":{"requires_confirmation":true}}}},
		{"resource_id":"r2","resource_type":"rest","config":{"require_confirmation":true}},
		{"resource_id":"r3","resource_type":"web"}
	]}`), &s))
	require.Len(t, s.Grants, 3)
	require.True(t, ConfirmationRequired(&s.Grants[0], "delete_repo"))
	require.False(t, ConfirmationRequired(&s.Grants[0], "list_repos"))
	require.True(t, ConfirmationRequired(&s.Grants[1], "rest_call"))
	require.False(t, ConfirmationRequired(&s.Grants[2], "web_fetch"))
}

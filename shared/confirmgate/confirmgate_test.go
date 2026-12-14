package confirmgate

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The gateway's policy.ConfirmationRequired tests run the same rules
// through its wrapper; these pin the shared package on its own (S-387).
func TestRequirement(t *testing.T) {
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

		// S-365: malformed gating config fails closed (gated). It used to
		// drop the whole layer, silently un-gating a valid per-tool true.
		"malformed config, ceiling true":   {config: `{not json`, ceiling: `{"require_confirmation":true}`, tool: "t", want: true},
		"config true, malformed ceiling":   {config: `{"require_confirmation":true}`, ceiling: `[1,2,3]`, tool: "t", want: true},
		"both malformed":                   {config: `"string"`, ceiling: `42`, tool: "t", want: true},
		"invalid json alone":               {config: `{not json`, tool: "t", want: true},
		"array layer":                      {config: `[{"require_confirmation":true}]`, tool: "t", want: true},
		"bool layer":                       {ceiling: `false`, tool: "t", want: true},
		"string-typed flag":                {config: `{"require_confirmation":"true"}`, tool: "t", want: true},
		"string false flag":                {config: `{"require_confirmation":"false"}`, tool: "t", want: true},
		"numeric flag":                     {config: `{"require_confirmation":1}`, tool: "t", want: true},
		"numeric zero alias":               {config: `{"requires_confirmation":0}`, tool: "t", want: true},
		"per_tool wrong type":              {config: `{"per_tool":["t"]}`, tool: "t", want: true},
		"per_tool string":                  {config: `{"per_tool":"t"}`, tool: "t", want: true},
		"per_tool rule wrong type":         {config: `{"per_tool":{"t":true}}`, tool: "t", want: true},
		"per_tool rule flag wrong type":    {config: `{"per_tool":{"t":{"require_confirmation":"yes"}}}`, tool: "t", want: true},
		"type error no longer drops layer": {config: `{"require_confirmation":"yes","per_tool":{"t":{"require_confirmation":true}}}`, tool: "t", want: true},
		"type error layer, ceiling gates":  {config: `{"require_confirmation":"yes"}`, ceiling: `{"per_tool":{"t":{"requires_confirmation":true}}}`, tool: "t", want: true},
		// A malformed entry for ANOTHER tool does not concern this one.
		"other tool's rule malformed": {config: `{"per_tool":{"other":true,"t":{"require_confirmation":false}}}`, tool: "t", want: false},
		"other tool's flag malformed": {config: `{"per_tool":{"other":{"require_confirmation":"x"}}}`, tool: "t", want: false},
		// Unrelated keys with any type are not gating config.
		"unrelated key wrong type": {config: `{"methods":"GET","timeout":"soon"}`, tool: "t", want: false},
		// Whitespace around null is still null.
		"padded null layer": {config: ` null `, tool: "t", want: false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var config, ceiling json.RawMessage
			if c.config != "" {
				config = json.RawMessage(c.config)
			}
			if c.ceiling != "" {
				ceiling = json.RawMessage(c.ceiling)
			}
			got, _ := Requirement(config, ceiling, c.tool)
			require.Equal(t, c.want, got)
		})
	}
}

func TestRequirementNamesTheMalformedLayer(t *testing.T) {
	got, why := Requirement(nil, nil, "t")
	require.False(t, got)
	require.Empty(t, why)

	got, why = Requirement(json.RawMessage(`{"require_confirmation":"yes"}`), nil, "t")
	require.True(t, got)
	require.Equal(t, "config: require_confirmation is not a boolean", why)

	got, why = Requirement(json.RawMessage(`{}`), json.RawMessage(`{"per_tool":{"t":7}}`), "t")
	require.True(t, got)
	require.Equal(t, `ceiling: per_tool["t"] is not a JSON object`, why)

	got, why = Requirement(json.RawMessage(`{"per_tool":{"t":{"requires_confirmation":1}}}`), nil, "t")
	require.True(t, got)
	require.Equal(t, `config: per_tool["t"].requires_confirmation is not a boolean`, why)
}

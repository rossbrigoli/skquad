package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/shared/mcppolicy/paritytest"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// withURL points a fixture config at the reference server; a config
// without a url keeps its shape (that case is an invalid policy).
func withURL(t *testing.T, config json.RawMessage, url string) json.RawMessage {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(config, &m))
	if _, ok := m["url"]; !ok {
		return config
	}
	m["url"] = url
	out, err := json.Marshal(m)
	require.NoError(t, err)
	return out
}

// TestParityFixture (S-387): the driver, behind the owner-confirmation
// gate, lets a call reach upstream for exactly the fixture's callable
// names. The control plane publishes from the same table.
func TestParityFixture(t *testing.T) {
	f, err := paritytest.Load()
	require.NoError(t, err)
	for _, c := range f.Cases {
		if c.Browser {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			ref, srv := newRefServer(t, false)
			g := &policy.Grant{
				ResourceID:   "mcp-parity",
				ResourceType: "mcp",
				Config:       withURL(t, c.Wire.Config, srv.URL+"/mcp"),
				Ceiling:      c.Wire.Ceiling,
				Constraints:  c.Wire.Constraints,
				// The fixture ceilings carry no egress_class: an internal
				// resource lets the loopback reference server through.
				EgressClass: "internal",
			}
			var got []string
			for _, name := range f.Probes(c) {
				ctx := context.Background()
				// Model the HTTP handler's TG-8 gate: when it fires, the
				// call proceeds only once the owner approved it.
				if required, _ := policy.ConfirmationRequirement(g, name); required {
					ctx = drivers.WithConfirmationSatisfied(ctx)
				}
				before := ref.hits.Load()
				body, err := json.Marshal(map[string]any{"tool": name, "arguments": map[string]any{}})
				require.NoError(t, err)
				_, err = New(bearerCreds()).Handle(ctx, callReq("agent-parity", string(body), g))
				reached := ref.hits.Load() > before
				if err != nil {
					var denied *drivers.DeniedError
					require.True(t, errors.As(err, &denied), "%s: %v", name, err)
					require.False(t, reached, "%s: a denied call never reaches upstream", name)
				}
				if reached {
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if len(got) == 0 && len(c.Callable) == 0 {
				return
			}
			require.Equal(t, c.Callable, got)
		})
	}
}

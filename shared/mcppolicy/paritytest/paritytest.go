// Package paritytest holds the S-387 MCP policy parity fixture: one table
// that ties what the control plane stores, what it sends the gateway,
// what the gateway lets through and what the control plane publishes to
// the agent runtime. The shared fold, the gateway driver and the control
// plane each test against it, so none of them can fork silently.
package paritytest

import (
	_ "embed"
	"encoding/json"
)

//go:embed parity.json
var raw []byte

// Wire is the policy layers as the control plane sends them to the
// gateway (secret-stripped, drift-pending names folded into the ceiling's
// tools_deny).
type Wire struct {
	Config      json.RawMessage `json:"config"`
	Ceiling     json.RawMessage `json:"ceiling"`
	Constraints json.RawMessage `json:"constraints"`
}

// Published is the expected mcp_tools field; nil means absent.
type Published struct {
	Tools    []string `json:"tools"`
	Patterns []string `json:"patterns,omitempty"`
}

// Case is one row of the table.
type Case struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	// Stored layers. *Raw, when set, replaces the JSON value with bytes
	// that do not parse (only the memory store can hold those).
	Config         json.RawMessage `json:"config"`
	Ceiling        json.RawMessage `json:"ceiling"`
	CeilingRaw     *string         `json:"ceiling_raw,omitempty"`
	Constraints    json.RawMessage `json:"constraints"`
	ConstraintsRaw *string         `json:"constraints_raw,omitempty"`
	DriftPending   []string        `json:"drift_pending,omitempty"`
	// Snapshot holds the resource's tool names; nil means no snapshot.
	Snapshot []string `json:"snapshot"`
	// ExtraProbes are more names to call for this case.
	ExtraProbes []string `json:"extra_probes,omitempty"`
	// Browser marks a browser-driver resource: another gateway driver,
	// so Callable does not apply.
	Browser   bool       `json:"browser,omitempty"`
	Wire      Wire       `json:"wire"`
	Callable  []string   `json:"callable"`
	Published *Published `json:"published"`
}

// StoredCeiling is the ceiling as stored.
func (c Case) StoredCeiling() json.RawMessage {
	if c.CeilingRaw != nil {
		return json.RawMessage(*c.CeilingRaw)
	}
	return c.Ceiling
}

// StoredConstraints is the grant's constraints as stored.
func (c Case) StoredConstraints() json.RawMessage {
	if c.ConstraintsRaw != nil {
		return json.RawMessage(*c.ConstraintsRaw)
	}
	return c.Constraints
}

// Fixture is the whole table.
type Fixture struct {
	// SnapshotProbes are names that are not in any snapshot, called to
	// show what a wildcard admits beyond the published list.
	SnapshotProbes []string `json:"snapshot_probes"`
	Cases          []Case   `json:"cases"`
}

// Probes is every name a case calls: its snapshot, the shared probes and
// its own extra probes.
func (f Fixture) Probes(c Case) []string {
	seen := map[string]bool{}
	var out []string
	names := append(append(append([]string{}, c.Snapshot...), f.SnapshotProbes...), c.ExtraProbes...)
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// Load parses the embedded table.
func Load() (Fixture, error) {
	var f Fixture
	err := json.Unmarshal(raw, &f)
	return f, err
}

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// S-294: SKQUAD_AGENT_FLAVORS is a JSON flavor→image map, validated at
// boot (fail closed at startup, never at agent-create time).

func TestParseAgentFlavors(t *testing.T) {
	got, err := parseAgentFlavors(`{"node-dev":"img@sha256:aa","python-dev":" img2@sha256:bb "}`)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"node-dev": "img@sha256:aa", "python-dev": "img2@sha256:bb"}, got)
}

func TestParseAgentFlavorsEmpty(t *testing.T) {
	for _, raw := range []string{"", "  ", "{}"} {
		got, err := parseAgentFlavors(raw)
		require.NoError(t, err)
		require.Empty(t, got)
	}
}

func TestParseAgentFlavorsBaseIsReserved(t *testing.T) {
	// base entries are dropped (base always means SKQUAD_AGENT_IMAGE);
	// a map that only carries base collapses to "no extra flavors".
	got, err := parseAgentFlavors(`{"base":"whatever:1","node-dev":"img:2"}`)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"node-dev": "img:2"}, got)

	onlyBase, err := parseAgentFlavors(`{"base":"whatever:1"}`)
	require.NoError(t, err)
	require.Empty(t, onlyBase)
}

func TestParseAgentFlavorsRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"not json":         `nope`,
		"not an object":    `["a"]`,
		"bad name":         `{"Node Dev":"img:1"}`,
		"leading hyphen":   `{"-dev":"img:1"}`,
		"empty image":      `{"node-dev":"  "}`,
		"non-string value": `{"node-dev":42}`,
	}
	for name, raw := range cases {
		_, err := parseAgentFlavors(raw)
		require.Error(t, err, name)
	}
}

func TestLoadAgentFlavorsFromEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_AGENT_FLAVORS", `{"node-dev":"img@sha256:aa"}`)
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"node-dev": "img@sha256:aa"}, cfg.AgentFlavors)
}

func TestLoadAgentFlavorsBadEnvFailsBoot(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_AGENT_FLAVORS", `oops`)
	_, err := Load()
	require.ErrorContains(t, err, "SKQUAD_AGENT_FLAVORS")
}

// GP-0: flavor→resource-class parsing and default-flavor validation.

func TestParseAgentFlavorResources(t *testing.T) {
	res, err := parseAgentFlavorResources(`{"full":{"cpuRequest":"250m","memoryRequest":"1Gi","cpuLimit":"2","memoryLimit":"2Gi"}}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	full := res["full"]
	if full.CPURequest != "250m" || full.MemoryRequest != "1Gi" || full.CPULimit != "2" || full.MemoryLimit != "2Gi" {
		t.Fatalf("parsed = %+v", full)
	}
	if empty, err := parseAgentFlavorResources(""); err != nil || empty != nil {
		t.Fatalf("empty must be nil/nil, got %v %v", empty, err)
	}
	if _, err := parseAgentFlavorResources(`{"Bad Name!":{"cpuLimit":"2"}}`); err == nil {
		t.Fatal("invalid flavor name must fail")
	}
}

func TestParseAgentDefaultFlavor(t *testing.T) {
	flavors := map[string]string{"full": "img"}
	if f, err := parseAgentDefaultFlavor("", flavors); err != nil || f != "base" {
		t.Fatalf("empty -> base, got %q %v", f, err)
	}
	if f, err := parseAgentDefaultFlavor("full", flavors); err != nil || f != "full" {
		t.Fatalf("full must resolve, got %q %v", f, err)
	}
	if _, err := parseAgentDefaultFlavor("ghost", flavors); err == nil {
		t.Fatal("unknown default flavor must fail closed")
	}
}

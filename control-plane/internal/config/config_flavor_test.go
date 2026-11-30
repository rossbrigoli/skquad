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
	t.Setenv("SKQUAD_AGENT_FLAVORS", `{"node-dev":"img@sha256:aa"}`)
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"node-dev": "img@sha256:aa"}, cfg.AgentFlavors)
}

func TestLoadAgentFlavorsBadEnvFailsBoot(t *testing.T) {
	t.Setenv("SKQUAD_AGENT_FLAVORS", `oops`)
	_, err := Load()
	require.Error(t, err)
}

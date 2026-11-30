package domain

import "testing"

func TestNormalizeAgentFlavor(t *testing.T) {
	cases := map[string]string{
		"":          DefaultAgentFlavor,
		"   ":       DefaultAgentFlavor,
		"base":      "base",
		"Node-Dev ": "node-dev",
		"FULL-DEV":  "full-dev",
	}
	for in, want := range cases {
		if got := NormalizeAgentFlavor(in); got != want {
			t.Errorf("NormalizeAgentFlavor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsValidAgentFlavorName(t *testing.T) {
	valid := []string{"base", "node-dev", "python3", "a", "full-dev-2"}
	invalid := []string{"", "-dev", "dev-", "no--pecks", "UPPER", "under_score", "dot.ted", "spaced out", string(make([]byte, 33))}
	for _, name := range valid {
		if !IsValidAgentFlavorName(name) {
			t.Errorf("IsValidAgentFlavorName(%q) = false, want true", name)
		}
	}
	for _, name := range invalid {
		if IsValidAgentFlavorName(name) {
			t.Errorf("IsValidAgentFlavorName(%q) = true, want false", name)
		}
	}
}

package config

// ADR-0024: tool-call audit switches.
//   SKQUAD_TOOL_EVENTS_ENABLED          (default true)
//   SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED (default true)

import "testing"

func TestToolEventsConfig(t *testing.T) {
	cases := []struct {
		enabled, failClosed   string
		wantOn, wantFailClose bool
	}{
		{"", "", true, true},
		{"false", "false", false, false},
		{"true", "0", true, false},
		{"bogus", "maybe", true, true}, // a bad value falls back to the default
	}
	for _, tc := range cases {
		clearEnv(t)
		t.Setenv("SKQUAD_TOOL_EVENTS_ENABLED", tc.enabled)
		t.Setenv("SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED", tc.failClosed)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.ToolEventsEnabled != tc.wantOn || cfg.ToolEventsExecFailClosed != tc.wantFailClose {
			t.Errorf("enabled=%q failClosed=%q: got %v/%v", tc.enabled, tc.failClosed, cfg.ToolEventsEnabled, cfg.ToolEventsExecFailClosed)
		}
	}
}

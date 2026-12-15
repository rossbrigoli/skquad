package config

// ADR-0031 (S-477): SKQUAD_CHAT_STREAMING turns on the chat stream
// endpoint. Default off.

import "testing"

func TestChatStreamingConfig(t *testing.T) {
	cases := []struct {
		value string
		want  bool
	}{
		{"", false},
		{"true", true},
		{"false", false},
		{"bogus", false}, // a bad value falls back to the default
	}
	for _, tc := range cases {
		clearEnv(t)
		t.Setenv("SKQUAD_CHAT_STREAMING", tc.value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.ChatStreaming != tc.want {
			t.Errorf("SKQUAD_CHAT_STREAMING=%q: got %v, want %v", tc.value, cfg.ChatStreaming, tc.want)
		}
	}
}

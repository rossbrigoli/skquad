package config

import (
	"strings"
	"testing"
)

func TestValidateTokenAuth(t *testing.T) {
	valid := func() *Config {
		return &Config{
			AuthMode:          AuthToken,
			K8sEnabled:        true,
			InternalAudience:  "api.ns.svc/internal",
			TokenAuthAudience: DefaultTokenAuthAudience,
			TokenAuthAdmins:   []string{"system:serviceaccount:ns:admin"},
		}
	}
	if err := valid().validateAuth(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	cases := map[string]struct {
		change func(*Config)
		want   string
	}{
		"no Kubernetes":     {func(c *Config) { c.K8sEnabled = false }, "SKQUAD_K8S_ENABLED"},
		"shared audience":   {func(c *Config) { c.TokenAuthAudience = c.InternalAudience }, "SKQUAD_TOKEN_AUTH_AUDIENCE"},
		"no audience":       {func(c *Config) { c.TokenAuthAudience = "" }, "SKQUAD_TOKEN_AUTH_AUDIENCE"},
		"no admins":         {func(c *Config) { c.TokenAuthAdmins = nil }, "SKQUAD_TOKEN_AUTH_ADMINS is required"},
		"short name":        {func(c *Config) { c.TokenAuthAdmins = []string{"admin"} }, "is not system:serviceaccount:"},
		"wildcard":          {func(c *Config) { c.TokenAuthAdmins = []string{"system:serviceaccount:ns:*"} }, "is not system:serviceaccount:"},
		"missing namespace": {func(c *Config) { c.TokenAuthAdmins = []string{"system:serviceaccount::admin"} }, "is not system:serviceaccount:"},
	}
	for name, tc := range cases {
		c := valid()
		tc.change(c)
		if err := c.validateAuth(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
}

func TestTokenAuthAudienceFromEnv(t *testing.T) {
	t.Setenv("SKQUAD_TOKEN_AUTH_AUDIENCE", "")
	if got := tokenAuthAudienceFromEnv(); got != DefaultTokenAuthAudience {
		t.Fatalf("default = %q", got)
	}
	t.Setenv("SKQUAD_TOKEN_AUTH_AUDIENCE", " other ")
	if got := tokenAuthAudienceFromEnv(); got != "other" {
		t.Fatalf("override = %q", got)
	}
}

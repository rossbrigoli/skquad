package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimal = `
listen: ":8080"
principals_file: /p.json
github_token_file: /t
github_owner: rossbrigoli
github_repo: k3s-cluster
components:
  tool-gateway:
    file: apps/app-skquad.yaml
    key: toolGateway
    auto_merge: true
`

func TestLoadMinimal(t *testing.T) {
	c, err := Load(write(t, minimal))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.BaseBranch != "main" {
		t.Fatalf("default base branch: %q", c.BaseBranch)
	}
	if c.Limits.MaxPerHourPerPrincipal <= 0 {
		t.Fatal("rate limit default must be positive")
	}
	comp := c.Components["tool-gateway"]
	if comp.Key != "toolGateway" || !comp.AutoMerge {
		t.Fatalf("component parsed wrong: %+v", comp)
	}
}

func TestLoadFailClosed(t *testing.T) {
	cases := map[string]string{
		"no components":     strings.Replace(minimal, `components:`, `components: {}`, 1),
		"missing token":     strings.Replace(minimal, "github_token_file: /t\n", "", 1),
		"missing repo":      strings.Replace(minimal, "github_repo: k3s-cluster\n", "", 1),
		"traversal file":    strings.Replace(minimal, "file: apps/app-skquad.yaml", "file: ../etc/passwd", 1),
		"absolute file":     strings.Replace(minimal, "file: apps/app-skquad.yaml", "file: /etc/passwd", 1),
		"bad key":           strings.Replace(minimal, "key: toolGateway", "key: \"bad key!\"", 1),
		"unknown top field": strings.Replace(minimal, "listen:", "lstien:", 1),
	}
	for name, body := range cases {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: expected failure, got success", name)
		}
	}
}

func TestValidTag(t *testing.T) {
	good := []string{"0.1.413", "sha-2b92b1c", "v1.2.3-rc1+build5", "latest"}
	bad := []string{"", "-lead", "with space", "quote\"d", strings.Repeat("x", 129), "nl\nx"}
	for _, g := range good {
		if !ValidTag(g) {
			t.Errorf("tag %q should be valid", g)
		}
	}
	for _, b := range bad {
		if ValidTag(b) {
			t.Errorf("tag %q should be invalid", b)
		}
	}
}

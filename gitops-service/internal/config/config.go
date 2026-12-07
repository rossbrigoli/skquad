// Package config loads and validates the gitops-service configuration.
//
// Fail-closed by design: the component allowlist and the principal file
// are required, there is no permissive fallback. The component→file/key
// map IS the policy: anything not listed cannot be promoted, and the
// service never touches a file it was not configured for.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

// Component is one promotable deployment component: which GitOps file
// holds its image tag and which image-key inside that file to edit.
type Component struct {
	// File is the repo-relative path (e.g. apps/app-skquad.yaml).
	File string `json:"file"`
	// Key is the image key under the file's image: block (e.g. toolGateway).
	Key string `json:"key"`
	// AutoMerge allows the service to squash-merge its own PR when it
	// is clean and mergeable. False means PR-opened + owner review.
	AutoMerge bool `json:"auto_merge"`
}

// Limits are per-principal quotas.
type Limits struct {
	MaxPerHourPerPrincipal int `json:"max_per_hour_per_principal"`
}

// Config is the full service configuration (YAML at -config path).
type Config struct {
	// Listen is the HTTP listen address, e.g. ":8080".
	Listen string `json:"listen"`
	// PrincipalsFile is the mounted JSON of per-agent principals
	// (token hashes + component allowlists). Same shape as build-service.
	PrincipalsFile string `json:"principals_file"`
	// GitHubTokenFile holds the k3s-cluster write PAT (single-line
	// file). Never returned by any API, never logged.
	GitHubTokenFile string `json:"github_token_file"`
	// GitHubOwner / GitHubRepo pin the GitOps repo. One service
	// instance serves exactly one repo — the PAT is repo-scoped.
	GitHubOwner string `json:"github_owner"`
	GitHubRepo  string `json:"github_repo"`
	// BaseBranch is the branch PRs target (default main).
	BaseBranch string `json:"base_branch"`
	// APIBaseURL overrides the GitHub API base (tests inject httptest
	// servers here). Production leaves it empty.
	APIBaseURL string `json:"api_base_url"`
	// Components is the component→policy allowlist. REQUIRED, non-empty.
	Components map[string]Component `json:"components"`
	// Limits bounds promotion rate per principal.
	Limits Limits `json:"limits"`
}

var (
	safeComponentRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	safeTagRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	safeKeyRe       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)
	safeFileRe      = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
)

// Load reads, parses (strict) and validates the config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var c Config
	if err := yaml.UnmarshalStrict(raw, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate enforces required fields and fail-closed defaults.
func (c *Config) Validate() error {
	if c.Listen == "" {
		return fmt.Errorf("config: listen is required")
	}
	if c.PrincipalsFile == "" {
		return fmt.Errorf("config: principals_file is required")
	}
	if c.GitHubTokenFile == "" {
		return fmt.Errorf("config: github_token_file is required")
	}
	if c.GitHubOwner == "" || c.GitHubRepo == "" {
		return fmt.Errorf("config: github_owner and github_repo are required")
	}
	if c.BaseBranch == "" {
		c.BaseBranch = "main"
	}
	if len(c.Components) == 0 {
		return fmt.Errorf("config: components allowlist must not be empty (default-deny)")
	}
	for name, comp := range c.Components {
		if !safeComponentRe.MatchString(name) {
			return fmt.Errorf("config: component name %q is not safe", name)
		}
		if !safeFileRe.MatchString(comp.File) || strings.Contains(comp.File, "..") || strings.HasPrefix(comp.File, "/") {
			return fmt.Errorf("config: component %q file %q must be a clean repo-relative path", name, comp.File)
		}
		if !safeKeyRe.MatchString(comp.Key) {
			return fmt.Errorf("config: component %q key %q is not a safe image key", name, comp.Key)
		}
	}
	if c.Limits.MaxPerHourPerPrincipal <= 0 {
		c.Limits.MaxPerHourPerPrincipal = 20
	}
	return nil
}

// ValidTag reports whether a release tag is safe to write into a values
// file. Digests are intentionally NOT supported in v1: the skquad chart
// pins images by tag only.
func ValidTag(tag string) bool { return safeTagRe.MatchString(tag) }

package controller

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Operator env for per-agent browser pods (S-375). The chart renders
// SKQUAD_BROWSER_NAMESPACE and _NAME_PREFIX whenever the browser namespace
// exists (cleanup), and the rest only with browserService.perAgent.enabled.
const (
	EnvBrowserNamespace      = "SKQUAD_BROWSER_NAMESPACE"
	EnvBrowserPerAgent       = "SKQUAD_BROWSER_PER_AGENT"
	EnvBrowserNamePrefix     = "SKQUAD_BROWSER_NAME_PREFIX"
	EnvBrowserServiceImage   = "SKQUAD_BROWSER_SERVICE_IMAGE"
	EnvBrowserProxyImage     = "SKQUAD_BROWSER_PROXY_IMAGE"
	EnvBrowserPullPolicy     = "SKQUAD_BROWSER_IMAGE_PULL_POLICY"
	EnvBrowserPort           = "SKQUAD_BROWSER_PORT"
	EnvBrowserProxyPort      = "SKQUAD_BROWSER_PROXY_PORT"
	EnvBrowserExecutable     = "SKQUAD_BROWSER_EXECUTABLE"
	EnvBrowserResources      = "SKQUAD_BROWSER_RESOURCES"
	EnvBrowserProxyResources = "SKQUAD_BROWSER_PROXY_RESOURCES"
	// EnvBrowserSharedProxyURL (S-376): the shared browser-proxy Service
	// URL. Set, pods have no sidecar; empty, the legacy sidecar.
	EnvBrowserSharedProxyURL = "SKQUAD_BROWSER_SHARED_PROXY_URL"
	EnvBrowserNodeSelector   = "SKQUAD_BROWSER_NODE_SELECTOR"
	EnvBrowserTolerations    = "SKQUAD_BROWSER_TOLERATIONS"
	EnvBrowserPriorityClass  = "SKQUAD_BROWSER_PRIORITY_CLASS"
	EnvBrowserRuntimeClass   = "SKQUAD_BROWSER_RUNTIME_CLASS"
	EnvBrowserMaxPerSquad    = "SKQUAD_BROWSER_MAX_PER_SQUAD"
	EnvBrowserIdleCapMinutes = "SKQUAD_BROWSER_IDLE_CAP_MINUTES"
	EnvBrowserMaxLifetimeH   = "SKQUAD_BROWSER_MAX_LIFETIME_HOURS"
	// EnvBrowserTokenKey is K (docs/browser-per-agent.md §4), from a
	// secretKeyRef marked optional: a missing Secret disables per-agent
	// create instead of crash-looping the operator.
	EnvBrowserTokenKey = "SKQUAD_BROWSER_TOKEN_KEY" // #nosec G101 -- env var name, not a credential
)

// BrowserConfigFromEnv reads the browser config. With per-agent mode off
// it returns only the namespace (cleanup still runs). With it on, any
// invalid value returns Enabled=false and the reason: per-agent create
// fails closed, cleanup keeps working, and the operator keeps running.
func BrowserConfigFromEnv(getenv func(string) string) (BrowserConfig, error) {
	cfg := BrowserConfig{Namespace: strings.TrimSpace(getenv(EnvBrowserNamespace))}
	if cfg.Namespace == "" {
		return cfg, nil
	}
	// The prefix is read even with the mode off: cleanup must find objects
	// created under a custom prefix after the flag is turned off.
	cfg.NamePrefix = strings.TrimSpace(getenv(EnvBrowserNamePrefix))
	if cfg.NamePrefix == "" {
		cfg.NamePrefix = defaultBrowserNamePrefix
	}
	var prefixErr error
	if !validBrowserNamePrefix(cfg.NamePrefix) {
		prefixErr = fmt.Errorf("%s %q does not form a DNS label with an agent id", EnvBrowserNamePrefix, cfg.NamePrefix)
		cfg.NamePrefix = defaultBrowserNamePrefix
	}
	on, _ := strconv.ParseBool(strings.TrimSpace(getenv(EnvBrowserPerAgent)))
	if !on {
		return cfg, prefixErr
	}
	if prefixErr != nil {
		return disabled(cfg, prefixErr)
	}
	cfg.ServiceImage = strings.TrimSpace(getenv(EnvBrowserServiceImage))
	cfg.ProxyImage = strings.TrimSpace(getenv(EnvBrowserProxyImage))
	if raw := strings.TrimSpace(getenv(EnvBrowserSharedProxyURL)); raw != "" {
		canonical, err := canonicalSharedProxyURL(raw)
		if err != nil {
			return disabled(cfg, err)
		}
		cfg.SharedProxyURL = canonical
	}
	cfg.PullPolicy = corev1.PullPolicy(strings.TrimSpace(getenv(EnvBrowserPullPolicy)))
	if cfg.PullPolicy == "" {
		cfg.PullPolicy = corev1.PullIfNotPresent
	}
	cfg.BrowserExecutable = strings.TrimSpace(getenv(EnvBrowserExecutable))
	cfg.PriorityClassName = strings.TrimSpace(getenv(EnvBrowserPriorityClass))
	cfg.RuntimeClassName = strings.TrimSpace(getenv(EnvBrowserRuntimeClass))
	cfg.Key = []byte(getenv(EnvBrowserTokenKey))

	if err := cfg.readSizing(getenv); err != nil {
		return disabled(cfg, err)
	}
	if err := cfg.readScheduling(getenv); err != nil {
		return disabled(cfg, err)
	}
	if err := cfg.Validate(); err != nil {
		return disabled(cfg, err)
	}
	cfg.Enabled = true
	return cfg, nil
}

// disabled keeps the namespace and name prefix (cleanup) and drops
// everything else.
// readSizing reads the ports, the per-squad cap and the lifetime limits.
func (cfg *BrowserConfig) readSizing(getenv func(string) string) error {
	var err error
	if cfg.Port, err = int32Env(getenv, EnvBrowserPort, 8090); err != nil {
		return err
	}
	if cfg.ProxyPort, err = int32Env(getenv, EnvBrowserProxyPort, 8888); err != nil {
		return err
	}
	maxPerSquad, err := int32Env(getenv, EnvBrowserMaxPerSquad, 3)
	if err != nil {
		return err
	}
	cfg.MaxPerSquad = int(maxPerSquad)
	idleCap, err := int32Env(getenv, EnvBrowserIdleCapMinutes, 15)
	if err != nil {
		return err
	}
	cfg.IdleCap = time.Duration(idleCap) * time.Minute
	lifetime, err := int32Env(getenv, EnvBrowserMaxLifetimeH, 4)
	if err != nil {
		return err
	}
	cfg.MaxLifetime = time.Duration(lifetime) * time.Hour
	return nil
}

// readScheduling reads the JSON-valued resources, node selector and
// tolerations; empty or "null" leaves a field unset.
func (cfg *BrowserConfig) readScheduling(getenv func(string) string) error {
	for _, j := range []struct {
		name string
		into any
	}{
		{EnvBrowserResources, &cfg.Resources},
		{EnvBrowserProxyResources, &cfg.ProxyResources},
		{EnvBrowserNodeSelector, &cfg.NodeSelector},
		{EnvBrowserTolerations, &cfg.Tolerations},
	} {
		raw := strings.TrimSpace(getenv(j.name))
		if raw == "" || raw == "null" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), j.into); err != nil {
			return fmt.Errorf("%s: %w", j.name, err)
		}
	}
	return nil
}

func disabled(cfg BrowserConfig, err error) (BrowserConfig, error) {
	return BrowserConfig{Namespace: cfg.Namespace, NamePrefix: cfg.NamePrefix}, fmt.Errorf("per-agent browser pods disabled: %w", err)
}

// validBrowserNamePrefix: prefix + a 36-character UUID must be a DNS-1035
// label (Service names), at most 63 characters.
func validBrowserNamePrefix(p string) bool {
	return browserPrefixPattern.MatchString(p) && len(p)+36 <= 63
}

func int32Env(getenv func(string) string, name string, def int32) (int32, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return int32(v), nil
}

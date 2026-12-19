// Package config loads tool-gateway configuration from environment variables.
// Conventions mirror control-plane/internal/config: every knob is a
// SKQUAD_TOOL_GATEWAY_* env var with a safe default.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/skquad-ai/skquad/tool-gateway/internal/boundary"
	"github.com/skquad-ai/skquad/tool-gateway/internal/cpclient"
)

// Config holds all tool-gateway settings.
type Config struct {
	// HTTP
	Addr string // SKQUAD_TOOL_GATEWAY_ADDR, default ":8080"

	// Control plane (S-359, ADR-0021). CPInternalURL is the CP's internal
	// listener (e.g. http://skquad-api-server-internal.<ns>.svc.cluster.
	// local:8081) and CPTokenFile the projected ServiceAccount token file
	// the gateway presents there as Authorization: Bearer (re-read on
	// every call). Both are REQUIRED: every /internal/v1 call goes there
	// with that token, and the shared internal token is never sent to the
	// CP. Release N+1 removed the legacy path (SKQUAD_CP_BASE_URL + shared
	// token); a leftover SKQUAD_CP_BASE_URL is ignored.
	CPInternalURL string // SKQUAD_CP_INTERNAL_URL, required
	CPTokenFile   string // SKQUAD_CP_TOKEN_FILE, required
	// ProbeAgent is the agent id used by the background reachability probe
	// against the CP policy API (SKQUAD_TOOL_GATEWAY_PROBE_AGENT). Any HTTP
	// response (even 401/404) counts as "CP reachable", except the CP's
	// internal listener refusing the gateway's workload identity for a
	// configuration reason; a transient refusal leaves readiness as it was
	// (S-359: cpclient.ClassifyIdentityRejection).
	ProbeAgent string

	// Policy cache
	PolicyTTL      time.Duration // SKQUAD_TOOL_GATEWAY_POLICY_TTL, default 30s
	PolicyProbeGap time.Duration // SKQUAD_TOOL_GATEWAY_PROBE_GAP, default 10s
	PolicyTimeout  time.Duration // SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT, default 5s

	// Kill switch (design §5.2 / plan TG-1). When false the gateway refuses
	// all non-health traffic with 503 gateway_disabled.
	Enabled bool // SKQUAD_TOOL_GATEWAY_ENABLED, default true

	// Boundary verification (fail-closed launch, design §5.2).
	// "probe" (default, S-364) = dial a canary the gateway NetworkPolicy
	// must block; ready only after BoundaryProbeRequired consecutive
	// blocked dials, unready again the moment the canary answers.
	// "static" = report the fence applied without checking (clusters
	// without NetworkPolicy enforcement only; logs a warning).
	// "none" = never applied; readiness never passes.
	BoundaryVerifier string // SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER, default "probe"
	// BoundaryCanary is one host:port, or (S-364 step 1) a comma-separated
	// list of up to boundary.MaxProbeCanaries host:port targets that must
	// ALL be blocked, e.g. the chart's dedicated fence canary on :80 and
	// :443. Normalised to "a:80,b:443" (no spaces) by Load.
	BoundaryCanary        string        // SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY, default "kubernetes.default.svc:443"
	BoundaryProbeInterval time.Duration // SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_INTERVAL, default 10s
	BoundaryProbeTimeout  time.Duration // SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_TIMEOUT, default 2s
	BoundaryProbeRequired int           // SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED, default 3

	// Audit sink. TG-1 ships the stdout structured-JSON sink; a CP/pipe
	// sink can be added behind the audit.Emitter interface later.
	AuditSink string // SKQUAD_TOOL_GATEWAY_AUDIT_SINK, default "stdout"

	// InternalToken is the gateway<->CP shared internal token. It
	// authenticates ONE direction only, CP → gateway: it is required on
	// the gateway's internal endpoints (the TG-5 slice B1 MCP enumerate
	// endpoint), presented via X-Skquad-Internal-Token or Authorization:
	// Bearer and constant-time compared. Empty disables those endpoints
	// fail-closed (503). The gateway never sends it to the CP (S-359
	// release N+1; see CPInternalURL).
	InternalToken string // SKQUAD_GATEWAY_INTERNAL_TOKEN

	// BrowserInternalToken is the gateway's internal token presented TO
	// the browser-service control plane (POST/DELETE /v1/sessions,
	// docs/tg6-browser-protocol.md §1/§6). Empty (default) disables
	// the browser driver fail-closed (denial, never unauthenticated calls).
	BrowserInternalToken string // SKQUAD_BROWSER_INTERNAL_TOKEN
	// Browser is S-375 per-agent browser routing
	// (docs/browser-per-agent.md §3.4). Zero value = off. Filled only
	// when SKQUAD_BROWSER_PER_AGENT is true.
	Browser BrowserPerAgent
	// TerminalServiceURL / TerminalServiceToken configure the TG-10
	// ssh driver (gateway → terminal-service channel). The driver is
	// registered only when BOTH are set; otherwise ssh dispatches fail
	// closed with driver_not_found.
	TerminalServiceURL   string // SKQUAD_TERMINAL_SERVICE_URL
	TerminalServiceToken string // SKQUAD_TERMINAL_INTERNAL_TOKEN
}

// BrowserPerAgent is the per-agent browser config. The keys are taken
// verbatim (not trimmed), exactly as the operator reads K, so both derive
// the same tokens. A missing or short key is not a startup error: the
// browser driver then denies browser calls (browser_unconfigured), and
// the gateway keeps serving everything else.
type BrowserPerAgent struct {
	Enabled bool // SKQUAD_BROWSER_PER_AGENT
	// InSquadNamespace: SKQUAD_BROWSER_PER_AGENT_NAMESPACE=squad (ADR-0030
	// D1), browser pods run in each agent's squad namespace. "browser" or
	// unset keeps them in Namespace; any other value fails startup.
	InSquadNamespace bool
	Namespace        string // SKQUAD_BROWSER_NAMESPACE (default skquad-browser)
	NamePrefix       string // SKQUAD_BROWSER_NAME_PREFIX (default browser-)
	Port             int    // SKQUAD_BROWSER_PORT (default 8090)
	Key              []byte // SKQUAD_BROWSER_TOKEN_KEY
	PreviousKey      []byte // SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS
}

// Load reads configuration from the process environment.
//
// Parsing is strict (S-366, S-369): a boolean or duration that is set but
// cannot be parsed, a non-positive duration, or a missing or malformed CP
// internal URL or token file fails startup with every problem listed, instead of silently falling
// back to a default. An empty or whitespace-only value means "unset" and
// takes the default.
func Load() (*Config, error) {
	var errs []error
	durationVar := func(key string, def time.Duration) time.Duration {
		d, err := envDuration(key, def)
		if err != nil {
			errs = append(errs, err)
		}
		return d
	}
	boolVar := func(key string, def bool) bool {
		b, err := envBool(key, def)
		if err != nil {
			errs = append(errs, err)
		}
		return b
	}
	intVar := func(key string, def int) int {
		n, err := envPositiveInt(key, def)
		if err != nil {
			errs = append(errs, err)
		}
		return n
	}
	cfg := &Config{
		Addr:                  envString("SKQUAD_TOOL_GATEWAY_ADDR", ":8080"),
		CPInternalURL:         strings.TrimRight(envString("SKQUAD_CP_INTERNAL_URL", ""), "/"),
		CPTokenFile:           envString("SKQUAD_CP_TOKEN_FILE", ""),
		ProbeAgent:            envString("SKQUAD_TOOL_GATEWAY_PROBE_AGENT", "probe"),
		PolicyTTL:             durationVar("SKQUAD_TOOL_GATEWAY_POLICY_TTL", 30*time.Second),
		PolicyProbeGap:        durationVar("SKQUAD_TOOL_GATEWAY_PROBE_GAP", 10*time.Second),
		PolicyTimeout:         durationVar("SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT", 5*time.Second),
		Enabled:               boolVar("SKQUAD_TOOL_GATEWAY_ENABLED", true),
		BoundaryVerifier:      envString("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER", "probe"),
		BoundaryCanary:        envString("SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "kubernetes.default.svc:443"),
		BoundaryProbeInterval: durationVar("SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_INTERVAL", 10*time.Second),
		BoundaryProbeTimeout:  durationVar("SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_TIMEOUT", 2*time.Second),
		BoundaryProbeRequired: intVar("SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED", 3),
		AuditSink:             envString("SKQUAD_TOOL_GATEWAY_AUDIT_SINK", "stdout"),
		InternalToken:         strings.TrimSpace(os.Getenv("SKQUAD_GATEWAY_INTERNAL_TOKEN")),
		BrowserInternalToken:  strings.TrimSpace(os.Getenv("SKQUAD_BROWSER_INTERNAL_TOKEN")),
		TerminalServiceURL:    strings.TrimSpace(os.Getenv("SKQUAD_TERMINAL_SERVICE_URL")),
		TerminalServiceToken:  strings.TrimSpace(os.Getenv("SKQUAD_TERMINAL_INTERNAL_TOKEN")),
	}
	if boolVar("SKQUAD_BROWSER_PER_AGENT", false) {
		cfg.Browser = BrowserPerAgent{
			Enabled:     true,
			Namespace:   envString("SKQUAD_BROWSER_NAMESPACE", "skquad-browser"),
			NamePrefix:  envString("SKQUAD_BROWSER_NAME_PREFIX", "browser-"),
			Port:        intVar("SKQUAD_BROWSER_PORT", 8090),
			Key:         []byte(os.Getenv("SKQUAD_BROWSER_TOKEN_KEY")),
			PreviousKey: []byte(os.Getenv("SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS")),
		}
	}
	if cfg.Browser.Enabled {
		switch mode := envString("SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "browser"); mode {
		case "browser":
		case "squad":
			cfg.Browser.InSquadNamespace = true
		default:
			errs = append(errs, fmt.Errorf("SKQUAD_BROWSER_PER_AGENT_NAMESPACE must be browser or squad, got %q", mode))
		}
	}
	errs = append(errs, validateCPWorkloadIdentity(cfg.CPInternalURL, cfg.CPTokenFile)...)
	switch cfg.BoundaryVerifier {
	case "probe", "static", "none":
	default:
		errs = append(errs, fmt.Errorf("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER must be one of: probe, static, none"))
	}
	if canaries, err := boundary.ParseCanaries(cfg.BoundaryCanary); err != nil {
		errs = append(errs, fmt.Errorf("SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY must be host:port or a comma-separated list of up to %d host:port: %v",
			boundary.MaxProbeCanaries, err))
	} else {
		cfg.BoundaryCanary = strings.Join(canaries, ",")
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return cfg, nil
}

// validateBaseURL requires an absolute http(s) URL with a host, so a bad
// CP URL fails startup instead of failing every policy call later
// (S-369).
func validateBaseURL(key, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s is required", key)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be an absolute http(s) URL with a host, got %q", key, raw)
	}
	return nil
}

// cpIdentityHint explains the two required CP settings in startup errors.
const cpIdentityHint = "the gateway calls the control plane's internal listener with its projected ServiceAccount token " +
	"(ADR-0021; the legacy SKQUAD_CP_BASE_URL + shared-token path was removed in release N+1). " +
	"The skquad chart renders both; set them when running the gateway outside it"

// validateCPWorkloadIdentity requires the internal CP URL and the
// projected token file, and fails startup when the token file is
// unreadable or empty (it is mounted before the container starts, so
// this is a misconfiguration, not a race). Errors never contain the
// token.
func validateCPWorkloadIdentity(internalURL, tokenFile string) []error {
	var missing []string
	if internalURL == "" {
		missing = append(missing, "SKQUAD_CP_INTERNAL_URL")
	}
	if tokenFile == "" {
		missing = append(missing, "SKQUAD_CP_TOKEN_FILE")
	}
	switch len(missing) {
	case 1:
		return []error{fmt.Errorf("%s is required: %s", missing[0], cpIdentityHint)}
	case 2:
		return []error{fmt.Errorf("%s and %s are required: %s", missing[0], missing[1], cpIdentityHint)}
	}
	var errs []error
	if err := validateBaseURL("SKQUAD_CP_INTERNAL_URL", internalURL); err != nil {
		errs = append(errs, err)
	}
	if _, err := cpclient.ReadTokenFile(tokenFile); err != nil {
		errs = append(errs, fmt.Errorf("SKQUAD_CP_TOKEN_FILE: %v", err))
	}
	return errs
}

func envString(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// envBool parses a boolean env var. Accepted (case-insensitive):
// true/false, 1/0, t/f, yes/no, y/n, on/off. Any other non-empty value is
// an error: a kill switch set to "off" must never leave the gateway
// enabled (S-366).
func envBool(key string, def bool) (bool, error) {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "":
		return def, nil
	case "true", "1", "t", "yes", "y", "on":
		return true, nil
	case "false", "0", "f", "no", "n", "off":
		return false, nil
	}
	return def, fmt.Errorf("%s: %q is not a boolean (use true/false, 1/0, yes/no or on/off)", key, v)
}

// envDuration parses a Go duration env var ("30s", "250ms"). An
// unparseable or non-positive value is an error (S-369): a zero policy
// TTL or probe gap would silently disable caching or backoff.
func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def, fmt.Errorf("%s: %q is not a duration (e.g. 30s, 250ms)", key, v)
	}
	if d <= 0 {
		return def, fmt.Errorf("%s: must be positive, got %s", key, d)
	}
	return d, nil
}

// envPositiveInt parses a positive integer env var; anything else that is
// set is an error.
func envPositiveInt(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def, fmt.Errorf("%s: must be a positive integer, got %q", key, v)
	}
	return n, nil
}

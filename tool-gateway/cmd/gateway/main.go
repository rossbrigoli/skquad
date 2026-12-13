// Command gateway runs the skquad Tool Gateway: the governed egress plane
// (docs/tool-gateway.md §5.2). TG-1 scope: skeleton pipeline, policy cache
// client, echo driver, fail-closed readiness, kill switch.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/config"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/credentials"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	browserdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/browser"
	gitdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/git"
	mcpdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/mcp"
	restdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/rest"
	sshdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/ssh"
	webdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/web"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/httpapi"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/usage"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	// S-359: where the CP clients go and how they authenticate. Workload
	// identity (ADR-0021 release N) when SKQUAD_CP_INTERNAL_URL and
	// SKQUAD_CP_TOKEN_FILE are both set (config.Load already rejected a
	// half configuration); the legacy URL + shared token otherwise.
	cp := cpclient.SelectEndpoint(cfg.CPBaseURL, cfg.InternalToken, cfg.CPInternalURL, cfg.CPTokenFile)
	logCPMode(cp, cfg.InternalToken != "")

	// Every CP client authenticates each call (internal/cpclient); driver
	// clients never do.
	policyClient := policy.NewEndpointClient(cp, cfg.PolicyTTL, cfg.PolicyTimeout)
	credsClient := credentials.NewEndpointClient(cp, cfg.PolicyTimeout)
	confirmClient := confirmation.NewEndpointClient(cp, cfg.PolicyTimeout)
	// S-269: per-resource usage reporting to the CP (best-effort).
	usageClient := usage.NewEndpointClient(cp, cfg.PolicyTimeout)

	var auditSink audit.Emitter
	switch cfg.AuditSink {
	case "stdout":
		auditSink = audit.NewStdoutEmitter(os.Stdout)
	default:
		log.Fatalf("unknown audit sink %q (TG-1 supports: stdout)", cfg.AuditSink)
	}

	enabled := &atomic.Bool{}
	enabled.Store(cfg.Enabled)

	// S-364: fail-closed fence proof. An unknown kind or a bad probe
	// setting stops startup rather than falling back to "applied".
	verifier, err := boundary.NewVerifier(boundary.Options{
		Kind: cfg.BoundaryVerifier,
		Probe: boundary.ProbeOptions{
			Canary:          cfg.BoundaryCanary,
			Interval:        cfg.BoundaryProbeInterval,
			DialTimeout:     cfg.BoundaryProbeTimeout,
			RequiredBlocked: cfg.BoundaryProbeRequired,
		},
	})
	if err != nil {
		log.Fatalf("boundary: %v", err)
	}

	srv := httpapi.New(httpapi.Deps{
		Policy:       policyClient,
		PolicyClient: policyClient,
		Boundary:     verifier,
		Audit:        auditSink,
		Enabled:      enabled,
		Drivers:      buildDrivers(cfg, auditSink, confirmClient, credsClient),
		StreamDrivers: map[string]drivers.StreamingDriver{
			"git": gitdriver.New(credsClient),
		},
		InternalToken: cfg.InternalToken,
		Confirmation:  confirmClient,
		Usage:         usageClient,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Keep the readiness signal fresh: gateway is NOT ready until the CP
	// policy path has answered at least once (fail-closed launch, §5.2).
	httpapi.StartProbeLoop(ctx, policyClient, cfg.ProbeAgent, cfg.PolicyProbeGap)
	// S-364: the probe verifier re-checks the egress fence in the
	// background; readiness reads its cached result.
	if r, ok := verifier.(boundary.Runner); ok {
		go r.Run(ctx)
	}

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Printf("tool-gateway listening on %s (enabled=%t, cp=%s, cp_workload_identity=%t, boundary=%s, canary=%s)",
		cfg.Addr, cfg.Enabled, cp.BaseURL, cp.WorkloadIdentity, cfg.BoundaryVerifier, cfg.BoundaryCanary)
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server: %v", err)
	}
}

// logCPMode states how the gateway authenticates to the CP and warns
// about what stops working without the shared internal token.
func logCPMode(cp cpclient.Endpoint, haveSharedToken bool) {
	switch {
	case cp.WorkloadIdentity && !haveSharedToken:
		log.Printf("control plane: workload identity (projected ServiceAccount token) to %s. "+
			"WARNING: SKQUAD_GATEWAY_INTERNAL_TOKEN is not set, so the gateway's own internal "+
			"endpoints (MCP enumerate, called by the control plane) are disabled.", cp.BaseURL)
	case cp.WorkloadIdentity:
		log.Printf("control plane: workload identity (projected ServiceAccount token) to %s; "+
			"the shared internal token is not sent to the control plane", cp.BaseURL)
	case !haveSharedToken:
		// S-359: do not crash (installs mid-transition would break), but
		// say loudly what stops working.
		log.Printf("WARNING: SKQUAD_GATEWAY_INTERNAL_TOKEN is not set: calls to the control plane's " +
			"/internal/v1 API (policy, credentials, confirmation, resource-usage) are sent without " +
			"X-Skquad-Internal-Token and are refused by the control plane; " +
			"the gateway's own internal endpoints (MCP enumerate) are also disabled. " +
			"Set toolGateway.internalToken or toolGateway.internalTokenSecret.name in the chart.")
	default:
		log.Printf("control plane: legacy shared internal token to %s", cp.BaseURL)
	}
}

// newBrowserDriver builds the TG-6 browser driver, in per-agent mode
// when configured (S-375). An unusable per-agent config is logged (never
// the key) and the driver denies browser calls instead of falling back
// to the shared Service.
func newBrowserDriver(cfg *config.Config) *browserdriver.Driver {
	b := cfg.Browser
	d := browserdriver.NewWithPerAgent(cfg.BrowserInternalToken, browserdriver.PerAgentConfig{
		Enabled:     b.Enabled,
		Namespace:   b.Namespace,
		NamePrefix:  b.NamePrefix,
		Port:        b.Port,
		Key:         b.Key,
		PreviousKey: b.PreviousKey,
	})
	if err := d.PerAgentError(); err != nil {
		log.Printf("WARNING: per-agent browser routing disabled, browser calls are denied: %v", err)
	}
	return d
}

// buildDrivers assembles the driver registry. The TG-10 ssh driver is
// registered only when the terminal-service URL + token are both
// configured; otherwise ssh resource dispatch fails closed with
// driver_not_found (never an unauthenticated/unaudited SSH path).
func buildDrivers(cfg *config.Config, em audit.Emitter, conf *confirmation.Client, creds *credentials.Client) map[string]drivers.Driver {
	d := map[string]drivers.Driver{
		"echo":    drivers.Echo{},
		"web":     webdriver.New(),
		"rest":    restdriver.New(creds),
		"mcp":     mcpdriver.New(creds),
		"browser": newBrowserDriver(cfg),
	}
	if cfg.TerminalServiceURL != "" && cfg.TerminalServiceToken != "" {
		d["ssh"] = sshdriver.New(cfg.TerminalServiceURL, cfg.TerminalServiceToken, em, conf, creds)
	}
	return d
}

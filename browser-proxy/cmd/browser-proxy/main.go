// Command browser-proxy is the shared egress forward-proxy, deployed as
// http-proxy (docs/tg6-browser-protocol.md §5, ADR-0029). It runs as a
// shared Deployment in its own namespace (S-376, ADR-0029 D7); Chromium
// points at it via --proxy-server, and agents via HTTPS_PROXY.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/rest"

	"github.com/rossbrigoli/skquad/browser-proxy/internal/callers"
	"github.com/rossbrigoli/skquad/browser-proxy/internal/proxy"
	"github.com/rossbrigoli/skquad/shared/netguard"
)

// callerRulesEnv turns on per-caller rules (ADR-0029): "on" or "off".
// Off (the default) keeps the browser-only behaviour. Any other value is
// an error, so a typo never silently runs the proxy without rules.
const callerRulesEnv = "CALLER_RULES"

// cacheSyncTimeout bounds the start-up wait for the pod and squad caches.
// It stays under the liveness probe window (3 x 15 s), so a proxy that
// cannot fill its caches exits with this error rather than being killed.
const cacheSyncTimeout = 30 * time.Second

func callerRules(ctx context.Context) (proxy.CallerRules, error) {
	switch v := os.Getenv(callerRulesEnv); v {
	case "", "off":
		return nil, nil
	case "on":
		cfg, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("caller rules need the in-cluster API: %w", err)
		}
		idx := callers.NewIndex()
		if err := callers.Start(ctx, cfg, idx, cacheSyncTimeout); err != nil {
			return nil, err
		}
		return idx, nil
	default:
		return nil, fmt.Errorf("%s=%q: want on or off", callerRulesEnv, v)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("browser-proxy: %v", err)
	}
}

func run() error {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8888"
	}
	logger := log.New(os.Stdout, "", 0)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	rules, err := callerRules(ctx)
	if err != nil {
		return err
	}
	// Strict public-only floor: loopback/RFC1918/CGNAT/link-local/
	// metadata/IPv6-ULA are all denied at dial time with IP pinning.
	p := proxy.New(proxy.Config{Guard: &netguard.Guard{}, Logger: logger, Callers: rules})

	addr := ":" + port
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("browser-proxy listening on %s (strict netguard floor, ports 80/443, caller rules %t)", addr, rules != nil)
	return proxy.Serve(ctx, proxy.NewServer(addr, p), ln, p, proxy.ShutdownConfig{}, logger)
}

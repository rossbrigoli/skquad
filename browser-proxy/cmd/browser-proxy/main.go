// Command browser-proxy is the TG-6 browser egress forward-proxy
// (docs/tg6-browser-protocol.md §5). It runs as a shared Deployment in the
// browser namespace (or, on older charts, as a sidecar beside
// browser-service); Chromium points at it via --proxy-server.
package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/rossbrigoli/skquad/browser-proxy/internal/proxy"
	"github.com/rossbrigoli/skquad/shared/netguard"
)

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
	// Strict public-only floor: loopback/RFC1918/CGNAT/link-local/
	// metadata/IPv6-ULA are all denied at dial time with IP pinning.
	p := proxy.New(proxy.Config{Guard: &netguard.Guard{}, Logger: logger})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	addr := ":" + port
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("browser-proxy listening on %s (strict netguard floor, ports 80/443)", addr)
	return proxy.Serve(ctx, proxy.NewServer(addr, p), ln, p, proxy.ShutdownConfig{}, logger)
}

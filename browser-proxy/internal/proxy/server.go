package proxy

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"time"
)

// Server timeouts. There is deliberately no ReadTimeout or WriteTimeout:
// CONNECT tunnels are hijacked and long-lived, and pipe() sets its own
// per-read and per-write idle deadlines.
const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 64 << 10
)

// ShutdownConfig sets the graceful-stop sequence after SIGTERM.
type ShutdownConfig struct {
	// Delay keeps serving with /readyz failing, so the Service stops
	// sending new connections before the listener closes. Default 5s.
	Delay time.Duration
	// Drain is how long open requests and tunnels may finish after the
	// listener closes. Default 25s. Keep Delay+Drain below the pod's
	// terminationGracePeriodSeconds.
	Drain time.Duration
}

func (c ShutdownConfig) withDefaults() ShutdownConfig {
	if c.Delay <= 0 {
		c.Delay = 5 * time.Second
	}
	if c.Drain <= 0 {
		c.Drain = 25 * time.Second
	}
	return c
}

// NewServer wraps p in an http.Server with header and idle timeouts.
func NewServer(addr string, p *Proxy) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           p,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// Serve runs srv on ln until ctx is cancelled, then stops gracefully:
// readiness fails, after Delay the listener closes and in-flight plain
// requests finish, and open tunnels get until the Drain deadline before
// they are closed. It returns the error that stopped the server, or nil
// after a clean shutdown.
func Serve(ctx context.Context, srv *http.Server, ln net.Listener, p *Proxy, cfg ShutdownConfig, logger *log.Logger) error {
	cfg = cfg.withDefaults()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	// Readiness fails now; tunnels and requests are still served until
	// the listener closes after Delay.
	p.SetNotReady()
	logger.Printf("browser-proxy: draining (tunnels=%d)", p.ActiveTunnels())
	select {
	case <-time.After(cfg.Delay):
	case err := <-errc:
		return err
	}

	drainCtx, cancel := context.WithTimeout(context.Background(), cfg.Drain)
	defer cancel()
	// Shutdown closes the listener and waits for plain requests; tunnels
	// are hijacked, so DrainTunnels (which refuses new ones from here on)
	// waits for those in parallel.
	drained := make(chan int, 1)
	go func() { drained <- p.DrainTunnels(drainCtx) }()
	shutErr := srv.Shutdown(drainCtx)
	if closed := <-drained; closed > 0 {
		logger.Printf("browser-proxy: closed %d tunnels at the drain deadline", closed)
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if shutErr != nil && !errors.Is(shutErr, context.DeadlineExceeded) {
		return shutErr
	}
	logger.Printf("browser-proxy: stopped")
	return nil
}

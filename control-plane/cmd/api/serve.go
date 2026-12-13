package main

// S-359 (ADR-0021 release N): the control plane serves three listeners
// (public :8080, internal :8081, metrics :9091). They start together and
// shut down together: a signal, or any listener failing, gracefully
// stops all of them.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// shutdownTimeout bounds the graceful drain of every listener. It stays
// below the default 30s pod terminationGracePeriodSeconds.
const shutdownTimeout = 20 * time.Second

// listener is one named HTTP server.
type listener struct {
	name    string
	addr    string
	handler http.Handler
}

// newHTTPServer applies the settings every listener shares.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:    addr,
		Handler: h,
		// S-359 PR-1: bound slow-header (slowloris) clients. Bodies are
		// already capped per handler; long-lived streaming responses are
		// unaffected (this only times the request header read).
		ReadHeaderTimeout: readHeaderTimeout,
	}
}

// boundServer is a server with its listening socket already open.
type boundServer struct {
	name string
	srv  *http.Server
	ln   net.Listener
}

// bindAll opens every listener's socket up front so a port clash fails
// startup before anything serves. On error, sockets opened so far are
// closed.
func bindAll(ls []listener) ([]boundServer, error) {
	out := make([]boundServer, 0, len(ls))
	for _, l := range ls {
		ln, err := net.Listen("tcp", l.addr)
		if err != nil {
			for _, b := range out {
				_ = b.ln.Close()
			}
			return nil, fmt.Errorf("listen %s (%s): %w", l.name, l.addr, err)
		}
		out = append(out, boundServer{name: l.name, srv: newHTTPServer(l.addr, l.handler), ln: ln})
	}
	return out, nil
}

// serveAll serves every bound server until ctx is cancelled or one of
// them fails, then shuts all of them down gracefully (bounded by
// timeout). It returns the first serve error, or nil on a clean stop.
func serveAll(ctx context.Context, servers []boundServer, timeout time.Duration) error {
	errc := make(chan error, len(servers))
	var wg sync.WaitGroup
	for _, b := range servers {
		wg.Add(1)
		go func(b boundServer) {
			defer wg.Done()
			slog.Info("listener serving", "listener", b.name, "addr", b.ln.Addr().String())
			if err := b.srv.Serve(b.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("serve %s: %w", b.name, err)
			}
		}(b)
	}

	var serveErr error
	select {
	case <-ctx.Done():
		slog.Info("shutting down listeners", "reason", context.Cause(ctx))
	case serveErr = <-errc:
		slog.Error("listener failed; shutting down the others", "error", serveErr)
	}

	// Shut every listener down at once: each stops accepting at the same
	// moment and gets the whole drain window, so a slow in-flight request
	// on one listener cannot keep another one accepting or eat its drain
	// time.
	shutCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var shutWG sync.WaitGroup
	for _, b := range servers {
		shutWG.Add(1)
		go func(b boundServer) {
			defer shutWG.Done()
			if err := b.srv.Shutdown(shutCtx); err != nil {
				slog.Warn("listener shutdown", "listener", b.name, "error", err)
			}
		}(b)
	}
	shutWG.Wait()
	wg.Wait()
	return serveErr
}

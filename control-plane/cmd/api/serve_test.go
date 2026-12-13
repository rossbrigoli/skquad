package main

// S-359 (ADR-0021 release N): the three listeners start together and
// shut down together.

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func textHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
}

func get(t *testing.T, addr string) string {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/") //nolint:noctx // local test server
	if err != nil {
		t.Fatalf("GET %s: %v", addr, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestServeAllStartsEveryListenerAndShutsDownOnCancel(t *testing.T) {
	servers, err := bindAll([]listener{
		{name: "public", addr: "127.0.0.1:0", handler: textHandler("public")},
		{name: "internal", addr: "127.0.0.1:0", handler: textHandler("internal")},
		{name: "metrics", addr: "127.0.0.1:0", handler: textHandler("metrics")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range servers {
		if b.srv.ReadHeaderTimeout != readHeaderTimeout {
			t.Fatalf("%s ReadHeaderTimeout = %s, want %s", b.name, b.srv.ReadHeaderTimeout, readHeaderTimeout)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveAll(ctx, servers, 5*time.Second) }()

	for _, b := range servers {
		if got := get(t, b.ln.Addr().String()); got != b.name {
			t.Fatalf("%s answered %q", b.name, got)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveAll = %v, want nil on a clean stop", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serveAll did not return after cancel")
	}
	for _, b := range servers {
		if c, err := net.DialTimeout("tcp", b.ln.Addr().String(), time.Second); err == nil {
			_ = c.Close()
			t.Fatalf("%s still accepts connections after shutdown", b.name)
		}
	}
}

func TestServeAllStopsEveryListenerWhenOneFails(t *testing.T) {
	servers, err := bindAll([]listener{
		{name: "public", addr: "127.0.0.1:0", handler: textHandler("public")},
		{name: "internal", addr: "127.0.0.1:0", handler: textHandler("internal")},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Closing a socket under a running server makes its Serve fail.
	broken := servers[1]
	done := make(chan error, 1)
	go func() { done <- serveAll(context.Background(), servers, 5*time.Second) }()
	_ = get(t, servers[0].ln.Addr().String())
	_ = broken.ln.Close()

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "serve internal") {
			t.Fatalf("serveAll = %v, want the internal listener's error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serveAll did not return after a listener failed")
	}
	if c, err := net.DialTimeout("tcp", servers[0].ln.Addr().String(), time.Second); err == nil {
		_ = c.Close()
		t.Fatal("public listener still accepts connections after another listener failed")
	}
}

func TestBindAllFailsOnPortClashAndReleasesSockets(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()

	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	firstAddr := first.Addr().String()
	_ = first.Close()

	_, err = bindAll([]listener{
		{name: "public", addr: firstAddr, handler: textHandler("x")},
		{name: "internal", addr: taken.Addr().String(), handler: textHandler("y")},
	})
	if err == nil || !strings.Contains(err.Error(), "listen internal") {
		t.Fatalf("bindAll = %v, want a listen error for internal", err)
	}
	// The first socket must have been released.
	ln, err := net.Listen("tcp", firstAddr)
	if err != nil {
		t.Fatalf("socket %s not released after bind failure: %v", firstAddr, err)
	}
	_ = ln.Close()
}

// A slow in-flight request on one listener must not keep the others
// accepting: every listener stops accepting at once and drains in
// parallel.
func TestServeAllShutsDownListenersConcurrently(t *testing.T) {
	inFlight, release := make(chan struct{}), make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
		_, _ = io.WriteString(w, "public")
	})
	servers, err := bindAll([]listener{
		{name: "public", addr: "127.0.0.1:0", handler: slow},
		{name: "internal", addr: "127.0.0.1:0", handler: textHandler("internal")},
		{name: "metrics", addr: "127.0.0.1:0", handler: textHandler("metrics")},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveAll(ctx, servers, 10*time.Second) }()

	publicResp := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + servers[0].ln.Addr().String() + "/") //nolint:noctx // local test server
		if err != nil {
			publicResp <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		publicResp <- string(b)
	}()
	<-inFlight
	cancel()

	// While the public request is still in flight, the internal and
	// metrics listeners must stop accepting.
	for _, b := range servers[1:] {
		addr := b.ln.Addr().String()
		deadline := time.Now().Add(3 * time.Second)
		for {
			c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
			if err != nil {
				break
			}
			_ = c.Close()
			if time.Now().After(deadline) {
				close(release)
				t.Fatalf("%s still accepts connections while another listener drains", b.name)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	close(release)
	if got := <-publicResp; got != "public" {
		t.Fatalf("in-flight public request answered %q, want it drained", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveAll = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serveAll did not return")
	}
}

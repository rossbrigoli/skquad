package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/shared/netguard"
)

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(b)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func rawRequest(t *testing.T, addr, req string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, req)
	return readStatusLine(t, bufio.NewReader(c))
}

func TestHealthzOriginFormNoAudit(t *testing.T) {
	var buf bytes.Buffer
	res := &stubResolver{answers: map[string][]string{}, calls: map[string]int{}}
	srv := newProxyServer(t, &netguard.Guard{}, res, nil, &buf)
	addr := srv.Listener.Addr().String()

	if s := rawRequest(t, addr, "GET /healthz HTTP/1.1\r\nHost: proxy\r\n\r\n"); !strings.Contains(s, "200") {
		t.Fatalf("healthz: want 200, got %q", s)
	}
	if s := rawRequest(t, addr, "GET /readyz HTTP/1.1\r\nHost: proxy\r\n\r\n"); !strings.Contains(s, "200") {
		t.Fatalf("readyz: want 200, got %q", s)
	}
	if buf.Len() != 0 {
		t.Fatalf("health probes must not write audit lines, got %q", buf.String())
	}
}

func TestHealthOtherMethodsAndPathsStillDenied(t *testing.T) {
	var buf bytes.Buffer
	res := &stubResolver{answers: map[string][]string{}, calls: map[string]int{}}
	srv := newProxyServer(t, &netguard.Guard{}, res, nil, &buf)
	addr := srv.Listener.Addr().String()

	if s := rawRequest(t, addr, "POST /healthz HTTP/1.1\r\nHost: proxy\r\nContent-Length: 0\r\n\r\n"); !strings.Contains(s, "400") {
		t.Fatalf("POST /healthz: want 400, got %q", s)
	}
	if s := rawRequest(t, addr, "GET /metrics HTTP/1.1\r\nHost: proxy\r\n\r\n"); !strings.Contains(s, "400") {
		t.Fatalf("GET /metrics: want 400, got %q", s)
	}
}

func TestHealthzAbsoluteFormIsProxied(t *testing.T) {
	// "GET http://host/healthz" is a proxy request for another host and
	// must go through the guard, not the health carve-out.
	var buf bytes.Buffer
	res := &stubResolver{answers: map[string][]string{"internal.test": {"10.0.0.5"}}, calls: map[string]int{}}
	srv := newProxyServer(t, &netguard.Guard{}, res, nil, &buf)

	s := rawRequest(t, srv.Listener.Addr().String(), "GET http://internal.test/healthz HTTP/1.1\r\nHost: internal.test\r\n\r\n")
	if !strings.Contains(s, "403") {
		t.Fatalf("want 403 from the guard, got %q", s)
	}
	if !strings.Contains(buf.String(), "target=internal.test") || !strings.Contains(buf.String(), "allowed=f") {
		t.Fatalf("want a denial audit line, got %q", buf.String())
	}
}

func TestReadyzFailsWhileDraining(t *testing.T) {
	var buf bytes.Buffer
	p := New(Config{Logger: log.New(&buf, "", 0)})
	p.SetNotReady()
	srv := NewServer("", p)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	addr := ln.Addr().String()
	if s := rawRequest(t, addr, "GET /readyz HTTP/1.1\r\nHost: proxy\r\n\r\n"); !strings.Contains(s, "503") {
		t.Fatalf("readyz while draining: want 503, got %q", s)
	}
	if s := rawRequest(t, addr, "GET /healthz HTTP/1.1\r\nHost: proxy\r\n\r\n"); !strings.Contains(s, "200") {
		t.Fatalf("healthz while draining: want 200, got %q", s)
	}
}

func TestAuditRecordsClient(t *testing.T) {
	var buf bytes.Buffer
	res := &stubResolver{answers: map[string][]string{"evil.test": {"127.0.0.1"}}, calls: map[string]int{}}
	srv := newProxyServer(t, &netguard.Guard{}, res, nil, &buf)

	rawRequest(t, srv.Listener.Addr().String(), "CONNECT evil.test:443 HTTP/1.1\r\nHost: evil.test:443\r\n\r\n")
	if !strings.Contains(buf.String(), " client=127.0.0.1 target=evil.test ") {
		t.Fatalf("audit line must carry the client IP without its port: %q", buf.String())
	}
}

func TestClientHost(t *testing.T) {
	cases := map[string]string{
		"10.42.0.7:51234": "10.42.0.7",
		"[fd00::1]:443":   "fd00::1",
		"no-port":         "no-port",
	}
	for in, want := range cases {
		if got := clientHost(in); got != want {
			t.Errorf("clientHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// openTunnel connects through the proxy at addr to the echo server and
// returns the client side of an established tunnel.
func openTunnel(t *testing.T, addr string, echoPort int) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "CONNECT ok.test:%d HTTP/1.1\r\nHost: ok.test:%d\r\n\r\n", echoPort, echoPort)
	r := bufio.NewReader(c)
	if s := readStatusLine(t, r); !strings.Contains(s, "200") {
		t.Fatalf("tunnel: want 200, got %q", s)
	}
	drainHeaders(t, r)
	return c, r
}

func echoProxy(t *testing.T, copyIdle time.Duration) (*Proxy, *syncBuffer, int) {
	t.Helper()
	echoPort := startEcho(t)
	buf := &syncBuffer{}
	res := &stubResolver{answers: map[string][]string{"ok.test": {"127.0.0.1"}}, calls: map[string]int{}}
	p := New(Config{
		Guard: &netguard.Guard{AllowPrivate: true}, Resolver: res,
		AllowedPorts: []int{echoPort}, Logger: log.New(buf, "", 0), CopyIdle: copyIdle,
	})
	return p, buf, echoPort
}

func serveProxy(t *testing.T, p *Proxy) string {
	t.Helper()
	srv := NewServer("", p)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func waitTunnels(t *testing.T, p *Proxy, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for p.ActiveTunnels() != want {
		if time.Now().After(deadline) {
			t.Fatalf("active tunnels = %d, want %d", p.ActiveTunnels(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTunnelHalfCloseEndsPromptly(t *testing.T) {
	// With a long idle timeout, a client that half-closes must still see
	// the tunnel end once the upstream finishes, instead of waiting for
	// the idle deadline.
	p, _, echoPort := echoProxy(t, 30*time.Second)
	addr := serveProxy(t, p)
	c, r := openTunnel(t, addr, echoPort)

	if _, err := c.Write([]byte("bye")); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	done := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	select {
	case b := <-done:
		if string(b) != "bye" {
			t.Fatalf("echo after half-close: got %q", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel did not end after the client half-closed")
	}
	waitTunnels(t, p, 0)
}

func TestDrainTunnelsClosesAtDeadline(t *testing.T) {
	p, _, echoPort := echoProxy(t, 30*time.Second)
	addr := serveProxy(t, p)
	c, r := openTunnel(t, addr, echoPort)
	waitTunnels(t, p, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if n := p.DrainTunnels(ctx); n != 1 {
		t.Fatalf("DrainTunnels closed %d tunnels, want 1", n)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := r.ReadByte(); err == nil {
		t.Fatal("tunnel still open after the drain deadline")
	}
	waitTunnels(t, p, 0)
}

func TestDrainTunnelsReturnsWhenIdle(t *testing.T) {
	p, _, echoPort := echoProxy(t, 30*time.Second)
	addr := serveProxy(t, p)
	c, _ := openTunnel(t, addr, echoPort)
	waitTunnels(t, p, 1)

	go func() {
		time.Sleep(50 * time.Millisecond)
		c.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if n := p.DrainTunnels(ctx); n != 0 {
		t.Fatalf("DrainTunnels closed %d tunnels, want 0 (the tunnel ended on its own)", n)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("DrainTunnels waited for the deadline although the tunnel ended")
	}
}

func TestNewTunnelRefusedOnceClosing(t *testing.T) {
	p, buf, echoPort := echoProxy(t, 30*time.Second)
	addr := serveProxy(t, p)
	if n := p.DrainTunnels(context.Background()); n != 0 {
		t.Fatalf("no tunnels were open, DrainTunnels closed %d", n)
	}

	s := rawRequest(t, addr, fmt.Sprintf("CONNECT ok.test:%d HTTP/1.1\r\nHost: ok.test:%d\r\n\r\n", echoPort, echoPort))
	if !strings.Contains(s, "503") {
		t.Fatalf("want 503 while draining, got %q", s)
	}
	if !strings.Contains(buf.String(), "allowed=f reason=draining") {
		t.Fatalf("want a draining audit line, got %q", buf.String())
	}
	if p.ActiveTunnels() != 0 {
		t.Fatalf("refused tunnel was tracked")
	}
}

func TestNewServerTimeouts(t *testing.T) {
	srv := NewServer(":8888", New(Config{}))
	if srv.ReadHeaderTimeout != readHeaderTimeout || srv.IdleTimeout != idleTimeout || srv.MaxHeaderBytes != maxHeaderBytes {
		t.Fatalf("unexpected server limits: %+v", srv)
	}
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Fatal("ReadTimeout/WriteTimeout would cut long-lived tunnels")
	}
}

func TestServeGracefulShutdown(t *testing.T) {
	p, _, echoPort := echoProxy(t, 30*time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- Serve(ctx, NewServer("", p), ln, p,
			ShutdownConfig{Delay: 300 * time.Millisecond, Drain: 300 * time.Millisecond}, log.New(logs, "", 0))
	}()

	c, r := openTunnel(t, addr, echoPort)
	waitTunnels(t, p, 1)
	cancel()

	// During the delay the listener still accepts, but readiness fails.
	time.Sleep(50 * time.Millisecond)
	if s := rawRequest(t, addr, "GET /readyz HTTP/1.1\r\nHost: proxy\r\n\r\n"); !strings.Contains(s, "503") {
		t.Fatalf("readyz during shutdown delay: want 503, got %q", s)
	}

	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after shutdown")
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := r.ReadByte(); err == nil {
		t.Fatal("tunnel survived the drain deadline")
	}
	if !strings.Contains(logs.String(), "closed 1 tunnels at the drain deadline") {
		t.Fatalf("missing drain log: %q", logs.String())
	}
	if _, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
		t.Fatal("listener still accepting after shutdown")
	}
}

func TestServeReturnsListenerError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	p := New(Config{})
	err = Serve(context.Background(), NewServer("", p), ln, p, ShutdownConfig{}, log.New(io.Discard, "", 0))
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("want the listener error, got %v", err)
	}
}

func TestShutdownConfigDefaults(t *testing.T) {
	c := ShutdownConfig{}.withDefaults()
	if c.Delay != 5*time.Second || c.Drain != 25*time.Second {
		t.Fatalf("defaults: %+v", c)
	}
	c = ShutdownConfig{Delay: time.Second, Drain: 2 * time.Second}.withDefaults()
	if c.Delay != time.Second || c.Drain != 2*time.Second {
		t.Fatalf("explicit values overridden: %+v", c)
	}
}

// Review fix: during the shutdown Delay the Service may still route new
// connections here, so tunnels must still be accepted while /readyz fails.
func TestServeAcceptsTunnelsDuringDelay(t *testing.T) {
	p, _, echoPort := echoProxy(t, 30*time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- Serve(ctx, NewServer("", p), ln, p,
			ShutdownConfig{Delay: time.Second, Drain: 200 * time.Millisecond}, log.New(io.Discard, "", 0))
	}()
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for !p.notReady.Load() {
		if time.Now().After(deadline) {
			t.Fatal("Serve did not mark the proxy not ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c, r := openTunnel(t, ln.Addr().String(), echoPort)
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(r, b); err != nil || string(b) != "ping" {
		t.Fatalf("tunnel opened during the delay does not work: %q %v", b, err)
	}
	if err := <-errc; err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// startStreamer accepts one connection and writes a byte every tick for
// total, reading nothing. It reports whether it saw EOF from the proxy
// while still streaming.
func startStreamer(t *testing.T, tick, total time.Duration) (int, <-chan bool) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cut := make(chan bool, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		eof := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, c)
			close(eof)
		}()
		end := time.Now().Add(total)
		for time.Now().Before(end) {
			select {
			case <-eof:
				cut <- true
				return
			case <-time.After(tick):
			}
			if _, err := c.Write([]byte{'x'}); err != nil {
				cut <- true
				return
			}
		}
		cut <- false
	}()
	return ln.Addr().(*net.TCPAddr).Port, cut
}

// Review fix: a one-way stream longer than the idle timeout (a download,
// SSE) is not cut while bytes flow, even though the client sends nothing.
func TestOneWayStreamOutlivesIdleTimeout(t *testing.T) {
	port, cut := startStreamer(t, 20*time.Millisecond, time.Second)
	res := &stubResolver{answers: map[string][]string{"ok.test": {"127.0.0.1"}}, calls: map[string]int{}}
	p := New(Config{Guard: &netguard.Guard{AllowPrivate: true}, Resolver: res, AllowedPorts: []int{port},
		Logger: log.New(io.Discard, "", 0), CopyIdle: 200 * time.Millisecond})
	c, r := openTunnel(t, serveProxy(t, p), port)
	_ = c

	n := 0
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, err := r.ReadByte(); err != nil {
			break
		}
		n++
	}
	if <-cut {
		t.Fatal("the proxy ended the upstream side of a live one-way stream")
	}
	if n < 30 {
		t.Fatalf("client received only %d bytes of the stream", n)
	}
}

// A tunnel where neither side sends anything is closed after the idle
// timeout.
func TestIdleTunnelClosed(t *testing.T) {
	p, _, echoPort := echoProxy(t, 150*time.Millisecond)
	c, r := openTunnel(t, serveProxy(t, p), echoPort)
	waitTunnels(t, p, 1)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	start := time.Now()
	if _, err := r.ReadByte(); err == nil {
		t.Fatal("idle tunnel delivered data")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("idle tunnel was not closed near the idle timeout")
	}
	waitTunnels(t, p, 0)
}

// S-376 architecture review: origin-form requests must never be proxied,
// whatever the Host header says; only the two health paths answer.
func TestSmuggledOriginFormNotProxied(t *testing.T) {
	var buf bytes.Buffer
	res := &stubResolver{answers: map[string][]string{"evil.test": {"93.184.216.34"}}, calls: map[string]int{}}
	srv := newProxyServer(t, &netguard.Guard{}, res, nil, &buf)
	addr := srv.Listener.Addr().String()

	for _, req := range []string{
		"GET //evil.test/x HTTP/1.1\r\nHost: evil.test\r\n\r\n",
		"GET /x HTTP/1.1\r\nHost: evil.test:80\r\n\r\n",
		"HEAD /healthz HTTP/1.1\r\nHost: evil.test\r\n\r\n",
	} {
		if s := rawRequest(t, addr, req); !strings.Contains(s, "400") {
			t.Fatalf("%q: want 400, got %q", strings.SplitN(req, "\r", 2)[0], s)
		}
	}
	if s := rawRequest(t, addr, "GET /healthz HTTP/1.1\r\nHost: evil.test:80\r\n\r\n"); !strings.Contains(s, "200") {
		t.Fatalf("healthz with a foreign Host: want the local 200, got %q", s)
	}
	if res.count("evil.test") != 0 {
		t.Fatal("an origin-form request reached the resolver")
	}
}

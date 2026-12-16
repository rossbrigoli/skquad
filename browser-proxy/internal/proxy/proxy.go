// Package proxy implements the TG-6 browser egress forward-proxy
// (docs/tg6-browser-protocol.md §5). Browser pods reach the internet only
// through it: Chromium is launched with --proxy-server=<proxy URL> and
// every connection is checked through the shared netguard SSRF floor
// with dial-time IP pinning.
//
// Deployment: one shared Deployment (http-proxy) behind a ClusterIP
// Service in its own namespace (S-376, ADR-0027, ADR-0029 D7; the per-pod
// sidecar of earlier releases was removed in S-433). There is no
// authentication: NetworkPolicy lets only browser pods (and, with agent
// egress on, agent pods) reach the proxy port, and the audit
// line records the client address so a connection can be traced to a
// browser pod.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rossbrigoli/skquad/browser-proxy/internal/callers"
	"github.com/rossbrigoli/skquad/shared/netguard"
)

// CallerRules decides what the caller at clientIP may reach (ADR-0029
// D2). *callers.Index implements it.
type CallerRules interface {
	Decide(clientIP, host string) callers.Decision
}

// Config wires a Proxy. Guard is required; everything else has
// production-sane defaults.
type Config struct {
	Guard        *netguard.Guard
	Resolver     netguard.Resolver // nil → system resolver (tests inject stubs)
	DialTimeout  time.Duration     // default 10s
	CopyIdle     time.Duration     // default 120s per-direction idle
	AllowedPorts []int             // default {80, 443}
	Logger       *log.Logger       // nil → log.Default()
	// Callers, when set, decides per connection by who is calling
	// (ADR-0029): browsers any public host, agents their squad's hosts,
	// anyone else refused. nil keeps the browser-only behaviour: every
	// caller the network policy admits may reach any public host.
	Callers CallerRules
}

// Proxy is an http.Handler speaking forward-proxy HTTP: CONNECT tunnels
// plus absolute-URI plain requests, all guard-pinned. It also answers the
// origin-form health paths /healthz and /readyz for kubelet probes.
type Proxy struct {
	dialer       netguard.Dialer
	transport    *http.Transport
	dialTimeout  time.Duration
	copyIdle     time.Duration
	allowedPorts map[int]bool
	logger       *log.Logger
	callers      CallerRules

	notReady atomic.Bool // /readyz fails (SIGTERM received)
	mu       sync.Mutex
	closing  bool                  // under mu: new tunnels are refused
	tunnels  map[net.Conn]struct{} // hijacked client conns of open tunnels
	idle     chan struct{}         // closed and replaced as tunnels drop to 0
}

// New builds a Proxy from config.
func New(cfg Config) *Proxy {
	if cfg.Guard == nil {
		cfg.Guard = &netguard.Guard{} // strict public-only
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	if cfg.CopyIdle <= 0 {
		cfg.CopyIdle = 120 * time.Second
	}
	ports := map[int]bool{}
	for _, p := range cfg.AllowedPorts {
		ports[p] = true
	}
	if len(ports) == 0 {
		ports = map[int]bool{80: true, 443: true}
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	d := netguard.Dialer{Guard: cfg.Guard, Timeout: cfg.DialTimeout, Resolver: cfg.Resolver}
	return &Proxy{
		dialer: d,
		// Upstream keep-alives are off: the proxy is shared by every
		// agent's browser, and a pooled upstream connection would be
		// reused across agents. Plain HTTP is rare (most traffic is
		// CONNECT), so the cost is small.
		transport: &http.Transport{
			DialContext:         d.DialContext,
			TLSHandshakeTimeout: cfg.DialTimeout,
			DisableKeepAlives:   true,
		},
		dialTimeout:  cfg.DialTimeout,
		copyIdle:     cfg.CopyIdle,
		allowedPorts: ports,
		logger:       cfg.Logger,
		callers:      cfg.Callers,
		tunnels:      map[net.Conn]struct{}{},
		idle:         closedChan(),
	}
}

func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// ServeHTTP routes health probes, CONNECT and plain proxy requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.serveHealth(w, r) {
		return
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handlePlain(w, r)
}

// serveHealth answers origin-form GET /healthz (liveness) and /readyz
// (readiness, 503 after SetNotReady). Only origin-form requests match: an
// absolute-form "GET http://x/healthz" is a proxy request and goes
// through the guard like any other. Health requests write no audit line.
func (p *Proxy) serveHealth(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Scheme != "" || r.URL.Host != "" {
		return false
	}
	switch r.URL.Path {
	case "/healthz":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	case "/readyz":
		if p.notReady.Load() {
			http.Error(w, "draining", http.StatusServiceUnavailable)
			return true
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	default:
		return false
	}
	return true
}

// clientHost is the client's IP without the port: the browser pod that
// opened the connection.
func clientHost(remoteAddr string) string {
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return h
	}
	return remoteAddr
}

// audit writes one structured line per connection decision. Never
// contains payloads, headers, or credentials. who carries the caller
// fields when caller rules are on ("" otherwise).
func (p *Proxy) audit(client, who, target, ip string, port int, allowed bool, reason string) {
	flag := "f"
	if allowed {
		flag = "t"
	}
	p.logger.Printf("ts=%s client=%s%s target=%s ip=%s port=%d allowed=%s reason=%s",
		time.Now().UTC().Format(time.RFC3339), client, who, target, ip, port, flag, reason)
}

// carried is the bytes a connection or request moved: up is client to
// upstream, down is upstream to client (ADR-0029 D4).
type carried struct{ up, down int64 }

// auditDone writes the line for a connection or request that has ended,
// with the bytes it carried.
func (p *Proxy) auditDone(client, who, target, ip string, port int, reason string, bytes carried) {
	p.logger.Printf("ts=%s client=%s%s target=%s ip=%s port=%d allowed=t reason=%s bytes_up=%d bytes_down=%d",
		time.Now().UTC().Format(time.RFC3339), client, who, target, ip, port, reason, bytes.up, bytes.down)
}

// checkCaller applies the caller rules. It returns the audit fields for
// the caller and whether the connection may go on; when it may not, it
// has written the audit line and the 403.
func (p *Proxy) checkCaller(w http.ResponseWriter, client, host string, port int) (string, bool) {
	if p.callers == nil {
		return "", true
	}
	d := p.callers.Decide(client, host)
	who := fmt.Sprintf(" role=%s squad=%s agent=%s ns=%s pod=%s", dash(d.Role), dash(d.Squad), dash(d.Agent), dash(d.Namespace), dash(d.Pod))
	if !d.Allowed {
		p.audit(client, who, host, "", port, false, d.Reason)
		http.Error(w, "destination not allowed for this caller", http.StatusForbidden)
		return who, false
	}
	return who, true
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	client := clientHost(r.RemoteAddr)
	who := ""
	host, portStr, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" {
		p.audit(client, who, r.Host, "", 0, false, "malformed_target")
		http.Error(w, "malformed CONNECT target", http.StatusBadRequest)
		return
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		p.audit(client, who, r.Host, "", 0, false, "malformed_port")
		http.Error(w, "malformed port", http.StatusBadRequest)
		return
	}
	if !p.allowedPorts[port] {
		p.audit(client, who, host, "", port, false, "port_denied")
		http.Error(w, "port not allowed", http.StatusForbidden)
		return
	}
	who, ok := p.checkCaller(w, client, host, port)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), p.dialTimeout)
	conn, err := p.dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, portStr))
	if err != nil {
		cancel()
		p.audit(client, who, host, "", port, false, "ssrf_blocked_or_unreachable")
		http.Error(w, "destination blocked", http.StatusForbidden)
		return
	}
	defer conn.Close()
	defer cancel()

	hj, ok := w.(http.Hijacker)
	if !ok {
		p.audit(client, who, host, conn.RemoteAddr().String(), port, false, "hijack_unsupported")
		http.Error(w, "proxy cannot hijack", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hj.Hijack()
	if err != nil {
		p.audit(client, who, host, conn.RemoteAddr().String(), port, false, "hijack_failed")
		return
	}
	defer clientConn.Close()
	// The server may have left a deadline on the hijacked conn; the
	// tunnel manages its own per-read and per-write deadlines.
	_ = clientConn.SetDeadline(time.Time{})

	if !p.track(clientConn) {
		// Closing: refuse new tunnels so shutdown can finish.
		p.audit(client, who, host, conn.RemoteAddr().String(), port, false, "draining")
		_, _ = clientConn.Write([]byte("HTTP/1.1 503 Service Unavailable\r\nConnection: close\r\n\r\n"))
		return
	}
	defer p.untrack(clientConn)

	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	p.audit(client, who, host, conn.RemoteAddr().String(), port, true, "connected")
	up, down := p.pipe(clientConn, conn)
	p.auditDone(client, who, host, conn.RemoteAddr().String(), port, "closed", carried{up, down})
}

// track registers an open tunnel. It returns false once DrainTunnels has
// started.
func (p *Proxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return false
	}
	if len(p.tunnels) == 0 {
		p.idle = make(chan struct{})
	}
	p.tunnels[c] = struct{}{}
	return true
}

func (p *Proxy) untrack(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.tunnels[c]; !ok {
		return
	}
	delete(p.tunnels, c)
	if len(p.tunnels) == 0 {
		close(p.idle)
	}
}

// ActiveTunnels reports the number of open CONNECT tunnels.
func (p *Proxy) ActiveTunnels() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tunnels)
}

// SetNotReady makes /readyz fail. The proxy keeps accepting tunnels and
// requests: the Service may still route to it until endpoints converge.
func (p *Proxy) SetNotReady() {
	p.notReady.Store(true)
}

// DrainTunnels refuses new tunnels, waits for open ones to finish until
// ctx is done, then closes the ones still open. http.Server.Shutdown does
// not track hijacked connections, so this is the tunnel half of a
// graceful stop. It returns the number of tunnels it had to close.
func (p *Proxy) DrainTunnels(ctx context.Context) int {
	p.SetNotReady()
	p.mu.Lock()
	p.closing = true
	idle := p.idle
	p.mu.Unlock()
	select {
	case <-idle:
		return 0
	case <-ctx.Done():
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.tunnels)
	for c := range p.tunnels {
		_ = c.Close()
	}
	return n
}

// handlePlain forwards absolute-URI plain HTTP requests
// (GET http://host/path over the proxy connection).
func (p *Proxy) handlePlain(w http.ResponseWriter, r *http.Request) {
	client := clientHost(r.RemoteAddr)
	who := ""
	if r.URL.Scheme != "http" {
		p.audit(client, who, r.URL.Host, "", 0, false, "scheme_denied")
		http.Error(w, "proxy handles absolute-http requests only", http.StatusBadRequest)
		return
	}
	port := 80
	if ps := r.URL.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil || n <= 0 || n > 65535 {
			p.audit(client, who, r.URL.Host, "", 0, false, "malformed_port")
			http.Error(w, "malformed port", http.StatusBadRequest)
			return
		}
		port = n
	}
	if !p.allowedPorts[port] {
		p.audit(client, who, r.URL.Hostname(), "", port, false, "port_denied")
		http.Error(w, "port not allowed", http.StatusForbidden)
		return
	}
	who, ok := p.checkCaller(w, client, r.URL.Hostname(), port)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), p.dialTimeout+p.copyIdle)
	defer cancel()

	// Count the request body. http.NoBody stays as it is, so a request
	// without a body is still sent without one.
	body := r.Body
	var upBody *countingReader
	if body != nil && body != http.NoBody {
		upBody = &countingReader{r: body}
		body = upBody
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL.String(), body) // #nosec G704 -- forward proxy by design; every dial goes through the netguard SSRF guard with dial-time IP pinning
	if err != nil {
		p.audit(client, who, r.URL.Host, "", port, false, "request_build_failed")
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	copyForwardHeaders(req.Header, r.Header)

	resp, err := p.transport.RoundTrip(req)
	if err != nil {
		p.audit(client, who, r.URL.Hostname(), "", port, false, "ssrf_blocked_or_unreachable")
		http.Error(w, "destination blocked", http.StatusForbidden)
		return
	}
	defer resp.Body.Close()

	copyForwardHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	down, _ := io.Copy(w, resp.Body)
	p.auditDone(client, who, r.URL.Hostname(), "", port, "forwarded", carried{upBody.count(), down})
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.ReadCloser
	n atomic.Int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

func (c *countingReader) Close() error { return c.r.Close() }

// count is the bytes read so far; 0 for a nil reader (no request body).
func (c *countingReader) count() int64 {
	if c == nil {
		return 0
	}
	return c.n.Load()
}

// hopByHop lists connection-scoped headers that must not be forwarded in
// either direction (RFC 7230 §6.1) plus Proxy-* auth headers.
var hopByHop = map[string]bool{
	"Connection": true, "Proxy-Connection": true, "Keep-Alive": true,
	"Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

func copyForwardHeaders(dst, src http.Header) {
	for k, vs := range src {
		if hopByHop[http.CanonicalHeaderKey(k)] {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// pipe copies bytes both directions until both are done.
//
// Idleness is per tunnel, not per direction: a one-way stream (a long
// download, SSE, a slow upload) keeps the tunnel alive while the other
// direction is silent. The tunnel is closed once neither direction has
// moved a byte for copyIdle, or when a write stalls that long. A clean EOF
// from one side half-closes the other side, so the peer sees the end of
// the stream and the remaining direction finishes on its own.
//
// It returns the bytes copied client to upstream (up) and upstream to
// client (down), for the audit line.
func (p *Proxy) pipe(client net.Conn, upstream net.Conn) (up, down int64) {
	act := &activity{}
	act.touch()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n, err := copyWithIdle(upstream, client, p.copyIdle, act)
		up = n
		endDirection(err, upstream, client)
	}()
	go func() {
		defer wg.Done()
		n, err := copyWithIdle(client, upstream, p.copyIdle, act)
		down = n
		endDirection(err, client, upstream)
	}()
	wg.Wait()
	return up, down
}

// activity is the time of the last byte moved in either direction.
type activity struct{ last atomic.Int64 }

func (a *activity) touch() { a.last.Store(time.Now().UnixNano()) }

func (a *activity) idleFor() time.Duration {
	return time.Since(time.Unix(0, a.last.Load()))
}

// endDirection half-closes dst after a clean EOF. After an idle timeout
// or an error it closes both conns, which also ends the other direction.
func endDirection(err error, dst, src net.Conn) {
	if err == nil {
		closeWrite(dst)
		return
	}
	_ = dst.Close()
	_ = src.Close()
}

// closeWrite half-closes c when it supports it, and closes it otherwise.
func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// copyWithIdle copies src to dst and returns the bytes written. The
// error is nil on a clean EOF from src, and set when the tunnel has been idle for idle (in both
// directions), a write stalls for idle, or either side fails.
func copyWithIdle(dst net.Conn, src net.Conn, idle time.Duration, act *activity) (int64, error) {
	buf := make([]byte, 32*1024)
	var total int64
	for {
		if err := src.SetReadDeadline(time.Now().Add(idle)); err != nil {
			return total, err
		}
		n, err := src.Read(buf)
		if n > 0 {
			act.touch()
			if derr := dst.SetWriteDeadline(time.Now().Add(idle)); derr != nil {
				return total, derr
			}
			w, werr := dst.Write(buf[:n])
			total += int64(w)
			if werr != nil {
				return total, werr
			}
			act.touch()
		}
		switch {
		case err == nil:
		case errors.Is(err, io.EOF):
			return total, nil
		case errors.Is(err, os.ErrDeadlineExceeded) && act.idleFor() < idle:
			// This direction is quiet but the other one is not.
		default:
			return total, err
		}
	}
}

package proxy

// ADR-0029 PR 1: the proxy applies caller rules before it dials.

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/browser-proxy/internal/callers"
	"github.com/rossbrigoli/skquad/shared/netguard"
)

// stubRules answers every connection with one decision and records the
// host it was asked about.
type stubRules struct {
	d     callers.Decision
	hosts chan string
}

func (s *stubRules) Decide(_, host string) callers.Decision {
	s.hosts <- host
	return s.d
}

func newRulesProxy(t *testing.T, rules CallerRules, res *stubResolver, ports []int, buf *syncBuffer) *httptest.Server {
	t.Helper()
	p := New(Config{Guard: &netguard.Guard{AllowPrivate: true}, Resolver: res, AllowedPorts: ports,
		Logger: log.New(buf, "", 0), CopyIdle: 2 * time.Second, Callers: rules})
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

func TestConnectRefusedByCallerRulesNeverDials(t *testing.T) {
	echoPort := startEcho(t)
	var buf syncBuffer
	res := &stubResolver{answers: map[string][]string{"npm.test": {"127.0.0.1"}}, calls: map[string]int{}}
	rules := &stubRules{d: callers.Decision{Reason: callers.ReasonHostNotAllowed, Role: callers.RoleAgent, Squad: "sq1", Agent: "ag1", Namespace: "squad-sq1", Pod: "agent-1"}, hosts: make(chan string, 1)}
	srv := newRulesProxy(t, rules, res, []int{echoPort}, &buf)

	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT npm.test:%d HTTP/1.1\r\nHost: npm.test:%d\r\n\r\n", echoPort, echoPort)
	status := readStatusLine(t, bufio.NewReader(c))
	if !strings.Contains(status, "403") {
		t.Fatalf("want 403, got %q", status)
	}
	if got := <-rules.hosts; got != "npm.test" {
		t.Fatalf("rules asked about %q, want npm.test", got)
	}
	if res.count("npm.test") != 0 {
		t.Fatal("a refused caller must not cause a DNS lookup or dial")
	}
	line := buf.String()
	for _, want := range []string{"role=agent", "squad=sq1", "agent=ag1", "ns=squad-sq1", "pod=agent-1", "allowed=f", "reason=host_not_allowed"} {
		if !strings.Contains(line, want) {
			t.Fatalf("audit line %q lacks %q", line, want)
		}
	}
}

func TestConnectAllowedByCallerRulesAuditsCaller(t *testing.T) {
	echoPort := startEcho(t)
	var buf syncBuffer
	res := &stubResolver{answers: map[string][]string{"ok.test": {"127.0.0.1"}}, calls: map[string]int{}}
	rules := &stubRules{d: callers.Decision{Allowed: true, Reason: callers.ReasonBrowser, Role: callers.RoleBrowser, Agent: "ag2"}, hosts: make(chan string, 1)}
	srv := newRulesProxy(t, rules, res, []int{echoPort}, &buf)

	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT ok.test:%d HTTP/1.1\r\nHost: ok.test:%d\r\n\r\n", echoPort, echoPort)
	r := bufio.NewReader(c)
	if status := readStatusLine(t, r); !strings.Contains(status, "200") {
		t.Fatalf("want 200, got %q", status)
	}
	drainHeaders(t, r)
	_ = c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(buf.String(), "reason=connected") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if line := buf.String(); !strings.Contains(line, "role=browser") || !strings.Contains(line, "agent=ag2") || !strings.Contains(line, "allowed=t reason=connected") {
		t.Fatalf("audit line %q", line)
	}
}

func TestPlainRefusedByCallerRules(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a refused caller must not reach the target")
	}))
	defer target.Close()
	port := target.Listener.Addr().(*net.TCPAddr).Port
	var buf syncBuffer
	res := &stubResolver{answers: map[string][]string{"plain.test": {"127.0.0.1"}}, calls: map[string]int{}}
	rules := &stubRules{d: callers.Decision{Reason: callers.ReasonUnknownCaller}, hosts: make(chan string, 1)}
	srv := newRulesProxy(t, rules, res, []int{port}, &buf)

	proxyURL := srv.URL
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://plain.test:%d/x", port), nil)
	tr := &http.Transport{Proxy: func(*http.Request) (*urlType, error) { return parseURL(proxyURL) }}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if !strings.Contains(buf.String(), "role=- squad=- agent=- ns=- pod=- target=plain.test") || !strings.Contains(buf.String(), "reason=unknown_caller") {
		t.Fatalf("audit line %q", buf.String())
	}
}

type urlType = url.URL

func parseURL(s string) (*url.URL, error) { return url.Parse(s) }

func waitForLine(t *testing.T, buf *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(buf.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("audit lacks %q: %s", want, buf.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ADR-0029 D4: a tunnel's closing line carries the bytes in each direction.
func TestConnectClosedLineCountsBytes(t *testing.T) {
	echoPort := startEcho(t)
	var buf syncBuffer
	res := &stubResolver{answers: map[string][]string{"ok.test": {"127.0.0.1"}}, calls: map[string]int{}}
	srv := newRulesProxy(t, nil, res, []int{echoPort}, &buf)

	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT ok.test:%d HTTP/1.1\r\nHost: ok.test:%d\r\n\r\n", echoPort, echoPort)
	r := bufio.NewReader(c)
	if status := readStatusLine(t, r); !strings.Contains(status, "200") {
		t.Fatalf("want 200, got %q", status)
	}
	drainHeaders(t, r)
	if _, err := c.Write([]byte("hello-tunnel")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 12)
	if _, err := io.ReadFull(r, got); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	waitForLine(t, &buf, "allowed=t reason=closed bytes_up=12 bytes_down=12")
}

// A plain request's line carries the request and response body bytes, and
// a request without a body is still forwarded without one.
func TestPlainForwardedLineCountsBytes(t *testing.T) {
	var sawChunked, sawBody atomicBool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if len(r.TransferEncoding) > 0 && r.Method == http.MethodGet {
			sawChunked.set()
		}
		if r.Method == http.MethodGet && len(b) > 0 {
			sawBody.set()
		}
		_, _ = w.Write([]byte("hello"))
	}))
	defer target.Close()
	port := target.Listener.Addr().(*net.TCPAddr).Port
	var buf syncBuffer
	res := &stubResolver{answers: map[string][]string{"plain.test": {"127.0.0.1"}}, calls: map[string]int{}}
	srv := newRulesProxy(t, nil, res, []int{port}, &buf)
	tr := &http.Transport{Proxy: func(*http.Request) (*urlType, error) { return parseURL(srv.URL) }}
	defer tr.CloseIdleConnections()

	send := func(method, body string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, fmt.Sprintf("http://plain.test:%d/x", port), rd)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	send(http.MethodPost, "abcdefg")
	waitForLine(t, &buf, "allowed=t reason=forwarded bytes_up=7 bytes_down=5")
	send(http.MethodGet, "")
	waitForLine(t, &buf, "allowed=t reason=forwarded bytes_up=0 bytes_down=5")
	if sawChunked.get() || sawBody.get() {
		t.Fatal("a GET without a body reached the target with one")
	}
}

type atomicBool struct{ v atomic.Bool }

func (a *atomicBool) set()      { a.v.Store(true) }
func (a *atomicBool) get() bool { return a.v.Load() }

package proxy

// ADR-0029 PR 1: the proxy applies caller rules before it dials.

import (
	"bufio"
	"bytes"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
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

// lockedBuf is an audit sink the test can read while the proxy writes.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newRulesProxy(t *testing.T, rules CallerRules, res *stubResolver, ports []int, buf *lockedBuf) *httptest.Server {
	t.Helper()
	p := New(Config{Guard: &netguard.Guard{AllowPrivate: true}, Resolver: res, AllowedPorts: ports,
		Logger: log.New(buf, "", 0), CopyIdle: 2 * time.Second, Callers: rules})
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

func TestConnectRefusedByCallerRulesNeverDials(t *testing.T) {
	echoPort := startEcho(t)
	var buf lockedBuf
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
	var buf lockedBuf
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
	var buf lockedBuf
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

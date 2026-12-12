package boundary

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var _ Verifier = (*ProbeVerifier)(nil)
var _ Runner = (*ProbeVerifier)(nil)

// fakeClock is a manually advanced clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// scriptedDial returns the queued results in order (the last one
// repeats). A nil error means "connected".
type scriptedDial struct {
	mu      sync.Mutex
	results []error
	calls   int
	addrs   []string
}

func (s *scriptedDial) dial(_ context.Context, network, address string) (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addrs = append(s.addrs, network+" "+address)
	i := s.calls
	if i >= len(s.results) {
		i = len(s.results) - 1
	}
	s.calls++
	if err := s.results[i]; err != nil {
		return nil, err
	}
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, nil
}

func (s *scriptedDial) set(errs ...error) {
	s.mu.Lock()
	s.results, s.calls = errs, 0
	s.mu.Unlock()
}

var (
	errTimeout   = &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	errRefused   = &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	errHostUnrch = &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
	errNetUnrch  = &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}
	errDNS       = &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "kubernetes.default.svc", IsNotFound: true}}
	errWeird     = errors.New("something else")
)

func newTestProbe(t *testing.T, d *scriptedDial, clk *fakeClock) *ProbeVerifier {
	t.Helper()
	p, err := NewProbeVerifier(ProbeOptions{
		Canary:          "kubernetes.default.svc:443",
		Interval:        10 * time.Second,
		FastInterval:    time.Millisecond,
		DialTimeout:     time.Second,
		RequiredBlocked: 3,
		Dial:            d.dial,
		Now:             clk.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func applied(p *ProbeVerifier) bool { return p.Verify(context.Background()).Applied }

func TestProbeNotAppliedBeforeFirstProbe(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	p := newTestProbe(t, &scriptedDial{results: []error{errTimeout}}, clk)
	fs := p.Verify(context.Background())
	if fs.Applied || fs.Verifier != "probe" {
		t.Fatalf("before any probe: %+v", fs)
	}
	if !strings.Contains(fs.Note, "probe not run yet") {
		t.Fatalf("note: %q", fs.Note)
	}
}

func TestProbeConfirmsAfterRequiredConsecutiveBlocked(t *testing.T) {
	for name, blockErr := range map[string]error{
		"timeout": errTimeout, "refused": errRefused,
		"host unreachable": errHostUnrch, "network unreachable": errNetUnrch,
		"context deadline": fmt.Errorf("dial: %w", context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
			d := &scriptedDial{results: []error{blockErr}}
			p := newTestProbe(t, d, clk)
			ctx := context.Background()
			p.ProbeOnce(ctx)
			p.ProbeOnce(ctx)
			if applied(p) {
				t.Fatal("2 of 3 blocked dials must not confirm the fence")
			}
			p.ProbeOnce(ctx)
			fs := p.Verify(ctx)
			if !fs.Applied {
				t.Fatalf("3 blocked dials must confirm: %+v", fs)
			}
			if !strings.Contains(fs.Note, "blocked ("+name+")") && name != "context deadline" {
				t.Fatalf("note should name the outcome %q: %q", name, fs.Note)
			}
			if d.addrs[0] != "tcp kubernetes.default.svc:443" {
				t.Fatalf("dialled %q", d.addrs[0])
			}
		})
	}
}

func TestProbeReachableRevokesImmediatelyAndResetsStreak(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	d := &scriptedDial{results: []error{errTimeout}}
	p := newTestProbe(t, d, clk)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		p.ProbeOnce(ctx)
	}
	if !applied(p) {
		t.Fatal("setup: fence should be confirmed")
	}

	// The fence disappears (canary answers): not ready at once.
	d.set(nil)
	p.ProbeOnce(ctx)
	fs := p.Verify(ctx)
	if fs.Applied || !strings.Contains(fs.Note, "REACHABLE") {
		t.Fatalf("reachable canary must revoke the fence: %+v", fs)
	}

	// It takes a full fresh streak to confirm again.
	d.set(errTimeout)
	p.ProbeOnce(ctx)
	p.ProbeOnce(ctx)
	if applied(p) {
		t.Fatal("streak must restart after a reachable dial")
	}
	p.ProbeOnce(ctx)
	if !applied(p) {
		t.Fatal("3 fresh blocked dials must reconfirm")
	}
}

func TestProbeReachableInsideStreakResets(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	d := &scriptedDial{results: []error{errTimeout, errTimeout, nil, errTimeout, errTimeout}}
	p := newTestProbe(t, d, clk)
	for i := 0; i < 5; i++ {
		p.ProbeOnce(context.Background())
	}
	if applied(p) {
		t.Fatal("blocked, blocked, reachable, blocked, blocked must not confirm")
	}
}

func TestProbeInconclusiveLeavesStateUnchanged(t *testing.T) {
	for name, e := range map[string]error{"dns": errDNS, "other": errWeird} {
		t.Run(name, func(t *testing.T) {
			clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
			d := &scriptedDial{results: []error{e}}
			p := newTestProbe(t, d, clk)
			ctx := context.Background()

			// Never confirms on inconclusive results alone.
			for i := 0; i < 10; i++ {
				p.ProbeOnce(ctx)
			}
			if applied(p) {
				t.Fatal("inconclusive dials must not confirm the fence")
			}

			// Interleaved: inconclusive neither counts nor resets.
			d.set(errTimeout, errTimeout, e, errTimeout)
			for i := 0; i < 4; i++ {
				p.ProbeOnce(ctx)
			}
			if !applied(p) {
				t.Fatal("blocked, blocked, inconclusive, blocked must confirm (3 blocked)")
			}

			// Once confirmed, an inconclusive result keeps it confirmed.
			d.set(e)
			p.ProbeOnce(ctx)
			fs := p.Verify(ctx)
			if !fs.Applied || !strings.Contains(fs.Note, "inconclusive") {
				t.Fatalf("inconclusive must leave a confirmed fence confirmed: %+v", fs)
			}
		})
	}
}

func TestProbeStaleResultFailsClosed(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	d := &scriptedDial{results: []error{errTimeout}}
	p := newTestProbe(t, d, clk)
	for i := 0; i < 3; i++ {
		p.ProbeOnce(context.Background())
	}
	clk.advance(p.staleAfter())
	if !applied(p) {
		t.Fatal("exactly staleAfter old is still trusted")
	}
	clk.advance(time.Second)
	fs := p.Verify(context.Background())
	if fs.Applied || !strings.Contains(fs.Note, "fence unconfirmed") {
		t.Fatalf("a stale probe result must not confirm the fence: %+v", fs)
	}
	// A fresh probe restores it (the streak is still intact).
	p.ProbeOnce(context.Background())
	if !applied(p) {
		t.Fatal("fresh blocked dial should restore the confirmed state")
	}
}

// S-364 follow-up: inconclusive results must not keep a confirmed fence
// fresh forever. Staleness is measured from the last conclusive result.
func TestProbeLongInconclusiveRunFailsClosed(t *testing.T) {
	for name, e := range map[string]error{"dns": errDNS, "other": errWeird} {
		t.Run(name, func(t *testing.T) {
			clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
			d := &scriptedDial{results: []error{errTimeout}}
			p := newTestProbe(t, d, clk)
			ctx := context.Background()
			for i := 0; i < 3; i++ {
				p.ProbeOnce(ctx)
			}
			if !applied(p) {
				t.Fatal("setup: fence should be confirmed")
			}

			// Inconclusive probes every Interval. Within staleAfter of the
			// last blocked dial the confirmed state holds.
			d.set(e)
			stale := p.staleAfter() // 3*10s + 1s = 31s
			for elapsed := 10 * time.Second; elapsed <= stale; elapsed += 10 * time.Second {
				clk.advance(10 * time.Second)
				p.ProbeOnce(ctx)
				if !applied(p) {
					t.Fatalf("inconclusive %s after the last blocked dial (< staleAfter %s) must keep the fence confirmed", elapsed, stale)
				}
			}

			// The next inconclusive probe lands past staleAfter: fail closed,
			// even though every probe was fresh.
			clk.advance(10 * time.Second)
			p.ProbeOnce(ctx)
			fs := p.Verify(ctx)
			if fs.Applied {
				t.Fatalf("40s of inconclusive results (> %s) must read as not applied: %+v", stale, fs)
			}
			for _, want := range []string{"inconclusive for 40s", "last error:", "fence unconfirmed"} {
				if !strings.Contains(fs.Note, want) {
					t.Fatalf("note %q should contain %q", fs.Note, want)
				}
			}
			// The Run loop keeps the steady interval (no fast DNS hammering)
			// and the state stays unconfirmed while inconclusive persists.
			for i := 0; i < 5; i++ {
				clk.advance(10 * time.Second)
				p.ProbeOnce(ctx)
				if applied(p) {
					t.Fatal("a continuing inconclusive run must stay unconfirmed")
				}
			}

			// A fence removed during the outage is caught by the first
			// conclusive probe.
			d.set(nil)
			p.ProbeOnce(ctx)
			if fs := p.Verify(ctx); fs.Applied || !strings.Contains(fs.Note, "REACHABLE") {
				t.Fatalf("reachable canary after the outage must revoke: %+v", fs)
			}

			// A fresh blocked streak reconfirms.
			d.set(errTimeout)
			for i := 0; i < 3; i++ {
				p.ProbeOnce(ctx)
			}
			if !applied(p) {
				t.Fatal("3 fresh blocked dials must reconfirm")
			}
		})
	}
}

func TestProbeInconclusiveThenBlockedRestores(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	d := &scriptedDial{results: []error{errTimeout}}
	p := newTestProbe(t, d, clk)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		p.ProbeOnce(ctx)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	d.set(errDNS)
	for i := 0; i < 5; i++ {
		clk.advance(10 * time.Second)
		p.ProbeOnce(ctx)
	}
	if applied(p) {
		t.Fatal("50s inconclusive must be unconfirmed")
	}
	if n := strings.Count(logs.String(), "egress fence UNCONFIRMED"); n != 1 {
		t.Fatalf("want exactly one UNCONFIRMED log for the episode, got %d:\n%s", n, logs.String())
	}
	// The fence is still there: one conclusive blocked dial refreshes the
	// timestamp and the intact streak confirms again.
	d.set(errTimeout)
	p.ProbeOnce(ctx)
	if fs := p.Verify(ctx); !fs.Applied || !strings.Contains(fs.Note, "blocked (timeout)") {
		t.Fatalf("a blocked dial after the outage should restore: %+v", fs)
	}
	if !strings.Contains(logs.String(), "egress fence re-confirmed") {
		t.Fatalf("the end of the UNCONFIRMED episode must be logged:\n%s", logs.String())
	}
	// Later blocked dials don't repeat it.
	p.ProbeOnce(ctx)
	if n := strings.Count(logs.String(), "re-confirmed"); n != 1 {
		t.Fatalf("re-confirmed should be logged once, got %d", n)
	}
}

func TestProbeStalledLoopNote(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	d := &scriptedDial{results: []error{errTimeout, errTimeout, errTimeout, errDNS}}
	p := newTestProbe(t, d, clk)
	for i := 0; i < 4; i++ {
		p.ProbeOnce(context.Background())
	}
	// The latest probe was inconclusive, but the loop then stalled: the
	// note must blame the stall, not the canary.
	clk.advance(time.Minute)
	fs := p.Verify(context.Background())
	if fs.Applied || !strings.Contains(fs.Note, "last conclusive probe 1m0s ago") {
		t.Fatalf("stalled loop: %+v", fs)
	}
}

// Verify is called on every tool dispatch, so it must never dial.
func TestProbeVerifyNeverDials(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	d := &scriptedDial{results: []error{errTimeout}}
	p := newTestProbe(t, d, clk)
	for i := 0; i < 100; i++ {
		_ = p.Verify(context.Background())
	}
	if d.calls != 0 {
		t.Fatalf("Verify dialled %d times", d.calls)
	}
}

func TestProbeCallerCancelDoesNotChangeState(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := &scriptedDial{results: []error{context.Canceled}}
	p := newTestProbe(t, d, clk)
	for i := 0; i < 5; i++ {
		p.ProbeOnce(ctx)
	}
	fs := p.Verify(context.Background())
	if fs.Applied || !strings.Contains(fs.Note, "probe not run yet") {
		t.Fatalf("shutdown cancellation must not count: %+v", fs)
	}
}

func TestProbeRealDial(t *testing.T) {
	// A listening port is reachable.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	p, err := NewProbeVerifier(ProbeOptions{Canary: ln.Addr().String(), DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	p.ProbeOnce(context.Background())
	if fs := p.Verify(context.Background()); fs.Applied || !strings.Contains(fs.Note, "REACHABLE") {
		t.Fatalf("open port must read as reachable: %+v", fs)
	}

	// A closed port is refused, which counts as blocked.
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln2.Addr().String()
	_ = ln2.Close()
	p2, err := NewProbeVerifier(ProbeOptions{Canary: closed, DialTimeout: time.Second, RequiredBlocked: 1})
	if err != nil {
		t.Fatal(err)
	}
	p2.ProbeOnce(context.Background())
	if fs := p2.Verify(context.Background()); !fs.Applied || !strings.Contains(fs.Note, "refused") {
		t.Fatalf("closed port must read as blocked (refused): %+v", fs)
	}
}

func TestProbeRunConfirmsFastThenStops(t *testing.T) {
	d := &scriptedDial{results: []error{errTimeout}}
	p, err := NewProbeVerifier(ProbeOptions{
		Canary: "kubernetes.default.svc:443", Interval: time.Hour, FastInterval: time.Millisecond,
		DialTimeout: time.Second, RequiredBlocked: 3, Dial: d.dial,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()

	deadline := time.Now().Add(5 * time.Second)
	for !applied(p) {
		if time.Now().After(deadline) {
			t.Fatal("Run did not confirm the fence with fast probing")
		}
		time.Sleep(time.Millisecond)
	}
	// Concurrent readers while Run is live (run with -race).
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = p.Verify(context.Background()) }()
	}
	wg.Wait()

	// After confirmation it waits the steady Interval (1h), so the dial
	// count stays put.
	d.mu.Lock()
	n := d.calls
	d.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	d.mu.Lock()
	n2 := d.calls
	d.mu.Unlock()
	if n2 != n {
		t.Fatalf("steady state should not re-dial within the interval: %d -> %d", n, n2)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop on context cancel")
	}
}

func TestNewProbeVerifierValidation(t *testing.T) {
	bad := []ProbeOptions{
		{Canary: "no-port"},
		{Canary: "host:"},
		{Canary: ":"},
		{Interval: -time.Second},
		{FastInterval: -1},
		{DialTimeout: -1},
		{RequiredBlocked: -1},
	}
	for i, o := range bad {
		if _, err := NewProbeVerifier(o); err == nil {
			t.Fatalf("case %d (%+v): want error", i, o)
		}
	}
}

func TestClassifyDial(t *testing.T) {
	cases := []struct {
		err  error
		want probeOutcome
	}{
		{nil, outcomeReachable},
		{errTimeout, outcomeBlocked},
		{errRefused, outcomeBlocked},
		{errHostUnrch, outcomeBlocked},
		{errNetUnrch, outcomeBlocked},
		{context.DeadlineExceeded, outcomeBlocked},
		{errDNS, outcomeInconclusive},
		{&net.DNSError{Err: "server misbehaving", IsTemporary: true}, outcomeInconclusive},
		{errWeird, outcomeInconclusive},
	}
	for _, tc := range cases {
		if got, why := classifyDial(tc.err); got != tc.want {
			t.Errorf("classifyDial(%v) = %v (%s), want %v", tc.err, got, why, tc.want)
		}
	}
}

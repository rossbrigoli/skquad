package boundary

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// ipDial answers per address: a nil entry connects, a missing entry is
// a timeout. It records which addresses were dialled.
type ipDial struct {
	mu     sync.Mutex
	result map[string]error
	dialed []string
}

func (a *ipDial) dial(_ context.Context, _, addr string) (net.Conn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dialed = append(a.dialed, addr)
	err, ok := a.result[addr]
	if !ok {
		return nil, errTimeout
	}
	if err == nil {
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	return nil, err
}

func newMultiIPProbe(t *testing.T, d *ipDial, lookup LookupFunc) *ProbeVerifier {
	t.Helper()
	p, err := NewProbeVerifier(ProbeOptions{
		Canary:          "canary.ns.svc:443",
		Interval:        10 * time.Second,
		FastInterval:    time.Millisecond,
		DialTimeout:     time.Second,
		RequiredBlocked: 3,
		Dial:            d.dial,
		Lookup:          lookup,
		Now:             (&fakeClock{t: time.Unix(1_800_000_000, 0)}).now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ips(list ...string) LookupFunc {
	return func(context.Context, string) ([]string, error) { return list, nil }
}

func TestDialTargetDialsEveryResolvedIP(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		result map[string]error
		want   probeOutcome
	}{
		// A dead replica that blackholes must not hide a live one that
		// connects: reachable wins (the fence is absent).
		{"dead first, live second connects", map[string]error{"10.42.0.2:443": nil}, outcomeReachable},
		{"live first connects", map[string]error{"10.42.0.1:443": nil}, outcomeReachable},
		{"both blocked", map[string]error{"10.42.0.1:443": errRefused, "10.42.0.2:443": errTimeout}, outcomeBlocked},
		{"one blocked, one inconclusive", map[string]error{"10.42.0.1:443": errRefused, "10.42.0.2:443": errWeird}, outcomeInconclusive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &ipDial{result: tc.result}
			p := newMultiIPProbe(t, d, ips("10.42.0.1", "10.42.0.2"))
			got, _ := classifyDial(p.dialTarget(ctx, "canary.ns.svc:443"))
			if got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			if len(d.dialed) != 2 {
				t.Fatalf("want both IPs dialled, got %v", d.dialed)
			}
		})
	}
}

func TestDialTargetLookupFailuresAreInconclusive(t *testing.T) {
	ctx := context.Background()
	for name, lookup := range map[string]LookupFunc{
		"nxdomain": func(context.Context, string) ([]string, error) {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		},
		"empty":       ips(),
		"other error": func(context.Context, string) ([]string, error) { return nil, errors.New("resolver exploded") },
	} {
		t.Run(name, func(t *testing.T) {
			d := &ipDial{}
			p := newMultiIPProbe(t, d, lookup)
			got, why := classifyDial(p.dialTarget(ctx, "canary.ns.svc:443"))
			if got != outcomeInconclusive || !strings.HasPrefix(why, "dns:") {
				t.Fatalf("outcome = %v (%s), want inconclusive dns", got, why)
			}
			if len(d.dialed) != 0 {
				t.Fatalf("no dial expected without addresses, got %v", d.dialed)
			}
		})
	}
}

func TestDialTargetCapsResolvedIPs(t *testing.T) {
	list := make([]string, 0, maxProbeIPs+4)
	for i := 0; i < maxProbeIPs+4; i++ {
		list = append(list, net.IPv4(10, 42, 1, byte(i+1)).String())
	}
	d := &ipDial{result: map[string]error{}}
	p := newMultiIPProbe(t, d, ips(list...))
	_ = p.dialTarget(context.Background(), "canary.ns.svc:443")
	if len(d.dialed) != maxProbeIPs {
		t.Fatalf("dialled %d addresses, want cap %d", len(d.dialed), maxProbeIPs)
	}
}

func TestDialTargetLiteralIPSkipsLookup(t *testing.T) {
	called := false
	d := &ipDial{result: map[string]error{"10.42.0.9:80": errRefused}}
	p := newMultiIPProbe(t, d, func(context.Context, string) ([]string, error) {
		called = true
		return nil, nil
	})
	got, _ := classifyDial(p.dialTarget(context.Background(), "10.42.0.9:80"))
	if called || got != outcomeBlocked {
		t.Fatalf("literal IP: lookup called=%v outcome=%v", called, got)
	}
}

func TestDefaultProbeUsesResolver(t *testing.T) {
	p, err := NewProbeVerifier(ProbeOptions{Canary: "canary.ns.svc:443"})
	if err != nil {
		t.Fatal(err)
	}
	if p.lookup == nil {
		t.Fatal("production defaults must resolve and dial every IP")
	}
}

// End to end through ProbeOnce: with two replicas, one dead (blackholed)
// and one live, a missing fence is detected on the first probe.
func TestProbeOnceMultiIPDetectsMissingFence(t *testing.T) {
	d := &ipDial{result: map[string]error{"10.42.0.2:443": nil}}
	p := newMultiIPProbe(t, d, ips("10.42.0.1", "10.42.0.2"))
	for i := 0; i < 3; i++ {
		p.ProbeOnce(context.Background())
	}
	if fs := p.Verify(context.Background()); fs.Applied || !strings.Contains(fs.Note, "REACHABLE") {
		t.Fatalf("live replica reachable: fence must not be applied: %+v", fs)
	}
}

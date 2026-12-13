package boundary

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// Compile-time interface checks.
var (
	_ Verifier = StaticVerifier{}
	_ Verifier = NoneVerifier{}
)

// assertCheckedAt verifies CheckedAt is a UTC RFC3339 timestamp within
// [before, after] (second-truncated, since RFC3339 drops sub-seconds).
func assertCheckedAt(t *testing.T, got string, before, after time.Time) {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("CheckedAt %q is not RFC3339: %v", got, err)
	}
	if !strings.HasSuffix(got, "Z") {
		t.Fatalf("CheckedAt %q must be UTC (Z suffix)", got)
	}
	lo := before.UTC().Truncate(time.Second)
	hi := after.UTC().Truncate(time.Second)
	if ts.Before(lo) || ts.After(hi) {
		t.Fatalf("CheckedAt %s outside [%s, %s]", ts, lo, hi)
	}
}

func TestStaticVerifierReportsApplied(t *testing.T) {
	before := time.Now()
	fs := StaticVerifier{}.Verify(context.Background())
	after := time.Now()

	if !fs.Applied {
		t.Fatal("static verifier must report applied=true")
	}
	if fs.Verifier != "static" {
		t.Fatalf("verifier name: want static, got %q", fs.Verifier)
	}
	if fs.Note == "" || !strings.Contains(fs.Note, "placeholder") {
		t.Fatalf("static note should flag placeholder status, got %q", fs.Note)
	}
	assertCheckedAt(t, fs.CheckedAt, before, after)
}

func TestNoneVerifierReportsNotApplied(t *testing.T) {
	before := time.Now()
	fs := NoneVerifier{}.Verify(context.Background())
	after := time.Now()

	if fs.Applied {
		t.Fatal("none verifier must report applied=false")
	}
	if fs.Verifier != "none" {
		t.Fatalf("verifier name: want none, got %q", fs.Verifier)
	}
	if fs.Note == "" || !strings.Contains(fs.Note, "never become ready") {
		t.Fatalf("none note should explain the gateway is blocked, got %q", fs.Note)
	}
	assertCheckedAt(t, fs.CheckedAt, before, after)
}

func TestVerifiersIgnoreContextCancellation(t *testing.T) {
	// Neither stub consults the context; a cancelled context must not
	// change the reported state (nor panic on a nil context).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if fs := (StaticVerifier{}).Verify(ctx); !fs.Applied || fs.Verifier != "static" {
		t.Fatalf("static with cancelled ctx: %+v", fs)
	}
	if fs := (NoneVerifier{}).Verify(ctx); fs.Applied || fs.Verifier != "none" {
		t.Fatalf("none with cancelled ctx: %+v", fs)
	}
	//nolint:staticcheck // deliberately exercising a nil context
	if fs := (StaticVerifier{}).Verify(nil); !fs.Applied {
		t.Fatalf("static with nil ctx: %+v", fs)
	}
	//nolint:staticcheck // deliberately exercising a nil context
	if fs := (NoneVerifier{}).Verify(nil); fs.Applied {
		t.Fatalf("none with nil ctx: %+v", fs)
	}
}

func TestNewVerifier(t *testing.T) {
	v, err := NewVerifier(Options{Kind: "static"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.(StaticVerifier); !ok {
		t.Fatalf("static: got %T", v)
	}
	v, err = NewVerifier(Options{Kind: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.(NoneVerifier); !ok {
		t.Fatalf("none: got %T", v)
	}
	v, err = NewVerifier(Options{Kind: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	pv, ok := v.(*ProbeVerifier)
	if !ok {
		t.Fatalf("probe: got %T", v)
	}
	if _, ok := v.(Runner); !ok {
		t.Fatal("probe verifier must implement Runner")
	}
	if len(pv.targets) != 1 || pv.targets[0].addr != DefaultProbeCanary || pv.requiredBlocked != DefaultProbeRequiredBlocked {
		t.Fatalf("probe defaults not applied: %+v", pv)
	}
	if fs := v.Verify(context.Background()); fs.Applied {
		t.Fatal("probe verifier must not report applied before any probe")
	}

	// S-364: anything unknown is an error, never a verifier that reports
	// the fence applied.
	for _, kind := range []string{"", "netpol", "NONE", " none ", "Static", "probe "} {
		v, err := NewVerifier(Options{Kind: kind})
		if err == nil || v != nil {
			t.Fatalf("kind %q: want error and nil verifier, got %T, %v", kind, v, err)
		}
	}
	// A bad probe setting surfaces as an error too.
	if _, err := NewVerifier(Options{Kind: "probe", Probe: ProbeOptions{Canary: "no-port"}}); err == nil {
		t.Fatal("probe with bad canary must error")
	}
}

func TestFenceStateJSON(t *testing.T) {
	fs := FenceState{Applied: true, Verifier: "static", CheckedAt: "2026-01-02T03:04:05Z", Note: "n"}
	b, err := json.Marshal(fs)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"applied":true,"verifier":"static","checked_at":"2026-01-02T03:04:05Z","note":"n"}`
	if string(b) != want {
		t.Fatalf("json:\n got %s\nwant %s", b, want)
	}

	// Note is omitempty; the other fields are always present.
	b, err = json.Marshal(FenceState{})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"applied":false,"verifier":"","checked_at":""}`
	if string(b) != want {
		t.Fatalf("empty json:\n got %s\nwant %s", b, want)
	}

	// Round-trip a real verifier result.
	orig := NoneVerifier{}.Verify(context.Background())
	b, err = json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var got FenceState
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got != orig {
		t.Fatalf("round-trip mismatch: got %+v want %+v", got, orig)
	}
}

func TestVerifiersConcurrentUse(t *testing.T) {
	// The interface contract requires concurrency safety; run under -race.
	verifiers := []Verifier{StaticVerifier{}, NoneVerifier{}}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		for _, v := range verifiers {
			wg.Add(1)
			go func(v Verifier) {
				defer wg.Done()
				_ = v.Verify(context.Background())
			}(v)
		}
	}
	wg.Wait()
}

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
	cases := []struct {
		name        string
		kind        string
		wantApplied bool
		wantName    string
	}{
		{name: "static", kind: "static", wantApplied: true, wantName: "static"},
		{name: "none", kind: "none", wantApplied: false, wantName: "none"},
		// Anything other than exactly "none" falls through to the default
		// branch, which is StaticVerifier (applied=true). config.Load
		// rejects such values before they reach NewVerifier, but the
		// function itself defaults OPEN, not closed.
		{name: "empty defaults to static", kind: "", wantApplied: true, wantName: "static"},
		{name: "unknown defaults to static", kind: "netpol", wantApplied: true, wantName: "static"},
		{name: "case-sensitive NONE defaults to static", kind: "NONE", wantApplied: true, wantName: "static"},
		{name: "padded none defaults to static", kind: " none ", wantApplied: true, wantName: "static"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := NewVerifier(tc.kind)
			if v == nil {
				t.Fatal("NewVerifier must never return nil")
			}
			switch tc.wantName {
			case "static":
				if _, ok := v.(StaticVerifier); !ok {
					t.Fatalf("kind %q: want StaticVerifier, got %T", tc.kind, v)
				}
			case "none":
				if _, ok := v.(NoneVerifier); !ok {
					t.Fatalf("kind %q: want NoneVerifier, got %T", tc.kind, v)
				}
			}
			fs := v.Verify(context.Background())
			if fs.Applied != tc.wantApplied {
				t.Fatalf("kind %q: applied want %v, got %v", tc.kind, tc.wantApplied, fs.Applied)
			}
			if fs.Verifier != tc.wantName {
				t.Fatalf("kind %q: verifier want %q, got %q", tc.kind, tc.wantName, fs.Verifier)
			}
		})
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
	verifiers := []Verifier{NewVerifier("static"), NewVerifier("none")}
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

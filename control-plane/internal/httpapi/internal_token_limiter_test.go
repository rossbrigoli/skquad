package httpapi

import (
	"testing"
	"time"
)

func TestRejectLogLimiter(t *testing.T) {
	l := &rejectLogLimiter{interval: 10 * time.Second}
	t0 := time.Unix(1_800_000_000, 0)
	if n, ok := l.allow(t0); !ok || n != 0 {
		t.Fatalf("first line must be logged: n=%d ok=%v", n, ok)
	}
	for i := 1; i <= 5; i++ {
		if _, ok := l.allow(t0.Add(time.Duration(i) * time.Second)); ok {
			t.Fatalf("line %d within the interval must be suppressed", i)
		}
	}
	if n, ok := l.allow(t0.Add(11 * time.Second)); !ok || n != 5 {
		t.Fatalf("after the interval: want ok with 5 suppressed, got n=%d ok=%v", n, ok)
	}
}

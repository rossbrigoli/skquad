package mcppolicy

import (
	"slices"
	"testing"

	"github.com/rossbrigoli/skquad/shared/mcppolicy/paritytest"
)

// TestParityFixture (S-387): over the wire bytes of every case, the fold
// calls exactly the fixture's callable names and publishes its list. The
// gateway driver and the control plane test the same table.
func TestParityFixture(t *testing.T) {
	f, err := paritytest.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("empty fixture")
	}
	for _, c := range f.Cases {
		if c.Browser {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			w := c.Wire
			var got []string
			if p, err := Resolve(w.Config, w.Ceiling, w.Constraints, ""); err == nil && p.AuthKind == AuthBearer {
				for _, name := range f.Probes(c) {
					if p.Callable(w.Config, w.Ceiling, name) {
						got = append(got, name)
					}
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.Callable) && !(len(got) == 0 && len(c.Callable) == 0) {
				t.Fatalf("callable = %v, want %v", got, c.Callable)
			}
			pub := Publish(w.Config, w.Ceiling, w.Constraints, "", c.Snapshot)
			if c.Published == nil {
				t.Fatal("a non-browser case must publish a list")
			}
			if !slices.Equal(pub.Tools, c.Published.Tools) && !(len(pub.Tools) == 0 && len(c.Published.Tools) == 0) {
				t.Fatalf("published tools = %v, want %v", pub.Tools, c.Published.Tools)
			}
			if !slices.Equal(pub.Patterns, c.Published.Patterns) {
				t.Fatalf("published patterns = %v, want %v", pub.Patterns, c.Published.Patterns)
			}
			if pub.Tools == nil {
				t.Fatal("published tools must be [] when empty, never null")
			}
		})
	}
}

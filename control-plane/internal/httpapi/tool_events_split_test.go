package httpapi

import "testing"

// Helpers split out of the tool-event normaliser for S-422 (Sonar
// cognitive complexity).

func TestURLHostHelpers(t *testing.T) {
	for _, c := range []struct {
		in, host, port string
		ip6, ok        bool
	}{
		{"example.com", "example.com", "", false, true},
		{"example.com:443", "example.com", "443", false, true},
		{"[::1]:8080", "::1", "8080", true, true},
		{"[::1]x", "", "", false, false},
		{"[::1", "", "", false, false},
	} {
		host, port, ip6, ok := splitURLHost(c.in)
		if host != c.host || port != c.port || ip6.IsValid() != c.ip6 || ok != c.ok {
			t.Errorf("splitURLHost(%q) = %q %q %v %v", c.in, host, port, ip6, ok)
		}
	}
	for _, c := range []struct {
		s, port string
		ok      bool
	}{
		{"a.com", "", true},
		{"a.com:", "", false},
		{"a.com:0", "0", false},
		{"a.com:65535", "65535", true},
		{"a.com:65536", "65536", false},
	} {
		if got := urlPortOK(c.s, c.port); got != c.ok {
			t.Errorf("urlPortOK(%q, %q) = %v", c.s, c.port, got)
		}
	}
	if urlHostInputOK("user@a.com") || urlHostInputOK("a.com/x") || urlHostInputOK("a b") || !urlHostInputOK("a.com") {
		t.Error("urlHostInputOK")
	}
	if !hostLabelsOK("a.example.com.") || hostLabelsOK("") || hostLabelsOK("a..com") {
		t.Error("hostLabelsOK")
	}
}

func TestWordRunHelpers(t *testing.T) {
	if runEnd("ab12cd", 0) != 2 || runEnd("ab12cd", 2) != 4 || runEnd("ab12cd", 4) != 6 {
		t.Error("runEnd")
	}
	if hasNonHexLetter("abcDEF") || !hasNonHexLetter("abg") {
		t.Error("hasNonHexLetter")
	}
	if !isWordRun("alpha") || isWordRun("xkcd") {
		t.Error("isWordRun")
	}
}

func TestSlashChain(t *testing.T) {
	var c slashChain
	if c.addFragment("abc") || c.addShort("de") {
		t.Fatal("no hit before the chain ends")
	}
	if !c.pending || len(c.chain) != 1 {
		t.Fatalf("chain = %+v", c)
	}
	// A second short segment in a row ends the chain (the pending one of
	// up to 3 characters joins it) and becomes pending itself.
	c.addShort("f")
	if !c.pending || c.pend != "f" || len(c.chain) != 0 {
		t.Fatalf("chain after second short = %+v", c)
	}
	// A repeated fragment starts a new chain.
	c = slashChain{}
	c.addFragment("x1")
	c.addFragment("x1")
	if len(c.chain) != 1 {
		t.Fatalf("repeated fragment: chain = %v", c.chain)
	}
}

func TestLetterRunOK(t *testing.T) {
	if !letterRunOK("v", true) || letterRunOK("v", false) || !letterRunOK("alpha", false) || letterRunOK("xkcd", true) {
		t.Error("letterRunOK")
	}
}

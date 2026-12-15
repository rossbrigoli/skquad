package proxy

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

// S-471: auditDone takes the byte counts as one carried value; the
// line it writes is unchanged.
func TestAuditDoneLine(t *testing.T) {
	var buf bytes.Buffer
	p := &Proxy{logger: log.New(&buf, "", 0)}
	p.auditDone("10.0.0.1", " role=browser", "example.com", "93.184.216.34:443", 443, "closed", carried{up: 12, down: 34})
	line := buf.String()
	want := " client=10.0.0.1 role=browser target=example.com ip=93.184.216.34:443 port=443 allowed=t reason=closed bytes_up=12 bytes_down=34\n"
	if !strings.HasPrefix(line, "ts=") || !strings.HasSuffix(line, want) {
		t.Fatalf("auditDone line = %q, want ts=... then %q", line, want)
	}
}

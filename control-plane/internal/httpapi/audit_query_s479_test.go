package httpapi

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// The ID and time filters split out of parseAuditQuery for Sonar's
// complexity limit.
func TestParseAuditIDs(t *testing.T) {
	var q storage.AuditQuery
	v := url.Values{
		"agent_id":    {" 6F9619FF-8B86-D011-B42D-00C04FC964FF "},
		"resource_id": {""},
		"task_id":     {"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"},
	}
	if err := parseAuditIDs(v, &q); err != nil {
		t.Fatalf("parseAuditIDs: %v", err)
	}
	if q.AgentID != "6f9619ff-8b86-d011-b42d-00c04fc964ff" || q.ResourceID != "" || q.TaskID != "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11" {
		t.Fatalf("ids = %q %q %q", q.AgentID, q.ResourceID, q.TaskID)
	}
	if err := parseAuditIDs(url.Values{"resource_id": {"not-a-uuid"}}, &q); !errors.Is(err, errAuditBadRequest) {
		t.Fatalf("bad id: err = %v, want errAuditBadRequest", err)
	}
}

func TestParseAuditTimes(t *testing.T) {
	var q storage.AuditQuery
	if err := parseAuditTimes(url.Values{"since": {" 2026-12-15T10:00:00Z "}}, &q); err != nil {
		t.Fatalf("parseAuditTimes: %v", err)
	}
	if want := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC); !q.Since.Equal(want) || !q.Until.IsZero() {
		t.Fatalf("since=%v until=%v", q.Since, q.Until)
	}
	if err := parseAuditTimes(url.Values{"until": {"yesterday"}}, &q); !errors.Is(err, errAuditBadRequest) {
		t.Fatalf("bad time: err = %v, want errAuditBadRequest", err)
	}
}

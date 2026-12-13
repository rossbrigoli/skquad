package confirmation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ADR-0025 D4.3: display rides on check only when set, so every other
// tool's check body stays exactly as before.
func TestCheckDisplayOnlyWhenSet(t *testing.T) {
	var got []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		got = append(got, body)
		_, _ = w.Write([]byte(`{"mode":"pending","confirmation_id":"c-1"}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, 2*time.Second)

	if _, err := c.Check(context.Background(), "res", "agent", "tool", "hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CheckWithDisplay(context.Background(), "res", "agent", "git_push#acme/api#refs/heads/main", "hash", "acme/api: update refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[0]["display"]; ok || len(got[0]) != 4 {
		t.Fatalf("plain check body = %v", got[0])
	}
	if got[1]["display"] != "acme/api: update refs/heads/main" {
		t.Fatalf("display not sent: %v", got[1])
	}
}

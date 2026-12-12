package kube

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// browserAgentListJSON builds an AgentList; FRESH and STALE stand for
// observedAt timestamps.
func browserAgentListJSON() string {
	fresh := time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
	stale := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	return strings.NewReplacer("FRESH", fresh, "STALE", stale).Replace(`{"items":[
 {"metadata":{"labels":{"skquad.io/agent-id":"a-none"}},"spec":{}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-stale"}},"spec":{},"status":{"browser":{"phase":"Online","ready":true,"observedAt":"FRESH"}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-pending"}},"spec":{"browser":{}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-online"}},"spec":{"browser":{}},"status":{"browser":{"phase":"Online","ready":true,"observedAt":"FRESH"}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-old"}},"spec":{"browser":{}},"status":{"browser":{"phase":"Online","ready":true,"observedAt":"STALE"}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-unstamped"}},"spec":{"browser":{}},"status":{"browser":{"phase":"Online","ready":true}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-asleep"}},"spec":{"browser":{"epoch":"2026-12-12T08:30:00Z"}},"status":{"browser":{"phase":"Asleep","observedAt":"FRESH"}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-error"}},"spec":{"browser":{}},"status":{"browser":{"phase":"Error","reason":"image","observedAt":"FRESH"}}},
 {"metadata":{"labels":{"skquad.io/agent-id":"a-odd"}},"spec":{"browser":{}},"status":{"browser":{"phase":"Weird","reason":"used: pods=10, limited: pods=10","observedAt":"FRESH"}}},
 {"metadata":{"labels":{}},"spec":{"browser":{}}}
]}`)
}

func TestBrowserStatesFromAgentList(t *testing.T) {
	t.Parallel()

	got, err := browserStatesFromAgentList(strings.NewReader(browserAgentListJSON()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.AgentBrowser{
		"a-none":      {State: "none"},
		"a-stale":     {State: "none"},
		"a-pending":   {State: "starting"},
		"a-online":    {State: "online"},
		"a-old":       {State: "starting", Reason: "unknown"},
		"a-unstamped": {State: "starting", Reason: "unknown"},
		"a-asleep":    {State: "asleep"},
		"a-error":     {State: "error", Reason: "image"},
		"a-odd":       {State: "starting", Reason: "unknown"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(want), got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s = %+v, want %+v", id, got[id], w)
		}
	}
}

func TestSquadBrowserStatesListsBySquadLabel(t *testing.T) {
	t.Parallel()

	var gotPath, gotQuery, gotRV, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.Query().Get("labelSelector"), r.Header.Get("Authorization")
		gotRV = r.URL.Query().Get("resourceVersion")
		_, _ = w.Write([]byte(browserAgentListJSON()))
	}))
	defer server.Close()

	reader := &BrowserStatusReader{baseURL: server.URL, namespace: testNamespace, groupVersion: testAPIVersion, token: testToken, client: server.Client()}
	states, err := reader.SquadBrowserStates(context.Background(), "sq-1")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/apis/"+testAPIVersion+"/namespaces/"+testNamespace+"/agents" {
		t.Fatalf("path = %s", gotPath)
	}
	if gotRV != "0" {
		t.Fatalf("resourceVersion = %q, want 0 (watch cache)", gotRV)
	}
	if gotQuery != "skquad.io/squad-id=sq-1" {
		t.Fatalf("labelSelector = %q", gotQuery)
	}
	if gotAuth != bearerPrefix+testToken {
		t.Fatal("missing bearer token")
	}
	if states["a-online"].State != "online" {
		t.Fatalf("states = %+v", states)
	}
}

func TestSquadBrowserStatesReportsAPIErrors(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer server.Close()
	reader := &BrowserStatusReader{baseURL: server.URL, namespace: testNamespace, groupVersion: testAPIVersion, token: testToken, client: server.Client()}
	if _, err := reader.SquadBrowserStates(context.Background(), "sq-1"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want an HTTP 403 error", err)
	}
}

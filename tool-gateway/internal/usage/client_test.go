package usage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Compile-time interface checks.
var (
	_ Reporter = (*Client)(nil)
	_ Reporter = NopReporter{}
)

type capturedRequest struct {
	Method      string
	Path        string
	RawQuery    string
	ContentType string
	Auth        string
	Body        []byte
}

// captureServer records every request it receives and responds with
// the given status.
func captureServer(t *testing.T, status int) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	var (
		mu   sync.Mutex
		reqs []capturedRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		mu.Lock()
		reqs = append(reqs, capturedRequest{
			Method:      r.Method,
			Path:        r.URL.Path,
			RawQuery:    r.URL.RawQuery,
			ContentType: r.Header.Get("Content-Type"),
			Auth:        r.Header.Get("Authorization"),
			Body:        body,
		})
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedRequest(nil), reqs...)
	}
}

func TestReportRequestShape(t *testing.T) {
	srv, got := captureServer(t, http.StatusAccepted)
	c := NewClient(srv.URL, 2*time.Second, "")

	ts := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	err := c.Report(context.Background(), Report{
		Timestamp:    ts,
		AgentID:      "agent-1",
		ResourceID:   "res-1",
		ResourceType: "rest",
		Count:        3,
	})
	require.NoError(t, err)

	reqs := got()
	require.Len(t, reqs, 1)
	r := reqs[0]
	require.Equal(t, http.MethodPost, r.Method)
	require.Equal(t, "/internal/v1/resource-usage", r.Path)
	require.Empty(t, r.RawQuery)
	require.Equal(t, "application/json", r.ContentType)
	require.Empty(t, r.Auth, "usage ingest is fenced by netpol; no app-layer auth header")

	var body map[string]any
	require.NoError(t, json.Unmarshal(r.Body, &body))
	require.Equal(t, map[string]any{
		"timestamp":     "2026-12-12T10:30:00Z",
		"agent_id":      "agent-1",
		"resource_id":   "res-1",
		"resource_type": "rest",
		"count":         float64(3),
	}, body)

	// Round-trips back into a Report.
	var rep Report
	require.NoError(t, json.Unmarshal(r.Body, &rep))
	require.True(t, ts.Equal(rep.Timestamp))
	require.Equal(t, 3, rep.Count)
}

func TestReportDefaultsCountToOne(t *testing.T) {
	srv, got := captureServer(t, http.StatusOK)
	c := NewClient(srv.URL, 2*time.Second, "")

	require.NoError(t, c.Report(context.Background(), Report{AgentID: "a", ResourceID: "r"}))

	reqs := got()
	require.Len(t, reqs, 1)
	var body map[string]any
	require.NoError(t, json.Unmarshal(reqs[0].Body, &body))
	require.Equal(t, float64(1), body["count"])
	require.Equal(t, "a", body["agent_id"])
	require.Equal(t, "r", body["resource_id"])
	_, hasType := body["resource_type"]
	require.False(t, hasType, "empty resource_type must be omitted")
}

func TestReportZeroTimestampIsStillSerialized(t *testing.T) {
	// `omitempty` has no effect on a time.Time struct field, so a zero
	// Timestamp is sent as the Go zero time rather than omitted. This
	// documents current behaviour.
	srv, got := captureServer(t, http.StatusOK)
	c := NewClient(srv.URL, 2*time.Second, "")

	require.NoError(t, c.Report(context.Background(), Report{AgentID: "a", ResourceID: "r"}))

	var body map[string]any
	require.NoError(t, json.Unmarshal(got()[0].Body, &body))
	require.Equal(t, "0001-01-01T00:00:00Z", body["timestamp"])
}

func TestReportNegativeCountPassedThrough(t *testing.T) {
	// Only Count == 0 is defaulted; negative counts are not validated
	// client-side.
	srv, got := captureServer(t, http.StatusOK)
	c := NewClient(srv.URL, 2*time.Second, "")

	require.NoError(t, c.Report(context.Background(), Report{AgentID: "a", ResourceID: "r", Count: -2}))

	var body map[string]any
	require.NoError(t, json.Unmarshal(got()[0].Body, &body))
	require.Equal(t, float64(-2), body["count"])
}

func TestReportDoesNotMutateCallerReport(t *testing.T) {
	srv, _ := captureServer(t, http.StatusOK)
	c := NewClient(srv.URL, 2*time.Second, "")

	rep := Report{AgentID: "a", ResourceID: "r"}
	require.NoError(t, c.Report(context.Background(), rep))
	require.Equal(t, 0, rep.Count, "Report takes the value by copy")
}

func TestReportRequiresIDs(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, 2*time.Second, "")

	cases := map[string]Report{
		"missing both":     {},
		"missing agent":    {ResourceID: "r"},
		"missing resource": {AgentID: "a"},
	}
	for name, rep := range cases {
		t.Run(name, func(t *testing.T) {
			err := c.Report(context.Background(), rep)
			require.Error(t, err)
			require.Contains(t, err.Error(), "requires resource_id and agent_id")
		})
	}
	require.Equal(t, int32(0), hits.Load(), "invalid reports must not reach the CP")
}

func TestReportNon2xxIsError(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently, // no Location header: client returns it as-is
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusNotFound,
		http.StatusConflict,
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"nope"}`))
			}))
			defer srv.Close()

			err := NewClient(srv.URL, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
			require.Error(t, err)
			require.Contains(t, err.Error(), "usage ingest returned")
			require.Contains(t, err.Error(), http.StatusText(status))
		})
	}
}

func TestReport2xxIsSuccess(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent, 299} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv, got := captureServer(t, status)
			err := NewClient(srv.URL, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
			require.NoError(t, err)
			require.Len(t, got(), 1)
		})
	}
}

func TestReportDrainsLargeResponseBody(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()

	require.NoError(t, NewClient(srv.URL, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"}))
}

func TestReportTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	url := srv.URL
	srv.Close() // nothing is listening any more

	err := NewClient(url, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "usage ingest returned")
}

func TestReportConnectionDroppedByServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer does not support hijacking")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()

	err := NewClient(srv.URL, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
}

func TestReportInvalidBaseURL(t *testing.T) {
	err := NewClient("http://bad\x7fhost", time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
}

func TestReportClientTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	// Run Report in a goroutine so a missing timeout fails this test
	// quickly instead of hanging the whole package until -timeout.
	done := make(chan error, 1)
	go func() {
		done <- NewClient(srv.URL, 50*time.Millisecond, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	}()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("per-request timeout did not bound the call")
	}
}

func TestReport3xxNonRedirectIsError(t *testing.T) {
	// 300 Multiple Choices is not followed by net/http; it must be
	// reported as a failure (only 2xx is success).
	srv, _ := captureServer(t, http.StatusMultipleChoices)
	err := NewClient(srv.URL, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "usage ingest returned 300")
}

func TestReport1xxFinalStatusIsError(t *testing.T) {
	// 101 is the only 1xx status net/http surfaces as a final response.
	// Write it raw (no Upgrade header) so the client returns it as-is.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer does not support hijacking")
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		_ = buf.Flush()
	}))
	defer srv.Close()

	err := NewClient(srv.URL, 2*time.Second, "").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "usage ingest returned 101")
}

func TestReportHonoursContextCancellation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewClient(srv.URL, 2*time.Second, "").Report(ctx, Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
	require.True(t, errors.Is(err, context.Canceled), "got %v", err)
	require.Equal(t, int32(0), hits.Load())
}

func TestReportCancelledWhileInFlight(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	err := NewClient(srv.URL, 10*time.Second, "").Report(ctx, Report{AgentID: "a", ResourceID: "r"})
	require.Error(t, err)
	require.True(t, errors.Is(err, context.Canceled), "got %v", err)
}

func TestNewClientTrimsTrailingSlash(t *testing.T) {
	srv, got := captureServer(t, http.StatusOK)

	c := NewClient(srv.URL+"///", time.Second, "")
	require.Equal(t, srv.URL, c.baseURL)
	require.NoError(t, c.Report(context.Background(), Report{AgentID: "a", ResourceID: "r"}))
	require.Equal(t, "/internal/v1/resource-usage", got()[0].Path)
}

func TestNewClientBaseURLPathPrefixPreserved(t *testing.T) {
	srv, got := captureServer(t, http.StatusOK)

	c := NewClient(srv.URL+"/cp/", time.Second, "")
	require.NoError(t, c.Report(context.Background(), Report{AgentID: "a", ResourceID: "r"}))
	require.Equal(t, "/cp/internal/v1/resource-usage", got()[0].Path)
}

func TestNewClientTimeoutDefaults(t *testing.T) {
	cases := map[string]struct {
		in, want time.Duration
	}{
		"zero":     {0, 3 * time.Second},
		"negative": {-time.Second, 3 * time.Second},
		"explicit": {750 * time.Millisecond, 750 * time.Millisecond},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := NewClient("http://cp", tc.in, "")
			require.NotNil(t, c.http)
			require.Equal(t, tc.want, c.http.Timeout)
		})
	}
}

func TestReportConcurrentUse(t *testing.T) {
	var (
		mu   sync.Mutex
		seen = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep Report
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		seen[rep.ResourceID]++
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second, "")
	const n = 25
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- c.Report(context.Background(), Report{
				AgentID:    "a",
				ResourceID: "res-" + string(rune('A'+i)),
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Len(t, seen, n, "each report must be delivered exactly once")
	for id, count := range seen {
		require.Equal(t, 1, count, id)
	}
}

func TestNopReporter(t *testing.T) {
	var r Reporter = NopReporter{}
	require.NoError(t, r.Report(context.Background(), Report{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, r.Report(ctx, Report{AgentID: "a", ResourceID: "r"}))
}

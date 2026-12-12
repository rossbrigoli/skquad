package confirmation

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359: both confirmation calls carry the gateway<->CP internal token.
func TestCheckAndConsumeSendInternalToken(t *testing.T) {
	var (
		mu   sync.Mutex
		seen = map[string]string{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get(cpclient.InternalTokenHeader)
		mu.Unlock()
		switch r.URL.Path {
		case "/internal/v1/confirmation/check":
			_, _ = w.Write([]byte(`{"mode":"auto"}`))
		case "/internal/v1/confirmation/consume":
			_, _ = w.Write([]byte(`{"allowed":true,"mode":"once"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second, "tok-FAKE")
	_, err := c.Check(context.Background(), "res-1", "agent-1", "tool", "hash")
	require.NoError(t, err)
	_, err = c.Consume(context.Background(), "conf-1", "hash")
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, map[string]string{
		"/internal/v1/confirmation/check":   "tok-FAKE",
		"/internal/v1/confirmation/consume": "tok-FAKE",
	}, seen)
}

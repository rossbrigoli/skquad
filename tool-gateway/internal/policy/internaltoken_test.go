package policy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359: every policy fetch (first fetch and ETag revalidation) carries
// the gateway<->CP internal token.
func TestPolicyFetchSendsInternalToken(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get(cpclient.InternalTokenHeader))
		mu.Unlock()
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_ = json.NewEncoder(w).Encode(Snapshot{AgentID: "agent-1", CredentialHash: "h"})
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 0, 2*time.Second, "tok-FAKE") // TTL 0: every Get hits the CP
	for i := 0; i < 2; i++ {
		_, err := c.Get(context.Background(), "agent-1")
		require.NoError(t, err)
	}
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"tok-FAKE", "tok-FAKE"}, seen)
}

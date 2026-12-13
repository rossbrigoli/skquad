package credentials

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359 (ADR-0021 release N): workload-identity mode for the credentials
// read.
func TestResolveWorkloadIdentity(t *testing.T) {
	var auth, shared string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, shared = r.Header.Get("Authorization"), r.Header.Get(cpclient.InternalTokenHeader)
		_, _ = w.Write([]byte(`{"resource_id":"res-1","kind":"bearer","fields":{"token":"test-token-DO-NOT-USE"}}`))
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("sa-FAKE"), 0o600))

	_, err := NewEndpointClient(cpclient.SelectEndpoint("http://legacy.invalid", "tok-FAKE", srv.URL, tokenFile), 2*time.Second).
		Resolve(context.Background(), "res-1", "agent-1")
	require.NoError(t, err)
	require.Equal(t, "Bearer sa-FAKE", auth)
	require.Empty(t, shared)
}

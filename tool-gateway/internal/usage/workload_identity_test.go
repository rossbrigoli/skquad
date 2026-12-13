package usage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359 (ADR-0021 release N): workload-identity mode for usage reports
// (trailing slash on the internal URL trimmed).
func TestReportWorkloadIdentity(t *testing.T) {
	var auth, shared, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, shared, path = r.Header.Get("Authorization"), r.Header.Get(cpclient.InternalTokenHeader), r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("sa-FAKE"), 0o600))

	err := NewEndpointClient(cpclient.SelectEndpoint("http://legacy.invalid", "tok-FAKE", srv.URL+"/", tokenFile), 0).
		Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.NoError(t, err)
	require.Equal(t, "Bearer sa-FAKE", auth)
	require.Empty(t, shared)
	require.Equal(t, "/internal/v1/resource-usage", path)
}

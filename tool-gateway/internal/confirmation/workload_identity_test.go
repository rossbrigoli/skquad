package confirmation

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

// S-359 (ADR-0021 release N): workload-identity mode for both
// confirmation calls.
func TestCheckAndConsumeWorkloadIdentity(t *testing.T) {
	seen := map[string][2]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.Path] = [2]string{r.Header.Get("Authorization"), r.Header.Get(cpclient.InternalTokenHeader)}
		if r.URL.Path == "/internal/v1/confirmation/check" {
			_, _ = w.Write([]byte(`{"mode":"auto"}`))
			return
		}
		_, _ = w.Write([]byte(`{"allowed":true,"mode":"once"}`))
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("sa-FAKE"), 0o600))

	c := NewEndpointClient(cpclient.SelectEndpoint("http://legacy.invalid", "tok-FAKE", srv.URL, tokenFile), 2*time.Second)
	_, err := c.Check(context.Background(), "res-1", "agent-1", "tool", "hash")
	require.NoError(t, err)
	_, err = c.Consume(context.Background(), "conf-1", "hash")
	require.NoError(t, err)
	require.Equal(t, map[string][2]string{
		"/internal/v1/confirmation/check":   {"Bearer sa-FAKE", ""},
		"/internal/v1/confirmation/consume": {"Bearer sa-FAKE", ""},
	}, seen)
}

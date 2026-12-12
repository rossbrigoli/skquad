package usage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359: the usage report carries the gateway<->CP internal token, also
// when the base URL had trailing slashes trimmed.
func TestReportSendsInternalToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(cpclient.InternalTokenHeader)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	err := NewClient(srv.URL+"/", 2*time.Second, "tok-FAKE").Report(context.Background(), Report{AgentID: "a", ResourceID: "r"})
	require.NoError(t, err)
	require.Equal(t, "tok-FAKE", got)
}

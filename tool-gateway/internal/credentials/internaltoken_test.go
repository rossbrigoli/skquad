package credentials

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359: the credentials read carries the gateway<->CP internal token.
func TestResolveSendsInternalToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(cpclient.InternalTokenHeader)
		_, _ = w.Write([]byte(`{"resource_id":"res-1","kind":"bearer","fields":{"token":"test-token-DO-NOT-USE"}}`))
	}))
	defer srv.Close()

	_, err := NewClient(srv.URL, 2*time.Second, "tok-FAKE").Resolve(context.Background(), "res-1", "agent-1")
	require.NoError(t, err)
	require.Equal(t, "tok-FAKE", got)
}

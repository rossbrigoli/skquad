package kube

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

// S-431: platform service status from Deployments and their pods.

const testDeployment = `{
  "spec": {
    "replicas": 2,
    "selector": {"matchLabels": {"app.kubernetes.io/name": "skquad", "app.kubernetes.io/component": "browser"}},
    "template": {"spec": {"containers": [{"image": "ghcr.io/example/browser:0.2.540@sha256:abc"}, {"image": "sidecar:1"}]}}
  },
  "status": {"readyReplicas": 1}
}`

const testPods = `{"items": [
  {"metadata": {}, "status": {"containerStatuses": [
    {"ready": true, "restartCount": 4,
     "state": {"running": {"startedAt": "2026-12-14T09:00:00Z"}},
     "lastState": {"terminated": {"finishedAt": "2026-12-14T08:59:50Z"}}},
    {"ready": true, "restartCount": 0, "state": {"running": {"startedAt": "2026-12-14T06:00:00Z"}}}
  ]}},
  {"metadata": {}, "status": {"containerStatuses": [
    {"ready": false, "restartCount": 1, "state": {"running": {"startedAt": "2026-12-14T01:00:00Z"}},
     "lastState": {"terminated": {"finishedAt": "2026-12-14T00:59:00Z"}}}
  ]}},
  {"metadata": {"deletionTimestamp": "2026-12-14T09:30:00Z"}, "status": {"containerStatuses": [
    {"ready": true, "restartCount": 9, "state": {"running": {"startedAt": "2026-12-01T00:00:00Z"}}}
  ]}}
]}`

func TestPlatformServiceStatuses(t *testing.T) {
	t.Parallel()
	var podQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, bearerPrefix+testToken, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/skquad-browser/deployments/skquad-browser-service":
			_, _ = w.Write([]byte(testDeployment))
		case "/api/v1/namespaces/skquad-browser/pods":
			podQuery = r.URL.Query().Get("labelSelector")
			_, _ = w.Write([]byte(testPods))
		default:
			http.Error(w, `{"reason":"Forbidden"}`, http.StatusForbidden)
		}
	}))
	t.Cleanup(server.Close)
	reader := &PlatformServiceReader{
		baseURL: server.URL,
		token:   testToken,
		client:  server.Client(),
		services: []config.PlatformService{
			{ID: "browser", Namespace: "skquad-browser", Deployment: "skquad-browser-service"},
			{ID: "terminal", Namespace: "skquad-terminal", Deployment: "skquad-terminal-service"},
		},
	}

	got := reader.ServiceStatuses(context.Background())
	require.Len(t, got, 2)
	browser := got[0]
	require.Equal(t, "browser", browser.ID)
	require.Equal(t, ServiceDegraded, browser.Status)
	require.Equal(t, "0.2.540", browser.Version)
	require.Equal(t, 1, browser.CopiesReady)
	require.Equal(t, 2, browser.CopiesDesired)
	require.Equal(t, 5, browser.Restarts, "the copy being deleted does not count")
	require.Equal(t, time.Date(2026, 12, 14, 8, 59, 50, 0, time.UTC), browser.LastRestartAt.UTC())
	require.Equal(t, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), browser.UpSince.UTC(),
		"a ready copy is up since its most recent container start; the unready copy does not count")
	require.Equal(t, "app.kubernetes.io/component=browser,app.kubernetes.io/name=skquad", podQuery)

	require.Equal(t, ServiceStatus{ID: "terminal", Status: ServiceUnknown}, got[1], "an unreadable service is unknown, not an error")
}

func TestServiceHealthAndImageVersion(t *testing.T) {
	t.Parallel()
	require.Equal(t, ServiceHealthy, serviceHealth(2, 2))
	require.Equal(t, ServiceDegraded, serviceHealth(1, 2))
	require.Equal(t, ServiceDown, serviceHealth(0, 1))
	require.Equal(t, ServiceStopped, serviceHealth(0, 0))

	require.Equal(t, "0.2.550", imageVersion("ghcr.io/example/api:0.2.550"))
	require.Equal(t, "1.84.2", imageVersion("registry:5000/litellm:1.84.2@sha256:abc"))
	require.Empty(t, imageVersion("registry:5000/litellm"))
	require.Empty(t, imageVersion("litellm@sha256:abc"))
}

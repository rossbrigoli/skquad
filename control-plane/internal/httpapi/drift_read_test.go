// S-353 (UI-6) tests: the platform-admin drift-reports read surface —
// authz gate, empty store, latest-per-(resource, host_group) status,
// drifted host detail, resource name resolution, and the capped
// newest-first history.
package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const driftReportsPath = "/api/v1/admin/drift-reports"

type driftReportsResponse struct {
	Latest       []driftReportView `json:"latest"`
	Recent       []driftReportView `json:"recent"`
	HistoryLimit int               `json:"history_limit"`
}

// driftReadSeed reuses the platform-admin OIDC fixture and seeds one
// ssh resource so reports resolve a human-readable name.
func driftReadSeed(t *testing.T) (http.Handler, *storage.MemoryStore, string) {
	t.Helper()
	handler, store := newIdleSettingsFixture(t)
	ctx := context.Background()
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResSSH,
		Name: "edge-fleet",
		EndpointConfig: driftJSON(map[string]any{
			"ssh_user": "deploy",
			"artifact": map[string]any{"git_url": "https://git.example.com/ops/pb.git"},
		}),
	})
	require.NoError(t, err)
	return handler, store, res.ID
}

func TestAdminDriftReportsEmpty(t *testing.T) {
	handler, _, _ := driftReadSeed(t)
	var out driftReportsResponse
	doJSONAuth(t, handler, authAdmin, http.MethodGet, driftReportsPath, nil, http.StatusOK, &out)
	require.Empty(t, out.Latest)
	require.Empty(t, out.Recent)
	require.Equal(t, driftReportsHistoryLimit, out.HistoryLimit)
}

func TestAdminDriftReportsRequiresPlatformAdmin(t *testing.T) {
	handler, _, _ := driftReadSeed(t)
	doJSONAuth(t, handler, authAlice, http.MethodGet, driftReportsPath, nil, http.StatusForbidden, &map[string]any{})
	doJSONAuth(t, handler, authOwner, http.MethodGet, driftReportsPath, nil, http.StatusForbidden, &map[string]any{})
}

func TestAdminDriftReportsLatestAndHistory(t *testing.T) {
	handler, store, resID := driftReadSeed(t)
	ctx := context.Background()

	// web group: first drifted, then converged (latest must be the
	// in-sync one). db group: still drifted with two hosts.
	_, err := store.CreateDriftReport(ctx, &domain.DriftReport{
		ResourceID: resID, HostGroup: "web", Playbook: "site.yml", GitRev: fmt.Sprintf("%040x", 1),
		DriftedHosts: []string{"web1"}, InSync: false,
	})
	require.NoError(t, err)
	_, err = store.CreateDriftReport(ctx, &domain.DriftReport{
		ResourceID: resID, HostGroup: "web", Playbook: "site.yml", GitRev: fmt.Sprintf("%040x", 2),
		InSync: true,
	})
	require.NoError(t, err)
	_, err = store.CreateDriftReport(ctx, &domain.DriftReport{
		ResourceID: resID, HostGroup: "db", Playbook: "site.yml", GitRev: fmt.Sprintf("%040x", 3),
		DriftedHosts: []string{"db1", "db2"}, InSync: false,
	})
	require.NoError(t, err)

	var out driftReportsResponse
	doJSONAuth(t, handler, authAdmin, http.MethodGet, driftReportsPath, nil, http.StatusOK, &out)

	require.Len(t, out.Latest, 2, "one row per (resource, host_group)")
	// Sorted by resource name then host group: "db" before "web".
	require.Equal(t, "db", out.Latest[0].HostGroup)
	require.False(t, out.Latest[0].InSync)
	require.Equal(t, []string{"db1", "db2"}, out.Latest[0].DriftedHosts)
	require.Equal(t, "edge-fleet", out.Latest[0].ResourceName)
	require.Equal(t, "web", out.Latest[1].HostGroup)
	require.True(t, out.Latest[1].InSync, "latest web report is in-sync")
	require.Empty(t, out.Latest[1].DriftedHosts)

	// History: all three rows, newest first.
	require.Len(t, out.Recent, 3)
	require.Equal(t, "db", out.Recent[0].HostGroup, "newest report first")
	require.Equal(t, "web", out.Recent[1].HostGroup)
	require.True(t, out.Recent[1].InSync)
	require.Equal(t, "web", out.Recent[2].HostGroup)
	require.False(t, out.Recent[2].InSync)
}

func TestAdminDriftReportsHistoryCap(t *testing.T) {
	handler, store, resID := driftReadSeed(t)
	ctx := context.Background()
	total := driftReportsHistoryLimit + 5
	for i := 0; i < total; i++ {
		_, err := store.CreateDriftReport(ctx, &domain.DriftReport{
			ResourceID: resID, HostGroup: fmt.Sprintf("g%02d", i), Playbook: "p.yml",
			GitRev: fmt.Sprintf("%040x", i), InSync: true,
		})
		require.NoError(t, err)
	}
	var out driftReportsResponse
	doJSONAuth(t, handler, authAdmin, http.MethodGet, driftReportsPath, nil, http.StatusOK, &out)
	require.Len(t, out.Latest, total, "status board is not capped")
	require.Len(t, out.Recent, driftReportsHistoryLimit, "history is capped")
}

func TestAdminDriftReportsUnresolvableResourceFallsBackToID(t *testing.T) {
	handler, store, _ := driftReadSeed(t)
	ctx := context.Background()
	ghost := "00000000-0000-4000-8000-000000000000"
	_, err := store.CreateDriftReport(ctx, &domain.DriftReport{
		ResourceID: ghost, HostGroup: "web", Playbook: "p.yml", GitRev: fmt.Sprintf("%040x", 9),
		DriftedHosts: []string{"h1"}, InSync: false,
	})
	require.NoError(t, err)
	var out driftReportsResponse
	doJSONAuth(t, handler, authAdmin, http.MethodGet, driftReportsPath, nil, http.StatusOK, &out)
	require.Len(t, out.Latest, 1)
	require.Equal(t, ghost, out.Latest[0].ResourceName, "deleted/unknown resource falls back to the raw id")
}

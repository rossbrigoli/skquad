package httpapi

// S-431 (ADR-0026): GET /dashboard/health.

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/auth"
	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const pathDashboardHealth = "/api/v1/dashboard/health"

// fakeServices answers a fixed list and counts reads; gate, when set,
// holds each read until it is closed.
type fakeServices struct {
	reads atomic.Int32
	gate  chan struct{}
	list  []kube.ServiceStatus
}

func (f *fakeServices) ServiceStatuses(ctx context.Context) []kube.ServiceStatus {
	f.reads.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
		}
	}
	return f.list
}

func TestDashboardHealthAdmin(t *testing.T) {
	t.Parallel()
	up := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	services := &fakeServices{list: []kube.ServiceStatus{
		{ID: "control-plane", Status: kube.ServiceHealthy, Version: "0.2.550", CopiesReady: 1, CopiesDesired: 1, UpSince: &up},
		{ID: "browser", Status: kube.ServiceDegraded, Version: "0.2.540", CopiesReady: 1, CopiesDesired: 2, Restarts: 4, LastRestartAt: &up},
	}}
	store := storage.NewMemoryStore()
	handler := NewWithPlatformServices(testConfig(), store, services)
	squad, agent := dashboardFixture(t, handler, "", "Alpha Squad", nil, 0, 0)

	ctx := context.Background()
	now := time.Now()
	for _, e := range []*domain.AuditEntry{
		{ActorType: "system", ActorID: "00000000-0000-0000-0000-000000000000", Action: "llm.failure", ResourceType: "agent", ResourceID: agent.ID, SquadID: squad.ID, Timestamp: now.Add(-time.Hour)},
		{ActorType: "system", ActorID: "00000000-0000-0000-0000-000000000000", Action: "llm.upstream_auth_alert", ResourceType: "agent", ResourceID: agent.ID, SquadID: squad.ID, Timestamp: now.Add(-2 * time.Hour)},
		{ActorType: "user", ActorID: "00000000-0000-0000-0000-000000000000", Action: "access.denied", ResourceType: "squad", ResourceID: squad.ID, SquadID: squad.ID, Timestamp: now},
		{ActorType: "system", ActorID: "00000000-0000-0000-0000-000000000000", Action: "llm.failure", ResourceType: "agent", ResourceID: agent.ID, SquadID: squad.ID, Timestamp: now.Add(-25 * time.Hour)},
	} {
		require.NoError(t, store.RecordAudit(ctx, e))
	}

	var payload DashboardHealthPayload
	doJSONAuth(t, handler, "", http.MethodGet, pathDashboardHealth, nil, http.StatusOK, &payload)
	require.Equal(t, "all", payload.Scope)
	require.Len(t, payload.Services, 2)
	require.Equal(t, DashboardService{ID: "browser", Status: "degraded", Version: "0.2.540", CopiesReady: 1, CopiesDesired: 2,
		Restarts: 4, LastRestartAt: &up}, normaliseService(payload.Services[1]))
	require.NotNil(t, payload.CheckedAt)
	require.Nil(t, payload.Storage, "the memory store has nothing to measure")

	require.NotNil(t, payload.Users)
	require.Equal(t, 15, payload.Users.WindowMinutes)
	require.GreaterOrEqual(t, payload.Users.Total, 1)
	require.NotNil(t, payload.Attention.UndeliveredMessages)
	require.NotNil(t, payload.Attention.AgentChangesFailed)

	require.Equal(t, 24, payload.RecentErrors.WindowHours)
	require.Equal(t, 2, payload.RecentErrors.Count, "failures in the window only; access.denied is not an error")
	require.Len(t, payload.RecentErrors.Items, 2)
	first := payload.RecentErrors.Items[0]
	require.Equal(t, "llm.failure", first.Action)
	require.Equal(t, "Alpha Squad", first.SquadName)
	require.Equal(t, agent.Name, first.AgentName)
	require.NotNil(t, payload.Budget)

	// The dev admin's request stamped last_seen_at (in the background).
	require.Eventually(t, func() bool {
		var again DashboardHealthPayload
		doJSONAuth(t, handler, "", http.MethodGet, pathDashboardHealth, nil, http.StatusOK, &again)
		return again.Users != nil && again.Users.Active == 1
	}, 2*time.Second, 20*time.Millisecond)
	require.Equal(t, int32(1), services.reads.Load(), "one read serves every request within the TTL")
}

func TestDashboardHealthMemberScope(t *testing.T) {
	t.Parallel()
	store := storage.NewMemoryStore()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	services := &fakeServices{list: []kube.ServiceStatus{{ID: "control-plane", Status: kube.ServiceHealthy, CopiesReady: 1, CopiesDesired: 1}}}
	handler := newServer(cfg, store, serverDeps{
		platformServices: services,
		oidcAuth: headerOIDC{
			authOwner:  {Issuer: testIssuer, Subject: "own-431", Email: "owner@example.com", EmailVerified: true, Name: "Owner"},
			authViewer: {Issuer: testIssuer, Subject: "view-431", Email: "viewer@example.com", EmailVerified: true, Name: "Viewer"},
		},
	})
	mine, agent := dashboardFixture(t, handler, authOwner, "Mine", nil, 0, 0)
	other, otherAgent := dashboardFixture(t, handler, authViewer, "Theirs", nil, 0, 0)
	ctx := context.Background()
	require.NoError(t, store.RecordAudit(ctx, &domain.AuditEntry{ActorType: "system", ActorID: "00000000-0000-0000-0000-000000000000", Action: "llm.failure",
		ResourceType: "agent", ResourceID: agent.ID, SquadID: mine.ID, Timestamp: time.Now()}))
	require.NoError(t, store.RecordAudit(ctx, &domain.AuditEntry{ActorType: "system", ActorID: "00000000-0000-0000-0000-000000000000", Action: "llm.failure",
		ResourceType: "agent", ResourceID: otherAgent.ID, SquadID: other.ID, Timestamp: time.Now()}))

	var payload DashboardHealthPayload
	doJSONAuth(t, handler, authOwner, http.MethodGet, pathDashboardHealth, nil, http.StatusOK, &payload)
	require.Equal(t, "personal", payload.Scope)
	require.Len(t, payload.Services, 1, "members see the platform services")
	require.Nil(t, payload.Users, "the Users card is admin-only")
	require.Nil(t, payload.Attention.UndeliveredMessages)
	require.Nil(t, payload.Attention.AgentChangesFailed)
	require.Equal(t, 1, payload.RecentErrors.Count, "only the member's own squads")
	require.Equal(t, "Mine", payload.RecentErrors.Items[0].SquadName)
}

func TestDashboardHealthWithoutServicesOrAuth(t *testing.T) {
	t.Parallel()
	var payload DashboardHealthPayload
	doJSONAuth(t, New(testConfig(), storage.NewMemoryStore()), "", http.MethodGet, pathDashboardHealth, nil, http.StatusOK, &payload)
	require.Empty(t, payload.Services, "no cluster: no services, not an error")
	require.Nil(t, payload.CheckedAt)

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), fakeOIDC{err: auth.ErrUnauthorized})
	var body map[string]map[string]string
	doJSON(t, handler, http.MethodGet, pathDashboardHealth, nil, http.StatusUnauthorized, &body)
	require.Equal(t, "unauthorized", body["error"]["code"])
}

func TestServiceStatusCacheSharesReadsAndServesStale(t *testing.T) {
	t.Parallel()
	services := &fakeServices{gate: make(chan struct{}), list: []kube.ServiceStatus{{ID: "control-plane", Status: kube.ServiceHealthy}}}
	cache := newServiceStatusCache(services)
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC).UnixNano())
	cache.now = func() time.Time { return time.Unix(0, clock.Load()) }

	results := make(chan int, 10)
	for range 10 {
		go func() {
			got, _ := cache.get(context.Background())
			results <- len(got)
		}()
	}
	require.Eventually(t, func() bool { return services.reads.Load() == 1 }, time.Second, 5*time.Millisecond)
	close(services.gate)
	for range 10 {
		require.Equal(t, 1, <-results)
	}
	require.Equal(t, int32(1), services.reads.Load(), "concurrent first callers share one read")

	// A cancelled caller gets nothing but does not stop the shared read.
	clock.Add(int64(serviceStatusTTL + time.Second))
	got, _ := cache.get(context.Background())
	require.Len(t, got, 1, "a stale result is served at once")
	require.Eventually(t, func() bool { return services.reads.Load() == 2 }, time.Second, 5*time.Millisecond,
		"and one background read refreshes it")

	var nilCache *serviceStatusCache
	none, at := nilCache.get(context.Background())
	require.Nil(t, none)
	require.True(t, at.IsZero())
}

// normaliseService puts times in UTC so they compare by value.
func normaliseService(s DashboardService) DashboardService {
	if s.UpSince != nil {
		t := s.UpSince.UTC()
		s.UpSince = &t
	}
	if s.LastRestartAt != nil {
		t := s.LastRestartAt.UTC()
		s.LastRestartAt = &t
	}
	return s
}

package httpapi

// S-431 (ADR-0026): the dashboard's platform health.
//
// GET /api/v1/dashboard/health, any signed-in user:
//   - services: the platform's own services (healthy / degraded / down /
//     stopped / unknown, version, copies, up since, restarts). Read from
//     the runtime (Kubernetes Deployments today) through one platform-wide
//     cache: at most one read every serviceStatusTTL, shared by every
//     caller. The fields are tool-neutral on purpose.
//   - storage: database and agent memory size. Everyone sees it (Ross,
//     2026-12-14); omitted when the store has nothing to measure.
//   - users: total and active in the last 15 minutes. Platform admins only;
//     for a member it would only ever count themselves.
//   - attention: access requests waiting for the caller; for admins also
//     undelivered messages.
//   - recent_errors: failure audit rows of the last 24 hours in the
//     caller's squads (every squad for admins), newest first.
//   - budget: the caller's own monthly budget status.
//
// Blocked tasks and agents in error come from GET /dashboard, which the
// page already reads.

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	// serviceStatusTTL is how long one read of the services is served.
	serviceStatusTTL = 15 * time.Second
	// serviceStatusTimeout bounds one read of every service.
	serviceStatusTimeout = 3 * time.Second
	// userSeenGap is the most often a user's last_seen_at is written.
	userSeenGap = 5 * time.Minute
	// activeUserWindow is "active" on the Users card.
	activeUserWindow = 15 * time.Minute
	// recentErrorWindow, recentErrorShown and recentErrorCountCap shape
	// the Recent errors table.
	recentErrorWindow   = 24 * time.Hour
	recentErrorShown    = 5
	recentErrorCountCap = 50
	// attentionCountCap caps the undelivered messages count.
	attentionCountCap = 100
)

// dashboardErrorActions are the audit actions the dashboard reports as
// errors: things that failed, not decisions that worked as intended
// (access.denied is policy doing its job, and very frequent).
var dashboardErrorActions = []string{
	"llm.failure",
	"llm.upstream_auth_alert",
	"task.memory_persist_failed",
	"task.tool_events_gap",
	"agent.create_rollback",
}

// PlatformServiceStatuses reads the platform services' status.
type PlatformServiceStatuses interface {
	ServiceStatuses(ctx context.Context) []kube.ServiceStatus
}

// resolvePlatformServices returns the explicit reader when given,
// otherwise builds one from in-cluster K8s config. Nil when there is no
// cluster or no services are configured: the section is then empty.
func resolvePlatformServices(cfg *config.Config, explicit PlatformServiceStatuses) PlatformServiceStatuses {
	if explicit != nil {
		return explicit
	}
	if cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" || len(cfg.PlatformServices) == 0 {
		return nil
	}
	built, err := kube.NewPlatformServiceReader(cfg)
	if err != nil || built == nil {
		if err != nil {
			slog.Warn("platform service status unavailable; dashboard services hidden", "error", err)
		}
		return nil
	}
	return built
}

// NewWithPlatformServices wires an explicit service status reader (S-431
// tests).
func NewWithPlatformServices(cfg *config.Config, store Store, reader PlatformServiceStatuses) http.Handler {
	return newServer(cfg, store, serverDeps{platformServices: reader})
}

// serviceStatusCache serves one read of the services to every caller for
// serviceStatusTTL. A stale result is served while one background read
// refreshes it; only the first read after start-up is waited for, and
// concurrent first callers share it.
type serviceStatusCache struct {
	reader PlatformServiceStatuses
	now    func() time.Time

	mu      sync.Mutex
	result  []kube.ServiceStatus
	at      time.Time
	pending chan struct{} // closed when the running read finishes
}

func newServiceStatusCache(reader PlatformServiceStatuses) *serviceStatusCache {
	if reader == nil {
		return nil
	}
	return &serviceStatusCache{reader: reader, now: time.Now}
}

// get returns the services and when they were read. A nil cache has none.
func (c *serviceStatusCache) get(ctx context.Context) ([]kube.ServiceStatus, time.Time) {
	if c == nil {
		return nil, time.Time{}
	}
	c.mu.Lock()
	if c.result != nil {
		if c.now().Sub(c.at) >= serviceStatusTTL && c.pending == nil {
			c.startRead(ctx)
		}
		result, at := c.result, c.at
		c.mu.Unlock()
		return result, at
	}
	if c.pending == nil {
		c.startRead(ctx)
	}
	done := c.pending
	c.mu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
		return nil, time.Time{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result, c.at
}

// startRead runs one read in the background; c.mu is held. The read keeps
// the caller's values but not its cancellation: other callers wait on it.
func (c *serviceStatusCache) startRead(ctx context.Context) {
	done := make(chan struct{})
	c.pending = done
	go func() {
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serviceStatusTimeout)
		defer cancel()
		result := c.reader.ServiceStatuses(readCtx)
		c.mu.Lock()
		c.result, c.at, c.pending = result, c.now(), nil
		c.mu.Unlock()
		close(done)
	}()
}

// noteUserSeen records that a signed-in user made a request. The
// in-memory throttle keeps ordinary requests write-free; the store's own
// guard holds across replicas. The write runs in the background so no
// request waits for it.
func (s *Server) noteUserSeen(ctx context.Context, userID string) {
	if userID == "" {
		return
	}
	now := time.Now()
	if last, ok := s.userSeen.Load(userID); ok && now.Sub(last.(time.Time)) < userSeenGap {
		return
	}
	s.userSeen.Store(userID, now)
	go func() {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := s.store.TouchUserSeen(writeCtx, userID, now, userSeenGap); err != nil {
			// Forget the stamp so the next request tries again.
			s.userSeen.Delete(userID)
			slog.Warn("record user last seen", "error", err)
		}
	}()
}

// DashboardService is one platform service. Status is healthy, degraded,
// down, stopped or unknown (could not be read).
type DashboardService struct {
	ID            string     `json:"id"`
	Status        string     `json:"status"`
	Version       string     `json:"version,omitempty"`
	CopiesReady   int        `json:"copies_ready"`
	CopiesDesired int        `json:"copies_desired"`
	UpSince       *time.Time `json:"up_since,omitempty"`
	Restarts      int        `json:"restarts"`
	LastRestartAt *time.Time `json:"last_restart_at,omitempty"`
}

// DashboardStorage is the Storage card. MemoriesEstimated: the count is
// the database's estimate, not an exact count.
type DashboardStorage struct {
	DatabaseBytes     int64 `json:"database_bytes"`
	MemoryBytes       int64 `json:"memory_bytes"`
	Memories          int64 `json:"memories"`
	MemoriesEstimated bool  `json:"memories_estimated"`
}

// DashboardUsers is the Users card (platform admins only).
type DashboardUsers struct {
	Total         int `json:"total"`
	Active        int `json:"active"`
	WindowMinutes int `json:"window_minutes"`
}

// DashboardAttention holds the server-side Needs attention counts. The
// admin-only one is omitted for members.
type DashboardAttention struct {
	AccessRequests      int  `json:"access_requests"`
	UndeliveredMessages *int `json:"undelivered_messages,omitempty"`
}

// DashboardError is one Recent errors row.
type DashboardError struct {
	ID           string    `json:"id"`
	Timestamp    time.Time `json:"timestamp"`
	Action       string    `json:"action"`
	SquadID      string    `json:"squad_id,omitempty"`
	SquadName    string    `json:"squad_name,omitempty"`
	ResourceType string    `json:"resource_type,omitempty"`
	ResourceID   string    `json:"resource_id,omitempty"`
	AgentName    string    `json:"agent_name,omitempty"`
}

// DashboardErrors is the Recent errors table: the newest rows and how
// many there were in the window (capped; Capped says there may be more).
type DashboardErrors struct {
	WindowHours int              `json:"window_hours"`
	Count       int              `json:"count"`
	Capped      bool             `json:"capped"`
	Items       []DashboardError `json:"items"`
}

// DashboardHealthPayload is GET /dashboard/health.
type DashboardHealthPayload struct {
	Scope        string                `json:"scope"`
	CheckedAt    *time.Time            `json:"checked_at,omitempty"`
	Services     []DashboardService    `json:"services"`
	Storage      *DashboardStorage     `json:"storage,omitempty"`
	Users        *DashboardUsers       `json:"users,omitempty"`
	Attention    DashboardAttention    `json:"attention"`
	RecentErrors DashboardErrors       `json:"recent_errors"`
	Budget       *userBudgetStatusView `json:"budget,omitempty"`
}

func (s *Server) getDashboardHealth(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r.Context())
	if u == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
		return
	}
	isAdmin := u.Role == domain.RolePlatformAdmin
	ctx := r.Context()
	payload := DashboardHealthPayload{Scope: "personal", Services: []DashboardService{}}
	if isAdmin {
		payload.Scope = "all"
	}

	services, at := s.serviceStatuses.get(ctx)
	for _, svc := range services {
		payload.Services = append(payload.Services, DashboardService(svc))
	}
	if !at.IsZero() {
		payload.CheckedAt = &at
	}

	if stats, err := s.store.PlatformStorage(ctx); err != nil {
		slog.Warn("dashboard storage", "error", err)
	} else if stats.Measured {
		payload.Storage = &DashboardStorage{
			DatabaseBytes: stats.DatabaseBytes, MemoryBytes: stats.MemoryBytes,
			Memories: stats.Memories, MemoriesEstimated: true,
		}
	}

	squads, err := s.dashboardSquads(r, u.ID, isAdmin)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.fillDashboardAttention(ctx, u, isAdmin, &payload); err != nil {
		writeStorageError(w, err)
		return
	}
	errs, err := s.dashboardRecentErrors(ctx, squads, isAdmin)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	payload.RecentErrors = errs

	if budget, err := s.buildUserBudgetStatus(r, u, mtdStartUTC(time.Now())); err == nil {
		payload.Budget = &budget
	}
	writeJSON(w, http.StatusOK, payload)
}

// fillDashboardAttention sets the Users card and the attention counts.
func (s *Server) fillDashboardAttention(ctx context.Context, u *domain.User, isAdmin bool, payload *DashboardHealthPayload) error {
	owner, err := s.store.ListGrantRequests(ctx, storage.GrantRequestFilter{
		State: string(domain.GrantRequestPendingOwner), OwnerUserID: u.ID,
	})
	if err != nil {
		return err
	}
	payload.Attention.AccessRequests = len(owner)
	if !isAdmin {
		return nil
	}

	total, active, err := s.store.CountUsersSeen(ctx, time.Now().Add(-activeUserWindow))
	if err != nil {
		return err
	}
	payload.Users = &DashboardUsers{Total: total, Active: active, WindowMinutes: int(activeUserWindow / time.Minute)}

	adminQueue, err := s.store.ListGrantRequests(ctx, storage.GrantRequestFilter{State: string(domain.GrantRequestPendingAdmin)})
	if err != nil {
		return err
	}
	payload.Attention.AccessRequests += len(adminQueue)

	dead, err := s.store.ListDeadLetters(ctx, domain.DeadLetterFilter{Limit: attentionCountCap})
	if err != nil {
		return err
	}
	undelivered := len(dead)
	payload.Attention.UndeliveredMessages = &undelivered
	return nil
}

// dashboardRecentErrors lists the failure audit rows of the last 24 hours
// in the caller's squads (all of them for admins).
func (s *Server) dashboardRecentErrors(ctx context.Context, squads []*domain.Squad, isAdmin bool) (DashboardErrors, error) {
	out := DashboardErrors{WindowHours: int(recentErrorWindow / time.Hour), Items: []DashboardError{}}
	names := make(map[string]string, len(squads))
	for _, sq := range squads {
		names[sq.ID] = sq.Name
	}
	q := storage.AuditQuery{
		Actions: dashboardErrorActions,
		Since:   time.Now().Add(-recentErrorWindow),
		Limit:   recentErrorCountCap,
	}
	if !isAdmin {
		q.SquadIDs = make([]string, 0, len(squads))
		for _, sq := range squads {
			q.SquadIDs = append(q.SquadIDs, sq.ID)
		}
	}
	rows, err := s.store.QueryAudit(ctx, q)
	if err != nil {
		return out, err
	}
	out.Count = len(rows)
	out.Capped = len(rows) >= recentErrorCountCap
	agentNames := map[string]string{}
	for _, row := range rows[:min(len(rows), recentErrorShown)] {
		out.Items = append(out.Items, s.dashboardErrorItem(ctx, row, names, agentNames))
	}
	return out, nil
}

// dashboardErrorItem maps one audit row to a Recent errors row, resolving
// the squad and agent names (S-431 split from dashboardRecentErrors).
func (s *Server) dashboardErrorItem(ctx context.Context, row *domain.AuditEntry, names, agentNames map[string]string) DashboardError {
	item := DashboardError{
		ID: row.ID, Timestamp: row.Timestamp, Action: row.Action,
		SquadID: row.SquadID, SquadName: names[row.SquadID],
		ResourceType: row.ResourceType, ResourceID: row.ResourceID,
	}
	if item.SquadName == "" && row.SquadID != "" {
		if sq, err := s.store.GetSquad(ctx, row.SquadID); err == nil && sq != nil {
			item.SquadName = sq.Name
		}
	}
	if row.ResourceType == "agent" && row.ResourceID != "" {
		item.AgentName = s.dashboardAgentName(ctx, agentNames, row.ResourceID)
	}
	return item
}

// dashboardAgentName resolves an agent's name once per request.
func (s *Server) dashboardAgentName(ctx context.Context, cache map[string]string, agentID string) string {
	if name, ok := cache[agentID]; ok {
		return name
	}
	name := ""
	if agent, err := s.store.GetAgent(ctx, agentID); err == nil && agent != nil {
		name = agent.Name
	}
	cache[agentID] = name
	return name
}

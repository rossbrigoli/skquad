package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/k8sname"
)

const (
	defaultMessageMaxAttempts = 3
	defaultMessageRetryDelay  = 30 * time.Second
	defaultMessageTTL         = 24 * time.Hour
	maxMessageTerminalReason  = 500
)

// MemoryStore is a process-local store used for development and handler tests.
// It is intentionally simple; production persistence belongs in the Postgres
// implementation.
type MemoryStore struct {
	mu sync.RWMutex

	// chatSink receives chat stream payloads (ADR-0031).
	chatSink ChatStreamSink

	users           map[string]*domain.User
	usersByEmail    map[string]string
	usersByOIDC     map[string]string
	squads          map[string]*domain.Squad
	agents          map[string]*domain.Agent
	identities      map[string]*domain.AgentIdentity
	identityAgent   map[string]string
	boards          map[string]*domain.Board
	boardsBySquad   map[string]string
	grants          map[string]*domain.AccessGrant
	grantRequests   map[string]*domain.GrantRequest
	pendingConfirms map[string]*domain.PendingConfirmation
	standingGrants  map[string]*domain.StandingGrant
	aiProviders     map[string]*domain.AIProvider
	aiModels        map[string]*domain.AIModel
	userModelGrants map[string]*domain.UserModelGrant
	grantPair       map[string]string // userID|modelID -> grant id
	resources       map[string]*domain.RegistryResource
	permissions     map[string]*domain.AgentPermission
	metering        map[string]*domain.MeteringEvent
	wakeLatency     map[string]*domain.WakeLatencyEvent
	wakeLatencyKey  map[string]string // agent|containerStart -> wake event id
	auditLog        map[string]*domain.AuditEntry
	tasks           map[string]*domain.Task
	// taskDeps (S-278): taskID -> set of depends-on task IDs.
	taskDeps    map[string]map[string]bool
	taskExecs   map[string]*domain.TaskExecution
	agentMemory map[string]*domain.AgentMemory
	// S-461: memory compaction plans and their batches ("plan:seq" ->
	// payload sha). Allocated on first use.
	compactionPlans   map[string]*domain.MemoryCompactionPlan
	compactionBatches map[string]string
	// lastSeen (S-431) is users.last_seen_at.
	lastSeen map[string]time.Time
	messages map[string]*domain.Message
	inbox    map[string]*domain.InboxMessage
	// S-216: inbox attachments, keyed by attachment id. Cascade with
	// the message delete mirrors the Postgres ON DELETE CASCADE.
	inboxAttachments map[string]*domain.InboxAttachment
	// TG-11 slice D: drift-check report history (mirrors the Postgres
	// drift_reports table). Append-only.
	driftReports []*domain.DriftReport
	// S-281: cron scheduled jobs (mirrors the Postgres scheduled_jobs
	// table, migration 0057).
	scheduledJobs map[string]*domain.ScheduledJob
	// scheduledJobOrder keeps creation order for ListScheduledJobs
	// (map iteration would otherwise randomize it).
	scheduledJobOrder []string
	// S-330: wait_for watches (mirrors the Postgres waits table,
	// migration 0074); waitsOrder keeps creation order for ListWaits.
	waits         map[string]*domain.Wait
	waitsOrder    []string
	notifications map[string]*domain.Notification
	// S-199: per-user notification mute lists, mirroring the Postgres
	// user_notification_preferences table. Absent key ⇒ all enabled.
	notifPrefs map[string][]domain.NotificationType
	k8sOutbox  map[string]*domain.KubernetesOutboxEvent

	// S-203 WP1: per-user monthly budgets, mirroring the Postgres
	// user_budgets table (migration 0036).
	userBudgets map[string]*domain.UserBudget

	// S-203 WP3: budget enforcement state, mirroring budget_blocks and
	// budget_notify_markers (migration 0037). Key for the marker set is
	// "userID|period|marker".
	budgetBlocks        map[string]*domain.BudgetBlock
	budgetNotifyMarkers map[string]bool

	// S-PROMPT WP2: organization tier settings (single-row, mirroring
	// the Postgres instance_settings table) and the append-only revision
	// history. Revisions are never pruned (retention: forever).
	instanceSettings *domain.InstanceSettings
	promptRevisions  []*domain.PromptRevision

	// BT-2 (ADR-0012): built-in platform tool config, mirroring the
	// Postgres builtin_tools_config table. Seeded disabled.
	builtinTools map[string]*domain.BuiltinToolConfig

	// S-390 (ADR-0023): per-agent built-in tool grants, mirroring the
	// Postgres agent_builtin_grants table (migration 0076):
	// agentID -> tool name -> row.
	builtinGrants map[string]map[string]*memBuiltinGrant
	// S-457: agent_exec_settings rows (absent = tier low, no list).
	execSettings map[string]domain.ExecSettings
	// parkedSystemWeb mirrors agent_system_web_parked: the constraints
	// of a system-web grant removed with web_fetch, restored on re-grant.
	parkedSystemWeb map[string]json.RawMessage

	// S-158: admin-managed prompt templates, mirroring the Postgres
	// prompt_templates table.
	promptTemplates map[string]*domain.PromptTemplate

	// S-183: platform-admin key/value settings, mirroring the Postgres
	// platform_settings table (migration 0026). Seeded with the
	// 15-minute scale-to-zero default the migration seeds.
	platformSettings map[string]string

	// S-194: image uploads (chat + task attachments), mirroring the
	// Postgres uploads table (migration 0028).
	uploads map[string]*domain.Upload

	// ADR-0024: tool events and the check's verdict per execution id,
	// mirroring task_tool_events and the task_executions tool_events_*
	// columns (migration 0078). A missing entry is a pending execution
	// with no events.
	toolEvents map[string]*memToolEvents
}

// NewMemoryStore creates an empty development store.
func NewMemoryStore() *MemoryStore {
	store := &MemoryStore{
		users:               map[string]*domain.User{},
		usersByEmail:        map[string]string{},
		usersByOIDC:         map[string]string{},
		squads:              map[string]*domain.Squad{},
		agents:              map[string]*domain.Agent{},
		identities:          map[string]*domain.AgentIdentity{},
		identityAgent:       map[string]string{},
		boards:              map[string]*domain.Board{},
		boardsBySquad:       map[string]string{},
		grants:              map[string]*domain.AccessGrant{},
		grantRequests:       map[string]*domain.GrantRequest{},
		pendingConfirms:     map[string]*domain.PendingConfirmation{},
		standingGrants:      map[string]*domain.StandingGrant{},
		aiProviders:         map[string]*domain.AIProvider{},
		aiModels:            map[string]*domain.AIModel{},
		userModelGrants:     map[string]*domain.UserModelGrant{},
		grantPair:           map[string]string{},
		resources:           map[string]*domain.RegistryResource{},
		permissions:         map[string]*domain.AgentPermission{},
		metering:            map[string]*domain.MeteringEvent{},
		wakeLatency:         map[string]*domain.WakeLatencyEvent{},
		wakeLatencyKey:      map[string]string{},
		auditLog:            map[string]*domain.AuditEntry{},
		tasks:               map[string]*domain.Task{},
		scheduledJobs:       map[string]*domain.ScheduledJob{},
		waits:               map[string]*domain.Wait{},
		taskDeps:            map[string]map[string]bool{},
		taskExecs:           map[string]*domain.TaskExecution{},
		agentMemory:         map[string]*domain.AgentMemory{},
		lastSeen:            map[string]time.Time{},
		messages:            map[string]*domain.Message{},
		inbox:               map[string]*domain.InboxMessage{},
		inboxAttachments:    map[string]*domain.InboxAttachment{},
		notifications:       map[string]*domain.Notification{},
		notifPrefs:          map[string][]domain.NotificationType{},
		k8sOutbox:           map[string]*domain.KubernetesOutboxEvent{},
		userBudgets:         map[string]*domain.UserBudget{},
		budgetBlocks:        map[string]*domain.BudgetBlock{},
		budgetNotifyMarkers: map[string]bool{},
		instanceSettings:    &domain.InstanceSettings{},
		promptRevisions:     []*domain.PromptRevision{},
		builtinTools:        map[string]*domain.BuiltinToolConfig{},
		builtinGrants:       map[string]map[string]*memBuiltinGrant{},
		execSettings:        map[string]domain.ExecSettings{},
		parkedSystemWeb:     map[string]json.RawMessage{},
		promptTemplates:     map[string]*domain.PromptTemplate{},
		uploads:             map[string]*domain.Upload{},
		toolEvents:          map[string]*memToolEvents{},
	}
	store.platformSettings = map[string]string{
		domain.PlatformSettingIdleScaleToZeroSeconds: "900",
	}
	store.seedBuiltinToolsLocked()
	return store
}

func (m *MemoryStore) enqueueKubernetesOutboxLocked(aggregateType, aggregateID, operation string, payload domain.KubernetesOutboxPayload) {
	raw, _ := json.Marshal(payload)
	now := time.Now().UTC()
	event := &domain.KubernetesOutboxEvent{
		ID:            uuid.NewString(),
		AggregateType: aggregateType,
		AggregateID:   aggregateID,
		Operation:     operation,
		Payload:       raw,
		Status:        domain.KubernetesOutboxPending,
		NextAttemptAt: now,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	m.k8sOutbox[event.ID] = event
}

func (m *MemoryStore) enqueueSquadOutboxLocked(operation string, squad *domain.Squad) {
	m.enqueueKubernetesOutboxLocked(domain.KubernetesAggregateSquad, squad.ID, operation, domain.KubernetesOutboxPayload{Squad: cloneSquad(squad)})
}

func (m *MemoryStore) enqueueAgentOutboxLocked(operation string, agent *domain.Agent) {
	var identity *domain.AgentIdentity
	if identityID, ok := m.identityAgent[agent.ID]; ok {
		identity = cloneAgentIdentity(m.identities[identityID])
	}
	m.enqueueKubernetesOutboxLocked(domain.KubernetesAggregateAgent, agent.ID, operation, domain.KubernetesOutboxPayload{
		Agent:    cloneAgent(agent),
		Identity: identity,
	})
}

func (m *MemoryStore) GetUser(_ context.Context, id string) (*domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneUser(u), nil
}

func (m *MemoryStore) GetUserByEmail(_ context.Context, email string) (*domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id, ok := m.usersByEmail[strings.ToLower(email)]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneUser(m.users[id]), nil
}

func (m *MemoryStore) UpsertUser(_ context.Context, u *domain.User) (*domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	email := strings.ToLower(strings.TrimSpace(u.Email))
	oidcKey := userOIDCKey(u.OIDCIssuer, u.OIDCSubject)
	if oidcKey != "" {
		if id, ok := m.usersByOIDC[oidcKey]; ok {
			existing := cloneUser(m.users[id])
			existing.Email = email
			existing.EmailVerified = u.EmailVerified
			if u.Name != "" {
				existing.Name = u.Name
			}
			m.users[id] = existing
			m.usersByEmail[email] = id
			return cloneUser(existing), nil
		}
	}
	if oidcKey == "" {
		if id, ok := m.usersByEmail[email]; ok {
			existing := cloneUser(m.users[id])
			if u.Name != "" {
				existing.Name = u.Name
			}
			m.users[id] = existing
			return cloneUser(existing), nil
		}
	}

	now := time.Now().UTC()
	created := cloneUser(u)
	created.ID = uuid.NewString()
	created.Email = email
	created.OIDCIssuer = strings.TrimSpace(u.OIDCIssuer)
	created.OIDCSubject = strings.TrimSpace(u.OIDCSubject)
	if created.Role == "" {
		created.Role = domain.RoleUser
	}
	created.CreatedAt = now
	m.users[created.ID] = created
	m.usersByEmail[email] = created.ID
	if oidcKey != "" {
		m.usersByOIDC[oidcKey] = created.ID
	}
	return cloneUser(created), nil
}

func (m *MemoryStore) SetUserRole(ctx context.Context, id string, role domain.Role) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !role.Valid() {
		return ErrConflict
	}
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	u.Role = role
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) ListUsers(_ context.Context) ([]*domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.User, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, cloneUser(u))
	}
	slices.SortFunc(out, func(a, b *domain.User) int {
		return strings.Compare(a.Email, b.Email)
	})
	return out, nil
}

func (m *MemoryStore) CreateSquad(ctx context.Context, s *domain.Squad) (*domain.Squad, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.squads {
		if existing.OwnerID == s.OwnerID && strings.EqualFold(existing.Name, s.Name) {
			return nil, ErrConflict
		}
	}

	now := time.Now().UTC()
	created := cloneSquad(s)
	created.ID = uuid.NewString()
	if created.Status == "" {
		created.Status = domain.SquadActive
	}
	created.CreatedAt = now
	created.UpdatedAt = now
	m.squads[created.ID] = created

	board := &domain.Board{ID: uuid.NewString(), SquadID: created.ID, CreatedAt: now}
	m.boards[board.ID] = board
	m.boardsBySquad[created.ID] = board.ID
	// S-158: a squad born with a prompt (e.g. from a template) records its
	// first revision alongside the row insert.
	if intent := DrainPromptRevision(ctx); intent != nil && created.Prompt != "" {
		intent.ScopeID = created.ID
		m.appendPromptRevisionLocked(intent, created.Prompt)
	}
	m.enqueueSquadOutboxLocked(domain.KubernetesOpUpsertSquad, created)
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneSquad(created), nil
}

func (m *MemoryStore) GetSquad(_ context.Context, id string) (*domain.Squad, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.squads[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneSquad(s), nil
}

func (m *MemoryStore) GetSquadByName(_ context.Context, ownerID, name string) (*domain.Squad, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.squads {
		if s.OwnerID == ownerID && strings.EqualFold(s.Name, name) {
			return cloneSquad(s), nil
		}
	}
	return nil, ErrNotFound
}

// SquadNamespaceExists reports whether any squad already owns the namespace.
func (m *MemoryStore) SquadNamespaceExists(_ context.Context, namespace string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.squads {
		if s.Namespace == namespace {
			return true, nil
		}
	}
	return false, nil
}

// GetAgentByNameForOwner finds an agent by name across every squad owned by
// ownerID (S-156 per-user agent name uniqueness).
func (m *MemoryStore) GetAgentByNameForOwner(_ context.Context, ownerID, name string) (*domain.Agent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, a := range m.agents {
		s, ok := m.squads[a.SquadID]
		if ok && s.OwnerID == ownerID && strings.EqualFold(a.Name, name) {
			return cloneAgent(a), nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpdateSquad(ctx context.Context, s *domain.Squad) (*domain.Squad, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.squads[s.ID]
	if !ok {
		return nil, ErrNotFound
	}
	for _, other := range m.squads {
		if other.ID != s.ID && other.OwnerID == existing.OwnerID && strings.EqualFold(other.Name, s.Name) {
			return nil, ErrConflict
		}
	}
	updated := cloneSquad(s)
	updated.OwnerID = existing.OwnerID
	updated.Namespace = existing.Namespace
	updated.CreatedAt = existing.CreatedAt
	updated.UpdatedAt = time.Now().UTC()
	// ADR-0029: the stored egress stays; only SetSquadEgress changes it.
	keptEgress, err := operatingModelKeepingEgress(updated.OperatingModel, existing.OperatingModel)
	if err != nil {
		return nil, err
	}
	updated.OperatingModel = keptEgress
	if intent := DrainPromptRevision(ctx); intent != nil && existing.Prompt != updated.Prompt {
		m.appendPromptRevisionLocked(intent, updated.Prompt)
	}
	m.squads[s.ID] = updated
	m.enqueueSquadOutboxLocked(domain.KubernetesOpUpsertSquad, updated)
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneSquad(updated), nil
}

// operatingModelKeepingEgress returns next with the "egress" key of
// stored (or none, when stored has none), as the Postgres UpdateSquad does.
func operatingModelKeepingEgress(next, stored json.RawMessage) (json.RawMessage, error) {
	model := map[string]json.RawMessage{}
	if len(next) > 0 {
		if err := json.Unmarshal(next, &model); err != nil {
			return nil, fmt.Errorf("operating_model: %w", err)
		}
		if model == nil {
			model = map[string]json.RawMessage{}
		}
	}
	delete(model, "egress")
	var old map[string]json.RawMessage
	if len(stored) > 0 && json.Unmarshal(stored, &old) == nil {
		if e, ok := old["egress"]; ok {
			model["egress"] = e
		}
	}
	return json.Marshal(model)
}

// SetSquadEgress implements Store.SetSquadEgress.
func (m *MemoryStore) SetSquadEgress(ctx context.Context, squadID string, egress domain.SquadEgress, expectedETag string) (*domain.Squad, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.squads[squadID]
	if !ok {
		return nil, ErrNotFound
	}
	current, err := domain.SquadEgressFromOperatingModel(existing.OperatingModel)
	if err != nil {
		return nil, err
	}
	if domain.SquadEgressETag(current) != expectedETag {
		return nil, ErrPreconditionFailed
	}
	model, err := domain.OperatingModelWithEgress(existing.OperatingModel, egress)
	if err != nil {
		return nil, err
	}
	updated := cloneSquad(existing)
	updated.OperatingModel = model
	updated.UpdatedAt = time.Now().UTC()
	m.squads[squadID] = updated
	m.enqueueSquadOutboxLocked(domain.KubernetesOpUpsertSquad, updated)
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneSquad(updated), nil
}

// GetBoardPolicy returns the raw squad board-policy document (ADR-0016 D8).
func (m *MemoryStore) GetBoardPolicy(_ context.Context, squadID string) (domain.BoardPolicy, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.squads[squadID]
	if !ok {
		return domain.BoardPolicy{}, ErrNotFound
	}
	return cloneBoardPolicy(s.BoardPolicy), nil
}

// UpdateBoardPolicy replaces the whole board-policy document (S-289).
// Board policy is control-plane-only state (transition guards read it at
// transition time), so no Kubernetes outbox event is enqueued.
func (m *MemoryStore) UpdateBoardPolicy(ctx context.Context, squadID string, policy domain.BoardPolicy) (*domain.Squad, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.squads[squadID]
	if !ok {
		return nil, ErrNotFound
	}
	updated := cloneSquad(existing)
	updated.BoardPolicy = cloneBoardPolicy(policy)
	updated.UpdatedAt = time.Now().UTC()
	m.squads[squadID] = updated
	m.drainPendingAuditsLocked(ctx, squadID)
	return cloneSquad(updated), nil
}

func (m *MemoryStore) DeleteSquad(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	squad, ok := m.squads[id]
	if !ok {
		return ErrNotFound
	}
	for _, agent := range m.agents {
		if agent.SquadID == id {
			m.enqueueAgentOutboxLocked(domain.KubernetesOpDeleteAgent, agent)
		}
	}
	m.enqueueSquadOutboxLocked(domain.KubernetesOpDeleteSquad, squad)
	delete(m.squads, id)
	if boardID, ok := m.boardsBySquad[id]; ok {
		m.deleteSquadBoardLocked(boardID, id)
	}
	m.deleteSquadAgentsLocked(id)
	m.deleteSquadGrantsLocked(id)
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

// deleteSquadBoardLocked removes the squad's board and all of its tasks.
func (m *MemoryStore) deleteSquadBoardLocked(boardID, squadID string) {
	delete(m.boards, boardID)
	delete(m.boardsBySquad, squadID)
	for taskID, task := range m.tasks {
		if task.BoardID == boardID {
			delete(m.tasks, taskID)
		}
	}
}

// deleteSquadAgentsLocked removes the squad's agents and their identities.
func (m *MemoryStore) deleteSquadAgentsLocked(squadID string) {
	for agentID, agent := range m.agents {
		if agent.SquadID == squadID {
			if identityID, ok := m.identityAgent[agentID]; ok {
				delete(m.identities, identityID)
				delete(m.identityAgent, agentID)
			}
			delete(m.agents, agentID)
			delete(m.builtinGrants, agentID)   // FK cascade
			delete(m.execSettings, agentID)    // FK cascade
			delete(m.parkedSystemWeb, agentID) // FK cascade
		}
	}
}

// deleteSquadGrantsLocked removes permission grants scoped to the squad.
func (m *MemoryStore) deleteSquadGrantsLocked(squadID string) {
	for grantID, grant := range m.grants {
		if grant.SquadID == squadID {
			delete(m.grants, grantID)
		}
	}
}

func (m *MemoryStore) ListSquads(_ context.Context, ownerID string) ([]*domain.Squad, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.Squad, 0, len(m.squads))
	for _, s := range m.squads {
		if ownerID == "" || s.OwnerID == ownerID {
			out = append(out, cloneSquad(s))
		}
	}
	slices.SortFunc(out, func(a, b *domain.Squad) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (m *MemoryStore) CreateAgent(ctx context.Context, a *domain.Agent) (*domain.Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.squads[a.SquadID]; !ok {
		return nil, ErrNotFound
	}
	// S-156: agent names are unique per USER (across all their squads),
	// not merely per squad.
	ownerID := m.squads[a.SquadID].OwnerID
	for _, existing := range m.agents {
		if other, ok := m.squads[existing.SquadID]; ok && other.OwnerID == ownerID && strings.EqualFold(existing.Name, a.Name) {
			return nil, ErrConflict
		}
	}
	if err := validateAgentModelBinding(a); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	created := cloneAgent(a)
	created.ID = uuid.NewString()
	// S-261: fix the friendly workspace PVC name at creation (immutable,
	// same pattern as DeploymentName). Pre-existing agents keep '' and the
	// operator's legacy agent-<cr-name>-workspace fallback — live volumes
	// are never renamed.
	if created.WorkspacePVCName == "" {
		created.WorkspacePVCName = m.deriveWorkspacePVCNameLocked(created)
	}
	if created.Status == "" {
		created.Status = domain.AgentIdle
	}
	created.CreatedAt = now
	created.UpdatedAt = now
	// S-PROMPT WP2: an agent born with a prompt records its first revision
	// alongside the row insert.
	if intent := DrainPromptRevision(ctx); intent != nil && created.SystemPrompt != "" {
		intent.ScopeID = created.ID
		m.appendPromptRevisionLocked(intent, created.SystemPrompt)
	}
	m.agents[created.ID] = created
	// S-390: the new-agent default built-in grants (platform-applied, so
	// no granted_by) and the system-web grant derived from them, under
	// the same lock as the agent insert.
	defaults := domain.DefaultNewAgentBuiltinGrants()
	m.insertBuiltinGrantsLocked(created.ID, defaults, "")
	m.syncSystemWebGrantLocked(created.ID, slices.Contains(defaults, domain.BuiltinToolWebFetch))
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, created)
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneAgent(created), nil
}

// deriveWorkspacePVCNameLocked builds the S-261 friendly workspace PVC
// name (<owner>-<squad>-<agent>-workspace-<guid>) for a freshly created
// agent. Returns "" when the squad is unknown or the pieces cannot form a
// valid name — the operator's legacy fallback then applies. Callers must
// hold m.mu.
func (m *MemoryStore) deriveWorkspacePVCNameLocked(a *domain.Agent) string {
	squad, ok := m.squads[a.SquadID]
	if !ok {
		return ""
	}
	var ownerName, ownerEmail string
	if u, ok := m.users[squad.OwnerID]; ok {
		ownerName, ownerEmail = u.Name, u.Email
	}
	return k8sname.WorkspacePVCName(
		k8sname.OwnerSlug(ownerName, ownerEmail, squad.OwnerID),
		squad.Name, a.Name, a.ID,
	)
}

func (m *MemoryStore) GetAgent(_ context.Context, id string) (*domain.Agent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.agents[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneAgent(a), nil
}

func (m *MemoryStore) UpdateAgent(ctx context.Context, a *domain.Agent) (*domain.Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.agents[a.ID]
	if !ok {
		return nil, ErrNotFound
	}
	for _, other := range m.agents {
		// S-156: per-user uniqueness (see CreateAgent).
		aOwner, aOK := m.squads[existing.SquadID]
		oOwner, oOK := m.squads[other.SquadID]
		if other.ID != a.ID && aOK && oOK && aOwner.OwnerID == oOwner.OwnerID && strings.EqualFold(other.Name, a.Name) {
			return nil, ErrConflict
		}
	}
	if err := validateAgentModelBinding(a); err != nil {
		return nil, err
	}
	updated := cloneAgent(a)
	updated.SquadID = existing.SquadID
	updated.CreatedAt = existing.CreatedAt
	// S-261: the workspace PVC name is fixed at creation — updates can
	// never re-derive or clear it (renaming a live PVC is data loss).
	updated.WorkspacePVCName = existing.WorkspacePVCName
	updated.UpdatedAt = time.Now().UTC()
	if intent := DrainPromptRevision(ctx); intent != nil && existing.SystemPrompt != updated.SystemPrompt {
		m.appendPromptRevisionLocked(intent, updated.SystemPrompt)
	}
	m.agents[a.ID] = updated
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, updated)
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneAgent(updated), nil
}

func (m *MemoryStore) DeleteAgent(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, ok := m.agents[id]
	if !ok {
		return ErrNotFound
	}
	m.enqueueAgentOutboxLocked(domain.KubernetesOpDeleteAgent, agent)
	delete(m.agents, id)
	delete(m.builtinGrants, id)   // FK cascade
	delete(m.execSettings, id)    // FK cascade
	delete(m.parkedSystemWeb, id) // FK cascade
	if identityID, ok := m.identityAgent[id]; ok {
		delete(m.identities, identityID)
		delete(m.identityAgent, id)
	}
	for _, task := range m.tasks {
		if task.AssigneeAgentID == id {
			task.AssigneeAgentID = ""
			task.UpdatedAt = time.Now().UTC()
		}
	}
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) ListAgents(_ context.Context, squadID string) ([]*domain.Agent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.Agent{}
	for _, a := range m.agents {
		if a.SquadID == squadID {
			out = append(out, cloneAgent(a))
		}
	}
	slices.SortFunc(out, func(a, b *domain.Agent) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (m *MemoryStore) SetAgentStatus(_ context.Context, id string, status domain.AgentStatus) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.agents[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	unchanged := a.Status == status
	a.Status = status
	a.UpdatedAt = now
	// S-432: an unchanged status enqueues once per re-assert interval.
	if unchanged && m.agentOutboxRecentLocked(id, now) {
		return nil
	}
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, a)
	return nil
}

func (m *MemoryStore) CreateAgentIdentity(ctx context.Context, i *domain.AgentIdentity) (*domain.AgentIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, ok := m.agents[i.AgentID]
	if !ok {
		return nil, ErrNotFound
	}
	if _, ok := m.identityAgent[i.AgentID]; ok {
		return nil, ErrConflict
	}
	created := cloneAgentIdentity(i)
	created.ID = uuid.NewString()
	created.CreatedAt = time.Now().UTC()
	if created.Generation < 1 {
		created.Generation = 1
	}
	m.identities[created.ID] = created
	m.identityAgent[created.AgentID] = created.ID
	agent.IdentityID = created.ID
	agent.UpdatedAt = created.CreatedAt
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, agent)
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneAgentIdentity(created), nil
}

func (m *MemoryStore) GetAgentIdentity(_ context.Context, agentID string) (*domain.AgentIdentity, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	identityID, ok := m.identityAgent[agentID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneAgentIdentity(m.identities[identityID]), nil
}

func (m *MemoryStore) AgentCredentialHashExists(_ context.Context, credentialHash string) (bool, error) {
	if credentialHash == "" {
		return false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, identity := range m.identities {
		if identity.CredentialHash == credentialHash {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) RotateAgentIdentity(ctx context.Context, agentID string, credentialRef string, credentialHash string, virtualKeyRef string) (*domain.AgentIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	identityID, ok := m.identityAgent[agentID]
	if !ok {
		return nil, ErrNotFound
	}
	identity := m.identities[identityID]
	identity.CredentialRef = credentialRef
	identity.CredentialHash = credentialHash
	identity.VirtualKeyRef = virtualKeyRef
	identity.GatewayKeyToken = ""
	identity.GatewayKeyStatus = domain.GatewayKeyNone
	identity.RotatedAt = time.Now().UTC()
	// TG-2 generation-bound credentials: rotation bumps the epoch so
	// material issued under the old generation is visibly dead.
	identity.Generation = identity.Generation + 1
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, m.agents[agentID])
	m.drainPendingAuditsLocked(ctx, identity.ID)
	return cloneAgentIdentity(identity), nil
}

func (m *MemoryStore) SetAgentIdentityGatewayKey(_ context.Context, agentID string, token string, status domain.GatewayKeyStatus) (*domain.AgentIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	identityID, ok := m.identityAgent[agentID]
	if !ok {
		return nil, ErrNotFound
	}
	identity := m.identities[identityID]
	identity.GatewayKeyToken = token
	identity.GatewayKeyStatus = status
	return cloneAgentIdentity(identity), nil
}

func (m *MemoryStore) ListAllAgents(_ context.Context) ([]*domain.Agent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.Agent, 0, len(m.agents))
	for _, a := range m.agents {
		out = append(out, cloneAgent(a))
	}
	slices.SortFunc(out, func(a, b *domain.Agent) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (m *MemoryStore) CreateGrant(ctx context.Context, g *domain.AccessGrant) (*domain.AccessGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.squads[g.SquadID]; !ok {
		return nil, ErrNotFound
	}
	for _, existing := range m.grants {
		if existing.SquadID == g.SquadID && existing.GranteeType == g.GranteeType && existing.GranteeID == g.GranteeID {
			return nil, ErrConflict
		}
	}
	created := cloneGrant(g)
	created.ID = uuid.NewString()
	created.CreatedAt = time.Now().UTC()
	m.grants[created.ID] = created
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneGrant(created), nil
}

func (m *MemoryStore) GetGrant(_ context.Context, id string) (*domain.AccessGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	grant, ok := m.grants[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneGrant(grant), nil
}

func (m *MemoryStore) RevokeGrant(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.grants[id]; !ok {
		return ErrNotFound
	}
	delete(m.grants, id)
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) ListGrants(_ context.Context, squadID string) ([]*domain.AccessGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.AccessGrant{}
	for _, grant := range m.grants {
		if grant.SquadID == squadID {
			out = append(out, cloneGrant(grant))
		}
	}
	slices.SortFunc(out, func(a, b *domain.AccessGrant) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *MemoryStore) UserMayAccessSquad(_ context.Context, userID, squadID string, action string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if squad, ok := m.squads[squadID]; ok && squad.OwnerID == userID {
		return true, nil
	}
	for _, grant := range m.grants {
		if grant.SquadID == squadID && grant.GranteeType == domain.GranteeUser && grant.GranteeID == userID && grantAllows(grant.Permissions, action) {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) AgentMayMessageSquad(_ context.Context, agentID, squadID string, action string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, grant := range m.grants {
		if grant.SquadID == squadID && grant.GranteeType == domain.GranteeAgent && grant.GranteeID == agentID && grantAllows(grant.Permissions, action) {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) CreateAIProvider(ctx context.Context, p *domain.AIProvider) (*domain.AIProvider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.aiProviders {
		if strings.EqualFold(existing.Name, p.Name) {
			return nil, ErrConflict
		}
	}
	created := cloneAIProvider(p)
	created.ID = uuid.NewString()
	if created.Status == "" {
		created.Status = domain.ResourceActive
	}
	created.CreatedAt = time.Now().UTC()
	m.aiProviders[created.ID] = created
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneAIProvider(created), nil
}

func (m *MemoryStore) GetAIProvider(_ context.Context, id string) (*domain.AIProvider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	provider, ok := m.aiProviders[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneAIProvider(provider), nil
}

func (m *MemoryStore) UpdateAIProvider(ctx context.Context, p *domain.AIProvider) (*domain.AIProvider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.aiProviders[p.ID]
	if !ok {
		return nil, ErrNotFound
	}
	for _, other := range m.aiProviders {
		if other.ID != p.ID && strings.EqualFold(other.Name, p.Name) {
			return nil, ErrConflict
		}
	}
	updated := cloneAIProvider(p)
	updated.RegisteredBy = existing.RegisteredBy
	updated.CreatedAt = existing.CreatedAt
	m.aiProviders[p.ID] = updated
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneAIProvider(updated), nil
}

func (m *MemoryStore) DeprecateAIProvider(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	provider, ok := m.aiProviders[id]
	if !ok {
		return ErrNotFound
	}
	provider.Status = domain.ResourceDeprecated
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

// DeleteAIProvider hard-deletes the provider and revokes dangling grants (S-103).
// It is RESTRICTed while any ai_models still reference the provider's
// credential (ADR-0010 D2), mirroring the Postgres FK ON DELETE RESTRICT.
func (m *MemoryStore) DeleteAIProvider(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.aiProviders[id]; !ok {
		return ErrNotFound
	}
	for _, model := range m.aiModels {
		if model.ProviderID == id {
			return fmt.Errorf("%w: provider still has registered AI model %q", ErrConflict, model.DisplayName)
		}
	}
	delete(m.aiProviders, id)
	for key, perm := range m.permissions {
		if perm.ResourceType == domain.ResAIProvider && perm.ResourceID == id {
			delete(m.permissions, key)
		}
	}
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) ListAIProviders(_ context.Context) ([]*domain.AIProvider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.AIProvider, 0, len(m.aiProviders))
	for _, provider := range m.aiProviders {
		out = append(out, cloneAIProvider(provider))
	}
	slices.SortFunc(out, func(a, b *domain.AIProvider) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// CreateAIModel registers a model under an existing provider credential.
// The (provider_id, model_name) pair is unique, mirroring the Postgres
// UNIQUE constraint.
func (m *MemoryStore) CreateAIModel(ctx context.Context, model *domain.AIModel) (*domain.AIModel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.aiProviders[model.ProviderID]; !ok {
		return nil, ErrNotFound
	}
	for _, existing := range m.aiModels {
		if existing.ProviderID == model.ProviderID && existing.ModelName == model.ModelName {
			return nil, ErrConflict
		}
	}
	created := cloneAIModel(model)
	created.ID = uuid.NewString()
	if created.Status == "" {
		created.Status = domain.ResourceActive
	}
	if len(created.Pricing) == 0 {
		created.Pricing = json.RawMessage(`{}`)
	}
	created.CreatedAt = time.Now().UTC()
	m.aiModels[created.ID] = created
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneAIModel(created), nil
}

func (m *MemoryStore) GetAIModel(_ context.Context, id string) (*domain.AIModel, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	model, ok := m.aiModels[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneAIModel(model), nil
}

func (m *MemoryStore) ListAIModels(_ context.Context, status domain.ResourceStatus) ([]*domain.AIModel, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.AIModel, 0, len(m.aiModels))
	for _, model := range m.aiModels {
		if status == "" || model.Status == status {
			out = append(out, cloneAIModel(model))
		}
	}
	slices.SortFunc(out, func(a, b *domain.AIModel) int {
		return strings.Compare(a.DisplayName, b.DisplayName)
	})
	return out, nil
}

func (m *MemoryStore) UpdateAIModel(ctx context.Context, model *domain.AIModel) (*domain.AIModel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.aiModels[model.ID]
	if !ok {
		return nil, ErrNotFound
	}
	if _, ok := m.aiProviders[model.ProviderID]; !ok {
		return nil, ErrNotFound
	}
	for _, other := range m.aiModels {
		if other.ID != model.ID && other.ProviderID == model.ProviderID && other.ModelName == model.ModelName {
			return nil, ErrConflict
		}
	}
	updated := cloneAIModel(model)
	updated.RegisteredBy = existing.RegisteredBy
	updated.CreatedAt = existing.CreatedAt
	updated.UpdatedAt = time.Now().UTC()
	m.aiModels[model.ID] = updated
	if updated.ModelName != existing.ModelName {
		// S-458: bound agents' CRs carry the model name.
		for _, agent := range m.agents {
			if agent.AIModelID == model.ID || agent.FallbackAIModelID == model.ID {
				m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, agent)
			}
		}
	}
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneAIModel(updated), nil
}

func (m *MemoryStore) DeprecateAIModel(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	model, ok := m.aiModels[id]
	if !ok {
		return ErrNotFound
	}
	model.Status = domain.ResourceDeprecated
	model.UpdatedAt = time.Now().UTC()
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

// SetAIModelGatewayDeployment persists the gateway deployment id and
// fingerprint on the model row (S-303, S-437). Mirrors the Postgres
// targeted update.
func (m *MemoryStore) SetAIModelGatewayDeployment(_ context.Context, id, deploymentID, fingerprint string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	model, ok := m.aiModels[id]
	if !ok {
		return ErrNotFound
	}
	model.GatewayDeploymentID = deploymentID
	model.GatewayKeyFingerprint = fingerprint
	model.UpdatedAt = time.Now().UTC()
	return nil
}

// DeleteAIModel hard-deletes the model and cascades its user grants. It is
// RESTRICTed while any agent is bound to it (primary or fallback),
// mirroring the Postgres FK default (NO ACTION).
func (m *MemoryStore) DeleteAIModel(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.aiModels[id]; !ok {
		return ErrNotFound
	}
	for _, agent := range m.agents {
		if agent.AIModelID == id || agent.FallbackAIModelID == id {
			return fmt.Errorf("%w: agent %q is bound to this AI model", ErrConflict, agent.Name)
		}
	}
	delete(m.aiModels, id)
	for grantID, grant := range m.userModelGrants {
		if grant.AIModelID == id {
			delete(m.userModelGrants, grantID)
			delete(m.grantPair, grantPairKey(grant.GranteeUserID, grant.AIModelID))
		}
	}
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) GrantModelToUser(ctx context.Context, g *domain.UserModelGrant) (*domain.UserModelGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[g.GranteeUserID]; !ok {
		return nil, ErrNotFound
	}
	if _, ok := m.aiModels[g.AIModelID]; !ok {
		return nil, ErrNotFound
	}
	key := grantPairKey(g.GranteeUserID, g.AIModelID)
	if _, ok := m.userModelGrants[m.grantPair[key]]; ok {
		return nil, ErrConflict
	}
	created := cloneUserModelGrant(g)
	created.ID = uuid.NewString()
	created.CreatedAt = time.Now().UTC()
	m.userModelGrants[created.ID] = created
	m.grantPair[key] = created.ID
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneUserModelGrant(created), nil
}

func (m *MemoryStore) RevokeModelFromUser(ctx context.Context, userID string, aiModelID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := grantPairKey(userID, aiModelID)
	grantID, ok := m.grantPair[key]
	if !ok {
		return ErrNotFound
	}
	delete(m.userModelGrants, grantID)
	delete(m.grantPair, key)
	m.drainPendingAuditsLocked(ctx, grantID)
	return nil
}

func (m *MemoryStore) ListUserModelGrants(_ context.Context, userID string) ([]*domain.UserModelGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.UserModelGrant, 0)
	for _, grant := range m.userModelGrants {
		if grant.GranteeUserID == userID {
			out = append(out, cloneUserModelGrant(grant))
		}
	}
	sortUserModelGrants(out)
	return out, nil
}

func (m *MemoryStore) ListUsersGrantedModel(_ context.Context, aiModelID string) ([]*domain.UserModelGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.UserModelGrant, 0)
	for _, grant := range m.userModelGrants {
		if grant.AIModelID == aiModelID {
			out = append(out, cloneUserModelGrant(grant))
		}
	}
	sortUserModelGrants(out)
	return out, nil
}

func (m *MemoryStore) CreateResource(ctx context.Context, r *domain.RegistryResource) (*domain.RegistryResource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.resources {
		if existing.Type == r.Type && strings.EqualFold(existing.Name, r.Name) {
			return nil, ErrConflict
		}
	}
	created := cloneResource(r)
	created.ID = uuid.NewString()
	created.Type = domain.CanonicalResourceType(created.Type)
	if created.Status == "" {
		created.Status = domain.ResourceActive
	}
	if created.RiskTier == "" {
		created.RiskTier = "low"
	}
	if created.EgressClass == "" {
		created.EgressClass = "public"
	}
	if len(created.EndpointConfig) == 0 {
		created.EndpointConfig = json.RawMessage(`{}`)
	}
	if len(created.PolicyCeiling) == 0 {
		created.PolicyCeiling = json.RawMessage(`{}`)
	}
	created.CreatedAt = time.Now().UTC()
	m.resources[created.ID] = created
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneResource(created), nil
}

func (m *MemoryStore) GetResource(_ context.Context, typ domain.ResourceType, id string) (*domain.RegistryResource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	resource, ok := m.resources[id]
	if !ok || resource.Type != domain.CanonicalResourceType(typ) {
		return nil, ErrNotFound
	}
	return cloneResource(resource), nil
}

func (m *MemoryStore) GetResourceByID(_ context.Context, id string) (*domain.RegistryResource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	resource, ok := m.resources[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneResource(resource), nil
}

func (m *MemoryStore) UpdateResource(ctx context.Context, r *domain.RegistryResource) (*domain.RegistryResource, error) {
	return m.updateResource(ctx, r, false)
}

// UpdateResourceCheckingGrants: see the Postgres twin (S-389).
func (m *MemoryStore) UpdateResourceCheckingGrants(ctx context.Context, r *domain.RegistryResource) (*domain.RegistryResource, error) {
	return m.updateResource(ctx, r, true)
}

func (m *MemoryStore) updateResource(ctx context.Context, r *domain.RegistryResource, checkGrants bool) (*domain.RegistryResource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.resources[r.ID]
	if !ok || existing.Type != domain.CanonicalResourceType(r.Type) {
		return nil, ErrNotFound
	}
	if checkGrants {
		if conflicts := ceilingConflictsFor(r, m.permissionsByResourceLocked(existing.Type, r.ID)); len(conflicts) > 0 {
			return nil, &CeilingConflictsError{Conflicts: conflicts}
		}
	}
	for _, other := range m.resources {
		if other.ID != r.ID && other.Type == existing.Type && strings.EqualFold(other.Name, r.Name) {
			return nil, ErrConflict
		}
	}
	updated := cloneResource(r)
	updated.Type = existing.Type
	updated.RegisteredBy = existing.RegisteredBy
	updated.CreatedAt = existing.CreatedAt
	m.resources[r.ID] = updated
	if agentCRFieldsChanged(existing, updated) {
		m.enqueueUpsertsForResourceGrantsLocked(updated.Type, updated.ID)
	}
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneResource(updated), nil
}

// enqueueUpsertsForResourceGrantsLocked re-syncs the CR of every agent
// granted the resource (S-375; see the Postgres twin).
func (m *MemoryStore) enqueueUpsertsForResourceGrantsLocked(typ domain.ResourceType, id string) {
	canon := domain.CanonicalResourceType(typ)
	seen := map[string]bool{}
	ids := []string{}
	for _, perm := range m.permissions {
		if perm.ResourceType == canon && perm.ResourceID == id && !seen[perm.AgentID] {
			seen[perm.AgentID] = true
			ids = append(ids, perm.AgentID)
		}
	}
	slices.Sort(ids)
	for _, agentID := range ids {
		if agent, ok := m.agents[agentID]; ok {
			m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, agent)
		}
	}
}

func (m *MemoryStore) DeprecateResource(ctx context.Context, typ domain.ResourceType, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	resource, ok := m.resources[id]
	if !ok || resource.Type != domain.CanonicalResourceType(typ) {
		return ErrNotFound
	}
	resource.Status = domain.ResourceDeprecated
	m.enqueueUpsertsForResourceGrantsLocked(typ, id)
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

// DeleteResource hard-deletes the registry resource and revokes every agent
// grant that references it (S-103).
func (m *MemoryStore) DeleteResource(ctx context.Context, typ domain.ResourceType, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	resource, ok := m.resources[id]
	if !ok || resource.Type != domain.CanonicalResourceType(typ) {
		return ErrNotFound
	}
	m.enqueueUpsertsForResourceGrantsLocked(typ, id)
	delete(m.resources, id)
	canon := domain.CanonicalResourceType(typ)
	for key, perm := range m.permissions {
		if perm.ResourceType == canon && perm.ResourceID == id {
			delete(m.permissions, key)
		}
	}
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) ListResources(_ context.Context, typ domain.ResourceType) ([]*domain.RegistryResource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.RegistryResource{}
	canon := domain.CanonicalResourceType(typ)
	for _, resource := range m.resources {
		if resource.Type == canon {
			out = append(out, cloneResource(resource))
		}
	}
	slices.SortFunc(out, func(a, b *domain.RegistryResource) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (m *MemoryStore) GrantAgentPermission(ctx context.Context, p *domain.AgentPermission) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[p.AgentID]; !ok {
		return ErrNotFound
	}
	if err := m.checkGrantCeilingsLocked(ctx, []domain.AgentPermission{*p}); err != nil {
		return err
	}
	key := permissionKey(p.AgentID, domain.CanonicalResourceType(p.ResourceType), p.ResourceID)
	if _, ok := m.permissions[key]; ok {
		return nil
	}
	created := cloneAgentPermission(p)
	created.ID = uuid.NewString()
	created.ResourceType = domain.CanonicalResourceType(created.ResourceType)
	if len(created.Constraints) == 0 {
		created.Constraints = json.RawMessage(`{}`)
	}
	created.CreatedAt = time.Now().UTC()
	m.permissions[key] = created
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, m.agents[p.AgentID])
	return nil
}

func (m *MemoryStore) RevokeAgentPermission(_ context.Context, agentID string, typ domain.ResourceType, resourceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return ErrNotFound
	}
	key := permissionKey(agentID, domain.CanonicalResourceType(typ), resourceID)
	if _, ok := m.permissions[key]; ok {
		delete(m.permissions, key)
		m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, m.agents[agentID])
	}
	return nil
}

func (m *MemoryStore) ListAgentPermissions(_ context.Context, agentID string) ([]*domain.AgentPermission, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	return m.agentPermissionsLocked(agentID), nil
}

// agentPermissionsLocked is the agent's grants, sorted; m.mu must be held.
func (m *MemoryStore) agentPermissionsLocked(agentID string) []*domain.AgentPermission {
	out := []*domain.AgentPermission{}
	for _, perm := range m.permissions {
		if perm.AgentID == agentID {
			out = append(out, cloneAgentPermission(perm))
		}
	}
	slices.SortFunc(out, func(a, b *domain.AgentPermission) int {
		if a.ResourceType != b.ResourceType {
			return strings.Compare(string(a.ResourceType), string(b.ResourceType))
		}
		return strings.Compare(a.ResourceID, b.ResourceID)
	})
	return out
}

func (m *MemoryStore) ListPermissionsByResource(_ context.Context, typ domain.ResourceType, resourceID string) ([]*domain.AgentPermission, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.permissionsByResourceLocked(typ, resourceID), nil
}

func (m *MemoryStore) permissionsByResourceLocked(typ domain.ResourceType, resourceID string) []*domain.AgentPermission {
	out := []*domain.AgentPermission{}
	canon := domain.CanonicalResourceType(typ)
	for _, perm := range m.permissions {
		if perm.ResourceType == canon && perm.ResourceID == resourceID {
			out = append(out, cloneAgentPermission(perm))
		}
	}
	slices.SortFunc(out, func(a, b *domain.AgentPermission) int {
		return strings.Compare(a.AgentID, b.AgentID)
	})
	return out
}

func (m *MemoryStore) SetAgentPermissions(ctx context.Context, agentID string, perms []domain.AgentPermission) error {
	return m.SetAgentPermissionsIfMatch(ctx, agentID, perms, nil)
}

func (m *MemoryStore) SetAgentPermissionsIfMatch(ctx context.Context, agentID string, perms []domain.AgentPermission, ifMatch func(etag string) bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkPermissionsWriteLocked(ctx, agentID, perms, ifMatch); err != nil {
		return err
	}
	// S-390: the stored system-web row before the rewrite.
	var oldWebConstraints json.RawMessage
	oldWeb, oldWebPresent := m.permissions[permissionKey(agentID, domain.ResWeb, SystemWebResourceID)]
	if oldWebPresent {
		oldWebConstraints = oldWeb.Constraints
	}
	for key, perm := range m.permissions {
		if perm.AgentID == agentID {
			delete(m.permissions, key)
		}
	}
	now := time.Now().UTC()
	for _, perm := range perms {
		created := cloneAgentPermission(&perm)
		created.ID = uuid.NewString()
		created.AgentID = agentID
		created.ResourceType = domain.CanonicalResourceType(created.ResourceType)
		if len(created.Constraints) == 0 {
			created.Constraints = json.RawMessage(`{}`)
		}
		created.CreatedAt = now
		m.permissions[permissionKey(agentID, created.ResourceType, created.ResourceID)] = created
	}
	// S-390 (ADR-0023 D6): an explicit add or drop of system-web carries
	// web_fetch with it; otherwise system-web is re-derived from web_fetch.
	if req, requested := SystemWebRequested(perms); requested != oldWebPresent {
		if requested {
			m.setWebFetchGrantLocked(agentID, true, req.GrantedBy)
			delete(m.parkedSystemWeb, agentID)
		} else {
			m.setWebFetchGrantLocked(agentID, false, "")
			m.parkSystemWebConstraintsLocked(agentID, oldWebConstraints)
		}
	} else {
		_, holdsWebFetch := m.builtinGrants[agentID][domain.BuiltinToolWebFetch]
		m.syncSystemWebGrantLocked(agentID, holdsWebFetch)
	}
	// Grant changes (especially project_workspace) must re-sync the Agent CR so
	// workspaceSecrets reflect the live grant set (ADR-0009).
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, m.agents[agentID])
	m.drainPendingAuditsLocked(ctx, agentID)
	return nil
}

// checkPermissionsWriteLocked runs the checks a grant-set replace needs
// before it writes: the agent exists, the S-385 version matches, and each
// constrained grant fits its resource's ceiling (S-389).
func (m *MemoryStore) checkPermissionsWriteLocked(ctx context.Context, agentID string, perms []domain.AgentPermission, ifMatch func(etag string) bool) error {
	if _, ok := m.agents[agentID]; !ok {
		return ErrNotFound
	}
	if ifMatch != nil && !ifMatch(domain.AgentPermissionsETag(m.agentPermissionsLocked(agentID))) {
		return ErrPreconditionFailed
	}
	return m.checkGrantCeilingsLocked(ctx, perms)
}

func (m *MemoryStore) AgentHasPermission(_ context.Context, agentID string, typ domain.ResourceType, resourceID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return false, ErrNotFound
	}
	_, ok := m.permissions[permissionKey(agentID, domain.CanonicalResourceType(typ), resourceID)]
	return ok, nil
}

func (m *MemoryStore) RecordMetering(_ context.Context, event *domain.MeteringEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[event.AgentID]; !ok {
		return ErrNotFound
	}
	if _, ok := m.squads[event.SquadID]; !ok {
		return ErrNotFound
	}
	created := cloneMeteringEvent(event)
	created.ID = uuid.NewString()
	if created.Currency == "" {
		created.Currency = "USD"
	}
	if created.Timestamp.IsZero() {
		created.Timestamp = time.Now().UTC()
	}
	m.metering[created.ID] = created
	return nil
}

func (m *MemoryStore) SumMetering(_ context.Context, squadID, agentID string, since time.Time) (*domain.MeteringEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := &domain.MeteringEvent{
		SquadID:  squadID,
		AgentID:  agentID,
		Currency: "USD",
	}
	for _, event := range m.metering {
		if squadID != "" && event.SquadID != squadID {
			continue
		}
		if agentID != "" && event.AgentID != agentID {
			continue
		}
		// S-169: month-to-date aggregation — zero since = all time.
		if !since.IsZero() && event.Timestamp.Before(since) {
			continue
		}
		out.InputTokens += event.InputTokens
		out.OutputTokens += event.OutputTokens
		out.Cost += event.Cost
		if out.Timestamp.IsZero() || event.Timestamp.After(out.Timestamp) {
			out.Timestamp = event.Timestamp
		}
	}
	return out, nil
}

// SumMeteringDaily buckets metering events per UTC day per
// (squad, agent, provider, model). See MeteringStore for semantics.
func (m *MemoryStore) SumMeteringDaily(_ context.Context, since time.Time, squadIDs []string) ([]domain.MeteringDailyRow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	allowed := map[string]bool{}
	for _, id := range squadIDs {
		allowed[id] = true
	}

	agg := map[meteringGroupKey]*domain.MeteringDailyRow{}
	for _, event := range m.metering {
		if !meteringEventInWindow(event, since, allowed) {
			continue
		}
		key := meteringGroupKey{
			day:        event.Timestamp.UTC().Format("2006-01-02"),
			squadID:    event.SquadID,
			agentID:    event.AgentID,
			providerID: m.resolveMeteringProviderLocked(event),
			model:      event.Model,
		}
		row, ok := agg[key]
		if !ok {
			row = m.newMeteringRowLocked(key, event)
			agg[key] = row
		}
		row.InputTokens += event.InputTokens
		row.OutputTokens += event.OutputTokens
		row.Cost += event.Cost
		if event.Currency != "" {
			row.Currency = event.Currency
		}
	}

	out := make([]domain.MeteringDailyRow, 0, len(agg))
	for _, row := range agg {
		out = append(out, *row)
	}
	sortMeteringRows(out)
	return out, nil
}

// SumMeteringByResource buckets resource-attributed metering events by
// resource id for the S-269 per-resource metering API. See
// MeteringStore for semantics; the memory mirror of the Postgres
// read-time rollup.
func (m *MemoryStore) SumMeteringByResource(_ context.Context, since, until time.Time, resourceID, resourceType string) ([]domain.ResourceMeteringRow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	agg := map[string]*domain.ResourceMeteringRow{}
	for _, event := range m.metering {
		effType, ok := m.resourceMeteringMatchLocked(event, since, until, resourceID, resourceType)
		if !ok {
			continue
		}
		row := agg[event.ResourceID]
		if row == nil {
			initial := m.newResourceMeteringRowLocked(event, effType)
			row = &initial
			agg[event.ResourceID] = row
		}
		row.Calls++
		row.Cost += event.Cost
		if event.Currency != "" {
			row.Currency = event.Currency
		}
		if event.Timestamp.After(row.LastSeen) {
			row.LastSeen = event.Timestamp
		}
	}

	out := make([]domain.ResourceMeteringRow, 0, len(agg))
	for _, row := range agg {
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b domain.ResourceMeteringRow) int {
		if a.Calls != b.Calls {
			return int(b.Calls - a.Calls)
		}
		return strings.Compare(a.ResourceID, b.ResourceID)
	})
	return out, nil
}

// SumMeteringByResourceAgent mirrors the Postgres grouping by resource and
// calling agent (S-400).
func (m *MemoryStore) SumMeteringByResourceAgent(_ context.Context, since, until time.Time) ([]domain.ResourceAgentUsage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	agg := map[[2]string]*domain.ResourceAgentUsage{}
	for _, event := range m.metering {
		if _, ok := m.resourceMeteringMatchLocked(event, since, until, "", ""); !ok {
			continue
		}
		key := [2]string{event.ResourceID, event.AgentID}
		row := agg[key]
		if row == nil {
			row = m.newResourceAgentUsageLocked(event)
			agg[key] = row
		}
		row.Calls++
		row.Cost += event.Cost
	}

	out := make([]domain.ResourceAgentUsage, 0, len(agg))
	for _, row := range agg {
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b domain.ResourceAgentUsage) int {
		if a.Calls != b.Calls {
			return int(b.Calls - a.Calls)
		}
		if c := strings.Compare(a.ResourceID, b.ResourceID); c != 0 {
			return c
		}
		return strings.Compare(a.AgentID, b.AgentID)
	})
	return out, nil
}

// newResourceAgentUsageLocked starts an aggregation row for event's
// resource and agent, named from the stored agent and squad.
func (m *MemoryStore) newResourceAgentUsageLocked(event *domain.MeteringEvent) *domain.ResourceAgentUsage {
	row := &domain.ResourceAgentUsage{ResourceID: event.ResourceID, AgentID: event.AgentID, SquadID: event.SquadID}
	if a := m.agents[event.AgentID]; a != nil {
		row.AgentName = a.Name
	}
	if sq := m.squads[event.SquadID]; sq != nil {
		row.SquadName = sq.Name
	}
	return row
}

// resourceMeteringMatchLocked applies the since-window, resource-id and
// resource-type filters to one metering event (S-269). Returns the
// effective resource type (canonicalised when a filter was given) and
// whether the event belongs in the per-resource aggregation.
func (m *MemoryStore) resourceMeteringMatchLocked(event *domain.MeteringEvent, since, until time.Time, resourceID, resourceType string) (string, bool) {
	if event.ResourceID == "" {
		return "", false
	}
	if !since.IsZero() && event.Timestamp.Before(since) {
		return "", false
	}
	if !until.IsZero() && !event.Timestamp.Before(until) {
		return "", false
	}
	if resourceID != "" && event.ResourceID != resourceID {
		return "", false
	}
	effType := event.ResourceType
	if resourceType != "" {
		want := string(domain.CanonicalResourceType(domain.ResourceType(resourceType)))
		if effType != "" && effType != want {
			return "", false
		}
		effType = want
	}
	return effType, true
}

// newResourceMeteringRowLocked builds the initial aggregation row for
// a resource's first metering event. Registry metadata: name +
// metering config come from the live registry row when present (LEFT
// JOIN semantics).
func (m *MemoryStore) newResourceMeteringRowLocked(event *domain.MeteringEvent, effType string) domain.ResourceMeteringRow {
	row := domain.ResourceMeteringRow{
		ResourceID:   event.ResourceID,
		ResourceType: effType,
		Currency:     "USD",
		LastSeen:     event.Timestamp,
	}
	if res, ok := m.resources[event.ResourceID]; ok {
		row.Name = res.Name
		row.Metered = res.Metered
		if res.Currency != "" {
			row.Currency = res.Currency
		}
		if row.ResourceType == "" {
			row.ResourceType = string(domain.CanonicalResourceType(res.Type))
		}
	}
	return row
}

// meteringGroupKey is the aggregation key for daily metering rows
// (S-189: hoisted to package scope for the extracted helpers).
type meteringGroupKey struct {
	day, squadID, agentID, providerID, model string
}

// resolveMeteringProviderLocked mirrors the Postgres registry join
// (S-230, corrected in S-238): the event's own provider_id wins when
// set; otherwise the provider of the registered AI model whose
// model_name matches the SERVED model (ModelUsed, falling back to the
// requested Model) is used. Empty when neither resolves (the
// "unknown provider" label path). Deterministic pick on provider_id
// when a model_name exists under multiple providers.
func (m *MemoryStore) resolveMeteringProviderLocked(event *domain.MeteringEvent) string {
	if strings.TrimSpace(event.ProviderID) != "" {
		return event.ProviderID
	}
	served := strings.TrimSpace(event.ModelUsed)
	if served == "" {
		served = event.Model
	}
	pick := ""
	for _, model := range m.aiModels {
		if model.ModelName != served || model.ProviderID == "" {
			continue
		}
		if pick == "" || model.ProviderID < pick {
			pick = model.ProviderID
		}
	}
	return pick
}

// meteringEventInWindow applies the since-window and squad-allowlist
// filters to one metering event (S-189 split out of SumMeteringDaily).
func meteringEventInWindow(event *domain.MeteringEvent, since time.Time, allowed map[string]bool) bool {
	if !since.IsZero() && event.Timestamp.Before(since) {
		return false
	}
	if len(allowed) > 0 && !allowed[event.SquadID] {
		return false
	}
	return true
}

// newMeteringRowLocked builds the first aggregate row for a group key,
// resolving display names from the in-memory indexes (caller holds the
// read lock).
func (m *MemoryStore) newMeteringRowLocked(key meteringGroupKey, event *domain.MeteringEvent) *domain.MeteringDailyRow {
	row := &domain.MeteringDailyRow{
		Day:        key.day,
		SquadID:    key.squadID,
		AgentID:    key.agentID,
		ProviderID: key.providerID,
		Model:      key.model,
		Currency:   "USD",
	}
	if squad, ok := m.squads[event.SquadID]; ok {
		row.SquadName = squad.Name
	}
	if agent, ok := m.agents[event.AgentID]; ok {
		row.AgentName = agent.Name
	}
	// S-230: look up by the RESOLVED provider id from the group key
	// (event id or registry-model join), not the raw event field.
	if provider, ok := m.aiProviders[key.providerID]; ok {
		row.ProviderName = provider.Name
	}
	return row
}

// sortMeteringRows orders rows by day, squad, agent, provider, model.
func sortMeteringRows(out []domain.MeteringDailyRow) {
	slices.SortFunc(out, func(a, b domain.MeteringDailyRow) int {
		if c := strings.Compare(a.Day, b.Day); c != 0 {
			return c
		}
		if c := strings.Compare(a.SquadName, b.SquadName); c != 0 {
			return c
		}
		if c := strings.Compare(a.AgentName, b.AgentName); c != 0 {
			return c
		}
		if c := strings.Compare(a.ProviderName, b.ProviderName); c != 0 {
			return c
		}
		return strings.Compare(a.Model, b.Model)
	})
}

func (m *MemoryStore) RecordAudit(_ context.Context, entry *domain.AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	created := cloneAuditEntry(normalizeAuditEntry(entry)) // S-370: same shape as Postgres
	created.ID = uuid.NewString()
	if len(created.Metadata) == 0 {
		created.Metadata = []byte(`{}`)
	}
	if created.Timestamp.IsZero() {
		created.Timestamp = time.Now().UTC()
	}
	m.auditLog[created.ID] = created
	return nil
}

func (m *MemoryStore) ListAudit(_ context.Context, squadID string, limit int) ([]*domain.AuditEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := []*domain.AuditEntry{}
	for _, entry := range m.auditLog {
		if squadID == "" || entry.SquadID == squadID {
			out = append(out, cloneAuditEntry(entry))
		}
	}
	slices.SortFunc(out, func(a, b *domain.AuditEntry) int {
		if !a.Timestamp.Equal(b.Timestamp) {
			if a.Timestamp.After(b.Timestamp) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteAuditByActionBefore (S-198) purges audit rows with the given
// action recorded before cutoff. Action-scoped so the retention sweep
// never touches unrelated audit history.
func (m *MemoryStore) DeleteAuditByActionBefore(_ context.Context, action string, cutoff time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	purged := 0
	for id, entry := range m.auditLog {
		if entry.Action == action && entry.Timestamp.Before(cutoff) {
			delete(m.auditLog, id)
			purged++
		}
	}
	return purged, nil
}

func (m *MemoryStore) GetBoard(_ context.Context, squadID string) (*domain.Board, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	boardID, ok := m.boardsBySquad[squadID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneBoard(m.boards[boardID]), nil
}

func (m *MemoryStore) CreateTask(ctx context.Context, t *domain.Task) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.boards[t.BoardID]; !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	created := cloneTask(t)
	created.ID = uuid.NewString()
	if created.Status == "" {
		created.Status = domain.TaskTodo
	}
	created.Position = m.nextTaskPosition(t.BoardID, created.Status)
	created.TaskNumber = m.nextTaskNumberLocked(created.SquadID)
	created.CreatedAt = now
	created.UpdatedAt = now
	m.tasks[created.ID] = created
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneTask(created), nil
}

func (m *MemoryStore) GetTask(_ context.Context, id string) (*domain.Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneTask(t), nil
}

func (m *MemoryStore) UpdateTask(ctx context.Context, t *domain.Task) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.tasks[t.ID]
	if !ok {
		return nil, ErrNotFound
	}
	updated := cloneTask(t)
	updated.BoardID = existing.BoardID
	updated.SquadID = existing.SquadID
	updated.TaskNumber = existing.TaskNumber // S-184: display ref is immutable
	updated.CreatedByType = existing.CreatedByType
	updated.CreatedByID = existing.CreatedByID
	updated.CreatedAt = existing.CreatedAt
	if updated.Status != existing.Status {
		updated.Position = m.nextTaskPosition(existing.BoardID, updated.Status)
	}
	updated.UpdatedAt = time.Now().UTC()
	m.tasks[t.ID] = updated
	m.drainPendingAuditsLocked(ctx, updated.ID)
	return cloneTask(updated), nil
}

// ReorderTasks (S-304) renumbers one board column atomically: the i-th
// id in orderedIDs gets position i+1. Every id must exist on boardID and
// carry the given status; a mismatch rejects the whole reorder (nothing
// applied). Mirrors the Postgres implementation.
func (m *MemoryStore) ReorderTasks(ctx context.Context, boardID string, status domain.TaskStatus, orderedIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(orderedIDs) == 0 {
		return ErrInvalidInput
	}
	seen := make(map[string]bool, len(orderedIDs))
	now := time.Now().UTC()
	for _, id := range orderedIDs {
		if seen[id] {
			return ErrInvalidInput
		}
		seen[id] = true
		task, ok := m.tasks[id]
		if !ok || task.BoardID != boardID || task.Status != status {
			return ErrNotFound
		}
	}
	for i, id := range orderedIDs {
		task := m.tasks[id]
		task.Position = i + 1
		task.UpdatedAt = now
	}
	return nil
}

func (m *MemoryStore) SetTaskWorkspace(ctx context.Context, taskID string, resourceID string, branch string, commitSHA string) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.tasks[taskID]
	if !ok {
		return nil, ErrNotFound
	}
	updated := cloneTask(existing)
	updated.WorkspaceResourceID = resourceID
	updated.WorkspaceBranch = branch
	updated.WorkspaceCommitSHA = commitSHA
	updated.UpdatedAt = time.Now().UTC()
	m.tasks[taskID] = updated
	m.drainPendingAuditsLocked(ctx, taskID)
	return cloneTask(updated), nil
}

func (m *MemoryStore) DeleteTask(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[id]; !ok {
		return ErrNotFound
	}
	delete(m.tasks, id)
	// S-278 cascade: drop every edge touching the deleted task.
	delete(m.taskDeps, id)
	for _, deps := range m.taskDeps {
		delete(deps, id)
	}
	// ADR-0024: tool events cascade with the task's executions.
	m.dropTaskToolEventsLocked(id)
	m.drainPendingAuditsLocked(ctx, id)
	return nil
}

func (m *MemoryStore) ListTasks(_ context.Context, boardID string, status domain.TaskStatus) ([]*domain.Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.Task{}
	for _, t := range m.tasks {
		if t.BoardID == boardID && (status == "" || t.Status == status) {
			out = append(out, cloneTask(t))
		}
	}
	slices.SortFunc(out, func(a, b *domain.Task) int {
		if a.Status != b.Status {
			return strings.Compare(string(a.Status), string(b.Status))
		}
		return a.Position - b.Position
	})
	return out, nil
}

func (m *MemoryStore) ListAgentTasks(_ context.Context, agentID string) ([]*domain.Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	out := []*domain.Task{}
	for _, t := range m.tasks {
		// S-213: visibility only — backlog is hidden until a human moves
		// it out. The pickup allowlist (S-228) is enforced in the claim/
		// start paths, not here: agents may still see their own done/review work.
		if t.AssigneeAgentID == agentID && t.Status != domain.TaskBacklog {
			out = append(out, cloneTask(t))
		}
	}
	slices.SortFunc(out, func(a, b *domain.Task) int {
		if a.Status != b.Status {
			return strings.Compare(string(a.Status), string(b.Status))
		}
		return a.Position - b.Position
	})
	return out, nil
}

func (m *MemoryStore) ClaimNextTask(ctx context.Context, agentID string, workerID string, leaseFor time.Duration) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	if workerID == "" {
		workerID = agentID
	}
	if m.hasActiveExecutionForAgentLocked(agentID, now) {
		return nil, ErrNotFound
	}
	candidate := m.pickOldestInProgressTaskLocked(agentID, now)
	if candidate == nil {
		candidate = m.pickTopTodoTaskLocked(agentID)
	}
	if candidate == nil {
		return nil, ErrNotFound
	}
	if candidate.Status != domain.TaskInProgress {
		candidate.Status = domain.TaskInProgress
		candidate.Position = m.nextTaskPosition(candidate.BoardID, domain.TaskInProgress)
	}
	candidate.UpdatedAt = now
	exec := &domain.TaskExecution{
		ID:             uuid.NewString(),
		TaskID:         candidate.ID,
		AgentID:        agentID,
		WorkerID:       workerID,
		FencingToken:   uuid.NewString(),
		Status:         domain.TaskExecutionActive,
		LeaseExpiresAt: now.Add(leaseFor),
		StartedAt:      now,
		UpdatedAt:      now,
	}
	m.taskExecs[exec.ID] = exec
	m.drainPendingAuditsLocked(ctx, candidate.ID)
	return taskWithExecution(candidate, exec), nil
}

// hasActiveExecutionForAgentLocked reports whether the agent currently holds
// any live (unexpired) task execution lease.
func (m *MemoryStore) hasActiveExecutionForAgentLocked(agentID string, now time.Time) bool {
	for _, exec := range m.taskExecs {
		if exec.AgentID == agentID && exec.Status == domain.TaskExecutionActive && exec.LeaseExpiresAt.After(now) {
			return true
		}
	}
	return false
}

// pickOldestInProgressTaskLocked returns the least-recently-updated
// in-progress task assigned to the agent that has no active execution.
func (m *MemoryStore) pickOldestInProgressTaskLocked(agentID string, now time.Time) *domain.Task {
	var candidate *domain.Task
	for _, task := range m.tasks {
		if task.AssigneeAgentID == agentID && task.Status == domain.TaskInProgress && !m.taskHasActiveExecutionLocked(task.ID, now) {
			if candidate == nil || task.UpdatedAt.Before(candidate.UpdatedAt) {
				candidate = task
			}
		}
	}
	return candidate
}

// pickTopTodoTaskLocked returns the lowest-positioned queued task assigned to
// the agent.
func (m *MemoryStore) pickTopTodoTaskLocked(agentID string) *domain.Task {
	var candidate *domain.Task
	for _, task := range m.tasks {
		if task.AssigneeAgentID == agentID && task.Status == domain.TaskTodo {
			// S-278: skip tasks blocked by unfinished dependencies.
			if m.taskBlockedLocked(task.ID) {
				continue
			}
			if candidate == nil || task.Position < candidate.Position {
				candidate = task
			}
		}
	}
	return candidate
}

// taskBlockedLocked (S-278) reports whether any depends-on task of
// taskID is not done. Caller must hold m.mu.
func (m *MemoryStore) taskBlockedLocked(taskID string) bool {
	for depID := range m.taskDeps[taskID] {
		if dep, ok := m.tasks[depID]; ok && dep.Status != domain.TaskDone {
			return true
		}
	}
	return false
}

// StartTaskExecution mints a new active, fenced execution attempt for
// (agent, task) without touching the task row — the board.claim path
// (S-292, ADR-0016 D1) where the caller (start handler) has already
// validated transition legality. Refuses with ErrConflict when the
// agent already holds a live execution on another task, preserving the
// one-live-attempt-per-agent posture of the claim path.
func (m *MemoryStore) StartTaskExecution(_ context.Context, agentID string, taskID string, workerID string, leaseFor time.Duration) (*domain.TaskExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[taskID]; !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	if workerID == "" {
		workerID = agentID
	}
	if m.hasActiveExecutionForAgentLocked(agentID, now) {
		return nil, ErrConflict
	}
	exec := &domain.TaskExecution{
		ID:             uuid.NewString(),
		TaskID:         taskID,
		AgentID:        agentID,
		WorkerID:       workerID,
		FencingToken:   uuid.NewString(),
		Status:         domain.TaskExecutionActive,
		LeaseExpiresAt: now.Add(leaseFor),
		StartedAt:      now,
		UpdatedAt:      now,
	}
	m.taskExecs[exec.ID] = exec
	return exec, nil
}

func (m *MemoryStore) HeartbeatTaskExecution(_ context.Context, agentID string, executionID string, fencingToken string, leaseFor time.Duration) (*domain.TaskExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exec, ok := m.taskExecs[executionID]
	if !ok || exec.AgentID != agentID || exec.FencingToken != fencingToken {
		return nil, ErrConflict
	}
	if exec.Status != domain.TaskExecutionActive {
		return nil, ErrConflict
	}
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	now := time.Now().UTC()
	exec.LeaseExpiresAt = now.Add(leaseFor)
	exec.UpdatedAt = now
	return cloneTaskExecution(exec), nil
}

// SetTaskExecutionPromptSHA records the composed-prompt sha on the agent's
// active execution for a task (S-PROMPT WP5 run-audit, ADR-0011 D5).
func (m *MemoryStore) SetTaskExecutionPromptSHA(_ context.Context, agentID string, taskID string, promptSHA string) (*domain.TaskExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, exec := range m.taskExecs {
		if exec.AgentID == agentID && exec.TaskID == taskID && exec.Status == domain.TaskExecutionActive {
			exec.PromptSHA = promptSHA
			exec.UpdatedAt = time.Now().UTC()
			return cloneTaskExecution(exec), nil
		}
	}
	return nil, ErrNotFound
}

// GetLatestTaskExecution returns the most recent execution row for a task
// regardless of status (S-PROMPT WP5 task-detail run-audit).
func (m *MemoryStore) GetLatestTaskExecution(_ context.Context, taskID string) (*domain.TaskExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var latest *domain.TaskExecution
	for _, exec := range m.taskExecs {
		if exec.TaskID != taskID {
			continue
		}
		if latest == nil || exec.StartedAt.After(latest.StartedAt) {
			latest = exec
		}
	}
	if latest == nil {
		return nil, ErrNotFound
	}
	return cloneTaskExecution(latest), nil
}

// SaveSubagentThreadSnapshot replaces the captured task-subagent thread
// on the task's active execution row (S-301). ErrNotFound when no
// active execution exists (the run already ended).
func (m *MemoryStore) SaveSubagentThreadSnapshot(_ context.Context, taskID string, snapshot []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var latest *domain.TaskExecution
	for _, exec := range m.taskExecs {
		if exec.TaskID != taskID || exec.Status != domain.TaskExecutionActive {
			continue
		}
		if latest == nil || exec.StartedAt.After(latest.StartedAt) {
			latest = exec
		}
	}
	if latest == nil {
		return ErrNotFound
	}
	latest.SubagentThread = append([]byte(nil), snapshot...)
	latest.UpdatedAt = time.Now().UTC()
	return nil
}

// GetSubagentThread returns the snapshot on the task's latest execution
// row plus its running flag and last-write time (S-301).
func (m *MemoryStore) GetSubagentThread(_ context.Context, taskID string) ([]byte, time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var latest *domain.TaskExecution
	for _, exec := range m.taskExecs {
		if exec.TaskID != taskID {
			continue
		}
		if latest == nil || exec.StartedAt.After(latest.StartedAt) {
			latest = exec
		}
	}
	if latest == nil {
		return nil, time.Time{}, false, ErrNotFound
	}
	snapshot := append([]byte(nil), latest.SubagentThread...)
	if len(snapshot) == 0 {
		snapshot = []byte("{}")
	}
	return snapshot, latest.UpdatedAt, latest.Status == domain.TaskExecutionActive, nil
}

// ListTaskExecutions returns every execution attempt for a task, oldest
// first (S-290: reopen retains prior attempts).
func (m *MemoryStore) ListTaskExecutions(_ context.Context, taskID string) ([]*domain.TaskExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*domain.TaskExecution{}
	for _, exec := range m.taskExecs {
		if exec.TaskID == taskID {
			out = append(out, cloneTaskExecution(exec))
		}
	}
	slices.SortFunc(out, func(a, b *domain.TaskExecution) int {
		if a.StartedAt.Equal(b.StartedAt) {
			return strings.Compare(a.ID, b.ID)
		}
		if a.StartedAt.Before(b.StartedAt) {
			return -1
		}
		return 1
	})
	return out, nil
}

func (m *MemoryStore) CompleteTaskExecution(ctx context.Context, agentID string, taskID string, executionID string, fencingToken string, status domain.TaskStatus, summary string) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exec, ok := m.taskExecs[executionID]
	if !ok || exec.AgentID != agentID || exec.TaskID != taskID || exec.FencingToken != fencingToken {
		return nil, ErrConflict
	}
	if exec.Status != domain.TaskExecutionActive {
		return nil, ErrConflict
	}
	task, ok := m.tasks[taskID]
	if !ok || task.AssigneeAgentID != agentID {
		return nil, ErrNotFound
	}
	if status != domain.TaskInReview && status != domain.TaskDone && status != domain.TaskBlocked {
		return nil, ErrConflict
	}
	now := time.Now().UTC()
	task.Status = status
	task.Position = m.nextTaskPosition(task.BoardID, status)
	task.UpdatedAt = now
	// S-181: persist the final outcome text on terminal transitions so
	// the task screen can surface a dedicated Result section.
	if status == domain.TaskDone || status == domain.TaskBlocked {
		task.Result = summary
		task.ResultStatus = string(status)
		task.ResultAt = now
	}
	if status == domain.TaskBlocked {
		exec.Status = domain.TaskExecutionBlocked
	} else {
		exec.Status = domain.TaskExecutionCompleted
	}
	exec.ResultStatus = status
	exec.ResultSummary = summary
	exec.CompletedAt = now
	exec.UpdatedAt = now
	m.drainPendingAuditsLocked(ctx, taskID)
	return taskWithExecution(task, exec), nil
}

// ReopenTaskExecution implements the agent reopen (ADR-0016 D3, S-290).
// Only the assignee may reopen, only from in-review; the prior completed
// attempt is retained and a NEW active attempt (new fencing token, fresh
// lease, reopen_seq) is created. The rolling-24h cap counts reopen_seq
// attempts for this task, so it governs agent reopens only.
func (m *MemoryStore) ReopenTaskExecution(ctx context.Context, agentID string, taskID string, workerID string, reviewerFeedback string, leaseFor time.Duration, maxReopens int) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	task, ok := m.tasks[taskID]
	if !ok || task.AssigneeAgentID != agentID {
		return nil, ErrNotFound
	}
	if task.Status != domain.TaskInReview {
		return nil, ErrConflict
	}
	if m.hasActiveExecutionForAgentLocked(agentID, now) {
		return nil, ErrConflict
	}
	if maxReopens >= 0 {
		windowStart := now.Add(-24 * time.Hour)
		reopens := 0
		for _, exec := range m.taskExecs {
			if exec.TaskID == taskID && exec.ReopenSeq && !exec.StartedAt.Before(windowStart) {
				reopens++
			}
		}
		if reopens >= maxReopens {
			return nil, ErrReopenCapExceeded
		}
	}
	if leaseFor <= 0 {
		leaseFor = 5 * time.Minute
	}
	if workerID == "" {
		workerID = agentID
	}
	task.Status = domain.TaskInProgress
	task.Position = m.nextTaskPosition(task.BoardID, domain.TaskInProgress)
	task.UpdatedAt = now
	exec := &domain.TaskExecution{
		ID:               uuid.NewString(),
		TaskID:           taskID,
		AgentID:          agentID,
		WorkerID:         workerID,
		FencingToken:     uuid.NewString(),
		Status:           domain.TaskExecutionActive,
		LeaseExpiresAt:   now.Add(leaseFor),
		ReviewerFeedback: reviewerFeedback,
		ReopenSeq:        true,
		StartedAt:        now,
		UpdatedAt:        now,
	}
	m.taskExecs[exec.ID] = exec
	m.drainPendingAuditsLocked(ctx, taskID)
	return taskWithExecution(task, exec), nil
}

// UnblockTask implements the agent unblock (S-341, ADR-0016 D9): the
// assignee moves its own BLOCKED task back to TO DO, clearing the
// terminal result fields. The rolling-24h cap is counted from the audit
// trail (task.unblock entries drained for this task), mirroring the
// Postgres implementation.
func (m *MemoryStore) UnblockTask(ctx context.Context, agentID string, taskID string, maxUnblocks int) (*domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	task, ok := m.tasks[taskID]
	if !ok || task.AssigneeAgentID != agentID {
		return nil, ErrNotFound
	}
	if task.Status != domain.TaskBlocked {
		return nil, ErrConflict
	}
	if maxUnblocks >= 0 {
		windowStart := now.Add(-24 * time.Hour)
		unblocks := 0
		for _, entry := range m.auditLog {
			if entry.Action == "task.unblock" && entry.ResourceID == taskID && !entry.Timestamp.Before(windowStart) {
				unblocks++
			}
		}
		if unblocks >= maxUnblocks {
			return nil, ErrUnblockCapExceeded
		}
	}
	task.Status = domain.TaskTodo
	task.Position = m.nextTaskPosition(task.BoardID, domain.TaskTodo)
	task.Result = ""
	task.ResultStatus = ""
	task.ResultAt = time.Time{}
	task.UpdatedAt = now
	m.drainPendingAuditsLocked(ctx, taskID)
	return cloneTask(task), nil
}

func (m *MemoryStore) ListBoardTaskExecutions(_ context.Context, boardID string) ([]*domain.TaskExecution, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.TaskExecution{}
	for _, exec := range m.taskExecs {
		if exec.Status != domain.TaskExecutionActive {
			continue
		}
		task, ok := m.tasks[exec.TaskID]
		if !ok || task.BoardID != boardID {
			continue
		}
		out = append(out, cloneTaskExecution(exec))
	}
	return out, nil
}

// ReapExpiredTaskExecutions expires dead attempts and re-queues their tasks.
// Mirrors the Postgres implementation: only active attempts whose lease
// lapsed before cutoff are expired, and a task is re-queued to the TO DO
// column only
// when no other live attempt remains.
func (m *MemoryStore) ReapExpiredTaskExecutions(_ context.Context, cutoff time.Time) ([]domain.ReapedExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	reaped := []domain.ReapedExecution{}
	reapedTasks := map[string]struct{}{}
	for _, exec := range m.taskExecs {
		if exec.Status != domain.TaskExecutionActive || !exec.LeaseExpiresAt.Before(cutoff) {
			continue
		}
		exec.Status = domain.TaskExecutionExpired
		exec.ResultSummary = "lease expired without completion"
		exec.CompletedAt = now
		exec.UpdatedAt = now
		reaped = append(reaped, domain.ReapedExecution{ExecutionID: exec.ID, TaskID: exec.TaskID, AgentID: exec.AgentID})
		reapedTasks[exec.TaskID] = struct{}{}
	}
	for taskID := range reapedTasks {
		task, ok := m.tasks[taskID]
		if !ok || task.Status != domain.TaskInProgress {
			continue
		}
		if m.taskHasActiveExecutionLocked(taskID, now) {
			continue
		}
		task.Status = domain.TaskTodo
		task.Position = m.nextTaskPosition(task.BoardID, domain.TaskTodo)
		task.UpdatedAt = now
	}
	return reaped, nil
}

func (m *MemoryStore) taskHasActiveExecutionLocked(taskID string, now time.Time) bool {
	for _, exec := range m.taskExecs {
		if exec.TaskID == taskID && exec.Status == domain.TaskExecutionActive && exec.LeaseExpiresAt.After(now) {
			return true
		}
	}
	return false
}

func (m *MemoryStore) CreateAgentMemory(_ context.Context, memory *domain.AgentMemory) (*domain.AgentMemory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[memory.AgentID]; !ok {
		return nil, ErrNotFound
	}
	if memory.SquadID != "" {
		if _, ok := m.squads[memory.SquadID]; !ok {
			return nil, ErrNotFound
		}
	}
	if memory.SourceTaskID != "" {
		if _, ok := m.tasks[memory.SourceTaskID]; !ok {
			return nil, ErrNotFound
		}
	}
	created := cloneAgentMemory(memory)
	created.ID = uuid.NewString()
	if len(created.Metadata) == 0 {
		created.Metadata = []byte(`{}`)
	}
	applyMemoryDefaults(created)
	created.CreatedAt = time.Now().UTC()
	m.agentMemory[created.ID] = created
	return cloneAgentMemory(created), nil
}

func (m *MemoryStore) ListAgentMemory(_ context.Context, agentID string, squadID string, queryEmbedding []float64, limit int) ([]*domain.AgentMemory, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	if limit <= 0 {
		limit = 10
	}
	out := []*domain.AgentMemory{}
	for _, item := range m.agentMemory {
		if item.AgentID == agentID && (item.SquadID == "" || item.SquadID == squadID) {
			out = append(out, cloneAgentMemory(item))
		}
	}
	if len(queryEmbedding) > 0 {
		slices.SortFunc(out, memoryVectorComparator(queryEmbedding))
	} else {
		slices.SortFunc(out, compareMemoryRecency)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SearchAgentMemory (S-212) mirrors the Postgres trust-gating policy:
// rejected rows and rows without embeddings are excluded; everything
// else is ranked by cosine similarity to the query vector.
func (m *MemoryStore) SearchAgentMemory(_ context.Context, agentID string, squadID string, queryEmbedding []float64, limit int) ([]MemorySearchHit, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	if len(queryEmbedding) == 0 {
		return nil, ErrInvalidInput
	}
	if limit <= 0 {
		limit = 5
	}
	type scored struct {
		memory *domain.AgentMemory
		score  float64
	}
	candidates := make([]scored, 0)
	for _, item := range m.agentMemory {
		if !agentMemorySearchable(item, agentID, squadID) {
			continue
		}
		score, ok := cosineSimilarity(item.Embedding, queryEmbedding)
		if !ok {
			continue
		}
		candidates = append(candidates, scored{memory: item, score: score})
	}
	slices.SortFunc(candidates, func(a, b scored) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return compareMemoryRecency(a.memory, b.memory)
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	hits := make([]MemorySearchHit, 0, len(candidates))
	for _, c := range candidates {
		hits = append(hits, MemorySearchHit{Memory: cloneAgentMemory(c.memory), Score: c.score})
	}
	return hits, nil
}

// agentMemorySearchable reports whether one memory item participates in
// semantic search for the given agent/squad: not rejected, embedded,
// and either squad-agnostic or matching the requested squad
// (S-189 split out of SearchAgentMemory).
func agentMemorySearchable(item *domain.AgentMemory, agentID, squadID string) bool {
	if item.AgentID != agentID || item.ReviewStatus == "rejected" || len(item.Embedding) == 0 {
		return false
	}
	if item.SquadID != "" && item.SquadID != squadID {
		return false
	}
	return true
}

// embedding (valid matches first, higher score first), falling back to
// recency for ties and invalid vectors.
func memoryVectorComparator(queryEmbedding []float64) func(a, b *domain.AgentMemory) int {
	return func(a, b *domain.AgentMemory) int {
		aScore, aOK := cosineSimilarity(a.Embedding, queryEmbedding)
		bScore, bOK := cosineSimilarity(b.Embedding, queryEmbedding)
		if aOK != bOK {
			if aOK {
				return -1
			}
			return 1
		}
		if aOK && bOK && aScore != bScore {
			if aScore > bScore {
				return -1
			}
			return 1
		}
		return compareMemoryRecency(a, b)
	}
}

func applyMemoryDefaults(memory *domain.AgentMemory) {
	if memory.TrustLevel == "" {
		memory.TrustLevel = "raw_model_output"
	}
	if memory.Provenance == "" {
		memory.Provenance = "task_completion"
	}
	if memory.ReviewStatus == "" {
		memory.ReviewStatus = "pending_review"
	}
	if memory.RawContent == "" && memory.TrustLevel == "raw_model_output" {
		memory.RawContent = memory.Content
	}
}

func compareMemoryRecency(a, b *domain.AgentMemory) int {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func cosineSimilarity(a, b []float64) (float64, bool) {
	if len(a) == 0 || len(a) != len(b) {
		return 0, false
	}
	var dot, aNorm, bNorm float64
	for i := range a {
		dot += a[i] * b[i]
		aNorm += a[i] * a[i]
		bNorm += b[i] * b[i]
	}
	if aNorm == 0 || bNorm == 0 {
		return 0, false
	}
	return dot / (math.Sqrt(aNorm) * math.Sqrt(bNorm)), true
}

func (m *MemoryStore) LeaseKubernetesOutbox(_ context.Context, limit int, leaseFor time.Duration) ([]*domain.KubernetesOutboxEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 10
	}
	now := time.Now().UTC()
	events := make([]*domain.KubernetesOutboxEvent, 0, len(m.k8sOutbox))
	for _, event := range m.k8sOutbox {
		if event.Status != domain.KubernetesOutboxPending && event.Status != domain.KubernetesOutboxFailed {
			continue
		}
		if event.NextAttemptAt.After(now) || (!event.LockedUntil.IsZero() && event.LockedUntil.After(now)) {
			continue
		}
		events = append(events, event)
	}
	slices.SortFunc(events, func(a, b *domain.KubernetesOutboxEvent) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	if len(events) > limit {
		events = events[:limit]
	}
	out := make([]*domain.KubernetesOutboxEvent, 0, len(events))
	for _, event := range events {
		event.LockedUntil = now.Add(leaseFor)
		event.UpdatedAt = now
		out = append(out, cloneKubernetesOutboxEvent(event))
	}
	return out, nil
}

func (m *MemoryStore) MarkKubernetesOutboxApplied(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	event, ok := m.k8sOutbox[id]
	if !ok {
		return ErrNotFound
	}
	event.Status = domain.KubernetesOutboxApplied
	event.LockedUntil = time.Time{}
	event.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *MemoryStore) MarkKubernetesOutboxFailed(_ context.Context, id string, lastError string, retryAfter time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	event, ok := m.k8sOutbox[id]
	if !ok {
		return ErrNotFound
	}
	if event.Status == domain.KubernetesOutboxApplied && !m.outboxHasDeleteLocked(event.AggregateType, event.AggregateID) {
		// S-377: parity with Postgres — a superseded event is revived only
		// when its aggregate was deleted (the worker then applies the delete).
		return nil
	}
	event.Status = domain.KubernetesOutboxFailed
	event.Attempts++
	event.LastError = lastError
	event.NextAttemptAt = time.Now().UTC().Add(retryAfter)
	event.LockedUntil = time.Time{}
	event.UpdatedAt = time.Now().UTC()
	return nil
}

// outboxHasDeleteLocked reports whether a delete event exists for the
// aggregate. Callers hold m.mu.
func (m *MemoryStore) outboxHasDeleteLocked(aggregateType, aggregateID string) bool {
	for _, e := range m.k8sOutbox {
		if e.AggregateType == aggregateType && e.AggregateID == aggregateID &&
			(e.Operation == domain.KubernetesOpDeleteAgent || e.Operation == domain.KubernetesOpDeleteSquad) {
			return true
		}
	}
	return false
}

func (m *MemoryStore) ListKubernetesOutbox(_ context.Context, status domain.KubernetesOutboxStatus, limit int) ([]*domain.KubernetesOutboxEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := []*domain.KubernetesOutboxEvent{}
	for _, event := range m.k8sOutbox {
		if status == "" || event.Status == status {
			out = append(out, cloneKubernetesOutboxEvent(event))
		}
	}
	slices.SortFunc(out, func(a, b *domain.KubernetesOutboxEvent) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) CreateMessage(ctx context.Context, msg *domain.Message) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	target, ok := m.agents[msg.ToAgentID]
	if !ok {
		return nil, ErrNotFound
	}
	created := cloneMessage(msg)
	created.ID = uuid.NewString()
	created.SquadID = target.SquadID
	if len(created.Payload) == 0 {
		created.Payload = []byte(`{}`)
	}
	if created.Type == "" {
		created.Type = domain.MessageConsult
	}
	if created.Status == "" {
		created.Status = domain.MessagePending
	}
	if created.MaxAttempts <= 0 {
		created.MaxAttempts = defaultMessageMaxAttempts
	}
	if created.NextRetryAt.IsZero() {
		created.NextRetryAt = now
	}
	if created.ExpiresAt.IsZero() {
		created.ExpiresAt = now.Add(defaultMessageTTL)
	}
	created.CreatedAt = now
	m.messages[created.ID] = created
	m.drainPendingAuditsLocked(ctx, created.ID)
	return cloneMessage(created), nil
}

// ReleaseHeldTaskMessages (T-15) releases held task-thread messages of
// one task to the pending inbox. Expiry is refreshed from release time so
// a message parked in Backlog for days is not born expired.
func (m *MemoryStore) ReleaseHeldTaskMessages(_ context.Context, taskID, agentID string) (int, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(agentID) == "" {
		return 0, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	released := 0
	for _, msg := range m.messages {
		if msg.Status != domain.MessageHeld || msg.ToAgentID != agentID || payloadTaskID(msg.Payload) != taskID {
			continue
		}
		msg.Status = domain.MessagePending
		msg.NextRetryAt = now
		msg.ExpiresAt = now.Add(defaultMessageTTL)
		released++
	}
	return released, nil
}

// payloadTaskID extracts task_id from a message payload (” when absent).
func payloadTaskID(payload []byte) string {
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		return ""
	}
	if id, ok := obj["task_id"].(string); ok {
		return id
	}
	return ""
}

func (m *MemoryStore) ListPendingMessages(_ context.Context, agentID string) ([]*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	out := []*domain.Message{}
	for _, msg := range m.messages {
		expireMessageIfDue(msg, now)
		if msg.ToAgentID == agentID && msg.Status == domain.MessagePending && !msg.NextRetryAt.After(now) {
			out = append(out, cloneMessage(msg))
		}
	}
	sortMessages(out)
	return out, nil
}

func (m *MemoryStore) HasPendingMessages(_ context.Context, agentID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return false, ErrNotFound
	}
	now := time.Now().UTC()
	for _, msg := range m.messages {
		expireMessageIfDue(msg, now)
		if msg.ToAgentID == agentID && msg.Status == domain.MessagePending {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) WaitForAgentWork(ctx context.Context, agentID string, timeout time.Duration) (bool, error) {
	if timeout <= 0 {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.hasReadyWorkLocked(agentID, time.Now().UTC())
	}
	deadline := time.Now().UTC().Add(timeout)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		m.mu.Lock()
		available, err := m.hasReadyWorkLocked(agentID, time.Now().UTC())
		m.mu.Unlock()
		if available || err != nil {
			return available, err
		}
		if time.Now().UTC().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *MemoryStore) hasReadyWorkLocked(agentID string, now time.Time) (bool, error) {
	if _, ok := m.agents[agentID]; !ok {
		return false, ErrNotFound
	}
	for _, task := range m.tasks {
		if task.AssigneeAgentID != agentID {
			continue
		}
		// S-432: a dependency-blocked to-do is not work (S-278 claim rule).
		if task.Status == domain.TaskInProgress || (task.Status == domain.TaskTodo && !m.taskBlockedLocked(task.ID)) {
			return true, nil
		}
	}
	for _, msg := range m.messages {
		expireMessageIfDue(msg, now)
		if msg.ToAgentID == agentID && msg.Status == domain.MessagePending && !msg.NextRetryAt.After(now) {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) ListAgentMessageHistory(_ context.Context, agentID string) ([]*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	resetAt := m.agents[agentID].ChatResetAt
	out := []*domain.Message{}
	for _, msg := range m.messages {
		expireMessageIfDue(msg, now)
		if msg.ToAgentID != agentID {
			continue
		}
		// S-162: respect the chat reset boundary.
		if !resetAt.IsZero() && !msg.CreatedAt.After(resetAt) {
			continue
		}
		out = append(out, cloneMessage(msg))
	}
	sortMessages(out)
	return out, nil
}

// CountMessagesByCorrelation (S-164) counts messages sharing a correlation_id
// so the send path can cap reply-chain depth. Empty IDs are rejected rather
// than silently matching uncorrelated traffic.
func (m *MemoryStore) CountMessagesByCorrelation(_ context.Context, correlationID string) (int, error) {
	if strings.TrimSpace(correlationID) == "" {
		return 0, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, msg := range m.messages {
		if msg.CorrelationID == correlationID {
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) AgentReceivedConsult(_ context.Context, agentID, fromAgentID, correlationID string) (bool, error) {
	if strings.TrimSpace(agentID) == "" || strings.TrimSpace(fromAgentID) == "" || strings.TrimSpace(correlationID) == "" {
		return false, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range m.messages {
		if msg.ToAgentID == agentID && msg.FromType == "agent" && msg.FromID == fromAgentID &&
			msg.Type == domain.MessageConsult && (msg.ID == correlationID || msg.CorrelationID == correlationID) {
			return true, nil
		}
	}
	return false, nil
}

// ResetAgentChat (S-162) mirrors the Postgres implementation: archive
// the transcript into agent memory and move the boundary to now.
// S-212: the transcript carries its write-time embedding + model.
func (m *MemoryStore) ResetAgentChat(_ context.Context, agentID, squadID, transcript string, metadata json.RawMessage, embedding []float64, embeddingModel string) (int, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, ok := m.agents[agentID]
	if !ok {
		return 0, time.Time{}, ErrNotFound
	}
	resetAt := time.Now().UTC()
	archived := 0
	for _, msg := range m.messages {
		if msg.ToAgentID != agentID {
			continue
		}
		if !agent.ChatResetAt.IsZero() && !msg.CreatedAt.After(agent.ChatResetAt) {
			continue
		}
		archived++
	}
	if archived > 0 {
		mem := &domain.AgentMemory{
			ID:             uuid.NewString(),
			AgentID:        agentID,
			SquadID:        squadID,
			Content:        transcript,
			TrustLevel:     "distilled",
			Provenance:     "chat_reset",
			ReviewStatus:   "approved",
			Embedding:      append([]float64(nil), embedding...),
			EmbeddingModel: embeddingModel,
			Metadata:       defaultJSON(metadata, "{}"),
			CreatedAt:      resetAt,
		}
		m.agentMemory[mem.ID] = mem
	}
	agent.ChatResetAt = resetAt
	// S-375: the reset time is the browser epoch on the Agent CR.
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, agent)
	return archived, resetAt, nil
}

func (m *MemoryStore) AckMessage(ctx context.Context, agentID string, messageID string) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[messageID]
	if !ok || msg.ToAgentID != agentID {
		return nil, ErrNotFound
	}
	if msg.Status == domain.MessagePending {
		msg.Status = domain.MessageDelivered
		msg.DeliveredAt = time.Now().UTC()
	}
	m.drainPendingAuditsLocked(ctx, messageID)
	return cloneMessage(msg), nil
}

func (m *MemoryStore) UpdateMessagePayload(ctx context.Context, messageID string, payload json.RawMessage, status domain.MessageStatus) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[messageID]
	if !ok {
		return nil, ErrNotFound
	}
	msg.Payload = payload
	msg.Status = status
	if status == domain.MessageDelivered && msg.DeliveredAt.IsZero() {
		msg.DeliveredAt = time.Now().UTC()
	}
	m.drainPendingAuditsLocked(ctx, messageID)
	return cloneMessage(msg), nil
}

func (m *MemoryStore) FailMessage(ctx context.Context, agentID string, messageID string, reason string) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[messageID]
	if !ok || msg.ToAgentID != agentID {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	expireMessageIfDue(msg, now)
	m.drainPendingAuditsLocked(ctx, messageID)
	if msg.Status != domain.MessagePending {
		return cloneMessage(msg), nil
	}
	msg.Attempts++
	if msg.MaxAttempts <= 0 {
		msg.MaxAttempts = defaultMessageMaxAttempts
	}
	if msg.Attempts >= msg.MaxAttempts {
		msg.Status = domain.MessageDead
		msg.DeliveredAt = now
		msg.TerminalReason = trimMessageReason(reason)
		if msg.TerminalReason == "" {
			msg.TerminalReason = "retry attempts exhausted"
		}
		return cloneMessage(msg), nil
	}
	msg.NextRetryAt = now.Add(defaultMessageRetryDelay)
	return cloneMessage(msg), nil
}

func (m *MemoryStore) CancelChatTurn(_ context.Context, agentID, messageID string) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	resetAt := m.agents[agentID].ChatResetAt
	var live *domain.Message
	for _, msg := range m.messages {
		if messageID != "" && msg.ID != messageID {
			continue
		}
		if !m.cancelableChatTurnLocked(msg, agentID, resetAt) {
			continue
		}
		if live == nil || answeredBefore(msg, live) {
			live = msg
		}
	}
	if live == nil {
		return nil, ErrNotFound
	}
	live.Status = domain.MessageCancelled
	live.TerminalReason = "cancelled by user"
	return cloneMessage(live), nil
}

// answeredBefore orders live chat turns the way the runtime answers them
// (#612): pending messages first, oldest first; then delivered ones,
// newest first.
func answeredBefore(a, b *domain.Message) bool {
	aPending := a.Status == domain.MessagePending
	if aPending != (b.Status == domain.MessagePending) {
		return aPending
	}
	if a.CreatedAt.Equal(b.CreatedAt) {
		return aPending == (a.ID < b.ID)
	}
	return aPending == a.CreatedAt.Before(b.CreatedAt)
}

// cancelableChatTurnLocked reports whether one message is a live
// user→agent turn that a chat reset can cancel (S-189 split out of
// CancelChatTurn). Caller holds the write lock.
func (m *MemoryStore) cancelableChatTurnLocked(msg *domain.Message, agentID string, resetAt time.Time) bool {
	if msg.ToAgentID != agentID || msg.FromType != "user" {
		return false
	}
	if msg.Status != domain.MessagePending && msg.Status != domain.MessageDelivered {
		return false
	}
	if !resetAt.IsZero() && !msg.CreatedAt.After(resetAt) {
		return false
	}
	if m.agentRepliedToLocked(msg.ID) {
		return false
	}
	return true
}

// agentRepliedToLocked reports whether the agent has already answered the
// user message (S-175): a human-chat reply carries the trigger message id
// as its correlation_id.
// NotifyChatStream hands the payloads straight to the sink: a memory store
// is one replica (ADR-0031).
func (m *MemoryStore) NotifyChatStream(_ context.Context, payloads []string) error {
	m.mu.RLock()
	sink := m.chatSink
	m.mu.RUnlock()
	if sink == nil {
		return nil
	}
	for _, payload := range payloads {
		sink.Deliver(payload)
	}
	return nil
}

// SetChatStreamSink implements ChatStreamStore.
func (m *MemoryStore) SetChatStreamSink(sink ChatStreamSink) {
	m.mu.Lock()
	m.chatSink = sink
	m.mu.Unlock()
}

// IsLiveChatTurn implements ChatStreamStore.
func (m *MemoryStore) IsLiveChatTurn(_ context.Context, agentID, messageID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	agent, ok := m.agents[agentID]
	if !ok {
		return false, nil
	}
	msg, ok := m.messages[messageID]
	if !ok || msg.ToAgentID != agentID || msg.FromType != "user" {
		return false, nil
	}
	if msg.Status != domain.MessagePending && msg.Status != domain.MessageDelivered {
		return false, nil
	}
	if !agent.ChatResetAt.IsZero() && !msg.CreatedAt.After(agent.ChatResetAt) {
		return false, nil
	}
	for _, r := range m.messages {
		if r.FromType == "agent" && r.CorrelationID == messageID && !isInterimPayload(r.Payload) {
			return false, nil
		}
	}
	return true, nil
}

// isInterimPayload reports an S-195 interim reply (payload interim=true).
func isInterimPayload(payload json.RawMessage) bool {
	var p struct {
		Interim bool `json:"interim"`
	}
	return json.Unmarshal(payload, &p) == nil && p.Interim
}

func (m *MemoryStore) agentRepliedToLocked(userMessageID string) bool {
	for _, msg := range m.messages {
		if msg.FromType == "agent" && msg.CorrelationID == userMessageID {
			return true
		}
	}
	return false
}

func (m *MemoryStore) GetMessage(_ context.Context, messageID string) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[messageID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneMessage(msg), nil
}

// clampInboxLimit bounds the per-section page size for inbox listings.
func clampInboxLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 200 {
		return 200
	}
	return limit
}

// ListAgentInbox (S-174) builds the queue snapshot from the live map.
// Pending is oldest-first (the waiting queue); the other sections are
// newest-first (what just happened).
func (m *MemoryStore) ListAgentInbox(_ context.Context, agentID string, limit int) (*domain.AgentInboxSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	limit = clampInboxLimit(limit)
	now := time.Now().UTC()
	snap := &domain.AgentInboxSnapshot{
		Pending:   []*domain.Message{},
		Retrying:  []*domain.Message{},
		Delivered: []*domain.Message{},
		Dead:      []*domain.Message{},
	}
	for _, msg := range m.messages {
		expireMessageIfDue(msg, now)
		if msg.ToAgentID != agentID {
			continue
		}
		bucketAgentInboxMessage(snap, msg, limit)
	}
	sortMessages(snap.Pending) // oldest waiting first
	sortMessages(snap.Retrying)
	reverseMessages(snap.Retrying)
	sortMessages(snap.Delivered)
	reverseMessages(snap.Delivered)
	sortMessages(snap.Dead)
	reverseMessages(snap.Dead)
	return snap, nil
}

// bucketAgentInboxMessage folds one message into the inbox snapshot:
// counts always, list entries only while under the per-status limit
// (S-189 split out of ListAgentInbox).
func bucketAgentInboxMessage(snap *domain.AgentInboxSnapshot, msg *domain.Message, limit int) {
	switch msg.Status {
	case domain.MessagePending:
		if msg.Attempts > 0 {
			snap.RetryingCount++
			if len(snap.Retrying) < limit {
				snap.Retrying = append(snap.Retrying, cloneMessage(msg))
			}
			return
		}
		snap.PendingCount++
		if snap.OldestPendingAt == nil || msg.CreatedAt.Before(*snap.OldestPendingAt) {
			t := msg.CreatedAt
			snap.OldestPendingAt = &t
		}
		if len(snap.Pending) < limit {
			snap.Pending = append(snap.Pending, cloneMessage(msg))
		}
	case domain.MessageDelivered:
		snap.DeliveredCount++
		if len(snap.Delivered) < limit {
			snap.Delivered = append(snap.Delivered, cloneMessage(msg))
		}
	case domain.MessageDead:
		snap.DeadCount++
		if len(snap.Dead) < limit {
			snap.Dead = append(snap.Dead, cloneMessage(msg))
		}
	}
}

// ReplayDeadMessage (S-174) puts a dead letter back on the queue. The
// correlation chain is untouched: replay is an operator action and the
// send-path chain budget only gates new sends, so a replayed message is a
// fresh delivery attempt without consuming anyone's budget.
func (m *MemoryStore) ReplayDeadMessage(ctx context.Context, messageID string) (*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[messageID]
	if !ok {
		return nil, ErrNotFound
	}
	if msg.Status != domain.MessageDead {
		return nil, ErrConflict
	}
	now := time.Now().UTC()
	msg.Status = domain.MessagePending
	msg.Attempts = 0
	msg.NextRetryAt = now
	msg.ExpiresAt = now.Add(defaultMessageTTL)
	msg.DeliveredAt = time.Time{}
	msg.TerminalReason = ""
	m.drainPendingAuditsLocked(ctx, msg.ID)
	return cloneMessage(msg), nil
}

// ListDeadLetters (S-174) scans all squads' dead messages, newest first.
func (m *MemoryStore) ListDeadLetters(_ context.Context, filter domain.DeadLetterFilter) ([]*domain.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	reason := strings.ToLower(strings.TrimSpace(filter.Reason))
	out := []*domain.Message{}
	for _, msg := range m.messages {
		if !deadLetterMatches(msg, filter, reason) {
			continue
		}
		if len(out) < limit {
			out = append(out, cloneMessage(msg))
		}
	}
	sortMessages(out)
	reverseMessages(out)
	return out, nil
}

// deadLetterMatches applies the dead-letter filter (squad, agent, type,
// reason substring, created window) to one message (S-189 split out of
// ListDeadLetters). `reason` is the pre-lowercased filter reason.
func deadLetterMatches(msg *domain.Message, filter domain.DeadLetterFilter, reason string) bool {
	if msg.Status != domain.MessageDead {
		return false
	}
	if filter.SquadID != "" && msg.SquadID != filter.SquadID {
		return false
	}
	if filter.AgentID != "" && msg.ToAgentID != filter.AgentID {
		return false
	}
	if filter.Type != "" && string(msg.Type) != filter.Type {
		return false
	}
	if reason != "" && !strings.Contains(strings.ToLower(msg.TerminalReason), reason) {
		return false
	}
	if filter.Since != nil && msg.CreatedAt.Before(*filter.Since) {
		return false
	}
	if filter.Until != nil && msg.CreatedAt.After(*filter.Until) {
		return false
	}
	return true
}

// DeleteMessage hard-prunes one row (admin only; handler enforces).
func (m *MemoryStore) DeleteMessage(_ context.Context, messageID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.messages[messageID]; !ok {
		return ErrNotFound
	}
	delete(m.messages, messageID)
	return nil
}

// SweepConsultTimeouts (S-173) posts one synthetic consult_timeout reply
// per expired unanswered consult. The notified marker is set before the
// asker-exists check so deleted askers do not keep rows in the due set.
func (m *MemoryStore) SweepConsultTimeouts(_ context.Context, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	posted := 0
	for _, msg := range m.messages {
		thread := consultThreadID(msg)
		if !m.consultTimeoutDueLocked(msg, now, thread) {
			continue
		}
		msg.TimeoutNotifiedAt = now
		asker, ok := m.agents[msg.FromID]
		if !ok {
			continue // sender deleted: nothing to notify, but never re-notify
		}
		reply := buildConsultTimeoutReply(msg, asker.SquadID, thread, now)
		m.messages[reply.ID] = reply
		posted++
	}
	return posted, nil
}

// consultThreadID resolves the conversation thread for a consult: the
// correlation id when present, otherwise the message's own id
// (S-189 split out of SweepConsultTimeouts).
func consultThreadID(msg *domain.Message) string {
	if msg.CorrelationID != "" {
		return msg.CorrelationID
	}
	return msg.ID
}

// consultTimeoutDueLocked reports whether one message is an agent consult
// whose deadline passed without a reply (S-189 split). Caller holds the
// write lock.
func (m *MemoryStore) consultTimeoutDueLocked(msg *domain.Message, now time.Time, thread string) bool {
	if msg.Type != domain.MessageConsult || msg.FromType != "agent" {
		return false
	}
	if msg.TimeoutAt.IsZero() || !msg.TimeoutNotifiedAt.IsZero() || msg.TimeoutAt.After(now) {
		return false
	}
	if msg.Status != domain.MessagePending && msg.Status != domain.MessageDelivered {
		return false
	}
	if m.threadHasReplyLocked(thread, msg.ToAgentID) {
		return false
	}
	return true
}

// buildConsultTimeoutReply fabricates the synthetic timeout reply posted
// back to the asking agent (S-189 split).
func buildConsultTimeoutReply(msg *domain.Message, squadID, thread string, now time.Time) *domain.Message {
	return &domain.Message{
		ID:             uuid.NewString(),
		FromType:       "agent",
		FromID:         msg.ToAgentID,
		ToAgentID:      msg.FromID,
		SquadID:        squadID,
		Type:           domain.MessageReply,
		Payload:        consultTimeoutPayload(msg),
		Status:         domain.MessagePending,
		CorrelationID:  thread,
		Attempts:       0,
		MaxAttempts:    defaultMessageMaxAttempts,
		NextRetryAt:    now,
		ExpiresAt:      now.Add(defaultMessageTTL),
		TerminalReason: consultTimeoutReason,
		CreatedAt:      now,
	}
}

// threadHasReplyLocked reports whether the responder already answered in
// the correlation thread (any reply counts — the consult was heard).
func (m *MemoryStore) threadHasReplyLocked(correlationID, responderID string) bool {
	for _, msg := range m.messages {
		if msg.CorrelationID == correlationID && msg.Type == domain.MessageReply &&
			msg.FromType == "agent" && msg.FromID == responderID {
			return true
		}
	}
	return false
}

func reverseMessages(messages []*domain.Message) {
	slices.Reverse(messages)
}

func (m *MemoryStore) nextTaskPosition(boardID string, status domain.TaskStatus) int {
	next := 1
	for _, task := range m.tasks {
		if task.BoardID == boardID && task.Status == status && task.Position >= next {
			next = task.Position + 1
		}
	}
	return next
}

// nextTaskNumberLocked returns the next per-squad sequential task reference
// number (S-184). Caller must hold m.mu. Mirrors the Postgres
// coalesce(max(task_number),0)+1 WHERE squad_id logic.
func (m *MemoryStore) nextTaskNumberLocked(squadID string) int {
	next := 1
	for _, task := range m.tasks {
		if task.SquadID == squadID && task.TaskNumber >= next {
			next = task.TaskNumber + 1
		}
	}
	return next
}

func sortMessages(messages []*domain.Message) {
	slices.SortFunc(messages, func(a, b *domain.Message) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func cloneUser(u *domain.User) *domain.User {
	if u == nil {
		return nil
	}
	v := *u
	return &v
}

func cloneSquad(s *domain.Squad) *domain.Squad {
	if s == nil {
		return nil
	}
	v := *s
	v.OperatingModel = slices.Clone(s.OperatingModel)
	v.BoardPolicy = cloneBoardPolicy(s.BoardPolicy)
	return &v
}

// cloneBoardPolicy deep-copies the pointer fields so stored policies are
// immune to caller mutation.
func cloneBoardPolicy(p domain.BoardPolicy) domain.BoardPolicy {
	var out domain.BoardPolicy
	if p.ReopenCapPerDay != nil {
		v := *p.ReopenCapPerDay
		out.ReopenCapPerDay = &v
	}
	if p.UnblockCapPerDay != nil {
		v := *p.UnblockCapPerDay
		out.UnblockCapPerDay = &v
	}
	if p.SelfApproveDefault != nil {
		v := *p.SelfApproveDefault
		out.SelfApproveDefault = &v
	}
	if p.LeaderApprovalAllowed != nil {
		v := *p.LeaderApprovalAllowed
		out.LeaderApprovalAllowed = &v
	}
	if p.LeaderGrants != nil {
		out.LeaderGrants = make(map[string]domain.LeaderGrant, len(p.LeaderGrants))
		for k, g := range p.LeaderGrants {
			out.LeaderGrants[k] = g
		}
	}
	return out
}

func cloneAgent(a *domain.Agent) *domain.Agent {
	if a == nil {
		return nil
	}
	v := *a
	v.Permissions = slices.Clone(a.Permissions)
	v.WorkspaceSecrets = slices.Clone(a.WorkspaceSecrets)
	return &v
}

func cloneAgentIdentity(i *domain.AgentIdentity) *domain.AgentIdentity {
	if i == nil {
		return nil
	}
	v := *i
	return &v
}

func (m *MemoryStore) LatestAppliedAgentUpsert(_ context.Context, agentID string) (*domain.KubernetesOutboxEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest *domain.KubernetesOutboxEvent
	for _, event := range m.k8sOutbox {
		if event.AggregateType != domain.KubernetesAggregateAgent || event.AggregateID != agentID {
			continue
		}
		if event.Operation != domain.KubernetesOpUpsertAgent || event.Status != domain.KubernetesOutboxApplied {
			continue
		}
		if latest == nil || event.UpdatedAt.After(latest.UpdatedAt) {
			latest = event
		}
	}
	if latest == nil {
		return nil, ErrNotFound
	}
	return cloneKubernetesOutboxEvent(latest), nil
}

func (m *MemoryStore) RecordWakeLatency(_ context.Context, e *domain.WakeLatencyEvent) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := e.AgentID + "|" + e.ContainerStartedAt.UTC().Format(time.RFC3339Nano)
	if _, exists := m.wakeLatencyKey[key]; exists {
		return false, nil
	}
	stored := *e
	stored.ID = uuid.NewString()
	m.wakeLatency[stored.ID] = &stored
	m.wakeLatencyKey[key] = stored.ID
	return true, nil
}

func (m *MemoryStore) ListWakeLatency(_ context.Context, squadID string, since time.Time, limit int) ([]*domain.WakeLatencyEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.WakeLatencyEvent{}
	for _, event := range m.wakeLatency {
		if squadID != "" && event.SquadID != squadID {
			continue
		}
		if !event.ClaimedAt.After(since) {
			continue
		}
		cp := *event
		out = append(out, &cp)
	}
	slices.SortFunc(out, func(a, b *domain.WakeLatencyEvent) int {
		return b.ClaimedAt.Compare(a.ClaimedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func cloneKubernetesOutboxEvent(event *domain.KubernetesOutboxEvent) *domain.KubernetesOutboxEvent {
	if event == nil {
		return nil
	}
	v := *event
	v.Payload = slices.Clone(event.Payload)
	return &v
}

func cloneBoard(b *domain.Board) *domain.Board {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

func cloneTask(t *domain.Task) *domain.Task {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func taskWithExecution(t *domain.Task, exec *domain.TaskExecution) *domain.Task {
	out := cloneTask(t)
	if out == nil || exec == nil {
		return out
	}
	out.ExecutionID = exec.ID
	out.WorkerID = exec.WorkerID
	out.FencingToken = exec.FencingToken
	out.LeaseExpiresAt = exec.LeaseExpiresAt
	out.ReviewerFeedback = exec.ReviewerFeedback
	return out
}

func cloneTaskExecution(exec *domain.TaskExecution) *domain.TaskExecution {
	if exec == nil {
		return nil
	}
	v := *exec
	if exec.SubagentThread != nil {
		v.SubagentThread = append(json.RawMessage(nil), exec.SubagentThread...)
	}
	return &v
}

func cloneAgentMemory(memory *domain.AgentMemory) *domain.AgentMemory {
	if memory == nil {
		return nil
	}
	v := *memory
	v.Metadata = slices.Clone(memory.Metadata)
	v.Embedding = slices.Clone(memory.Embedding)
	return &v
}

func (m *MemoryStore) CreateInboxMessage(ctx context.Context, msg *domain.InboxMessage) (*domain.InboxMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[msg.UserID]; !ok {
		return nil, ErrNotFound
	}
	// S-203 WP3: squad_id is optional — user-level notifications
	// (budget warnings) carry no squad context.
	if msg.SquadID != "" {
		if _, ok := m.squads[msg.SquadID]; !ok {
			return nil, ErrNotFound
		}
	}
	created := *msg
	created.ID = uuid.NewString()
	if created.Kind == "" {
		created.Kind = domain.InboxActionRequired
	}
	created.CreatedAt = time.Now().UTC()
	m.inbox[created.ID] = &created
	m.drainPendingAuditsLocked(ctx, created.ID)
	copyMsg := created
	return &copyMsg, nil
}

func (m *MemoryStore) ListInboxMessages(_ context.Context, userID string, unreadOnly bool, limit int) ([]*domain.InboxMessage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := []*domain.InboxMessage{}
	for _, msg := range m.inbox {
		if msg.UserID != userID {
			continue
		}
		if unreadOnly && msg.ReadAt != nil {
			continue
		}
		copyMsg := *msg
		out = append(out, &copyMsg)
	}
	slices.SortFunc(out, func(a, b *domain.InboxMessage) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListInboxPage (S-239) returns one newest-first page plus the total
// count of matching messages so the inbox pager can render without a
// second query.
func (m *MemoryStore) ListInboxPage(_ context.Context, userID string, unreadOnly bool, limit, offset int) ([]*domain.InboxMessage, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	all := []*domain.InboxMessage{}
	for _, msg := range m.inbox {
		if msg.UserID != userID {
			continue
		}
		if unreadOnly && msg.ReadAt != nil {
			continue
		}
		all = append(all, msg)
	}
	slices.SortFunc(all, func(a, b *domain.InboxMessage) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	total := len(all)
	if offset > total {
		offset = total
	}
	out := all[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	copies := make([]*domain.InboxMessage, 0, len(out))
	for _, msg := range out {
		copyMsg := *msg
		copies = append(copies, &copyMsg)
	}
	return copies, total, nil
}

func (m *MemoryStore) MarkInboxMessageRead(ctx context.Context, userID string, id string) (*domain.InboxMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.inbox[id]
	if !ok || msg.UserID != userID {
		return nil, ErrNotFound
	}
	if msg.ReadAt == nil {
		t := time.Now().UTC()
		msg.ReadAt = &t
	}
	m.drainPendingAuditsLocked(ctx, id)
	copyMsg := *msg
	return &copyMsg, nil
}

func (m *MemoryStore) GetInboxMessage(_ context.Context, id string) (*domain.InboxMessage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	msg, ok := m.inbox[id]
	if !ok {
		return nil, ErrNotFound
	}
	copyMsg := *msg
	return &copyMsg, nil
}

// DeleteInboxMessage (S-193) permanently removes an inbox message.
// Inbox semantics: messages are never auto-removed — only explicit user
// delete reaches here. Empty userID skips recipient scoping (the handler
// has enforced platform_admin for that path).
func (m *MemoryStore) DeleteInboxMessage(_ context.Context, id string, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.inbox[id]
	if !ok || (userID != "" && msg.UserID != userID) {
		return ErrNotFound
	}
	delete(m.inbox, id)
	// S-216: cascade — deleting the message reclaims its attachments
	// (mirrors the Postgres ON DELETE CASCADE).
	for attID, att := range m.inboxAttachments {
		if att.MessageID == id {
			delete(m.inboxAttachments, attID)
		}
	}
	return nil
}

// CreateInboxAttachment (S-216) stores one attachment against an
// existing inbox message.
func (m *MemoryStore) CreateInboxAttachment(_ context.Context, a *domain.InboxAttachment) (*domain.InboxAttachment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.inbox[a.MessageID]; !ok {
		return nil, ErrNotFound
	}
	created := *a
	if created.ID == "" {
		created.ID = uuid.NewString()
	}
	created.CreatedAt = time.Now().UTC()
	stored := created
	m.inboxAttachments[created.ID] = &stored
	return &created, nil
}

// GetInboxAttachment (S-216) returns one attachment including bytes.
func (m *MemoryStore) GetInboxAttachment(_ context.Context, id string) (*domain.InboxAttachment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	att, ok := m.inboxAttachments[id]
	if !ok {
		return nil, ErrNotFound
	}
	out := *att
	return &out, nil
}

// ListInboxAttachmentMeta (S-216) batch-fetches metadata (no bytes)
// grouped by message id, oldest first.
func (m *MemoryStore) ListInboxAttachmentMeta(_ context.Context, messageIDs []string) (map[string][]domain.InboxAttachment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	wanted := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		wanted[id] = true
	}
	out := map[string][]domain.InboxAttachment{}
	for _, att := range m.inboxAttachments {
		if !wanted[att.MessageID] {
			continue
		}
		meta := *att
		meta.Data = nil
		out[att.MessageID] = append(out[att.MessageID], meta)
	}
	for k := range out {
		slices.SortFunc(out[k], func(a, b domain.InboxAttachment) int {
			return a.CreatedAt.Compare(b.CreatedAt)
		})
	}
	return out, nil
}

// CreateNotification (S-193) files a recipient-scoped alert for the bell.
// SquadID may be empty for user-level alerts (S-203 WP4 budget events);
// when set, the squad must exist.
func (m *MemoryStore) CreateNotification(_ context.Context, n *domain.Notification) (*domain.Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[n.UserID]; !ok {
		return nil, ErrNotFound
	}
	if n.SquadID != "" {
		if _, ok := m.squads[n.SquadID]; !ok {
			return nil, ErrNotFound
		}
	}
	created := *n
	created.ID = uuid.NewString()
	if created.Severity == "" {
		created.Severity = domain.NotificationWarning
	}
	created.CreatedAt = time.Now().UTC()
	m.notifications[created.ID] = &created
	copyN := created
	return &copyN, nil
}

func (m *MemoryStore) ListNotifications(_ context.Context, userID string, unreadOnly bool, limit int) ([]*domain.Notification, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := []*domain.Notification{}
	for _, n := range m.notifications {
		if n.UserID != userID {
			continue
		}
		if unreadOnly && n.ReadAt != nil {
			continue
		}
		copyN := *n
		out = append(out, &copyN)
	}
	slices.SortFunc(out, func(a, b *domain.Notification) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListNotificationsPage returns one newest-first page plus the total
// matching count, mirroring ListInboxPage so the notifications page can
// pager-render without a second query.
func (m *MemoryStore) ListNotificationsPage(_ context.Context, userID string, unreadOnly bool, limit, offset int) ([]*domain.Notification, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	all := []*domain.Notification{}
	for _, n := range m.notifications {
		if n.UserID != userID {
			continue
		}
		if unreadOnly && n.ReadAt != nil {
			continue
		}
		all = append(all, n)
	}
	slices.SortFunc(all, func(a, b *domain.Notification) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	total := len(all)
	if offset > total {
		offset = total
	}
	out := all[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	copies := make([]*domain.Notification, 0, len(out))
	for _, n := range out {
		copyN := *n
		copies = append(copies, &copyN)
	}
	return copies, total, nil
}

// HasRecentNotificationForTask (S-197) backs the stuck-scanner dedupe:
// one prior task_stuck row created at or after since suppresses re-filing.
func (m *MemoryStore) HasRecentNotificationForTask(_ context.Context, taskID string, typ domain.NotificationType, since time.Time) (bool, error) {
	if taskID == "" {
		return false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.notifications {
		if n.TaskID == taskID && n.Type == typ && !n.CreatedAt.Before(since) {
			return true, nil
		}
	}
	return false, nil
}

// ListStaleInProgressTasks (S-197) mirrors the Postgres sweep: in-progress
// tasks whose row, thread messages, and execution heartbeats all predate
// cutoff. Thread activity is the payload task_id linkage written by
// appendTaskThreadEvent (S-181/183).
func (m *MemoryStore) ListStaleInProgressTasks(_ context.Context, cutoff time.Time) ([]*domain.Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.Task{}
	for _, t := range m.tasks {
		if t.Status != domain.TaskInProgress || !t.UpdatedAt.Before(cutoff) {
			continue
		}
		if m.taskThreadActivitySinceLocked(t.ID, cutoff) || m.taskExecutionActivitySinceLocked(t.ID, cutoff) {
			continue
		}
		copyT := *t
		out = append(out, &copyT)
	}
	slices.SortFunc(out, func(a, b *domain.Task) int {
		return a.UpdatedAt.Compare(b.UpdatedAt)
	})
	return out, nil
}

// taskThreadActivitySinceLocked reports whether any task-thread message
// (payload carries task_id) was created at or after cutoff.
func (m *MemoryStore) taskThreadActivitySinceLocked(taskID string, cutoff time.Time) bool {
	for _, msg := range m.messages {
		if msg.CreatedAt.Before(cutoff) {
			continue
		}
		var payload struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err == nil && payload.TaskID == taskID {
			return true
		}
	}
	return false
}

// taskExecutionActivitySinceLocked reports whether any execution row for
// the task (heartbeat or state change) was updated at or after cutoff.
func (m *MemoryStore) taskExecutionActivitySinceLocked(taskID string, cutoff time.Time) bool {
	for _, e := range m.taskExecs {
		if e.TaskID == taskID && !e.UpdatedAt.Before(cutoff) {
			return true
		}
	}
	return false
}

func (m *MemoryStore) MarkNotificationRead(_ context.Context, userID string, id string) (*domain.Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.notifications[id]
	if !ok || n.UserID != userID {
		return nil, ErrNotFound
	}
	if n.ReadAt == nil {
		t := time.Now().UTC()
		n.ReadAt = &t
	}
	copyN := *n
	return &copyN, nil
}

func (m *MemoryStore) MarkAllNotificationsRead(_ context.Context, userID string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	now := time.Now().UTC()
	for _, n := range m.notifications {
		if n.UserID == userID && n.ReadAt == nil {
			t := now
			n.ReadAt = &t
			count++
		}
	}
	return count, nil
}

// DeleteNotification removes one notification owned by userID.
func (m *MemoryStore) DeleteNotification(_ context.Context, userID string, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.notifications[id]
	if !ok || n.UserID != userID {
		return ErrNotFound
	}
	delete(m.notifications, id)
	return nil
}

// DeleteAllNotifications permanently removes every notification owned
// by userID (read and unread alike — this is the explicit user action,
// distinct from the S-198 retention sweep which only purges read rows).
func (m *MemoryStore) DeleteAllNotifications(_ context.Context, userID string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for id, n := range m.notifications {
		if n.UserID == userID {
			delete(m.notifications, id)
			removed++
		}
	}
	return removed, nil
}

// DeleteReadNotificationsBefore (S-198) purges READ notifications created
// before cutoff. The read_at predicate is the guard: unread alerts are
// never touched here, and inbox messages live in a separate table that
// this sweep cannot reach (S-193: explicit user delete only).
func (m *MemoryStore) DeleteReadNotificationsBefore(_ context.Context, cutoff time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	purged := 0
	for id, n := range m.notifications {
		if n.ReadAt != nil && n.CreatedAt.Before(cutoff) {
			delete(m.notifications, id)
			purged++
		}
	}
	return purged, nil
}

// GetNotificationPreferences (S-199) returns the user's mute list.
// No stored row ⇒ empty MutedTypes: all notification types enabled.
func (m *MemoryStore) GetNotificationPreferences(_ context.Context, userID string) (*domain.NotificationPreferences, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.users[userID]; !ok {
		return nil, ErrNotFound
	}
	muted := m.notifPrefs[userID]
	out := make([]domain.NotificationType, len(muted))
	copy(out, muted)
	return &domain.NotificationPreferences{MutedTypes: out}, nil
}

// SetNotificationPreferences (S-199) upserts the user's mute list.
func (m *MemoryStore) SetNotificationPreferences(_ context.Context, userID string, muted []domain.NotificationType) (*domain.NotificationPreferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[userID]; !ok {
		return nil, ErrNotFound
	}
	stored := make([]domain.NotificationType, len(muted))
	copy(stored, muted)
	m.notifPrefs[userID] = stored
	out := make([]domain.NotificationType, len(stored))
	copy(out, stored)
	return &domain.NotificationPreferences{MutedTypes: out}, nil
}

func cloneMessage(m *domain.Message) *domain.Message {
	if m == nil {
		return nil
	}
	v := *m
	v.Payload = append([]byte(nil), m.Payload...)
	return &v
}

func expireMessageIfDue(msg *domain.Message, now time.Time) {
	if msg == nil || msg.Status != domain.MessagePending || msg.ExpiresAt.IsZero() || msg.ExpiresAt.After(now) {
		return
	}
	msg.Status = domain.MessageExpired
	msg.DeliveredAt = now
	if msg.TerminalReason == "" {
		msg.TerminalReason = "message expired before delivery"
	}
}

func trimMessageReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if len(reason) > maxMessageTerminalReason {
		return reason[:maxMessageTerminalReason]
	}
	return reason
}

func userOIDCKey(issuer, subject string) string {
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	if issuer == "" || subject == "" {
		return ""
	}
	return issuer + "\x00" + subject
}

func grantAllows(permissions string, action string) bool {
	action = strings.TrimSpace(strings.ToLower(action))
	for _, part := range strings.Split(permissions, ",") {
		permission := strings.TrimSpace(strings.ToLower(part))
		if permission == "*" || permission == "admin" || permission == action {
			return true
		}
		if action == "ping" && permission == "talk" {
			return true
		}
	}
	return false
}

func cloneGrant(g *domain.AccessGrant) *domain.AccessGrant {
	if g == nil {
		return nil
	}
	v := *g
	return &v
}

func cloneAIProvider(p *domain.AIProvider) *domain.AIProvider {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneAIModel(m *domain.AIModel) *domain.AIModel {
	if m == nil {
		return nil
	}
	v := *m
	v.Pricing = slices.Clone(m.Pricing)
	return &v
}

func cloneUserModelGrant(g *domain.UserModelGrant) *domain.UserModelGrant {
	if g == nil {
		return nil
	}
	v := *g
	return &v
}

func grantPairKey(userID, aiModelID string) string {
	return userID + "|" + aiModelID
}

func sortUserModelGrants(grants []*domain.UserModelGrant) {
	slices.SortFunc(grants, func(a, b *domain.UserModelGrant) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// validateAgentModelBinding enforces the agents_fallback_nequals_primary
// CHECK at the store layer so both backends reject an identical
// primary/fallback pair with the same error (ADR-0010 D4).
func validateAgentModelBinding(a *domain.Agent) error {
	if a.AIModelID != "" && a.AIModelID == a.FallbackAIModelID {
		return fmt.Errorf("%w: fallback AI model must differ from the primary", ErrConflict)
	}
	return nil
}

func cloneResource(r *domain.RegistryResource) *domain.RegistryResource {
	if r == nil {
		return nil
	}
	v := *r
	v.Manifest = slices.Clone(r.Manifest)
	v.EndpointConfig = slices.Clone(r.EndpointConfig)
	v.PolicyCeiling = slices.Clone(r.PolicyCeiling)
	v.ToolsSnapshot = slices.Clone(r.ToolsSnapshot)
	v.MCPDriftPending = slices.Clone(r.MCPDriftPending)
	return &v
}

func cloneAgentPermission(p *domain.AgentPermission) *domain.AgentPermission {
	if p == nil {
		return nil
	}
	v := *p
	v.Constraints = slices.Clone(p.Constraints)
	return &v
}

func cloneMeteringEvent(event *domain.MeteringEvent) *domain.MeteringEvent {
	if event == nil {
		return nil
	}
	v := *event
	// Deep-copy the rate snapshot pointers so a later mutation of the
	// caller's event cannot rewrite the stored historical snapshot.
	v.RateInputPer1M = cloneFloatPtr(event.RateInputPer1M)
	v.RateCachedInputPer1M = cloneFloatPtr(event.RateCachedInputPer1M)
	v.RateCacheWritePer1M = cloneFloatPtr(event.RateCacheWritePer1M)
	v.RateOutputPer1M = cloneFloatPtr(event.RateOutputPer1M)
	return &v
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneAuditEntry(entry *domain.AuditEntry) *domain.AuditEntry {
	if entry == nil {
		return nil
	}
	v := *entry
	v.Metadata = slices.Clone(entry.Metadata)
	return &v
}

func permissionKey(agentID string, typ domain.ResourceType, resourceID string) string {
	return agentID + ":" + string(typ) + ":" + resourceID
}

// drainPendingAuditsLocked records any pending audit entries attached to
// ctx (S-86). Must be called while holding m.mu. Memory-store mutations
// hold the lock for their whole body, so drain+append is atomic with the
// mutation, mirroring the Postgres same-transaction guarantee.
func (m *MemoryStore) drainPendingAuditsLocked(ctx context.Context, resourceID string) {
	for _, entry := range DrainPendingAudits(ctx) {
		if entry.ResourceID == "" && resourceID != "" {
			entry.ResourceID = resourceID
		}
		// A squad mutation audits the squad itself; the store knows the new
		// squad id even when the handler could not.
		if entry.ResourceType == "squad" && entry.SquadID == "" && resourceID != "" {
			entry.SquadID = resourceID
		}
		created := cloneAuditEntry(normalizeAuditEntry(entry)) // S-370
		created.ID = uuid.NewString()
		if len(created.Metadata) == 0 {
			created.Metadata = []byte(`{}`)
		}
		if created.Timestamp.IsZero() {
			created.Timestamp = time.Now().UTC()
		}
		m.auditLog[created.ID] = created
	}
}

// --- S-158: prompt templates -------------------------------------------------

func clonePromptTemplate(t *domain.PromptTemplate) *domain.PromptTemplate {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

func (m *MemoryStore) CreatePromptTemplate(_ context.Context, t *domain.PromptTemplate) (*domain.PromptTemplate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.promptTemplates {
		if strings.EqualFold(existing.Name, t.Name) {
			return nil, ErrConflict
		}
	}
	now := time.Now().UTC()
	created := clonePromptTemplate(t)
	created.ID = uuid.NewString()
	created.CreatedAt = now
	created.UpdatedAt = now
	m.promptTemplates[created.ID] = created
	return clonePromptTemplate(created), nil
}

func (m *MemoryStore) ListPromptTemplates(_ context.Context) ([]*domain.PromptTemplate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.PromptTemplate, 0, len(m.promptTemplates))
	for _, t := range m.promptTemplates {
		out = append(out, clonePromptTemplate(t))
	}
	slices.SortFunc(out, func(a, b *domain.PromptTemplate) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

func (m *MemoryStore) GetPromptTemplate(_ context.Context, id string) (*domain.PromptTemplate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.promptTemplates[id]
	if !ok {
		return nil, ErrNotFound
	}
	return clonePromptTemplate(t), nil
}

func (m *MemoryStore) UpdatePromptTemplate(_ context.Context, t *domain.PromptTemplate) (*domain.PromptTemplate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.promptTemplates[t.ID]
	if !ok {
		return nil, ErrNotFound
	}
	for _, other := range m.promptTemplates {
		if other.ID != t.ID && strings.EqualFold(other.Name, t.Name) {
			return nil, ErrConflict
		}
	}
	updated := clonePromptTemplate(t)
	updated.CreatedBy = existing.CreatedBy
	updated.CreatedAt = existing.CreatedAt
	updated.UpdatedAt = time.Now().UTC()
	m.promptTemplates[t.ID] = updated
	return clonePromptTemplate(updated), nil
}

func (m *MemoryStore) DeletePromptTemplate(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.promptTemplates[id]; !ok {
		return ErrNotFound
	}
	delete(m.promptTemplates, id)
	return nil
}

// BulkDeletePromptTemplates (S-214) removes many templates under one
// store lock — the whole batch either happens or it doesn't, mirroring
// the single-statement atomicity of the Postgres implementation.
func (m *MemoryStore) BulkDeletePromptTemplates(_ context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	deleted := 0
	for _, id := range ids {
		if _, ok := m.promptTemplates[id]; ok {
			delete(m.promptTemplates, id)
			deleted++
		}
	}
	return deleted, nil
}

// --- S-194: image uploads -------------------------------------------------

func cloneUpload(u *domain.Upload) *domain.Upload {
	if u == nil {
		return nil
	}
	out := *u
	if u.Data != nil {
		out.Data = append([]byte(nil), u.Data...)
	}
	return &out
}

func (m *MemoryStore) CreateUpload(_ context.Context, u *domain.Upload) (*domain.Upload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u == nil || u.SquadID == "" {
		return nil, ErrInvalidInput
	}
	created := cloneUpload(u)
	if created.ID == "" {
		created.ID = uuid.NewString()
	}
	if created.CreatedAt.IsZero() {
		created.CreatedAt = time.Now().UTC()
	}
	m.uploads[created.ID] = created
	return cloneUpload(created), nil
}

func (m *MemoryStore) GetUpload(_ context.Context, uploadID string) (*domain.Upload, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.uploads[uploadID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneUpload(u), nil
}

// --- TG-11 slice D: drift reports (mirrors the Postgres drift_reports table) ---

func (m *MemoryStore) CreateDriftReport(_ context.Context, r *domain.DriftReport) (*domain.DriftReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	created := *r
	if created.ID == "" {
		created.ID = uuid.NewString()
	}
	if created.DriftedHosts == nil {
		created.DriftedHosts = []string{}
	}
	created.CheckedAt = time.Now().UTC()
	m.driftReports = append(m.driftReports, &created)
	out := created
	return &out, nil
}

func (m *MemoryStore) ListLatestDriftReports(_ context.Context) ([]*domain.DriftReport, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	type key struct{ resource, group string }
	latest := map[key]*domain.DriftReport{}
	for _, r := range m.driftReports {
		k := key{r.ResourceID, r.HostGroup}
		if cur, ok := latest[k]; !ok || cur.CheckedAt.Before(r.CheckedAt) {
			latest[k] = r
		}
	}
	out := make([]*domain.DriftReport, 0, len(latest))
	for _, r := range latest {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *domain.DriftReport) int {
		if c := strings.Compare(a.ResourceID, b.ResourceID); c != 0 {
			return c
		}
		return strings.Compare(a.HostGroup, b.HostGroup)
	})
	return out, nil
}

func (m *MemoryStore) ListRecentDriftReports(_ context.Context, limit int) ([]*domain.DriftReport, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	}
	out := make([]*domain.DriftReport, len(m.driftReports))
	copy(out, m.driftReports)
	slices.SortFunc(out, func(a, b *domain.DriftReport) int {
		return b.CheckedAt.Compare(a.CheckedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) CountDriftReports(_ context.Context, resourceID string, since time.Time, driftedOnly bool) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, r := range m.driftReports {
		if r.ResourceID != resourceID {
			continue
		}
		if r.CheckedAt.Before(since) {
			continue
		}
		if driftedOnly && r.InSync {
			continue
		}
		n++
	}
	return n, nil
}

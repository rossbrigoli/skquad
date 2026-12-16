package httpapi

// S-402: the Audit page's server-side query.
//
// GET /audit and GET /squads/{id}/audit keep their plain array response.
// With paged=1 they take structured filters and a cursor and answer with
// an envelope:
//
//	{"entries": [auditEntryView...], "next_cursor": "..."}
//
// Each entry carries the names the page shows (actor, subject agent,
// squad, resource), whether a referenced entity was deleted, and the
// gate decision (allow, deny, pending, or "" for a plain change).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	auditPageDefault = 100
	auditPageMax     = 200
	// auditDecisionScanCap bounds the rows one decision-filtered request
	// reads; a sparse decision returns a cursor to continue from instead
	// of scanning the whole log.
	auditDecisionScanCap = 5000
	auditTextMax         = 200
	auditMatchIDsMax     = 200
)

// auditPaged reports whether the caller asked for the S-402 envelope.
func auditPaged(r *http.Request) bool {
	v := r.URL.Query().Get("paged")
	return v == "1" || v == "true"
}

// auditEntryView is one entry of the paged response.
type auditEntryView struct {
	*domain.AuditEntry
	// ActorRole is a user actor's platform role.
	ActorRole    string `json:"actor_role,omitempty"`
	ActorDeleted bool   `json:"actor_deleted,omitempty"`
	// AgentID / AgentName: the agent the event is by or on behalf of
	// (the actor, metadata agent_id / agent, or the agent a metering row
	// is recorded against).
	AgentID      string `json:"agent_id,omitempty"`
	AgentName    string `json:"agent_name,omitempty"`
	AgentDeleted bool   `json:"agent_deleted,omitempty"`
	// SquadName is the entry's squad, or the subject agent's squad.
	SquadName       string `json:"squad_name,omitempty"`
	ResourceName    string `json:"resource_name,omitempty"`
	ResourceDeleted bool   `json:"resource_deleted,omitempty"`
	Decision        string `json:"decision,omitempty"`
}

type auditPage struct {
	Entries    []auditEntryView `json:"entries"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

var errAuditBadRequest = errors.New("bad audit query")

func encodeAuditCursor(e *domain.AuditEntry) string {
	raw := e.Timestamp.UTC().Format(time.RFC3339Nano) + "|" + e.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeAuditCursor(s string) (*storage.AuditCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, errAuditBadRequest
	}
	ts, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return nil, errAuditBadRequest
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil || uuid.Validate(id) != nil {
		return nil, errAuditBadRequest
	}
	return &storage.AuditCursor{Timestamp: at, ID: id}, nil
}

// auditQuietActions are the actions quiet=1 leaves out (S-474): they are
// recorded on every model call, tool call or message, and say nothing a
// person following a squad's activity needs. The full audit trail keeps
// them.
var auditQuietActions = []string{
	"llm.metering.ingest",
	"resource.usage.ingest",
	"message.ack",
	"message.send",
	"message.create",
	"wait.create",
	"wait.delete",
}

// parseAuditQuery reads the paged filters. The squad comes from the
// caller (squad route) or squad_id (admin route).
func parseAuditQuery(r *http.Request, squadID string) (storage.AuditQuery, string, int, error) {
	v := r.URL.Query()
	q := storage.AuditQuery{SquadID: squadID}
	if err := parseAuditIDs(v, &q); err != nil {
		return q, "", 0, err
	}
	if err := parseAuditTimes(v, &q); err != nil {
		return q, "", 0, err
	}
	q.Text = strings.TrimSpace(v.Get("q"))
	if len(q.Text) > auditTextMax {
		q.Text = q.Text[:auditTextMax]
	}
	if c := strings.TrimSpace(v.Get("cursor")); c != "" {
		cur, err := decodeAuditCursor(c)
		if err != nil {
			return q, "", 0, err
		}
		q.Before = cur
	}
	// S-474: quiet=1 leaves out routine bookkeeping (metering, usage,
	// message delivery, waits) for the activity feeds.
	if strings.TrimSpace(v.Get("quiet")) == "1" {
		q.ExcludeActions = auditQuietActions
	}
	decision := strings.TrimSpace(v.Get("decision"))
	switch decision {
	case "", "allow", "deny", "pending":
	default:
		return q, "", 0, errAuditBadRequest
	}
	return q, decision, boundedIntQuery(r, "limit", auditPageDefault, auditPageMax), nil
}

// parseAuditIDs reads the agent, resource and task filters: each is
// optional, must be a UUID, and is kept lower case.
func parseAuditIDs(v url.Values, q *storage.AuditQuery) error {
	for _, f := range []struct {
		key string
		dst *string
	}{{"agent_id", &q.AgentID}, {"resource_id", &q.ResourceID}, {"task_id", &q.TaskID}} {
		id := strings.TrimSpace(v.Get(f.key))
		if id == "" {
			continue
		}
		if uuid.Validate(id) != nil {
			return errAuditBadRequest
		}
		*f.dst = strings.ToLower(id)
	}
	return nil
}

// parseAuditTimes reads the optional since and until bounds (RFC 3339).
func parseAuditTimes(v url.Values, q *storage.AuditQuery) error {
	for _, f := range []struct {
		key string
		dst *time.Time
	}{{"since", &q.Since}, {"until", &q.Until}} {
		raw := strings.TrimSpace(v.Get(f.key))
		if raw == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return errAuditBadRequest
		}
		*f.dst = at
	}
	return nil
}

// writeAuditPage serves one paged audit request for the given squad scope
// ("" = all squads, platform admins only).
func (s *Server) writeAuditPage(w http.ResponseWriter, r *http.Request, squadID string) {
	q, decision, limit, err := parseAuditQuery(r, squadID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request",
			"invalid audit query: ids must be UUIDs, times RFC 3339, decision allow, deny or pending")
		return
	}
	if q.Text != "" {
		q.MatchIDs = s.auditNameMatches(r.Context(), q.Text)
	}
	entries, next, err := s.collectAuditPage(r.Context(), q, decision, limit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, auditPage{Entries: s.auditViews(r.Context(), entries), NextCursor: next})
}

// collectAuditPage reads up to limit matching entries. Without a decision
// filter that is one query; with one, it scans forward in batches until it
// has enough, the log ends, or auditDecisionScanCap rows were read.
func (s *Server) collectAuditPage(ctx context.Context, q storage.AuditQuery, decision string, limit int) ([]*domain.AuditEntry, string, error) {
	if decision == "" {
		return s.plainAuditPage(ctx, q, limit)
	}
	return s.scanAuditByDecision(ctx, q, decision, limit)
}

// plainAuditPage reads one page plus one row to learn whether more follow.
func (s *Server) plainAuditPage(ctx context.Context, q storage.AuditQuery, limit int) ([]*domain.AuditEntry, string, error) {
	q.Limit = limit + 1
	rows, err := s.store.QueryAudit(ctx, q)
	if err != nil {
		return nil, "", err
	}
	if len(rows) > limit {
		return rows[:limit], encodeAuditCursor(rows[limit-1]), nil
	}
	return rows, "", nil
}

// scanAuditByDecision keeps the rows whose derived decision matches.
func (s *Server) scanAuditByDecision(ctx context.Context, q storage.AuditQuery, decision string, limit int) ([]*domain.AuditEntry, string, error) {
	out := make([]*domain.AuditEntry, 0, limit)
	q.Limit = storage.AuditQueryMaxLimit
	scanned := 0
	for {
		rows, err := s.store.QueryAudit(ctx, q)
		if err != nil {
			return nil, "", err
		}
		var filledBy *domain.AuditEntry
		var read int
		out, filledBy, read = appendByDecision(out, rows, decision, limit)
		scanned += read
		if filledBy != nil {
			return out, encodeAuditCursor(filledBy), nil
		}
		if len(rows) < q.Limit {
			return out, "", nil
		}
		last := rows[len(rows)-1]
		if scanned >= auditDecisionScanCap {
			return out, encodeAuditCursor(last), nil
		}
		q.Before = &storage.AuditCursor{Timestamp: last.Timestamp, ID: last.ID}
	}
}

// appendByDecision appends the rows with the decision until out holds
// limit. It returns the row that filled the page (nil when it is not full)
// and how many rows it read.
func appendByDecision(out, rows []*domain.AuditEntry, decision string, limit int) ([]*domain.AuditEntry, *domain.AuditEntry, int) {
	for i, row := range rows {
		if auditDecision(row) != decision {
			continue
		}
		out = append(out, row)
		if len(out) == limit {
			return out, row, i + 1
		}
	}
	return out, nil, len(rows)
}

// Stable decision codes (mirrors web/src/lib/audit.ts STABLE_DECISION_CODES).
var auditPendingCodes = map[string]bool{"confirmation_pending": true, "pending_confirmation": true}
var auditDenyCodes = map[string]bool{
	"denied_replayed": true, "args_hash_mismatch": true, "approval_expired": true,
	"standing_grant_not_live": true, "denied_by_owner": true, "confirmation_expired": true,
	"session_invalid": true, "ceiling_exceeded": true, "browser_busy": true,
	"confirmation_unavailable": true, "not_granted": true,
}

// auditDecision derives the gate decision of one entry: "allow", "deny",
// "pending", or "" for a plain change with no gate. The precedence matches
// deriveDecision in web/src/lib/audit.ts, except that plain changes have
// no decision instead of "allow".
func auditDecision(e *domain.AuditEntry) string {
	meta := map[string]any{}
	_ = json.Unmarshal(e.Metadata, &meta)
	str := func(k string) string { v, _ := meta[k].(string); return strings.TrimSpace(v) }
	switch str("gate") {
	case "":
	case "auto", "once", "standing":
		return "allow"
	case "pending":
		return "pending"
	default:
		return "deny"
	}
	switch {
	case strings.HasPrefix(e.Action, "confirmation.approve"), e.Action == "confirmation.standing_match":
		return "allow"
	case e.Action == "confirmation.deny":
		return "deny"
	case e.Action == "credentials.access":
		if str("outcome") == "served" {
			return "allow"
		}
		return "deny"
	}
	code, _, _ := strings.Cut(str("reason"), ":")
	code = strings.TrimSpace(code)
	if auditPendingCodes[code] {
		return "pending"
	}
	if auditDenyCodes[code] {
		return "deny"
	}
	if e.Action == "access.denied" || strings.HasSuffix(e.Action, "_denied") || strings.HasSuffix(e.Action, ".denied") || strings.Contains(e.Action, ".deny") {
		return "deny"
	}
	return ""
}

// registryAuditTypes are the audit resource types that name a registry
// resource of that type.
var registryAuditTypes = []domain.ResourceType{
	domain.ResSkill, domain.ResTool, domain.ResAPI, domain.ResWeb, domain.ResRest, domain.ResMCP,
	domain.ResGit, domain.ResSSH, domain.ResKnowledgeBase, domain.ResProjectWorkspace,
}

// auditNameMatcher collects the ids of named things whose name contains
// the needle, up to auditMatchIDsMax.
type auditNameMatcher struct {
	needle string
	ids    []string
}

func (m *auditNameMatcher) add(id string, names ...string) {
	if len(m.ids) >= auditMatchIDsMax {
		return
	}
	for _, n := range names {
		if n != "" && strings.Contains(strings.ToLower(n), m.needle) {
			m.ids = append(m.ids, id)
			return
		}
	}
}

// auditNameMatches resolves free text to the ids of agents, users, squads
// and registry resources whose name contains it, so a search for "Ross"
// or "ticketboard" finds the rows that only store ids. A source that fails
// to list is skipped.
func (s *Server) auditNameMatches(ctx context.Context, text string) []string {
	m := &auditNameMatcher{needle: strings.ToLower(text), ids: []string{}}
	s.matchAgentNames(ctx, m)
	s.matchUserNames(ctx, m)
	s.matchSquadNames(ctx, m)
	s.matchResourceNames(ctx, m)
	return m.ids
}

func (s *Server) matchAgentNames(ctx context.Context, m *auditNameMatcher) {
	agents, err := s.store.ListAllAgents(ctx)
	if err != nil {
		return
	}
	for _, a := range agents {
		m.add(a.ID, a.Name)
	}
}

func (s *Server) matchUserNames(ctx context.Context, m *auditNameMatcher) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return
	}
	for _, u := range users {
		m.add(u.ID, u.Name, u.Email)
	}
}

func (s *Server) matchSquadNames(ctx context.Context, m *auditNameMatcher) {
	squads, err := s.store.ListSquads(ctx, "")
	if err != nil {
		return
	}
	for _, sq := range squads {
		m.add(sq.ID, sq.Name)
	}
}

func (s *Server) matchResourceNames(ctx context.Context, m *auditNameMatcher) {
	for _, typ := range registryAuditTypes {
		resources, err := s.store.ListResources(ctx, typ)
		if err != nil {
			continue
		}
		for _, res := range resources {
			m.add(res.ID, res.Name)
		}
	}
}

// auditNames caches the lookups for one response.
type auditNames struct {
	s      *Server
	ctx    context.Context
	agents map[string]*domain.Agent
	users  map[string]*domain.User
	squads map[string]*domain.Squad
	names  map[string]auditResourceName // resource_type:id
}

func (n *auditNames) agent(id string) *domain.Agent {
	if a, ok := n.agents[id]; ok {
		return a
	}
	a, err := n.s.store.GetAgent(n.ctx, id)
	if err != nil {
		a = nil
	}
	n.agents[id] = a
	return a
}

func (n *auditNames) user(id string) *domain.User {
	if u, ok := n.users[id]; ok {
		return u
	}
	u, err := n.s.store.GetUser(n.ctx, id)
	if err != nil {
		u = nil
	}
	n.users[id] = u
	return u
}

func (n *auditNames) squad(id string) *domain.Squad {
	if sq, ok := n.squads[id]; ok {
		return sq
	}
	sq, err := n.s.store.GetSquad(n.ctx, id)
	if err != nil {
		sq = nil
	}
	n.squads[id] = sq
	return sq
}

type auditResourceName struct {
	name    string
	deleted bool
}

// auditNameResolver looks one resource up by id: its name, and whether it
// still exists.
type auditNameResolver func(n *auditNames, id string) (string, bool)

func resolveAuditAgent(n *auditNames, id string) (string, bool) {
	if a := n.agent(id); a != nil {
		return a.Name, true
	}
	return "", false
}

func resolveAuditSquad(n *auditNames, id string) (string, bool) {
	if sq := n.squad(id); sq != nil {
		return sq.Name, true
	}
	return "", false
}

func resolveAuditUser(n *auditNames, id string) (string, bool) {
	if u := n.user(id); u != nil {
		return userFullName(u), true
	}
	return "", false
}

func resolveAuditTask(n *auditNames, id string) (string, bool) {
	if t, err := n.s.store.GetTask(n.ctx, id); err == nil && t != nil {
		return t.Title, true
	}
	return "", false
}

func resolveAuditAIModel(n *auditNames, id string) (string, bool) {
	if m, err := n.s.store.GetAIModel(n.ctx, id); err == nil && m != nil {
		return firstNonEmpty(m.DisplayName, m.ModelName), true
	}
	return "", false
}

func resolveAuditAIProvider(n *auditNames, id string) (string, bool) {
	if p, err := n.s.store.GetAIProvider(n.ctx, id); err == nil && p != nil {
		return p.Name, true
	}
	return "", false
}

func resolveAuditScheduledJob(n *auditNames, id string) (string, bool) {
	if j, err := n.s.store.GetScheduledJob(n.ctx, id); err == nil && j != nil {
		return j.Title, true
	}
	return "", false
}

func resolveAuditToolResource(n *auditNames, id string) (string, bool) {
	if res, err := n.s.store.GetResourceByID(n.ctx, id); err == nil && res != nil {
		return res.Name, true
	}
	return "", false
}

// resolveAuditRegistry looks a registry resource of one type up.
func resolveAuditRegistry(typ string) auditNameResolver {
	return func(n *auditNames, id string) (string, bool) {
		if res, err := n.s.store.GetResource(n.ctx, domain.ResourceType(typ), id); err == nil && res != nil {
			return res.Name, true
		}
		return "", false
	}
}

var auditNameResolvers = map[string]auditNameResolver{
	"agent":                      resolveAuditAgent,
	"agent_identity":             resolveAuditAgent,
	"squad":                      resolveAuditSquad,
	"user":                       resolveAuditUser,
	"task":                       resolveAuditTask,
	"ai_model":                   resolveAuditAIModel,
	string(domain.ResAIProvider): resolveAuditAIProvider,
	"scheduled_job":              resolveAuditScheduledJob,
	"tool_resource":              resolveAuditToolResource,
	"resource":                   resolveAuditToolResource,
}

// resource resolves the entry's resource to a name. Types with no name
// (messages, uploads, ...) resolve to the zero value; deleted is set only
// when a nameable resource no longer exists.
func (n *auditNames) resource(typ, id string) auditResourceName {
	if id == "" {
		return auditResourceName{}
	}
	key := typ + ":" + id
	if cached, ok := n.names[key]; ok {
		return cached
	}
	resolve, ok := auditNameResolvers[typ]
	if !ok {
		if !isRegistryAuditType(typ) {
			return auditResourceName{}
		}
		resolve = resolveAuditRegistry(typ)
	}
	name, found := resolve(n, id)
	out := auditResourceName{name: name, deleted: !found}
	n.names[key] = out
	return out
}

func isRegistryAuditType(typ string) bool {
	for _, t := range registryAuditTypes {
		if string(t) == typ {
			return true
		}
	}
	return false
}

// userFullName is the user's profile name, else the email local part.
func userFullName(u *domain.User) string {
	if name := strings.TrimSpace(u.Name); name != "" {
		return name
	}
	local, _, _ := strings.Cut(u.Email, "@")
	return local
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// auditSubjectAgent is the agent an entry is by or on behalf of.
func auditSubjectAgent(e *domain.AuditEntry) string {
	if e.ActorType == "agent" {
		return e.ActorID
	}
	meta := map[string]any{}
	_ = json.Unmarshal(e.Metadata, &meta)
	for _, k := range []string{"agent_id", "agent"} {
		if v, _ := meta[k].(string); uuid.Validate(v) == nil {
			return v
		}
	}
	if e.ActorType == "system" && e.ResourceType == "agent" {
		return e.ResourceID
	}
	return ""
}

// newAuditNames starts an empty lookup cache for one response.
func newAuditNames(ctx context.Context, s *Server) *auditNames {
	return &auditNames{
		s: s, ctx: ctx,
		agents: map[string]*domain.Agent{}, users: map[string]*domain.User{},
		squads: map[string]*domain.Squad{}, names: map[string]auditResourceName{},
	}
}

// auditViews decorates entries with names, deleted flags and decisions.
func (s *Server) auditViews(ctx context.Context, entries []*domain.AuditEntry) []auditEntryView {
	n := newAuditNames(ctx, s)
	out := make([]auditEntryView, 0, len(entries))
	for _, e := range entries {
		v := auditEntryView{AuditEntry: e, Decision: auditDecision(e)}
		n.decorateActor(e, &v)
		squadID := n.decorateSubjectAgent(e, &v)
		if squadID != "" {
			if sq := n.squad(squadID); sq != nil {
				v.SquadName = sq.Name
			}
		}
		res := n.resource(e.ResourceType, e.ResourceID)
		v.ResourceName, v.ResourceDeleted = res.name, res.deleted
		out = append(out, v)
	}
	return out
}

// decorateActor sets the actor's display name and role, or marks the
// actor deleted.
func (n *auditNames) decorateActor(e *domain.AuditEntry, v *auditEntryView) {
	switch e.ActorType {
	case "agent":
		if a := n.agent(e.ActorID); a != nil {
			e.ActorDisplay = actorDisplayName("agent", a.Name, "")
			return
		}
	case "user":
		if u := n.user(e.ActorID); u != nil {
			e.ActorDisplay = actorDisplayName("user", u.Name, u.Email)
			v.ActorRole = string(u.Role)
			return
		}
	default:
		return
	}
	e.ActorDisplay, v.ActorDeleted = "", true
}

// decorateSubjectAgent names the agent the entry is by or on behalf of and
// returns the squad to name: the entry's own, else that agent's.
func (n *auditNames) decorateSubjectAgent(e *domain.AuditEntry, v *auditEntryView) string {
	id := auditSubjectAgent(e)
	if id == "" {
		return e.SquadID
	}
	v.AgentID = id
	a := n.agent(id)
	if a == nil {
		v.AgentDeleted = true
		return e.SquadID
	}
	v.AgentName = a.Name
	if e.SquadID == "" {
		return a.SquadID
	}
	return e.SquadID
}

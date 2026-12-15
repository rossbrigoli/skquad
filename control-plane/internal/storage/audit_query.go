package storage

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// AuditQuery (S-402) is the structured audit-log query behind the Audit
// page. Every field is optional; set fields are ANDed. Rows come newest
// first, ordered by (timestamp DESC, id DESC) so a cursor is stable.
//
// Matching rules (the memory and Postgres stores implement the same ones):
//   - SquadID: the row's squad.
//   - AgentID: rows by the agent, about the agent (resource_type agent), or
//     recorded on its behalf (metadata agent_id or agent).
//   - ResourceID: the row's resource.
//   - TaskID: the task row itself, or metadata task_id.
//   - Since / Until: Since <= timestamp < Until.
//   - Text: case-insensitive substring of the action, the resource type or
//     the metadata JSON, OR any of MatchIDs as the actor, the resource or
//     metadata agent_id (the caller resolves names to MatchIDs).
//   - Before: rows strictly older than the cursor position.
//   - Actions: the row's action is one of them (S-431).
//   - ExcludeActions: the row's action is none of them (S-474: activity
//     feeds leave out routine bookkeeping such as metering).
//   - SquadIDs: when non-nil, the row's squad is one of them; an empty
//     non-nil list matches nothing (a member with no squads) (S-431).
//
// IDs in AgentID, ResourceID, TaskID, SquadID and Before.ID must be UUIDs;
// the HTTP layer validates them.
type AuditQuery struct {
	SquadID    string
	AgentID    string
	ResourceID string
	TaskID     string
	Since      time.Time
	Until      time.Time
	Text       string
	MatchIDs   []string
	Before     *AuditCursor
	Actions    []string
	// ExcludeActions drops rows with these actions (S-474).
	ExcludeActions []string
	SquadIDs       []string
	Limit          int
}

// AuditCursor is a position in the (timestamp DESC, id DESC) order.
type AuditCursor struct {
	Timestamp time.Time
	ID        string
}

// AuditQueryMaxLimit caps one QueryAudit page.
const AuditQueryMaxLimit = 500

func (q AuditQuery) limit() int {
	if q.Limit <= 0 {
		return 100
	}
	if q.Limit > AuditQueryMaxLimit {
		return AuditQueryMaxLimit
	}
	return q.Limit
}

// auditMetaString reads one string field from audit metadata.
func auditMetaString(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// matchesAuditQuery is the in-memory form of the Postgres WHERE clause.
func matchesAuditQuery(e *domain.AuditEntry, q AuditQuery) bool {
	return matchesAuditIDs(e, q) &&
		inAuditWindow(e, q) &&
		matchesAuditText(e, q) &&
		beforeAuditCursor(e, q.Before)
}

// matchesAuditIDs applies the squad, resource, agent and task filters.
func matchesAuditIDs(e *domain.AuditEntry, q AuditQuery) bool {
	if q.SquadID != "" && e.SquadID != q.SquadID {
		return false
	}
	if q.SquadIDs != nil && !slices.Contains(q.SquadIDs, e.SquadID) {
		return false
	}
	if !auditActionAllowed(e.Action, q) {
		return false
	}
	if q.ResourceID != "" && e.ResourceID != q.ResourceID {
		return false
	}
	if q.AgentID != "" && !auditInvolvesAgent(e, q.AgentID) {
		return false
	}
	return q.TaskID == "" || auditInvolvesTask(e, q.TaskID)
}

// auditInvolvesAgent: the row is by the agent, about it, or recorded on
// its behalf.
func auditInvolvesAgent(e *domain.AuditEntry, agentID string) bool {
	return e.ActorID == agentID ||
		(e.ResourceType == "agent" && e.ResourceID == agentID) ||
		auditMetaString(e.Metadata, "agent_id") == agentID ||
		auditMetaString(e.Metadata, "agent") == agentID
}

// auditInvolvesTask: the task row itself, or metadata task_id.
func auditInvolvesTask(e *domain.AuditEntry, taskID string) bool {
	return (e.ResourceType == "task" && e.ResourceID == taskID) ||
		auditMetaString(e.Metadata, "task_id") == taskID
}

// inAuditWindow: Since <= timestamp < Until (a zero bound is open).
func inAuditWindow(e *domain.AuditEntry, q AuditQuery) bool {
	if !q.Since.IsZero() && e.Timestamp.Before(q.Since) {
		return false
	}
	return q.Until.IsZero() || e.Timestamp.Before(q.Until)
}

// matchesAuditText: a case-insensitive substring of the action, resource
// type or metadata, or one of MatchIDs as actor, resource or metadata
// agent_id.
func matchesAuditText(e *domain.AuditEntry, q AuditQuery) bool {
	text := strings.ToLower(strings.TrimSpace(q.Text))
	if text == "" {
		return true
	}
	if strings.Contains(strings.ToLower(e.Action), text) ||
		strings.Contains(strings.ToLower(e.ResourceType), text) ||
		strings.Contains(strings.ToLower(string(e.Metadata)), text) {
		return true
	}
	return auditMatchesIDs(e, q.MatchIDs)
}

func auditMatchesIDs(e *domain.AuditEntry, ids []string) bool {
	if slices.Contains(ids, e.ActorID) {
		return true
	}
	if e.ResourceID != "" && slices.Contains(ids, e.ResourceID) {
		return true
	}
	metaAgent := auditMetaString(e.Metadata, "agent_id")
	return metaAgent != "" && slices.Contains(ids, metaAgent)
}

// beforeAuditCursor: strictly older than the cursor in (timestamp DESC,
// id DESC) order.
func beforeAuditCursor(e *domain.AuditEntry, c *AuditCursor) bool {
	if c == nil {
		return true
	}
	if e.Timestamp.After(c.Timestamp) {
		return false
	}
	return !e.Timestamp.Equal(c.Timestamp) || e.ID < c.ID
}

// QueryAudit implements AuditStore for the memory store.
func (m *MemoryStore) QueryAudit(_ context.Context, q AuditQuery) ([]*domain.AuditEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []*domain.AuditEntry{}
	for _, entry := range m.auditLog {
		if matchesAuditQuery(entry, q) {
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
		return -strings.Compare(a.ID, b.ID)
	})
	if limit := q.limit(); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// escapeLike escapes LIKE wildcards so user text matches literally.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// anyTextArrayCast closes an ANY(...) comparison against a text[] argument
// (S-431: the same cast appears on several WHERE fragments).
const anyTextArrayCast = "::text[])"

// auditActionAllowed applies Actions and ExcludeActions to one action.
func auditActionAllowed(action string, q AuditQuery) bool {
	if len(q.Actions) > 0 && !slices.Contains(q.Actions, action) {
		return false
	}
	return !slices.Contains(q.ExcludeActions, action)
}

// auditActionClauses returns the Actions and ExcludeActions WHERE
// fragments for q (S-474 split from QueryAudit).
func auditActionClauses(q AuditQuery, arg func(any) string) []string {
	var out []string
	if len(q.Actions) > 0 {
		out = append(out, "action = ANY("+arg(q.Actions)+anyTextArrayCast)
	}
	if len(q.ExcludeActions) > 0 {
		out = append(out, "NOT (action = ANY("+arg(q.ExcludeActions)+anyTextArrayCast+")")
	}
	return out
}

// auditTextClause returns the free-text WHERE fragment for q, or "" when
// Text is blank. arg appends the query's arguments (S-431 split from
// QueryAudit to keep its complexity bounded).
func auditTextClause(q AuditQuery, arg func(any) string) string {
	text := strings.TrimSpace(q.Text)
	if text == "" {
		return ""
	}
	like := arg("%" + escapeLike(text) + "%")
	clause := "(action ILIKE " + like + " OR resource_type ILIKE " + like + " OR metadata::text ILIKE " + like
	if len(q.MatchIDs) > 0 {
		ids := arg(q.MatchIDs)
		clause += " OR actor_id::text = ANY(" + ids + anyTextArrayCast + " OR resource_id::text = ANY(" + ids + anyTextArrayCast +
			" OR metadata->>'agent_id' = ANY(" + ids + anyTextArrayCast
	}
	return clause + ")"
}

// auditTimeClauses returns the time-range WHERE fragments for q
// (S-431 split from QueryAudit to keep its complexity bounded).
func auditTimeClauses(q AuditQuery, arg func(any) string) []string {
	var out []string
	if !q.Since.IsZero() {
		out = append(out, "timestamp >= "+arg(q.Since.UTC()))
	}
	if !q.Until.IsZero() {
		out = append(out, "timestamp < "+arg(q.Until.UTC()))
	}
	if q.Before != nil {
		out = append(out, "(timestamp, id) < ("+arg(q.Before.Timestamp.UTC())+", "+arg(q.Before.ID)+"::uuid)")
	}
	return out
}

// QueryAudit implements AuditStore for Postgres.
func (p *PostgresStore) QueryAudit(ctx context.Context, q AuditQuery) ([]*domain.AuditEntry, error) {
	var (
		where []string
		args  []any
	)
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if q.SquadID != "" {
		where = append(where, "squad_id = "+arg(q.SquadID)+"::uuid")
	}
	if q.SquadIDs != nil {
		if len(q.SquadIDs) == 0 {
			return []*domain.AuditEntry{}, nil
		}
		where = append(where, "squad_id::text = ANY("+arg(q.SquadIDs)+anyTextArrayCast)
	}
	where = append(where, auditActionClauses(q, arg)...)
	if q.AgentID != "" {
		a := arg(q.AgentID)
		where = append(where, "(actor_id = "+a+"::uuid OR (resource_type = 'agent' AND resource_id = "+a+"::uuid)"+
			" OR metadata->>'agent_id' = "+a+"::text OR metadata->>'agent' = "+a+"::text)")
	}
	if q.ResourceID != "" {
		where = append(where, "resource_id = "+arg(q.ResourceID)+"::uuid")
	}
	if q.TaskID != "" {
		t := arg(q.TaskID)
		where = append(where, "((resource_type = 'task' AND resource_id = "+t+"::uuid) OR metadata->>'task_id' = "+t+"::text)")
	}
	where = append(where, auditTimeClauses(q, arg)...)
	if clause := auditTextClause(q, arg); clause != "" {
		where = append(where, clause)
	}
	sql := `SELECT id::text, actor_type, actor_id::text, action, resource_type,
		       coalesce(resource_id::text, ''), coalesce(squad_id::text, ''),
		       metadata, timestamp
		FROM audit_log`
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	sql += " ORDER BY timestamp DESC, id DESC LIMIT " + arg(q.limit())

	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	entries := make([]*domain.AuditEntry, 0)
	for rows.Next() {
		entry, err := scanAuditEntry(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, mapPgErr(rows.Err())
}

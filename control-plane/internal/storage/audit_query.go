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
	Limit      int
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
	if q.SquadID != "" && e.SquadID != q.SquadID {
		return false
	}
	if q.AgentID != "" {
		by := e.ActorID == q.AgentID
		about := e.ResourceType == "agent" && e.ResourceID == q.AgentID
		onBehalf := auditMetaString(e.Metadata, "agent_id") == q.AgentID || auditMetaString(e.Metadata, "agent") == q.AgentID
		if !by && !about && !onBehalf {
			return false
		}
	}
	if q.ResourceID != "" && e.ResourceID != q.ResourceID {
		return false
	}
	if q.TaskID != "" {
		if !(e.ResourceType == "task" && e.ResourceID == q.TaskID) && auditMetaString(e.Metadata, "task_id") != q.TaskID {
			return false
		}
	}
	if !q.Since.IsZero() && e.Timestamp.Before(q.Since) {
		return false
	}
	if !q.Until.IsZero() && !e.Timestamp.Before(q.Until) {
		return false
	}
	if text := strings.ToLower(strings.TrimSpace(q.Text)); text != "" {
		hit := strings.Contains(strings.ToLower(e.Action), text) ||
			strings.Contains(strings.ToLower(e.ResourceType), text) ||
			strings.Contains(strings.ToLower(string(e.Metadata)), text)
		if !hit {
			metaAgent := auditMetaString(e.Metadata, "agent_id")
			hit = slices.Contains(q.MatchIDs, e.ActorID) ||
				(e.ResourceID != "" && slices.Contains(q.MatchIDs, e.ResourceID)) ||
				(metaAgent != "" && slices.Contains(q.MatchIDs, metaAgent))
		}
		if !hit {
			return false
		}
	}
	if q.Before != nil {
		if e.Timestamp.After(q.Before.Timestamp) {
			return false
		}
		if e.Timestamp.Equal(q.Before.Timestamp) && e.ID >= q.Before.ID {
			return false
		}
	}
	return true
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
	if !q.Since.IsZero() {
		where = append(where, "timestamp >= "+arg(q.Since.UTC()))
	}
	if !q.Until.IsZero() {
		where = append(where, "timestamp < "+arg(q.Until.UTC()))
	}
	if text := strings.TrimSpace(q.Text); text != "" {
		like := arg("%" + escapeLike(text) + "%")
		clause := "(action ILIKE " + like + " OR resource_type ILIKE " + like + " OR metadata::text ILIKE " + like
		if len(q.MatchIDs) > 0 {
			ids := arg(q.MatchIDs)
			clause += " OR actor_id::text = ANY(" + ids + "::text[]) OR resource_id::text = ANY(" + ids + "::text[])" +
				" OR metadata->>'agent_id' = ANY(" + ids + "::text[])"
		}
		where = append(where, clause+")")
	}
	if q.Before != nil {
		where = append(where, "(timestamp, id) < ("+arg(q.Before.Timestamp.UTC())+", "+arg(q.Before.ID)+"::uuid)")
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

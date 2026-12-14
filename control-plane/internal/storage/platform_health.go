package storage

import (
	"context"
	"time"
)

// PlatformHealthStore (S-431, ADR-0026) backs the dashboard's platform
// health: when users were last seen, and how big the database is.
type PlatformHealthStore interface {
	// TouchUserSeen stamps the user's last_seen_at with now, unless it is
	// already within minGap of now: at most one write per user per minGap,
	// across every API server replica.
	TouchUserSeen(ctx context.Context, userID string, now time.Time, minGap time.Duration) error
	// CountUsersSeen returns all users and those seen at or after since.
	CountUsersSeen(ctx context.Context, since time.Time) (total, active int, err error)
	// PlatformStorage measures the database and agent memory.
	PlatformStorage(ctx context.Context) (PlatformStorageStats, error)
}

// PlatformStorageStats is the dashboard's Storage card. Measured is false
// for a store with nothing to measure (the memory store).
type PlatformStorageStats struct {
	Measured      bool
	DatabaseBytes int64
	MemoryBytes   int64
	// Memories is the planner's row estimate for agent_memory, kept fresh
	// by autovacuum; an exact count only for a never-analysed table.
	Memories int64
}

// TouchUserSeen implements PlatformHealthStore for the memory store.
func (m *MemoryStore) TouchUserSeen(_ context.Context, userID string, now time.Time, minGap time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[userID]; !ok {
		return nil
	}
	if last, ok := m.lastSeen[userID]; ok && now.Sub(last) < minGap {
		return nil
	}
	m.lastSeen[userID] = now
	return nil
}

// CountUsersSeen implements PlatformHealthStore for the memory store.
func (m *MemoryStore) CountUsersSeen(_ context.Context, since time.Time) (int, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	active := 0
	for id := range m.users {
		if last, ok := m.lastSeen[id]; ok && !last.Before(since) {
			active++
		}
	}
	return len(m.users), active, nil
}

// PlatformStorage implements PlatformHealthStore for the memory store:
// there is no database to measure.
func (m *MemoryStore) PlatformStorage(context.Context) (PlatformStorageStats, error) {
	return PlatformStorageStats{}, nil
}

// TouchUserSeen implements PlatformHealthStore for Postgres. The WHERE
// guard keeps it to one write per user per minGap whichever replica
// serves the request.
func (p *PostgresStore) TouchUserSeen(ctx context.Context, userID string, now time.Time, minGap time.Duration) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE users SET last_seen_at = $2
		WHERE id = $1::uuid AND (last_seen_at IS NULL OR last_seen_at <= $3)`,
		userID, now.UTC(), now.Add(-minGap).UTC())
	return mapPgErr(err)
}

// CountUsersSeen implements PlatformHealthStore for Postgres.
func (p *PostgresStore) CountUsersSeen(ctx context.Context, since time.Time) (int, int, error) {
	var total, active int
	err := p.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE last_seen_at >= $1) FROM users`, since.UTC()).Scan(&total, &active)
	return total, active, mapPgErr(err)
}

// PlatformStorage implements PlatformHealthStore for Postgres: the
// database size, agent_memory's size with its indexes and TOAST, and the
// planner's row estimate (no full count on a large table).
func (p *PostgresStore) PlatformStorage(ctx context.Context) (PlatformStorageStats, error) {
	stats := PlatformStorageStats{Measured: true}
	err := p.pool.QueryRow(ctx, `
		SELECT pg_database_size(current_database()),
		       coalesce(pg_total_relation_size(to_regclass('agent_memory')), 0),
		       coalesce((SELECT reltuples::bigint FROM pg_class WHERE oid = to_regclass('agent_memory')), 0)`,
	).Scan(&stats.DatabaseBytes, &stats.MemoryBytes, &stats.Memories)
	if err != nil {
		return PlatformStorageStats{}, mapPgErr(err)
	}
	if stats.Memories < 0 {
		// reltuples is -1 until the first ANALYZE: the table is new and
		// small, so count it.
		if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM agent_memory`).Scan(&stats.Memories); err != nil {
			return PlatformStorageStats{}, mapPgErr(err)
		}
	}
	return stats, nil
}

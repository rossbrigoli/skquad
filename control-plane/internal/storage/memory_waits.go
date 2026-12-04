package storage

// S-330: in-memory WaitStore implementation. Mirrors the Postgres
// semantics in postgres_waits.go, including the atomic claim (write
// lock held across select-and-mark) and the safety-net re-arm.

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func cloneWait(w *domain.Wait) *domain.Wait {
	if w == nil {
		return nil
	}
	out := *w
	if w.DoneWhen != nil {
		out.DoneWhen = append(json.RawMessage(nil), w.DoneWhen...)
	}
	return &out
}

func (m *MemoryStore) CreateWait(_ context.Context, w *domain.Wait) (*domain.Wait, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	created := cloneWait(w)
	if created.ID == "" {
		created.ID = uuid.NewString()
	}
	if created.CreatedAt.IsZero() {
		created.CreatedAt = time.Now().UTC()
	}
	if created.CreatedByType == "" {
		created.CreatedByType = "agent"
	}
	m.waits[created.ID] = created
	m.waitsOrder = append(m.waitsOrder, created.ID)
	return cloneWait(created), nil
}

func (m *MemoryStore) GetWait(_ context.Context, id string) (*domain.Wait, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	w, ok := m.waits[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneWait(w), nil
}

func (m *MemoryStore) ListWaits(_ context.Context, agentID string) ([]*domain.Wait, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.Wait, 0, len(m.waitsOrder))
	for _, id := range m.waitsOrder {
		if w, ok := m.waits[id]; ok && w.AgentID == agentID {
			out = append(out, cloneWait(w))
		}
	}
	return out, nil
}

func (m *MemoryStore) DeleteWait(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.waits[id]; !ok {
		return ErrNotFound
	}
	delete(m.waits, id)
	for i, existing := range m.waitsOrder {
		if existing == id {
			m.waitsOrder = append(m.waitsOrder[:i], m.waitsOrder[i+1:]...)
			break
		}
	}
	return nil
}

func (m *MemoryStore) ClaimDueWaits(_ context.Context, now time.Time, limit int, claimSafetyNet time.Duration) ([]*domain.Wait, error) {
	if limit <= 0 {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	type due struct {
		id string
		at time.Time
	}
	dueWaits := make([]due, 0)
	for _, id := range m.waitsOrder {
		w, ok := m.waits[id]
		if !ok || !w.Enabled || w.NextCheckAt.After(now) {
			continue
		}
		dueWaits = append(dueWaits, due{id: id, at: w.NextCheckAt})
	}
	for i := 1; i < len(dueWaits); i++ {
		for j := i; j > 0 && dueWaits[j].at.Before(dueWaits[j-1].at); j-- {
			dueWaits[j], dueWaits[j-1] = dueWaits[j-1], dueWaits[j]
		}
	}
	claimed := make([]*domain.Wait, 0, limit)
	for _, d := range dueWaits {
		if len(claimed) >= limit {
			break
		}
		w := m.waits[d.id]
		w.LastCheckAt = now.UTC()
		w.LastCheckStatus = "checking"
		w.NextCheckAt = now.Add(claimSafetyNet).UTC()
		claimed = append(claimed, cloneWait(w))
	}
	return claimed, nil
}

func (m *MemoryStore) FinishWaitCheck(_ context.Context, id string, checkedAt time.Time, status string, nextCheckAt time.Time, enabled bool, snippet, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.waits[id]
	if !ok {
		return ErrNotFound
	}
	w.LastCheckAt = checkedAt.UTC()
	w.LastCheckStatus = status
	w.FailCount = 0
	w.NextCheckAt = nextCheckAt.UTC()
	w.Enabled = enabled
	w.ResultSnippet = snippet
	if !enabled {
		w.DisabledReason = reason
	}
	return nil
}

func (m *MemoryStore) FailWaitCheck(_ context.Context, id string, checkedAt time.Time, maxFailures int, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.waits[id]
	if !ok {
		return ErrNotFound
	}
	w.LastCheckAt = checkedAt.UTC()
	w.LastCheckStatus = domain.WaitStatusFailed
	w.FailCount++
	if maxFailures > 0 && w.FailCount >= maxFailures {
		w.Enabled = false
		w.DisabledReason = reason
	}
	return nil
}

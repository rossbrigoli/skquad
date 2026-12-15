package storage

import (
	"context"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-447: memory-store mirror of postgres_memory_delete.go.

func (m *MemoryStore) GetAgentMemory(_ context.Context, agentID, memoryID string) (*domain.AgentMemory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.agentMemory[memoryID]
	if !ok || item.AgentID != agentID {
		return nil, ErrNotFound
	}
	return cloneAgentMemory(item), nil
}

func (m *MemoryStore) DeleteAgentMemory(ctx context.Context, agentID, memoryID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.agentMemory[memoryID]
	if !ok || item.AgentID != agentID {
		return ErrNotFound
	}
	delete(m.agentMemory, memoryID)
	m.drainPendingAuditsLocked(ctx, memoryID)
	return nil
}

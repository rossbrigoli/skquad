// S-328 (PARITY-P3): task CI branch links — in-memory implementation.
// Mirrors the Postgres semantics in task_ci_links.go (migration 0072):
// one link per task (re-link replaces), one task per (repo, branch).
package storage

import (
	"context"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func ciLinkKey(repo, branch string) string { return repo + "|" + branch }

func (m *MemoryStore) UpsertTaskCILink(_ context.Context, taskID string, repo string, branch string, agentID string) (*domain.TaskCILink, error) {
	if taskID == "" || repo == "" || branch == "" || agentID == "" {
		return nil, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[taskID]; !ok {
		return nil, ErrNotFound
	}
	key := ciLinkKey(repo, branch)
	if existing, ok := m.ciLinks[key]; ok && existing.TaskID != taskID {
		return nil, ErrConflict
	}
	// Re-link replaces the task's prior branch.
	if oldKey, ok := m.ciLinkByTask[taskID]; ok {
		delete(m.ciLinks, oldKey)
	}
	link := &domain.TaskCILink{TaskID: taskID, Repo: repo, Branch: branch, AgentID: agentID}
	m.ciLinks[key] = link
	m.ciLinkByTask[taskID] = key
	return link, nil
}

func (m *MemoryStore) GetTaskByCILink(_ context.Context, repo string, branch string) (*domain.TaskCILink, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	link, ok := m.ciLinks[ciLinkKey(repo, branch)]
	if !ok {
		return nil, ErrNotFound
	}
	copied := *link
	return &copied, nil
}

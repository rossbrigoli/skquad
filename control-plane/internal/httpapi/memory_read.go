// S-355: minimal read-only memory view for the agent page.
//
// GET /api/v1/agents/{agentID}/memory?limit=N
//
// Owner-or-admin read (same rule as the S-174 inbox observability
// screens: squad owner or platform_admin, no grant-based access — an
// agent's memory is not a shared workspace). Until now the only read
// path was the agent-credential semantic search (S-212), so owners
// could write curated memory (S-309 import) but never see what is in
// the store.
//
// The response is the raw store rows newest-first, with embeddings
// stripped (vectors are runtime plumbing, not content worth shipping
// to a browser). Trust/provenance/review fields are passed through
// unchanged so the UI can label entries truthfully — including
// pending_review and rejected rows the agent itself never recalls.

package httpapi

import (
	"net/http"
)

const (
	defaultAgentMemoryListLimit = 50
	agentMemoryListLimitCap     = 200
)

// listAgentMemory handles GET /agents/{agentID}/memory.
func (s *Server) listAgentMemory(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	limit := boundedIntQuery(r, "limit", defaultAgentMemoryListLimit, agentMemoryListLimitCap)
	memories, err := s.store.ListAgentMemory(r.Context(), agent.ID, agent.SquadID, nil, limit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	for _, memory := range memories {
		memory.Embedding = nil
		memory.EmbeddingModel = ""
	}
	// S-461: compaction_supported tells the web this server has the
	// tidy-up routes (chart/image skew: the UI hides "Tidy up" until then).
	writeJSON(w, http.StatusOK, map[string]any{"memories": memories, "compaction_supported": true})
}

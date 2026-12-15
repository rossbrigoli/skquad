package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
)

// AgentCRStates reads, for a squad's agents (every agent when squadID is
// empty), what their Agent CRs say: the browser pod (S-375) and the
// agent's own runtime pod (S-473), keyed by agent id. Satisfied by
// kube.BrowserStatusReader.
type AgentCRStates interface {
	SquadAgentStates(ctx context.Context, squadID string) (map[string]kube.AgentStates, error)
}

// browserStatesTimeout bounds the Agent CR LIST on the agent read paths:
// a slow API server must not stall the agents page.
const browserStatesTimeout = 2 * time.Second

// resolveAgentCRStates returns the explicit reader when given (tests, which
// also see Agent.browser), otherwise builds one from in-cluster config.
// Agent.browser is shown only when per-agent browser pods are enabled; a
// nil reader means the API omits both Agent.browser and Agent.runtime.
func resolveAgentCRStates(cfg *config.Config, explicit AgentCRStates) (AgentCRStates, bool) {
	if explicit != nil {
		return explicit, true
	}
	if cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return nil, false
	}
	built, err := kube.NewBrowserStatusReader(cfg)
	if err != nil {
		slog.Warn("agent CR status reader unavailable; agent browser and runtime state hidden", "error", err)
		return nil, false
	}
	return built, cfg.BrowserPerAgent
}

// NewWithBrowserStates wires an explicit Agent CR state reader (S-375 and
// S-473 tests).
func NewWithBrowserStates(cfg *config.Config, store Store, reader AgentCRStates) http.Handler {
	return newServer(cfg, store, serverDeps{agentStates: reader})
}

// attachBrowserStates sets Agent.runtime and, in per-agent browser mode,
// Agent.browser on each agent from one read of the squad's Agent CRs. An
// agent with no CR yet reports browser none and no runtime. A failed read
// leaves both fields off: the page shows no chip rather than a wrong one.
func (s *Server) attachBrowserStates(ctx context.Context, squadID string, agents ...*domain.Agent) {
	if s.agentStates == nil || len(agents) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, browserStatesTimeout)
	defer cancel()
	states, err := s.agentStates.SquadAgentStates(ctx, squadID)
	if err != nil {
		slog.Warn("read agent CR states", "squad", squadID, "error", err)
		return
	}
	for _, agent := range agents {
		st, ok := states[agent.ID]
		if s.showBrowser {
			browser := domain.AgentBrowser{State: domain.AgentBrowserStateNone}
			if ok {
				browser = st.Browser
			}
			agent.Browser = &browser
		}
		if ok {
			runtime := st.Runtime
			agent.Runtime = &runtime
		}
	}
}

// agentRuntimes reads every agent's runtime state (S-473) in one LIST of
// all Agent CRs, for pages that span squads. Nil when the cluster is not
// read or the read fails: callers then omit the field.
func (s *Server) agentRuntimes(ctx context.Context) map[string]domain.AgentRuntime {
	if s.agentStates == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, browserStatesTimeout)
	defer cancel()
	states, err := s.agentStates.SquadAgentStates(ctx, "")
	if err != nil {
		slog.Warn("read agent CR states", "squad", "all", "error", err)
		return nil
	}
	out := make(map[string]domain.AgentRuntime, len(states))
	for id, st := range states {
		out[id] = st.Runtime
	}
	return out
}

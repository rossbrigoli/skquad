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

// AgentBrowserStates reads per-agent browser pod state (S-375) for a
// squad's agents, keyed by agent id. Satisfied by kube.BrowserStatusReader.
type AgentBrowserStates interface {
	SquadBrowserStates(ctx context.Context, squadID string) (map[string]domain.AgentBrowser, error)
}

// browserStatesTimeout bounds the Agent CR LIST on the agent read paths:
// a slow API server must not stall the agents page.
const browserStatesTimeout = 2 * time.Second

// resolveBrowserStates returns the explicit reader when given (tests),
// otherwise builds one from in-cluster config only when per-agent browser
// pods are enabled. Nil means the API omits Agent.browser.
func resolveBrowserStates(cfg *config.Config, explicit AgentBrowserStates) AgentBrowserStates {
	if explicit != nil {
		return explicit
	}
	if cfg == nil || !cfg.BrowserPerAgent || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return nil
	}
	built, err := kube.NewBrowserStatusReader(cfg)
	if err != nil {
		slog.Warn("browser status reader unavailable; agent browser state hidden", "error", err)
		return nil
	}
	return built
}

// NewWithBrowserStates wires an explicit browser state reader (S-375 tests).
func NewWithBrowserStates(cfg *config.Config, store Store, reader AgentBrowserStates) http.Handler {
	return newServer(cfg, store, serverDeps{browserStates: reader})
}

// attachBrowserStates sets Agent.browser on each agent from one read of
// the squad's Agent CRs. An agent with no CR yet reports none. A failed
// read leaves the field off: the page shows no browser chip rather than
// a wrong one.
func (s *Server) attachBrowserStates(ctx context.Context, squadID string, agents ...*domain.Agent) {
	if s.browserStates == nil || len(agents) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, browserStatesTimeout)
	defer cancel()
	states, err := s.browserStates.SquadBrowserStates(ctx, squadID)
	if err != nil {
		slog.Warn("read agent browser states", "squad", squadID, "error", err)
		return
	}
	for _, agent := range agents {
		st, ok := states[agent.ID]
		if !ok {
			st = domain.AgentBrowser{State: domain.AgentBrowserStateNone}
		}
		agent.Browser = &st
	}
}

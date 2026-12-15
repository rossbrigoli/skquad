package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// BrowserStatusReader reads per-agent browser pod state (S-375) from the
// Agent CRs. The operator writes status.browser; the control plane only
// reads it and persists nothing.
type BrowserStatusReader struct {
	baseURL      string
	namespace    string
	groupVersion string
	token        string
	client       *http.Client
}

// NewBrowserStatusReader builds a reader from the same K8s connection
// config the CRWriter uses.
func NewBrowserStatusReader(cfg *config.Config) (*BrowserStatusReader, error) {
	token, err := os.ReadFile(cfg.K8sTokenFile)
	if err != nil {
		return nil, fmt.Errorf("browser status: read token: %w", err)
	}
	client, err := newK8sHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	return &BrowserStatusReader{
		baseURL:      strings.TrimRight(cfg.K8sAPIBase, "/"),
		namespace:    cfg.K8sNamespace,
		groupVersion: cfg.K8sGroupVersion,
		token:        strings.TrimSpace(string(token)),
		client:       client,
	}, nil
}

// SquadBrowserStates lists the squad's Agent CRs in one request and
// returns each agent's browser state keyed by agent id. Agents without a
// CR are absent from the map.
func (r *BrowserStatusReader) SquadBrowserStates(ctx context.Context, squadID string) (map[string]domain.AgentBrowser, error) {
	body, err := r.listSquadAgents(ctx, squadID)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return browserStatesFromAgentList(body)
}

// SquadAgentStates is SquadBrowserStates plus each agent's runtime pod
// state (S-473), from the same single LIST. An empty squadID reads every
// agent in the namespace.
func (r *BrowserStatusReader) SquadAgentStates(ctx context.Context, squadID string) (map[string]AgentStates, error) {
	body, err := r.listSquadAgents(ctx, squadID)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return agentStatesFromAgentList(body)
}

// listSquadAgents LISTs the squad's Agent CRs; the caller closes the body.
func (r *BrowserStatusReader) listSquadAgents(ctx context.Context, squadID string) (io.ReadCloser, error) {
	// resourceVersion=0 lets the API server answer from its watch cache:
	// this runs on every agents-page poll.
	apiURL := fmt.Sprintf("%s/apis/%s/namespaces/%s/agents?resourceVersion=0",
		r.baseURL, r.groupVersion, r.namespace)
	// An empty squad id lists every agent (S-473, cross-squad pages).
	if squadID != "" {
		apiURL += "&labelSelector=" + url.QueryEscape("skquad.io/squad-id="+squadID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", bearerPrefix+r.token)
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("browser status: list agents: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, fmt.Errorf("browser status: list agents: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	return resp.Body, nil
}

// crBrowserStatus is the operator-written status.browser.
type crBrowserStatus struct {
	Phase  string `json:"phase"`
	Reason string `json:"reason"`
	// ObservedAt is when the operator last confirmed the state. It
	// refreshes it at least every minute while a browser exists.
	ObservedAt *time.Time `json:"observedAt"`
}

// browserStatusMaxAge is how old status.browser may be before the CP stops
// trusting it: a stopped operator must not leave a confident "online"
// (S-375 review). Twice the operator's refresh plus slack.
const browserStatusMaxAge = 3 * time.Minute

// agentBrowserList is the slice of an AgentList the reader needs.
type agentBrowserList struct {
	Items []struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			Browser *struct{} `json:"browser"`
		} `json:"spec"`
		Status struct {
			Browser *crBrowserStatus `json:"browser"`
			crRuntimeStatus
		} `json:"status"`
	} `json:"items"`
}

func browserStatesFromAgentList(body io.Reader) (map[string]domain.AgentBrowser, error) {
	states, err := agentStatesFromAgentList(body)
	if err != nil {
		return nil, err
	}
	out := make(map[string]domain.AgentBrowser, len(states))
	for id, st := range states {
		out[id] = st.Browser
	}
	return out, nil
}

// agentStatesFromAgentList maps each Agent CR in the list to its browser
// and runtime states, keyed by agent id.
func agentStatesFromAgentList(body io.Reader) (map[string]AgentStates, error) {
	var list agentBrowserList
	if err := json.NewDecoder(io.LimitReader(body, 16<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("browser status: decode agent list: %w", err)
	}
	now := time.Now()
	out := make(map[string]AgentStates, len(list.Items))
	for _, item := range list.Items {
		agentID := item.Metadata.Labels[LabelAgentID]
		if agentID == "" {
			continue
		}
		out[agentID] = AgentStates{
			Browser: browserStateFromCR(item.Spec.Browser != nil, item.Status.Browser, now),
			Runtime: runtimeStateFromCR(item.Status.crRuntimeStatus),
		}
	}
	return out, nil
}

// browserStateFromCR maps the CR to an API state. No spec.browser means
// the agent has no browser pod, whatever stale status remains. A request
// the operator has not reported on yet, or not for browserStatusMaxAge, is
// starting.
func browserStateFromCR(requested bool, status *crBrowserStatus, now time.Time) domain.AgentBrowser {
	if !requested {
		return domain.AgentBrowser{State: domain.AgentBrowserStateNone}
	}
	if status == nil {
		return domain.AgentBrowser{State: domain.AgentBrowserStateStarting}
	}
	if status.ObservedAt == nil || now.Sub(*status.ObservedAt) > browserStatusMaxAge {
		return domain.AgentBrowser{State: domain.AgentBrowserStateStarting, Reason: "unknown"}
	}
	state := domain.AgentBrowserStateStarting
	switch strings.ToLower(strings.TrimSpace(status.Phase)) {
	case domain.AgentBrowserStateOnline:
		state = domain.AgentBrowserStateOnline
	case domain.AgentBrowserStateAsleep:
		state = domain.AgentBrowserStateAsleep
	case domain.AgentBrowserStateError:
		state = domain.AgentBrowserStateError
	}
	return domain.AgentBrowser{State: state, Reason: browserReason(status.Reason)}
}

// browserReasons are the reason codes the operator reports. Anything else
// is shown as unknown: raw Kubernetes messages can reveal platform-wide
// quota use or registry details to squad members (S-375 review).
var browserReasons = map[string]bool{
	"quota":     true,
	"image":     true,
	"crashloop": true,
	"config":    true,
	"unknown":   true,
}

func browserReason(raw string) string {
	r := strings.ToLower(strings.TrimSpace(raw))
	if r == "" {
		return ""
	}
	if browserReasons[r] {
		return r
	}
	return "unknown"
}

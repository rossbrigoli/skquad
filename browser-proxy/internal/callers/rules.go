// Package callers decides, per connection, what the shared http-proxy
// lets a caller reach (ADR-0029 D2, D4). The caller is the pod that owns
// the connection's source IP:
//
//   - a browser pod (app.kubernetes.io/component=browser-service) may reach
//     any public host, as the browser proxy always allowed;
//   - an agent pod (app.kubernetes.io/name=skquad-agent) may reach only the
//     hosts on its squad's list (Squad spec.operatingModel.egress.hosts);
//   - anything else, a pod carrying both roles, or an IP held by more than
//     one pod is refused.
//
// The operator creates every pod in a squad namespace and sets these labels
// (ADR-0030 D2). The netguard floor (public addresses only) still applies
// after an allow.
package callers

import (
	"strings"
	"sync"
)

// Pod roles.
const (
	RoleAgent   = "agent"
	RoleBrowser = "browser"
)

// Pod role labels (operator: agentLabels, browserPodLabels).
const (
	AgentNameLabel      = "app.kubernetes.io/name"
	AgentNameValue      = "skquad-agent"
	BrowserCompLabel    = "app.kubernetes.io/component"
	BrowserCompValue    = "browser-service"
	agentIDLabel        = "skquad.io/agent-id"
	browserAgentIDLabel = "skquad.io/browser-agent-id"
)

// Refusal and allow reasons, written to the audit line.
const (
	ReasonBrowser         = "browser"
	ReasonAgentHost       = "agent_host_allowed"
	ReasonUnknownCaller   = "unknown_caller"
	ReasonAmbiguousCaller = "ambiguous_caller"
	ReasonNoSquad         = "no_squad"
	ReasonHostNotAllowed  = "host_not_allowed"
)

// Pod is what the rules need from one pod.
type Pod struct {
	Namespace string
	Name      string
	IPs       []string
	Labels    map[string]string
}

// Role returns the pod's role, or "" when it has none or both.
func (p Pod) Role() string {
	agent := p.Labels[AgentNameLabel] == AgentNameValue
	browser := p.Labels[BrowserCompLabel] == BrowserCompValue
	switch {
	case agent && !browser:
		return RoleAgent
	case browser && !agent:
		return RoleBrowser
	}
	return ""
}

// agentID is the agent the pod belongs to (an agent pod's own id, or the
// agent a per-agent browser serves), for the audit line.
func (p Pod) agentID() string {
	if id := p.Labels[agentIDLabel]; id != "" {
		return id
	}
	return p.Labels[browserAgentIDLabel]
}

// Squad is what the rules need from one Squad resource.
type Squad struct {
	Name      string
	SquadID   string
	Namespace string // the squad's workload namespace
	Hosts     []string
}

// Decision is the outcome for one connection.
type Decision struct {
	Allowed   bool
	Reason    string
	Role      string
	Namespace string
	Pod       string
	Agent     string
	Squad     string
}

// Index maps pod IPs and squad namespaces. Safe for concurrent use: the
// informers write, every connection reads.
type Index struct {
	mu     sync.RWMutex
	pods   map[string]Pod             // namespace/name -> pod
	byIP   map[string]map[string]bool // ip -> set of namespace/name
	squads map[string]Squad           // squad resource key -> squad
	byNS   map[string]map[string]bool // namespace -> set of squad keys
}

// NewIndex returns an empty index.
func NewIndex() *Index {
	return &Index{
		pods:   map[string]Pod{},
		byIP:   map[string]map[string]bool{},
		squads: map[string]Squad{},
		byNS:   map[string]map[string]bool{},
	}
}

func podKey(namespace, name string) string { return namespace + "/" + name }

// UpsertPod records a running pod with its IPs. A pod with no IPs (not
// yet scheduled, or finished) is removed instead.
func (x *Index) UpsertPod(p Pod) {
	x.mu.Lock()
	defer x.mu.Unlock()
	key := podKey(p.Namespace, p.Name)
	x.removePodLocked(key)
	if len(p.IPs) == 0 {
		return
	}
	x.pods[key] = p
	for _, ip := range p.IPs {
		if x.byIP[ip] == nil {
			x.byIP[ip] = map[string]bool{}
		}
		x.byIP[ip][key] = true
	}
}

// DeletePod forgets a pod.
func (x *Index) DeletePod(namespace, name string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.removePodLocked(podKey(namespace, name))
}

func (x *Index) removePodLocked(key string) {
	old, ok := x.pods[key]
	if !ok {
		return
	}
	for _, ip := range old.IPs {
		delete(x.byIP[ip], key)
		if len(x.byIP[ip]) == 0 {
			delete(x.byIP, ip)
		}
	}
	delete(x.pods, key)
}

// UpsertSquad records a squad under key (namespace/name of the resource).
func (x *Index) UpsertSquad(key string, s Squad) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.removeSquadLocked(key)
	x.squads[key] = s
	if x.byNS[s.Namespace] == nil {
		x.byNS[s.Namespace] = map[string]bool{}
	}
	x.byNS[s.Namespace][key] = true
}

// DeleteSquad forgets a squad.
func (x *Index) DeleteSquad(key string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.removeSquadLocked(key)
}

func (x *Index) removeSquadLocked(key string) {
	old, ok := x.squads[key]
	if !ok {
		return
	}
	delete(x.byNS[old.Namespace], key)
	if len(x.byNS[old.Namespace]) == 0 {
		delete(x.byNS, old.Namespace)
	}
	delete(x.squads, key)
}

// Decide returns what the caller at clientIP may do for host.
func (x *Index) Decide(clientIP, host string) Decision {
	x.mu.RLock()
	defer x.mu.RUnlock()
	keys := x.byIP[clientIP]
	if len(keys) == 0 {
		return Decision{Reason: ReasonUnknownCaller}
	}
	if len(keys) > 1 {
		return Decision{Reason: ReasonAmbiguousCaller}
	}
	var pod Pod
	for k := range keys {
		pod = x.pods[k]
	}
	d := Decision{Role: pod.Role(), Namespace: pod.Namespace, Pod: pod.Name, Agent: pod.agentID()}
	switch d.Role {
	case RoleBrowser:
		d.Allowed, d.Reason = true, ReasonBrowser
		if s, ok := x.squadForNamespaceLocked(pod.Namespace); ok {
			d.Squad = s.SquadID
		}
		return d
	case RoleAgent:
		return x.decideAgentLocked(d, host)
	}
	d.Reason = ReasonUnknownCaller
	return d
}

func (x *Index) decideAgentLocked(d Decision, host string) Decision {
	s, ok := x.squadForNamespaceLocked(d.Namespace)
	if !ok {
		d.Reason = ReasonNoSquad
		return d
	}
	d.Squad = s.SquadID
	if HostAllowed(s.Hosts, host) {
		d.Allowed, d.Reason = true, ReasonAgentHost
		return d
	}
	d.Reason = ReasonHostNotAllowed
	return d
}

// squadForNamespaceLocked returns the one squad whose workload namespace
// is ns. Two squads claiming one namespace is a fault: neither is used.
func (x *Index) squadForNamespaceLocked(ns string) (Squad, bool) {
	keys := x.byNS[ns]
	if len(keys) != 1 {
		return Squad{}, false
	}
	for k := range keys {
		return x.squads[k], true
	}
	return Squad{}, false
}

// HostAllowed reports whether host matches an entry of list. An entry is
// an exact host name, or "*.suffix", which matches any name under suffix
// but not suffix itself. A bare "*" never matches. Matching ignores case
// and a trailing dot. IP literals never match (entries are names).
func HostAllowed(list []string, host string) bool {
	host = normaliseHost(host)
	if host == "" || strings.Trim(host, "0123456789.") == "" || strings.Contains(host, ":") {
		return false // empty, an IPv4 literal, or an IPv6 literal
	}
	for _, entry := range list {
		entry = normaliseHost(entry)
		if suffix, ok := strings.CutPrefix(entry, "*."); ok {
			if suffix != "" && !strings.Contains(suffix, "*") && strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if entry != "" && !strings.Contains(entry, "*") && entry == host {
			return true
		}
	}
	return false
}

func normaliseHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

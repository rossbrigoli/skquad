package controller

// Per-agent browser pods (S-375, docs/browser-per-agent.md §3.2).
//
// The control plane sets spec.browser on an Agent CR when per-agent browser
// mode is on and the agent holds an active browser grant. For such an agent
// the operator runs, in the browser namespace (skquad-browser), or with
// InSquadNamespace in the agent's squad namespace (ADR-0030 D1):
//
//   - Secret     browser-<agentId>: the pod's token, derived from the key K
//     (HMAC-SHA256(K, "skquad-browser-pod:v1:"+agentId)), written with
//     server-side apply so the operator never reads Secret contents;
//   - Service    browser-<agentId>: ClusterIP on the browser port;
//   - Deployment browser-<agentId>: one replica, Recreate, the shared
//     browser-service hardening, BROWSER_AGENT_ID pinning.
//
// Egress (S-376, ADR-0027). The pod has one container, and Chromium uses
// the shared http-proxy Deployment at SharedProxyURL. The pod template
// carries skquad.io/browser-egress=proxy, which the chart's NetworkPolicy
// uses to allow egress to the proxy only. The per-pod proxy sidecar is
// gone (S-433): without a proxy URL, per-agent create stays disabled.
//
// Two gates. Create and scale-up need spec.browser AND the browser config
// (the chart renders it only with per-agent mode on). Delete, scale-to-zero
// and the orphan sweeper run whenever the browser namespace is configured,
// so turning the mode off removes every per-agent object.
//
// Namespace mode (ADR-0030 D7). The browser goes in the mode's namespace;
// a set left in the other one (the browser namespace, or the squad
// namespace) by a mode switch is removed on the same pass, so switching
// either way moves each browser once.
//
// The operator follows spec.browser, not its own flag: the control plane
// decides the mode, so an operator rollout cannot flap browser pods.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
)

const (
	// Browser object labels (docs/browser-per-agent.md §3.3).
	labelComponent      = "app.kubernetes.io/component"
	labelManagedBy      = "app.kubernetes.io/managed-by"
	browserComponent    = "browser-service"
	LabelBrowserMode    = "skquad.io/browser-mode"
	browserModePerAgent = "per-agent"
	LabelBrowserAgentID = "skquad.io/browser-agent-id"
	// LabelBrowserEgress marks pod templates whose egress goes through the
	// shared http-proxy (S-376). Template only, never a selector:
	// selectors are immutable and existing Deployments must keep theirs.
	LabelBrowserEgress   = "skquad.io/browser-egress"
	browserEgressProxy   = "proxy"
	labelSquadID         = "skquad.io/squad-id"
	browserContainerName = "browser-service"
	browserTokenKey      = "token"
	browserFieldOwner    = "skquad-operator"

	// Pod-template annotations; a change to any of them recreates the pod.
	annBrowserKeyFingerprint = "skquad.io/browser-key-fingerprint"
	annBrowserEpoch          = "skquad.io/browser-epoch"
	annBrowserIncarnation    = "skquad.io/browser-incarnation"
	// annBrowserIdleSince is on the Deployment's own metadata (it does not
	// roll the pod): the browser idle timer survives a reconcile that fails
	// after the browser step, before the status write.
	annBrowserIdleSince = "skquad.io/browser-idle-since"

	defaultBrowserNamePrefix = "browser-"

	// EnvBrowserPerAgentNamespace values (ADR-0030 D7).
	browserNamespaceModeBrowser = "browser"
	browserNamespaceModeSquad   = "squad"

	// browserTokenPrefix versions the derived token (§4).
	browserTokenPrefix = "skquad-browser-pod:v1:" // #nosec G101 -- HMAC domain-separation prefix, not a credential
	// minBrowserKeyLen: HMAC accepts an empty key, and HMAC("", ...) is
	// computable by anyone who knows an agent id. Refuse short keys.
	minBrowserKeyLen = 32

	// browserStatusRefresh bounds how stale status.browser.observedAt may
	// get while a browser exists; the CP distrusts it after 3 minutes.
	browserStatusRefresh = 60 * time.Second
	// browserStartingRequeue: pods have no watch, so a starting browser
	// is polled for container waiting reasons.
	browserStartingRequeue = 15 * time.Second
	// browserProgressDeadline: image-pull and crash loops surface as
	// ProgressDeadlineExceeded after this long, not the 600 s default.
	browserProgressDeadline = int32(120)
)

// BrowserConfig is the per-agent browser platform config, filled from the
// operator env in main.go. Nothing here comes from the Agent CR.
type BrowserConfig struct {
	// Namespace is the browser namespace. Empty: browsers are not part of
	// this install; the operator does nothing browser-related.
	Namespace string
	// Enabled: per-agent create and scale-up are possible (images and a
	// valid key are configured). Cleanup does not depend on it.
	Enabled bool
	// NamePrefix keeps object names DNS-1035 valid for UUIDs that start
	// with a digit ("browser-").
	NamePrefix   string
	ServiceImage string
	// SharedProxyURL is the shared http-proxy Service URL (S-376), in
	// the canonical form http://host:port. Chromium's BROWSER_PROXY.
	// Required for per-agent create.
	SharedProxyURL    string
	PullPolicy        corev1.PullPolicy
	Port              int32
	BrowserExecutable string
	Resources         corev1.ResourceRequirements
	NodeSelector      map[string]string
	Tolerations       []corev1.Toleration
	PriorityClassName string
	RuntimeClassName  string
	// MaxPerSquad caps running browser pods per squad (0 = no cap).
	MaxPerSquad int
	// IdleCap bounds how long a browser stays up after its agent goes
	// idle, whatever the agent's own idle timeout.
	IdleCap time.Duration
	// MaxLifetime replaces a browser pod this long after it started,
	// once the agent is idle; at twice the limit, regardless.
	MaxLifetime time.Duration
	// Key is K, the token derivation key (§4). Never logged.
	Key []byte
	// InSquadNamespace (ADR-0030 D1): per-agent browser objects live in
	// each agent's squad namespace instead of Namespace. Kept when create
	// is disabled, so cleanup knows the mode.
	InSquadNamespace bool
	// ProxyNamespace and ProxyPodLabels select the shared http-proxy pods
	// for the egress policy of browser pods in squad namespaces (squad
	// mode only).
	ProxyNamespace string
	ProxyPodLabels map[string]string
}

// Validate reports why per-agent create cannot be enabled, or nil.
func (c BrowserConfig) Validate() error {
	switch {
	case strings.TrimSpace(c.Namespace) == "":
		return fmt.Errorf("browser namespace is not set")
	case strings.TrimSpace(c.ServiceImage) == "":
		return fmt.Errorf("browser image is not set")
	case c.Port <= 0:
		return fmt.Errorf("browser port is not set")
	case c.SharedProxyURL == "":
		return fmt.Errorf("browser shared proxy URL is not set")
	case len(c.Key) < minBrowserKeyLen:
		return fmt.Errorf("browser token key is shorter than %d bytes", minBrowserKeyLen)
	case c.NamePrefix != "" && !validBrowserNamePrefix(c.NamePrefix):
		return fmt.Errorf("browser name prefix %q does not form a DNS label with an agent id", c.NamePrefix)
	}
	canonical, err := canonicalSharedProxyURL(c.SharedProxyURL)
	if err != nil {
		return err
	}
	if canonical != c.SharedProxyURL {
		return fmt.Errorf("browser shared proxy URL is not in canonical form http://host:port")
	}
	// ADR-0030 D4: the squad quota limits CPU and memory, so the API
	// server rejects a pod there that does not declare them.
	if c.InSquadNamespace {
		for _, list := range []corev1.ResourceList{c.Resources.Requests, c.Resources.Limits} {
			for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				if q, ok := list[name]; !ok || q.IsZero() {
					return fmt.Errorf("browser resources must set cpu and memory requests and limits when browsers run in squad namespaces (the squad quota requires them)")
				}
			}
		}
	}
	// S-419: a bad RuntimeClass name would leave every browser pod
	// uncreatable; disable per-agent create with a clear reason instead.
	if c.RuntimeClassName != "" {
		if err := validateRuntimeClassName(c.RuntimeClassName); err != nil {
			return fmt.Errorf("browser %w", err)
		}
	}
	return nil
}

// browserPrefixPattern: lowercase alphanumerics and '-', starting with a
// letter (DNS-1035, which Service names require).
var browserPrefixPattern = regexp.MustCompile(`^[a-z][-a-z0-9]*$`)

// BrowserPodToken derives the per-pod token. The gateway computes the same
// value; the shared test vector lives in browser_test.go and the gateway's
// tests.
func BrowserPodToken(key []byte, agentID string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(browserTokenPrefix + agentID))
	return hex.EncodeToString(mac.Sum(nil))
}

// browserKeyFingerprint identifies K without revealing it or any token; a
// new K therefore rolls every browser pod.
func browserKeyFingerprint(key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("skquad-browser-key-fingerprint"))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

func browserObjectName(cfg BrowserConfig, agentID string) string {
	prefix := cfg.NamePrefix
	if prefix == "" {
		prefix = defaultBrowserNamePrefix
	}
	return prefix + agentID
}

// browserPodLabels select exactly one agent's browser pod. They carry
// skquad.io/browser-agent-id, never skquad.io/agent-id, so nothing mistakes
// a browser pod for an agent pod.
func browserPodLabels(agentID string) map[string]string {
	return map[string]string{
		labelManagedBy:      managedBy,
		labelComponent:      browserComponent,
		LabelBrowserMode:    browserModePerAgent,
		LabelBrowserAgentID: agentID,
	}
}

// browserTemplateLabels are the pod labels plus the egress label. A new
// map: podLabels is also the Deployment selector, which must not change.
func browserTemplateLabels(podLabels map[string]string) map[string]string {
	out := make(map[string]string, len(podLabels)+1)
	for k, v := range podLabels {
		out[k] = v
	}
	out[LabelBrowserEgress] = browserEgressProxy
	return out
}

// sharedProxyHostPattern is a lowercase DNS name (the chart renders the
// proxy Service's cluster DNS name). IP literals are not accepted.
var sharedProxyHostPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// canonicalSharedProxyURL checks a shared proxy URL and returns it as
// http://<host>:<port>, the form Chromium's --proxy-server parser accepts
// (it drops a rule with a trailing "/" or "?"). Only a DNS host name is
// allowed: an IP literal or a loopback name would point at the pod itself,
// where no proxy listens. Errors never echo the input, which could carry
// credentials.
func canonicalSharedProxyURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("browser shared proxy URL does not parse")
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case !strings.EqualFold(u.Scheme, "http"):
		return "", fmt.Errorf("browser shared proxy URL must use http")
	case u.User != nil:
		return "", fmt.Errorf("browser shared proxy URL must not carry credentials")
	case u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "?#"):
		return "", fmt.Errorf("browser shared proxy URL must be http://host:port")
	case host == "" || u.Port() == "":
		return "", fmt.Errorf("browser shared proxy URL needs a host and a port")
	case net.ParseIP(host) != nil || strings.Contains(host, "%"):
		return "", fmt.Errorf("browser shared proxy URL host must be a DNS name, not an IP address")
	case len(host) > 253 || !sharedProxyHostPattern.MatchString(host) || allDigits(host[strings.LastIndex(host, ".")+1:]):
		// A numeric last label is read as IPv4 by browsers (127.1).
		return "", fmt.Errorf("browser shared proxy URL host is not a valid DNS name")
	case host == "localhost" || strings.HasSuffix(host, ".localhost"):
		return "", fmt.Errorf("browser shared proxy URL must not be loopback")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("browser shared proxy URL has an invalid port")
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// browserDeploymentLabels add the agent and squad ids: the agent id maps
// Deployment events back to the Agent (mapAgentLabeledResource), the squad
// id feeds the per-squad cap.
func browserDeploymentLabels(agent *skquadv1.Agent) map[string]string {
	l := browserPodLabels(agent.Spec.AgentID)
	l[LabelAgentID] = agent.Spec.AgentID
	l[labelSquadID] = agent.Spec.SquadID
	return l
}

// browserResult is what the browser step hands to the status update.
type browserResult struct {
	// status is nil when the agent has no browser.
	status  *skquadv1.AgentBrowserStatus
	requeue time.Duration
}

// reconcileBrowser runs before the squad-dependent steps, so a broken squad
// or a stuck PVC never blocks a revoke's cleanup.
func (r *AgentReconciler) reconcileBrowser(ctx context.Context, agent *skquadv1.Agent) (browserResult, error) {
	cfg := r.Browser
	if strings.TrimSpace(cfg.Namespace) == "" || agent.Spec.AgentID == "" {
		return browserResult{}, nil
	}
	// The squad namespace is resolved from the cached Squad list; when it
	// cannot be, removal still runs in the browser namespace.
	squadNS, squadErr := r.findSquadNamespaceForBrowser(ctx, agent)
	target, other := cfg.Namespace, squadNS
	if cfg.InSquadNamespace {
		target, other = squadNS, cfg.Namespace
	}
	if agent.Spec.Browser == nil || !cfg.Enabled {
		if err := r.removeBrowserEverywhere(ctx, agent, target, other); err != nil {
			return browserResult{}, err
		}
		if agent.Spec.Browser == nil {
			return browserResult{}, nil
		}
		return browserResult{
			status:  browserStatus(skquadv1.BrowserPhaseError, "config", false, agent),
			requeue: browserStatusRefresh,
		}, nil
	}
	if target == "" {
		return browserResult{}, squadErr
	}
	res, err := r.applyBrowser(ctx, agent, target)
	if err != nil {
		return browserResult{}, err
	}
	if other != "" && other != target {
		if err := r.removeBrowserIfPresent(ctx, agent, other, false); err != nil {
			return browserResult{}, err
		}
	}
	return res, nil
}

// findSquadNamespaceForBrowser is the agent's squad namespace, or "" and
// the error when it cannot be resolved.
func (r *AgentReconciler) findSquadNamespaceForBrowser(ctx context.Context, agent *skquadv1.Agent) (string, error) {
	ns, _, err := r.findSquadNamespace(ctx, agent)
	if err != nil {
		return "", err
	}
	return ns, nil
}

// removeBrowserEverywhere removes the agent's browser set from the mode's
// namespace (where status may report a set without a Deployment) and from
// the other namespace (only when a Deployment is there).
func (r *AgentReconciler) removeBrowserEverywhere(ctx context.Context, agent *skquadv1.Agent, target, other string) error {
	if target != "" {
		if err := r.removeBrowserIfPresent(ctx, agent, target, true); err != nil {
			return err
		}
	}
	if other != "" && other != target {
		return r.removeBrowserIfPresent(ctx, agent, other, false)
	}
	return nil
}

// removeBrowserIfPresent deletes the agent's browser objects in namespace
// when its Deployment exists there (a cached read) or, with
// statusMayReport, status still reports a browser. Order: Secret, Service,
// Deployment, so a leftover Deployment always marks a leftover set for the
// next pass and the sweeper.
func (r *AgentReconciler) removeBrowserIfPresent(ctx context.Context, agent *skquadv1.Agent, namespace string, statusMayReport bool) error {
	name := browserObjectName(r.Browser, agent.Spec.AgentID)
	var dep appsv1.Deployment
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &dep)
	found := err == nil
	switch {
	case found:
	case apierrors.IsNotFound(err):
		// No Deployment. A leftover Secret or Service can only follow a
		// browser that status still reports, and never an Error/config
		// status: that one is written after this removal already ran.
		if !statusMayReport {
			return nil
		}
		if st := agent.Status.Browser; st == nil || (st.Phase == skquadv1.BrowserPhaseError && st.Reason == "config") {
			return nil
		}
	default:
		return err
	}
	if found && !isPerAgentBrowser(&dep.ObjectMeta) {
		// Same name, not ours: never delete it.
		return nil
	}
	if err := deleteBrowserObjects(ctx, r.Client, namespace, name); err != nil {
		return err
	}
	if found {
		r.eventf(agent, corev1.EventTypeNormal, "BrowserRemoved", "removed browser pod %s/%s", namespace, name)
	}
	return nil
}

// isPerAgentBrowser: the object carries the operator's per-agent browser
// labels. In a squad namespace a name match alone is not enough.
func isPerAgentBrowser(meta *metav1.ObjectMeta) bool {
	return meta.Labels[LabelBrowserMode] == browserModePerAgent && meta.Labels[labelManagedBy] == managedBy
}

func deleteBrowserObjects(ctx context.Context, c client.Client, namespace, name string) error {
	meta := metav1.ObjectMeta{Name: name, Namespace: namespace}
	for _, obj := range []client.Object{
		&corev1.Secret{ObjectMeta: meta},
		&corev1.Service{ObjectMeta: meta},
		&appsv1.Deployment{ObjectMeta: meta},
	} {
		if err := deleteIfExists(ctx, c, obj); err != nil {
			return err
		}
	}
	return nil
}

func (r *AgentReconciler) applyBrowser(ctx context.Context, agent *skquadv1.Agent, namespace string) (browserResult, error) {
	cfg := r.Browser
	name := browserObjectName(cfg, agent.Spec.AgentID)
	now := time.Now().UTC()

	current, err := r.currentBrowserDeployment(ctx, namespace, name)
	if err != nil {
		return browserResult{}, err
	}
	currentReplicas := int32(0)
	if current != nil && current.Spec.Replicas != nil {
		currentReplicas = *current.Spec.Replicas
	}
	idleSince := browserIdleStart(agent, current, now)
	setBrowserIdleSince(agent, idleSince)
	replicas := browserReplicas(agent, cfg, currentReplicas, now)

	// Per-squad cap, checked on every scale-up from zero.
	if replicas > 0 && currentReplicas == 0 && cfg.MaxPerSquad > 0 {
		blocked, err := r.enforceBrowserSquadCap(ctx, agent, namespace, current)
		if err != nil || blocked != nil {
			return browserResultOrZero(blocked), err
		}
	}

	// Secret and Service before the Deployment, so a pod never starts
	// against a missing token or is unreachable once ready.
	if err := r.applyBrowserSecret(ctx, agent, namespace, name); err != nil {
		return browserResult{}, err
	}
	if err := r.applyBrowserService(ctx, agent, namespace, name); err != nil {
		return browserResult{}, err
	}

	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, dep, func() error {
		r.applyBrowserDeploymentSpec(agent, dep, replicas, now)
		stampBrowserIdleSince(dep, idleSince)
		return nil
	})
	if err != nil {
		return browserResult{}, err
	}
	if op == controllerutil.OperationResultCreated {
		r.eventf(agent, corev1.EventTypeNormal, "BrowserCreated", "created browser pod %s/%s", namespace, name)
	}
	return r.observeBrowser(ctx, agent, dep, replicas)
}

// currentBrowserDeployment reads the agent's browser Deployment; nil when
// it does not exist yet.
func (r *AgentReconciler) currentBrowserDeployment(ctx context.Context, namespace, name string) (*appsv1.Deployment, error) {
	var current appsv1.Deployment
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &current); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &current, nil
}

// enforceBrowserSquadCap refuses a scale-up from zero once the squad runs
// MaxPerSquad browsers: it scales the existing Deployment (if any) to zero
// and returns the quota result. A nil result means the scale-up may go on.
func (r *AgentReconciler) enforceBrowserSquadCap(ctx context.Context, agent *skquadv1.Agent, namespace string, current *appsv1.Deployment) (*browserResult, error) {
	cfg := r.Browser
	running, err := r.runningSquadBrowsers(ctx, agent, namespace)
	if err != nil {
		return nil, err
	}
	if running < cfg.MaxPerSquad {
		return nil, nil
	}
	r.eventf(agent, corev1.EventTypeWarning, "BrowserQuota",
		"squad already runs %d browser pods (cap %d)", running, cfg.MaxPerSquad)
	if current != nil {
		if err := r.scaleBrowserToZero(ctx, current); err != nil {
			return nil, err
		}
	}
	return &browserResult{
		status:  browserStatus(skquadv1.BrowserPhaseError, "quota", false, agent),
		requeue: browserStatusRefresh,
	}, nil
}

// stampBrowserIdleSince records (or clears) the idle-since time on the
// browser Deployment.
func stampBrowserIdleSince(dep *appsv1.Deployment, idleSince time.Time) {
	if dep.Annotations == nil {
		dep.Annotations = map[string]string{}
	}
	if idleSince.IsZero() {
		delete(dep.Annotations, annBrowserIdleSince)
		return
	}
	dep.Annotations[annBrowserIdleSince] = idleSince.UTC().Format(time.RFC3339)
}

// browserResultOrZero returns the zero browserResult for nil.
func browserResultOrZero(res *browserResult) browserResult {
	if res == nil {
		return browserResult{}
	}
	return *res
}

// browserReplicas follows the agent: 1 while it is desired active, then 1
// until min(agent idle timeout, browser idle cap) after it went idle (its
// own timer in status.browser.idleSince), then 0. A workspace lease neither
// wakes the browser nor keeps it up. A stopped browser is only started by
// the agent becoming active.
func browserReplicas(agent *skquadv1.Agent, cfg BrowserConfig, current int32, now time.Time) int32 {
	if agent.Spec.DesiredActive {
		return 1
	}
	if current == 0 {
		return 0
	}
	timeout := idleTimeout(agent)
	if timeout <= 0 {
		// Budget-blocked or zero-timeout agents: stop with the agent.
		return 0
	}
	if cfg.IdleCap > 0 && timeout > cfg.IdleCap {
		timeout = cfg.IdleCap
	}
	since := browserIdleSince(agent)
	if since.IsZero() {
		return 1
	}
	if now.Sub(since) < timeout {
		return 1
	}
	return 0
}

// browserIdleLeft is how long until an idle agent's browser scales down.
func browserIdleLeft(agent *skquadv1.Agent, cfg BrowserConfig, since, now time.Time) time.Duration {
	timeout := idleTimeout(agent)
	if timeout <= 0 {
		return 0
	}
	if cfg.IdleCap > 0 && timeout > cfg.IdleCap {
		timeout = cfg.IdleCap
	}
	return timeout - now.Sub(since)
}

// browserIdleStart is when the agent's browser idle timer started: zero
// while the agent is desired active; otherwise the Deployment annotation,
// then status, then now.
func browserIdleStart(agent *skquadv1.Agent, dep *appsv1.Deployment, now time.Time) time.Time {
	if agent.Spec.DesiredActive {
		return time.Time{}
	}
	if dep != nil {
		if raw := dep.Annotations[annBrowserIdleSince]; raw != "" {
			if t, err := time.Parse(time.RFC3339, raw); err == nil {
				return t
			}
		}
	}
	if since := browserIdleSince(agent); !since.IsZero() {
		return since
	}
	return now
}

// setBrowserIdleSince puts the idle start on the in-memory status, where
// browserReplicas and browserStatus read it.
func setBrowserIdleSince(agent *skquadv1.Agent, since time.Time) {
	if since.IsZero() {
		if agent.Status.Browser != nil {
			agent.Status.Browser.IdleSince = nil
		}
		return
	}
	if agent.Status.Browser == nil {
		agent.Status.Browser = &skquadv1.AgentBrowserStatus{}
	}
	t := metav1.NewTime(since)
	agent.Status.Browser.IdleSince = &t
}

func browserIdleSince(agent *skquadv1.Agent) time.Time {
	if agent.Status.Browser == nil || agent.Status.Browser.IdleSince == nil {
		return time.Time{}
	}
	return agent.Status.Browser.IdleSince.Time
}

// runningSquadBrowsers counts the squad's other running browsers in
// namespace, where the mode puts them.
func (r *AgentReconciler) runningSquadBrowsers(ctx context.Context, agent *skquadv1.Agent, namespace string) (int, error) {
	// Uncached: two agents of one squad reconciled back to back must not
	// both pass the cap on a cache that has not seen the first scale-up.
	var reader client.Reader = r.Client
	if r.APIReader != nil {
		reader = r.APIReader
	}
	var deps appsv1.DeploymentList
	if err := reader.List(ctx, &deps, client.InNamespace(namespace), client.MatchingLabels{
		LabelBrowserMode: browserModePerAgent,
		labelSquadID:     agent.Spec.SquadID,
	}); err != nil {
		return 0, err
	}
	running := 0
	for i := range deps.Items {
		d := &deps.Items[i]
		if d.Labels[LabelAgentID] == agent.Spec.AgentID {
			continue
		}
		if d.Spec.Replicas != nil && *d.Spec.Replicas > 0 {
			running++
		}
	}
	return running, nil
}

func (r *AgentReconciler) scaleBrowserToZero(ctx context.Context, dep *appsv1.Deployment) error {
	if dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0 {
		return nil
	}
	patch := client.MergeFrom(dep.DeepCopy())
	zero := int32(0)
	dep.Spec.Replicas = &zero
	return r.Patch(ctx, dep, patch)
}

// applyBrowserSecret writes the token Secret with server-side apply: no
// read of the Secret, ever (ADR-0009 posture).
func (r *AgentReconciler) applyBrowserSecret(ctx context.Context, agent *skquadv1.Agent, namespace, name string) error {
	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    browserDeploymentLabels(agent),
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{browserTokenKey: []byte(BrowserPodToken(r.Browser.Key, agent.Spec.AgentID))},
	}
	return r.Patch(ctx, secret, client.Apply, client.FieldOwner(browserFieldOwner), client.ForceOwnership) //nolint:staticcheck // typed SSA keeps this file dependency-free
}

// applyBrowserService forces the whole spec on every pass: a pre-existing
// or tampered Service must not redirect the pod token.
func (r *AgentReconciler) applyBrowserService(ctx context.Context, agent *skquadv1.Agent, namespace, name string) error {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Labels = browserDeploymentLabels(agent)
		svc.Spec.Type = corev1.ServiceTypeClusterIP
		svc.Spec.ExternalName = ""
		svc.Spec.ExternalIPs = nil
		svc.Spec.LoadBalancerSourceRanges = nil
		svc.Spec.Selector = browserPodLabels(agent.Spec.AgentID)
		svc.Spec.Ports = []corev1.ServicePort{{
			Name:       "http",
			Port:       r.Browser.Port,
			TargetPort: intstr.FromString("http"),
			Protocol:   corev1.ProtocolTCP,
		}}
		return nil
	})
	return err
}

// applyBrowserDeploymentSpec builds the per-agent browser Deployment. The
// pod copies the shared browser-service hardening exactly (PSA restricted);
// browser_test.go asserts every field.
func (r *AgentReconciler) applyBrowserDeploymentSpec(agent *skquadv1.Agent, dep *appsv1.Deployment, replicas int32, now time.Time) {
	cfg := r.Browser
	podLabels := browserPodLabels(agent.Spec.AgentID)
	previous := int32(0)
	if dep.Spec.Replicas != nil {
		previous = *dep.Spec.Replicas
	}
	dep.Labels = browserDeploymentLabels(agent)
	dep.Spec.Replicas = &replicas
	dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: podLabels}
	dep.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	history := int32(1)
	dep.Spec.RevisionHistoryLimit = &history
	deadline := browserProgressDeadline
	dep.Spec.ProgressDeadlineSeconds = &deadline

	tmpl := &dep.Spec.Template
	tmpl.Labels = browserTemplateLabels(podLabels)
	tmpl.Annotations = browserTemplateAnnotations(agent, cfg, tmpl.Annotations, replicas, previous, now)

	spec := &tmpl.Spec
	f := false
	t := true
	uid := int64(1000)
	spec.AutomountServiceAccountToken = &f
	spec.EnableServiceLinks = &f
	spec.SecurityContext = &corev1.PodSecurityContext{
		RunAsNonRoot:   &t,
		RunAsUser:      &uid,
		RunAsGroup:     &uid,
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
	spec.NodeSelector = cfg.NodeSelector
	spec.Tolerations = cfg.Tolerations
	spec.PriorityClassName = cfg.PriorityClassName
	if cfg.RuntimeClassName != "" {
		rc := cfg.RuntimeClassName
		spec.RuntimeClassName = &rc
	} else {
		spec.RuntimeClassName = nil
	}
	containerSC := func() *corev1.SecurityContext {
		return &corev1.SecurityContext{
			AllowPrivilegeEscalation: &f,
			ReadOnlyRootFilesystem:   &t,
			RunAsNonRoot:             &t,
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		}
	}
	env := []corev1.EnvVar{
		{Name: "NODE_ENV", Value: "production"},
		{Name: "PORT", Value: fmt.Sprint(cfg.Port)},
		{Name: "POOL_SIZE", Value: "1"},
		{Name: "BROWSER_POOL_WARM", Value: "0"},
		{Name: "BROWSER_AGENT_ID", Value: agent.Spec.AgentID},
		{Name: "BROWSER_PROXY", Value: cfg.SharedProxyURL},
		{Name: "HOME", Value: "/tmp"},
		{Name: "BROWSER_INTERNAL_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: dep.Name},
			Key:                  browserTokenKey,
		}}},
	}
	if cfg.BrowserExecutable != "" {
		env = append(env, corev1.EnvVar{Name: "BROWSER_EXECUTABLE", Value: cfg.BrowserExecutable})
	}
	httpProbe := func(period int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler:     corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("http")}},
			PeriodSeconds:    period,
			TimeoutSeconds:   3,
			FailureThreshold: 3,
		}
	}
	spec.Containers = []corev1.Container{
		{
			Name:            browserContainerName,
			Image:           cfg.ServiceImage,
			ImagePullPolicy: cfg.PullPolicy,
			Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: cfg.Port, Protocol: corev1.ProtocolTCP}},
			Env:             env,
			SecurityContext: containerSC(),
			ReadinessProbe:  httpProbe(10),
			LivenessProbe:   httpProbe(15),
			VolumeMounts: []corev1.VolumeMount{
				{Name: "tmp", MountPath: "/tmp"},
				{Name: "shm", MountPath: "/dev/shm"},
			},
			Resources: cfg.Resources,
		},
	}
	shm := resource.MustParse("512Mi")
	spec.Volumes = []corev1.Volume{
		{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "shm", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &shm}}},
	}
}

// browserTemplateAnnotations sets the annotations that recreate the pod:
//   - the K fingerprint (key rotation);
//   - the epoch (chat reset);
//   - the incarnation: reset when the browser starts from zero, and bumped
//     when the pod is older than MaxLifetime and the agent is idle, or older
//     than twice MaxLifetime regardless (§3.6).
func browserTemplateAnnotations(agent *skquadv1.Agent, cfg BrowserConfig, existing map[string]string, replicas, previousReplicas int32, now time.Time) map[string]string {
	out := map[string]string{}
	for k, v := range existing {
		out[k] = v
	}
	out[annBrowserKeyFingerprint] = browserKeyFingerprint(cfg.Key)
	if agent.Spec.Browser != nil && agent.Spec.Browser.Epoch != "" {
		out[annBrowserEpoch] = agent.Spec.Browser.Epoch
	} else {
		delete(out, annBrowserEpoch)
	}
	stamp := now.UTC().Format(time.RFC3339)
	started, err := time.Parse(time.RFC3339, out[annBrowserIncarnation])
	switch {
	case err != nil:
		out[annBrowserIncarnation] = stamp
	case previousReplicas == 0 && replicas > 0:
		// Starting from zero: a new pod anyway, restart the lifetime clock.
		out[annBrowserIncarnation] = stamp
	case cfg.MaxLifetime > 0 && replicas > 0:
		age := now.Sub(started)
		if age >= 2*cfg.MaxLifetime || (age >= cfg.MaxLifetime && !agent.Spec.DesiredActive) {
			out[annBrowserIncarnation] = stamp
		}
	}
	return out
}

// observeBrowser derives status.browser from the Deployment and, while it
// is not online, from its pods (uncached reads: pods have no watch).
func (r *AgentReconciler) observeBrowser(ctx context.Context, agent *skquadv1.Agent, dep *appsv1.Deployment, replicas int32) (browserResult, error) {
	if replicas == 0 {
		return browserResult{status: browserStatus(skquadv1.BrowserPhaseAsleep, "", false, agent), requeue: browserStatusRefresh}, nil
	}
	if reason, failed := deploymentFailure(dep); failed {
		podReason, err := r.browserPodWaitingReason(ctx, agent, dep.Namespace)
		if err == nil && podReason != "" {
			reason = podReason
		}
		if reason == browserReasonDeadline {
			// Past the progress deadline with no pod failure reason: a slow
			// first image pull, or a pod still Pending. Not a crash loop.
			return browserResult{status: browserStatus(skquadv1.BrowserPhaseStarting, "", false, agent), requeue: browserStartingRequeue}, nil
		}
		return browserResult{status: browserStatus(skquadv1.BrowserPhaseError, reason, false, agent), requeue: browserStatusRefresh}, nil
	}
	if browserDeploymentOnline(dep) {
		return browserResult{status: browserStatus(skquadv1.BrowserPhaseOnline, "", true, agent), requeue: browserStatusRefresh}, nil
	}
	podReason, err := r.browserPodWaitingReason(ctx, agent, dep.Namespace)
	if err != nil {
		return browserResult{}, err
	}
	if podReason != "" {
		return browserResult{status: browserStatus(skquadv1.BrowserPhaseError, podReason, false, agent), requeue: browserStartingRequeue}, nil
	}
	return browserResult{status: browserStatus(skquadv1.BrowserPhaseStarting, "", false, agent), requeue: browserStartingRequeue}, nil
}

// browserDeploymentOnline: a ready replica that runs the current spec.
func browserDeploymentOnline(dep *appsv1.Deployment) bool {
	return dep.Status.ObservedGeneration >= dep.Generation &&
		dep.Status.ReadyReplicas >= 1 &&
		dep.Status.UpdatedReplicas >= 1
}

// browserReasonDeadline is internal: the progress deadline passed. The
// status shows the pod's waiting reason, or starting without one.
const browserReasonDeadline = "deadline"

// deploymentFailure maps Deployment conditions to a fixed reason code.
func deploymentFailure(dep *appsv1.Deployment) (string, bool) {
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue {
			msg := strings.ToLower(c.Message)
			switch {
			case strings.Contains(msg, "exceeded quota"):
				return "quota", true
			case strings.Contains(msg, "forbidden"):
				return "config", true
			default:
				return "unknown", true
			}
		}
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			return browserReasonDeadline, true
		}
	}
	return "", false
}

// browserPodWaitingReason lists the agent's browser pods in namespace
// (uncached; a Role in the browser namespace, or the squad binding, allows
// get/list) and maps a container waiting reason to a fixed code.
func (r *AgentReconciler) browserPodWaitingReason(ctx context.Context, agent *skquadv1.Agent, namespace string) (string, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(namespace), client.MatchingLabels{
		LabelBrowserAgentID: agent.Spec.AgentID,
		LabelBrowserMode:    browserModePerAgent,
	}); err != nil {
		return "", err
	}
	reasons := []string{}
	for i := range pods.Items {
		for _, cs := range pods.Items[i].Status.ContainerStatuses {
			if cs.State.Waiting == nil {
				continue
			}
			switch cs.State.Waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
				reasons = append(reasons, "image")
			case "CrashLoopBackOff":
				reasons = append(reasons, "crashloop")
			case "CreateContainerConfigError", "CreateContainerError":
				reasons = append(reasons, "config")
			}
		}
	}
	if len(reasons) == 0 {
		return "", nil
	}
	sort.Strings(reasons)
	return reasons[0], nil
}

// browserStatus builds status.browser, keeping the browser's own idle
// timer: set when the agent stops being desired active, cleared when it
// becomes active. Leases do not touch it.
func browserStatus(phase, reason string, ready bool, agent *skquadv1.Agent) *skquadv1.AgentBrowserStatus {
	now := metav1.NewTime(time.Now().UTC())
	st := &skquadv1.AgentBrowserStatus{Phase: phase, Reason: reason, Ready: ready, ObservedAt: &now}
	if !agent.Spec.DesiredActive {
		if prev := browserIdleSince(agent); !prev.IsZero() {
			t := metav1.NewTime(prev)
			st.IdleSince = &t
		} else {
			st.IdleSince = &now
		}
	}
	return st
}

// applyBrowserStatus copies the browser result into the agent status and a
// BrowserReady condition (removed when the agent has no browser).
func applyBrowserStatus(agent *skquadv1.Agent, res browserResult) {
	agent.Status.Browser = res.status
	if res.status == nil {
		removeCondition(&agent.Status.Conditions, "BrowserReady")
		return
	}
	cond := metav1.ConditionFalse
	if res.status.Ready {
		cond = metav1.ConditionTrue
	}
	reason := res.status.Phase
	if res.status.Reason != "" {
		reason = res.status.Phase + "_" + res.status.Reason
	}
	setCondition(&agent.Status.Conditions, metav1.Condition{
		Type:               "BrowserReady",
		Status:             cond,
		Reason:             conditionReason(reason),
		Message:            "per-agent browser pod",
		ObservedGeneration: agent.Generation,
	})
}

// conditionReason makes a CamelCase condition reason ("Error_quota" ->
// "ErrorQuota"); reasons must match ^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$.
func conditionReason(s string) string {
	parts := strings.Split(s, "_")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "")
}

func removeCondition(conditions *[]metav1.Condition, condType string) {
	out := (*conditions)[:0]
	for _, c := range *conditions {
		if c.Type != condType {
			out = append(out, c)
		}
	}
	*conditions = out
}

// minRequeue merges a browser requeue into the agent's result.
func minRequeue(a, b time.Duration) time.Duration {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

package controller

// ADR-0029 D5 and D6: agent egress through the shared http-proxy.
//
// With SKQUAD_AGENT_EGRESS_PROXY_URL set (chart agentEgress.enabled), the
// agent pods of a squad whose spec.operatingModel.egress.hosts is not empty
// get HTTPS_PROXY/HTTP_PROXY (and the lower-case twins) pointing at the
// proxy, and NO_PROXY made of DNS suffixes and the platform's host names,
// so the runtime's own calls never go through the proxy. The squad
// namespace gets allow-http-proxy-egress, which lets its agent pods reach
// the proxy pods on the proxy port. A squad with no hosts gets neither, so
// nothing changes for it. With the setting unset, no agent gets either.
//
// The PublicEgressGrant condition marks a squad whose direct CIDR grants
// include a range outside the private ones; the operator still renders it
// for now, and the message names the release that stops (ADR-0029 D6).

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

const (
	// EnvAgentEgressProxyURL is the shared proxy Service URL
	// (http://host:port). Unset: agent egress through the proxy is off.
	EnvAgentEgressProxyURL = "SKQUAD_AGENT_EGRESS_PROXY_URL"
	// EnvAgentEgressProxyNamespace is the proxy pods' namespace.
	EnvAgentEgressProxyNamespace = "SKQUAD_AGENT_EGRESS_PROXY_NAMESPACE"
	// EnvAgentEgressProxyPodLabels is a JSON object of labels that select
	// the proxy pods.
	EnvAgentEgressProxyPodLabels = "SKQUAD_AGENT_EGRESS_PROXY_POD_LABELS"
	// EnvPublicEgressGrantRemovalRelease names the release that stops
	// rendering public CIDR grants; empty reads "a later release".
	EnvPublicEgressGrantRemovalRelease = "SKQUAD_PUBLIC_EGRESS_GRANT_REMOVAL_RELEASE"

	httpProxyEgressPolicyName = "allow-http-proxy-egress"
	// ConditionPublicEgressGrant is the Squad condition for public grants.
	ConditionPublicEgressGrant = "PublicEgressGrant"

	// agentNoProxySuffixes keep cluster-internal names off the proxy. DNS
	// suffixes and names only: tools disagree on CIDRs in NO_PROXY.
	agentNoProxySuffixes = ".svc,.cluster.local,localhost"
)

// AgentEgressConfig is the operator's agent egress setting.
type AgentEgressConfig struct {
	// ProxyURL is the canonical http://host:port; empty means off.
	ProxyURL  string
	Port      int32
	Namespace string
	PodLabels map[string]string
	// RemovalRelease names the release that stops rendering public CIDR
	// grants (may be empty, independent of ProxyURL).
	RemovalRelease string
	// toolGatewayURL is the gateway URL agents get, for NO_PROXY.
	toolGatewayURL string
}

// Enabled reports whether agent egress through the proxy is on.
func (c AgentEgressConfig) Enabled() bool { return c.ProxyURL != "" }

// AgentEgressConfigFromEnv reads the setting. Any invalid value returns
// a config with egress off and the reason, so the operator keeps running
// and no agent is pointed at a proxy it cannot reach.
func AgentEgressConfigFromEnv(getenv func(string) string) (AgentEgressConfig, error) {
	cfg := AgentEgressConfig{
		RemovalRelease: strings.TrimSpace(getenv(EnvPublicEgressGrantRemovalRelease)),
		toolGatewayURL: strings.TrimSpace(getenv("SKQUAD_TOOL_GATEWAY_URL")),
	}
	raw := strings.TrimSpace(getenv(EnvAgentEgressProxyURL))
	if raw == "" {
		return cfg, nil
	}
	canonical, err := canonicalSharedProxyURL(raw)
	if err != nil {
		return cfg, fmt.Errorf("%s: %w", EnvAgentEgressProxyURL, err)
	}
	u, _ := url.Parse(canonical)
	// canonicalSharedProxyURL checked the port is 1..65535.
	port, err := strconv.ParseInt(u.Port(), 10, 32)
	if err != nil {
		return cfg, fmt.Errorf("%s: invalid port", EnvAgentEgressProxyURL)
	}
	namespace := strings.TrimSpace(getenv(EnvAgentEgressProxyNamespace))
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		return cfg, fmt.Errorf("%s %q is not a namespace name", EnvAgentEgressProxyNamespace, namespace)
	}
	labels := map[string]string{}
	if err := json.Unmarshal([]byte(getenv(EnvAgentEgressProxyPodLabels)), &labels); err != nil || len(labels) == 0 {
		return cfg, fmt.Errorf("%s must be a non-empty JSON object of labels", EnvAgentEgressProxyPodLabels)
	}
	for k, v := range labels {
		if len(validation.IsQualifiedName(k)) > 0 || len(validation.IsValidLabelValue(v)) > 0 {
			return cfg, fmt.Errorf("%s: invalid label %q=%q", EnvAgentEgressProxyPodLabels, k, v)
		}
	}
	cfg.ProxyURL, cfg.Port, cfg.Namespace, cfg.PodLabels = canonical, int32(port), namespace, labels
	return cfg, nil
}

// AgentEgressConfigFromProcessEnv is AgentEgressConfigFromEnv on os.Getenv.
func AgentEgressConfigFromProcessEnv() (AgentEgressConfig, error) {
	return AgentEgressConfigFromEnv(os.Getenv)
}

// squadEgressHosts returns spec.operatingModel.egress.hosts, as the proxy
// reads it. A malformed model has no hosts (the proxy then allows none).
func squadEgressHosts(squad *skquadv1.Squad) []string {
	if squad == nil || len(squad.Spec.OperatingModel.Raw) == 0 {
		return nil
	}
	var model struct {
		Egress struct {
			Hosts []string `json:"hosts"`
		} `json:"egress"`
	}
	if json.Unmarshal(squad.Spec.OperatingModel.Raw, &model) != nil {
		return nil
	}
	hosts := make([]string, 0, len(model.Egress.Hosts))
	for _, h := range model.Egress.Hosts {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// squadUsesProxy reports whether the squad's agents go through the proxy.
func (c AgentEgressConfig) squadUsesProxy(squad *skquadv1.Squad) bool {
	return c.Enabled() && len(squadEgressHosts(squad)) > 0
}

// agentProxyEnv is the proxy env for an agent pod of a squad that uses
// the proxy.
func (c AgentEgressConfig) agentProxyEnv(agent *skquadv1.Agent) []corev1.EnvVar {
	noProxy := strings.Split(agentNoProxySuffixes, ",")
	for _, raw := range []string{agent.Spec.ControlPlaneURL, agent.Spec.LLMGatewayURL, c.toolGatewayURL} {
		if host := urlHost(raw); host != "" && !slices.Contains(noProxy, host) {
			noProxy = append(noProxy, host)
		}
	}
	joined := strings.Join(noProxy, ",")
	return []corev1.EnvVar{
		{Name: "HTTPS_PROXY", Value: c.ProxyURL},
		{Name: "HTTP_PROXY", Value: c.ProxyURL},
		{Name: "https_proxy", Value: c.ProxyURL},
		{Name: "http_proxy", Value: c.ProxyURL},
		{Name: "NO_PROXY", Value: joined},
		{Name: "no_proxy", Value: joined},
	}
}

func urlHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// ensureHTTPProxyEgressNetworkPolicy lets the squad's agent pods reach the
// proxy pods when the squad uses the proxy, and removes the policy
// otherwise.
func (r *SquadReconciler) ensureHTTPProxyEgressNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: httpProxyEgressPolicyName, Namespace: namespace},
	}
	if !r.Egress.squadUsesProxy(squad) {
		return deleteIfExists(ctx, r.Client, policy)
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		policy.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: agentPodSelector(),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": r.Egress.Namespace,
					}},
					PodSelector: &metav1.LabelSelector{MatchLabels: r.Egress.PodLabels},
				}},
				Ports: []networkingv1.NetworkPolicyPort{networkPolicyPort(corev1.ProtocolTCP, int(r.Egress.Port))},
			}},
		}
		return nil
	})
	return err
}

// egressPrivateRanges are the ranges a direct grant may lie within
// without the PublicEgressGrant condition (the control plane's check).
var egressPrivateRanges = func() []*net.IPNet {
	out := []*net.IPNet{}
	for _, c := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// publicEgressGrants returns the squad's grants that are not wholly
// inside a private range.
func publicEgressGrants(squad *skquadv1.Squad) []string {
	grants, err := parseGrantedEgress(squad)
	if err != nil {
		return nil
	}
	var public []string
	for _, g := range grants {
		_, n, err := net.ParseCIDR(g.CIDR)
		if err != nil {
			continue
		}
		if !slices.ContainsFunc(egressPrivateRanges, func(r *net.IPNet) bool { return cidrWithin(n, r) }) {
			public = append(public, g.CIDR)
		}
	}
	return public
}

func cidrWithin(n, r *net.IPNet) bool {
	if !r.Contains(n.IP) {
		return false
	}
	nOnes, nBits := n.Mask.Size()
	rOnes, rBits := r.Mask.Size()
	return nBits == rBits && nOnes >= rOnes
}

// publicEgressGrantCondition is the condition for the squad's grants.
func (c AgentEgressConfig) publicEgressGrantCondition(squad *skquadv1.Squad) metav1.Condition {
	public := publicEgressGrants(squad)
	if len(public) == 0 {
		return metav1.Condition{
			Type: ConditionPublicEgressGrant, Status: metav1.ConditionFalse, Reason: "NoPublicGrants",
			Message: "every direct egress grant is inside a private range", ObservedGeneration: squad.Generation,
		}
	}
	release := "a later release"
	if c.RemovalRelease != "" {
		release = "release " + c.RemovalRelease
	}
	return metav1.Condition{
		Type: ConditionPublicEgressGrant, Status: metav1.ConditionTrue, Reason: "PublicGrantRendered",
		Message: fmt.Sprintf("direct egress grants to public ranges (%s) still work but stop being rendered in %s (ADR-0029 D6): move this traffic to the squad's host list",
			strings.Join(public, ", "), release),
		ObservedGeneration: squad.Generation,
	}
}

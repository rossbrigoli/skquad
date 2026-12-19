package controller

// Per-agent browser pods in squad namespaces (ADR-0030). With
// BrowserConfig.InSquadNamespace the operator runs each agent's browser
// in its squad namespace. The squad reconciler then adds, per squad
// namespace:
//
//   - allow-browser-ingress (D3): browser pods accept connections only
//     from the tool gateway, on the browser port;
//   - allow-browser-proxy-egress (D3): browser pods reach the shared
//     http-proxy (DNS comes from allow-dns-egress), and nothing else;
//   - a RoleBinding that gives the operator the chart's
//     skquad-operator-squad-browser ClusterRole there: get/list/create/
//     update/patch/delete on Services and get/list on Pods, which the
//     operator holds nowhere else but the browser namespace. The operator
//     holds only bind on that ClusterRole, by name. In browser mode the
//     binding stays only while a per-agent browser Deployment is left in
//     the namespace, so a switch back can still remove it;
//   - room in the squad quota for the squad's browsers (D4).
//
// Browser pods are selected by their role label (D2), which only the
// operator sets.

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
)

const (
	browserIngressPolicyName     = "allow-browser-ingress"
	browserProxyEgressPolicyName = "allow-browser-proxy-egress"
	// operatorBrowserClusterRole is installed by the chart
	// (operator-rbac.yaml); the operator holds get+bind on it by name.
	operatorBrowserClusterRole = "skquad-operator-squad-browser"
	operatorBrowserBinding     = "skquad-operator-squad-browser"
	toolGatewayComponent       = "tool-gateway"
)

// browserPodSelector selects browser pods by their role label (ADR-0030 D2).
func browserPodSelector() metav1.LabelSelector {
	return metav1.LabelSelector{MatchLabels: map[string]string{labelComponent: browserComponent}}
}

// browsersInSquads reports whether browser pods run in squad namespaces
// and the policies for them can be built.
func (r *SquadReconciler) browsersInSquads() bool {
	return r.Browser.Namespace != "" && r.Browser.InSquadNamespace
}

// ensureBrowserIngressNetworkPolicy lets only the tool gateway reach the
// browser pods, on their named http port; removed in browser mode.
func (r *SquadReconciler) ensureBrowserIngressNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	policy := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: browserIngressPolicyName, Namespace: namespace}}
	if !r.browsersInSquads() {
		return deleteIfExists(ctx, r.Client, policy)
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		policy.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: browserPodSelector(),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": squad.Namespace,
					}},
					PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
						labelComponent: toolGatewayComponent,
					}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{networkPolicyNamedPort(corev1.ProtocolTCP, "http")},
			}},
		}
		return nil
	})
	return err
}

// ensureBrowserProxyEgressNetworkPolicy lets browser pods reach the shared
// http-proxy pods; removed in browser mode, and when the proxy is not
// configured (per-agent create is then disabled too).
func (r *SquadReconciler) ensureBrowserProxyEgressNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	policy := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: browserProxyEgressPolicyName, Namespace: namespace}}
	port, ok := sharedProxyPort(r.Browser.SharedProxyURL)
	if !r.browsersInSquads() || r.Browser.ProxyNamespace == "" || len(r.Browser.ProxyPodLabels) == 0 || !ok {
		return deleteIfExists(ctx, r.Client, policy)
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		policy.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: browserPodSelector(),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": r.Browser.ProxyNamespace,
					}},
					PodSelector: &metav1.LabelSelector{MatchLabels: r.Browser.ProxyPodLabels},
				}},
				Ports: []networkingv1.NetworkPolicyPort{networkPolicyPort(corev1.ProtocolTCP, port)},
			}},
		}
		return nil
	})
	return err
}

// sharedProxyPort is the port of a canonical shared proxy URL.
func sharedProxyPort(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return 0, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}

// ensureOperatorBrowserRBAC binds the operator to the browser ClusterRole
// in the squad namespace while browsers live there, or while a per-agent
// browser Deployment is left there; otherwise it removes the binding.
func (r *SquadReconciler) ensureOperatorBrowserRBAC(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	binding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: operatorBrowserBinding, Namespace: namespace}}
	need, err := r.operatorNeedsBrowserRights(ctx, namespace)
	if err != nil {
		return err
	}
	if !need {
		return deleteIfExists(ctx, r.Client, binding)
	}
	if err := r.Get(ctx, client.ObjectKey{Name: operatorBrowserClusterRole}, &rbacv1.ClusterRole{}); err != nil {
		return fmt.Errorf("ClusterRole %s (installed by the chart): %w", operatorBrowserClusterRole, err)
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, binding, func() error {
		ensureSquadLabels(&binding.Labels, squad)
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: operatorBrowserClusterRole}
		binding.Subjects = []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      r.operatorServiceAccountName(),
			Namespace: squad.Namespace,
		}}
		return nil
	})
	return err
}

// operatorNeedsBrowserRights: browsers live in squad namespaces, or a
// per-agent browser Deployment is still in this one (a cached list).
func (r *SquadReconciler) operatorNeedsBrowserRights(ctx context.Context, namespace string) (bool, error) {
	if r.Browser.Namespace == "" {
		return false, nil
	}
	if r.Browser.InSquadNamespace {
		return true, nil
	}
	var deps appsv1.DeploymentList
	if err := r.List(ctx, &deps, client.InNamespace(namespace), client.MatchingLabels{
		LabelBrowserMode: browserModePerAgent,
		labelManagedBy:   managedBy,
	}); err != nil {
		return false, err
	}
	return len(deps.Items) > 0, nil
}

func (r *SquadReconciler) operatorServiceAccountName() string {
	if r.OperatorServiceAccountName != "" {
		return r.OperatorServiceAccountName
	}
	return "skquad-operator"
}

// squadQuotaHard is the squad quota: the defaults, plus with browsers in
// squad namespaces room for MaxPerSquad browser pods at their requests and
// limits (ADR-0030 D4). With no cap (MaxPerSquad 0) no room is added.
func (r *SquadReconciler) squadQuotaHard() corev1.ResourceList {
	hard := corev1.ResourceList{
		corev1.ResourcePods:           resource.MustParse(defaultSquadPodQuota),
		corev1.ResourceRequestsCPU:    resource.MustParse(defaultSquadCPURequests),
		corev1.ResourceRequestsMemory: resource.MustParse(defaultSquadMemoryRequest),
		corev1.ResourceLimitsCPU:      resource.MustParse(defaultSquadCPULimits),
		corev1.ResourceLimitsMemory:   resource.MustParse(defaultSquadMemoryLimits),
	}
	n := int64(r.Browser.MaxPerSquad)
	if !r.browsersInSquads() || !r.Browser.Enabled || n <= 0 {
		return hard
	}
	addTimes := func(key corev1.ResourceName, per resource.Quantity, ok bool) {
		if !ok || per.IsZero() {
			return
		}
		total := hard[key]
		for i := int64(0); i < n; i++ {
			total.Add(per)
		}
		hard[key] = total
	}
	res := r.Browser.Resources
	pods := hard[corev1.ResourcePods]
	pods.Add(*resource.NewQuantity(n, resource.DecimalSI))
	hard[corev1.ResourcePods] = pods
	req, ok := res.Requests[corev1.ResourceCPU]
	addTimes(corev1.ResourceRequestsCPU, req, ok)
	req, ok = res.Requests[corev1.ResourceMemory]
	addTimes(corev1.ResourceRequestsMemory, req, ok)
	lim, ok := res.Limits[corev1.ResourceCPU]
	addTimes(corev1.ResourceLimitsCPU, lim, ok)
	lim, ok = res.Limits[corev1.ResourceMemory]
	addTimes(corev1.ResourceLimitsMemory, lim, ok)
	return hard
}

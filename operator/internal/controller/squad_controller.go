// Package controller contains skquad Kubernetes reconcilers.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
)

const (
	managedBy                 = "skquad-operator"
	squadFinalizer            = "skquad.io/squad-cleanup"
	agentServiceAccountName   = "skquad-agent"
	apiSecretWriterRoleName   = "skquad-api-agent-secret-writer" // #nosec G101 -- K8s Role name, not a credential
	apiSecretWriterBinding    = "skquad-api-agent-secret-writer" // #nosec G101 -- K8s RoleBinding name, not a credential
	apiWorkspaceExecRoleName  = apiWorkspaceExecName             // legacy per-namespace Role (S-415 deletes it)
	apiWorkspaceExecBinding   = apiWorkspaceExecName
	defaultDenyPolicyName     = "default-deny"
	dnsEgressPolicyName       = "allow-dns-egress"
	platformEgressPolicyName  = "allow-skquad-platform-egress"
	grantedEgressPolicyName   = "allow-granted-egress"
	defaultSquadQuotaName     = "skquad-squad-quota"
	defaultSquadPodQuota      = "20"
	defaultSquadCPURequests   = "4"
	defaultSquadMemoryRequest = "8Gi"
	defaultSquadCPULimits     = "8"
	defaultSquadMemoryLimits  = "16Gi"
)

// S-415: the chart-installed ClusterRole the workspace-exec binding refers
// to. The operator holds only get+bind on it.
const apiWorkspaceExecClusterRole = apiWorkspaceExecName

// apiWorkspaceExecName names the workspace-exec ClusterRole, the RoleBinding
// to it in each squad namespace, and the legacy per-namespace Role.
const apiWorkspaceExecName = "skquad-api-agent-workspace-exec" // #nosec G101 -- K8s RBAC object name, not a credential

// SquadReconciler reconciles Squad resources into isolated Kubernetes
// namespaces.
type SquadReconciler struct {
	client.Client
	Scheme                      *runtime.Scheme
	APIServerServiceAccountName string
	// Egress (ADR-0029) is the agent egress setting: the proxy policy for
	// squads with hosts, and the PublicEgressGrant condition's release.
	Egress AgentEgressConfig
	// Browser (ADR-0030) is the per-agent browser config: with
	// InSquadNamespace, browser policies, the operator's browser binding
	// and quota room in each squad namespace.
	Browser BrowserConfig
	// OperatorServiceAccountName is the operator's own ServiceAccount (in
	// the Squad resource's namespace), the subject of the browser binding.
	OperatorServiceAccountName string
}

// Reconcile ensures the squad namespace exists and records basic status.
func (r *SquadReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var squad skquadv1.Squad
	if err := r.Get(ctx, req.NamespacedName, &squad); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !squad.ObjectMeta.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &squad)
	}
	if controllerutil.AddFinalizer(&squad, squadFinalizer) {
		if err := r.Update(ctx, &squad); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	namespaceName := SquadNamespace(&squad)
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespaceName}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, namespace, func() error {
		ensureSquadLabels(&namespace.Labels, &squad)
		ensureSquadPodSecurityLabels(&namespace.Labels)
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.ensureBaseResources(ctx, &squad, namespaceName); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.markSquadReady(ctx, &squad, namespaceName); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// reconcileDelete handles a Squad that is being deleted: it cleans up the
// managed resources and removes the finalizer.
func (r *SquadReconciler) reconcileDelete(ctx context.Context, squad *skquadv1.Squad) (ctrl.Result, error) {
	if controllerutil.ContainsFinalizer(squad, squadFinalizer) {
		if err := r.cleanupSquad(ctx, squad); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(squad, squadFinalizer)
		if err := r.Update(ctx, squad); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// ensureBaseResources creates or updates all resources the squad namespace
// needs, stopping at the first error.
func (r *SquadReconciler) ensureBaseResources(ctx context.Context, squad *skquadv1.Squad, namespaceName string) error {
	ensureers := []func(context.Context, *skquadv1.Squad, string) error{
		r.ensureAgentServiceAccount,
		r.ensureAPISecretWriterRBAC,
		r.ensureAPIWorkspaceExecRBAC,
		r.ensureDefaultDenyNetworkPolicy,
		r.ensureDNSEgressNetworkPolicy,
		r.ensurePlatformEgressNetworkPolicy,
		r.ensureGrantedEgressNetworkPolicy,
		r.ensureHTTPProxyEgressNetworkPolicy,
		r.ensureBrowserIngressNetworkPolicy,
		r.ensureBrowserProxyEgressNetworkPolicy,
		r.ensureOperatorBrowserRBAC,
		r.ensureResourceQuota,
	}
	for _, ensure := range ensureers {
		if err := ensure(ctx, squad, namespaceName); err != nil {
			return err
		}
	}
	return nil
}

// markSquadReady records the Ready status on the Squad and persists it.
func (r *SquadReconciler) markSquadReady(ctx context.Context, squad *skquadv1.Squad, namespaceName string) error {
	squad.Status.Namespace = namespaceName
	squad.Status.Ready = true
	squad.Status.Phase = "Ready"
	squad.Status.Reason = "BaseResourcesReady"
	squad.Status.UpdatedAt = metav1.Now()
	setCondition(&squad.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionTrue,
		Reason:             "BaseResourcesReady",
		Message:            fmt.Sprintf("Namespace %s base resources are ready", namespaceName),
		ObservedGeneration: squad.Generation,
	})
	setCondition(&squad.Status.Conditions, r.Egress.publicEgressGrantCondition(squad))
	if err := r.Status().Update(ctx, squad); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *SquadReconciler) cleanupSquad(ctx context.Context, squad *skquadv1.Squad) error {
	namespaceName := SquadNamespace(squad)
	for _, obj := range []client.Object{
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: defaultDenyPolicyName, Namespace: namespaceName}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: dnsEgressPolicyName, Namespace: namespaceName}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: platformEgressPolicyName, Namespace: namespaceName}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: grantedEgressPolicyName, Namespace: namespaceName}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: httpProxyEgressPolicyName, Namespace: namespaceName}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: browserIngressPolicyName, Namespace: namespaceName}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: browserProxyEgressPolicyName, Namespace: namespaceName}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: operatorBrowserBinding, Namespace: namespaceName}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: apiSecretWriterBinding, Namespace: namespaceName}},
		&rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: apiSecretWriterRoleName, Namespace: namespaceName}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: apiWorkspaceExecBinding, Namespace: namespaceName}},
		&rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: apiWorkspaceExecRoleName, Namespace: namespaceName}},
		&corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: defaultSquadQuotaName, Namespace: namespaceName}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: agentServiceAccountName, Namespace: namespaceName}},
	} {
		if err := deleteIfExists(ctx, r.Client, obj); err != nil {
			return err
		}
	}
	return deleteIfExists(ctx, r.Client, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespaceName}})
}

func (r *SquadReconciler) ensureAgentServiceAccount(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	serviceAccount := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: agentServiceAccountName, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, serviceAccount, func() error {
		ensureSquadLabels(&serviceAccount.Labels, squad)
		// Agent pods receive credentials via projected Secret volumes and never
		// call the Kubernetes API; the shared agent SA carries no RBAC, so do
		// not even place its token in the pod.
		serviceAccount.AutomountServiceAccountToken = boolPtr(false)
		return nil
	})
	return err
}

func (r *SquadReconciler) ensureAPISecretWriterRBAC(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: apiSecretWriterRoleName, Namespace: namespace},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, role, func() error {
		ensureSquadLabels(&role.Labels, squad)
		role.Rules = []rbacv1.PolicyRule{{
			APIGroups: []string{""},
			Resources: []string{
				"secrets",
			},
			Verbs: []string{
				"get",
				"create",
				"patch",
				"update",
				"delete",
			},
		}}
		return nil
	}); err != nil {
		return err
	}

	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: apiSecretWriterBinding, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, binding, func() error {
		ensureSquadLabels(&binding.Labels, squad)
		binding.RoleRef = rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     apiSecretWriterRoleName,
		}
		binding.Subjects = []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      r.apiServerServiceAccountName(),
			Namespace: squad.Namespace,
		}}
		return nil
	})
	return err
}

// ensureAPIWorkspaceExecRBAC grants the api-server ServiceAccount the
// rights the workspace explorer (S-332) and the Restart Agent button
// (S-162) need INSIDE this squad namespace: find the agent pods by label,
// exec into them, and delete them for a restart. The grant stays
// namespace-scoped on purpose — the control-plane resolves the pod's
// namespace from the Agent CR's status.workloadNamespace, so it never
// needs cluster-wide pod rights.
//
// S-415: the rules live in a ClusterRole the chart installs, and this
// RoleBinding attaches it here only. The operator holds bind on that one
// ClusterRole instead of holding pods/exec itself, which Kubernetes'
// escalation check required while it stamped a Role per namespace.
func (r *SquadReconciler) ensureAPIWorkspaceExecRBAC(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	if err := r.Get(ctx, client.ObjectKey{Name: apiWorkspaceExecClusterRole}, &rbacv1.ClusterRole{}); err != nil {
		return fmt.Errorf("ClusterRole %s (installed by the chart): %w", apiWorkspaceExecClusterRole, err)
	}
	if err := r.dropLegacyWorkspaceExecBinding(ctx, namespace); err != nil {
		return err
	}

	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: apiWorkspaceExecBinding, Namespace: namespace},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, binding, func() error {
		ensureSquadLabels(&binding.Labels, squad)
		binding.RoleRef = workspaceExecRoleRef()
		binding.Subjects = []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      r.apiServerServiceAccountName(),
			Namespace: squad.Namespace,
		}}
		return nil
	}); err != nil {
		return err
	}
	// Nothing refers to the per-namespace Role any more.
	return deleteIfExists(ctx, r.Client, &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: apiWorkspaceExecRoleName, Namespace: namespace},
	})
}

func workspaceExecRoleRef() rbacv1.RoleRef {
	return rbacv1.RoleRef{
		APIGroup: rbacv1.GroupName,
		Kind:     "ClusterRole",
		Name:     apiWorkspaceExecClusterRole,
	}
}

// dropLegacyWorkspaceExecBinding deletes a workspace-exec RoleBinding
// that still refers to the old per-namespace Role. roleRef is immutable,
// so the binding is recreated in the same reconcile pass; the api-server
// loses exec in this namespace for that moment only. An error requeues.
func (r *SquadReconciler) dropLegacyWorkspaceExecBinding(ctx context.Context, namespace string) error {
	var existing rbacv1.RoleBinding
	err := r.Get(ctx, client.ObjectKey{Name: apiWorkspaceExecBinding, Namespace: namespace}, &existing)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if existing.RoleRef == workspaceExecRoleRef() {
		return nil
	}
	ctrl.LoggerFrom(ctx).Info("replacing workspace-exec RoleBinding to refer to the ClusterRole",
		"namespace", namespace,
		"fromKind", existing.RoleRef.Kind, "fromName", existing.RoleRef.Name,
		"toClusterRole", apiWorkspaceExecClusterRole)
	return deleteIfExists(ctx, r.Client, &existing)
}

func (r *SquadReconciler) ensureDefaultDenyNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: defaultDenyPolicyName, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		policy.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{
				networkingv1.PolicyTypeIngress,
				networkingv1.PolicyTypeEgress,
			},
		}
		return nil
	})
	return err
}

func (r *SquadReconciler) ensureDNSEgressNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: dnsEgressPolicyName, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		policy.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{
				networkingv1.PolicyTypeEgress,
			},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							"kubernetes.io/metadata.name": "kube-system",
						},
					},
				}},
				Ports: []networkingv1.NetworkPolicyPort{
					networkPolicyPort(corev1.ProtocolUDP, 53),
					networkPolicyPort(corev1.ProtocolTCP, 53),
				},
			}},
		}
		return nil
	})
	return err
}

func (r *SquadReconciler) ensurePlatformEgressNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: platformEgressPolicyName, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		policy.Spec = networkingv1.NetworkPolicySpec{
			// ADR-0030 D3: only agent pods reach the platform; a
			// browser pod in the namespace gets DNS and the proxy only.
			PodSelector: agentPodSelector(),
			PolicyTypes: []networkingv1.PolicyType{
				networkingv1.PolicyTypeEgress,
			},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							"kubernetes.io/metadata.name": squad.Namespace,
						},
					},
					PodSelector: &metav1.LabelSelector{
						MatchExpressions: []metav1.LabelSelectorRequirement{{
							Key:      "app.kubernetes.io/component",
							Operator: metav1.LabelSelectorOpIn,
							Values: []string{
								"api-server",
								"llm-gateway",
								// TG-1: agent pods may reach the Tool
								// Gateway (governed egress plane,
								// docs/tool-gateway.md §5.4).
								"tool-gateway",
							},
						}},
					},
				}},
				Ports: []networkingv1.NetworkPolicyPort{
					networkPolicyNamedPort(corev1.ProtocolTCP, "http"),
				},
			}},
		}
		return nil
	})
	return err
}

func (r *SquadReconciler) ensureResourceQuota(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	quota := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: defaultSquadQuotaName, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, quota, func() error {
		ensureSquadLabels(&quota.Labels, squad)
		quota.Spec.Hard = r.squadQuotaHard()
		return nil
	})
	return err
}

// ensureGrantedEgressNetworkPolicy renders the per-squad egress allowlist
// declared in operatingModel.egress.allow[] into the allow-granted-egress
// NetworkPolicy. It is fail-closed: an invalid grant aborts reconciliation
// without widening any policy, and an empty allowlist removes the policy so
// only the platform defaults remain.
func (r *SquadReconciler) ensureGrantedEgressNetworkPolicy(ctx context.Context, squad *skquadv1.Squad, namespace string) error {
	grants, err := parseGrantedEgress(squad)
	if err != nil {
		return fmt.Errorf("squad %s: %w", squad.Name, err)
	}
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: grantedEgressPolicyName, Namespace: namespace},
	}
	if len(grants) == 0 {
		return deleteIfExists(ctx, r.Client, policy)
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		ensureSquadLabels(&policy.Labels, squad)
		egress := make([]networkingv1.NetworkPolicyEgressRule, 0, len(grants))
		for _, grant := range grants {
			rule := networkingv1.NetworkPolicyEgressRule{
				To: []networkingv1.NetworkPolicyPeer{{
					IPBlock: &networkingv1.IPBlock{CIDR: grant.CIDR, Except: grant.Except},
				}},
			}
			for _, port := range grant.Ports {
				rule.Ports = append(rule.Ports, networkPolicyPort(corev1.ProtocolTCP, port))
			}
			egress = append(egress, rule)
		}
		policy.Spec = networkingv1.NetworkPolicySpec{
			// ADR-0030 D3: the squad's CIDR grants are for its agents.
			PodSelector: agentPodSelector(),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress:      egress,
		}
		return nil
	})
	return err
}

// parseGrantedEgress extracts and validates the egress allowlist from the
// squad operating model. Absent or empty is not an error; malformed JSON,
// bad CIDRs, or out-of-range ports are.
func parseGrantedEgress(squad *skquadv1.Squad) ([]skquadv1.EgressGrant, error) {
	if len(squad.Spec.OperatingModel.Raw) == 0 {
		return nil, nil
	}
	var model struct {
		Egress *skquadv1.SquadEgress `json:"egress,omitempty"`
	}
	if err := json.Unmarshal(squad.Spec.OperatingModel.Raw, &model); err != nil {
		return nil, fmt.Errorf("invalid operatingModel JSON: %w", err)
	}
	if model.Egress == nil || len(model.Egress.Allow) == 0 {
		return nil, nil
	}
	for i, grant := range model.Egress.Allow {
		if err := validateEgressGrant(i, grant); err != nil {
			return nil, err
		}
	}
	return model.Egress.Allow, nil
}

// validateEgressGrant validates a single egress allow entry: CIDRs, except
// CIDRs, and port ranges.
func validateEgressGrant(i int, grant skquadv1.EgressGrant) error {
	if _, _, err := net.ParseCIDR(grant.CIDR); err != nil {
		return fmt.Errorf("egress.allow[%d]: invalid cidr %q", i, grant.CIDR)
	}
	for _, except := range grant.Except {
		if _, _, err := net.ParseCIDR(except); err != nil {
			return fmt.Errorf("egress.allow[%d]: invalid except cidr %q", i, except)
		}
	}
	for _, port := range grant.Ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("egress.allow[%d]: port %d out of range", i, port)
		}
	}
	return nil
}

func networkPolicyPort(protocol corev1.Protocol, port int) networkingv1.NetworkPolicyPort {
	// Ports are 0-65535; the guard makes the int32 conversion provably safe
	// (gosec G115) and turns a programmer error into a loud failure.
	if port < 0 || port > 65535 {
		panic(fmt.Sprintf("networkPolicyPort: port %d out of range", port))
	}
	return networkingv1.NetworkPolicyPort{
		Protocol: &protocol,
		Port:     &intstr.IntOrString{Type: intstr.Int, IntVal: int32(port)},
	}
}

func networkPolicyNamedPort(protocol corev1.Protocol, port string) networkingv1.NetworkPolicyPort {
	return networkingv1.NetworkPolicyPort{
		Protocol: &protocol,
		Port:     &intstr.IntOrString{Type: intstr.String, StrVal: port},
	}
}

func (r *SquadReconciler) apiServerServiceAccountName() string {
	if r.APIServerServiceAccountName != "" {
		return r.APIServerServiceAccountName
	}
	return "skquad-api-server"
}

func deleteIfExists(ctx context.Context, c client.Client, obj client.Object) error {
	if err := c.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func boolPtr(v bool) *bool { return &v }

func int64Ptr(v int64) *int64 { return &v }

// SetupWithManager registers the Squad controller with a controller-runtime
// manager.
func (r *SquadReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&skquadv1.Squad{}).
		Complete(r)
}

// SquadNamespace returns the namespace reconciled for a Squad.
func SquadNamespace(squad *skquadv1.Squad) string {
	if squad.Spec.Namespace != "" {
		return squad.Spec.Namespace
	}
	if squad.Spec.SquadID != "" {
		return "squad-" + squad.Spec.SquadID
	}
	return "squad-" + squad.Name
}

func setCondition(conditions *[]metav1.Condition, condition metav1.Condition) {
	condition.LastTransitionTime = metav1.Now()
	for i := range *conditions {
		if (*conditions)[i].Type == condition.Type {
			(*conditions)[i] = condition
			return
		}
	}
	*conditions = append(*conditions, condition)
}

// Pod Security Standards labels (ADR-0030 D5). Squad namespaces report
// pods that would break "restricted" (audit log and API warnings) before
// the level is enforced; enforcement is a later step, once the drill shows
// no pod is flagged. An enforce label set by hand is left alone.
const (
	podSecurityAuditLabel = "pod-security.kubernetes.io/audit"
	podSecurityWarnLabel  = "pod-security.kubernetes.io/warn"
	podSecurityRestricted = "restricted"
)

// ensureSquadPodSecurityLabels sets the audit and warn modes. Enforce is
// switched on by an operator change, never by hand on the namespace.
func ensureSquadPodSecurityLabels(labels *map[string]string) {
	if *labels == nil {
		*labels = map[string]string{}
	}
	(*labels)[podSecurityAuditLabel] = podSecurityRestricted
	(*labels)[podSecurityWarnLabel] = podSecurityRestricted
}

func ensureSquadLabels(labels *map[string]string, squad *skquadv1.Squad) {
	if *labels == nil {
		*labels = map[string]string{}
	}
	(*labels)["app.kubernetes.io/managed-by"] = managedBy
	(*labels)["skquad.io/squad-id"] = squad.Spec.SquadID
	(*labels)["skquad.io/squad-resource"] = squad.Name
}

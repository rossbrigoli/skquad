package controller

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
)

// chartOperatorRules reads the operator ClusterRole from the chart. It is
// the first document of the template; dropping the template lines leaves
// plain YAML.
func chartOperatorRules(t *testing.T) []rbacv1.PolicyRule {
	t.Helper()
	raw, err := os.ReadFile("../../../charts/skquad/templates/operator-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc, _, _ := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n---\n")
	lines := slices.DeleteFunc(strings.Split(doc, "\n"), func(l string) bool { return strings.Contains(l, "{{") })
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal([]byte(strings.Join(lines, "\n")), &role); err != nil {
		t.Fatal(err)
	}
	if role.Kind != "ClusterRole" || len(role.Rules) == 0 {
		t.Fatalf("no ClusterRole rules read: %+v", role)
	}
	return role.Rules
}

func allowsDelete(rules []rbacv1.PolicyRule, group, resource, name string) bool {
	return slices.ContainsFunc(rules, func(r rbacv1.PolicyRule) bool {
		return slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource) &&
			slices.Contains(r.Verbs, "delete") &&
			(len(r.ResourceNames) == 0 || slices.Contains(r.ResourceNames, name))
	})
}

// The apiserver checks authorization before existence, so deleting an
// object the chart does not allow answers 403, not 404, and the reconcile
// fails even when there is nothing to delete. Squad cleanup names every
// object the reconciler manages; the chart must allow deleting each one.
func TestChartAllowsSquadCleanup(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, skquadv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	rules := chartOperatorRules(t)
	deleted := 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.DeleteOption) error {
			var group, resource string
			switch obj.(type) {
			case *networkingv1.NetworkPolicy:
				group, resource = networkingv1.GroupName, "networkpolicies"
			case *rbacv1.Role:
				group, resource = rbacv1.GroupName, "roles"
			case *rbacv1.RoleBinding:
				group, resource = rbacv1.GroupName, "rolebindings"
			case *corev1.ResourceQuota:
				resource = "resourcequotas"
			case *corev1.ServiceAccount:
				resource = "serviceaccounts"
			case *corev1.Namespace:
				resource = "namespaces"
			case *corev1.PersistentVolumeClaim:
				resource = "persistentvolumeclaims"
			case *appsv1.Deployment:
				group, resource = appsv1.GroupName, "deployments"
			default:
				t.Errorf("cleanup deletes a %T: add it to this test", obj)
				return nil
			}
			deleted++
			if !allowsDelete(rules, group, resource, obj.GetName()) {
				t.Errorf("the chart's operator ClusterRole does not allow delete %s %q", resource, obj.GetName())
			}
			return nil
		},
	}).Build()

	squad := &skquadv1.Squad{}
	squad.Name, squad.Namespace = "squad-a", "skquad-system"
	if err := (&SquadReconciler{Client: c, Scheme: scheme}).cleanupSquad(context.Background(), squad); err != nil {
		t.Fatal(err)
	}
	if deleted == 0 {
		t.Fatal("cleanup deleted nothing: the test checks nothing")
	}
}

package controller

// ADR-0030 D2: pod roles in a squad namespace come from labels only the
// operator sets. The squad network policies select agent pods by
// agentPodSelector, so an agent pod must match it and a browser pod must
// not, and no pod carries both roles.

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

func selects(t *testing.T, sel metav1.LabelSelector, podLabels map[string]string) bool {
	t.Helper()
	s, err := metav1.LabelSelectorAsSelector(&sel)
	if err != nil {
		t.Fatal(err)
	}
	return s.Matches(labels.Set(podLabels))
}

func TestPodRolesAgentAndBrowserAreDistinct(t *testing.T) {
	t.Parallel()
	agent := &skquadv1.Agent{Spec: skquadv1.AgentSpec{AgentID: "a1", SquadID: "s1"}}
	agentPod := agentLabels(agent)
	browserPod := browserTemplateLabels(browserPodLabels("a1"))

	if !selects(t, agentPodSelector(), agentPod) {
		t.Fatalf("agent pod labels %v do not match the agent pod selector", agentPod)
	}
	if selects(t, agentPodSelector(), browserPod) {
		t.Fatalf("browser pod labels %v match the agent pod selector", browserPod)
	}
	if browserPod[labelComponent] != browserComponent {
		t.Fatalf("browser pod component = %q, want %q", browserPod[labelComponent], browserComponent)
	}
	if _, ok := agentPod[labelComponent]; ok {
		t.Fatalf("agent pod carries the browser role label %s", labelComponent)
	}
	if _, ok := browserPod[LabelAgentID]; ok {
		t.Fatalf("browser pod carries %s; workspace exec selects agent pods by it", LabelAgentID)
	}
	if _, ok := browserPod[agentPodNameLabel]; ok {
		t.Fatalf("browser pod carries %s", agentPodNameLabel)
	}
}

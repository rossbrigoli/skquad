package callers

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func agentPod(ns, name, ip string) Pod {
	return Pod{Namespace: ns, Name: name, IPs: []string{ip}, Labels: map[string]string{
		AgentNameLabel: AgentNameValue, agentIDLabel: "agent-" + name,
	}}
}

func browserPod(ns, name, ip string) Pod {
	return Pod{Namespace: ns, Name: name, IPs: []string{ip}, Labels: map[string]string{
		BrowserCompLabel: BrowserCompValue, browserAgentIDLabel: "agent-" + name,
	}}
}

func TestHostAllowed(t *testing.T) {
	list := []string{"registry.npmjs.org", "*.pythonhosted.org", "Proxy.Golang.org.", "*", "*.", "a.*.com", ""}
	cases := []struct {
		host string
		want bool
	}{
		{"registry.npmjs.org", true},
		{"REGISTRY.npmjs.org.", true},
		{"evil-registry.npmjs.org", false},
		{"registry.npmjs.org.evil.com", false},
		{"files.pythonhosted.org", true},
		{"a.b.pythonhosted.org", true},
		{"pythonhosted.org", false}, // *.suffix is subdomains only
		{"xpythonhosted.org", false},
		{"proxy.golang.org", true},
		{"example.com", false}, // bare "*" never matches
		{"a.x.com", false},     // a wildcard in the middle never matches
		{"", false},
		{"1.2.3.4", false},
		{"::1", false},
		{"[::1]", false},
	}
	for _, c := range cases {
		if got := HostAllowed(list, c.host); got != c.want {
			t.Errorf("HostAllowed(%q) = %v, want %v", c.host, got, c.want)
		}
	}
	if HostAllowed([]string{"1.2.3.4"}, "1.2.3.4") {
		t.Error("an IP literal must never match, even when listed")
	}
	if HostAllowed(nil, "registry.npmjs.org") {
		t.Error("an empty list allows nothing")
	}
}

func TestPodRole(t *testing.T) {
	both := agentPod("ns", "p", "10.0.0.1")
	both.Labels[BrowserCompLabel] = BrowserCompValue
	wrongValue := Pod{Labels: map[string]string{AgentNameLabel: "something-else"}}
	cases := map[string]struct {
		pod  Pod
		want string
	}{
		"agent":       {agentPod("ns", "p", "10.0.0.1"), RoleAgent},
		"browser":     {browserPod("ns", "p", "10.0.0.1"), RoleBrowser},
		"both":        {both, ""},
		"none":        {Pod{}, ""},
		"wrong value": {wrongValue, ""},
	}
	for name, c := range cases {
		if got := c.pod.Role(); got != c.want {
			t.Errorf("%s: Role() = %q, want %q", name, got, c.want)
		}
	}
}

func newTestIndex() *Index {
	x := NewIndex()
	x.UpsertSquad("skquad/sq1", Squad{Name: "sq1", SquadID: "s-1", Namespace: "squad-s-1", Hosts: []string{"registry.npmjs.org"}})
	x.UpsertPod(agentPod("squad-s-1", "a1", "10.0.0.1"))
	x.UpsertPod(browserPod("squad-s-1", "b1", "10.0.0.2"))
	x.UpsertPod(browserPod("skquad-browser", "shared", "10.0.0.3"))
	x.UpsertPod(agentPod("squad-orphan", "a2", "10.0.0.4"))
	x.UpsertPod(Pod{Namespace: "squad-s-1", Name: "other", IPs: []string{"10.0.0.5"}, Labels: map[string]string{"app": "x"}})
	return x
}

func TestDecide(t *testing.T) {
	x := newTestIndex()
	cases := []struct {
		name, ip, host string
		want           Decision
	}{
		{"agent listed host", "10.0.0.1", "registry.npmjs.org",
			Decision{Allowed: true, Reason: ReasonAgentHost, Role: RoleAgent, Namespace: "squad-s-1", Pod: "a1", Agent: "agent-a1", Squad: "s-1"}},
		{"agent other host", "10.0.0.1", "example.com",
			Decision{Reason: ReasonHostNotAllowed, Role: RoleAgent, Namespace: "squad-s-1", Pod: "a1", Agent: "agent-a1", Squad: "s-1"}},
		{"browser in squad namespace", "10.0.0.2", "example.com",
			Decision{Allowed: true, Reason: ReasonBrowser, Role: RoleBrowser, Namespace: "squad-s-1", Pod: "b1", Agent: "agent-b1", Squad: "s-1"}},
		{"shared browser", "10.0.0.3", "example.com",
			Decision{Allowed: true, Reason: ReasonBrowser, Role: RoleBrowser, Namespace: "skquad-browser", Pod: "shared", Agent: "agent-shared"}},
		{"agent without squad", "10.0.0.4", "registry.npmjs.org",
			Decision{Reason: ReasonNoSquad, Role: RoleAgent, Namespace: "squad-orphan", Pod: "a2", Agent: "agent-a2"}},
		{"pod with no role", "10.0.0.5", "example.com",
			Decision{Reason: ReasonUnknownCaller, Namespace: "squad-s-1", Pod: "other"}},
		{"unknown IP", "10.9.9.9", "example.com", Decision{Reason: ReasonUnknownCaller}},
	}
	for _, c := range cases {
		if got := x.Decide(c.ip, c.host); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestDecideAmbiguousIP(t *testing.T) {
	x := newTestIndex()
	x.UpsertPod(browserPod("squad-s-1", "dup", "10.0.0.1")) // same IP as agent a1
	if d := x.Decide("10.0.0.1", "registry.npmjs.org"); d.Allowed || d.Reason != ReasonAmbiguousCaller {
		t.Fatalf("two pods on one IP: %+v", d)
	}
	x.DeletePod("squad-s-1", "dup")
	if d := x.Decide("10.0.0.1", "registry.npmjs.org"); !d.Allowed {
		t.Fatalf("after the duplicate is gone: %+v", d)
	}
}

func TestDecideTwoSquadsInOneNamespace(t *testing.T) {
	x := newTestIndex()
	x.UpsertSquad("skquad/sq2", Squad{Name: "sq2", SquadID: "s-2", Namespace: "squad-s-1", Hosts: []string{"example.com"}})
	for _, host := range []string{"registry.npmjs.org", "example.com"} {
		if d := x.Decide("10.0.0.1", host); d.Allowed || d.Reason != ReasonNoSquad {
			t.Fatalf("two squads claim the namespace, host %s: %+v", host, d)
		}
	}
	x.DeleteSquad("skquad/sq2")
	if d := x.Decide("10.0.0.1", "registry.npmjs.org"); !d.Allowed {
		t.Fatalf("after one squad is gone: %+v", d)
	}
}

func TestIndexUpdatesReplaceOldState(t *testing.T) {
	x := newTestIndex()

	// A pod that moves IP no longer owns the old one.
	x.UpsertPod(agentPod("squad-s-1", "a1", "10.0.1.1"))
	if d := x.Decide("10.0.0.1", "registry.npmjs.org"); d.Reason != ReasonUnknownCaller {
		t.Fatalf("old IP still mapped: %+v", d)
	}
	if d := x.Decide("10.0.1.1", "registry.npmjs.org"); !d.Allowed {
		t.Fatalf("new IP not mapped: %+v", d)
	}

	// A pod with no IPs (finished, deleting) is removed.
	x.UpsertPod(Pod{Namespace: "squad-s-1", Name: "a1", Labels: agentPod("", "", "").Labels})
	if d := x.Decide("10.0.1.1", "registry.npmjs.org"); d.Reason != ReasonUnknownCaller {
		t.Fatalf("pod without IPs still mapped: %+v", d)
	}

	// A squad's host list follows updates, and its namespace can move.
	x.UpsertPod(agentPod("squad-s-1", "a1", "10.0.0.1"))
	x.UpsertSquad("skquad/sq1", Squad{SquadID: "s-1", Namespace: "squad-s-1", Hosts: []string{"*.pythonhosted.org"}})
	if d := x.Decide("10.0.0.1", "registry.npmjs.org"); d.Allowed {
		t.Fatalf("removed host still allowed: %+v", d)
	}
	if d := x.Decide("10.0.0.1", "files.pythonhosted.org"); !d.Allowed {
		t.Fatalf("added host refused: %+v", d)
	}
	x.UpsertSquad("skquad/sq1", Squad{SquadID: "s-1", Namespace: "elsewhere", Hosts: []string{"*.pythonhosted.org"}})
	if d := x.Decide("10.0.0.1", "files.pythonhosted.org"); d.Reason != ReasonNoSquad {
		t.Fatalf("squad moved namespace but still applied: %+v", d)
	}
}

func TestPodFromObject(t *testing.T) {
	base := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "squad-s-1", Name: "a1", Labels: map[string]string{AgentNameLabel: AgentNameValue}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.1",
			PodIPs: []corev1.PodIP{{IP: "10.0.0.1"}, {IP: "fd00::1"}}},
	}
	if got := PodFromObject(&base); len(got.IPs) != 2 || got.IPs[1] != "fd00::1" || got.Role() != RoleAgent {
		t.Fatalf("running pod: %+v", got)
	}

	onlyPodIP := base
	onlyPodIP.Status.PodIPs = nil
	if got := PodFromObject(&onlyPodIP); len(got.IPs) != 1 || got.IPs[0] != "10.0.0.1" {
		t.Fatalf("PodIP fallback: %+v", got)
	}

	pending := base
	pending.Status.Phase = corev1.PodPending
	if got := PodFromObject(&pending); len(got.IPs) != 0 {
		t.Fatalf("pending pod kept IPs: %+v", got)
	}

	succeeded := base
	succeeded.Status.Phase = corev1.PodSucceeded
	if got := PodFromObject(&succeeded); len(got.IPs) != 0 {
		t.Fatalf("finished pod kept IPs: %+v", got)
	}

	deleting := base
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	if got := PodFromObject(&deleting); len(got.IPs) != 0 {
		t.Fatalf("deleting pod kept IPs: %+v", got)
	}
}

func TestSquadFromObject(t *testing.T) {
	mk := func(spec map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetName("team-a")
		u.SetNamespace("skquad")
		return u
	}
	got := SquadFromObject(mk(map[string]any{
		"squadId": "s-1",
		"operatingModel": map[string]any{"egress": map[string]any{
			"hosts": []any{"registry.npmjs.org", int64(7), "*.pythonhosted.org"},
		}},
	}))
	if got.Name != "team-a" || got.SquadID != "s-1" || got.Namespace != "squad-s-1" {
		t.Fatalf("identity: %+v", got)
	}
	if len(got.Hosts) != 2 || got.Hosts[0] != "registry.npmjs.org" || got.Hosts[1] != "*.pythonhosted.org" {
		t.Fatalf("hosts (non-strings skipped): %+v", got.Hosts)
	}

	if got := SquadFromObject(mk(map[string]any{"squadId": "s-1", "namespace": "custom"})); got.Namespace != "custom" || got.Hosts != nil {
		t.Fatalf("spec.namespace wins, no hosts: %+v", got)
	}
	if got := SquadFromObject(mk(map[string]any{})); got.Namespace != "squad-team-a" {
		t.Fatalf("name fallback: %+v", got)
	}
	if got := SquadFromObject(mk(map[string]any{"operatingModel": "not a map"})); got.Hosts != nil {
		t.Fatalf("malformed operatingModel: %+v", got)
	}
}

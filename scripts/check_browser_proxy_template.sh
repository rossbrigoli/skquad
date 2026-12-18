#!/usr/bin/env bash
# check_browser_proxy_template.sh — S-376 (ADR-0027) chart-shape assertions
# for the shared http-proxy Deployment (browser-proxy until ADR-0029 D7),
# the only browser egress path since S-433 removed the per-pod sidecar.
# The file keeps its name: CI calls it by this path.
#
# Renders the chart with `helm template` and asserts:
#
#   1. the removed browserService.proxy.enabled key: false fails the render
#      with a clear message; true (still in older values files) renders
#      exactly what the default renders.
#   2. shared mode:
#      - the proxy runs alone in its own namespace (skquad-egress, Pod
#        Security restricted, default-deny), and nothing renders under the
#        old browser-proxy name;
#      - Deployment component=http-proxy, no replicas (the HPA owns it),
#        restricted pod and container security, no SA token, no service
#        links, CPU request and limit, memory limit, httpGet probes
#        (/readyz readiness, /healthz liveness, on the proxy port; S-435),
#        a preStop sleep on Kubernetes 1.30+ (none on 1.29), and a grace
#        period above preStop + 30 s; a too-short grace period fails the
#        render;
#      - Service, HPA (2..6 on CPU, scale-down one pod at a time) and PDB
#        (maxUnavailable 1) all select the proxy pods;
#      - the shared browser-service pod has one container, BROWSER_PROXY is
#        the proxy Service URL, and the egress label is on the template,
#        not the selector;
#   3. per-agent mode: the operator gets the proxy URL and none of the
#      sidecar image/port/resources env; the quota is scoped to the browser
#      PriorityClass; rendering fails without a PriorityClass name.
#   4. both modes, by evaluating the rendered selectors against pod labels:
#      a browser pod (it carries the egress label) is selected by the
#      via-proxy policy only (DNS + proxy pods on the proxy port, no
#      ipBlock); the legacy public-egress policy is gone, so a browser pod
#      without the label is selected by no egress allow policy (default
#      deny: no egress at all); proxy pods are selected by the proxy
#      ingress policy (from browser pods only) and the proxy egress policy
#      (public 80/443 minus every denied and cluster CIDR), and by no
#      browser-service policy.
#   5. caller rules (S-467, ADR-0029): off by default (no SA token, no
#      CALLER_RULES, no proxy RBAC, no API server egress); on, the proxy pod
#      runs as its own ServiceAccount with the token mounted and
#      CALLER_RULES=on, a ClusterRole grants exactly get/list/watch on pods
#      and squads.skquad.io to that ServiceAccount only, and the proxy
#      egress policy adds the API server CIDRs on 6443/443 and nothing else;
#      on without apiServerCIDRs fails the render.
#   5b. agent egress (S-467, ADR-0029 D5): off by default (no operator
#      agent egress env, the proxy admits browser pods only); on, the proxy
#      ingress also admits agent pods (name=skquad-agent) from namespaces
#      with skquad.io/squad-id and nothing else, and the operator gets the
#      proxy URL, namespace and the labels that select the proxy pods only;
#      on without caller rules, without the browser service, without the
#      spoofing drill recorded as passed (spoofDrillPassed, a boolean, and
#      spoofDrillPassedOn, a date), or as a string fails the render.
#   6. self-tests: an ipBlock or a wide pod peer in the via-proxy policy, a
#      via-proxy policy without DNS, a DNS rule open to all of kube-system
#      (S-434: DNS goes to the CoreDNS pods only), a port range on the DNS
#      or public rules, an all-cluster rule in the proxy
#      egress policy, a public-egress policy for browser pods and a
#      namespace-wide egress allow policy are all reported.
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0

say() { printf '%-72s %s\n' "$1" "$2"; }

command -v helm >/dev/null 2>&1 || { echo "helm not installed" >&2; exit 2; }
python3 -c 'import yaml' 2>/dev/null || { echo "python3 with PyYAML required" >&2; exit 2; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

# Pin the Kubernetes version (preStop.sleep renders only on 1.30+): the
# default depends on the Helm build.
BASE=(--kube-version 1.35.0 --set toolGateway.internalToken=x --set apiServer.authMode=oidc)
BS=("${BASE[@]}" --set browserService.enabled=true --set browserService.internalToken=x)
PA=("${BS[@]}" --set browserService.perAgent.enabled=true --set browserService.perAgent.tokenKeySecret.name=skquad-browser-k)

render() { # render <out> [helm args...]
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" "$@" > "$out" \
    || { echo "helm template $* failed" >&2; exit 2; }
}

render_fails() { # render_fails <label> <expected-message> [helm args...]
  local label="$1" want="$2"; shift 2
  local out
  if out="$(helm template skquad "$CHART" --namespace "$NS" "$@" 2>&1)"; then
    say "$label" "FAIL (render succeeded)"; FAILS=$((FAILS+1))
  elif grep -qF -- "$want" <<<"$out"; then
    say "$label" PASS
  else
    say "$label" "FAIL (render failed without the expected message)"; FAILS=$((FAILS+1))
  fi
}

assert() { # assert <label> <mode> <rendered> [expect-fail]
  local label="$1" mode="$2" file="$3" expect_fail="${4:-}"
  local out rc
  out="$(python3 - "$mode" "$file" <<'PY' 2>&1
import sys, yaml

mode, path = sys.argv[1], sys.argv[2]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
BNS = "skquad-browser"
PNS = "skquad-egress"
PROXY_PORT = 8888
API_CIDRS = ["192.168.1.10/32"]
agents = mode.endswith("agents")
callers = mode.endswith("callers") or agents
DENIED = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16", "10.42.0.0/16", "10.43.0.0/16"]
errs = []

def find(kind, ns=None, name=None, suffix=None):
    out = []
    for d in docs:
        m = d.get("metadata", {})
        if d.get("kind") != kind:
            continue
        if ns is not None and m.get("namespace") != ns:
            continue
        if name is not None and m.get("name") != name:
            continue
        if suffix is not None and not m.get("name", "").endswith(suffix):
            continue
        out.append(d)
    return out

def one(kind, **kw):
    got = find(kind, **kw)
    if len(got) != 1:
        errs.append(f"expected one {kind} {kw}, got {len(got)}")
        return None
    return got[0]

def selects(sel, labels):
    """Evaluate a LabelSelector against a label map (empty selector = all)."""
    sel = sel or {}
    for k, v in (sel.get("matchLabels") or {}).items():
        if labels.get(k) != v:
            return False
    for e in sel.get("matchExpressions") or []:
        k, op, vals = e["key"], e["operator"], e.get("values") or []
        if op == "In" and labels.get(k) not in vals: return False
        if op == "NotIn" and labels.get(k) in vals: return False
        if op == "Exists" and k not in labels: return False
        if op == "DoesNotExist" and k in labels: return False
    return True

def env_of(dep, container=None):
    out = {}
    for c in dep["spec"]["template"]["spec"]["containers"]:
        if container and c["name"] != container:
            continue
        for e in c.get("env") or []:
            out[e["name"]] = e.get("value")
    return out

pols = {p["metadata"]["name"]: p for p in find("NetworkPolicy", ns=BNS)}
ppols = {p["metadata"]["name"]: p for p in find("NetworkPolicy", ns=PNS)}
proxy_dep = find("Deployment", ns=PNS, suffix="-http-proxy")
# ADR-0029 D7: nothing keeps the old name, and the proxy namespace holds
# the proxy only.
for d in docs:
    m = d.get("metadata", {})
    if "browser-proxy" in m.get("name", "") or (m.get("labels") or {}).get("app.kubernetes.io/component") == "browser-proxy":
        errs.append(f"{d.get('kind')} {m.get('name')} still carries the browser-proxy name")
    if m.get("namespace") == PNS and d.get("kind") in ("Deployment", "StatefulSet", "DaemonSet", "Pod", "Job", "CronJob") and d not in proxy_dep:
        errs.append(f"{d.get('kind')} {m.get('name')} runs in the proxy namespace beside the proxy")
pns = one("Namespace", name=PNS)
if pns:
    nl = pns["metadata"].get("labels") or {}
    if any(nl.get(f"pod-security.kubernetes.io/{k}") != "restricted" for k in ("enforce", "audit", "warn")):
        errs.append(f"proxy namespace must enforce, audit and warn Pod Security restricted, got {nl}")
shared_dep = find("Deployment", ns=BNS, suffix="-browser-service")
op = one("Deployment", suffix="-operator")
op_env = env_of(op) if op else {}

per_agent = mode.startswith("pa")
url = None
dep = proxy_dep[0] if len(proxy_dep) == 1 else None
if dep is None:
    errs.append(f"expected one http-proxy Deployment in {PNS}, got {len(proxy_dep)}")
else:
    tl = dep["spec"]["template"]["metadata"]["labels"]
    if tl.get("app.kubernetes.io/component") != "http-proxy":
        errs.append("proxy pods must carry component=http-proxy")
    if not selects(dep["spec"]["selector"], tl):
        errs.append("proxy Deployment selector does not match its template")
    if "replicas" in dep["spec"]:
        errs.append("proxy Deployment sets replicas; the HPA owns the count")
    ru = dep["spec"].get("strategy", {}).get("rollingUpdate", {})
    if ru.get("maxUnavailable") != 0:
        errs.append("proxy rollout must keep every replica (maxUnavailable 0)")
    ps = dep["spec"]["template"]["spec"]
    if ps.get("enableServiceLinks") is not False:
        errs.append("proxy pod must not get service links")
    if callers:
        if ps.get("automountServiceAccountToken") is not True or ps.get("serviceAccountName") != dep["metadata"]["name"]:
            errs.append("caller rules: proxy pod must run as its own ServiceAccount with the token mounted")
    elif ps.get("automountServiceAccountToken") is not False or "serviceAccountName" in ps:
        errs.append("proxy pod must not mount a SA token without caller rules")
    if env_of(dep).get("CALLER_RULES") != ("on" if callers else None):
        errs.append(f"proxy CALLER_RULES = {env_of(dep).get('CALLER_RULES')!r}, want {'on' if callers else None!r}")
    roles = [r for r in find("ClusterRole") if r["metadata"].get("labels", {}).get("app.kubernetes.io/component") == "http-proxy"]
    binds = [b for b in find("ClusterRoleBinding") if b["metadata"].get("labels", {}).get("app.kubernetes.io/component") == "http-proxy"]
    sas = find("ServiceAccount", ns=PNS, name=dep["metadata"]["name"])
    if not callers:
        if roles or binds or sas:
            errs.append("proxy RBAC renders without caller rules")
    elif len(roles) != 1 or len(binds) != 1 or len(sas) != 1:
        errs.append(f"caller rules need one proxy ServiceAccount, ClusterRole and binding, got {len(sas)}/{len(roles)}/{len(binds)}")
    else:
        want = [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get", "list", "watch"]},
                {"apiGroups": ["skquad.io"], "resources": ["squads"], "verbs": ["get", "list", "watch"]}]
        if roles[0]["rules"] != want:
            errs.append(f"proxy ClusterRole must be read-only on pods and squads, got {roles[0]['rules']}")
        b = binds[0]
        if b["roleRef"]["name"] != roles[0]["metadata"]["name"] or b["subjects"] != [{"kind": "ServiceAccount", "name": dep["metadata"]["name"], "namespace": PNS}]:
            errs.append(f"proxy ClusterRoleBinding must bind the role to the proxy ServiceAccount only, got {b['roleRef']} {b['subjects']}")
        if sas[0].get("automountServiceAccountToken") is not False:
            errs.append("proxy ServiceAccount must not automount by default (the pod opts in)")
    sc = ps.get("securityContext") or {}
    if sc.get("runAsNonRoot") is not True or (sc.get("seccompProfile") or {}).get("type") != "RuntimeDefault":
        errs.append("proxy pod security context is not restricted")
    if (ps.get("terminationGracePeriodSeconds") or 30) <= 30:
        errs.append("proxy terminationGracePeriodSeconds must exceed the 30 s drain")
    pre_stop = 0
    cs = ps["containers"]
    if [c["name"] for c in cs] != ["http-proxy"]:
        errs.append("proxy pod must have exactly the http-proxy container")
    else:
        c = cs[0]
        csc = c.get("securityContext") or {}
        if csc.get("allowPrivilegeEscalation") is not False or csc.get("readOnlyRootFilesystem") is not True or csc.get("capabilities", {}).get("drop") != ["ALL"]:
            errs.append("proxy container security context is not hardened")
        r = c.get("resources") or {}
        if not r.get("requests", {}).get("cpu") or not r.get("limits", {}).get("cpu") or not r.get("limits", {}).get("memory"):
            errs.append("proxy container needs CPU request+limit and a memory limit (HPA, Sonar)")
        for p, path in (("readinessProbe", "/readyz"), ("livenessProbe", "/healthz")):
            hg = (c.get(p) or {}).get("httpGet") or {}
            if hg.get("path") != path or hg.get("port") != "proxy" or set(c.get(p) or {}) & {"tcpSocket", "exec", "grpc"}:
                errs.append(f"proxy {p} must be httpGet {path} on the proxy port (S-435), got {c.get(p)}")
        sleep = (((c.get("lifecycle") or {}).get("preStop") or {}).get("sleep") or {}).get("seconds")
        if mode.endswith("old-kube"):
            if c.get("lifecycle"):
                errs.append(f"Kubernetes 1.29 render must not carry lifecycle.preStop.sleep, got {c.get('lifecycle')}")
        elif not sleep or not 1 <= sleep <= 10:
            errs.append(f"proxy preStop.sleep must be 1..10 s on Kubernetes 1.30+, got {c.get('lifecycle')}")
        else:
            pre_stop = sleep
        if (ps.get("terminationGracePeriodSeconds") or 30) <= pre_stop + 30:
            errs.append("proxy terminationGracePeriodSeconds must exceed preStop + 30 s")
        ports = [p["containerPort"] for p in c.get("ports") or []]
        if ports != [PROXY_PORT]:
            errs.append(f"proxy container ports = {ports}")
    svc = one("Service", ns=PNS, suffix="-http-proxy")
    if svc:
        if not selects({"matchLabels": svc["spec"]["selector"]}, tl):
            errs.append("proxy Service does not select the proxy pods")
        if [p["port"] for p in svc["spec"]["ports"]] != [PROXY_PORT] or svc["spec"].get("type") != "ClusterIP":
            errs.append("proxy Service must be ClusterIP on the proxy port")
        url = f"http://{svc['metadata']['name']}.{PNS}.svc.cluster.local:{PROXY_PORT}"
    hpa = one("HorizontalPodAutoscaler", ns=PNS)
    if hpa:
        s = hpa["spec"]
        if s["scaleTargetRef"]["name"] != dep["metadata"]["name"] or s["minReplicas"] != 2 or s["maxReplicas"] != 6:
            errs.append(f"HPA must target the proxy with 2..6 replicas, got {s['scaleTargetRef']['name']} {s['minReplicas']}..{s['maxReplicas']}")
        if [m["resource"]["name"] for m in s.get("metrics", []) if m["type"] == "Resource"] != ["cpu"]:
            errs.append("HPA must scale on CPU")
        pol = (s.get("behavior") or {}).get("scaleDown", {}).get("policies") or []
        if pol != [{"type": "Pods", "value": 1, "periodSeconds": 300}]:
            errs.append(f"HPA scale-down must be one pod per 5 min, got {pol}")
    pdb = one("PodDisruptionBudget", ns=PNS)
    if pdb and (pdb["spec"].get("maxUnavailable") != 1 or not selects(pdb["spec"]["selector"], tl)):
        errs.append("PDB must select the proxy pods with maxUnavailable 1")

# Browser pods: the shared Deployment's template, or the labels the
# operator puts on per-agent pods (with the egress label). old_pod is a
# browser pod without it, as a pre-S-376 operator built them.
if per_agent:
    if shared_dep:
        errs.append("per-agent mode renders the shared browser Deployment")
    if url and op_env.get("SKQUAD_BROWSER_SHARED_PROXY_URL") != url:
        errs.append(f"operator SKQUAD_BROWSER_SHARED_PROXY_URL = {op_env.get('SKQUAD_BROWSER_SHARED_PROXY_URL')!r}, want {url!r}")
    for k in ("SKQUAD_BROWSER_PROXY_IMAGE", "SKQUAD_BROWSER_PROXY_PORT", "SKQUAD_BROWSER_PROXY_RESOURCES"):
        if k in op_env:
            errs.append(f"operator still gets the sidecar env {k} (removed in S-433)")
    quotas = find("ResourceQuota", ns=BNS)
    if [q["metadata"]["name"] for q in quotas] != ["skquad-browser-per-agent-pods"]:
        errs.append(f"quotas = {[q['metadata']['name'] for q in quotas]}, want only skquad-browser-per-agent-pods")
    else:
        exprs = (quotas[0]["spec"].get("scopeSelector") or {}).get("matchExpressions") or []
        if exprs != [{"scopeName": "PriorityClass", "operator": "In", "values": ["skquad-browser-low"]}]:
            errs.append(f"quota must be scoped to PriorityClass skquad-browser-low, got {exprs}")
    base = {"app.kubernetes.io/managed-by": "skquad-operator", "app.kubernetes.io/component": "browser-service",
            "skquad.io/browser-mode": "per-agent", "skquad.io/browser-agent-id": "a"}
    new_pod = dict(base, **{"skquad.io/browser-egress": "proxy"})
    old_pod = dict(base)
else:
    if len(shared_dep) != 1:
        errs.append("shared mode needs the shared browser Deployment")
        new_pod, old_pod = {}, {}
    else:
        d = shared_dep[0]
        new_pod = d["spec"]["template"]["metadata"]["labels"]
        if new_pod.get("skquad.io/browser-egress") != "proxy":
            errs.append("shared browser pod template lacks skquad.io/browser-egress=proxy")
        if "skquad.io/browser-egress" in d["spec"]["selector"].get("matchLabels", {}):
            errs.append("the egress label must not be in the (immutable) selector")
        names = [c["name"] for c in d["spec"]["template"]["spec"]["containers"]]
        if names != ["browser-service"]:
            errs.append(f"shared browser pod containers = {names}, want only browser-service")
        if url and env_of(d, "browser-service").get("BROWSER_PROXY") != url:
            errs.append(f"shared BROWSER_PROXY = {env_of(d, 'browser-service').get('BROWSER_PROXY')!r}, want {url!r}")
        if d["spec"]["template"]["spec"].get("enableServiceLinks") is not False:
            errs.append("shared browser pod must set enableServiceLinks false")
        old_pod = {k: v for k, v in new_pod.items() if k != "skquad.io/browser-egress"}
proxy_pod = dep["spec"]["template"]["metadata"]["labels"] if dep else {}

# Policies that ALLOW something to a pod. A policy with no rules (the
# default-deny one) allows nothing and is skipped; an empty podSelector
# with rules (a namespace-wide allow) counts like any other.
# Browser pods live in BNS and the proxy pods in PNS: each is evaluated
# against its own namespace's policies.
def egress_selecting(labels, ps=None):
    ps = pols if ps is None else ps
    return sorted(n for n, p in ps.items() if "Egress" in p["spec"].get("policyTypes", []) and p["spec"].get("egress") and selects(p["spec"]["podSelector"], labels))
def ingress_selecting(labels, ps=None):
    ps = pols if ps is None else ps
    return sorted(n for n, p in ps.items() if "Ingress" in p["spec"].get("policyTypes", []) and p["spec"].get("ingress") and selects(p["spec"]["podSelector"], labels))
for ps, name in ((pols, "skquad-browser-default-deny"), (ppols, "skquad-http-proxy-default-deny")):
    dd = ps.get(name)
    if not dd or dd["spec"].get("podSelector") != {} or dd["spec"].get("egress") or dd["spec"].get("ingress") or sorted(dd["spec"].get("policyTypes", [])) != ["Egress", "Ingress"]:
        errs.append(f"{name} must select every pod, deny both directions and allow nothing")

if new_pod.get("app.kubernetes.io/component") != "browser-service":
    errs.append("browser pods must carry component=browser-service (proxy ingress admits only those)")
if egress_selecting(new_pod) != ["skquad-browser-egress-via-proxy"]:
    errs.append(f"proxy-egress browser pod: egress policies = {egress_selecting(new_pod)}, want only the via-proxy one")
if "skquad-browser-egress" in pols:
    errs.append("the legacy public-egress policy skquad-browser-egress still renders (removed in S-433)")
if egress_selecting(old_pod):
    errs.append(f"a browser pod without the egress label gets egress {egress_selecting(old_pod)}, want none (default deny)")
if "skquad-browser-ingress-from-tool-gateway" not in ingress_selecting(new_pod):
    errs.append("browser pods lost ingress from the tool-gateway")
if egress_selecting(proxy_pod, ppols) != ["skquad-http-proxy-egress"] or ingress_selecting(proxy_pod, ppols) != ["skquad-http-proxy-ingress"]:
    errs.append(f"proxy pods: egress {egress_selecting(proxy_pod, ppols)} ingress {ingress_selecting(proxy_pod, ppols)}, want only the proxy policies")

KUBE_SYSTEM = {"kubernetes.io/metadata.name": "kube-system"}
browser_ns = {"kubernetes.io/metadata.name": BNS}
proxy_ns = {"kubernetes.io/metadata.name": PNS}
KUBE_DNS = {"k8s-app": "kube-dns"}
def exact_ports(rule, wanted):
    """The rule's ports are exactly these (protocol, port) pairs: no endPort
    range, no named or missing port."""
    got = sorted(sorted(p.items()) for p in rule.get("ports") or [])
    return got == sorted(sorted({"protocol": proto, "port": port}.items()) for proto, port in wanted)
def dns_rule(rule):
    """Exactly the CoreDNS pods in kube-system (S-434) on UDP and TCP 53."""
    peers = rule.get("to") or []
    return (len(peers) == 1 and set(peers[0]) == {"namespaceSelector", "podSelector"}
            and peers[0]["namespaceSelector"].get("matchLabels") == KUBE_SYSTEM
            and not peers[0]["namespaceSelector"].get("matchExpressions")
            and peers[0]["podSelector"].get("matchLabels") == KUBE_DNS
            and not peers[0]["podSelector"].get("matchExpressions")
            and exact_ports(rule, [("TCP", 53), ("UDP", 53)]))

vp = pols.get("skquad-browser-egress-via-proxy")
if vp:
    seen_dns = seen_proxy = False
    for rule in vp["spec"]["egress"]:
        peers = rule.get("to") or []
        if dns_rule(rule):
            seen_dns = True
        elif (len(peers) == 1 and set(peers[0]) == {"namespaceSelector", "podSelector"}
              and selects(peers[0]["namespaceSelector"], proxy_ns)
              and not selects(peers[0]["namespaceSelector"], browser_ns)
              and selects(peers[0]["podSelector"], proxy_pod)
              and not selects(peers[0]["podSelector"], new_pod)
              and not selects(peers[0]["podSelector"], old_pod)
              and exact_ports(rule, [("TCP", PROXY_PORT)])):
            seen_proxy = True
        else:
            errs.append(f"via-proxy egress must not contain an ipBlock or any rule but DNS and the proxy pods on the proxy port, got {rule}")
    if not seen_dns:
        errs.append("via-proxy egress lacks the kube-system DNS rule (Chromium could not resolve the proxy)")
    if not seen_proxy:
        errs.append("via-proxy egress lacks the rule to the proxy pods on the proxy port")
# S-467 (ADR-0029 D5): an agent pod and its squad namespace, and the
# release namespace, which carries no squad id.
agent_pod = {"app.kubernetes.io/name": "skquad-agent", "app.kubernetes.io/managed-by": "skquad-operator", "skquad.io/agent-id": "a"}
squad_ns = {"kubernetes.io/metadata.name": "squad-x", "skquad.io/squad-id": "x"}
release_ns = {"kubernetes.io/metadata.name": "skquad-system"}
pi = ppols.get("skquad-http-proxy-ingress")
if pi:
    seen_agents = False
    for rule in pi["spec"]["ingress"]:
        for peer in rule.get("from") or [{}]:
            # Browser pods must be admitted; with agent egress on, agent
            # pods in squad namespaces too; nothing else.
            if (set(peer) == {"namespaceSelector", "podSelector"}
                    and selects(peer["namespaceSelector"], browser_ns) and not selects(peer["namespaceSelector"], squad_ns)
                    and not selects(peer["namespaceSelector"], release_ns) and not selects(peer["namespaceSelector"], proxy_ns)
                    and selects(peer["podSelector"], new_pod) and not selects(peer["podSelector"], proxy_pod) and not selects(peer["podSelector"], agent_pod)):
                continue
            if (agents and set(peer) == {"namespaceSelector", "podSelector"}
                    and selects(peer["namespaceSelector"], squad_ns) and not selects(peer["namespaceSelector"], release_ns)
                    and selects(peer["podSelector"], agent_pod) and not selects(peer["podSelector"], new_pod)
                    and not selects(peer["podSelector"], proxy_pod)):
                seen_agents = True
                continue
            errs.append(f"proxy ingress must come from browser pods{' and squad agent pods' if agents else ''} only, got {peer}")
        if [p["port"] for p in rule.get("ports") or []] != [PROXY_PORT]:
            errs.append("proxy ingress must be the proxy port only")
    if agents and not seen_agents:
        errs.append("agent egress: proxy ingress lacks the rule for agent pods in squad namespaces")
# Agent egress: the operator points agents at the proxy only when on.
AGENT_ENV = ["SKQUAD_AGENT_EGRESS_PROXY_URL", "SKQUAD_AGENT_EGRESS_PROXY_NAMESPACE", "SKQUAD_AGENT_EGRESS_PROXY_POD_LABELS"]
if not agents:
    if any(k in op_env for k in AGENT_ENV):
        errs.append("operator gets agent egress env with agentEgress off")
else:
    want_url = f"http://skquad-http-proxy.{PNS}.svc.cluster.local:{PROXY_PORT}"
    if op_env.get("SKQUAD_AGENT_EGRESS_PROXY_URL") != want_url or op_env.get("SKQUAD_AGENT_EGRESS_PROXY_NAMESPACE") != PNS:
        errs.append(f"agent egress: operator proxy env = {[op_env.get(k) for k in AGENT_ENV[:2]]}, want {[want_url, PNS]}")
    try:
        import json
        labels = json.loads(op_env.get("SKQUAD_AGENT_EGRESS_PROXY_POD_LABELS") or "")
    except ValueError:
        labels = None
    if not labels or not selects({"matchLabels": labels}, proxy_pod) or selects({"matchLabels": labels}, new_pod):
        errs.append(f"agent egress: operator proxy pod labels {labels!r} must select the proxy pods only")
pe = ppols.get("skquad-http-proxy-egress")
if pe:
    seen_dns = seen_net = False
    seen_api = set()
    for rule in pe["spec"]["egress"]:
        peers = rule.get("to") or []
        if dns_rule(rule):
            seen_dns = True
        elif (callers and len(peers) == 1 and set(peers[0]) == {"ipBlock"}
              and peers[0]["ipBlock"].get("cidr") in API_CIDRS and not peers[0]["ipBlock"].get("except")
              and exact_ports(rule, [("TCP", 6443), ("TCP", 443)])):
            seen_api.add(peers[0]["ipBlock"]["cidr"])
        elif (len(peers) == 1 and set(peers[0]) == {"ipBlock"}
              and peers[0]["ipBlock"].get("cidr") == "0.0.0.0/0"
              and sorted(peers[0]["ipBlock"].get("except") or []) == sorted(DENIED)
              and exact_ports(rule, [("TCP", 80), ("TCP", 443)])):
            seen_net = True
        else:
            errs.append(f"proxy egress allows only DNS and public 80/443 minus every denied CIDR, got {rule}")
    if not (seen_dns and seen_net):
        errs.append("proxy egress lacks its DNS rule or its public 80/443 rule")
    if callers and seen_api != set(API_CIDRS):
        errs.append(f"caller rules: proxy egress to the API server = {sorted(seen_api)}, want {API_CIDRS}")

for e in errs:
    print(e)
sys.exit(1 if errs else 0)
PY
)"; rc=$?
  if [[ -n "$expect_fail" ]]; then
    if [[ $rc -ne 0 ]] && grep -qF -- "$expect_fail" <<<"$out"; then say "$label" PASS
    else say "$label" "FAIL (expected: $expect_fail)"; FAILS=$((FAILS+1)); fi
  elif [[ $rc -eq 0 ]]; then say "$label" PASS
  else say "$label" FAIL; sed 's/^/    /' <<<"$out"; FAILS=$((FAILS+1)); fi
}

render "$TMP/shared.yaml" "${BS[@]}"
render "$TMP/pa.yaml" "${PA[@]}"
render "$TMP/pa-true.yaml" "${PA[@]}" --set browserService.proxy.enabled=true
render "$TMP/pa-old-kube.yaml" "${PA[@]}" --kube-version 1.29.0
CR=(--set browserService.proxy.callerRules.enabled=true --set 'browserService.proxy.callerRules.apiServerCIDRs={192.168.1.10/32}')
render "$TMP/pa-callers.yaml" "${PA[@]}" "${CR[@]}"
render "$TMP/shared-callers.yaml" "${BS[@]}" "${CR[@]}"

assert "shared mode: proxy objects, one-container pod, policies" shared "$TMP/shared.yaml"
assert "per-agent mode: operator URL, no sidecar env, scoped quota, policies" pa "$TMP/pa.yaml"
render_fails "per-agent, no PriorityClass name fails the render" \
  "requires browserService.perAgent.priorityClass.name" "${PA[@]}" \
  --set browserService.perAgent.priorityClass.create=false --set browserService.perAgent.priorityClass.name=
assert "per-agent mode on Kubernetes 1.29: no preStop sleep" pa-old-kube "$TMP/pa-old-kube.yaml"
assert "caller rules on, per-agent: SA, read-only RBAC, API egress" pa-callers "$TMP/pa-callers.yaml"
assert "caller rules on, shared: SA, read-only RBAC, API egress" shared-callers "$TMP/shared-callers.yaml"
# S-467 (ADR-0029 D5): agent egress through the proxy.
AE=(--set agentEgress.enabled=true --set agentEgress.spoofDrillPassed=true --set agentEgress.spoofDrillPassedOn=2026-12-17)
render "$TMP/pa-agents.yaml" "${PA[@]}" "${CR[@]}" "${AE[@]}"
render "$TMP/shared-agents.yaml" "${BS[@]}" "${CR[@]}" "${AE[@]}"
assert "agent egress on, per-agent: proxy admits squad agent pods, operator env" pa-agents "$TMP/pa-agents.yaml"
assert "agent egress on, shared: proxy admits squad agent pods, operator env" shared-agents "$TMP/shared-agents.yaml"
render_fails "agent egress without caller rules fails the render" \
  "requires browserService.proxy.callerRules.enabled" "${PA[@]}" "${AE[@]}"
render_fails "agent egress without the browser service fails the render" \
  "requires browserService.enabled" "${BASE[@]}" "${AE[@]}"
render_fails "agent egress without the spoofing drill passed fails the render" \
  "requires agentEgress.spoofDrillPassed=true" "${PA[@]}" "${CR[@]}" --set agentEgress.enabled=true
render_fails "agent egress with the drill acknowledged as a string fails the render" \
  "requires agentEgress.spoofDrillPassed=true" "${PA[@]}" "${CR[@]}" --set agentEgress.enabled=true \
  --set-string agentEgress.spoofDrillPassed=true --set agentEgress.spoofDrillPassedOn=2026-12-17
render_fails "agent egress with the drill passed but no date fails the render" \
  "needs agentEgress.spoofDrillPassedOn" "${PA[@]}" "${CR[@]}" --set agentEgress.enabled=true \
  --set agentEgress.spoofDrillPassed=true
render_fails "agent egress as a string fails the render" \
  "must be an unquoted boolean" "${PA[@]}" "${CR[@]}" --set-string agentEgress.enabled=true
render_fails "caller rules on without apiServerCIDRs fails the render" \
  "callerRules.apiServerCIDRs must be set" "${PA[@]}" --set browserService.proxy.callerRules.enabled=true
render_fails "a grace period not above preStop + 30 s fails the render" \
  "must exceed preStopSleepSeconds" "${PA[@]}" --set browserService.proxy.terminationGracePeriodSeconds=33
render_fails "a preStop sleep that is not a whole number fails the render" \
  "must be a whole number of seconds" "${PA[@]}" --set browserService.proxy.preStopSleepSeconds=2.5
render_fails "a preStop sleep above 10 s fails the render" \
  "must be a whole number of seconds" "${PA[@]}" --set browserService.proxy.preStopSleepSeconds=11
render_fails "a proxy namespace equal to the browser namespace fails the render" \
  "browserService.proxy.namespace must differ" "${PA[@]}" --set browserService.proxy.namespace=skquad-browser
render_fails "a proxy namespace equal to the release namespace fails the render" \
  "browserService.proxy.namespace must differ" "${PA[@]}" --set browserService.proxy.namespace=skquad-system
render_fails "a proxy namespace that is not a DNS label fails the render" \
  "browserService.proxy.namespace must be a namespace name" "${PA[@]}" --set browserService.proxy.namespace=Egress_NS
render_fails "a proxy namespace readable through k8s-mcp fails the render" \
  "must not be in k8sMcp.readNamespaces" "${BS[@]}" --set 'k8sMcp.readNamespaces={skquad-system,skquad-egress}'
render_fails "the removed browserService.proxy.enabled=false fails the render" \
  "browserService.proxy.enabled was removed" "${BS[@]}" --set browserService.proxy.enabled=false
if cmp -s "$TMP/pa.yaml" "$TMP/pa-true.yaml"; then say "the removed browserService.proxy.enabled=true renders the default" PASS
else say "the removed browserService.proxy.enabled=true renders the default" FAIL; FAILS=$((FAILS+1)); fi
# Self-test: the assertions are not vacuous. An ipBlock in the via-proxy
# policy must be reported.
python3 - "$TMP/pa.yaml" "$TMP/pa-bad.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == "skquad-browser-egress-via-proxy":
        d["spec"]["egress"].append({"to": [{"ipBlock": {"cidr": "0.0.0.0/0"}}], "ports": [{"protocol": "TCP", "port": 443}]})
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: an ipBlock in the via-proxy policy is reported" pa "$TMP/pa-bad.yaml" \
  "via-proxy egress must not contain an ipBlock"
mutate() { # mutate <in> <out> <python statement on d (the named policy)> <policy>
  python3 - "$1" "$2" "$3" "$4" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == sys.argv[4]:
        exec(sys.argv[3])
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
}
mutate "$TMP/pa.yaml" "$TMP/m1.yaml" 'd["spec"]["egress"].append({"to": [{"namespaceSelector": {}}]})' skquad-http-proxy-egress
assert "self-test: an all-cluster rule in the proxy egress policy is reported" pa "$TMP/m1.yaml" \
  "proxy egress allows only DNS and public 80/443"
mutate "$TMP/pa.yaml" "$TMP/m2.yaml" 'd["spec"]["egress"] = [r for r in d["spec"]["egress"] if "namespaceSelector" not in r["to"][0]]' skquad-browser-egress-via-proxy
assert "self-test: a via-proxy policy without DNS is reported" pa "$TMP/m2.yaml" \
  "via-proxy egress lacks the kube-system DNS rule"
mutate "$TMP/pa.yaml" "$TMP/m3.yaml" 'd["spec"]["egress"][1]["to"][0]["podSelector"] = {}' skquad-browser-egress-via-proxy
assert "self-test: a via-proxy pod peer wider than the proxy is reported" pa "$TMP/m3.yaml" \
  "via-proxy egress must not contain an ipBlock or any rule"
python3 - "$TMP/pa.yaml" "$TMP/m4.yaml" <<'PY'
import copy, sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in list(docs):
    if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == "skquad-http-proxy-egress":
        legacy = copy.deepcopy(d)
        legacy["metadata"]["name"] = "skquad-browser-egress"
        legacy["metadata"]["namespace"] = "skquad-browser"
        legacy["spec"]["podSelector"] = {"matchLabels": {"app.kubernetes.io/component": "browser-service"}}
        docs.append(legacy)
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: a public-egress policy for browser pods is reported" pa "$TMP/m4.yaml" \
  "want only the via-proxy one"

mutate "$TMP/pa.yaml" "$TMP/m6.yaml" 'del d["spec"]["egress"][0]["to"][0]["podSelector"]' skquad-http-proxy-egress
assert "self-test: proxy DNS open to all of kube-system is reported" pa "$TMP/m6.yaml" \
  "proxy egress allows only DNS and public 80/443"
mutate "$TMP/pa.yaml" "$TMP/m7.yaml" 'del d["spec"]["egress"][0]["to"][0]["podSelector"]' skquad-browser-egress-via-proxy
assert "self-test: browser DNS open to all of kube-system is reported" pa "$TMP/m7.yaml" \
  "via-proxy egress must not contain an ipBlock or any rule"
mutate "$TMP/pa.yaml" "$TMP/m8.yaml" 'd["spec"]["egress"][0]["ports"][1]["endPort"] = 65535' skquad-browser-egress-via-proxy
assert "self-test: a port range on the browser DNS rule is reported" pa "$TMP/m8.yaml" \
  "via-proxy egress must not contain an ipBlock or any rule"
mutate "$TMP/pa.yaml" "$TMP/m9.yaml" 'd["spec"]["egress"][1]["ports"][1]["endPort"] = 8443' skquad-http-proxy-egress
assert "self-test: a port range on the proxy public egress is reported" pa "$TMP/m9.yaml" \
  "proxy egress allows only DNS and public 80/443"
python3 - "$TMP/pa.yaml" "$TMP/m5.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
docs.append({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
             "metadata": {"name": "allow-all-egress", "namespace": "skquad-browser"},
             "spec": {"podSelector": {}, "policyTypes": ["Egress"],
                      "egress": [{"to": [{"ipBlock": {"cidr": "0.0.0.0/0"}}], "ports": [{"protocol": "TCP", "port": 443}]}]}})
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: a namespace-wide egress allow policy is reported" pa "$TMP/m5.yaml" \
  "want only the via-proxy one"

python3 - "$TMP/pa-callers.yaml" "$TMP/m10.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "ClusterRole" and d["metadata"].get("labels", {}).get("app.kubernetes.io/component") == "http-proxy":
        d["rules"][0]["verbs"].append("delete")
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: a write verb in the proxy ClusterRole is reported" pa-callers "$TMP/m10.yaml" \
  "proxy ClusterRole must be read-only"
mutate "$TMP/pa-callers.yaml" "$TMP/m11.yaml" 'd["spec"]["egress"].append({"to": [{"ipBlock": {"cidr": "10.0.0.0/8"}}], "ports": [{"protocol": "TCP", "port": 6443}]})' skquad-http-proxy-egress
assert "self-test: an API egress rule to another CIDR is reported" pa-callers "$TMP/m11.yaml" \
  "proxy egress allows only DNS and public 80/443"
assert "self-test: the default render is not accepted as caller rules on" pa-callers "$TMP/pa.yaml" \
  "caller rules: proxy pod must run as its own ServiceAccount"
assert "self-test: caller rules alone are not accepted as agent egress on" pa-agents "$TMP/pa-callers.yaml" \
  "agent egress: proxy ingress lacks the rule"
assert "self-test: agent egress on is not accepted as off" pa-callers "$TMP/pa-agents.yaml" \
  "proxy ingress must come from browser pods only"
mutate "$TMP/pa-agents.yaml" "$TMP/m12.yaml" 'd["spec"]["ingress"][1]["from"][0]["namespaceSelector"] = {}' skquad-http-proxy-ingress
assert "self-test: agent pods admitted from every namespace are reported" pa-agents "$TMP/m12.yaml" \
  "proxy ingress must come from browser pods and squad agent pods only"

# ADR-0029 D7: the browser peer of the proxy ingress must name the browser
# namespace; a bare podSelector would match pods in the proxy namespace.
mutate "$TMP/pa.yaml" "$TMP/m13.yaml" 'del d["spec"]["ingress"][0]["from"][0]["namespaceSelector"]' skquad-http-proxy-ingress
assert "self-test: a proxy ingress peer without the browser namespace is reported" pa "$TMP/m13.yaml" \
  "proxy ingress must come from browser pods only"
mutate "$TMP/pa.yaml" "$TMP/m14.yaml" 'd["spec"]["egress"][1]["to"][0]["namespaceSelector"] = {}' skquad-browser-egress-via-proxy
assert "self-test: a via-proxy peer in every namespace is reported" pa "$TMP/m14.yaml" \
  "via-proxy egress must not contain an ipBlock or any rule"
python3 - "$TMP/pa.yaml" "$TMP/m15.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "Deployment" and d["metadata"]["name"].endswith("-http-proxy"):
        d["metadata"]["name"] = d["metadata"]["name"].replace("http-proxy", "browser-proxy")
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: a proxy object under the old name is reported" pa "$TMP/m15.yaml" \
  "still carries the browser-proxy name"

if [[ $FAILS -gt 0 ]]; then echo "$FAILS assertion(s) failed"; exit 1; fi
echo "all assertions passed"

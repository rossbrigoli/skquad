#!/usr/bin/env bash
# check_browser_proxy_template.sh — S-376 (ADR-0027) chart-shape assertions
# for the shared browser-proxy Deployment.
#
# Renders the chart with `helm template` and asserts:
#
#   1. browserService.proxy.enabled off (default), shared and per-agent
#      modes: no browser-proxy objects, no SKQUAD_BROWSER_SHARED_PROXY_URL,
#      the shared Deployment keeps its sidecar, the legacy egress policy has
#      no label split, and the per-agent quota keeps its old name.
#      (BASE_REF=<git ref> additionally checks the flag-off renders are
#      byte-identical to that ref; CI does not set it.)
#   2. proxy on, shared mode:
#      - Deployment component=browser-proxy, no replicas (the HPA owns it),
#        restricted pod and container security, no SA token, no service
#        links, CPU request and limit, memory limit, tcpSocket probes;
#      - Service, HPA (2..6 on CPU, scale-down one pod at a time) and PDB
#        (maxUnavailable 1) all select the proxy pods;
#      - the shared browser-service pod has one container, BROWSER_PROXY is
#        the proxy Service URL, and the egress label is on the template,
#        not the selector;
#   3. proxy on, per-agent mode: the operator gets the proxy URL and keeps
#      the sidecar image/port/resources env (older operators need them);
#      the quota is renamed and scoped to the browser PriorityClass;
#      rendering fails without a PriorityClass name.
#   4. both modes, by evaluating the rendered selectors against pod labels:
#      a browser pod with the egress label is selected by the via-proxy
#      policy (DNS + proxy pods on the proxy port, no ipBlock) and NOT by
#      the legacy public-egress policy; a browser pod without it (built by
#      an older operator) is selected by the legacy policy only; proxy
#      pods are selected by the proxy ingress policy (from browser pods
#      only) and the proxy egress policy (public 80/443 minus every denied
#      and cluster CIDR), and by no browser-service policy.
#   5. self-tests: an ipBlock or a wide pod peer in the via-proxy policy, a
#      via-proxy policy without DNS, an all-cluster rule in the proxy
#      egress policy, and a typo in the legacy DoesNotExist key are all
#      reported.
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

BASE=(--set toolGateway.internalToken=x --set apiServer.authMode=oidc)
BS=("${BASE[@]}" --set browserService.enabled=true --set browserService.internalToken=x)
PA=("${BS[@]}" --set browserService.perAgent.enabled=true --set browserService.perAgent.tokenKeySecret.name=skquad-browser-k)
ON=(--set browserService.proxy.enabled=true)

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
PROXY_PORT = 8888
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
proxy_dep = find("Deployment", ns=BNS, suffix="-browser-proxy")
shared_dep = find("Deployment", ns=BNS, suffix="-browser-service")
op = one("Deployment", suffix="-operator")
op_env = env_of(op) if op else {}

if mode.startswith("off"):
    if proxy_dep or find("HorizontalPodAutoscaler", ns=BNS) or find("PodDisruptionBudget", ns=BNS):
        errs.append("proxy off: browser-proxy objects rendered")
    if "SKQUAD_BROWSER_SHARED_PROXY_URL" in op_env:
        errs.append("proxy off: operator has SKQUAD_BROWSER_SHARED_PROXY_URL")
    for name in ("skquad-browser-egress-via-proxy", "skquad-browser-proxy-ingress", "skquad-browser-proxy-egress"):
        if name in pols:
            errs.append(f"proxy off: {name} rendered")
    eg = pols.get("skquad-browser-egress")
    if not eg or eg["spec"]["podSelector"].get("matchExpressions"):
        errs.append("proxy off: legacy egress policy missing or label-split")
    if mode == "off-shared":
        names = [c["name"] for d in shared_dep for c in d["spec"]["template"]["spec"]["containers"]]
        if names != ["browser-service", "browser-proxy"]:
            errs.append(f"proxy off: shared pod containers = {names}")
    if mode == "off-pa":
        if [q["metadata"]["name"] for q in find("ResourceQuota", ns=BNS)] != ["skquad-browser-per-agent"]:
            errs.append("proxy off: per-agent quota renamed")
else:
    per_agent = mode == "on-pa"
    url = None
    dep = proxy_dep[0] if len(proxy_dep) == 1 else None
    if dep is None:
        errs.append(f"expected one browser-proxy Deployment, got {len(proxy_dep)}")
    else:
        tl = dep["spec"]["template"]["metadata"]["labels"]
        if tl.get("app.kubernetes.io/component") != "browser-proxy":
            errs.append("proxy pods must carry component=browser-proxy")
        if not selects(dep["spec"]["selector"], tl):
            errs.append("proxy Deployment selector does not match its template")
        if "replicas" in dep["spec"]:
            errs.append("proxy Deployment sets replicas; the HPA owns the count")
        ru = dep["spec"].get("strategy", {}).get("rollingUpdate", {})
        if ru.get("maxUnavailable") != 0:
            errs.append("proxy rollout must keep every replica (maxUnavailable 0)")
        ps = dep["spec"]["template"]["spec"]
        if ps.get("automountServiceAccountToken") is not False or ps.get("enableServiceLinks") is not False:
            errs.append("proxy pod must not mount a SA token or get service links")
        sc = ps.get("securityContext") or {}
        if sc.get("runAsNonRoot") is not True or (sc.get("seccompProfile") or {}).get("type") != "RuntimeDefault":
            errs.append("proxy pod security context is not restricted")
        if (ps.get("terminationGracePeriodSeconds") or 30) <= 30:
            errs.append("proxy terminationGracePeriodSeconds must exceed the 30 s drain")
        cs = ps["containers"]
        if [c["name"] for c in cs] != ["browser-proxy"]:
            errs.append("proxy pod must have exactly the browser-proxy container")
        else:
            c = cs[0]
            csc = c.get("securityContext") or {}
            if csc.get("allowPrivilegeEscalation") is not False or csc.get("readOnlyRootFilesystem") is not True or csc.get("capabilities", {}).get("drop") != ["ALL"]:
                errs.append("proxy container security context is not hardened")
            r = c.get("resources") or {}
            if not r.get("requests", {}).get("cpu") or not r.get("limits", {}).get("cpu") or not r.get("limits", {}).get("memory"):
                errs.append("proxy container needs CPU request+limit and a memory limit (HPA, Sonar)")
            for p in ("readinessProbe", "livenessProbe"):
                if "tcpSocket" not in (c.get(p) or {}):
                    errs.append(f"proxy {p} must be tcpSocket (older images have no /healthz)")
            ports = [p["containerPort"] for p in c.get("ports") or []]
            if ports != [PROXY_PORT]:
                errs.append(f"proxy container ports = {ports}")
        svc = one("Service", ns=BNS, suffix="-browser-proxy")
        if svc:
            if not selects({"matchLabels": svc["spec"]["selector"]}, tl):
                errs.append("proxy Service does not select the proxy pods")
            if [p["port"] for p in svc["spec"]["ports"]] != [PROXY_PORT] or svc["spec"].get("type") != "ClusterIP":
                errs.append("proxy Service must be ClusterIP on the proxy port")
            url = f"http://{svc['metadata']['name']}.{BNS}.svc.cluster.local:{PROXY_PORT}"
        hpa = one("HorizontalPodAutoscaler", ns=BNS)
        if hpa:
            s = hpa["spec"]
            if s["scaleTargetRef"]["name"] != dep["metadata"]["name"] or s["minReplicas"] != 2 or s["maxReplicas"] != 6:
                errs.append(f"HPA must target the proxy with 2..6 replicas, got {s['scaleTargetRef']['name']} {s['minReplicas']}..{s['maxReplicas']}")
            if [m["resource"]["name"] for m in s.get("metrics", []) if m["type"] == "Resource"] != ["cpu"]:
                errs.append("HPA must scale on CPU")
            pol = (s.get("behavior") or {}).get("scaleDown", {}).get("policies") or []
            if pol != [{"type": "Pods", "value": 1, "periodSeconds": 300}]:
                errs.append(f"HPA scale-down must be one pod per 5 min, got {pol}")
        pdb = one("PodDisruptionBudget", ns=BNS)
        if pdb and (pdb["spec"].get("maxUnavailable") != 1 or not selects(pdb["spec"]["selector"], tl)):
            errs.append("PDB must select the proxy pods with maxUnavailable 1")

    # Browser pods: the shared Deployment's template, or the labels the
    # operator puts on per-agent pods (new operator: with the egress label;
    # older operator: without).
    if per_agent:
        if shared_dep:
            errs.append("per-agent mode renders the shared browser Deployment")
        if url and op_env.get("SKQUAD_BROWSER_SHARED_PROXY_URL") != url:
            errs.append(f"operator SKQUAD_BROWSER_SHARED_PROXY_URL = {op_env.get('SKQUAD_BROWSER_SHARED_PROXY_URL')!r}, want {url!r}")
        for k in ("SKQUAD_BROWSER_PROXY_IMAGE", "SKQUAD_BROWSER_PROXY_PORT", "SKQUAD_BROWSER_PROXY_RESOURCES"):
            if k not in op_env:
                errs.append(f"operator lost {k}; an older operator image requires it")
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

    def egress_selecting(labels):
        return sorted(n for n, p in pols.items() if "Egress" in p["spec"].get("policyTypes", []) and p["spec"]["podSelector"] != {} and selects(p["spec"]["podSelector"], labels))
    def ingress_selecting(labels):
        return sorted(n for n, p in pols.items() if "Ingress" in p["spec"].get("policyTypes", []) and p["spec"]["podSelector"] != {} and selects(p["spec"]["podSelector"], labels))

    if new_pod.get("app.kubernetes.io/component") != "browser-service":
        errs.append("browser pods must carry component=browser-service (proxy ingress admits only those)")
    if egress_selecting(new_pod) != ["skquad-browser-egress-via-proxy"]:
        errs.append(f"proxy-egress browser pod: egress policies = {egress_selecting(new_pod)}, want only the via-proxy one")
    if egress_selecting(old_pod) != ["skquad-browser-egress"]:
        errs.append(f"legacy (sidecar) browser pod: egress policies = {egress_selecting(old_pod)}, want only the legacy one")
    if "skquad-browser-ingress-from-tool-gateway" not in ingress_selecting(new_pod):
        errs.append("browser pods lost ingress from the tool-gateway")
    if egress_selecting(proxy_pod) != ["skquad-browser-proxy-egress"] or ingress_selecting(proxy_pod) != ["skquad-browser-proxy-ingress"]:
        errs.append(f"proxy pods: egress {egress_selecting(proxy_pod)} ingress {ingress_selecting(proxy_pod)}, want only the proxy policies")

    KUBE_SYSTEM = {"kubernetes.io/metadata.name": "kube-system"}
    def dns_rule(rule):
        """Exactly kube-system on UDP and TCP 53."""
        peers = rule.get("to") or []
        return (len(peers) == 1 and set(peers[0]) == {"namespaceSelector"}
                and peers[0]["namespaceSelector"].get("matchLabels") == KUBE_SYSTEM
                and not peers[0]["namespaceSelector"].get("matchExpressions")
                and sorted((p.get("protocol"), p["port"]) for p in rule.get("ports") or []) == [("TCP", 53), ("UDP", 53)])

    vp = pols.get("skquad-browser-egress-via-proxy")
    if vp:
        seen_dns = seen_proxy = False
        for rule in vp["spec"]["egress"]:
            peers = rule.get("to") or []
            if dns_rule(rule):
                seen_dns = True
            elif (len(peers) == 1 and set(peers[0]) == {"podSelector"}
                  and selects(peers[0]["podSelector"], proxy_pod)
                  and not selects(peers[0]["podSelector"], new_pod)
                  and not selects(peers[0]["podSelector"], old_pod)
                  and [p["port"] for p in rule.get("ports") or []] == [PROXY_PORT]):
                seen_proxy = True
            else:
                errs.append(f"via-proxy egress must not contain an ipBlock or any rule but DNS and the proxy pods on the proxy port, got {rule}")
        if not seen_dns:
            errs.append("via-proxy egress lacks the kube-system DNS rule (Chromium could not resolve the proxy)")
        if not seen_proxy:
            errs.append("via-proxy egress lacks the rule to the proxy pods on the proxy port")
    pi = pols.get("skquad-browser-proxy-ingress")
    if pi:
        for rule in pi["spec"]["ingress"]:
            for peer in rule.get("from") or [{}]:
                # Both kinds of browser pod (with and without the egress
                # label) must be admitted, and nothing else.
                if set(peer) != {"podSelector"} or not selects(peer["podSelector"], new_pod) or not selects(peer["podSelector"], old_pod) or selects(peer["podSelector"], proxy_pod):
                    errs.append(f"proxy ingress must come from browser pods only, got {peer}")
            if [p["port"] for p in rule.get("ports") or []] != [PROXY_PORT]:
                errs.append("proxy ingress must be the proxy port only")
    pe = pols.get("skquad-browser-proxy-egress")
    if pe:
        seen_dns = seen_net = False
        for rule in pe["spec"]["egress"]:
            peers = rule.get("to") or []
            if dns_rule(rule):
                seen_dns = True
            elif (len(peers) == 1 and set(peers[0]) == {"ipBlock"}
                  and peers[0]["ipBlock"].get("cidr") == "0.0.0.0/0"
                  and sorted(peers[0]["ipBlock"].get("except") or []) == sorted(DENIED)
                  and sorted(p["port"] for p in rule.get("ports") or []) == [80, 443]):
                seen_net = True
            else:
                errs.append(f"proxy egress allows only DNS and public 80/443 minus every denied CIDR, got {rule}")
        if not (seen_dns and seen_net):
            errs.append("proxy egress lacks its DNS rule or its public 80/443 rule")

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

render "$TMP/off-shared.yaml" "${BS[@]}"
render "$TMP/off-pa.yaml" "${PA[@]}"
render "$TMP/on-shared.yaml" "${BS[@]}" "${ON[@]}"
render "$TMP/on-pa.yaml" "${PA[@]}" "${ON[@]}"

assert "proxy off, shared mode: nothing S-376 renders" off-shared "$TMP/off-shared.yaml"
assert "proxy off, per-agent mode: nothing S-376 renders" off-pa "$TMP/off-pa.yaml"
assert "proxy on, shared mode: proxy objects, one-container pod, policies" on-shared "$TMP/on-shared.yaml"
assert "proxy on, per-agent mode: operator URL, scoped quota, policies" on-pa "$TMP/on-pa.yaml"
render_fails "proxy on, per-agent, no PriorityClass name fails the render" \
  "requires browserService.perAgent.priorityClass.name" "${PA[@]}" "${ON[@]}" \
  --set browserService.perAgent.priorityClass.create=false --set browserService.perAgent.priorityClass.name=
# Self-test: the assertions are not vacuous. An ipBlock in the via-proxy
# policy must be reported.
python3 - "$TMP/on-pa.yaml" "$TMP/on-pa-bad.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == "skquad-browser-egress-via-proxy":
        d["spec"]["egress"].append({"to": [{"ipBlock": {"cidr": "0.0.0.0/0"}}], "ports": [{"protocol": "TCP", "port": 443}]})
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: an ipBlock in the via-proxy policy is reported" on-pa "$TMP/on-pa-bad.yaml" \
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
mutate "$TMP/on-pa.yaml" "$TMP/m1.yaml" 'd["spec"]["egress"].append({"to": [{"namespaceSelector": {}}]})' skquad-browser-proxy-egress
assert "self-test: an all-cluster rule in the proxy egress policy is reported" on-pa "$TMP/m1.yaml" \
  "proxy egress allows only DNS and public 80/443"
mutate "$TMP/on-pa.yaml" "$TMP/m2.yaml" 'd["spec"]["egress"] = [r for r in d["spec"]["egress"] if "podSelector" in r["to"][0]]' skquad-browser-egress-via-proxy
assert "self-test: a via-proxy policy without DNS is reported" on-pa "$TMP/m2.yaml" \
  "via-proxy egress lacks the kube-system DNS rule"
mutate "$TMP/on-pa.yaml" "$TMP/m3.yaml" 'd["spec"]["egress"][1]["to"][0]["podSelector"] = {}' skquad-browser-egress-via-proxy
assert "self-test: a via-proxy pod peer wider than the proxy is reported" on-pa "$TMP/m3.yaml" \
  "via-proxy egress must not contain an ipBlock or any rule"
mutate "$TMP/on-pa.yaml" "$TMP/m4.yaml" 'd["spec"]["podSelector"]["matchExpressions"][0]["key"] = "skquad.io/browser-egres"' skquad-browser-egress
assert "self-test: a typo in the legacy DoesNotExist key is reported" on-pa "$TMP/m4.yaml" \
  "want only the via-proxy one"

if [[ -n "${BASE_REF:-}" ]]; then
  BASE_DIR="$TMP/base"
  git -C "$DIR/.." worktree add -q --detach "$BASE_DIR" "$BASE_REF" >/dev/null 2>&1 \
    || { echo "cannot check out $BASE_REF" >&2; exit 2; }
  for m in shared pa; do
    if [[ $m == shared ]]; then args=("${BS[@]}"); else args=("${PA[@]}"); fi
    helm template skquad "$BASE_DIR/charts/skquad" --namespace "$NS" "${args[@]}" > "$TMP/base-$m.yaml" 2>/dev/null
    if cmp -s "$TMP/base-$m.yaml" "$TMP/off-$m.yaml"; then say "proxy off, $m mode: render identical to $BASE_REF" PASS
    else say "proxy off, $m mode: render identical to $BASE_REF" FAIL; FAILS=$((FAILS+1)); fi
  done
  git -C "$DIR/.." worktree remove --force "$BASE_DIR" >/dev/null 2>&1
fi

if [[ $FAILS -gt 0 ]]; then echo "$FAILS assertion(s) failed"; exit 1; fi
echo "all assertions passed"

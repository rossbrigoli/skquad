#!/usr/bin/env bash
# check_browser_per_agent_template.sh — S-375 chart-shape assertions for
# per-agent browser pods (docs/browser-per-agent.md §5).
#
# Renders the chart with `helm template` and asserts:
#
#   1. browserService off (default): nothing S-375 renders — no browser
#      Role, no SKQUAD_BROWSER_* env on the operator or CP, no quota or
#      PriorityClass.
#   2. browserService on, perAgent off: the shared browser-service
#      Deployment and Service render, the two browser allow
#      NetworkPolicies select the chart's selectorLabels as before, the
#      operator gets only SKQUAD_BROWSER_NAMESPACE and _NAME_PREFIX
#      (cleanup) and its namespaced Role, and no per-agent env, quota or
#      PriorityClass exists.
#   3. perAgent on:
#      - the shared Deployment and Service are gone;
#      - the CP, operator and gateway carry SKQUAD_BROWSER_PER_AGENT=true,
#        the operator carries the full SKQUAD_BROWSER_* set, the gateway
#        agrees with it on namespace, prefix, port and K, and K (and the
#        gateway's previous K) come from optional secretKeyRefs, never an
#        inline value;
#      - the ingress allow policy selects on the component label alone and
#        the egress one on the component and S-376 egress labels, so both
#        match the operator's per-agent pod labels, and the tool-gateway's
#        egress policy reaches them on the port; the http-proxy egress (in
#        its own namespace) still excludes every denied CIDR;
#      - a ResourceQuota caps pods and limits.memory, and the per-agent
#        browser memory limit fits maxPods times under it;
#      - the PriorityClass renders below 0 (agent and CP pods run at 0),
#        with preemptionPolicy Never;
#      - the operator's Role in the browser namespace covers Services
#        (get list create update patch delete) and Pods (get list);
#   4. perAgent on FAILS the render without tokenKeySecret.name, and with
#      browserService.namespace in k8sMcp.readNamespaces (any agent with a
#      k8s-mcp grant could read every agent's browser pods and logs), and
#      with perAgent.namespace other than browser or squad.
#   5. self-test: a policy that misses per-agent pods is reported.
#   6. perAgent.namespace=squad (ADR-0030): the operator and gateway both
#      get SKQUAD_BROWSER_PER_AGENT_NAMESPACE=squad, the operator the proxy
#      pods' namespace and labels (matching the proxy Deployment); the
#      gateway's egress and the proxy's ingress reach browser pods in squad
#      namespaces; the skquad-operator-squad-browser ClusterRole holds only
#      Services and pod reads, and the operator may only get and bind it by
#      name. In browser mode none of the squad rules render.
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0

say() { printf '%-70s %s\n' "$1" "$2"; }

command -v helm >/dev/null 2>&1 || { echo "helm not installed" >&2; exit 2; }
python3 -c 'import yaml' 2>/dev/null || { echo "python3 with PyYAML required" >&2; exit 2; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

BASE=(--set toolGateway.internalToken=x --set apiServer.authMode=oidc)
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
errs = []

def find(kind, name=None, ns=None, contains=None):
    out = []
    for d in docs:
        if d.get("kind") != kind:
            continue
        m = d.get("metadata", {})
        if name is not None and m.get("name") != name:
            continue
        if contains is not None and contains not in m.get("name", ""):
            continue
        if ns is not None and m.get("namespace") != ns:
            continue
        out.append(d)
    return out

def deployment_env(suffix):
    deps = [d for d in find("Deployment") if d["metadata"]["name"].endswith(suffix)]
    if len(deps) != 1:
        errs.append(f"expected one Deployment *{suffix}, got {len(deps)}")
        return {}
    env = {}
    for c in deps[0]["spec"]["template"]["spec"]["containers"]:
        for e in c.get("env", []) or []:
            env[e["name"]] = e
    return env

def browser_env(env):
    return sorted(k for k in env if k.startswith("SKQUAD_BROWSER_") and k != "SKQUAD_BROWSER_INTERNAL_TOKEN")

op = deployment_env("-operator")
cp = deployment_env("-api-server")
gw = deployment_env("-tool-gateway")
shared_dep = [d for d in find("Deployment", ns=BNS) if d["metadata"]["name"].endswith("-browser-service")]
shared_svc = [s for s in find("Service", ns=BNS) if s["metadata"]["name"].endswith("-browser-service")]
quota = find("ResourceQuota", ns=BNS)
pclass = find("PriorityClass")
role = [r for r in find("Role", ns=BNS) if r["metadata"]["name"].endswith("-operator-browser")]
squad_role = find("ClusterRole", name="skquad-operator-squad-browser")
pols = {p["metadata"]["name"]: p for p in find("NetworkPolicy", ns=BNS)}
ALLOW = ["skquad-browser-ingress-from-tool-gateway", "skquad-browser-egress-via-proxy"]
COMPONENT = {"app.kubernetes.io/component": "browser-service"}
EGRESS_LABEL = {"skquad.io/browser-egress": "proxy"}

if mode == "off":
    if browser_env(op) or browser_env(cp) or browser_env(gw):
        errs.append(f"S-375 env rendered with browserService off: {browser_env(op) + browser_env(cp) + browser_env(gw)}")
    if role or quota or pclass or squad_role:
        errs.append("browser Role/ClusterRole/quota/PriorityClass rendered with browserService off")

elif mode == "shared":
    if browser_env(op) != ["SKQUAD_BROWSER_NAMESPACE", "SKQUAD_BROWSER_NAME_PREFIX", "SKQUAD_BROWSER_PER_AGENT_NAMESPACE"]:
        errs.append(f"operator env with perAgent off must be the namespace, name prefix and namespace mode only (cleanup), got {browser_env(op)}")
    if not squad_role:
        errs.append("skquad-operator-squad-browser ClusterRole missing with browserService on (cleanup after a switch back needs it)")
    elif op["SKQUAD_BROWSER_NAMESPACE"].get("value") != BNS:
        errs.append("SKQUAD_BROWSER_NAMESPACE is not the browser namespace")
    if browser_env(cp) or browser_env(gw):
        errs.append(f"CP/gateway have S-375 env with perAgent off: {browser_env(cp) + browser_env(gw)}")
    if len(shared_dep) != 1 or len(shared_svc) != 1:
        errs.append("shared browser-service Deployment/Service missing with perAgent off")
    if quota or pclass:
        errs.append("quota/PriorityClass rendered with perAgent off")
    if len(role) != 1:
        errs.append("operator browser Role missing with browserService on (cleanup needs it)")
    for n in ALLOW:
        sel = pols.get(n, {}).get("spec", {}).get("podSelector", {}).get("matchLabels", {})
        if "app.kubernetes.io/instance" not in sel or sel.get("app.kubernetes.io/component") != "browser-service":
            errs.append(f"{n}: perAgent off must keep selectorLabels + component, got {sel}")

elif mode in ("perAgent", "squad"):
    want_mode = "squad" if mode == "squad" else "browser"
    for who, env in (("operator", op), ("gateway", gw)):
        if env.get("SKQUAD_BROWSER_PER_AGENT_NAMESPACE", {}).get("value") != want_mode:
            errs.append(f"{who} SKQUAD_BROWSER_PER_AGENT_NAMESPACE is not {want_mode}")
    if op.get("SKQUAD_OPERATOR_SERVICE_ACCOUNT_NAME", {}).get("value") != "skquad-operator":
        errs.append("operator lacks SKQUAD_OPERATOR_SERVICE_ACCOUNT_NAME (the subject of its squad browser binding)")
    import json as _json
    proxy_dep = [d for d in find("Deployment", ns="skquad-egress") if d["metadata"]["name"].endswith("-http-proxy")]
    want_labels = proxy_dep[0]["spec"]["template"]["metadata"]["labels"] if proxy_dep else {}
    got_labels = _json.loads(op.get("SKQUAD_BROWSER_PROXY_POD_LABELS", {}).get("value") or "{}")
    if not got_labels or any(want_labels.get(k) != v for k, v in got_labels.items()):
        errs.append(f"SKQUAD_BROWSER_PROXY_POD_LABELS {got_labels} do not select the proxy pods {want_labels}")
    if op.get("SKQUAD_BROWSER_PROXY_NAMESPACE", {}).get("value") != "skquad-egress":
        errs.append("SKQUAD_BROWSER_PROXY_NAMESPACE is not the proxy namespace")
    squad_peer = lambda peer: (peer.get("namespaceSelector", {}).get("matchExpressions") == [{"key": "skquad.io/squad-id", "operator": "Exists"}]
                               and peer.get("podSelector", {}).get("matchLabels") == COMPONENT)
    gwpol = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-tool-gateway-egress")]
    gw_squad = [r for r in (gwpol[0]["spec"].get("egress", []) if gwpol else []) if any(squad_peer(x) for x in r.get("to", []))]
    proxy_in = find("NetworkPolicy", name="skquad-http-proxy-ingress", ns="skquad-egress")
    px_squad = [r for r in (proxy_in[0]["spec"].get("ingress", []) if proxy_in else []) if any(squad_peer(x) for x in r.get("from", []))]
    if mode == "squad":
        if len(gw_squad) != 1 or [pp.get("port") for pp in gw_squad[0].get("ports", [])] != [8090]:
            errs.append("tool-gateway egress does not reach browser pods in squad namespaces on 8090 only")
        if len(px_squad) != 1 or [pp.get("port") for pp in px_squad[0].get("ports", [])] != [8888]:
            errs.append("http-proxy ingress does not admit browser pods from squad namespaces on 8888 only")
    elif gw_squad or px_squad:
        errs.append("squad-namespace browser rules rendered in browser mode")
    if not squad_role:
        errs.append("skquad-operator-squad-browser ClusterRole missing")
    else:
        got = {}
        for r in squad_role[0]["rules"]:
            for res in r["resources"]:
                got.setdefault(res, set()).update(r["verbs"])
        if got != {"services": {"get", "list", "create", "update", "patch", "delete"}, "pods": {"get", "list"}}:
            errs.append(f"skquad-operator-squad-browser grants {got}")
    opcr = [d for d in find("ClusterRole") if d["metadata"]["name"] == "skquad-operator"]
    bind_ok = binding_ok = False
    for r in (opcr[0]["rules"] if opcr else []):
        names = r.get("resourceNames") or []
        if "clusterroles" in r.get("resources", []) and "skquad-operator-squad-browser" in names and set(r["verbs"]) == {"get", "bind"}:
            bind_ok = True
        if "rolebindings" in r.get("resources", []) and "skquad-operator-squad-browser" in names:
            binding_ok = True
        if "clusterroles" in r.get("resources", []) and "bind" in r.get("verbs", []) and not names:
            errs.append("the operator may bind any ClusterRole")
    if not bind_ok or not binding_ok:
        errs.append("the operator cannot get+bind skquad-operator-squad-browser by name, or manage its binding")
if mode in ("perAgent", "squad"):
    if shared_dep or shared_svc:
        errs.append("shared browser-service Deployment/Service still rendered with perAgent on")
    if cp.get("SKQUAD_BROWSER_PER_AGENT", {}).get("value") != "true":
        errs.append("CP lacks SKQUAD_BROWSER_PER_AGENT=true")
    want = ["SKQUAD_BROWSER_EXECUTABLE", "SKQUAD_BROWSER_IDLE_CAP_MINUTES", "SKQUAD_BROWSER_IMAGE_PULL_POLICY",
            "SKQUAD_BROWSER_MAX_LIFETIME_HOURS", "SKQUAD_BROWSER_MAX_PER_SQUAD", "SKQUAD_BROWSER_NAMESPACE",
            "SKQUAD_BROWSER_NAME_PREFIX", "SKQUAD_BROWSER_NODE_SELECTOR", "SKQUAD_BROWSER_PER_AGENT",
            "SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "SKQUAD_BROWSER_PORT", "SKQUAD_BROWSER_PRIORITY_CLASS",
            "SKQUAD_BROWSER_PROXY_NAMESPACE", "SKQUAD_BROWSER_PROXY_POD_LABELS", "SKQUAD_BROWSER_RESOURCES",
            "SKQUAD_BROWSER_RUNTIME_CLASS", "SKQUAD_BROWSER_SERVICE_IMAGE", "SKQUAD_BROWSER_SHARED_PROXY_URL",
            "SKQUAD_BROWSER_TOKEN_KEY", "SKQUAD_BROWSER_TOLERATIONS"]
    if browser_env(op) != want:
        errs.append(f"operator S-375 env mismatch: missing {sorted(set(want) - set(browser_env(op)))}, "
                    f"extra {sorted(set(browser_env(op)) - set(want))}")
    if op.get("SKQUAD_BROWSER_PER_AGENT", {}).get("value") != "true":
        errs.append("operator lacks SKQUAD_BROWSER_PER_AGENT=true")
    gw_want = ["SKQUAD_BROWSER_NAMESPACE", "SKQUAD_BROWSER_NAME_PREFIX", "SKQUAD_BROWSER_PER_AGENT",
               "SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "SKQUAD_BROWSER_PORT", "SKQUAD_BROWSER_TOKEN_KEY",
               "SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS"]
    if browser_env(gw) != gw_want:
        errs.append(f"gateway S-375 env mismatch: got {browser_env(gw)}")
    for name in ("SKQUAD_BROWSER_NAMESPACE", "SKQUAD_BROWSER_NAME_PREFIX", "SKQUAD_BROWSER_PORT", "SKQUAD_BROWSER_PER_AGENT_NAMESPACE"):
        if gw.get(name, {}).get("value") != op.get(name, {}).get("value"):
            errs.append(f"gateway and operator disagree on {name}")
    for name in ("SKQUAD_BROWSER_TOKEN_KEY", "SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS"):
        ref = gw.get(name, {}).get("valueFrom", {}).get("secretKeyRef", {})
        if "value" in gw.get(name, {}) or not ref.get("name") or ref.get("optional") is not True:
            errs.append(f"gateway {name} must come from an optional secretKeyRef, never inline")
    if gw.get("SKQUAD_BROWSER_TOKEN_KEY", {}).get("valueFrom") != op.get("SKQUAD_BROWSER_TOKEN_KEY", {}).get("valueFrom"):
        errs.append("gateway and operator read K from different Secret keys")
    k = op.get("SKQUAD_BROWSER_TOKEN_KEY", {})
    ref = k.get("valueFrom", {}).get("secretKeyRef", {})
    if "value" in k or not ref.get("name") or ref.get("optional") is not True:
        errs.append("SKQUAD_BROWSER_TOKEN_KEY must come from an optional secretKeyRef, never inline")
    for n, want_sel in zip(ALLOW, (COMPONENT, dict(COMPONENT, **EGRESS_LABEL))):
        sel = pols.get(n, {}).get("spec", {}).get("podSelector", {}).get("matchLabels", {})
        if sel != want_sel:
            errs.append(f"{n}: perAgent on must select {want_sel}, got {sel}")
    # The operator's per-agent pod labels must be matched by both allow policies.
    pod_labels = {"app.kubernetes.io/managed-by": "skquad-operator", "app.kubernetes.io/component": "browser-service",
                  "skquad.io/browser-mode": "per-agent", "skquad.io/browser-agent-id": "x",
                  "skquad.io/browser-egress": "proxy"}
    for n in ALLOW:
        sel = pols.get(n, {}).get("spec", {}).get("podSelector", {}).get("matchLabels", {})
        if not sel or any(pod_labels.get(a) != b for a, b in sel.items()):
            errs.append(f"{n} does not select per-agent browser pods")
    # The gateway's own egress must reach per-agent pods on the port.
    gwpol = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-tool-gateway-egress")]
    reach = False
    for r in (gwpol[0]["spec"].get("egress", []) if gwpol else []):
        ports = [pp.get("port") for pp in r.get("ports", [])]
        for peer in r.get("to", []):
            ns = peer.get("namespaceSelector", {}).get("matchLabels", {}).get("kubernetes.io/metadata.name")
            sel = peer.get("podSelector", {}).get("matchLabels")
            if ns == BNS and sel and all(pod_labels.get(a) == b for a, b in sel.items()) and 8090 in ports:
                reach = True
    if not reach:
        errs.append("tool-gateway egress does not reach per-agent browser pods on 8090")
    if pols.get("skquad-browser-default-deny", {}).get("spec", {}).get("podSelector") != {}:
        errs.append("default-deny policy no longer selects every pod")
    proxy_egress = [d for d in find("NetworkPolicy", name="skquad-http-proxy-egress") if d["metadata"].get("namespace") == "skquad-egress"]
    egress = proxy_egress[0]["spec"]["egress"] if len(proxy_egress) == 1 else []
    excepts = [x for r in egress for t in r.get("to", []) for x in t.get("ipBlock", {}).get("except", [])]
    for cidr in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16"):
        if cidr not in excepts:
            errs.append(f"http-proxy egress no longer excludes {cidr}")
    if len(quota) != 1:
        errs.append("ResourceQuota missing with perAgent on")
    else:
        hard = quota[0]["spec"]["hard"]
        if "pods" not in hard or "limits.memory" not in hard:
            errs.append(f"quota must cap pods and limits.memory, got {sorted(hard)}")
        else:
            import json
            def mi(q):
                q = str(q)
                for suf, mul in (("Gi", 1024), ("Mi", 1), ("G", 1000 / 1.048576), ("M", 1 / 1.048576)):
                    if q.endswith(suf):
                        return float(q[:-len(suf)]) * mul
                return float(q) / 1048576
            res = json.loads(op["SKQUAD_BROWSER_RESOURCES"]["value"])
            b = res.get("limits", {}).get("memory")
            if not b:
                errs.append("the browser container needs a memory limit (the quota tracks limits.memory)")
            elif int(hard["pods"]) * mi(b) > mi(hard["limits.memory"]):
                errs.append("memoryQuota is below maxPods × the browser memory limit")
    if len(pclass) != 1 or pclass[0].get("preemptionPolicy") != "Never":
        errs.append("PriorityClass missing or able to preempt")
    elif int(pclass[0].get("value", 0)) >= 0:
        errs.append("browser PriorityClass does not rank below agent and CP pods (they run at priority 0)")
    opdep = [d for d in find("Deployment") if d["metadata"]["name"].endswith("-operator")]
    if not opdep or not (opdep[0]["spec"]["template"]["metadata"].get("annotations") or {}).get("skquad.io/browser-key-version"):
        errs.append("operator pod template lacks the K version annotation (rotation would not restart it)")
    gwdep = [d for d in find("Deployment") if d["metadata"]["name"].endswith("-tool-gateway")]
    if not gwdep or not (gwdep[0]["spec"]["template"]["metadata"].get("annotations") or {}).get("skquad.io/browser-key-version"):
        errs.append("gateway pod template lacks the K version annotation (rotation would not restart it)")
    elif op.get("SKQUAD_BROWSER_PRIORITY_CLASS", {}).get("value") != pclass[0]["metadata"]["name"]:
        errs.append("operator priority class env does not name the rendered PriorityClass")
    if len(role) != 1:
        errs.append("operator browser Role missing")
    else:
        got = {}
        for r in role[0]["rules"]:
            for res in r["resources"]:
                got.setdefault(res, set()).update(r["verbs"])
        if got.get("services", set()) != {"get", "list", "create", "update", "patch", "delete"}:
            errs.append(f"Role services verbs wrong: {sorted(got.get('services', []))}")
        if got.get("pods", set()) != {"get", "list"}:
            errs.append(f"Role pods verbs wrong: {sorted(got.get('pods', []))}")
        if set(got) - {"services", "pods"}:
            errs.append(f"Role grants extra resources: {sorted(set(got) - {'services', 'pods'})}")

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

render "$TMP/off.yaml" "${BASE[@]}"
render "$TMP/shared.yaml" "${BS[@]}"
render "$TMP/pa.yaml" "${PA[@]}"
render "$TMP/squad.yaml" "${PA[@]}" --set browserService.perAgent.namespace=squad

assert "browserService off: no S-375 objects or env" off "$TMP/off.yaml"
assert "perAgent off: shared service, cleanup-only operator env" shared "$TMP/shared.yaml"
assert "perAgent on: env, K, policies, quota, PriorityClass, Role" perAgent "$TMP/pa.yaml"
assert "perAgent in squad namespaces: env, gateway/proxy rules, RBAC" squad "$TMP/squad.yaml"
render_fails "perAgent.namespace other than browser or squad fails the render" \
  "browserService.perAgent.namespace must be" "${PA[@]}" --set browserService.perAgent.namespace=skquad-browser
render_fails "perAgent on without tokenKeySecret.name fails the render" \
  "requires browserService.perAgent.tokenKeySecret.name" "${BS[@]}" --set browserService.perAgent.enabled=true
render_fails "perAgent on with the browser namespace in k8sMcp.readNamespaces fails" \
  "must not be in k8sMcp.readNamespaces" "${PA[@]}" --set 'k8sMcp.readNamespaces={skquad-system,skquad-browser}'
# Self-test: the assertions are not vacuous. Selecting the shared pod's
# labels with perAgent on must be reported.
sed 's/^\(      \)app.kubernetes.io\/component: browser-service$/\1app.kubernetes.io\/instance: skquad\n&/' "$TMP/pa.yaml" > "$TMP/pa-bad.yaml"
assert "self-test: a policy that misses per-agent pods is reported" perAgent "$TMP/pa-bad.yaml" \
  "does not select per-agent browser pods"
# Self-test: dropping the gateway's squad rule is reported.
python3 - "$TMP/squad.yaml" "$TMP/squad-bad.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"].endswith("-tool-gateway-egress"):
        d["spec"]["egress"] = [r for r in d["spec"]["egress"]
                               if not any((p.get("namespaceSelector") or {}).get("matchExpressions") for p in r.get("to", []))]
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: a gateway without the squad browser rule is reported" squad "$TMP/squad-bad.yaml" \
  "tool-gateway egress does not reach browser pods in squad namespaces"

if [[ $FAILS -gt 0 ]]; then echo "$FAILS assertion(s) failed"; exit 1; fi
echo "all assertions passed"

#!/usr/bin/env bash
# check_internal_listener_template.sh — S-359 (ADR-0021) chart-shape
# assertions for the api-server's internal listener, the tool gateway's
# workload identity and (release N+1) the api-server ingress policy.
#
# Release N+1 removed the legacy paths, so there is one shape (no more
# N-a/N-b phase detection). It asserts:
#   1. ClusterRole <ns>:<api>-tokenreview grants only tokenreviews:create
#      and is bound to the api-server's own ServiceAccount; two installs
#      whose "<ns>-<api>" spellings coincide get different names;
#   2. Service <api>-internal fronts the api-server's `internal` port;
#   3. the api-server declares http/internal/metrics ports, keeps its
#      probes on http, scrapes on metrics (9091), and gets the listener,
#      audience and role-map env;
#   4. the gateway runs as its own ServiceAccount (no automounted token,
#      no RBAC binding), with a projected token whose audience equals the
#      CP's, mounted read-only, and no other ServiceAccount token volume;
#   5. the gateway egress policy reaches the api-server on internal ONLY;
#   6. the gateway always gets SKQUAD_CP_INTERNAL_URL + SKQUAD_CP_TOKEN_FILE
#      (also with a leftover controlPlaneIdentity.enabled=false) and never
#      the legacy SKQUAD_CP_BASE_URL; values.yaml has no
#      toolGateway.controlPlaneIdentity.enabled / toolGateway.controlPlaneUrl;
#   7. a custom audience flows to both the CP env and the projected token;
#      extraWorkloadRoles are appended and a wildcard, a bad role or a
#      default ServiceAccount fails the render;
#   8. api-server ingress NetworkPolicy: Ingress only, exactly three rules
#      (http from anywhere; internal from the gateway pods and, only with
#      terminal + drift enabled, the drift-check pods, plus
#      extraInternalFrom; metrics from apiServer.metrics.allowedNamespaces,
#      no rule when that list is empty); absent with
#      apiServer.networkPolicy.enabled=false; the drift runner targets the
#      internal listener and its egress allows 8081 only; and the policies'
#      peers and pod selectors match the pod template labels and namespaces
#      the chart renders (gateway, drift-check and api-server pods), not
#      only label literals;
#   9. a gateway ServiceAccount other pods run as (default, api-server,
#      operator, k8s-mcp) and a kube-apiserver audience fail the render;
#  10. self-tests: a render whose projected audience differs from the CP's,
#      and one whose internal port is open to every source, are reported;
#  11. S-378 drift ingest token: with terminal + drift enabled the
#      api-server gets SKQUAD_DRIFT_INGEST_TOKEN from the SAME Secret name
#      and key as the drift-check CronJob; an inline token is rendered in
#      the terminal and the release namespace (once when they are the same)
#      with one value; a pre-created Secret is referenced, not rendered;
#      an apiServer.extraEnv entry wins (no duplicate variable); drift
#      without a token (or with an empty key) fails the render; drift off
#      (or drift on without the terminal service) leaves the api-server
#      without the variable or the checksum. Self-test: an api-server
#      pointing at another Secret is reported.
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
DRIFT_ON=(--set terminalService.enabled=true --set terminalService.drift.enabled=true)
DRIFT=("${BASE[@]}" "${DRIFT_ON[@]}" --set terminalService.drift.ingestToken=drift-x)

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
  out="$(python3 - "$mode" "$file" "$NS" <<'PY' 2>&1
import posixpath, sys, yaml

mode, path, ns = sys.argv[1], sys.argv[2], sys.argv[3]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
errs = []
API = "skquad-api-server"
GW = "skquad-tool-gateway"
AUD = f"{API}.{ns}.svc/internal"
INTERNAL_URL = f"http://{API}-internal.{ns}.svc.cluster.local:8081"

def find(kind, name=None):
    return [d for d in docs if d.get("kind") == kind and (name is None or d["metadata"].get("name") == name)]

def one(kind, name):
    found = find(kind, name)
    if len(found) != 1:
        errs.append(f"expected one {kind} {name}, got {len(found)}")
        return None
    return found[0]

def container(dep, name):
    for c in dep["spec"]["template"]["spec"]["containers"]:
        if c["name"] == name:
            return c
    errs.append(f"{dep['metadata']['name']}: no container {name}")
    return {}

def env(c):
    return {e["name"]: e.get("value") for e in c.get("env", []) or []}

api = one("Deployment", API)
gw = one("Deployment", GW)
if errs:
    print("\n".join(errs)); sys.exit(1)
apic, gwc = container(api, "api-server"), container(gw, "tool-gateway")
apienv, gwenv = env(apic), env(gwc)
gwpod = gw["spec"]["template"]["spec"]
expect_aud = {"default": AUD, "custom-audience": "skquad-custom/internal", "bad-audience": AUD}.get(mode, AUD)

# 1. TokenReview RBAC.
crname = f"{ns}:{API}-tokenreview"
cr = one("ClusterRole", crname)
if cr and cr.get("rules") != [{"apiGroups": ["authentication.k8s.io"], "resources": ["tokenreviews"], "verbs": ["create"]}]:
    errs.append(f"ClusterRole {crname} must grant only tokenreviews:create, got {cr.get('rules')}")
crb = one("ClusterRoleBinding", crname)
if crb:
    if crb["roleRef"] != {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": crname}:
        errs.append(f"ClusterRoleBinding roleRef = {crb['roleRef']}")
    if crb.get("subjects") != [{"kind": "ServiceAccount", "name": api["spec"]["template"]["spec"].get("serviceAccountName"), "namespace": ns}]:
        errs.append(f"ClusterRoleBinding subjects {crb.get('subjects')} are not exactly the api-server's ServiceAccount")
if api["spec"]["template"]["spec"].get("serviceAccountName") != API or not one("ServiceAccount", API):
    errs.append("api-server must run as its own ServiceAccount")

# 2. Internal Service.
svc = one("Service", f"{API}-internal")
if svc:
    if svc["spec"].get("type") != "ClusterIP":
        errs.append("internal Service must be ClusterIP")
    if svc["spec"].get("ports") != [{"name": "internal", "port": 8081, "targetPort": "internal", "protocol": "TCP"}]:
        errs.append(f"internal Service ports = {svc['spec'].get('ports')}")
    if svc["spec"]["selector"].get("app.kubernetes.io/component") != "api-server":
        errs.append("internal Service must select the api-server pods")

# 3. api-server ports, probes, env.
ports = {p["name"]: p["containerPort"] for p in apic.get("ports", [])}
if ports != {"http": 8080, "internal": 8081, "metrics": 9091}:
    errs.append(f"api-server ports = {ports}")
for probe in ("livenessProbe", "readinessProbe"):
    if apic.get(probe, {}).get("httpGet", {}).get("port") != "http":
        errs.append(f"api-server {probe} must stay on http")
want_env = {"SKQUAD_ADDR": ":8080", "SKQUAD_INTERNAL_ADDR": ":8081", "SKQUAD_METRICS_ADDR": ":9091", "SKQUAD_INTERNAL_AUDIENCE": expect_aud}
for k, v in want_env.items():
    if apienv.get(k) != v:
        errs.append(f"api-server env {k} = {apienv.get(k)!r}, want {v!r}")
roles = (apienv.get("SKQUAD_INTERNAL_WORKLOAD_ROLES") or "").split(",")
gwsa = f"system:serviceaccount:{ns}:{GW}=gateway"
if roles[0] != gwsa:
    errs.append(f"SKQUAD_INTERNAL_WORKLOAD_ROLES must start with {gwsa}, got {roles}")
if any("*" in r for r in roles):
    errs.append("SKQUAD_INTERNAL_WORKLOAD_ROLES must not contain wildcards")
if mode == "extra-roles" and roles[1:] != ["system:serviceaccount:skquad-terminal:skquad-drift=drift"]:
    errs.append(f"extraWorkloadRoles not appended: {roles}")

# 4. Gateway identity and projected token.
sa = one("ServiceAccount", GW)
if sa and sa.get("automountServiceAccountToken") is not False:
    errs.append("gateway ServiceAccount must set automountServiceAccountToken: false")
if gwpod.get("serviceAccountName") != GW:
    errs.append(f"gateway serviceAccountName = {gwpod.get('serviceAccountName')!r}, want {GW}")
if gwpod.get("automountServiceAccountToken") is not False:
    errs.append("gateway pod must keep automountServiceAccountToken: false")
for kind in ("RoleBinding", "ClusterRoleBinding"):
    for b in find(kind):
        for s in b.get("subjects", []) or []:
            if s.get("kind") == "ServiceAccount" and s.get("name") == GW:
                errs.append(f"{kind} {b['metadata']['name']} binds the gateway ServiceAccount (it must have no RBAC)")
vols = gwpod.get("volumes", []) or []
satok = [(v["name"], src["serviceAccountToken"]) for v in vols for src in (v.get("projected", {}) or {}).get("sources", []) or [] if "serviceAccountToken" in src]
if len(satok) != 1 or satok[0][0] != "cp-token":
    errs.append(f"gateway must have exactly one projected ServiceAccount token volume (cp-token), got {satok}")
else:
    tok = satok[0][1]
    if tok.get("audience") != apienv.get("SKQUAD_INTERNAL_AUDIENCE"):
        errs.append(f"projected token audience {tok.get('audience')!r} != CP SKQUAD_INTERNAL_AUDIENCE {apienv.get('SKQUAD_INTERNAL_AUDIENCE')!r}")
    if not isinstance(tok.get("expirationSeconds"), int) or not 600 <= tok["expirationSeconds"] <= 3600:
        errs.append(f"projected token expirationSeconds = {tok.get('expirationSeconds')}, want 600..3600")
    mounts = [m for m in gwc.get("volumeMounts", []) or [] if m["name"] == "cp-token"]
    if len(mounts) != 1 or mounts[0].get("readOnly") is not True:
        errs.append(f"cp-token must be mounted once, read-only: {mounts}")
    else:
        token_file = posixpath.join(mounts[0]["mountPath"], tok.get("path", ""))
        if gwenv.get("SKQUAD_CP_TOKEN_FILE") != token_file:
            errs.append(f"SKQUAD_CP_TOKEN_FILE {gwenv.get('SKQUAD_CP_TOKEN_FILE')!r} != mounted token {token_file!r}")

def api_ports(rules):
    ports = set()
    for rule in rules:
        for to in rule.get("to", []):
            if (to.get("podSelector", {}).get("matchLabels", {}) or {}).get("app.kubernetes.io/component") == "api-server":
                ports |= {p.get("port") for p in rule.get("ports", [])}
    return ports

# 5. Gateway egress to the api-server on internal only.
pol = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-tool-gateway-egress")]
if len(pol) != 1:
    errs.append("expected one tool-gateway egress policy")
elif api_ports(pol[0]["spec"].get("egress", [])) != {"internal"}:
    errs.append(f"gateway egress to the api-server must allow internal only, got {api_ports(pol[0]['spec'].get('egress', []))}")

# 6. Gateway CP env: always workload identity, never the legacy URL.
if gwenv.get("SKQUAD_CP_INTERNAL_URL") != INTERNAL_URL:
    errs.append(f"gateway SKQUAD_CP_INTERNAL_URL = {gwenv.get('SKQUAD_CP_INTERNAL_URL')!r}, want {INTERNAL_URL}")
if not gwenv.get("SKQUAD_CP_TOKEN_FILE"):
    errs.append("gateway SKQUAD_CP_TOKEN_FILE must always be rendered")
if "SKQUAD_CP_BASE_URL" in gwenv:
    errs.append("gateway must not get the legacy SKQUAD_CP_BASE_URL")

# 3b. Scrape on the metrics port.
prom = api["spec"]["template"]["metadata"]["annotations"].get("prometheus.io/port")
if prom != "9091":
    errs.append(f"prometheus.io/port = {prom!r}, want '9091'")

# 8. api-server ingress policy.
ing = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-api-server-ingress")]
GW_PEER = {"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": ns}},
           "podSelector": {"matchLabels": {"app.kubernetes.io/name": "skquad", "app.kubernetes.io/instance": "skquad", "app.kubernetes.io/component": "tool-gateway"}}}
DRIFT_PEER = {"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "skquad-terminal"}},
              "podSelector": {"matchLabels": {"app.kubernetes.io/name": "skquad", "app.kubernetes.io/instance": "skquad", "app.kubernetes.io/component": "terminal-service", "app.kubernetes.io/job": "drift-check"}}}
EXTRA_PEER = {"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "skquad-extra"}}}
drift_on = mode in ("default", "bad-ingress")
want_internal = [GW_PEER] + ([DRIFT_PEER] if drift_on else []) + ([EXTRA_PEER] if mode == "extra-internal" else [])
want_metrics_ns = {"metrics-ns": ["monitoring", "observability"], "metrics-none": []}.get(mode, ["monitoring"])
if mode == "netpol-off":
    if ing:
        errs.append("apiServer.networkPolicy.enabled=false must not render the api-server ingress policy")
elif len(ing) != 1:
    errs.append(f"expected one api-server ingress policy, got {len(ing)}")
else:
    spec = ing[0]["spec"]
    if spec.get("policyTypes") != ["Ingress"]:
        errs.append(f"api-server policyTypes = {spec.get('policyTypes')}, want ['Ingress']")
    if (spec.get("podSelector", {}).get("matchLabels", {}) or {}).get("app.kubernetes.io/component") != "api-server":
        errs.append("api-server ingress policy must select the api-server pods")
    by_port = {}
    for rule in spec.get("ingress", []) or []:
        ports = [(p.get("protocol"), p.get("port")) for p in rule.get("ports", []) or []]
        if len(ports) != 1 or ports[0][0] != "TCP":
            errs.append(f"each api-server ingress rule must open exactly one TCP port, got {ports}")
            continue
        if ports[0][1] in by_port:
            errs.append(f"duplicate api-server ingress rule for {ports[0][1]}")
        by_port[ports[0][1]] = rule
    want_ports = {"http", "internal"} | ({"metrics"} if want_metrics_ns else set())
    if set(by_port) != want_ports:
        errs.append(f"api-server ingress ports = {sorted(by_port, key=str)}, want {sorted(want_ports)}")
    if "http" in by_port and "from" in by_port["http"]:
        errs.append(f"http must be open to every source (no from), got {by_port['http']['from']}")
    if "internal" in by_port and by_port["internal"].get("from") != want_internal:
        errs.append(f"internal port peers = {by_port['internal'].get('from')}, want {want_internal}")
    if "metrics" in by_port:
        want_from = [{"namespaceSelector": {"matchExpressions": [{"key": "kubernetes.io/metadata.name", "operator": "In", "values": want_metrics_ns}]}}]
        if by_port["metrics"].get("from") != want_from:
            errs.append(f"metrics port peers = {by_port['metrics'].get('from')}, want {want_from}")

# 8b. Drift runner on the internal listener (when rendered).
drift = [d for d in find("CronJob") if d["metadata"]["name"].endswith("-drift-check")]
dpol = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-drift-egress")]
if drift_on and (len(drift) != 1 or len(dpol) != 1):
    errs.append("drift CronJob and its egress policy must render with terminal + drift enabled")
for d in drift:
    durl = env(d["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]).get("SKQUAD_CP_URL")
    if durl != INTERNAL_URL:
        errs.append(f"drift SKQUAD_CP_URL = {durl!r}, want {INTERNAL_URL}")
for p in dpol:
    if api_ports(p["spec"]["egress"]) != {8081}:
        errs.append(f"drift egress to the api-server = {api_ports(p['spec']['egress'])}, want {{8081}}")

# 8c. The policies select the pods the chart actually renders: label
# literals above could drift from the workloads' pod template labels (a
# CronJob pod template has no selector, so Kubernetes would not catch it).
def sel_matches(sel, labels):
    if sel is None:
        return False
    labels = labels or {}
    for k, v in (sel.get("matchLabels") or {}).items():
        if labels.get(k) != v:
            return False
    for e in sel.get("matchExpressions") or []:
        k, op, vals = e.get("key"), e.get("operator"), e.get("values") or []
        if op == "In" and labels.get(k) not in vals: return False
        if op == "NotIn" and k in labels and labels[k] in vals: return False
        if op == "Exists" and k not in labels: return False
        if op == "DoesNotExist" and k in labels: return False
    return True

def peer_admits(peer, policy_ns, pod_ns, pod_labels):
    # NetworkPolicyPeer: podSelector alone = the policy's namespace;
    # namespaceSelector (namespaces carry kubernetes.io/metadata.name).
    if "ipBlock" in peer:
        return False
    if "namespaceSelector" in peer:
        if not sel_matches(peer["namespaceSelector"], {"kubernetes.io/metadata.name": pod_ns}):
            return False
    elif pod_ns != policy_ns:
        return False
    return sel_matches(peer.get("podSelector", {}), pod_labels)

def pod_of(d):
    t = d["spec"]["template"] if d["kind"] == "Deployment" else d["spec"]["jobTemplate"]["spec"]["template"]
    return d["metadata"].get("namespace"), t["metadata"].get("labels") or {}

api_ns, api_labels = pod_of(api)
gw_ns, gw_labels = pod_of(gw)
if mode != "netpol-off" and len(ing) == 1:
    ipol = ing[0]
    if ipol["metadata"].get("namespace") != api_ns or not sel_matches(ipol["spec"].get("podSelector"), api_labels):
        errs.append("api-server ingress policy does not select the rendered api-server pods")
    internal_from = by_port.get("internal", {}).get("from") or []
    pol_ns = ipol["metadata"].get("namespace")
    if not any(peer_admits(pe, pol_ns, gw_ns, gw_labels) for pe in internal_from):
        errs.append(f"no internal-port peer admits the rendered tool-gateway pods ({gw_ns}, {gw_labels})")
    workloads = [(gw_ns, gw_labels)] + [pod_of(d) for d in drift]
    for d in drift:
        dns, dlabels = pod_of(d)
        if not any(peer_admits(pe, pol_ns, dns, dlabels) for pe in internal_from):
            errs.append(f"no internal-port peer admits the rendered drift-check pods ({dns}, {dlabels})")
    for pe in internal_from:
        if pe == EXTRA_PEER and mode == "extra-internal":
            continue
        if not any(peer_admits(pe, pol_ns, wns, wl) for wns, wl in workloads):
            errs.append(f"internal-port peer {pe} admits no rendered gateway or drift pod")
for name, egress_pols, src in (("tool-gateway egress", pol, (gw_ns, gw_labels)),
                              ("drift egress", dpol, pod_of(drift[0]) if drift else None)):
    for p in egress_pols:
        if src and (p["metadata"].get("namespace") != src[0] or not sel_matches(p["spec"].get("podSelector"), src[1])):
            errs.append(f"{name} policy does not select its rendered pods")
        to_api = [to for r in p["spec"].get("egress", []) for to in r.get("to", [])
                  if (to.get("podSelector", {}).get("matchLabels", {}) or {}).get("app.kubernetes.io/component") == "api-server"]
        if not to_api or not all(peer_admits(to, p["metadata"].get("namespace"), api_ns, api_labels) for to in to_api):
            errs.append(f"{name} policy's api-server peer does not select the rendered api-server pods")

if errs:
    print("\n".join(errs)); sys.exit(1)
PY
)"; rc=$?
  if [[ -n "$expect_fail" ]]; then
    if [[ $rc -ne 0 ]]; then say "$label" "PASS (self-test caught it)"; else say "$label" "FAIL (self-test not caught)"; FAILS=$((FAILS+1)); fi
    return
  fi
  if [[ $rc -eq 0 ]]; then say "$label" "PASS ${out}"; else say "$label" FAIL; echo "$out" | sed 's/^/    /'; FAILS=$((FAILS+1)); fi
}

render "$TMP/default.yaml" "${DRIFT[@]}"
assert "default render (RBAC, Service, gateway identity, ingress policy)" default "$TMP/default.yaml"

render "$TMP/nodrift.yaml" "${BASE[@]}"
assert "without drift: internal port open to the gateway only" no-drift "$TMP/nodrift.yaml"

# A leftover N/N-b override must not bring the legacy mode back.
render "$TMP/off.yaml" "${BASE[@]}" --set toolGateway.controlPlaneIdentity.enabled=false \
  --set toolGateway.controlPlaneUrl=http://legacy.example:80
assert "leftover controlPlaneIdentity.enabled=false/controlPlaneUrl ignored" leftover-off "$TMP/off.yaml"

render "$TMP/npoff.yaml" "${BASE[@]}" --set apiServer.networkPolicy.enabled=false
assert "apiServer.networkPolicy.enabled=false omits the ingress policy" netpol-off "$TMP/npoff.yaml"

render "$TMP/mns.yaml" "${BASE[@]}" --set 'apiServer.metrics.allowedNamespaces={monitoring,observability}'
assert "metrics allowedNamespaces flow into the metrics peer" metrics-ns "$TMP/mns.yaml"

render "$TMP/mnone.yaml" "${BASE[@]}" --set 'apiServer.metrics.allowedNamespaces=null'
assert "empty metrics allowedNamespaces opens no metrics rule" metrics-none "$TMP/mnone.yaml"

render "$TMP/extra.yaml" "${BASE[@]}" \
  --set 'apiServer.networkPolicy.extraInternalFrom[0].namespaceSelector.matchLabels.kubernetes\.io/metadata\.name=skquad-extra'
assert "extraInternalFrom appended to the internal peers" extra-internal "$TMP/extra.yaml"

# 6b. values.yaml no longer carries the removed switches.
if python3 - "$CHART/values.yaml" <<'PY'
import sys, yaml
tg = yaml.safe_load(open(sys.argv[1]))["toolGateway"]
bad = [k for k in ("controlPlaneUrl",) if k in tg] + [f"controlPlaneIdentity.{k}" for k in ("enabled",) if k in (tg.get("controlPlaneIdentity") or {})]
if bad:
    print(bad); sys.exit(1)
PY
then say "values.yaml has no controlPlaneIdentity.enabled / controlPlaneUrl" PASS
else say "values.yaml has no controlPlaneIdentity.enabled / controlPlaneUrl" FAIL; FAILS=$((FAILS+1))
fi

# 8c. Gateway disabled: the internal port has no gateway peer and no
# rule at all when nothing else may call it.
if helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" --set toolGateway.enabled=false \
  | python3 -c '
import sys, yaml
pol = [d for d in yaml.safe_load_all(sys.stdin) if d and d.get("kind") == "NetworkPolicy" and d["metadata"]["name"].endswith("-api-server-ingress")]
ports = [p["port"] for r in pol[0]["spec"]["ingress"] for p in r["ports"]] if len(pol) == 1 else None
sys.exit(0 if ports == ["http", "metrics"] else 1)'
then say "gateway disabled: internal port closed to every pod" PASS
else say "gateway disabled: internal port closed to every pod" FAIL; FAILS=$((FAILS+1))
fi

render "$TMP/aud.yaml" "${BASE[@]}" --set apiServer.internalApi.audience=skquad-custom/internal
assert "custom audience reaches the CP env and the projected token" custom-audience "$TMP/aud.yaml"

render "$TMP/roles.yaml" "${BASE[@]}" \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].username=system:serviceaccount:skquad-terminal:skquad-drift' \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].role=drift'
assert "extraWorkloadRoles appended after the gateway entry" extra-roles "$TMP/roles.yaml"

render_fails "wildcard extraWorkloadRoles fails the render" "no wildcards" "${BASE[@]}" \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].username=system:serviceaccount:skquad-system:*' \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].role=gateway'
render_fails "unknown extraWorkloadRoles role fails the render" "must be gateway or drift" "${BASE[@]}" \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].username=system:serviceaccount:skquad-system:x' \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].role=admin'
render_fails "default ServiceAccount in extraWorkloadRoles fails the render" "default ServiceAccount" "${BASE[@]}" \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].username=system:serviceaccount:skquad-terminal:default' \
  --set 'apiServer.internalApi.extraWorkloadRoles[0].role=drift'

# 9. The gateway role must not go to a ServiceAccount other pods run as,
# and the audience must not be one kube-apiserver accepts.
for sa in default skquad-api-server skquad-operator skquad-k8s-mcp; do
  render_fails "toolGateway.serviceAccount.name=$sa fails the render" "is shared with other pods" "${BASE[@]}" \
    --set "toolGateway.serviceAccount.name=$sa"
done
for aud in https://kubernetes.default.svc https://kubernetes.default.svc.cluster.local/ k3s; do
  render_fails "apiServer.internalApi.audience=$aud fails the render" "is a kube-apiserver audience" "${BASE[@]}" \
    --set "apiServer.internalApi.audience=$aud"
done

# 1b. TokenReview RBAC names cannot collide across installs: with a '-'
# separator, namespace foo-bar + release skquad and namespace foo +
# release bar both rendered "foo-bar-skquad-api-server-tokenreview".
crnames() { # crnames <release> <namespace>
  helm template "$1" "$CHART" --namespace "$2" "${BASE[@]}" \
    | python3 -c 'import sys, yaml; print(sorted({d["metadata"]["name"] for d in yaml.safe_load_all(sys.stdin) if d and d.get("kind") in ("ClusterRole", "ClusterRoleBinding") and d["metadata"]["name"].endswith("-tokenreview")}))'
}
a="$(crnames skquad foo-bar)"; b="$(crnames bar foo)"
if [[ "$a" == "['foo-bar:skquad-api-server-tokenreview']" && "$b" == "['foo:bar-skquad-api-server-tokenreview']" ]]; then
  say "TokenReview RBAC names differ across installs" PASS
else
  say "TokenReview RBAC names differ across installs" "FAIL ($a vs $b)"; FAILS=$((FAILS+1))
fi

# Self-tests: break the audience pairing, and open the internal port to
# every source, in a rendered file.
sed 's|audience: "skquad-api-server.skquad-system.svc/internal"|audience: "https://kubernetes.default.svc"|' "$TMP/nodrift.yaml" > "$TMP/bad.yaml"
assert "self-test: projected audience != CP audience is reported" bad-audience "$TMP/bad.yaml" expect-fail
python3 - "$TMP/default.yaml" "$TMP/badingress.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"].endswith("-api-server-ingress"):
        for r in d["spec"]["ingress"]:
            if r["ports"][0]["port"] == "internal":
                r.pop("from")
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert "self-test: internal port open to every source is reported" bad-ingress "$TMP/badingress.yaml" expect-fail

# 11. S-378: one drift ingest token Secret for the CronJob and the api-server.
assert_drift() { # assert_drift <label> <mode> <rendered> [expect-fail]
  local label="$1" mode="$2" file="$3" expect_fail="${4:-}"
  local out rc
  out="$(python3 - "$mode" "$file" "$NS" <<'PY' 2>&1
import sys, yaml

mode, path, ns = sys.argv[1], sys.argv[2], sys.argv[3]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
errs = []
API = "skquad-api-server"
TOKEN_SECRET = "skquad-terminal-service-drift-token"
term_ns = ns if mode == "same-ns" else "skquad-terminal"
drift_on = mode not in ("off", "terminal-only", "drift-without-terminal")

api = [d for d in docs if d.get("kind") == "Deployment" and d["metadata"]["name"] == API]
if len(api) != 1:
    print(f"expected one api-server Deployment, got {len(api)}"); sys.exit(1)
apic = [c for c in api[0]["spec"]["template"]["spec"]["containers"] if c["name"] == "api-server"][0]
api_tok = [e for e in apic.get("env", []) or [] if e["name"] == "SKQUAD_DRIFT_INGEST_TOKEN"]
annot = api[0]["spec"]["template"]["metadata"].get("annotations") or {}
crons = [d for d in docs if d.get("kind") == "CronJob" and d["metadata"]["name"].endswith("-drift-check")]
secrets = [d for d in docs if d.get("kind") == "Secret" and d["metadata"]["name"] == TOKEN_SECRET]

if not drift_on:
    if api_tok:
        errs.append(f"drift off: api-server must not get SKQUAD_DRIFT_INGEST_TOKEN, got {api_tok}")
    if "checksum/drift-ingest-token" in annot:
        errs.append("drift off: api-server must not carry checksum/drift-ingest-token")
    if crons or secrets:
        errs.append(f"drift off: no drift CronJob or token Secret may render ({len(crons)} CronJob, {len(secrets)} Secret)")
    if errs:
        print("\n".join(errs)); sys.exit(1)
    sys.exit(0)

if len(crons) != 1:
    print(f"expected one drift-check CronJob, got {len(crons)}"); sys.exit(1)
cc = crons[0]["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]
cron_tok = [e for e in cc.get("env", []) or [] if e["name"] == "SKQUAD_DRIFT_INGEST_TOKEN"]
if len(cron_tok) != 1:
    errs.append(f"drift-check CronJob must set SKQUAD_DRIFT_INGEST_TOKEN once, got {cron_tok}")
cron_ref = (cron_tok[0].get("valueFrom") or {}).get("secretKeyRef") or {} if cron_tok else {}
want_name = "drift-precreated" if mode == "precreated" else TOKEN_SECRET
want_key = "bearer" if mode == "precreated" else "token"
if (cron_ref.get("name"), cron_ref.get("key")) != (want_name, want_key):
    errs.append(f"CronJob token ref = {cron_ref}, want {want_name}/{want_key}")

if mode == "extraenv":
    # The extraEnv entry wins and the chart adds no second one.
    if api_tok != [{"name": "SKQUAD_DRIFT_INGEST_TOKEN", "value": "from-extra-env"}]:
        errs.append(f"with apiServer.extraEnv the api-server must keep only that entry, got {api_tok}")
else:
    if len(api_tok) != 1:
        errs.append(f"api-server must set SKQUAD_DRIFT_INGEST_TOKEN once, got {api_tok}")
    else:
        ref = (api_tok[0].get("valueFrom") or {}).get("secretKeyRef")
        if not ref or "value" in api_tok[0]:
            errs.append(f"api-server SKQUAD_DRIFT_INGEST_TOKEN must come from a secretKeyRef, got {api_tok[0]}")
        elif (ref.get("name"), ref.get("key")) != (cron_ref.get("name"), cron_ref.get("key")):
            errs.append(f"api-server token ref {ref.get('name')}/{ref.get('key')} != CronJob ref {cron_ref.get('name')}/{cron_ref.get('key')}")
        elif ref.get("optional") is not True:
            errs.append("api-server token secretKeyRef must be optional (a missing Secret must not stop the CP)")
    if not annot.get("checksum/drift-ingest-token"):
        errs.append("api-server must carry checksum/drift-ingest-token with drift on")

if mode == "precreated":
    if secrets or any(d.get("kind") == "Secret" and d["metadata"]["name"] == "drift-precreated" for d in docs):
        errs.append("a pre-created ingestTokenSecret must be referenced, not rendered")
else:
    want_ns = sorted({term_ns, ns})
    got_ns = sorted(d["metadata"].get("namespace") for d in secrets)
    if got_ns != want_ns:
        errs.append(f"token Secret namespaces = {got_ns}, want {want_ns}")
    values = {(d.get("stringData") or {}).get("token") for d in secrets}
    if values != {"drift-x"}:
        errs.append(f"token Secrets must all hold the inline token, got {values}")
    api_ns = api[0]["metadata"].get("namespace")
    cron_ns = crons[0]["metadata"].get("namespace")
    for want in (api_ns, cron_ns):
        if want not in got_ns:
            errs.append(f"no token Secret in {want}, where a pod reads it")

if errs:
    print("\n".join(errs)); sys.exit(1)
PY
)"; rc=$?
  if [[ -n "$expect_fail" ]]; then
    if [[ $rc -ne 0 ]]; then say "$label" "PASS (self-test caught it)"; else say "$label" "FAIL (self-test not caught)"; FAILS=$((FAILS+1)); fi
    return
  fi
  if [[ $rc -eq 0 ]]; then say "$label" PASS; else say "$label" FAIL; echo "$out" | sed 's/^/    /'; FAILS=$((FAILS+1)); fi
}

assert_drift "drift on, inline token: one Secret for CronJob and api-server" inline "$TMP/default.yaml"
assert_drift "drift off: api-server render has no drift token" off "$TMP/nodrift.yaml"
render "$TMP/termonly.yaml" "${BASE[@]}" --set terminalService.enabled=true
assert_drift "terminal on, drift off: api-server has no drift token" terminal-only "$TMP/termonly.yaml"
render "$TMP/driftnoterm.yaml" "${BASE[@]}" --set terminalService.drift.enabled=true
assert_drift "drift on without the terminal service renders nothing" drift-without-terminal "$TMP/driftnoterm.yaml"
render "$TMP/driftpre.yaml" "${BASE[@]}" "${DRIFT_ON[@]}" \
  --set terminalService.drift.ingestTokenSecret.name=drift-precreated --set terminalService.drift.ingestTokenSecret.key=bearer
assert_drift "drift on, pre-created Secret: both sides reference it" precreated "$TMP/driftpre.yaml"
render "$TMP/driftsame.yaml" "${DRIFT[@]}" --set terminalService.namespace="$NS"
assert_drift "drift on, terminal namespace = release namespace: one Secret" same-ns "$TMP/driftsame.yaml"
render "$TMP/driftextra.yaml" "${DRIFT[@]}" \
  --set 'apiServer.extraEnv[0].name=SKQUAD_DRIFT_INGEST_TOKEN' --set 'apiServer.extraEnv[0].value=from-extra-env'
assert_drift "apiServer.extraEnv token wins, no duplicate variable" extraenv "$TMP/driftextra.yaml"
render_fails "drift on without a token fails the render" "needs a drift ingest token" "${BASE[@]}" "${DRIFT_ON[@]}"
render_fails "drift on with a blank token fails the render" "needs a drift ingest token" "${BASE[@]}" "${DRIFT_ON[@]}" \
  --set 'terminalService.drift.ingestToken=  '
render_fails "drift on with an empty Secret key fails the render" "ingestTokenSecret.key must not be empty" "${DRIFT[@]}" \
  --set terminalService.drift.ingestTokenSecret.key=
python3 - "$TMP/default.yaml" "$TMP/baddrift.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d.get("kind") == "Deployment" and d["metadata"]["name"] == "skquad-api-server":
        for e in d["spec"]["template"]["spec"]["containers"][0]["env"]:
            if e["name"] == "SKQUAD_DRIFT_INGEST_TOKEN":
                e["valueFrom"]["secretKeyRef"]["name"] = "some-other-secret"
yaml.safe_dump_all(docs, open(sys.argv[2], "w"))
PY
assert_drift "self-test: api-server reading another Secret is reported" inline "$TMP/baddrift.yaml" expect-fail

if [[ $FAILS -ne 0 ]]; then
  echo "$FAILS check(s) failed" >&2
  exit 1
fi
echo "all S-359 internal-listener and S-378 drift-token chart checks passed"

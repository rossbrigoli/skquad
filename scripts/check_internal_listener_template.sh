#!/usr/bin/env bash
# check_internal_listener_template.sh — S-359 (ADR-0021 release N)
# chart-shape assertions for the api-server's internal listener and the
# tool gateway's workload identity.
#
# Release N ships in two chart steps because the k3s test cluster syncs
# the chart before the images (chart/image skew):
#   N-a  additive: listeners declared, internal Service, TokenReview
#        ClusterRole, gateway ServiceAccount + projected token. Scrape on
#        8080, gateway on the legacy URL, drift on the legacy URL.
#   N-b  cut-over (after the release N images are live): scrape on 9091,
#        gateway on the internal listener, drift on the internal listener.
#
# The default render must be exactly one of the two phases (a mix is a
# half-applied N-b and fails). Independently of the phase it asserts:
#   1. ClusterRole <ns>:<api>-tokenreview grants only tokenreviews:create
#      and is bound to the api-server's own ServiceAccount; two installs
#      whose "<ns>-<api>" spellings coincide get different names;
#   2. Service <api>-internal fronts the api-server's `internal` port;
#   3. the api-server declares http/internal/metrics ports, keeps its
#      probes on http, and gets the listener, audience and role-map env;
#   4. the gateway runs as its own ServiceAccount (no automounted token,
#      no RBAC binding), with a projected token whose audience equals the
#      CP's, mounted read-only, and no other ServiceAccount token volume;
#   5. the gateway egress policy reaches the api-server on http AND
#      internal;
#   6. controlPlaneIdentity.enabled=false/true switches the gateway env
#      between legacy and internal URL + token file (both or neither);
#   7. a custom audience flows to both the CP env and the projected token;
#      extraWorkloadRoles are appended and a wildcard, a bad role or a
#      default ServiceAccount fails the render;
#   9. a gateway ServiceAccount other pods run as (default, api-server,
#      operator, k8s-mcp) and a kube-apiserver audience fail the render;
#  10. self-test: a render whose projected audience differs from the CP's
#      is reported.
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
DRIFT=("${BASE[@]}" --set terminalService.enabled=true --set terminalService.drift.enabled=true)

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
LEGACY_URL = f"http://{API}.{ns}.svc.cluster.local"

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
        if "SKQUAD_CP_TOKEN_FILE" in gwenv and gwenv["SKQUAD_CP_TOKEN_FILE"] != token_file:
            errs.append(f"SKQUAD_CP_TOKEN_FILE {gwenv['SKQUAD_CP_TOKEN_FILE']!r} != mounted token {token_file!r}")

# 5. Gateway egress to the api-server on http and internal.
pol = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-tool-gateway-egress")]
if len(pol) != 1:
    errs.append("expected one tool-gateway egress policy")
else:
    cp_ports = set()
    for rule in pol[0]["spec"].get("egress", []):
        for to in rule.get("to", []):
            if (to.get("podSelector", {}).get("matchLabels", {}) or {}).get("app.kubernetes.io/component") == "api-server":
                cp_ports |= {p.get("port") for p in rule.get("ports", [])}
    if not {"http", "internal"} <= cp_ports:
        errs.append(f"gateway egress to the api-server must allow http and internal, got {cp_ports}")

# 6. Gateway CP mode: both or neither.
has_url, has_file = "SKQUAD_CP_INTERNAL_URL" in gwenv, "SKQUAD_CP_TOKEN_FILE" in gwenv
if has_url != has_file:
    errs.append("gateway SKQUAD_CP_INTERNAL_URL and SKQUAD_CP_TOKEN_FILE must be rendered together")
if gwenv.get("SKQUAD_CP_BASE_URL") != LEGACY_URL:
    errs.append(f"gateway SKQUAD_CP_BASE_URL = {gwenv.get('SKQUAD_CP_BASE_URL')!r}")
if mode == "gw-identity-on" and gwenv.get("SKQUAD_CP_INTERNAL_URL") != INTERNAL_URL:
    errs.append(f"identity on: SKQUAD_CP_INTERNAL_URL = {gwenv.get('SKQUAD_CP_INTERNAL_URL')!r}, want {INTERNAL_URL}")
if mode == "gw-identity-off" and has_url:
    errs.append("identity off: the gateway must not get SKQUAD_CP_INTERNAL_URL")

# Phase (default render only): exactly N-a or N-b, never a mix.
if mode == "default":
    prom = api["spec"]["template"]["metadata"]["annotations"].get("prometheus.io/port")
    drift = [d for d in find("CronJob") if d["metadata"]["name"].endswith("-drift-check")]
    dpol = [p for p in find("NetworkPolicy") if p["metadata"]["name"].endswith("-drift-egress")]
    if len(drift) != 1 or len(dpol) != 1:
        errs.append("default phase check needs the drift CronJob and its egress policy rendered")
    else:
        dc = drift[0]["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]
        durl = env(dc).get("SKQUAD_CP_URL")
        dports = set()
        for rule in dpol[0]["spec"]["egress"]:
            for to in rule.get("to", []):
                if (to.get("podSelector", {}).get("matchLabels", {}) or {}).get("app.kubernetes.io/component") == "api-server":
                    dports |= {p.get("port") for p in rule.get("ports", [])}
        observed = {"prometheus.io/port": prom, "gateway internal URL": gwenv.get("SKQUAD_CP_INTERNAL_URL"), "drift SKQUAD_CP_URL": durl, "drift egress ports": sorted(dports, key=str)}
        na = {"prometheus.io/port": "8080", "gateway internal URL": None, "drift SKQUAD_CP_URL": LEGACY_URL, "drift egress ports": [8080]}
        nb = {"prometheus.io/port": "9091", "gateway internal URL": INTERNAL_URL, "drift SKQUAD_CP_URL": INTERNAL_URL, "drift egress ports": [8081]}
        if observed == na:
            print("phase N-a")
        elif observed == nb:
            print("phase N-b")
        else:
            errs.append(f"default render is neither release N-a nor N-b (half-applied cut-over?): {observed}")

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
assert "default render (phase detection, RBAC, Service, gateway identity)" default "$TMP/default.yaml"

render "$TMP/on.yaml" "${BASE[@]}" --set toolGateway.controlPlaneIdentity.enabled=true
assert "gateway controlPlaneIdentity.enabled=true" gw-identity-on "$TMP/on.yaml"

render "$TMP/off.yaml" "${BASE[@]}" --set toolGateway.controlPlaneIdentity.enabled=false
assert "gateway controlPlaneIdentity.enabled=false" gw-identity-off "$TMP/off.yaml"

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

# Self-test: break the audience pairing in a rendered file.
sed 's|audience: "skquad-api-server.skquad-system.svc/internal"|audience: "https://kubernetes.default.svc"|' "$TMP/off.yaml" > "$TMP/bad.yaml"
assert "self-test: projected audience != CP audience is reported" bad-audience "$TMP/bad.yaml" expect-fail

if [[ $FAILS -ne 0 ]]; then
  echo "$FAILS check(s) failed" >&2
  exit 1
fi
echo "all S-359 internal-listener chart checks passed"

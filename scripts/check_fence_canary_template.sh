#!/usr/bin/env bash
# check_fence_canary_template.sh — S-364 step 1 chart-shape assertions for
# the tool-gateway's dedicated fence canary (toolGateway.fenceCanary).
#
# The canary only proves the gateway's clusterCIDRs exclusion if NOTHING
# else in the gateway egress policy can admit it, it is reached without a
# kube-proxy REJECT path, and the gateway actually probes it. This renders
# the chart with `helm template` and asserts:
#
#   1. fenceCanary disabled (default): no fence-canary objects, and the
#      gateway canary env is the single pre-step-1 value (old gateway
#      images only accept one host:port).
#   2. fenceCanary enabled:
#      - the canary pod labels are NOT matched by any peer of the
#        tool-gateway egress NetworkPolicy (api-server, k8s-mcp, browser
#        service, internalServiceEgress entries, DNS); ipBlock peers are
#        the rule under test and are skipped;
#      - the Service is headless (clusterIP None, ready addresses only);
#      - the gateway env lists <svc>.<ns>.svc:80 AND :443 (short form,
#        resolved through the pod's DNS search path; no cluster domain);
#      - the canary pod runs skquad-fence-canary from the gateway image,
#        non-root, read-only rootfs, no SA token, with the port sysctl;
#      - availability: 2 replicas by default, a PodDisruptionBudget
#        (maxUnavailable 1) selecting the pods, soft (preferred, never
#        required) anti-affinity across nodes; replicas=1 renders no PDB;
#        priorityClassName only when set;
#      - drain: SKQUAD_FENCE_CANARY_DRAIN set from drainSeconds and
#        terminationGracePeriodSeconds above it;
#      - an ingress NetworkPolicy opens 80 and 443 to it from any source.
#   3. fenceCanary enabled + a non-empty toolGateway.boundaryCanary FAILS
#      the render with a clear message (no silent override); with the
#      canary disabled the explicit boundaryCanary is used verbatim.
#   4. self-test: an internalServiceEgress entry that selects the canary
#      MUST be reported (the selector check is not vacuous).
#   5. optional EXTRA_VALUES=<values file>: the same enabled assertions
#      against an installation's own values (run before enabling it).
#      Only assertion results are printed, never the values.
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

render() { # render <out> [helm args...]
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" --set toolGateway.internalToken=x --set apiServer.authMode=oidc "$@" > "$out" \
    || { echo "helm template $* failed" >&2; exit 2; }
}

# render_fails <label> <expected-message> [helm args...]: the render must
# fail and its error must contain the message. Helm's output is not echoed.
render_fails() {
  local label="$1" want="$2"; shift 2
  local out
  if out="$(helm template skquad "$CHART" --namespace "$NS" --set toolGateway.internalToken=x --set apiServer.authMode=oidc "$@" 2>&1)"; then
    say "$label" "FAIL (render succeeded)"; FAILS=$((FAILS+1))
  elif grep -qF -- "$want" <<<"$out"; then
    say "$label" PASS
  else
    say "$label" "FAIL (render failed without the expected message)"; FAILS=$((FAILS+1))
  fi
}

# assert <label> <mode> <rendered> [expected-canary-env] [expected-replicas]
# Runs the python checker; a non-zero exit is a failed assertion.
assert() {
  local label="$1" mode="$2" file="$3" want="${4:-}" want_replicas="${5:-2}"
  local out
  if out="$(python3 - "$mode" "$file" "$NS" "$want" "$want_replicas" <<'PY' 2>&1
import sys, yaml

mode, path, ns, want_env, want_replicas = sys.argv[1:6]
want_replicas = int(want_replicas)
docs = [d for d in yaml.safe_load_all(open(path)) if d]
problems = []

def find(kind, pred=lambda d: True):
    return [d for d in docs if d.get("kind") == kind and pred(d)]

def component(d):
    return d.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/component")

def gateway_env():
    deps = find("Deployment", lambda d: component(d) == "tool-gateway")
    if len(deps) != 1:
        problems.append(f"want 1 tool-gateway Deployment, got {len(deps)}")
        return None, None
    c = deps[0]["spec"]["template"]["spec"]["containers"][0]
    env = {e["name"]: e.get("value") for e in c.get("env", [])}
    return env.get("SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY"), c["image"]

def subset(sel, labels):
    return all(labels.get(k) == v for k, v in (sel or {}).items())

def selects_canary(peer, policy_ns, canary_ns, canary_labels):
    """True if this NetworkPolicy peer could select the canary pod.
    Conservative: matchExpressions count as a match."""
    if "ipBlock" in peer:
        return False
    nsel = peer.get("namespaceSelector")
    if nsel is None:
        ns_match = policy_ns == canary_ns
    elif nsel.get("matchExpressions"):
        ns_match = True
    else:
        ns_match = subset(nsel.get("matchLabels"), {"kubernetes.io/metadata.name": canary_ns})
    if not ns_match:
        return False
    psel = peer.get("podSelector")
    if psel is None:
        return True  # namespaceSelector only: every pod in the namespace
    if psel.get("matchExpressions"):
        return True
    return subset(psel.get("matchLabels"), canary_labels)

canary_objs = [d for d in docs if component(d) == "fence-canary"]
env, gw_image = gateway_env()

if mode == "disabled":
    if canary_objs:
        problems.append("fence-canary objects rendered while disabled: " +
                        ", ".join(f"{d['kind']}/{d['metadata']['name']}" for d in canary_objs))
    if env != want_env:
        problems.append(f"gateway canary env {env!r}, want {want_env!r}")

elif mode in ("enabled", "selftest"):
    deps = find("Deployment", lambda d: component(d) == "fence-canary")
    svcs = find("Service", lambda d: component(d) == "fence-canary")
    pols = find("NetworkPolicy", lambda d: component(d) == "fence-canary")
    if len(deps) != 1 or len(svcs) != 1 or len(pols) != 1:
        problems.append(f"want 1 canary Deployment/Service/NetworkPolicy, got {len(deps)}/{len(svcs)}/{len(pols)}")
    else:
        dep, svc, pol = deps[0], svcs[0], pols[0]
        pod = dep["spec"]["template"]
        labels = pod["metadata"]["labels"]
        cns = dep["metadata"]["namespace"]
        # (a) no gateway egress peer may select the canary.
        egress = find("NetworkPolicy", lambda d: component(d) == "tool-gateway"
                      and "Egress" in d["spec"].get("policyTypes", []))
        if len(egress) != 1:
            problems.append(f"want 1 tool-gateway egress NetworkPolicy, got {len(egress)}")
        hits = []
        for p in egress:
            for i, rule in enumerate(p["spec"].get("egress", [])):
                for peer in rule.get("to", []):
                    if selects_canary(peer, p["metadata"]["namespace"], cns, labels):
                        hits.append(f"egress[{i}] {peer}")
        if mode == "selftest":
            if not hits:
                problems.append("self-test: an internalServiceEgress entry selecting the canary was NOT detected")
        elif hits:
            problems.append("gateway egress peers select the fence canary: " + "; ".join(hits))
        if mode == "enabled":
            # (b) headless, ready endpoints only, selects the canary pod.
            s = svc["spec"]
            if s.get("clusterIP") != "None":
                problems.append(f"canary Service clusterIP {s.get('clusterIP')!r}, want 'None'")
            if s.get("publishNotReadyAddresses", False):
                problems.append("canary Service must not publish not-ready addresses")
            if not subset(s.get("selector"), labels):
                problems.append("canary Service selector does not select the canary pod")
            # (c) gateway env lists both ports on the Service FQDN.
            host = f"{svc['metadata']['name']}.{cns}.svc"
            want = want_env or f"{host}:80,{host}:443"
            if env != want:
                problems.append(f"gateway canary env {env!r}, want {want!r}")
            # (d) pod hardening and binary.
            ps = pod["spec"]
            c = ps["containers"][0]
            if c.get("command") != ["skquad-fence-canary"]:
                problems.append(f"canary command {c.get('command')!r}")
            if c.get("image") != gw_image:
                problems.append(f"canary image {c.get('image')!r} != gateway image {gw_image!r}")
            if ps.get("automountServiceAccountToken") is not False:
                problems.append("canary must set automountServiceAccountToken: false")
            if ps.get("securityContext", {}).get("runAsNonRoot") is not True:
                problems.append("canary must run as non-root")
            sysctls = {x["name"]: x["value"] for x in ps.get("securityContext", {}).get("sysctls", [])}
            if sysctls.get("net.ipv4.ip_unprivileged_port_start") != "0":
                problems.append("canary needs sysctl net.ipv4.ip_unprivileged_port_start=0")
            sc = c.get("securityContext", {})
            if sc.get("readOnlyRootFilesystem") is not True or sc.get("allowPrivilegeEscalation") is not False \
                    or sc.get("capabilities", {}).get("drop") != ["ALL"]:
                problems.append(f"canary container securityContext not hardened: {sc}")
            ports = sorted(p["containerPort"] for p in c.get("ports", []))
            if ports != [80, 443]:
                problems.append(f"canary container ports {ports}, want [80, 443]")
            # (d2) availability.
            if dep["spec"].get("replicas") != want_replicas:
                problems.append(f"canary Deployment replicas {dep['spec'].get('replicas')!r}, want {want_replicas}")
            ru = dep["spec"].get("strategy", {}).get("rollingUpdate", {})
            if ru.get("maxUnavailable") != 0:
                problems.append("canary rollout must use maxUnavailable: 0")
            pdbs = find("PodDisruptionBudget", lambda d: component(d) == "fence-canary")
            if want_replicas > 1:
                if len(pdbs) != 1:
                    problems.append(f"want 1 canary PodDisruptionBudget with replicas>1, got {len(pdbs)}")
                else:
                    ps2 = pdbs[0]["spec"]
                    if ps2.get("maxUnavailable") != 1 or "minAvailable" in ps2:
                        problems.append(f"canary PDB must be maxUnavailable: 1, got {ps2}")
                    if not subset(ps2.get("selector", {}).get("matchLabels"), labels):
                        problems.append("canary PDB does not select the canary pod")
            elif pdbs:
                problems.append("no canary PDB expected with replicas=1")
            aff = ps.get("affinity", {}).get("podAntiAffinity", {})
            if aff.get("requiredDuringSchedulingIgnoredDuringExecution"):
                problems.append("canary anti-affinity must be soft (preferred), not required")
            pref = aff.get("preferredDuringSchedulingIgnoredDuringExecution", [])
            if not any(t["podAffinityTerm"].get("topologyKey") == "kubernetes.io/hostname"
                       and subset(t["podAffinityTerm"].get("labelSelector", {}).get("matchLabels"), labels)
                       for t in pref):
                problems.append("canary needs a preferred pod anti-affinity on kubernetes.io/hostname")
            # (d3) drain on SIGTERM: env set, grace period above it.
            cenv = {e["name"]: e.get("value") for e in c.get("env", [])}
            drain = cenv.get("SKQUAD_FENCE_CANARY_DRAIN")
            if not drain or not drain.endswith("s") or not drain[:-1].isdigit():
                problems.append(f"canary SKQUAD_FENCE_CANARY_DRAIN {drain!r}, want '<n>s'")
            elif not ps.get("terminationGracePeriodSeconds", 30) > int(drain[:-1]):
                problems.append(f"terminationGracePeriodSeconds {ps.get('terminationGracePeriodSeconds')} not above the {drain} drain")
            # (e) ingress allow on 80 and 443 from any source.
            ps_ = pol["spec"]
            if not subset(ps_["podSelector"].get("matchLabels"), labels):
                problems.append("canary ingress policy does not select the canary pod")
            rules = ps_.get("ingress", [])
            open_ports = sorted(p["port"] for r in rules if not r.get("from") for p in r.get("ports", []))
            if ps_.get("policyTypes") != ["Ingress"] or open_ports != [80, 443]:
                problems.append(f"canary ingress policy must open 80,443 from any source, got {rules}")
else:
    problems.append(f"unknown mode {mode}")

if problems:
    print("\n".join(problems))
    sys.exit(1)
PY
)"; then
    say "$label" PASS
  else
    say "$label" "FAIL"
    printf '    %s\n' "$out" | sed 's/^/    /'
    FAILS=$((FAILS+1))
  fi
}

SVC_HOST="skquad-fence-canary.$NS.svc"

# --- 1. disabled (default) ---------------------------------------------------
render "$TMP/off.yaml"
assert "disabled: no canary objects, single apiserver canary env" disabled "$TMP/off.yaml" "kubernetes.default.svc:443"

# --- 2. enabled, every optional gateway peer switched on ---------------------
cat > "$TMP/peers.yaml" <<YAML
toolGateway:
  fenceCanary:
    enabled: true
  internalServiceEgress:
    - name: same-ns-other-component
      namespace: $NS
      podSelector:
        app.kubernetes.io/name: skquad
        app.kubernetes.io/component: api-server
      port: 8080
    - name: other-namespace
      namespace: kanbunny
      podSelector:
        app: kanbunny
      port: 3500
k8sMcp:
  enabled: true
browserService:
  enabled: true
YAML
render "$TMP/on.yaml" -f "$TMP/peers.yaml"
assert "enabled: canary unmatched by gateway egress, headless, env :80+:443" enabled "$TMP/on.yaml"
render "$TMP/on-min.yaml" --set toolGateway.fenceCanary.enabled=true
assert "enabled (minimal values): same assertions" enabled "$TMP/on-min.yaml"

# --- 3. boundaryCanary with the canary enabled fails the render ------------
render_fails "override: boundaryCanary + fenceCanary fails the render" \
  "toolGateway.boundaryCanary overrides the fence canary; clear it, or disable fenceCanary" \
  --set toolGateway.fenceCanary.enabled=true --set toolGateway.boundaryCanary=probe.example.internal:443
render "$TMP/override-off.yaml" --set toolGateway.boundaryCanary=probe.example.internal:443
assert "override: honoured with the canary disabled" disabled "$TMP/override-off.yaml" "probe.example.internal:443"

# --- 3b. availability knobs ---------------------------------------------------
render "$TMP/one.yaml" --set toolGateway.fenceCanary.enabled=true --set toolGateway.fenceCanary.replicas=1
assert "replicas=1: no PDB, other assertions hold" enabled "$TMP/one.yaml" "" 1
render "$TMP/prio.yaml" --set toolGateway.fenceCanary.enabled=true \
  --set toolGateway.fenceCanary.priorityClassName=skquad-critical --set toolGateway.fenceCanary.drainSeconds=35
if python3 - "$TMP/prio.yaml" <<'PY'
import sys, yaml
d = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get("kind") == "Deployment"
     and d["metadata"]["labels"].get("app.kubernetes.io/component") == "fence-canary"][0]
ps = d["spec"]["template"]["spec"]
env = {e["name"]: e.get("value") for e in ps["containers"][0].get("env", [])}
ok = ps.get("priorityClassName") == "skquad-critical" and env.get("SKQUAD_FENCE_CANARY_DRAIN") == "35s" \
    and ps.get("terminationGracePeriodSeconds") == 45
sys.exit(0 if ok else 1)
PY
then say "priorityClassName and drainSeconds rendered" PASS
else say "priorityClassName and drainSeconds rendered" FAIL; FAILS=$((FAILS+1)); fi
if python3 - "$TMP/on-min.yaml" <<'PY'
import sys, yaml
d = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get("kind") == "Deployment"
     and d["metadata"]["labels"].get("app.kubernetes.io/component") == "fence-canary"][0]
ps = d["spec"]["template"]["spec"]
env = {e["name"]: e.get("value") for e in ps["containers"][0].get("env", [])}
ok = "priorityClassName" not in ps and env.get("SKQUAD_FENCE_CANARY_DRAIN") == "15s" \
    and ps.get("terminationGracePeriodSeconds") == 25
sys.exit(0 if ok else 1)
PY
then say "defaults: no priorityClassName, 15s drain, 25s grace" PASS
else say "defaults: no priorityClassName, 15s drain, 25s grace" FAIL; FAILS=$((FAILS+1)); fi
render_fails "replicas=0 fails the render" "toolGateway.fenceCanary.replicas must be at least 1" \
  --set toolGateway.fenceCanary.enabled=true --set toolGateway.fenceCanary.replicas=0

# --- 4. self-test: a peer that selects the canary must be caught -------------
cat > "$TMP/bad.yaml" <<YAML
toolGateway:
  fenceCanary:
    enabled: true
  internalServiceEgress:
    - name: too-broad
      namespace: $NS
      podSelector:
        app.kubernetes.io/instance: skquad
      port: 80
YAML
render "$TMP/bad.yaml.out" -f "$TMP/bad.yaml"
assert "self-test: a canary-selecting egress peer is detected" selftest "$TMP/bad.yaml.out"

# --- 5. optional: an installation's own values ------------------------------
# EXTRA_VALUES=/path/to/values.yaml checks that THIS installation's gateway
# peers (e.g. its internalServiceEgress entries) leave the canary unmatched
# before an operator flips fenceCanary.enabled. Only failing assertions are
# printed (no values).
if [[ -n "${EXTRA_VALUES:-}" ]]; then
  # A boundaryCanary in these values makes the enabled render fail (by
  # design); report that as a failed assertion rather than aborting.
  if extra_err="$(helm template skquad "$CHART" --namespace "$NS" --set toolGateway.internalToken=x --set apiServer.authMode=oidc \
      -f "$EXTRA_VALUES" --set toolGateway.fenceCanary.enabled=true 2>&1 >"$TMP/extra.yaml")"; then
    extra_replicas="$(python3 -c 'import sys,yaml
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d and d.get("kind")=="Deployment" and d["metadata"].get("labels",{}).get("app.kubernetes.io/component")=="fence-canary":
        print(d["spec"].get("replicas"))' "$TMP/extra.yaml")"
    assert "EXTRA_VALUES: canary unmatched by this installation's peers" enabled "$TMP/extra.yaml" "" "${extra_replicas:-2}"
  elif grep -qF "toolGateway.boundaryCanary overrides the fence canary" <<<"$extra_err"; then
    say "EXTRA_VALUES: enabling fenceCanary" "FAIL (these values set toolGateway.boundaryCanary; clear it first)"
    FAILS=$((FAILS+1))
  else
    say "EXTRA_VALUES: enabling fenceCanary" "FAIL (helm template failed; run it by hand to see why)"
    FAILS=$((FAILS+1))
  fi
fi

# Sanity: the expected FQDN appears in the enabled render.
if grep -qF "value: \"$SVC_HOST:80,$SVC_HOST:443\"" "$TMP/on-min.yaml"; then
  say "enabled: literal env value rendered" PASS
else
  say "enabled: literal env value rendered" "FAIL (missing $SVC_HOST:80,$SVC_HOST:443)"; FAILS=$((FAILS+1))
fi

if [[ "$FAILS" -gt 0 ]]; then
  echo "check_fence_canary_template: $FAILS assertion(s) FAILED" >&2
  exit 1
fi
echo "check_fence_canary_template: ALL PASS"

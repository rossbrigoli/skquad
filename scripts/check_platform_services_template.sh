#!/usr/bin/env bash
# check_platform_services_template.sh — S-431 (ADR-0026) chart-shape
# assertions for the dashboard's platform services.
#
# Renders the chart with `helm template` and asserts:
#
#   1. SKQUAD_PLATFORM_SERVICES lists exactly the services the release
#      installs, as id=namespace/deployment, in display order (browser and
#      terminal only when enabled; browser not in per-agent mode);
#   2. the api-server Role in the release namespace pins deployments get to
#      those services' names and deployments patch to the LLM gateway alone
#      (no unpinned deployments rule);
#   3. browser/terminal: a Role + RoleBinding in their own namespace grant
#      the api-server ServiceAccount deployments get on that one name and
#      pods list, nothing else; none render when the service is off;
#   4. SKQUAD_LLM_GATEWAY_DEPLOYMENT names the Deployment the patch rule
#      pins.
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system

command -v helm >/dev/null 2>&1 || { echo "helm not installed" >&2; exit 2; }
python3 -c 'import yaml' 2>/dev/null || { echo "python3 with PyYAML required" >&2; exit 2; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
BASE=(--set toolGateway.internalToken=x --set apiServer.authMode=oidc)

render() { # render <out> [helm args...]
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "$@" > "$out" \
    || { echo "helm template $* failed" >&2; exit 2; }
}

render "$TMP/default.yaml"
render "$TMP/all.yaml" --set browserService.enabled=true --set terminalService.enabled=true

python3 -I - "$NS" "$TMP/default.yaml" "$TMP/all.yaml" <<'PY'
import sys, yaml
ns, default_path, all_path = sys.argv[1:4]
fails = 0

def check(label, ok, detail=""):
    global fails
    print(f"{label:<72} {'PASS' if ok else 'FAIL' + (f' ({detail})' if detail else '')}")
    if not ok:
        fails += 1

def load(path):
    return [d for d in yaml.safe_load_all(open(path)) if d]

def env(docs, name):
    for d in docs:
        if d["kind"] == "Deployment" and d["metadata"]["name"] == "skquad-api-server":
            for c in d["spec"]["template"]["spec"]["containers"]:
                for e in c.get("env", []):
                    if e["name"] == name:
                        return e.get("value")
    return None

def roles(docs, namespace):
    return [d for d in docs if d["kind"] == "Role" and d["metadata"]["namespace"] == namespace
            and d["metadata"]["name"].startswith("skquad-api-server")]

def bindings(docs, namespace):
    return [d for d in docs if d["kind"] == "RoleBinding" and d["metadata"]["namespace"] == namespace
            and d["metadata"]["name"].startswith("skquad-api-server")]

def deployment_rules(role):
    return [r for r in role["rules"] if "deployments" in r.get("resources", [])]

for label, path, want in [
    ("default", default_path, [
        f"control-plane={ns}/skquad-api-server", f"llm-gateway={ns}/skquad-llm-gateway",
        f"tool-gateway={ns}/skquad-tool-gateway", f"memory-embedder={ns}/skquad-embedder",
        f"operator={ns}/skquad-operator"]),
    ("browser+terminal", all_path, [
        f"control-plane={ns}/skquad-api-server", f"llm-gateway={ns}/skquad-llm-gateway",
        f"tool-gateway={ns}/skquad-tool-gateway", "browser=skquad-browser/skquad-browser-service",
        "terminal=skquad-terminal/skquad-terminal-service", f"memory-embedder={ns}/skquad-embedder",
        f"operator={ns}/skquad-operator"]),
]:
    docs = load(path)
    got = (env(docs, "SKQUAD_PLATFORM_SERVICES") or "").split(",")
    check(f"{label}: SKQUAD_PLATFORM_SERVICES lists the installed services", got == want, ",".join(got))
    check(f"{label}: SKQUAD_LLM_GATEWAY_DEPLOYMENT is the gateway",
          env(docs, "SKQUAD_LLM_GATEWAY_DEPLOYMENT") == "skquad-llm-gateway")

    main = roles(docs, ns)
    rules = deployment_rules(main[0]) if len(main) == 1 else []
    get = [r for r in rules if r["verbs"] == ["get"]]
    patch = [r for r in rules if r["verbs"] == ["patch"]]
    local = [e.split("=")[1].split("/")[1] for e in want if e.split("=")[1].split("/")[0] == ns]
    check(f"{label}: deployments get pinned to the release-namespace services",
          len(get) == 1 and get[0].get("resourceNames") == local)
    check(f"{label}: deployments patch pinned to the LLM gateway alone",
          len(patch) == 1 and patch[0].get("resourceNames") == ["skquad-llm-gateway"])
    check(f"{label}: no unpinned deployments rule", all(r.get("resourceNames") for r in rules) and len(rules) == 2)

    for svc, namespace, name in [("browser", "skquad-browser", "skquad-browser-service"),
                                 ("terminal", "skquad-terminal", "skquad-terminal-service")]:
        enabled = any(e.startswith(svc + "=") for e in want)
        rs, bs = roles(docs, namespace), bindings(docs, namespace)
        if not enabled:
            check(f"{label}: no api-server Role in {namespace}", not rs and not bs)
            continue
        ok_role = len(rs) == 1 and sorted(
            (tuple(r["resources"]), tuple(r["verbs"]), tuple(r.get("resourceNames") or ())) for r in rs[0]["rules"]
        ) == sorted([(("deployments",), ("get",), (name,)), (("pods",), ("list",), ())])
        check(f"{label}: {namespace} Role is deployments get on {name} + pods list", ok_role)
        ok_bind = len(bs) == 1 and bs[0]["subjects"] == [
            {"kind": "ServiceAccount", "name": "skquad-api-server", "namespace": ns}] \
            and bs[0]["roleRef"]["name"] == rs[0]["metadata"]["name"] if rs else False
        check(f"{label}: {namespace} RoleBinding binds the api-server ServiceAccount", ok_bind)

print("check_platform_services_template: " + ("ALL PASS" if fails == 0 else f"{fails} FAILED"))
sys.exit(1 if fails else 0)
PY

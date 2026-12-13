#!/usr/bin/env bash
# check_runtimeclass_template.sh — S-419 (plan item 2.6) chart-shape
# assertions for the optional sandboxed RuntimeClass of operator-built pods
# (agent.runtimeClassName and browserService.perAgent.runtimeClassName).
#
# The chart syncs to the cluster before new images, so the default must not
# change anything an older operator sees. This renders the chart with
# `helm template` and asserts:
#
#   1. default: the operator Deployment has no SKQUAD_AGENT_RUNTIME_CLASS env,
#      and an explicit empty value renders byte-for-byte the same as the
#      default (whitespace-only too).
#   2. agent.runtimeClassName=gvisor: the operator env carries it once,
#      and removing that one env entry gives back the default render exactly
#      (nothing else in any object changes). Surrounding spaces are trimmed.
#   3. the chart itself never sets runtimeClassName on a pod it renders: the
#      operator applies it to the pods it builds (default and set renders).
#   4. invalid names fail the render with a message that names the value:
#      upper case, '_', leading/trailing '-', empty label, '/', >253 chars.
#   5. per-agent browser pods: SKQUAD_BROWSER_RUNTIME_CLASS is "" by default
#      and the value when set; an invalid value fails the render; with
#      per-agent off, the browser setting renders nothing. The agent and
#      browser settings stay independent.
#   6. optional BASE_REF=<git ref> (e.g. origin/main): the default render and
#      a per-agent-browser render are byte-identical to the chart at that ref.
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0
ENV_AGENT=SKQUAD_AGENT_RUNTIME_CLASS
ENV_BROWSER=SKQUAD_BROWSER_RUNTIME_CLASS

say() { printf '%-70s %s\n' "$1" "$2"; }
pass() { say "$1" PASS; }
fail() { say "$1" "FAIL${2:+ ($2)}"; FAILS=$((FAILS+1)); }

command -v helm >/dev/null 2>&1 || { echo "helm not installed" >&2; exit 2; }
python3 -c 'import yaml' 2>/dev/null || { echo "python3 with PyYAML required" >&2; exit 2; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

BASE=(--set toolGateway.internalToken=x --set apiServer.authMode=oidc)
PA=("${BASE[@]}" --set browserService.enabled=true --set browserService.internalToken=x
    --set browserService.perAgent.enabled=true --set browserService.perAgent.tokenKeySecret.name=skquad-browser-k)

render() { # render <out> [helm args...]
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" "$@" > "$out" \
    || { echo "helm template $* failed" >&2; exit 2; }
}

# render_fails <label> <expected-message> [helm args...]: the render must
# fail and its error must contain the message.
render_fails() {
  local label="$1" want="$2"; shift 2
  local out
  if out="$(helm template skquad "$CHART" --namespace "$NS" "$@" 2>&1)"; then
    fail "$label" "render succeeded"
  elif grep -qF -- "$want" <<<"$out"; then
    pass "$label"
  else
    fail "$label" "render failed without the expected message"
  fi
}

# operator_env <rendered> <env name>: prints "<count> <value>" for the env
# entry on the operator manager container ("0 -" when absent).
operator_env() {
  python3 - "$1" "$2" <<'PY'
import sys, yaml
path, name = sys.argv[1:3]
deps = [d for d in yaml.safe_load_all(open(path)) if d and d.get("kind") == "Deployment"
        and d["metadata"].get("labels", {}).get("app.kubernetes.io/component") == "operator"]
if len(deps) != 1:
    print(f"ERR want 1 operator Deployment, got {len(deps)}"); sys.exit(0)
c = [c for c in deps[0]["spec"]["template"]["spec"]["containers"] if c["name"] == "manager"][0]
hits = [e for e in c.get("env", []) if e["name"] == name]
print(len(hits), hits[0].get("value") if hits else "-")
PY
}

# without_env <rendered> <env name> <out>: re-serialises every document, with
# the named env entry dropped from the operator container. Used to prove a
# setting changes exactly that one entry.
without_env() {
  python3 - "$1" "$2" "$3" <<'PY'
import sys, yaml
path, name, out = sys.argv[1:4]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
for d in docs:
    if d.get("kind") == "Deployment" and d["metadata"].get("labels", {}).get("app.kubernetes.io/component") == "operator":
        for c in d["spec"]["template"]["spec"]["containers"]:
            c["env"] = [e for e in c.get("env", []) if e["name"] != name]
yaml.safe_dump_all(docs, open(out, "w"), sort_keys=True)
PY
}

# pods_with_runtime_class <rendered>: lists rendered pod templates that set
# runtimeClassName (none expected: the operator sets it on its own pods).
pods_with_runtime_class() {
  python3 - "$1" <<'PY'
import sys, yaml
hits = []
for d in yaml.safe_load_all(open(sys.argv[1])):
    if not d:
        continue
    spec = d.get("spec", {}) or {}
    if d.get("kind") == "CronJob":
        spec = spec.get("jobTemplate", {}).get("spec", {})
    pod = (spec.get("template", {}) or {}).get("spec") if d.get("kind") != "Pod" else spec
    if pod and pod.get("runtimeClassName"):
        hits.append(f"{d['kind']}/{d['metadata']['name']}={pod['runtimeClassName']}")
print(" ".join(hits))
PY
}

# --- 1. default: no agent env; explicit empty renders the same ---------------
render "$TMP/default.yaml" "${BASE[@]}"
got="$(operator_env "$TMP/default.yaml" "$ENV_AGENT")"
[[ "$got" == "0 -" ]] && pass "default: no $ENV_AGENT on the operator" || fail "default: no $ENV_AGENT on the operator" "got $got"
render "$TMP/empty.yaml" "${BASE[@]}" --set agent.runtimeClassName=
cmp -s "$TMP/default.yaml" "$TMP/empty.yaml" && pass "explicit empty value renders the same as the default" \
  || fail "explicit empty value renders the same as the default"
render "$TMP/blank.yaml" "${BASE[@]}" --set-string 'agent.runtimeClassName=  '
cmp -s "$TMP/default.yaml" "$TMP/blank.yaml" && pass "whitespace-only value renders the same as the default" \
  || fail "whitespace-only value renders the same as the default"

# --- 2. set: exactly one env entry, nothing else changes ---------------------
render "$TMP/gvisor.yaml" "${BASE[@]}" --set agent.runtimeClassName=gvisor
got="$(operator_env "$TMP/gvisor.yaml" "$ENV_AGENT")"
[[ "$got" == "1 gvisor" ]] && pass "agent.runtimeClassName=gvisor renders $ENV_AGENT" \
  || fail "agent.runtimeClassName=gvisor renders $ENV_AGENT" "got $got"
without_env "$TMP/gvisor.yaml" "$ENV_AGENT" "$TMP/gvisor-stripped.yaml"
without_env "$TMP/default.yaml" "$ENV_AGENT" "$TMP/default-norm.yaml"
cmp -s "$TMP/default-norm.yaml" "$TMP/gvisor-stripped.yaml" && pass "set: only the $ENV_AGENT entry differs from the default" \
  || fail "set: only the $ENV_AGENT entry differs from the default"
render "$TMP/spaced.yaml" "${BASE[@]}" --set-string 'agent.runtimeClassName= kata-qemu '
got="$(operator_env "$TMP/spaced.yaml" "$ENV_AGENT")"
[[ "$got" == "1 kata-qemu" ]] && pass "surrounding spaces are trimmed" || fail "surrounding spaces are trimmed" "got $got"
render "$TMP/dotted.yaml" "${BASE[@]}" --set agent.runtimeClassName=sandbox.example.com
got="$(operator_env "$TMP/dotted.yaml" "$ENV_AGENT")"
[[ "$got" == "1 sandbox.example.com" ]] && pass "a dotted DNS-1123 subdomain is accepted" || fail "a dotted DNS-1123 subdomain is accepted" "got $got"

# --- 3. the chart never sets runtimeClassName on its own pods -----------------
for f in default gvisor; do
  hits="$(pods_with_runtime_class "$TMP/$f.yaml")"
  [[ -z "$hits" ]] && pass "$f: no chart-rendered pod sets runtimeClassName" \
    || fail "$f: no chart-rendered pod sets runtimeClassName" "$hits"
done

# --- 4. invalid names fail the render ----------------------------------------
LONG="$(printf 'a%.0s' $(seq 1 254))"
for bad in gVisor runsc_sandbox -gvisor gvisor- kata..qemu kata/qemu "$LONG"; do
  shown="$bad"; [[ ${#bad} -gt 40 ]] && shown="<${#bad} chars>"
  render_fails "invalid agent RuntimeClass '$shown' fails the render" \
    "agent.runtimeClassName \"$bad\" is not a valid RuntimeClass name" \
    "${BASE[@]}" --set-string "agent.runtimeClassName=$bad"
done

# --- 5. per-agent browser pods -------------------------------------------------
render "$TMP/pa.yaml" "${PA[@]}"
got="$(operator_env "$TMP/pa.yaml" "$ENV_BROWSER")"
[[ "$got" == "1 " || "$got" == "1 None" ]] && pass "per-agent default: $ENV_BROWSER is empty" \
  || fail "per-agent default: $ENV_BROWSER is empty" "got $got"
got="$(operator_env "$TMP/pa.yaml" "$ENV_AGENT")"
[[ "$got" == "0 -" ]] && pass "per-agent default: no $ENV_AGENT" || fail "per-agent default: no $ENV_AGENT" "got $got"
render "$TMP/pa-kata.yaml" "${PA[@]}" --set browserService.perAgent.runtimeClassName=kata
got="$(operator_env "$TMP/pa-kata.yaml" "$ENV_BROWSER")"
[[ "$got" == "1 kata" ]] && pass "per-agent runtimeClassName=kata renders $ENV_BROWSER" \
  || fail "per-agent runtimeClassName=kata renders $ENV_BROWSER" "got $got"
got="$(operator_env "$TMP/pa-kata.yaml" "$ENV_AGENT")"
[[ "$got" == "0 -" ]] && pass "browser setting does not set $ENV_AGENT" || fail "browser setting does not set $ENV_AGENT" "got $got"
render "$TMP/pa-agent.yaml" "${PA[@]}" --set agent.runtimeClassName=gvisor
got="$(operator_env "$TMP/pa-agent.yaml" "$ENV_BROWSER")"
[[ "$got" == "1 " || "$got" == "1 None" ]] && pass "agent setting does not set $ENV_BROWSER" \
  || fail "agent setting does not set $ENV_BROWSER" "got $got"
render_fails "invalid browser RuntimeClass fails the render" \
  "browserService.perAgent.runtimeClassName \"Kata_QEMU\" is not a valid RuntimeClass name" \
  "${PA[@]}" --set browserService.perAgent.runtimeClassName=Kata_QEMU
render "$TMP/pa-off.yaml" "${BASE[@]}" --set browserService.perAgent.runtimeClassName=kata
cmp -s "$TMP/default.yaml" "$TMP/pa-off.yaml" && pass "per-agent off: the browser setting renders nothing" \
  || fail "per-agent off: the browser setting renders nothing"

# --- 6. optional: byte-identical to a base ref --------------------------------
if [[ -n "${BASE_REF:-}" ]]; then
  REPO="$(cd "$DIR/.." && pwd)"
  mkdir -p "$TMP/base"
  if git -C "$REPO" archive "$BASE_REF" charts/skquad | tar -x -C "$TMP/base"; then
    for spec in "default:BASE" "pa:PA"; do
      name="${spec%%:*}"; arr="${spec##*:}[@]"
      if helm template skquad "$TMP/base/charts/skquad" --namespace "$NS" "${!arr}" > "$TMP/base-$name.yaml" 2>/dev/null; then
        cmp -s "$TMP/base-$name.yaml" "$TMP/$name.yaml" && pass "BASE_REF=$BASE_REF: $name render is byte-identical" \
          || fail "BASE_REF=$BASE_REF: $name render is byte-identical"
      else
        fail "BASE_REF=$BASE_REF: $name render" "helm template failed at the base ref"
      fi
    done
  else
    fail "BASE_REF=$BASE_REF" "git archive failed"
  fi
fi

if [[ "$FAILS" -gt 0 ]]; then
  echo "check_runtimeclass_template: $FAILS assertion(s) FAILED" >&2
  exit 1
fi
echo "check_runtimeclass_template: ALL PASS"

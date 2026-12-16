#!/usr/bin/env bash
# check_chat_streaming_template.sh — ADR-0031 chart-shape assertions for the
# chat streaming switch chatStreaming.enabled (SKQUAD_CHAT_STREAMING on the
# api-server, SKQUAD_AGENT_CHAT_STREAMING on the operator) and the model list
# chatStreaming.disabledModels (SKQUAD_AGENT_CHAT_STREAMING_DISABLED_MODELS).
#
# Renders the chart with `helm template` and asserts:
#
#   1. default: the api-server and operator switches render "false", once
#      each, and the model list "";
#   2. --set chatStreaming.enabled=true renders "true" on both, and a model
#      list renders comma-joined;
#   3. a non-boolean switch (--set-string "on", "true", a number, null) or a
#      bad model name (a comma, empty, not a string) fails the render;
#   4. the values change nothing but their own env entries;
#   5. optional BASE_REF=<git ref> (e.g. origin/main): the default render,
#      with these env entries removed, is byte-identical to the chart at
#      that ref (the chart reaches the cluster before the images, and older
#      images ignore the unknown env vars).
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0
ENV_NAME=SKQUAD_CHAT_STREAMING
OP_ENV=SKQUAD_AGENT_CHAT_STREAMING
OP_MODELS=SKQUAD_AGENT_CHAT_STREAMING_DISABLED_MODELS

say() { printf '%-72s %s\n' "$1" "$2"; }
pass() { say "$1" PASS; }
fail() { say "$1" "FAIL${2:+ ($2)}"; FAILS=$((FAILS+1)); }

command -v helm >/dev/null 2>&1 || { echo "helm not installed" >&2; exit 2; }
python3 -c 'import yaml' 2>/dev/null || { echo "python3 with PyYAML required" >&2; exit 2; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

BASE=(--set toolGateway.internalToken=x --set apiServer.authMode=oidc)

render() { # render <out> [helm args...]
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "$@" > "$out" \
    || { echo "helm template $* failed" >&2; exit 2; }
}

render_fails() { # render_fails <label> <expected-message> [helm args...]
  local label="$1" want="$2"; shift 2
  local out
  if out="$(helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "$@" 2>&1)"; then
    fail "$label" "render succeeded"
  elif grep -qF -- "$want" <<<"$out"; then
    pass "$label"
  else
    fail "$label" "render failed without the expected message"
  fi
}

# comp_env <rendered> <component> <env name>: prints "<count> <value>" for
# the env entry on that component's containers ("0 -" when absent).
comp_env() {
  python3 - "$1" "$2" "$3" <<'PY'
import sys, yaml
path, comp, name = sys.argv[1:4]
deps = [d for d in yaml.safe_load_all(open(path)) if d and d.get("kind") == "Deployment"
        and d["metadata"].get("labels", {}).get("app.kubernetes.io/component") == comp]
if len(deps) != 1:
    print(f"ERR want 1 {comp} Deployment, got {len(deps)}"); sys.exit(0)
hits = [e for c in deps[0]["spec"]["template"]["spec"]["containers"] for e in c.get("env", []) if e["name"] == name]
v = hits[0].get("value") if hits else "-"
print(len(hits), v if isinstance(v, str) else f"<{type(v).__name__}:{v}>")
PY
}

# without_env <rendered> <out>: re-serialises every document with the
# chat streaming env entries dropped from every container.
without_env() {
  python3 - "$1" "$2" "$ENV_NAME" "$OP_ENV" "$OP_MODELS" <<'PY'
import sys, yaml
path, out, *names = sys.argv[1:]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
for d in docs:
    pod = ((d.get("spec") or {}).get("template") or {}).get("spec") if isinstance(d.get("spec"), dict) else None
    for c in (pod or {}).get("containers", []) or []:
        if "env" in c:
            c["env"] = [e for e in c["env"] if e.get("name") not in names]
yaml.safe_dump_all(docs, open(out, "w"), sort_keys=True)
PY
}

expect() { # expect <label> <rendered> <component> <env name> <want "count value">
  local got
  got="$(comp_env "$2" "$3" "$4")"
  [[ "$got" == "$5" ]] && pass "$1" || fail "$1" "got $got"
}

# --- 1. default: off ------------------------------------------------------------
render "$TMP/default.yaml"
expect "default: api-server $ENV_NAME=\"false\"" "$TMP/default.yaml" api-server "$ENV_NAME" "1 false"
expect "default: operator $OP_ENV=\"false\"" "$TMP/default.yaml" operator "$OP_ENV" "1 false"
expect "default: operator $OP_MODELS=\"\"" "$TMP/default.yaml" operator "$OP_MODELS" "1 "

# --- 2. on -----------------------------------------------------------------------
render "$TMP/on.yaml" --set chatStreaming.enabled=true --set 'chatStreaming.disabledModels={model-a,model-b}'
expect "chatStreaming.enabled=true: api-server $ENV_NAME=\"true\"" "$TMP/on.yaml" api-server "$ENV_NAME" "1 true"
expect "chatStreaming.enabled=true: operator $OP_ENV=\"true\"" "$TMP/on.yaml" operator "$OP_ENV" "1 true"
expect "disabledModels: operator $OP_MODELS=\"model-a,model-b\"" "$TMP/on.yaml" operator "$OP_MODELS" "1 model-a,model-b"

# --- 3. only booleans render -------------------------------------------------------
for bad in on true False; do
  render_fails "--set-string chatStreaming.enabled=$bad fails the render" \
    "chatStreaming.enabled must be a boolean" --set-string "chatStreaming.enabled=$bad"
done
render_fails "chatStreaming.enabled=1 fails the render" \
  "chatStreaming.enabled must be a boolean" --set "chatStreaming.enabled=1"
render_fails "chatStreaming.enabled=null fails the render" \
  "chatStreaming.enabled must be a boolean" --set "chatStreaming.enabled=null"
render_fails "a disabled model name with a comma fails the render" \
  "chatStreaming.disabledModels must list model names" --set 'chatStreaming.disabledModels={a\,b}'
render_fails "an empty disabled model name fails the render" \
  "chatStreaming.disabledModels must list model names" --set-json 'chatStreaming.disabledModels=[" "]'
render_fails "a non-string disabled model fails the render" \
  "chatStreaming.disabledModels must list model names" --set-json 'chatStreaming.disabledModels=[1]'

# --- 4. only the env entry changes ---------------------------------------------------
without_env "$TMP/default.yaml" "$TMP/default-stripped.yaml"
without_env "$TMP/on.yaml" "$TMP/on-stripped.yaml"
cmp -s "$TMP/default-stripped.yaml" "$TMP/on-stripped.yaml" \
  && pass "the values change only their own env entries" \
  || fail "the values change only their own env entries"

# --- 5. optional: identical to a base ref apart from the env entry --------------------
if [[ -n "${BASE_REF:-}" ]]; then
  REPO="$(cd "$DIR/.." && pwd)"
  mkdir -p "$TMP/base"
  if git -C "$REPO" archive "$BASE_REF" charts/skquad | tar -x -C "$TMP/base"; then
    if helm template skquad "$TMP/base/charts/skquad" --namespace "$NS" "${BASE[@]}" > "$TMP/base.yaml" 2>/dev/null; then
      without_env "$TMP/base.yaml" "$TMP/base-stripped.yaml"
      cmp -s "$TMP/base-stripped.yaml" "$TMP/default-stripped.yaml" \
        && pass "BASE_REF=$BASE_REF: default render differs only by these env entries" \
        || fail "BASE_REF=$BASE_REF: default render differs only by these env entries"
    else
      fail "BASE_REF=$BASE_REF" "helm template failed at the base ref"
    fi
  else
    fail "BASE_REF=$BASE_REF" "git archive failed"
  fi
fi

if [[ "$FAILS" -gt 0 ]]; then
  echo "check_chat_streaming_template: $FAILS assertion(s) FAILED" >&2
  exit 1
fi
echo "check_chat_streaming_template: ALL PASS"

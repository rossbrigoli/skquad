#!/usr/bin/env bash
# check_chat_streaming_template.sh — ADR-0031 chart-shape assertions for the
# chat streaming switch chatStreaming.enabled (SKQUAD_CHAT_STREAMING).
#
# Renders the chart with `helm template` and asserts:
#
#   1. default: SKQUAD_CHAT_STREAMING renders "false", once, on the
#      api-server;
#   2. --set chatStreaming.enabled=true renders "true";
#   3. a non-boolean value (--set-string "on", "true", a number, null)
#      fails the render with a message naming the key;
#   4. the switch changes nothing but its own env entry;
#   5. optional BASE_REF=<git ref> (e.g. origin/main): the default render,
#      with SKQUAD_CHAT_STREAMING removed, is byte-identical to the chart at
#      that ref (the chart reaches the cluster before the api-server image,
#      and an older image ignores the unknown env var).
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0
ENV_NAME=SKQUAD_CHAT_STREAMING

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

# api_env <rendered>: prints "<count> <value>" for SKQUAD_CHAT_STREAMING on
# the api-server container ("0 -" when absent).
api_env() {
  python3 - "$1" "$ENV_NAME" <<'PY'
import sys, yaml
path, name = sys.argv[1:3]
deps = [d for d in yaml.safe_load_all(open(path)) if d and d.get("kind") == "Deployment"
        and d["metadata"].get("labels", {}).get("app.kubernetes.io/component") == "api-server"]
if len(deps) != 1:
    print(f"ERR want 1 api-server Deployment, got {len(deps)}"); sys.exit(0)
hits = [e for c in deps[0]["spec"]["template"]["spec"]["containers"] for e in c.get("env", []) if e["name"] == name]
v = hits[0].get("value") if hits else "-"
print(len(hits), v if isinstance(v, str) else f"<{type(v).__name__}:{v}>")
PY
}

# without_env <rendered> <out>: re-serialises every document with the
# switch's env entry dropped from every container.
without_env() {
  python3 - "$1" "$2" "$ENV_NAME" <<'PY'
import sys, yaml
path, out, name = sys.argv[1:]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
for d in docs:
    pod = ((d.get("spec") or {}).get("template") or {}).get("spec") if isinstance(d.get("spec"), dict) else None
    for c in (pod or {}).get("containers", []) or []:
        if "env" in c:
            c["env"] = [e for e in c["env"] if e.get("name") != name]
yaml.safe_dump_all(docs, open(out, "w"), sort_keys=True)
PY
}

expect() { # expect <label> <rendered> <want "count value">
  local got
  got="$(api_env "$2")"
  [[ "$got" == "$3" ]] && pass "$1" || fail "$1" "got $got"
}

# --- 1. default: off ------------------------------------------------------------
render "$TMP/default.yaml"
expect "default: $ENV_NAME=\"false\"" "$TMP/default.yaml" "1 false"

# --- 2. on -----------------------------------------------------------------------
render "$TMP/on.yaml" --set chatStreaming.enabled=true
expect "chatStreaming.enabled=true: $ENV_NAME=\"true\"" "$TMP/on.yaml" "1 true"

# --- 3. only booleans render -------------------------------------------------------
for bad in on true False; do
  render_fails "--set-string chatStreaming.enabled=$bad fails the render" \
    "chatStreaming.enabled must be a boolean" --set-string "chatStreaming.enabled=$bad"
done
render_fails "chatStreaming.enabled=1 fails the render" \
  "chatStreaming.enabled must be a boolean" --set "chatStreaming.enabled=1"
render_fails "chatStreaming.enabled=null fails the render" \
  "chatStreaming.enabled must be a boolean" --set "chatStreaming.enabled=null"

# --- 4. only the env entry changes ---------------------------------------------------
without_env "$TMP/default.yaml" "$TMP/default-stripped.yaml"
without_env "$TMP/on.yaml" "$TMP/on-stripped.yaml"
cmp -s "$TMP/default-stripped.yaml" "$TMP/on-stripped.yaml" \
  && pass "the switch changes only its own env entry" \
  || fail "the switch changes only its own env entry"

# --- 5. optional: identical to a base ref apart from the env entry --------------------
if [[ -n "${BASE_REF:-}" ]]; then
  REPO="$(cd "$DIR/.." && pwd)"
  mkdir -p "$TMP/base"
  if git -C "$REPO" archive "$BASE_REF" charts/skquad | tar -x -C "$TMP/base"; then
    if helm template skquad "$TMP/base/charts/skquad" --namespace "$NS" "${BASE[@]}" > "$TMP/base.yaml" 2>/dev/null; then
      without_env "$TMP/base.yaml" "$TMP/base-stripped.yaml"
      cmp -s "$TMP/base-stripped.yaml" "$TMP/default-stripped.yaml" \
        && pass "BASE_REF=$BASE_REF: default render differs only by the env entry" \
        || fail "BASE_REF=$BASE_REF: default render differs only by the env entry"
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

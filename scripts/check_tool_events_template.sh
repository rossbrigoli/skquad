#!/usr/bin/env bash
# check_tool_events_template.sh — ADR-0024 chart-shape assertions for the
# tool-call audit switches apiServer.toolEvents.enabled (kill switch) and
# apiServer.toolEvents.execFailClosed.
#
# The api-server reads both with strconv.ParseBool and falls back to true
# on anything it cannot parse, so the chart must hand it exactly "true" or
# "false". Renders the chart with `helm template` and asserts:
#
#   1. default: SKQUAD_TOOL_EVENTS_ENABLED and
#      SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED render "true", once each;
#   2. --set ...=false renders "false" (a `default` in the template would
#      turn false into true and silently disable the kill switch), for each
#      switch alone and both together;
#   3. a non-boolean value (--set-string "off", "False", "true", a number,
#      null) fails the render with a message naming the key;
#   4. the switches change nothing but their own env entries;
#   5. optional BASE_REF=<git ref> (e.g. origin/main): the default render,
#      with these two env entries removed, is byte-identical to the chart at
#      that ref (the chart reaches the cluster before the api-server image,
#      and an older image ignores the two unknown env vars).
#
# Needs helm and python3 with PyYAML. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0
ENV_ON=SKQUAD_TOOL_EVENTS_ENABLED
ENV_EXEC=SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED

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

# api_env <rendered> <env name>: prints "<count> <value>" for the env entry
# on the api-server container ("0 -" when absent). The value is printed as
# rendered (a YAML string), so "true" and true are told apart.
api_env() {
  python3 - "$1" "$2" <<'PY'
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

# without_env <rendered> <out>: re-serialises every document with the two
# tool-event env entries dropped from every container.
without_env() {
  python3 - "$1" "$2" "$ENV_ON" "$ENV_EXEC" <<'PY'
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

expect() { # expect <label> <rendered> <env name> <want "count value">
  local got
  got="$(api_env "$2" "$3")"
  [[ "$got" == "$4" ]] && pass "$1" || fail "$1" "got $got"
}

# --- 1. default ---------------------------------------------------------------
render "$TMP/default.yaml"
expect "default: $ENV_ON=\"true\"" "$TMP/default.yaml" "$ENV_ON" "1 true"
expect "default: $ENV_EXEC=\"true\"" "$TMP/default.yaml" "$ENV_EXEC" "1 true"

# --- 2. false stays false -----------------------------------------------------
render "$TMP/off.yaml" --set apiServer.toolEvents.enabled=false
expect "enabled=false renders \"false\"" "$TMP/off.yaml" "$ENV_ON" "1 false"
expect "enabled=false leaves execFailClosed \"true\"" "$TMP/off.yaml" "$ENV_EXEC" "1 true"
render "$TMP/open.yaml" --set apiServer.toolEvents.execFailClosed=false
expect "execFailClosed=false renders \"false\"" "$TMP/open.yaml" "$ENV_EXEC" "1 false"
expect "execFailClosed=false leaves enabled \"true\"" "$TMP/open.yaml" "$ENV_ON" "1 true"
render "$TMP/both.yaml" --set apiServer.toolEvents.enabled=false --set apiServer.toolEvents.execFailClosed=false
expect "both false: $ENV_ON=\"false\"" "$TMP/both.yaml" "$ENV_ON" "1 false"
expect "both false: $ENV_EXEC=\"false\"" "$TMP/both.yaml" "$ENV_EXEC" "1 false"
render "$TMP/on.yaml" --set apiServer.toolEvents.enabled=true --set apiServer.toolEvents.execFailClosed=true
cmp -s "$TMP/default.yaml" "$TMP/on.yaml" && pass "explicit true renders the same as the default" \
  || fail "explicit true renders the same as the default"

# --- 3. non-booleans fail the render ------------------------------------------
for key in enabled execFailClosed; do
  for bad in off False true no 0; do
    render_fails "--set-string $key=$bad fails the render" \
      "apiServer.toolEvents.$key must be a boolean" --set-string "apiServer.toolEvents.$key=$bad"
  done
  render_fails "$key=1 (a number) fails the render" \
    "apiServer.toolEvents.$key must be a boolean" --set "apiServer.toolEvents.$key=1"
  render_fails "$key=null fails the render" \
    "apiServer.toolEvents.$key must be a boolean" --set "apiServer.toolEvents.$key=null"
done

# --- 4. only the two env entries change ----------------------------------------
without_env "$TMP/default.yaml" "$TMP/default-stripped.yaml"
without_env "$TMP/both.yaml" "$TMP/both-stripped.yaml"
cmp -s "$TMP/default-stripped.yaml" "$TMP/both-stripped.yaml" \
  && pass "the switches change only their own env entries" \
  || fail "the switches change only their own env entries"

# --- 5. optional: identical to a base ref apart from the two entries -----------
if [[ -n "${BASE_REF:-}" ]]; then
  REPO="$(cd "$DIR/.." && pwd)"
  mkdir -p "$TMP/base"
  if git -C "$REPO" archive "$BASE_REF" charts/skquad | tar -x -C "$TMP/base"; then
    if helm template skquad "$TMP/base/charts/skquad" --namespace "$NS" "${BASE[@]}" > "$TMP/base.yaml" 2>/dev/null; then
      without_env "$TMP/base.yaml" "$TMP/base-stripped.yaml"
      cmp -s "$TMP/base-stripped.yaml" "$TMP/default-stripped.yaml" \
        && pass "BASE_REF=$BASE_REF: default render differs only by the two env entries" \
        || fail "BASE_REF=$BASE_REF: default render differs only by the two env entries"
    else
      fail "BASE_REF=$BASE_REF" "helm template failed at the base ref"
    fi
  else
    fail "BASE_REF=$BASE_REF" "git archive failed"
  fi
fi

if [[ "$FAILS" -gt 0 ]]; then
  echo "check_tool_events_template: $FAILS assertion(s) FAILED" >&2
  exit 1
fi
echo "check_tool_events_template: ALL PASS"

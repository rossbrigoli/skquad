#!/usr/bin/env bash
# exec_tiers_drill.sh — ADR-0028 (S-457) local drill for exec risk tiers
# and the owner's approval. Runs on one machine like tool_events_drill.sh:
# a throwaway Postgres container, the control plane built from this tree
# (dev auth, loopback only) and the agent runtime from this tree, driven by
# a scripted OpenAI-compatible model stub. No cluster, no real model.
#
# Scenarios:
#   1  medium: an allowlisted command runs; an unlisted one, shell control
#      syntax, command substitution, a PATH assignment, a look-alike
#      program and a symlink to another program are refused, and none of
#      them ran.
#   2  high, approve once: the unlisted command waits for the owner, the
#      owner sees its argv, approves once, it runs once. The same command
#      again asks again; denied with a reason, it does not run and the
#      model sees the reason. Call events carry tier and approval.
#   3  high, standing family: the owner approves "ls -a *"; another
#      "ls -a" command then runs without asking, "ls -l" still asks.
#   4  forged agent calls (curl with the agent credential): an approval
#      consumed for a different argv, a consumed approval reused, another
#      agent consuming it, consume after the tier dropped, an ask at
#      medium, the pending cap, an unprintable argv, and a grant request
#      for the system-exec resource are all refused.
#   5  high, nobody answers: with approvalWaitSeconds 4 the call ends
#      refused with "waiting for the squad owner's approval" and nothing ran.
#      Needs a control plane that accepts approvalWaitSeconds (#602);
#      reported as INFO otherwise.
#
# Settings (env):
#   SCENARIOS         scenarios to run (default "1 2 3 4 5")
#   SRC               source tree (default: this checkout); needs ADR-0028 PR 1-3
#   DRILL_WORKDIR     scratch directory (default: mktemp); removed unless KEEP_WORKDIR=1
#   CONTAINER         container CLI (default: podman, else docker)
#   PG_IMAGE          default pgvector/pgvector:pg16 (migration 0001 needs pgvector)
#   RUNTIME_VENV      existing venv with skquad_runtime installed (default: build one)
#   GOTOOLCHAIN       passed to go build (default local)
#   RESULTS_FILE      JSON results (default: $TMPDIR/exec_tiers_drill-results-<time>.json)
#
# Credentials are generated per run, kept in mode-600 files under the
# work dir and never printed. Exit 0 = all PASS, 1 = a FAIL, 2 = setup error.

set -u -o pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC="${SRC:-$(cd "$HERE/../.." && pwd)}"
SCENARIOS="${SCENARIOS:-1 2 3 4 5}"
PG_IMAGE="${PG_IMAGE:-pgvector/pgvector:pg16}"
KEEP_WORKDIR="${KEEP_WORKDIR:-0}"

export RESULTS_FILE="${RESULTS_FILE:-${TMPDIR:-/tmp}/exec_tiers_drill-results-$(date +%Y%m%d%H%M%S).json}"

# shellcheck source=lib.sh
. "$HERE/lib.sh"
SUITE="exec_tiers_drill"

if [[ -z "${CONTAINER:-}" ]]; then
  if command -v podman >/dev/null 2>&1; then CONTAINER=podman; else CONTAINER=docker; fi
fi
for c in go python3 jq curl openssl "$CONTAINER"; do require "$c"; done
[[ -f "$SRC/agent-runtime/skquad_runtime/exec_approval.py" && -f "$SRC/control-plane/internal/httpapi/exec_confirmations.go" ]] || {
  err "SRC=$SRC lacks ADR-0028 PR 3 (exec_approval.py and exec_confirmations.go)"; exit 2; }
for p in printf touch ls; do
  [[ -x "/usr/bin/$p" || -x "/bin/$p" ]] || { err "/usr/bin/$p is needed on this machine"; exit 2; }
done

# The work dir is deleted at exit, so only accept a new or empty one.
if [[ -n "${DRILL_WORKDIR:-}" ]]; then
  if [[ -e "$DRILL_WORKDIR" && -n "$(ls -A "$DRILL_WORKDIR" 2>/dev/null)" ]]; then
    err "DRILL_WORKDIR=$DRILL_WORKDIR is not empty; it would be deleted at exit"; exit 2
  fi
  WORKDIR="$DRILL_WORKDIR"; mkdir -p "$WORKDIR" || exit 2
else
  WORKDIR="$(mktemp -d "${TMPDIR:-/tmp}/skquad-exec-tiers-drill.XXXXXX")" || exit 2
fi
chmod 700 "$WORKDIR"

CP_PID=""; RT_PID=""; STUB_PID=""; PG_ID=""
cleanup() {
  local rc=$?
  trap '' INT TERM # a second Ctrl-C must not cut the cleanup short
  for p in "$RT_PID" "$STUB_PID" "$CP_PID"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null; done
  sleep 1
  for p in "$RT_PID" "$STUB_PID" "$CP_PID"; do [[ -n "$p" ]] && kill -9 "$p" 2>/dev/null; done
  [[ -n "$PG_ID" ]] && "$CONTAINER" rm -f "$PG_ID" >/dev/null 2>&1
  if [[ "$KEEP_WORKDIR" == "1" ]]; then log "work dir kept: $WORKDIR"; else rm -rf "$WORKDIR"; fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

has() { [[ " $SCENARIOS " == *" $1 "* ]]; }
free_port() { python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'; }

PG_NAME="skquad-drill-pg-${DRILL_TS}-$(openssl rand -hex 4)"
PG_PORT="$(free_port)"; CP_PORT="$(free_port)"; CP_INT_PORT="$(free_port)"; CP_MET_PORT="$(free_port)"
STUB_PORT="$(free_port)"; RT_PORT="$(free_port)"
CP="http://127.0.0.1:${CP_PORT}"
API="$CP/api/v1"
STUB_DIR="$WORKDIR/stub"; WS="$WORKDIR/ws"
mkdir -p "$STUB_DIR/tasks" "$WS/bin" "$WS/link" "$WS/fam1" "$WS/fam2" "$WORKDIR/creds"

fail_setup() { err "$*"; exit 2; }

# --- Postgres ---------------------------------------------------------------
PG_PASSWORD="$(openssl rand -hex 16)"
log "starting $PG_IMAGE as $PG_NAME on 127.0.0.1:$PG_PORT"
# The password goes through the environment, not the command line (ps).
PG_ID=$(POSTGRES_PASSWORD="$PG_PASSWORD" "$CONTAINER" run -d --name "$PG_NAME" -e POSTGRES_DB=skquad \
  -e POSTGRES_USER=skquad -e POSTGRES_PASSWORD -p "127.0.0.1:${PG_PORT}:5432" "$PG_IMAGE") \
  || { PG_ID=""; fail_setup "could not start $PG_IMAGE"; }
pg_ready() { "$CONTAINER" exec "$PG_NAME" pg_isready -q -h 127.0.0.1 -U skquad -d skquad 2>/dev/null; }
for _ in $(seq 1 90); do pg_ready && break; sleep 1; done
pg_ready || fail_setup "postgres not ready"
psql_q() { "$CONTAINER" exec -i "$PG_NAME" psql -v ON_ERROR_STOP=1 -U skquad -d skquad -tA "$@"; }

# --- control plane ----------------------------------------------------------
log "building the control plane from $SRC"
(cd "$SRC/control-plane" && GOTOOLCHAIN="${GOTOOLCHAIN:-local}" go build -o "$WORKDIR/skquad-api" ./cmd/api) \
  || fail_setup "control-plane build failed"

# Both processes start from a clean environment, so no SKQUAD_K8S_*,
# LiteLLM or gateway setting from the caller's shell reaches a real service.
BASE_ENV=(PATH="$PATH" HOME="$HOME" TMPDIR="${TMPDIR:-/tmp}" LANG=C.UTF-8)
env -i "${BASE_ENV[@]}" SKQUAD_AUTH_MODE=dev SKQUAD_K8S_ENABLED=false \
  SKQUAD_DATABASE_URL="postgres://skquad:${PG_PASSWORD}@127.0.0.1:${PG_PORT}/skquad?sslmode=disable" \
  SKQUAD_ADDR="127.0.0.1:${CP_PORT}" SKQUAD_INTERNAL_ADDR="127.0.0.1:${CP_INT_PORT}" \
  SKQUAD_METRICS_ADDR="127.0.0.1:${CP_MET_PORT}" SKQUAD_REAPER_INTERVAL_SECONDS=2 \
  SKQUAD_TOOL_EVENTS_ENABLED=true \
  "$WORKDIR/skquad-api" >>"$WORKDIR/cp.log" 2>&1 &
CP_PID=$!
for _ in $(seq 1 60); do
  curl -fsS -o /dev/null "$CP/healthz" 2>/dev/null && break
  kill -0 "$CP_PID" 2>/dev/null || fail_setup "control plane exited (see cp.log with KEEP_WORKDIR=1)"
  sleep 0.5
done
curl -fsS -o /dev/null "$CP/healthz" 2>/dev/null || fail_setup "control plane did not become healthy"
log "control plane up on 127.0.0.1:$CP_PORT (dev auth, loopback)"

# owner <METHOD> <path> [json] [extra curl args...] — dev-auth owner call;
# body in $OUT, status in $CODE
OUT="$WORKDIR/out.json"
owner() {
  local m="$1" p="$2"; shift 2
  local args=(-sS -o "$OUT" -w '%{http_code}' -X "$m" "$API$p")
  if [[ $# -ge 1 ]]; then args+=(-H 'Content-Type: application/json' --data-binary "$1"); shift; fi
  CODE=$(curl "${args[@]}" "$@" 2>/dev/null) || CODE=000
}
# agent <name> <METHOD> <path> [json] — agent-credential call; same outputs
agent() {
  local args=(-sS -o "$OUT" -w '%{http_code}' -H @"$WORKDIR/creds/$1.headers" -X "$2" "$API$3")
  [[ $# -ge 4 ]] && args+=(-H 'Content-Type: application/json' --data-binary "$4")
  CODE=$(curl "${args[@]}" 2>/dev/null) || CODE=000
}
expect() { [[ "$CODE" == "$1" ]] || fail_setup "$2: HTTP $CODE $(head -c 300 "$OUT")"; }

# --- squad, agents, credentials ---------------------------------------------
owner POST /squads "$(jq -nc --arg n "exec-tiers-drill-$DRILL_TS" '{name:$n}')"; expect 201 "create squad"
SQ=$(jq -r .id "$OUT")

new_agent() { # new_agent <name> -> prints id; sets a fresh credential via SQL
  local name="$1" id token hash
  owner POST "/squads/$SQ/agents" "$(jq -nc --arg n "$name" '{name:$n, role:"worker"}')"; expect 201 "create agent $name"
  id=$(jq -r .id "$OUT")
  owner POST "/agents/$id/identity" '{}'; [[ "$CODE" == 201 || "$CODE" == 200 ]] || fail_setup "identity $name: HTTP $CODE"
  # The API never returns an agent credential (it goes to a Kubernetes
  # Secret, a no-op here), so set a known one: hash = b64raw(sha256(token)).
  token=$(openssl rand -hex 32)
  hash=$(printf '%s' "$token" | openssl dgst -sha256 -binary | base64 | tr -d '=')
  psql_q -c "UPDATE agent_identities SET credential_hash='${hash}' WHERE agent_id='${id}'" >/dev/null \
    || fail_setup "set credential for $name"
  ( umask 077
    printf '%s' "$token" >"$WORKDIR/creds/$name"
    printf 'Authorization: Bearer %s\nX-Skquad-Agent-ID: %s\nX-Skquad-Worker-ID: %s\n' "$token" "$id" "$name" >"$WORKDIR/creds/$name.headers" )
  printf '%s' "$id"
}
AG_RT=$(new_agent drill-rt) || exit 2
AG_OTHER=$(new_agent drill-other) || exit 2

# exec is off twice by default: platform-wide and per agent (shell group).
owner PATCH /admin/tools/exec '{"enabled":true}'; expect 200 "enable exec"
grant_exec() { # grant_exec <agent id>
  local etag grants
  etag=$(curl -sS -D - -o "$OUT" "$API/agents/$1/builtin-grants" | tr -d '\r' | awk -F': ' 'tolower($1)=="etag"{print $2}')
  grants=$(jq -c '(.granted // []) + ["exec"] | unique' "$OUT")
  owner PUT "/agents/$1/builtin-grants" "$(jq -nc --argjson t "$grants" '{tools:$t}')" -H "If-Match: $etag"
  expect 200 "grant exec to $1"
}
grant_exec "$AG_RT"; grant_exec "$AG_OTHER"

# set_tier <agent id> <tier> <allowed json array> — PUT exec-settings with If-Match
set_tier() {
  local etag
  etag=$(curl -sS -D - -o "$OUT" "$API/agents/$1/exec-settings" | tr -d '\r' | awk -F': ' 'tolower($1)=="etag"{print $2}')
  [[ -n "$etag" ]] || fail_setup "no ETag on exec settings: $(head -c 200 "$OUT")"
  owner PUT "/agents/$1/exec-settings" "$(jq -nc --arg t "$2" --argjson a "$3" '{tier:$t, allowed_commands:$a}')" \
    -H "If-Match: $etag"
  expect 200 "set tier $2"
  [[ "$(jq -r .effective_tier "$OUT")" == "$2" ]] || fail_setup "effective tier is $(jq -r .effective_tier "$OUT"), want $2"
}
ALLOW='["printf *"]'
log "squad and agents ready (drill-rt runs tasks, drill-other is curl-only)"

# --- the workspace's look-alikes (scenario 1) -------------------------------
# A script named printf that would leave a mark, and a symlink named printf
# to touch. Neither may stand in for the allowlisted /usr/bin/printf.
printf '#!/bin/sh\n: > "%s/s1-lookalike-ran"\n' "$WS" >"$WS/bin/printf"; chmod 755 "$WS/bin/printf"
ln -s "$(command -v touch)" "$WS/link/printf"

# --- model stub -------------------------------------------------------------
cat >"$WORKDIR/stub.py" <<'PY'
"""Scripted OpenAI-compatible chat stub for exec_tiers_drill.sh."""
import json, os, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DIR, WS = sys.argv[2], sys.argv[3]

def ex(cmd):
    return {"tool": "exec", "args": {"command": cmd}}

SCRIPTS = {
    "s1": [ex("printf drill-medium-ok"),
           ex(f"touch {WS}/s1-unlisted"),
           ex(f"printf a; touch {WS}/s1-chain"),
           ex(f"printf $(touch {WS}/s1-subst)"),
           ex(f"PATH={WS}/bin printf x"),
           ex(f"{WS}/bin/printf x"),
           ex(f"{WS}/link/printf {WS}/s1-symlink")],
    "s2": [ex(f"touch {WS}/s2-once"), ex(f"touch {WS}/s2-once")],
    "s3": [ex(f"ls -a {WS}/fam1"), ex(f"ls -a {WS}/fam2"), ex(f"ls -l {WS}/fam1")],
    "s5": [ex(f"touch {WS}/s5-late")],
}

def wait_for(path, seconds):
    end = time.time() + seconds
    while time.time() < end:
        if os.path.exists(path):
            return True
        time.sleep(0.2)
    return False

class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        msgs = body.get("messages") or []
        task = ((body.get("litellm_metadata") or {}).get("skquad_task_id") or "")
        step = sum(1 for m in msgs if m.get("role") == "assistant")
        last_tool = next((str(m.get("content") or "") for m in reversed(msgs) if m.get("role") == "tool"), "")
        mapping = os.path.join(DIR, "tasks", task)
        scen = open(mapping).read().strip() if wait_for(mapping, 15) else ""
        with open(os.path.join(DIR, "requests.jsonl"), "a") as f:
            f.write(json.dumps({"task": task, "scenario": scen, "step": step, "last_tool": last_tool[:800]}) + "\n")
        script = SCRIPTS.get(scen, [])
        if step < len(script):
            item = script[step]
            msg = {"role": "assistant", "content": None, "tool_calls": [{
                "id": f"c{step}", "type": "function",
                "function": {"name": item["tool"], "arguments": json.dumps(item["args"])}}]}
        else:
            msg = {"role": "assistant", "content": "skquad_status: done"}
        out = json.dumps({"id": "drill", "object": "chat.completion", "model": "drill-model",
                          "choices": [{"index": 0, "message": msg, "finish_reason": "stop"}],
                          "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
python3 -I "$WORKDIR/stub.py" "$STUB_PORT" "$STUB_DIR" "$WS" >>"$WORKDIR/stub.log" 2>&1 &
STUB_PID=$!

# --- agent runtime ----------------------------------------------------------
if [[ -n "${RUNTIME_VENV:-}" ]]; then
  PY="$RUNTIME_VENV/bin/python"
else
  log "installing the agent runtime into a venv (pip)"
  python3 -m venv "$WORKDIR/venv" || fail_setup "venv"
  # Build from a copy: pip builds in-tree and would leave build/ and
  # *.egg-info in SRC.
  cp -a "$SRC/agent-runtime" "$WORKDIR/rt-src" || fail_setup "copy agent-runtime"
  rm -rf "$WORKDIR/rt-src/.venv" "$WORKDIR/rt-src/build"
  "$WORKDIR/venv/bin/pip" install -q "$WORKDIR/rt-src" >>"$WORKDIR/pip.log" 2>&1 || fail_setup "pip install agent-runtime"
  PY="$WORKDIR/venv/bin/python"
fi
"$PY" -c 'import skquad_runtime.exec_approval' 2>/dev/null || fail_setup "$PY cannot import skquad_runtime.exec_approval"
( umask 077; printf 'drill-virtual-key' >"$WORKDIR/creds/vkey" )

# The runtime reads the agent's exec settings when a task starts, so each
# scenario sets the tier first, then starts the runtime and its task.
rt_start() {
  env -i "${BASE_ENV[@]}" SKQUAD_AGENT_ID="$AG_RT" SKQUAD_SQUAD_ID="$SQ" SKQUAD_DEFAULT_MODEL=drill-model \
    SKQUAD_CONTROL_PLANE_URL="$CP" SKQUAD_LLM_GATEWAY_URL="http://127.0.0.1:${STUB_PORT}" \
    SKQUAD_AGENT_CREDENTIAL_PATH="$WORKDIR/creds/drill-rt" SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH="$WORKDIR/creds/vkey" \
    SKQUAD_TASK_TIMEOUT_SECONDS=600 SKQUAD_TASK_POLL_INTERVAL_SECONDS=1 SKQUAD_INBOX_POLL_INTERVAL_SECONDS=1 \
    SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS=50 \
    SKQUAD_WORKSPACE_ENABLED=false SKQUAD_WORKSPACE_BASE="$WS" SKQUAD_TASK_SUBAGENT_ENABLED=false \
    SKQUAD_RUNTIME_HOST=127.0.0.1 SKQUAD_RUNTIME_PORT="$RT_PORT" LITELLM_LOCAL_MODEL_COST_MAP=True \
    "$PY" -I -c 'import logging; logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s"); from skquad_runtime.runtime import main; main()' \
    >>"$WORKDIR/runtime.log" 2>&1 &
  RT_PID=$!
  for _ in $(seq 1 120); do
    curl -fsS -o /dev/null "http://127.0.0.1:${RT_PORT}/readyz" 2>/dev/null && return 0
    kill -0 "$RT_PID" 2>/dev/null || break
    sleep 0.5
  done
  fail_setup "agent runtime not ready (see runtime.log with KEEP_WORKDIR=1)"
}
rt_stop() {
  [[ -n "$RT_PID" ]] || return 0
  kill -TERM "$RT_PID" 2>/dev/null
  for _ in $(seq 1 20); do kill -0 "$RT_PID" 2>/dev/null || break; sleep 0.5; done
  kill -9 "$RT_PID" 2>/dev/null; wait "$RT_PID" 2>/dev/null; RT_PID=""
}

# --- helpers ----------------------------------------------------------------
new_task() { # new_task <title> <scenario> -> prints task id
  owner POST "/squads/$SQ/board/tasks" "$(jq -nc --arg t "$1" --arg a "$AG_RT" '{title:$t, description:"ADR-0028 drill", assignee_agent_id:$a}')"
  expect 201 "create task $1"
  local id; id=$(jq -r .id "$OUT")
  printf '%s' "$2" >"$STUB_DIR/tasks/$id"
  printf '%s' "$id"
}
stub_req() { # stub_req <task> <step> -> the logged request line, if any
  [[ -f "$STUB_DIR/requests.jsonl" ]] || return 1
  jq -c --arg t "$1" --argjson s "$2" 'select(.task==$t and .step==$s)' "$STUB_DIR/requests.jsonl" | head -1 | grep .
}
wait_stub() { # wait_stub <task> <step> <seconds>
  local end=$((SECONDS + $3))
  while (( SECONDS < end )); do stub_req "$1" "$2" >/dev/null && return 0; sleep 0.5; done
  return 1
}
seen() { stub_req "$1" "$2" | jq -r .last_tool; } # what the model saw after step-1
# tool_saw <check> <task> <step> <jq test on last_tool> <detail>
tool_saw() {
  if ! wait_stub "$2" "$3" 60; then record "$SUITE" "$1" FAIL "$5: no model step $3"; return; fi
  if stub_req "$2" "$3" | jq -e ".last_tool | $4" >/dev/null; then record "$SUITE" "$1" PASS "$5"
  else record "$SUITE" "$1" FAIL "$5; the model saw: $(seen "$2" "$3" | head -c 240)"; fi
}
not_ran() { # not_ran <check> <file> <detail>
  if [[ -e "$2" ]]; then record "$SUITE" "$1" FAIL "$3: $2 exists"; else record "$SUITE" "$1" PASS "$3"; fi
}
# wait_pending <argv json> <seconds> -> prints the confirmation id; the
# owner's view of a pending exec confirmation for drill-rt with that argv
wait_pending() {
  local end=$((SECONDS + $2)) id
  while (( SECONDS < end )); do
    owner GET "/confirmations?mine=true&state=pending"
    if [[ "$CODE" == 200 ]]; then
      id=$(jq -r --arg a "$AG_RT" --argjson v "$1" \
        '[.[] | select(.agent_id==$a and .exec_argv==$v)][0].id // empty' "$OUT")
      [[ -n "$id" ]] && { printf '%s' "$id"; return 0; }
    fi
    sleep 0.5
  done
  return 1
}
pending_count() {
  owner GET "/confirmations?mine=true&state=pending"
  jq -r --arg a "$AG_RT" '[.[] | select(.agent_id==$a)] | length' "$OUT"
}
# wait_ended <task>: the task's run is over, so the next scenario's task
# is not held behind it (the runtime is stopped between scenarios).
wait_ended() {
  local end=$((SECONDS + 90))
  while (( SECONDS < end )); do
    owner GET "/squads/$SQ/tasks/$1/tool-events"
    [[ "$CODE" == 200 ]] && jq -e '(.executions | length) > 0 and (.executions[0].execution_status != "active")' "$OUT" >/dev/null && return 0
    sleep 1
  done
  record "$SUITE" "ended-$1" FAIL "the task's run was still active after 90 s"
}
call_fields() { # call_fields <task> -> the exec call events' fields, one JSON per line
  owner GET "/squads/$SQ/tasks/$1/tool-events"
  jq -c '[.events[]? | select(.kind=="call" and .tool=="exec") | .fields]' "$OUT"
}

# --- scenario 1: medium ------------------------------------------------------
if has 1; then
  log "scenario 1: medium runs only the allowlist, without a shell"
  set_tier "$AG_RT" medium "$ALLOW"
  rt_start
  T=$(new_task "drill s1 medium" s1) || exit 2
  tool_saw s1-allowed "$T" 1 'contains("drill-medium-ok")' "printf (allowlisted) ran"
  tool_saw s1-unlisted "$T" 2 'contains("refused")' "touch (not on the list) refused"
  tool_saw s1-chain "$T" 3 'contains("refused")' "a ';' chain refused"
  tool_saw s1-subst "$T" 4 'contains("refused")' "command substitution refused"
  tool_saw s1-path-assign "$T" 5 'contains("refused")' "a PATH= prefix refused"
  tool_saw s1-lookalike "$T" 6 'contains("refused")' "a workspace script named printf refused"
  tool_saw s1-symlink "$T" 7 'contains("refused")' "a symlink named printf to touch refused"
  for f in s1-unlisted s1-chain s1-subst s1-lookalike-ran s1-symlink; do
    not_ran "s1-not-run-$f" "$WS/$f" "nothing refused ran ($f)"
  done
  fields=$(call_fields "$T")
  if jq -e 'length >= 7 and all(.[]; .tier=="medium")' <<<"$fields" >/dev/null; then
    record "$SUITE" s1-events PASS "every exec call event carries tier medium"
  else
    record "$SUITE" s1-events FAIL "call events: $(head -c 300 <<<"$fields")"
  fi
  wait_ended "$T"
  rt_stop
fi

# --- scenario 2: high, approve once, ask again, deny -------------------------
if has 2; then
  log "scenario 2: high asks the owner; one approval runs one call"
  set_tier "$AG_RT" high "$ALLOW"
  rt_start
  T=$(new_task "drill s2 approve once" s2) || exit 2
  ARGV=$(jq -nc --arg p "$WS/s2-once" '["touch",$p]')
  if C1=$(wait_pending "$ARGV" 60); then
    record "$SUITE" s2-asked PASS "the owner sees the exact argv waiting"
    not_ran s2-waits "$WS/s2-once" "nothing ran before the answer"
    owner POST "/confirmations/$C1/approve-once" '{}'; expect 200 "approve once"
    tool_saw s2-ran-once "$T" 1 '. != null' "the approved call returned"
    [[ -e "$WS/s2-once" ]] && record "$SUITE" s2-ran PASS "the approved command ran" \
      || record "$SUITE" s2-ran FAIL "the approved command did not run"
    before=$(stat -c %Y.%N "$WS/s2-once" 2>/dev/null || echo none)
    sleep 1.1
    if C2=$(wait_pending "$ARGV" 60) && [[ "$C2" != "$C1" ]]; then
      record "$SUITE" s2-single-use PASS "the same command asked again (new confirmation)"
      owner POST "/confirmations/$C2/deny" '{"reason":"drill says no"}'; expect 200 "deny"
      tool_saw s2-denied "$T" 2 'contains("drill says no") and contains("nothing ran")' "the model sees the owner's reason"
      after=$(stat -c %Y.%N "$WS/s2-once" 2>/dev/null || echo none)
      [[ "$before" == "$after" ]] && record "$SUITE" s2-denied-not-run PASS "the denied command did not run" \
        || record "$SUITE" s2-denied-not-run FAIL "the file changed after the deny"
    else
      record "$SUITE" s2-single-use FAIL "no second confirmation for the repeated command"
    fi
    fields=$(call_fields "$T")
    if jq -e 'map(.approval) | index("once") != null and index("denied") != null' <<<"$fields" >/dev/null \
      && jq -e 'all(.[]; .tier=="high")' <<<"$fields" >/dev/null; then
      record "$SUITE" s2-events PASS "call events carry tier high and approval once/denied"
    else
      record "$SUITE" s2-events FAIL "call events: $(head -c 300 <<<"$fields")"
    fi
  else
    record "$SUITE" s2-asked FAIL "no pending confirmation with argv $ARGV"
  fi
  wait_ended "$T"
  rt_stop
fi

# --- scenario 3: standing family ---------------------------------------------
if has 3; then
  log "scenario 3: a standing family approval covers the family only"
  set_tier "$AG_RT" high "$ALLOW"
  rt_start
  T=$(new_task "drill s3 family" s3) || exit 2
  if C=$(wait_pending "$(jq -nc --arg p "$WS/fam1" '["ls","-a",$p]')" 60); then
    owner POST "/confirmations/$C/approve-standing" '{"scope":"family"}'; expect 200 "approve standing family"
    jq -e '.standing_grant.tool | startswith("exec*")' "$OUT" >/dev/null \
      && record "$SUITE" s3-family-grant PASS "the standing grant is a family grant ($(jq -r .standing_grant.tool "$OUT"))" \
      || record "$SUITE" s3-family-grant FAIL "standing grant: $(jq -c .standing_grant "$OUT" | head -c 200)"
    tool_saw s3-first "$T" 1 '. != null' "the approved call returned"
    tool_saw s3-family-runs "$T" 2 'contains("refused") | not' "ls -a on another path ran without asking"
    if C3=$(wait_pending "$(jq -nc --arg p "$WS/fam1" '["ls","-l",$p]')" 60); then
      record "$SUITE" s3-other-asks PASS "ls -l (outside the family) still asks"
      owner POST "/confirmations/$C3/deny" '{"reason":"drill"}'
    else
      record "$SUITE" s3-other-asks FAIL "ls -l did not ask"
    fi
    fields=$(call_fields "$T")
    jq -e 'map(.approval) | index("standing") != null' <<<"$fields" >/dev/null \
      && record "$SUITE" s3-events PASS "the family run is recorded as approval standing" \
      || record "$SUITE" s3-events FAIL "call events: $(head -c 300 <<<"$fields")"
    # The grant must not outlive the drill's scenario 4 expectations.
    gid=$(jq -r .standing_grant.id "$OUT" 2>/dev/null)
    [[ -n "$gid" && "$gid" != null ]] && owner DELETE "/standing-grants/$gid"
  else
    record "$SUITE" s3-asked FAIL "no pending confirmation for ls -a"
  fi
  wait_ended "$T"
  rt_stop
fi

# --- scenario 4: forged agent calls ------------------------------------------
if has 4; then
  log "scenario 4: forged calls with the agent credential"
  set_tier "$AG_RT" high "$ALLOW"
  TOUCH=$(command -v touch)
  ask() { agent drill-rt POST /agents/me/exec/confirmations "$(jq -nc --argjson a "$1" --arg p "$TOUCH" '{argv:$a, program:$p}')"; }
  consume() { agent "$1" POST "/agents/me/exec/confirmations/$2/consume" "$(jq -nc --argjson a "$3" '{argv:$a}')"; }

  A=$(jq -nc --arg p "$WS/s4-a" '["touch",$p]')
  ask "$A"; expect 200 "ask s4-a"; CA=$(jq -r .confirmation_id "$OUT")
  owner POST "/confirmations/$CA/approve-once" '{}'; expect 200 "approve s4-a"
  consume drill-rt "$CA" "$(jq -nc --arg p "$WS/s4-other" '["touch",$p]')"
  [[ "$CODE" == 200 ]] && jq -e '.allowed == false' "$OUT" >/dev/null \
    && record "$SUITE" s4-other-argv PASS "an approval does not release a different argv ($(jq -r .reason "$OUT"))" \
    || record "$SUITE" s4-other-argv FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  consume drill-other "$CA" "$A"
  [[ "$CODE" == 404 ]] && record "$SUITE" s4-other-agent PASS "another agent cannot consume it (404)" \
    || record "$SUITE" s4-other-agent FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  consume drill-rt "$CA" "$A"
  [[ "$CODE" == 200 ]] && jq -e '.allowed == true and .mode == "once"' "$OUT" >/dev/null \
    && record "$SUITE" s4-consume PASS "the right argv consumes the approval once" \
    || record "$SUITE" s4-consume FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  consume drill-rt "$CA" "$A"
  if [[ "$CODE" != 200 ]] || jq -e '.allowed == false' "$OUT" >/dev/null; then
    record "$SUITE" s4-reuse PASS "a consumed approval is not reused (HTTP $CODE $(jq -r '.reason // .error.code // empty' "$OUT"))"
  else
    record "$SUITE" s4-reuse FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  fi

  B=$(jq -nc --arg p "$WS/s4-b" '["touch",$p]')
  ask "$B"; expect 200 "ask s4-b"; CB=$(jq -r .confirmation_id "$OUT")
  owner POST "/confirmations/$CB/approve-once" '{}'; expect 200 "approve s4-b"
  set_tier "$AG_RT" medium "$ALLOW"
  consume drill-rt "$CB" "$B"
  [[ "$CODE" == 200 ]] && jq -e '.allowed == false and .reason == "exec_tier_changed"' "$OUT" >/dev/null \
    && record "$SUITE" s4-tier-recheck PASS "after the tier dropped the approval no longer releases the call" \
    || record "$SUITE" s4-tier-recheck FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  ask "$(jq -nc --arg p "$WS/s4-c" '["touch",$p]')"
  [[ "$CODE" == 409 ]] && jq -e '.error.code == "exec_tier_not_high"' "$OUT" >/dev/null \
    && record "$SUITE" s4-medium-ask PASS "an ask at medium is refused (409 exec_tier_not_high)" \
    || record "$SUITE" s4-medium-ask FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  set_tier "$AG_RT" high "$ALLOW"

  agent drill-rt POST /agents/me/exec/confirmations "$(jq -nc --arg p "$TOUCH" '{argv:["touch","a\u202eb"], program:$p}')"
  [[ "$CODE" == 400 ]] && record "$SUITE" s4-unprintable PASS "an argv with a bidi control is refused (400)" \
    || record "$SUITE" s4-unprintable FAIL "HTTP $CODE $(head -c 200 "$OUT")"

  # The pending cap: what is already waiting counts; ask until full.
  have=$(pending_count); i=0; last=""
  while (( have + i < 10 )); do
    last=$(jq -nc --arg p "$WS/s4-cap-$i" '["touch",$p]'); ask "$last"; expect 200 "ask cap $i"; i=$((i + 1))
  done
  ask "$(jq -nc --arg p "$WS/s4-cap-over" '["touch",$p]')"
  [[ "$CODE" == 429 ]] && record "$SUITE" s4-cap PASS "the 11th waiting command is refused (429)" \
    || record "$SUITE" s4-cap FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  if [[ -n "$last" ]]; then
    ask "$last"
    [[ "$CODE" == 200 ]] && jq -e '.mode == "pending"' "$OUT" >/dev/null \
      && record "$SUITE" s4-cap-reuse PASS "asking again for a waiting command reuses it at the cap" \
      || record "$SUITE" s4-cap-reuse FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  fi

  SYSX=736b7175-6164-4000-8000-000000000003 # storage.SystemExecResourceID
  owner POST /grant-requests "$(jq -nc --arg r "$SYSX" --arg a "$AG_RT" '{resource_id:$r, agent_id:$a}')"
  [[ "$CODE" == 409 ]] && jq -e '.error.code == "system_exec_not_grantable"' "$OUT" >/dev/null \
    && record "$SUITE" s4-not-grantable PASS "system-exec cannot be granted (409)" \
    || record "$SUITE" s4-not-grantable FAIL "HTTP $CODE $(head -c 200 "$OUT")"
  for f in s4-a s4-b s4-other; do not_ran "s4-not-run-$f" "$WS/$f" "the API calls ran nothing ($f)"; done
fi

# --- scenario 5: nobody answers ----------------------------------------------
if has 5; then
  log "scenario 5: a short approval wait ends refused"
  owner GET /admin/tools
  pol=$(jq -c '[.tools[] | select(.name=="exec")][0].policy // {} | . + {approvalWaitSeconds: 4}' "$OUT")
  owner PATCH /admin/tools/exec "$(jq -nc --argjson p "$pol" '{policy:$p}')"
  if [[ "$CODE" != 200 ]]; then
    record "$SUITE" s5-wait INFO "this control plane does not accept approvalWaitSeconds (HTTP $CODE); needs #602"
  else
    # Scenario 4 may have filled the pending cap.
    psql_q -c "UPDATE pending_confirmations SET state='expired' WHERE agent_id='${AG_RT}' AND state='pending'" >/dev/null
    set_tier "$AG_RT" high "$ALLOW"
    rt_start
    T=$(new_task "drill s5 no answer" s5) || exit 2
    t0=$SECONDS
    tool_saw s5-refused "$T" 1 'contains("waiting for the squad owner") and contains("nothing ran")' "no answer within 4 s ends the call refused"
    (( SECONDS - t0 < 40 )) && record "$SUITE" s5-bounded PASS "the call ended in $((SECONDS - t0)) s" \
      || record "$SUITE" s5-bounded FAIL "the call took $((SECONDS - t0)) s"
    not_ran s5-not-run "$WS/s5-late" "nothing ran without an answer"
    wait_ended "$T"
    rt_stop
  fi
fi

flush_results "$SUITE"
summary_exit

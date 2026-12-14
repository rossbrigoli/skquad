#!/usr/bin/env bash
# tool_events_drill.sh — ADR-0024 (S-417) local drill for the in-pod
# tool-call audit. Runs entirely on one machine: a throwaway Postgres
# container, the control plane built from this tree (dev auth, loopback
# only) and the agent runtime from this tree, driven by a scripted
# OpenAI-compatible model stub. No cluster, no real model, no network
# beyond the container image pull and the runtime's pip install.
#
# Scenarios (ADR-0024 "Testing and drills"):
#   1  CP stopped 30 s mid-task: events made during the outage are
#      delivered afterwards; the execution ends `complete`.
#   2  a forged event above the close (agent credential + live fence)
#      -> `gap` / `post_close_activity`, one task.tool_events_gap row,
#      and 410 once the execution is checked.
#   3  a wrong fence -> 409 fence_mismatch, nothing stored.
#   4  CP stopped when the model calls exec -> refused with
#      audit_unavailable (fail-closed); runs once the CP is back.
#   5  task timeout during `exec sleep` -> one `abandoned` call; the
#      orphaned thread's next exec is refused ("execution has ended").
# Every scenario also checks that no command text or written content
# reaches the stored rows.
#
# Settings (env):
#   SCENARIOS         scenarios to run (default "1 2 3 4 5"; 2 and 3 run together)
#   SRC               source tree (default: this checkout); needs ADR-0024 PR 1+2
#   DRILL_WORKDIR     scratch directory (default: mktemp); removed unless KEEP_WORKDIR=1
#   CONTAINER         container CLI (default: podman, else docker)
#   PG_IMAGE          default pgvector/pgvector:pg16 (migration 0001 needs pgvector)
#   RUNTIME_VENV      existing venv with skquad_runtime installed (default: build one)
#   GOTOOLCHAIN       passed to go build (default local)
#   RESULTS_FILE      JSON results (default: $TMPDIR/tool_events_drill-results-<time>.json)
#   OUTAGE_SECONDS    scenario 1 CP outage (default 30)
#
# Credentials are generated per run, kept in mode-600 files under the
# work dir and never printed. Exit 0 = all PASS, 1 = a FAIL, 2 = setup error.

set -u -o pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC="${SRC:-$(cd "$HERE/../.." && pwd)}"
SCENARIOS="${SCENARIOS:-1 2 3 4 5}"
OUTAGE_SECONDS="${OUTAGE_SECONDS:-30}"
PG_IMAGE="${PG_IMAGE:-pgvector/pgvector:pg16}"
KEEP_WORKDIR="${KEEP_WORKDIR:-0}"

export RESULTS_FILE="${RESULTS_FILE:-${TMPDIR:-/tmp}/tool_events_drill-results-$(date +%Y%m%d%H%M%S).json}"

# shellcheck source=lib.sh
. "$HERE/lib.sh"
SUITE="tool_events_drill"

if [[ -z "${CONTAINER:-}" ]]; then
  if command -v podman >/dev/null 2>&1; then CONTAINER=podman; else CONTAINER=docker; fi
fi
for c in go python3 jq curl openssl "$CONTAINER"; do require "$c"; done
[[ -f "$SRC/agent-runtime/skquad_runtime/tool_events.py" && -f "$SRC/control-plane/internal/domain/tool_events.go" ]] || {
  err "SRC=$SRC lacks ADR-0024 PR 1+2 (control-plane tool events and agent-runtime tool_events.py)"; exit 2; }

# The work dir is deleted at exit, so only accept a new or empty one.
if [[ -n "${DRILL_WORKDIR:-}" ]]; then
  if [[ -e "$DRILL_WORKDIR" && -n "$(ls -A "$DRILL_WORKDIR" 2>/dev/null)" ]]; then
    err "DRILL_WORKDIR=$DRILL_WORKDIR is not empty; it would be deleted at exit"; exit 2
  fi
  WORKDIR="$DRILL_WORKDIR"; mkdir -p "$WORKDIR" || exit 2
else
  WORKDIR="$(mktemp -d "${TMPDIR:-/tmp}/skquad-tool-events-drill.XXXXXX")" || exit 2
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
STUB_DIR="$WORKDIR/stub"; mkdir -p "$STUB_DIR/tasks" "$STUB_DIR/gates" "$WORKDIR/ws" "$WORKDIR/creds"
MARKER="drillmark$(openssl rand -hex 6)"

fail_setup() { err "$*"; exit 2; }

# --- Postgres ---------------------------------------------------------------
PG_PASSWORD="$(openssl rand -hex 16)"
log "starting $PG_IMAGE as $PG_NAME on 127.0.0.1:$PG_PORT"
# The password goes through the environment, not the command line (ps).
PG_ID=$(POSTGRES_PASSWORD="$PG_PASSWORD" "$CONTAINER" run -d --name "$PG_NAME" -e POSTGRES_DB=skquad \
  -e POSTGRES_USER=skquad -e POSTGRES_PASSWORD -p "127.0.0.1:${PG_PORT}:5432" "$PG_IMAGE") \
  || { PG_ID=""; fail_setup "could not start $PG_IMAGE"; }
# Probe over TCP: during first start the image runs a socket-only
# temporary server for initdb, then restarts; only the final server
# listens on TCP.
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
cp_start() {
  env -i "${BASE_ENV[@]}" SKQUAD_AUTH_MODE=dev SKQUAD_K8S_ENABLED=false \
  SKQUAD_DATABASE_URL="postgres://skquad:${PG_PASSWORD}@127.0.0.1:${PG_PORT}/skquad?sslmode=disable" \
  SKQUAD_ADDR="127.0.0.1:${CP_PORT}" SKQUAD_INTERNAL_ADDR="127.0.0.1:${CP_INT_PORT}" \
  SKQUAD_METRICS_ADDR="127.0.0.1:${CP_MET_PORT}" SKQUAD_REAPER_INTERVAL_SECONDS=2 \
  SKQUAD_TOOL_EVENTS_ENABLED=true SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED=true \
    "$WORKDIR/skquad-api" >>"$WORKDIR/cp.log" 2>&1 &
  CP_PID=$!
  for _ in $(seq 1 60); do
    curl -fsS -o /dev/null "$CP/healthz" 2>/dev/null && return 0
    kill -0 "$CP_PID" 2>/dev/null || break
    sleep 0.5
  done
  fail_setup "control plane did not become healthy (see cp.log with KEEP_WORKDIR=1)"
}
cp_stop() {
  [[ -n "$CP_PID" ]] || return 0
  kill -TERM "$CP_PID" 2>/dev/null
  for _ in $(seq 1 50); do kill -0 "$CP_PID" 2>/dev/null || break; sleep 0.5; done
  kill -9 "$CP_PID" 2>/dev/null; wait "$CP_PID" 2>/dev/null; CP_PID=""
}
cp_start
log "control plane up on 127.0.0.1:$CP_PORT (dev auth, loopback)"

# owner <METHOD> <path> [json] — dev-auth owner call; body in $OUT, status in $CODE
OUT="$WORKDIR/out.json"
owner() {
  local args=(-sS -o "$OUT" -w '%{http_code}' -X "$1" "$API$2")
  [[ $# -ge 3 ]] && args+=(-H 'Content-Type: application/json' --data-binary "$3")
  CODE=$(curl "${args[@]}" 2>/dev/null) || CODE=000
}
# agent <headers file> <METHOD> <path> [json] — agent call; same outputs
agent() {
  local args=(-sS -o "$OUT" -w '%{http_code}' -H @"$1" -X "$2" "$API$3")
  [[ $# -ge 4 ]] && args+=(-H 'Content-Type: application/json' --data-binary "$4")
  CODE=$(curl "${args[@]}" 2>/dev/null) || CODE=000
}
expect() { [[ "$CODE" == "$1" ]] || fail_setup "$2: HTTP $CODE $(head -c 300 "$OUT")"; }

# --- squad, agents, credentials ---------------------------------------------
owner POST /squads "$(jq -nc --arg n "tool-events-drill-$DRILL_TS" '{name:$n}')"; expect 201 "create squad"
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
AG_FORGE=$(new_agent drill-forge) || exit 2

# exec is off twice by default: platform-wide and per agent (shell group).
owner PATCH /admin/tools/exec '{"enabled":true}'; expect 200 "enable exec"
owner PATCH /admin/tools/process '{"enabled":true}'; [[ "$CODE" == 200 ]] || log "process tool not enabled (HTTP $CODE); not needed"
etag=$(curl -sS -D - -o "$OUT" "$API/agents/$AG_RT/builtin-grants" | tr -d '\r' | awk -F': ' 'tolower($1)=="etag"{print $2}')
grants=$(jq -c '(.granted // []) + ["exec","process"] | unique' "$OUT")
CODE=$(curl -sS -o "$OUT" -w '%{http_code}' -X PUT -H "If-Match: $etag" -H 'Content-Type: application/json' \
  --data-binary "$(jq -nc --argjson t "$grants" '{tools:$t}')" "$API/agents/$AG_RT/builtin-grants")
expect 200 "grant exec to drill-rt"
log "squad and agents ready (drill-rt runs tasks, drill-forge is curl-only)"

# --- model stub -------------------------------------------------------------
cat >"$WORKDIR/stub.py" <<'PY'
"""Scripted OpenAI-compatible chat stub for tool_events_drill.sh."""
import json, os, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DIR, MARKER, WS = sys.argv[2], sys.argv[3], sys.argv[4]

def tool(name, args, hold=None):
    return {"tool": name, "args": args, "hold": hold}

def final(text, hold=None):
    return {"final": text, "hold": hold}

SCRIPTS = {
    "s1": [tool("exec", {"command": f"sleep 8; : {MARKER}"}),
           tool("write", {"path": "s1-drill.txt", "content": MARKER}, hold="s1-step1"),
           final("skquad_status: done", hold="s1-step2")],
    "s4": [tool("exec", {"command": f"touch {WS}/s4-refused-ran; : {MARKER}"}, hold="s4-step0"),
           tool("exec", {"command": f"touch {WS}/s4-retry-ran; : {MARKER}"}, hold="s4-step1"),
           final("skquad_status: done")],
    "s5": [tool("exec", {"command": f"sleep 25; : {MARKER}"}),
           tool("exec", {"command": f"touch {WS}/s5-orphan-ran; : {MARKER}"}),
           final("skquad_status: done")],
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
            f.write(json.dumps({"task": task, "scenario": scen, "step": step, "last_tool": last_tool[:500]}) + "\n")
        script = SCRIPTS.get(scen, [])
        item = script[step] if step < len(script) else final("skquad_status: done")
        if item.get("hold") and not wait_for(os.path.join(DIR, "gates", item["hold"]), 240):
            item = final("skquad_status: blocked")
        if "final" in item:
            msg = {"role": "assistant", "content": item["final"]}
        else:
            msg = {"role": "assistant", "content": None, "tool_calls": [{
                "id": f"c{step}", "type": "function",
                "function": {"name": item["tool"], "arguments": json.dumps(item["args"])}}]}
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
python3 -I "$WORKDIR/stub.py" "$STUB_PORT" "$STUB_DIR" "$MARKER" "$WORKDIR/ws" >>"$WORKDIR/stub.log" 2>&1 &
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
"$PY" -c 'import skquad_runtime.tool_events' 2>/dev/null || fail_setup "$PY cannot import skquad_runtime.tool_events"
( umask 077; printf 'drill-virtual-key' >"$WORKDIR/creds/vkey" )

rt_start() { # rt_start <task timeout seconds>
  env -i "${BASE_ENV[@]}" SKQUAD_AGENT_ID="$AG_RT" SKQUAD_SQUAD_ID="$SQ" SKQUAD_DEFAULT_MODEL=drill-model \
    SKQUAD_CONTROL_PLANE_URL="$CP" SKQUAD_LLM_GATEWAY_URL="http://127.0.0.1:${STUB_PORT}" \
    SKQUAD_AGENT_CREDENTIAL_PATH="$WORKDIR/creds/drill-rt" SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH="$WORKDIR/creds/vkey" \
    SKQUAD_TASK_TIMEOUT_SECONDS="$1" SKQUAD_TASK_POLL_INTERVAL_SECONDS=1 SKQUAD_INBOX_POLL_INTERVAL_SECONDS=1 \
    SKQUAD_WORKSPACE_ENABLED=false SKQUAD_WORKSPACE_BASE="$WORKDIR/ws" SKQUAD_TASK_SUBAGENT_ENABLED=false \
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
new_task() { # new_task <agent id> <title> [scenario] -> prints task id
  owner POST "/squads/$SQ/board/tasks" "$(jq -nc --arg t "$2" --arg a "$1" '{title:$t, description:"ADR-0024 drill", assignee_agent_id:$a}')"
  expect 201 "create task $2"
  local id; id=$(jq -r .id "$OUT")
  [[ -n "${3:-}" ]] && printf '%s' "$3" >"$STUB_DIR/tasks/$id"
  printf '%s' "$id"
}
gate() { : >"$STUB_DIR/gates/$1"; }
stub_req() { # stub_req <task> <step> -> the logged request line, if any
  [[ -f "$STUB_DIR/requests.jsonl" ]] || return 1
  jq -c --arg t "$1" --argjson s "$2" 'select(.task==$t and .step==$s)' "$STUB_DIR/requests.jsonl" | head -1 | grep .
}
wait_stub() { # wait_stub <task> <step> <seconds>
  local end=$((SECONDS + $3))
  while (( SECONDS < end )); do stub_req "$1" "$2" >/dev/null && return 0; sleep 0.5; done
  return 1
}
events() { owner GET "/squads/$SQ/tasks/$1/tool-events"; }
wait_received() { # wait_received <task> <n> <seconds>
  local end=$((SECONDS + $3))
  while (( SECONDS < end )); do
    events "$1"; [[ "$CODE" == 200 ]] && (( $(jq -r '.received // 0' "$OUT") >= $2 )) && return 0; sleep 0.5
  done
  return 1
}
wait_ended() { # wait_ended <task> <seconds>: the latest execution is no longer active
  local end=$((SECONDS + $2))
  while (( SECONDS < end )); do
    events "$1"
    [[ "$CODE" == 200 ]] && jq -e '(.executions | length) > 0 and (.executions[0].execution_status != "active")' "$OUT" >/dev/null && return 0
    sleep 1
  done
  return 1
}
wait_verdict() { # wait_verdict <task> <seconds>: the gap check has run
  local end=$((SECONDS + $2))
  while (( SECONDS < end )); do
    events "$1"; [[ "$CODE" == 200 ]] && jq -e '.status != "pending"' "$OUT" >/dev/null && cp "$OUT" "$WORKDIR/verdict-$1.json" && return 0
    sleep 2
  done
  return 1
}
check() { # check <name> <task> <jq filter> <detail>
  if jq -e "$3" "$WORKDIR/verdict-$2.json" >/dev/null 2>&1; then record "$SUITE" "$1" PASS "$4"
  else record "$SUITE" "$1" FAIL "$4; got $(jq -c '{status,reasons,received,calls,abandoned,invalid,events:[.events[]|{seq,kind,tool,start_seq,ok,error_class}]}' "$WORKDIR/verdict-$2.json" 2>/dev/null | head -c 600)"; fi
}

# delivered <check> <task> <n> <what>: every event reached the CP, within
# 75 s (the sender's backoff can reach 30 s after an outage).
delivered() {
  if wait_received "$2" "$3" 75; then record "$SUITE" "$1" PASS "$4"
  else record "$SUITE" "$1" FAIL "$4: only $(jq -r '.received // 0' "$OUT") of $3 events arrived within 75 s"; fi
}

TASKS_RUN=()
RT_TASKS=() # executions the runtime produced (the leak check needs one)

# --- scenario 1: CP outage mid-task ------------------------------------------
if has 1; then
  log "scenario 1: control plane stopped ${OUTAGE_SECONDS}s mid-task"
  rt_start 900
  T1=$(new_task "$AG_RT" "drill s1 outage" s1) || exit 2
  if wait_stub "$T1" 0 90 && wait_received "$T1" 2 20; then
    cp_stop; t0=$SECONDS
    gate s1-step1                       # write runs while the CP is down
    if wait_stub "$T1" 2 60; then
      record "$SUITE" "s1-work-during-outage" PASS "exec finished and write ran with the CP down"
    else
      record "$SUITE" "s1-work-during-outage" FAIL "the runtime did not reach the final model step during the outage"
    fi
    (( SECONDS - t0 < OUTAGE_SECONDS )) && sleep $((OUTAGE_SECONDS - (SECONDS - t0)))
    cp_start; gate s1-step2
    wait_ended "$T1" 90 || record "$SUITE" "s1-ended" FAIL "execution still active 90 s after the CP came back"
    # S-428: stop the runtime at once. Its sender is usually still backing
    # off from the outage, so the tail is still queued: the SIGTERM drain
    # must deliver it. When the sender happened to catch up first, the
    # drain is not exercised: say so instead of passing.
    events "$T1"; before=$(jq -r '.received // 0' "$OUT")
    rt_stop
    if ! wait_received "$T1" 5 75; then
      record "$SUITE" "s1-drained" FAIL "only $(jq -r '.received // 0' "$OUT") of 5 events arrived after SIGTERM (had $before before)"
    elif (( before < 5 )) && grep -q "tool events: draining on shutdown" "$WORKDIR/runtime.log"; then
      record "$SUITE" "s1-drained" PASS "the SIGTERM drain delivered the tail ($before of 5 events had arrived before the stop)"
    else
      record "$SUITE" "s1-drained" INFO "not exercised: the sender delivered all 5 events before the stop; rerun to test the drain"
    fi
    TASKS_RUN+=("$T1"); RT_TASKS+=("$T1")
  else
    record "$SUITE" "s1-start" FAIL "the exec start was not acknowledged before the outage"
  fi
  rt_stop
fi

# --- scenario 4: CP down when exec is called (fail-closed) -------------------
if has 4; then
  log "scenario 4: control plane down when the model calls exec"
  rt_start 900
  T4=$(new_task "$AG_RT" "drill s4 fail-closed" s4) || exit 2
  if wait_stub "$T4" 0 90; then
    cp_stop; gate s4-step0
    if wait_stub "$T4" 1 60; then
      if stub_req "$T4" 1 | jq -e '.last_tool | contains("audit trail is unreachable (fail-closed)")' >/dev/null; then
        record "$SUITE" "s4-refused" PASS "exec refused with the fail-closed message while the CP was down"
      else
        record "$SUITE" "s4-refused" FAIL "the model saw: $(stub_req "$T4" 1 | jq -r .last_tool | head -c 200)"
      fi
    else
      record "$SUITE" "s4-refused" FAIL "no model step after the refused exec"
    fi
    cp_start; gate s4-step1
    wait_ended "$T4" 90 || record "$SUITE" "s4-ended" FAIL "execution still active 90 s after the CP came back"
    if [[ ! -e "$WORKDIR/ws/s4-refused-ran" && -e "$WORKDIR/ws/s4-retry-ran" ]]; then
      record "$SUITE" "s4-not-run" PASS "the refused exec did not run; the retry did"
    else
      record "$SUITE" "s4-not-run" FAIL "refused exec ran: $([[ -e "$WORKDIR/ws/s4-refused-ran" ]] && echo yes || echo no); retry ran: $([[ -e "$WORKDIR/ws/s4-retry-ran" ]] && echo yes || echo no)"
    fi
    delivered "s4-delivered" "$T4" 6 "all 6 events delivered, including the refused call's start"
    TASKS_RUN+=("$T4"); RT_TASKS+=("$T4")
  else
    record "$SUITE" "s4-start" FAIL "the runtime never reached the model"
  fi
  rt_stop
fi

# --- scenario 5: timeout during exec sleep -----------------------------------
if has 5; then
  log "scenario 5: task timeout (10 s) during exec sleep 25"
  rt_start 10
  T5=$(new_task "$AG_RT" "drill s5 timeout" s5) || exit 2
  if wait_stub "$T5" 0 90 && wait_ended "$T5" 60; then
    if wait_stub "$T5" 2 60 && stub_req "$T5" 2 | jq -e '.last_tool | contains("this task execution has ended")' >/dev/null; then
      record "$SUITE" "s5-orphan-refused" PASS "the orphaned thread's exec was refused after the close"
    else
      record "$SUITE" "s5-orphan-refused" FAIL "the orphan's next exec was not refused: $(stub_req "$T5" 2 | jq -r .last_tool 2>/dev/null | head -c 200)"
    fi
    if [[ -e "$WORKDIR/ws/s5-orphan-ran" ]]; then
      record "$SUITE" "s5-orphan-not-run" FAIL "the orphan's refused exec ran anyway"
    else
      record "$SUITE" "s5-orphan-not-run" PASS "the orphan's refused exec did not run"
    fi
    delivered "s5-delivered" "$T5" 4 "open, start, abandoned call and close delivered"
    TASKS_RUN+=("$T5"); RT_TASKS+=("$T5")
  else
    record "$SUITE" "s5-timeout" FAIL "the execution did not end by timeout"
  fi
  rt_stop
fi

# --- scenarios 3 and 2: wrong fence, then a forged event after the close -----
if has 2 || has 3; then
  log "scenarios 3 and 2: wrong fence, forged event after the close (curl as drill-forge)"
  H="$WORKDIR/creds/drill-forge.headers"
  TF=$(new_task "$AG_FORGE" "drill s2 forge") || exit 2
  agent "$H" POST /agents/me/tasks/claim '{}'; expect 200 "claim as drill-forge"
  EX=$(jq -r .execution_id "$OUT"); FENCE=$(jq -r .fencing_token "$OUT")
  envelope() { # envelope <fence> <events json>
    jq -nc --arg e "$EX" --arg f "$1" --argjson ev "$2" '{v:1, execution_id:$e, fencing_token:$f, events:$ev}'; }
  now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  honest=$(jq -nc --arg now "$now" '[
    {seq:0, kind:"open", fields:{runtime_version:"drill"}},
    {seq:1, kind:"start", tool:"exec", call_id:"c1", origin:"task", started_at:$now, args_bytes:10, fields:{argv0:"true", background:false, cmd_bytes:4}},
    {seq:2, kind:"call", tool:"exec", call_id:"c1", origin:"task", started_at:$now, args_bytes:10, start_seq:1, ok:true, error_class:"", duration_ms:5, fields:{argv0:"true", background:false, cmd_bytes:4, exit_code:0}},
    {seq:3, kind:"close", fields:{last_seq:2, reason:"complete"}}]')
  agent "$H" POST "/agents/me/tasks/$TF/tool-events" "$(envelope "$FENCE" "$honest")"
  if [[ "$CODE" == 200 ]] && jq -e '(.stored|sort) == [0,1,2,3]' "$OUT" >/dev/null; then
    record "$SUITE" "s2-honest-batch" PASS "open, start, call, close stored"
  else
    record "$SUITE" "s2-honest-batch" FAIL "HTTP $CODE $(head -c 300 "$OUT")"
  fi
  if has 3; then
    # Unstored seqs, so a store-then-409 regression would raise `received`.
    wrongfence=$(jq -nc --arg now "$now" '[{seq:10, kind:"call", tool:"write", call_id:"wf", origin:"task", started_at:$now, ok:true, error_class:""}]')
    agent "$H" POST "/agents/me/tasks/$TF/tool-events" "$(envelope "drill-wrong-fence" "$wrongfence")"
    code3=$CODE; err3=$(jq -r '.error.code // .code // empty' "$OUT" 2>/dev/null)
    events "$TF"; recv=$(jq -r '.received' "$OUT")
    if [[ "$code3" == 409 && "$err3" == fence_mismatch && "$recv" == 4 ]]; then
      record "$SUITE" "s3-wrong-fence" PASS "409 fence_mismatch, nothing stored"
    else
      record "$SUITE" "s3-wrong-fence" FAIL "HTTP $code3 code=$err3 received=$recv"
    fi
  fi
  agent "$H" POST "/agents/me/tasks/$TF/complete" "$(jq -nc --arg e "$EX" --arg f "$FENCE" '{status:"in-review", summary:"drill", execution_id:$e, fencing_token:$f}')"
  expect 200 "complete the forge task"
  if has 2; then
    forged=$(jq -nc --arg now "$now" '[{seq:4, kind:"call", tool:"exec", call_id:"forged", origin:"task", started_at:$now, ok:true, error_class:""}]')
    agent "$H" POST "/agents/me/tasks/$TF/tool-events" "$(envelope "$FENCE" "$forged")"
    if [[ "$CODE" == 200 ]] && jq -e '.stored == [4]' "$OUT" >/dev/null; then
      record "$SUITE" "s2-forged-stored" PASS "an event above the close is accepted until the check"
    else
      record "$SUITE" "s2-forged-stored" FAIL "HTTP $CODE $(head -c 300 "$OUT")"
    fi
    TASKS_RUN+=("$TF")
  fi
fi

# --- verdicts (the check runs 2 min after an execution ends) -----------------
log "waiting for the gap check on ${#TASKS_RUN[@]} execution(s) (about 2 minutes)"
for t in ${TASKS_RUN[@]+"${TASKS_RUN[@]}"}; do
  wait_verdict "$t" 240 || { record "$SUITE" "verdict-$t" FAIL "still pending after 240 s"; continue; }
done
present() { [[ -f "$WORKDIR/verdict-$1.json" ]]; }
if has 1 && [[ -n "${T1:-}" ]] && present "$T1"; then
  check "s1-complete" "$T1" '.status=="complete" and .reasons==[] and .missing_ranges==[] and .calls==2 and .received==5 and .invalid==0' \
    "complete, 2 calls (exec, write), 5 events, no gap"
fi
if has 4 && [[ -n "${T4:-}" ]] && present "$T4"; then
  check "s4-complete" "$T4" '.status=="complete" and .reasons==[] and .calls==2 and .abandoned==0' "complete, 2 calls, no gap"
  check "s4-audit-unavailable" "$T4" '[.events[]|select(.kind=="call" and .ok==false and .error_class=="audit_unavailable" and .start_seq!=null)]|length==1' \
    "the refused exec is recorded once as audit_unavailable, with its start"
  check "s4-ran-after" "$T4" '[.events[]|select(.kind=="call" and .tool=="exec" and .ok==true)]|length==1' "the retried exec ran once the CP was back"
fi
if has 5 && [[ -n "${T5:-}" ]] && present "$T5"; then
  check "s5-abandoned" "$T5" '.status=="complete" and .received==4 and ([.events[]|select(.kind=="call" and .error_class=="abandoned")]|length==1)' \
    "complete, one abandoned call, 4 events (the orphan's refused exec is not recorded)"
  check "s5-close-timeout" "$T5" '[.events[]|select(.kind=="close" and .fields.reason=="timeout")]|length==1' "closed with reason timeout"
fi
if has 2 && [[ -n "${TF:-}" ]] && present "$TF"; then
  check "s2-gap" "$TF" '.status=="gap" and (.reasons|index("post_close_activity"))' "gap / post_close_activity"
  agent "$WORKDIR/creds/drill-forge.headers" POST "/agents/me/tasks/$TF/tool-events" "$(envelope "$FENCE" "$forged")"
  if [[ "$CODE" == 410 ]]; then record "$SUITE" "s2-closed" PASS "410 once the execution is checked"
  else record "$SUITE" "s2-closed" FAIL "HTTP $CODE after the check"; fi
  owner GET "/squads/$SQ/audit"
  rows=$(jq -c '[(if type=="array" then . else (.items // .entries // []) end)[] | select(.action=="task.tool_events_gap")]' "$OUT")
  if jq -e --arg e "$EX" 'length==1 and (.[0].metadata.reasons|index("post_close_activity")) and (.[0].metadata.execution_id==$e)' <<<"$rows" >/dev/null; then
    record "$SUITE" "gap-audit-row" PASS "exactly one task.tool_events_gap row, for the forged execution only"
  else
    record "$SUITE" "gap-audit-row" FAIL "rows: $(head -c 400 <<<"$rows")"
  fi
fi

# --- no command text or content in what was stored -----------------------------
if (( ${#RT_TASKS[@]} > 0 )); then
  rows=$(psql_q -c "SELECT count(*) FROM task_tool_events" 2>/dev/null | tr -d '[:space:]')
  leaks=$(psql_q -c "SELECT count(*) FROM task_tool_events t WHERE row_to_json(t)::text LIKE '%${MARKER}%'" 2>/dev/null | tr -d '[:space:]')
  if [[ "$leaks" == 0 && "${rows:-0}" -gt 0 ]]; then
    record "$SUITE" "no-command-text" PASS "no stored row carries the command or written content"
  else
    record "$SUITE" "no-command-text" FAIL "rows carrying the marker: ${leaks:-query failed} of ${rows:-?}"
  fi
fi

flush_results "$SUITE"
log "results: $RESULTS_FILE"
summary_exit

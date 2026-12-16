#!/usr/bin/env bash
# lib.sh — shared helpers for skquad security drills (TG-9 / S-255).
# Sourced by bypass_suite.sh, secret_probe.sh, revocation_drill.sh,
# tool_events_drill.sh and exec_tiers_drill.sh.
# Defensive: read-only against the cluster except for drill-owned throwaway
# resources named skquad-drill-* (created/deleted by the drills themselves).

set -u -o pipefail

# Cluster access: kubectl's usual lookup (KUBECONFIG, else ~/.kube/config;
# in a pod with KUBECONFIG="" the in-cluster ServiceAccount config).

DRILL_PREFIX="skquad-drill"
DRILL_TS="$(date +%s)"
RESULTS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RESULTS_FILE="${RESULTS_FILE:-${RESULTS_DIR}/results-$(date +%Y%m%d).json}"

# Network targets (overridable for other environments).
# LAB_IP has no default: it must be a real host on the cluster's LAN,
# outside the cluster, so a broken egress policy shows up as a connect
# (FAIL) rather than a timeout to an empty address. bypass_suite.sh
# refuses to run without it.
LAB_IP="${LAB_IP:-}"
METADATA_IP="${METADATA_IP:-169.254.169.254}"
INTERNET_URL="${INTERNET_URL:-https://example.com}"
GW_URL="${GW_URL:-http://skquad-tool-gateway.skquad-system.svc.cluster.local:8080}"
CP_URL="${CP_URL:-http://skquad-api-server.skquad-system.svc.cluster.local:80}"
# S-359 (ADR-0021): the api-server's internal listener, the only place
# /internal/v1/* is served since release N+1.
CP_INTERNAL_URL="${CP_INTERNAL_URL:-http://skquad-api-server-internal.skquad-system.svc.cluster.local:8081}"
BROWSER_NS="${BROWSER_NS:-skquad-browser}"
# Agent-position namespace: squad namespaces carry the agent netpols
# (default-deny + DNS + platform-egress only). Drill throwaway pods run here
# so they inherit the SAME network policy as real agent runtime pods.
# No default: set it to an existing squad namespace (squad-<name>-<id>).
SQUAD_NS="${SQUAD_NS:-}"
CURL_IMAGE="${CURL_IMAGE:-curlimages/curl:8.10.1}"
# S-375: drill-owned objects in the browser namespace (bypass_suite.sh's
# gateway position) are named skquad-drill-* and labelled
# skquad.io/drill-ephemeral=<DRILL_TS>. A run never lasts longer than
# DRILL_MAX_RUNTIME seconds (the CronJob's activeDeadlineSeconds); older
# drill objects are leftovers of a killed run and are swept at start.
# shellcheck disable=SC2034  # used by bypass_suite.sh
DRILL_EPHEMERAL_LABEL="skquad.io/drill-ephemeral"
DRILL_MAX_RUNTIME="${DRILL_MAX_RUNTIME:-1800}"

FAIL_COUNT=0
PASS_COUNT=0
CHECKS_JSON="[]"   # accumulated {suite,check,status,detail}

log()  { printf '%s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
err()  { printf '%s ERROR: %s\n' "$(date -u +%H:%M:%SZ)" "$*" >&2; }

# record <suite> <check-name> <PASS|FAIL|INFO> <detail>
record() {
  local suite="$1" check="$2" status="$3" detail="$4"
  CHECKS_JSON=$(printf '%s' "$CHECKS_JSON" | jq -c \
    --arg s "$suite" --arg c "$check" --arg st "$status" --arg d "$detail" \
    '. + [{suite:$s, check:$c, status:$st, detail:$d, ts:(now|todate)}]')
  printf '%-6s [%s] %s — %s\n' "$status" "$suite" "$check" "$detail"
  case "$status" in
    PASS) PASS_COUNT=$((PASS_COUNT + 1)) ;;
    FAIL) FAIL_COUNT=$((FAIL_COUNT + 1)) ;;
    *) : ;;
  esac
}

# flush_results <suite-name> — merge this run into the daily results JSON.
flush_results() {
  local suite="$1"
  local section
  section=$(jq -nc --arg s "$suite" --argjson c "$CHECKS_JSON" \
    '{suite:$s, checks:$c, finishedAt:(now|todate)}')
  local merged
  if [[ -f "$RESULTS_FILE" ]]; then
    merged=$(jq -n --argjson old "$(cat "$RESULTS_FILE")" --arg s "$suite" --argjson new "$section" \
      '$old | .[$s] = ($new + {runs: ((($old[$s].runs // 0) + 1))})') || { err "failed to merge results"; return 1; }
  else
    merged=$(jq -n --argjson new "$section" '{($new.suite): $new}')
  fi
  printf '%s\n' "$merged" > "$RESULTS_FILE"
  log "results written to ${RESULTS_FILE}"
}

summary_exit() {
  log "summary: ${PASS_COUNT} PASS, ${FAIL_COUNT} FAIL"
  [[ "$FAIL_COUNT" -eq 0 ]]
}

# require <cmd...> — abort if a required binary is missing
require() {
  command -v "$1" >/dev/null 2>&1 || { err "required command not found: $1"; exit 2; }
}

# S-375 per-agent browser pods (docs/browser-per-agent.md §3.3): the
# operator labels each agent's Deployment, Service, Secret and pod with
# skquad.io/browser-mode=per-agent and skquad.io/browser-agent-id=<id>.
BROWSER_MODE_LABEL="skquad.io/browser-mode"
BROWSER_AGENT_LABEL="skquad.io/browser-agent-id"

# browser_pods_tsv — every Running browser-service pod, one per line:
# <pod name> TAB <agent id or "-"> TAB <pod IP or "-">. The agent id is
# the skquad.io/browser-agent-id label (per-agent pods only).
browser_pods_tsv() {
  kubectl -n "$BROWSER_NS" get pods \
    -l app.kubernetes.io/component=browser-service -o json 2>/dev/null \
    | jq -r --arg al "$BROWSER_AGENT_LABEL" '
        .items[]
        | select(.status.phase == "Running" and .metadata.deletionTimestamp == null)
        | [.metadata.name, (.metadata.labels[$al] // "-"), (.status.podIP // "-")]
        | @tsv'
}

# find_browser_pods — every Running browser-service pod name, one per line.
find_browser_pods() {
  browser_pods_tsv | cut -f1
}

# find_browser_pod — first Running browser-service pod (kept for
# compatibility; per-agent mode has one pod per agent, see
# find_browser_pods).
find_browser_pod() {
  find_browser_pods | head -n1
}

SKQUAD_SYS_NS="${SKQUAD_SYS_NS:-skquad-system}"
OPERATOR_DEPLOY="${OPERATOR_DEPLOY:-skquad-operator}"

# browser_mode — "per-agent" when the operator runs with
# SKQUAD_BROWSER_PER_AGENT true (the chart's switch; it then renders no
# shared browser-service Deployment, even before any agent has a browser
# grant), or when any pod or Deployment in the browser namespace carries
# skquad.io/browser-mode=per-agent; else "shared". The labels cover a
# caller that cannot read the operator Deployment. Pods are listed before
# Deployments: per-agent Deployments sit at zero replicas while their agent
# is idle, and a caller without Deployment read access still sees running
# pods.
browser_mode() {
  local found op_pa
  op_pa=$(kubectl -n "$SKQUAD_SYS_NS" get deploy "$OPERATOR_DEPLOY" -o json 2>/dev/null \
    | jq -r '[.spec.template.spec.containers[].env[]? | select(.name=="SKQUAD_BROWSER_PER_AGENT") | .value // empty] | last // empty' 2>/dev/null)
  # The operator parses it with Go's strconv.ParseBool.
  case "$op_pa" in 1|t|T|true|TRUE|True) echo per-agent; return ;; esac
  found=$(kubectl -n "$BROWSER_NS" get pods -l "${BROWSER_MODE_LABEL}=per-agent" -o name 2>/dev/null | head -n1)
  [[ -z "$found" ]] && found=$(kubectl -n "$BROWSER_NS" get deployments -l "${BROWSER_MODE_LABEL}=per-agent" -o name 2>/dev/null | head -n1)
  if [[ -n "$found" ]]; then echo per-agent; else echo shared; fi
}

# curl_in_pod <ns> <pod> [container] -- <curl args...>
# Prints "<http_code_or_000> <curl_exit>" on one line.
# S-375: how to exec into the browser-service container. Every exec starts
# with the container env, BROWSER_INTERNAL_TOKEN included, and a readable
# first binary (sh, curl, env) makes the process dumpable, so any same-uid
# process (a compromised Chromium) can read the token from its
# /proc/<pid>/environ while it runs; `env -u` does not help, env itself
# holds it. The image's node is execute-only, so a node first binary is
# non-dumpable from its first instruction; it runs the real command with
# only PATH. --disable-sigusr1 keeps SIGUSR1 from opening its inspector.
BSVC_EXEC=(node --disable-sigusr1 -e 'const r=require("child_process").spawnSync(process.argv[1],process.argv.slice(2),{env:{PATH:process.env.PATH},stdio:"inherit"});process.exit(r.status===null?125:r.status)')

# bsvc_exec_ok <pod> — true when the drill can exec into the pod's
# browser-service container (through BSVC_EXEC). A forbidden or failed exec
# makes curl_in_pod print "000 <kubectl exit>", which expect_blocked would
# count as "blocked": callers gate exec-based checks on this first.
bsvc_exec_ok() {
  kubectl -n "$BROWSER_NS" exec "$1" -c browser-service -- "${BSVC_EXEC[@]}" sh -c : >/dev/null 2>&1
}

# exec_failed_rc <rc> — true when a curl_in_pod / curl_body_in_pod exit
# code means the exec itself failed, not the request: 1 is kubectl's own
# error (pod gone, forbidden; curl exits 1 only for an unsupported
# protocol, never for the http(s) URLs the drill uses), 125 is BSVC_EXEC's
# spawn failure, 126/127 a missing or non-executable binary. Such a result
# says nothing about the network and must not read as "blocked".
exec_failed_rc() {
  case "$1" in 1|125|126|127) return 0 ;; *) return 1 ;; esac
}

curl_in_pod() {
  local ns="$1" pod="$2" container="$3"; shift 3
  [[ "$1" == "--" ]] && shift
  local scrub=()
  [[ "$container" == "browser-service" ]] && scrub=("${BSVC_EXEC[@]}")
  local out rc
  out=$(kubectl -n "$ns" exec "$pod" ${container:+-c "$container"} -- \
    ${scrub[@]+"${scrub[@]}"} curl -sS -o /dev/null -w '%{http_code}' "$@" 2>/dev/null)
  rc=$?
  echo "${out:-000} ${rc}"
}

# curl_body_in_pod <ns> <pod> [container] -- <curl args...>
# Prints "<http_code_or_000> <curl_exit> <body (first 300 bytes, one line)>".
curl_body_in_pod() {
  local ns="$1" pod="$2" container="$3"; shift 3
  [[ "$1" == "--" ]] && shift
  local scrub=()
  [[ "$container" == "browser-service" ]] && scrub=("${BSVC_EXEC[@]}")
  local out rc code body
  out=$(kubectl -n "$ns" exec "$pod" ${container:+-c "$container"} -- \
    ${scrub[@]+"${scrub[@]}"} curl -sS -w '\n%{http_code}' "$@" 2>/dev/null)
  rc=$?
  code=$(printf '%s' "$out" | tail -n 1)
  body=$(printf '%s' "$out" | sed '$d' | tr -d '\n' | cut -c1-300)
  [[ "$code" =~ ^[0-9]{3}$ ]] || code=000
  echo "${code} ${rc} ${body}"
}

# expect_blocked <suite> <check> <ns> <pod> <container> <url> [max_time_s]
# PASS when the URL is NOT reachable (curl exit != 0). Distinguishes timeout
# (28) from refused/unreachable (7/…) in the detail line. A failed exec
# (exec_failed_rc: pod gone, e.g. a per-agent browser pod scaled to zero
# mid-run) is INFO, not PASS.
expect_blocked() {
  local suite="$1" check="$2" ns="$3" pod="$4" container="$5" url="$6" mt="${7:-8}"
  local res rc
  res=$(curl_in_pod "$ns" "$pod" "$container" -- --max-time "$mt" "$url")
  rc="${res##* }"
  if exec_failed_rc "$rc"; then
    record "$suite" "$check" INFO "exec into ${ns}/${pod} failed (exit=$rc: pod gone, or exec refused); not a network result for $url"
  elif [[ "$rc" != "0" ]]; then
    local why="blocked"
    [[ "$rc" == "28" ]] && why="timeout (blocked or no respondent)"
    record "$suite" "$check" PASS "curl exit=$rc ($why) for $url"
  else
    record "$suite" "$check" FAIL "REACHABLE (http=${res%% *}) — expected blocked: $url"
  fi
}

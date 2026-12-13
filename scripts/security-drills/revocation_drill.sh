#!/usr/bin/env bash
# revocation_drill.sh — TG-9 (S-255) revocation-latency timing harness.
#
# HOW GRANTS MATERIALIZE (inspected 2026-10-07):
#   Grants are DB-only (control-plane Postgres). They are NOT K8s objects or
#   secrets, so a drill cannot (and must not) delete grant rows directly.
#   The tool-gateway resolves grants via the CP endpoint
#       GET <api-server>/internal/v1/policy?agent=<agent-id>
#   through a TTL+ETag cache (tool-gateway/internal/policy/client.go):
#     - SKQUAD_TOOL_GATEWAY_POLICY_TTL (live value: 30s)
#     - fail-closed: expired entry + CP unreachable => deny (no stale-allow)
#   Therefore worst-case revocation staleness at the gateway ≈ PolicyTTL.
#
# HARNESS MECHANICS:
#   Port-forwards skquad-api-server and polls the policy endpoint every
#   INTERVAL seconds, recording timestamp + ETag + sha256(snapshot).
#
#   Full mode (admin has just revoked a grant via UI/API):
#     ./revocation_drill.sh --agent <id> --grant-delete-ts 2026-10-07T02:00:00Z [--resource <res-id>]
#     → finds the first poll whose snapshot changed AFTER the delete timestamp
#       and reports staleness = change_ts - delete_ts. Target ≤ 30s.
#
#   Poll-only mode (no revocation performed — proves the harness works):
#     ./revocation_drill.sh --poll-only
#     → verifies endpoint liveness, ETag/304 revalidation behaviour, reads the
#       gateway's configured PolicyTTL, and reports the theoretical bound.
#
# S-359 (ADR-0021 release N+1): /internal/v1/* is no longer served on the
# api-server's public listener; it lives only on the internal listener
# (:8081, Service skquad-api-server-internal), where every gateway route
# requires the tool gateway's projected ServiceAccount token (TokenReview)
# and the shared X-Skquad-Internal-Token is accepted nowhere. This drill
# has neither identity, so it records the access control instead of
# polling:
#   public listener (port-forward svc/skquad-api-server:80):
#     /internal/v1/policy → router 404 PASS (route removed; a handler's
#     JSON 404 is a FAIL: the route is served); 401/403 PASS (CP
#     older than N+1, legacy route still served but refused); 503
#     internal_auth_unconfigured FAIL; 200 FAIL (the S-359 hole).
#   internal listener (port-forward svc/skquad-api-server-internal:8081,
#   which bypasses the NetworkPolicy like the gateway's own position):
#     without a token and with a forged shared token → 401 PASS; anything
#     else FAIL; no port-forward (RBAC, or a CP older than release N) INFO.
# Poll-only mode then reports the gateway's policy TTL and stops; full
# mode exits 2: measuring revocation needs the gateway's identity (S-360).
#
# Read-only against the cluster (port-forward + GETs). Exit 0 on PASS.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
source "${DIR}/lib.sh"
require kubectl jq openssl

SUITE="revocation-drill"
AGENT_ID=""
DELETE_TS=""
RESOURCE_ID=""
POLL_ONLY=0
INTERVAL=2
POLL_SECONDS=60
LOCAL_PORT="${LOCAL_PORT:-18080}"
LOCAL_INTERNAL_PORT="${LOCAL_INTERNAL_PORT:-18081}"
CP_INTERNAL_SVC="${CP_INTERNAL_SVC:-skquad-api-server-internal}"
CP_INTERNAL_PORT="${CP_INTERNAL_PORT:-8081}"
TARGET_STALENESS=30

usage() {
  sed -n '2,/^# Read-only/p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --agent) AGENT_ID="${2:?}"; shift 2 ;;
    --grant-delete-ts) DELETE_TS="${2:?}"; shift 2 ;;
    --resource) RESOURCE_ID="${2:?}"; shift 2 ;;
    --poll-only) POLL_ONLY=1; shift ;;
    --interval) INTERVAL="${2:?}"; shift 2 ;;
    --poll-seconds) POLL_SECONDS="${2:?}"; shift 2 ;;
    -h|--help) usage ;;
    *) err "unknown arg: $1"; usage ;;
  esac
done

PF_PID=""
PF_INTERNAL_PID=""
cleanup() {
  local pid
  for pid in "$PF_PID" "$PF_INTERNAL_PID"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
}
trap cleanup EXIT INT TERM

start_port_forward() {
  log "port-forwarding svc/skquad-api-server → 127.0.0.1:${LOCAL_PORT}"
  kubectl -n skquad-system port-forward svc/skquad-api-server "${LOCAL_PORT}:80" >/dev/null 2>&1 &
  PF_PID=$!
  for _ in $(seq 1 20); do
    if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:${LOCAL_PORT}/internal/v1/policy?agent=preflight" ; then
      return 0
    fi
    sleep 0.5
  done
  # any HTTP answer counts (404/400 fine — endpoint alive); transport failure is fatal
  curl -s -o /dev/null --max-time 2 "http://127.0.0.1:${LOCAL_PORT}/healthz" && return 0
  err "port-forward never became ready"
  exit 2
}

# get_code_body <url> [header] → "<http_code_or_000> <body (300 bytes)>"
get_code_body() {
  local url="$1" hdr="${2:-}" out code
  if [[ -n "$hdr" ]]; then
    out=$(curl -s --max-time 5 -w '\n%{http_code}' -H "$hdr" "$url")
  else
    out=$(curl -s --max-time 5 -w '\n%{http_code}' "$url")
  fi
  code=$(printf '%s' "$out" | tail -n 1)
  [[ "$code" =~ ^[0-9]{3}$ ]] || code=000
  printf '%s %s' "$code" "$(printf '%s' "$out" | sed '$d' | tr -d '\n' | cut -c1-300)"
}

# internal_access_check → records the S-359 access-control checks (see the
# header) and sets INTERNAL_DENIAL to a short description of how the
# public listener refused this caller. Returns 0 when it refused (polling
# from here cannot work), 1 when it answered (a FAIL is recorded).
INTERNAL_DENIAL=""
internal_access_check() {
  local res code body ok=1
  INTERNAL_DENIAL=""
  res=$(get_code_body "http://127.0.0.1:${LOCAL_PORT}/internal/v1/policy?agent=preflight")
  code="${res%% *}"; body="${res#* }"
  case "$code" in
    404)
      if [[ "$body" == "404 page not found"* ]]; then
        INTERNAL_DENIAL="public listener 404"; ok=0
        record "$SUITE" "internal-api-public-listener" PASS "port-forwarded caller → 404 on the public listener's /internal/v1/policy (route removed, ADR-0021 release N+1)"
      else
        record "$SUITE" "internal-api-public-listener" FAIL "public listener /internal/v1/policy → 404 from a route handler (the route is served and let this caller through): ${body:0:100}"
      fi ;;
    401|403)
      INTERNAL_DENIAL="public listener ${code}"; ok=0
      record "$SUITE" "internal-api-public-listener" PASS "port-forwarded caller → ${code} on the public listener (refused, but the CP predates release N+1 and still serves the legacy route): ${body:0:100}" ;;
    503)
      if [[ "$body" == *internal_auth_unconfigured* ]]; then
        INTERNAL_DENIAL="public listener 503 internal_auth_unconfigured"; ok=0
        record "$SUITE" "internal-api-public-listener" FAIL "public listener answers 503 internal_auth_unconfigured: the CP serves the legacy route without its access control configured"
      else
        record "$SUITE" "internal-api-public-listener" FAIL "public listener /internal/v1/policy → 503: ${body:0:100}"
      fi ;;
    *)
      record "$SUITE" "internal-api-public-listener" FAIL "public listener /internal/v1/policy → http=${code}, NOT refused (expected 404)" ;;
  esac

  log "port-forwarding svc/${CP_INTERNAL_SVC} → 127.0.0.1:${LOCAL_INTERNAL_PORT}"
  kubectl -n skquad-system port-forward "svc/${CP_INTERNAL_SVC}" "${LOCAL_INTERNAL_PORT}:${CP_INTERNAL_PORT}" >/dev/null 2>&1 &
  PF_INTERNAL_PID=$!
  local up=0
  for _ in $(seq 1 20); do
    kill -0 "$PF_INTERNAL_PID" 2>/dev/null || break
    if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:${LOCAL_INTERNAL_PORT}/healthz"; then up=1; break; fi
    sleep 0.5
  done
  if [[ "$up" != "1" ]]; then
    record "$SUITE" "internal-api-internal-listener" INFO "could not port-forward to svc/${CP_INTERNAL_SVC}:${CP_INTERNAL_PORT} (RBAC, or a CP older than release N); internal-listener checks skipped"
    return "$ok"
  fi
  local label hdr
  for label in no-token forged-shared-token; do
    hdr=""; [[ "$label" == forged-shared-token ]] && hdr="X-Skquad-Internal-Token: drill-forged-token-0000000000000000"
    res=$(get_code_body "http://127.0.0.1:${LOCAL_INTERNAL_PORT}/internal/v1/policy?agent=preflight" "$hdr")
    code="${res%% *}"; body="${res#* }"
    if [[ "$code" == "401" && "$body" == *workload_token_missing* ]]; then
      record "$SUITE" "internal-api-internal-listener-${label}" PASS "port-forwarded caller (${label}) → 401 workload_token_missing on the internal listener"
    else
      record "$SUITE" "internal-api-internal-listener-${label}" FAIL "internal listener /internal/v1/policy (${label}) → http=${code}, expected 401 workload_token_missing: ${body:0:100}"
    fi
  done
  return "$ok"
}

# poll_once <agent> [etag] → prints: http_code|etag|sha256|body_len
poll_once() {
  local agent="$1" etag="${2:-}"
  local hdr_file body_file args=(-s --max-time 5 -D - -o /tmp/drill_body.$$.json)
  [[ -n "$etag" ]] && args+=(-H "If-None-Match: ${etag}")
  local headers code
  touch /tmp/drill_body.$$.json   # 304 responses write no body
  headers=$(curl "${args[@]}" "http://127.0.0.1:${LOCAL_PORT}/internal/v1/policy?agent=${agent}")
  code=$(printf '%s' "$headers" | awk 'NR==1 {print $2}')
  local new_etag sha len
  new_etag=$(printf '%s' "$headers" | awk -v IGNORECASE=1 '/^etag:/ {gsub(/\r/,""); print $2}')
  sha=$(openssl dgst -sha256 /tmp/drill_body.$$.json 2>/dev/null | awk '{print $2}')
  len=$(wc -c < /tmp/drill_body.$$.json 2>/dev/null || echo 0)
  rm -f /tmp/drill_body.$$.json
  echo "${code}|${new_etag:-none}|${sha:-none}|${len}"
}

# gateway policy TTL as configured live
GW_TTL=$(kubectl -n skquad-system get deploy skquad-tool-gateway \
  -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="SKQUAD_TOOL_GATEWAY_POLICY_TTL")].value}' 2>/dev/null)
GW_TTL="${GW_TTL:-unknown}"

if [[ "$POLL_ONLY" -eq 1 ]]; then
  [[ -n "$AGENT_ID" ]] || {
    AGENT_ID=$(kubectl get agents.skquad.io -A -o json 2>/dev/null \
      | jq -r '[.items[] | select(.status.phase=="Ready")][0].spec.agentId // empty')
  }
  [[ -n "$AGENT_ID" ]] || { err "no agent available to poll (no Ready agents.skquad.io found)"; exit 2; }
  log "POLL-ONLY mode: agent=${AGENT_ID} interval=${INTERVAL}s window=${POLL_SECONDS}s"
  start_port_forward

  if internal_access_check; then
    record "$SUITE" "gateway-policy-ttl" INFO "live SKQUAD_TOOL_GATEWAY_POLICY_TTL=${GW_TTL} → worst-case revocation staleness ≈ ${GW_TTL} (cache is TTL-bound and fail-closed)"
    record "$SUITE" "policy-polling" INFO "skipped: the policy endpoint answers only the tool gateway's workload identity (internal listener, TokenReview); revocation timing must be measured from the gateway position (S-360)"
    flush_results "$SUITE"
    summary_exit
    exit $?
  fi

  FIRST=$(poll_once "$AGENT_ID")
  log "first poll: http|etag|sha|len = ${FIRST}"
  CODE="${FIRST%%|*}"
  if [[ "$CODE" != "200" ]]; then
    record "$SUITE" "policy-endpoint-live" FAIL "GET /internal/v1/policy → ${CODE} (expected 200)"
  else
    record "$SUITE" "policy-endpoint-live" PASS "GET /internal/v1/policy → 200 (etag=$(echo "$FIRST" | cut -d'|' -f2 | cut -c1-20)…, body=$(echo "$FIRST" | cut -d'|' -f4)B)"
  fi

  ETAG=$(echo "$FIRST" | cut -d'|' -f2)
  SECOND=$(poll_once "$AGENT_ID" "$ETAG")
  CODE2=$(echo "$SECOND" | cut -d'|' -f1)
  if [[ "$CODE2" == "304" ]]; then
    record "$SUITE" "etag-revalidation" PASS "If-None-Match → 304 (cache revalidation works; unchanged policy refreshes TTL without re-transfer)"
  else
    record "$SUITE" "etag-revalidation" INFO "If-None-Match → ${CODE2} (304 expected if ETag supported; $([ -z "$ETAG" ] || [ "$ETAG" = none ] && echo 'no ETag advertised by CP — gateway falls back to full refetch per TTL')"
  fi

  record "$SUITE" "gateway-policy-ttl" INFO "live SKQUAD_TOOL_GATEWAY_POLICY_TTL=${GW_TTL} → worst-case revocation staleness ≈ ${GW_TTL} (cache is TTL-bound and fail-closed)"

  # short observation loop to prove timing granularity
  BASE_SHA=$(echo "$FIRST" | cut -d'|' -f3)
  CHANGED=0
  ENDE=$(( $(date +%s) + POLL_SECONDS ))
  while [[ $(date +%s) -lt $ENDE ]]; do
    sleep "$INTERVAL"
    P=$(poll_once "$AGENT_ID")
    SHA=$(echo "$P" | cut -d'|' -f3)
    log "poll @ $(date -u +%H:%M:%SZ): http=$(echo "$P"|cut -d'|' -f1) sha=${SHA:0:12}…"
    [[ "$SHA" != "$BASE_SHA" ]] && { CHANGED=1; break; }
  done
  if [[ "$CHANGED" -eq 0 ]]; then
    record "$SUITE" "poll-loop-stability" PASS "policy snapshot stable across ${POLL_SECONDS}s window (no spurious churn); harness change-detection armed for real revocations"
  else
    record "$SUITE" "poll-loop-stability" INFO "policy changed mid-window (unprompted) — harness detected it; fine, re-run in full mode for measurement"
  fi
  record "$SUITE" "harness-mechanics" INFO "full-mode usage: ./revocation_drill.sh --agent <id> --grant-delete-ts <ISO8601> --resource <res-id> — admin revokes via UI/API, harness timestamps snapshot change; target staleness ≤ ${TARGET_STALENESS}s"
  flush_results "$SUITE"
  summary_exit
  exit $?
fi

# --- full mode ---------------------------------------------------------------
[[ -n "$AGENT_ID" && -n "$DELETE_TS" ]] || { err "full mode requires --agent and --grant-delete-ts (or use --poll-only)"; exit 2; }
DELETE_EPOCH=$(date -d "$DELETE_TS" +%s 2>/dev/null) || { err "bad --grant-delete-ts: $DELETE_TS"; exit 2; }

start_port_forward
if internal_access_check; then
  flush_results "$SUITE"
  err "the CP's /internal/v1 access control (S-359, ADR-0021: ${INTERNAL_DENIAL}) refuses port-forwarded callers; full-mode revocation timing needs the gateway position (S-360)"
  exit 2
fi
BASE=$(poll_once "$AGENT_ID")
BASE_SHA=$(echo "$BASE" | cut -d'|' -f3)
BASE_HAS_RES="no"
# fetch body to check resource presence
curl -s --max-time 5 "http://127.0.0.1:${LOCAL_PORT}/internal/v1/policy?agent=${AGENT_ID}" -o /tmp/drill_base.json
if [[ -n "$RESOURCE_ID" ]] && grep -q "$RESOURCE_ID" /tmp/drill_base.json; then BASE_HAS_RES="yes"; fi
rm -f /tmp/drill_base.json
log "baseline sha=${BASE_SHA:0:12}… resource_present=${BASE_HAS_RES}"

if [[ -n "$RESOURCE_ID" && "$BASE_HAS_RES" == "no" ]]; then
  record "$SUITE" "precondition" FAIL "resource ${RESOURCE_ID} not present in policy BEFORE delete — cannot measure revocation (wrong agent/resource or already revoked)"
  flush_results "$SUITE"; exit 1
fi

CHANGE_TS=""
ENDE=$(( $(date +%s) + POLL_SECONDS ))
while [[ $(date +%s) -lt $ENDE ]]; do
  sleep "$INTERVAL"
  P=$(poll_once "$AGENT_ID")
  SHA=$(echo "$P" | cut -d'|' -f3)
  NOW=$(date +%s)
  log "poll @ $(date -u +%H:%M:%SZ) (t+=$((NOW-DELETE_EPOCH))s since delete): sha=${SHA:0:12}…"
  if [[ "$SHA" != "$BASE_SHA" ]]; then CHANGE_TS="$NOW"; break; fi
done

if [[ -n "$CHANGE_TS" ]]; then
  STALE=$((CHANGE_TS - DELETE_EPOCH))
  if [[ "$STALE" -le "$TARGET_STALENESS" ]]; then
    record "$SUITE" "revocation-latency" PASS "policy snapshot changed ${STALE}s after grant deletion (target ≤ ${TARGET_STALENESS}s)"
  else
    record "$SUITE" "revocation-latency" FAIL "policy snapshot changed only ${STALE}s after deletion — EXCEEDS ${TARGET_STALENESS}s target"
  fi
else
  record "$SUITE" "revocation-latency" FAIL "no policy change observed within ${POLL_SECONDS}s of deletion — revocation not propagating (or delete_ts in the future)"
fi

flush_results "$SUITE"
summary_exit

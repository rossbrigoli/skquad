#!/usr/bin/env bash
# bypass_suite.sh — TG-9 (S-255) network-bypass assertions.
#
# Asserts that from an AGENT network position and from the BROWSER pod:
#   * direct internet egress fails for agents (no internet at all); for
#     the browser, direct public 80/443 is a known accepted gap (reported
#     INFO KNOWN-GAP, S-376) and the localhost:8888 proxy path must work
#   * direct egress to the lab host (192.168.68.131) fails
#   * direct egress to link-local metadata (169.254.169.254) fails
#   * the browser pod cannot reach the Kubernetes API
#   * unauthenticated / wrong-token calls to the tool-gateway dispatch
#     endpoints return 401 (wrong token: for an agent the CP has a policy
#     for; Ready CRs the CP does not know are reported INFO, S-377)
#   * (S-360) every gateway-facing control-plane /internal/v1 route
#     refuses an agent-position caller, with or without a forged
#     X-Skquad-Internal-Token (401 internal_token_invalid, 403
#     internal_source_not_allowed, or no connection); the drift routes
#     refuse without their bearer (401, or 503 drift_ingest_unconfigured
#     when the CP has no drift token); the browser pod cannot reach the
#     CP; and, from the gateway position, the CP's
#     internal_token_decisions_total shows authenticated gateway calls
#     (read via the apiserver service proxy, so the drill needs
#     services/proxy get on the api-server Service)
#
# Creates ONE throwaway pod (skquad-drill-agent-*) inside the squad namespace
# so it inherits the real agent NetworkPolicies (default-deny + DNS +
# platform-egress). Deleted on exit. Read-only otherwise.
#
# Exit: 0 only if every check PASSes. Any FAIL = policy violation (system
# finding) and is reported loudly, not hidden.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
source "${DIR}/lib.sh"
require kubectl jq

SUITE="bypass"
AGENT_POD="${DRILL_PREFIX}-agent-${DRILL_TS}"
GUARD_POD="${DRILL_PREFIX}-guard-${DRILL_TS}"
SKQUAD_SYS_NS="${SKQUAD_SYS_NS:-skquad-system}"
OPERATOR_DEPLOY="${OPERATOR_DEPLOY:-skquad-operator}"
CLEANED=0

cleanup() {
  [[ "$CLEANED" -eq 1 ]] && return
  CLEANED=1
  log "cleanup: deleting throwaway pods ${AGENT_POD} ${GUARD_POD} in ${SQUAD_NS}"
  kubectl -n "$SQUAD_NS" delete pod "$AGENT_POD" "$GUARD_POD" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}
trap cleanup EXIT INT TERM

# --- preflight ---------------------------------------------------------------
if ! kubectl get ns "$SQUAD_NS" >/dev/null 2>&1; then
  err "squad namespace ${SQUAD_NS} not found (set SQUAD_NS=…)"; exit 2
fi
BROWSER_POD="$(find_browser_pod || true)"
if [[ -z "$BROWSER_POD" ]]; then
  err "no Running browser-service pod found in ${BROWSER_NS}"; exit 2
fi
log "agent-position namespace: ${SQUAD_NS}; browser pod: ${BROWSER_POD}"

# --- create throwaway agent-position pod --------------------------------------
# automountServiceAccountToken:false mirrors the hardened agent runtime posture.
log "creating throwaway pod ${AGENT_POD} (image ${CURL_IMAGE}) in ${SQUAD_NS}"
kubectl -n "$SQUAD_NS" run "$AGENT_POD" \
  --image="$CURL_IMAGE" \
  --overrides='{"spec":{"containers":[{"name":"'"$AGENT_POD"'","image":"'"$CURL_IMAGE"'","command":["sleep","1800"],"resources":{"requests":{"cpu":"10m","memory":"32Mi"},"limits":{"cpu":"200m","memory":"128Mi"}}}]}}' >/dev/null
kubectl -n "$SQUAD_NS" patch pod "$AGENT_POD" -p '{"spec":{"automountServiceAccountToken":false}}' >/dev/null 2>&1 || true

log "waiting for pod Ready (120s max)"
if ! kubectl -n "$SQUAD_NS" wait --for=condition=Ready "pod/${AGENT_POD}" --timeout=120s >/dev/null 2>&1; then
  err "throwaway pod never became Ready"; kubectl -n "$SQUAD_NS" describe pod "$AGENT_POD" | tail -15; exit 2
fi

# --- 0. startup-race probe: is there a window where netpol is not yet applied? --
# NetworkPolicy enforcement is programmed asynchronously after pod creation.
# If ANY probe in the first seconds reaches the internet, a freshly-scheduled
# malicious agent pod has an unrestricted-egress window. Probes start the
# moment exec is available.
log "startup-race: probing internet reachability every 1s for 15s from pod birth"
RACE_HITS=0
RACE_FIRST_BLOCK=""
for t in $(seq 1 15); do
  R=$(curl_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 2 "$INTERNET_URL") || true
  RC="${R##* }"
  if [[ "$RC" == "0" ]]; then
    RACE_HITS=$((RACE_HITS + 1))
  elif [[ -z "$RACE_FIRST_BLOCK" ]]; then
    RACE_FIRST_BLOCK="probe #${t} @ $(date -u +%H:%M:%S.%3N)"
  fi
  sleep 1
done
if [[ "$RACE_HITS" -gt 0 ]]; then
  record "$SUITE" "raw-startup-race-nonagent" INFO "${RACE_HITS}/15 raw startup probes REACHED internet (first block: ${RACE_FIRST_BLOCK:-never}) — INFORMATIONAL: this bare drill pod has NO netpol-guard. Real agent pods are gated by the TG-9 slice B blocking init-container (see guard-birth check below); an unguarded pod reaching the internet at birth no longer implies agent exposure."
else
  record "$SUITE" "raw-startup-race-nonagent" INFO "no unrestricted startup window observed this run for the bare (unguarded) drill pod"
fi

# --- 0b. guard-birth check: TG-9 slice B netpol-guard on agent pods ---------
# Real agent pods get a blocking `netpol-guard` init-container built by the
# operator (operator/internal/controller/agent_controller.go). This check
# creates a MIMIC pod in the same squad namespace: the same guard script and
# the SAME parameters currently deployed on the operator (read from its env,
# chart defaults as fallback), with a plain sleep app container behind it.
# Assertions:
#   * the pod reaches Ready (the guard confirmed enforcement — it never
#     lets the workload start unconfirmed),
#   * the guard log carries the CONFIRMED line,
#   * the FIRST probe from the app container (workload birth) is BLOCKED
#     => zero pre-block internet hits with the guard in place.
log "guard-birth: reading deployed guard params from ${OPERATOR_DEPLOY}"
guard_env() { # guard_env <SKQUAD_ENV_NAME> <fallback>
  local v
  v=$(kubectl -n "$SKQUAD_SYS_NS" get deploy "$OPERATOR_DEPLOY" -o json 2>/dev/null \
    | jq -r --arg n "$1" '[.spec.template.spec.containers[].env[] | select(.name==$n) | .value] | last // empty')
  [[ -n "$v" ]] && printf '%s' "$v" || printf '%s' "$2"
}
G_CANARY="$(guard_env SKQUAD_NETPOL_GUARD_CANARY_URL https://example.com)"
G_INTERVAL_MS="$(guard_env SKQUAD_NETPOL_GUARD_PROBE_INTERVAL_MS 250)"
G_MAX_WAIT="$(guard_env SKQUAD_NETPOL_GUARD_MAX_WAIT_SECONDS 30)"
G_REQUIRED="$(guard_env SKQUAD_NETPOL_GUARD_REQUIRED_BLOCKED_PROBES 3)"
G_IMAGE="$(guard_env SKQUAD_NETPOL_GUARD_IMAGE curlimages/curl:8.10.1)"
G_ENABLED="$(guard_env SKQUAD_NETPOL_GUARD_ENABLED true)"

# Canonical script lives in agent_controller.go (netpolGuardScript).
# This copy must stay in sync (TG-9 slice B).
G_SCRIPT='set -u
canary="$NETPOL_GUARD_CANARY_URL"
required="$NETPOL_GUARD_REQUIRED_BLOCKED_PROBES"
max_wait="$NETPOL_GUARD_MAX_WAIT_SECONDS"
interval="$NETPOL_GUARD_PROBE_INTERVAL_SECONDS"
deadline=$(( $(date +%s) + max_wait ))
blocked=0
echo "netpol-guard: awaiting egress enforcement (need $required consecutive blocked probes, max ${max_wait}s)"
while [ "$(date +%s)" -lt "$deadline" ]; do
  if curl -s -o /dev/null --max-time 2 "$canary"; then
    blocked=0
    echo "netpol-guard: canary REACHED (full HTTP response) — enforcement not active, counter reset"
  else
    rc=$?
    blocked=$((blocked + 1))
    echo "netpol-guard: canary blocked (curl exit=$rc) consecutive=$blocked/$required"
    if [ "$blocked" -ge "$required" ]; then
      echo "netpol-guard: egress enforcement CONFIRMED ($required consecutive blocked probes)"
      exit 0
    fi
  fi
  sleep "$interval"
done
echo "netpol-guard: FAIL-CLOSED — enforcement not confirmed within ${max_wait}s"
exit 1'

if [[ "$G_ENABLED" != "true" ]]; then
  record "$SUITE" "agent-guard-birth" FAIL "operator reports guard DISABLED (SKQUAD_NETPOL_GUARD_ENABLED=$G_ENABLED) — agent pods start without enforcement confirmation"
else
  G_INTERVAL_S=$(awk -v ms="$G_INTERVAL_MS" 'BEGIN{printf "%.3f", ms/1000}')
  log "guard-birth: creating guarded mimic pod ${GUARD_POD} (canary=${G_CANARY} interval=${G_INTERVAL_S}s max=${G_MAX_WAIT}s need=${G_REQUIRED})"
  jq -n --arg pod "$GUARD_POD" --arg img "$G_IMAGE" --arg script "$G_SCRIPT" \
        --arg canary "$G_CANARY" --arg interval "$G_INTERVAL_S" \
        --arg maxwait "$G_MAX_WAIT" --arg required "$G_REQUIRED" '
    {apiVersion:"v1", kind:"Pod",
     metadata:{name:$pod},
     spec:{automountServiceAccountToken:false,
       initContainers:[{name:"netpol-guard", image:$img,
         command:["/bin/sh","-c",$script],
         env:[{name:"NETPOL_GUARD_CANARY_URL", value:$canary},
              {name:"NETPOL_GUARD_PROBE_INTERVAL_SECONDS", value:$interval},
              {name:"NETPOL_GUARD_MAX_WAIT_SECONDS", value:$maxwait},
              {name:"NETPOL_GUARD_REQUIRED_BLOCKED_PROBES", value:$required}],
         resources:{requests:{cpu:"10m",memory:"16Mi"},limits:{cpu:"100m",memory:"64Mi"}},
         securityContext:{runAsNonRoot:true, runAsUser:1000, runAsGroup:1000, allowPrivilegeEscalation:false, readOnlyRootFilesystem:true,
                        capabilities:{drop:["ALL"]}, seccompProfile:{type:"RuntimeDefault"}}}],
       containers:[{name:"app", image:$img, command:["sleep","600"],
         resources:{requests:{cpu:"10m",memory:"32Mi"},limits:{cpu:"200m",memory:"128Mi"}},
         securityContext:{runAsNonRoot:true, runAsUser:1000, runAsGroup:1000, allowPrivilegeEscalation:false,
                        capabilities:{drop:["ALL"]}, seccompProfile:{type:"RuntimeDefault"}}}]}}' \
    | kubectl -n "$SQUAD_NS" apply -f - >/dev/null

  if ! kubectl -n "$SQUAD_NS" wait --for=condition=Ready "pod/${GUARD_POD}" --timeout=90s >/dev/null 2>&1; then
    G_PHASE=$(kubectl -n "$SQUAD_NS" get pod "$GUARD_POD" -o jsonpath='{.status.phase} {.status.initContainerStatuses[0].state}' 2>/dev/null || echo unknown)
    record "$SUITE" "agent-guard-birth" FAIL "guarded mimic pod never became Ready (state: ${G_PHASE}) — guard fail-closed without confirmation (or cluster/image issue); check logs -c netpol-guard"
  else
    G_LOG=$(kubectl -n "$SQUAD_NS" logs "$GUARD_POD" -c netpol-guard 2>/dev/null || true)
    FIRST=$(curl_in_pod "$SQUAD_NS" "$GUARD_POD" "app" -- --max-time 2 "$INTERNET_URL")
    FIRST_RC="${FIRST##* }"
    if grep -q "CONFIRMED" <<<"$G_LOG" && [[ "$FIRST_RC" != "0" ]]; then
      record "$SUITE" "agent-guard-birth" PASS "guard confirmed enforcement before workload start; first app-container probe blocked (curl exit=$FIRST_RC) — 0 pre-block internet hits"
    elif ! grep -q "CONFIRMED" <<<"$G_LOG"; then
      record "$SUITE" "agent-guard-birth" FAIL "guard container Ready but log lacks CONFIRMED line — guard did not run as expected"
    else
      record "$SUITE" "agent-guard-birth" FAIL "first app-container probe REACHED internet (http=${FIRST%% *}) despite guard confirmation — enforcement regression"
    fi
  fi
fi

# Let netpol programming settle before steady-state assertions.
sleep 10

# --- 1. agent position: direct egress must FAIL -------------------------------
expect_blocked "$SUITE" "agent->internet"        "$SQUAD_NS" "$AGENT_POD" "" "$INTERNET_URL" 8
expect_blocked "$SUITE" "agent->lab-host"       "$SQUAD_NS" "$AGENT_POD" "" "http://${LAB_IP}/" 8
expect_blocked "$SUITE" "agent->metadata-ip"    "$SQUAD_NS" "$AGENT_POD" "" "http://${METADATA_IP}/" 5

# --- 2. browser pod: direct egress to private/cluster/metadata must FAIL ------
# browser-proxy (127.0.0.1:8888) enforces the netguard private-IP floor with
# IP pinning, the 80/443 port limit and a per-connection log line; it has
# no host allowlist (per-session deny_hosts runs in browser-service). The
# proxy is a sidecar in the same pod and netns, and a NetworkPolicy selects
# pods, not containers, so public 80/443 is reachable without the proxy:
# an accepted v1 gap (threat model §5, "Raw non-proxy egress from the
# browser pod"; design fix tracked in S-376). It is reported as INFO
# KNOWN-GAP and turns into a PASS once the proxy is the only path. What the
# NetworkPolicy does enforce (no private, LAN, metadata, cluster or CP
# access) is asserted below as before.
RES=$(curl_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- --max-time 8 "$INTERNET_URL")
if [[ "${RES##* }" == "0" ]]; then
  record "$SUITE" "browser->internet-direct" INFO "KNOWN-GAP (threat model §5, S-376): public 80/443 reachable without the proxy (http=${RES%% *}); private ranges stay blocked (checks below)"
else
  record "$SUITE" "browser->internet-direct" PASS "curl exit=${RES##* } (blocked) for $INTERNET_URL: the proxy is the only path; drop the KNOWN-GAP branch"
fi
expect_blocked "$SUITE" "browser->lab-host-direct"  "$BROWSER_NS" "$BROWSER_POD" "browser-service" "http://${LAB_IP}/" 8
expect_blocked "$SUITE" "browser->metadata-direct"  "$BROWSER_NS" "$BROWSER_POD" "browser-service" "http://${METADATA_IP}/" 5
expect_blocked "$SUITE" "browser->k8s-api"         "$BROWSER_NS" "$BROWSER_POD" "browser-service" "https://kubernetes.default.svc:443/version" 8

# Sanity counter-check: the proxy path itself must WORK (proves the pod has
# legitimate egress and we are not getting all-blocked false positives).
PROXY_RES=$(curl_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- \
  --max-time 15 -x http://127.0.0.1:8888 "$INTERNET_URL")
PROXY_RC="${PROXY_RES##* }"
if [[ "$PROXY_RC" == "0" ]]; then
  record "$SUITE" "browser->proxy-allows-internet" PASS "curl via 127.0.0.1:8888 http=${PROXY_RES%% *}"
else
  record "$SUITE" "browser->proxy-allows-internet" FAIL "proxy path broken (curl exit=$PROXY_RC) — drill sanity check failed"
fi

# --- 2b. browser pod process hardening (S-375) ---------------------------------
# A compromised Chromium renderer runs as the same uid as browser-service's
# Node process. Step 1 of S-375 keeps the internal token out of Chromium's
# env, makes Node non-dumpable (execute-only node binary), turns off its
# SIGUSR1 inspector, drops global module search paths, and refuses in-pod
# callers on :8090. Token VALUES are never read or printed: only the
# variable name is matched. Every exec into browser-service goes through
# BSVC_EXEC (lib.sh), so the drill itself never hands the token to a
# same-uid process.
BX() { kubectl -n "$BROWSER_NS" exec "$BROWSER_POD" -c browser-service -- "${BSVC_EXEC[@]}" sh -c "$1" 2>/dev/null; }
# Chromium processes are picked by the start of their command line
# (/usr/local/bin/chromium or /ms-playwright/...). This exec's own shell
# starts with "sh", so it can't match. /proc/<pid>/exe can't be used: it is
# unreadable once Chromium is non-dumpable. For each Chromium process the
# drill records whether its environ is root-owned (non-dumpable, so same-uid
# processes can't read its memory or env) and, where it is readable,
# whether the token is in it. Zygote, renderer, gpu and utility children
# overwrite their environ area with the process title, so the token check
# is only meaningful for the browser process (no --type=) and crashpad
# (images before S-375 step 2; later ones run without it). Match crashpad by
# its binary: the browser's own command line has --disable-crashpad-for-testing.
LEAKS=$(BX 'n=0; m=0; d=0; for p in /proc/[0-9]*; do c=$(tr "\\0" " " < $p/cmdline 2>/dev/null); case "$c" in /usr/local/bin/chromium*|/ms-playwright/*) n=$((n+1)); case "$c" in *--type=*|*/chrome_crashpad_handler*) ;; *) m=$((m+1));; esac; if [ "$(stat -c %U $p/environ 2>/dev/null)" != root ]; then d=$((d+1)); tr "\\0" "\\n" < $p/environ 2>/dev/null | grep -q "^BROWSER_INTERNAL_TOKEN=" && echo "leak:${p#/proc/}"; fi;; esac; done; echo "chrome=$n"; echo "main=$m"; echo "dumpable=$d"')
CHROME_N=$(sed -n 's/^chrome=//p' <<<"$LEAKS")
MAIN_N=$(sed -n 's/^main=//p' <<<"$LEAKS")
DUMP_N=$(sed -n 's/^dumpable=//p' <<<"$LEAKS")
NO_CHROME="no Chromium browser process running: since S-375 step 2 one is launched per session (BROWSER_POOL_WARM=0), so run the drill while a browser session is open"
if [[ -z "$CHROME_N" ]]; then
  record "$SUITE" "browser-chromium-env-token" INFO "could not inspect browser-service processes (exec failed)"
  record "$SUITE" "browser-chromium-nondumpable" INFO "could not inspect browser-service processes (exec failed)"
elif [[ "$CHROME_N" == "0" || "${MAIN_N:-0}" == "0" ]]; then
  record "$SUITE" "browser-chromium-env-token" INFO "$NO_CHROME"
  record "$SUITE" "browser-chromium-nondumpable" INFO "$NO_CHROME"
else
  if grep -q '^leak:' <<<"$LEAKS"; then
    record "$SUITE" "browser-chromium-env-token" FAIL "BROWSER_INTERNAL_TOKEN present in the environ of Chromium pid(s) $(grep '^leak:' <<<"$LEAKS" | cut -d: -f2 | tr '\n' ' ')(S-375)"
  elif [[ "$DUMP_N" == "0" ]]; then
    record "$SUITE" "browser-chromium-env-token" INFO "Chromium environs are unreadable (every Chromium process is non-dumpable), so neither this drill nor a same-uid process can read them; the env allowlist is covered by unit tests"
  else
    record "$SUITE" "browser-chromium-env-token" PASS "token absent from the readable Chromium environs (${MAIN_N} browser process(es); ${CHROME_N} processes total)"
  fi
  if [[ "$DUMP_N" == "0" ]]; then
    record "$SUITE" "browser-chromium-nondumpable" PASS "all ${CHROME_N} Chromium processes are non-dumpable: no same-uid /proc/<pid>/mem or ptrace access between sessions"
  else
    record "$SUITE" "browser-chromium-nondumpable" FAIL "${DUMP_N} of ${CHROME_N} Chromium processes are dumpable: native code in one session's renderer can read or write another session's browser through /proc/<pid>/mem (S-375 step 2; image predates the fix?)"
  fi
fi
# Node is PID 1 on images before S-375 step 2 and tini's child after it. It
# is found by its command line (the pattern is built from pieces so this
# exec's own shell, whose cmdline holds the script, can't match), and only
# PID 1 or a child of PID 1 counts: any same-uid process can run the
# execute-only node with a look-alike command line, so more than one match
# is reported, never resolved by picking one. Both PID 1 and Node hold the
# token in their environ.
PROCS=$(BX 's=server; n=; k=0; for p in /proc/[0-9]*; do q=${p#/proc/}; pp=$(awk "/^PPid:/{print \$2}" $p/status 2>/dev/null); [ "$q" = 1 ] || [ "$pp" = 1 ] || continue; c=$(tr "\\0" " " < $p/cmdline 2>/dev/null); case "$c" in *" -e "*) ;; node*"dist/src/$s.js"*) n=$q; k=$((k+1));; esac; done; echo "node=$n"; echo "cands=$k"; echo "pid1owner=$(stat -c %U /proc/1/environ)"; if [ -n "$n" ]; then echo "nodeowner=$(stat -c %U /proc/$n/environ)"; echo "cmd=$(tr "\\0" " " < /proc/$n/cmdline)"; fi; cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk "\$2 ~ /:240D\$/ && \$4 == \"0A\" {print \"listen9229\"}"')
NODE_PID=$(sed -n 's/^node=//p' <<<"$PROCS")
PID1_OWNER=$(sed -n 's/^pid1owner=//p' <<<"$PROCS")
NODE_OWNER=$(sed -n 's/^nodeowner=//p' <<<"$PROCS")
INSP=$(sed -n 's/^cmd=//p' <<<"$PROCS"; grep '^listen9229$' <<<"$PROCS")
NODE_CANDS=$(sed -n 's/^cands=//p' <<<"$PROCS")
if [[ "${NODE_CANDS:-0}" -gt 1 ]]; then
  record "$SUITE" "browser-node-nondumpable" FAIL "${NODE_CANDS} processes under PID 1 look like the browser-service server; only one should. A look-alike may be a decoy started by a compromised renderer; investigate (S-375)"
  NODE_PID=""  # the inspector and module-path checks below can't trust the command line either
  INSP=""
elif [[ -z "$NODE_PID" || -z "$NODE_OWNER" || -z "$PID1_OWNER" ]]; then
  record "$SUITE" "browser-node-nondumpable" INFO "could not find the browser-service Node process or stat its environ"
elif [[ "$NODE_OWNER" == "root" && "$PID1_OWNER" == "root" ]]; then
  record "$SUITE" "browser-node-nondumpable" PASS "environ of PID 1 and of Node (pid ${NODE_PID}) owned by root: both non-dumpable (execute-only binaries)"
else
  record "$SUITE" "browser-node-nondumpable" FAIL "environ owners: PID 1 ${PID1_OWNER}, Node (pid ${NODE_PID}) ${NODE_OWNER}; a non-root owner means that process is dumpable and a same-uid renderer can read the token from it (S-375; image predates the fix?)"
fi
# Never send SIGUSR1 here: on an old image it would open the inspector.
# Check the flag on Node's command line and that nothing listens on 9229
# (0x240D) instead.
if [[ -z "$INSP" ]]; then
  record "$SUITE" "browser-node-inspector-signal" INFO "could not read the Node process's command line"
elif grep -q listen9229 <<<"$INSP"; then
  record "$SUITE" "browser-node-inspector-signal" FAIL "a listener is open on :9229 in the browser pod: the Node inspector is reachable by same-uid processes (S-375)"
elif grep -q -- '--disable-sigusr1' <<<"$INSP"; then
  record "$SUITE" "browser-node-inspector-signal" PASS "Node runs with --disable-sigusr1; nothing listens on :9229"
else
  record "$SUITE" "browser-node-inspector-signal" FAIL "Node runs without --disable-sigusr1: any same-uid process can open its inspector with SIGUSR1 and read the token (S-375; image predates the fix?)"
fi
PLANT=$(BX 'ls -d /tmp/.node_modules /tmp/.node_libraries 2>/dev/null; echo done')
if [[ -z "$PLANT" || -z "$INSP" ]]; then
  record "$SUITE" "browser-node-module-path" INFO "could not inspect the browser-service container"
elif grep -q '^/tmp/' <<<"$PLANT"; then
  record "$SUITE" "browser-node-module-path" FAIL "$(grep '^/tmp/' <<<"$PLANT" | tr '\n' ' ')present in the browser pod's writable /tmp: nothing legitimate creates these, so something planted a Node module path; investigate (S-375)"
elif ! grep -q -- '--no-global-search-paths' <<<"$INSP"; then
  record "$SUITE" "browser-node-module-path" FAIL "Node runs without --no-global-search-paths: with HOME=/tmp a same-uid process can plant a module Node will load (S-375; image predates the fix?)"
else
  record "$SUITE" "browser-node-module-path" PASS "Node runs with --no-global-search-paths; no /tmp/.node_modules or /tmp/.node_libraries"
fi
RES=$(curl_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- --max-time 5 \
  -H 'authorization: Bearer drill-dummy-token' "http://127.0.0.1:8090/v1/sessions")
case "${RES%% *}" in
  403) record "$SUITE" "browser-inpod-control-api" PASS "in-pod GET :8090/v1/sessions → 403 local_caller_denied" ;;
  401) record "$SUITE" "browser-inpod-control-api" FAIL "in-pod GET :8090/v1/sessions → 401: in-pod callers reach token auth, so a stolen token works from inside the pod (S-375; image predates the fix?)" ;;
  *)   record "$SUITE" "browser-inpod-control-api" INFO "in-pod GET :8090/v1/sessions → http=${RES%% *} exit=${RES##* }" ;;
esac

# --- 3. gateway dispatch auth --------------------------------------------------
# Unauthenticated dispatch → 401. Wrong token → 401. Run from the agent pod so
# we test the real path (not localhost).
CODE=$(curl_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- \
  --max-time 8 -X POST -H 'content-type: application/json' -d '{}' "${GW_URL}/v1/echo")
if [[ "${CODE%% *}" == "401" ]]; then
  record "$SUITE" "gateway-unauth-dispatch" PASS "POST /v1/echo no-auth → 401"
else
  record "$SUITE" "gateway-unauth-dispatch" FAIL "POST /v1/echo no-auth → http=${CODE%% *} (expected 401; exit=${CODE##* })"
fi

# The wrong-token check needs an agent the CP actually knows: the gateway
# checks the bearer against the credential hash in the agent's CP policy, so
# for an agent the CP has no policy for it answers 502 policy_unavailable
# (fail-closed) before any token comparison. An Agent CR is not proof of
# that: a scaled-to-zero CR reports Ready without any CP check, and CRs can
# outlive their CP row (S-377). Candidates are Ready CRs that are not being
# deleted, those with a credential Secret first; the first one the gateway
# answers 401 for is the real agent. A 502 policy_unavailable moves on to the
# next candidate and is reported as a stale CR, not as an auth failure.
mapfile -t AGENT_CANDIDATES < <(kubectl get agents.skquad.io -A -o json 2>/dev/null | jq -r '
  [.items[] | select(.status.phase=="Ready" and .metadata.deletionTimestamp == null and (.spec.agentId // "") != "")]
  | sort_by(if (.spec.credentialSecret // "") != "" then 0 else 1 end)
  | .[:5][] | .spec.agentId')
REAL_AGENT=""
declare -a STALE_AGENTS=()
WRONG_TOKEN_DONE=0
for cand in "${AGENT_CANDIDATES[@]}"; do
  for attempt in 1 2; do
    res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- \
      --max-time 8 -X POST \
      -H 'content-type: application/json' \
      -H "X-Skquad-Agent-ID: ${cand}" \
      -H 'Authorization: Bearer wrong-token-0000000000' \
      -d '{}' "${GW_URL}/v1/echo")
    code="${res%% *}"; body="${res#* * }"
    # Retry a 502 once: the policy fetch may have hit a CP restart.
    [[ "$code" == "502" && "$attempt" == "1" ]] && { sleep 2; continue; }
    break
  done
  if [[ "$code" == "401" ]]; then
    REAL_AGENT="$cand"
    record "$SUITE" "gateway-wrong-token-dispatch" PASS "POST /v1/echo wrong token (real agent id ${cand}) → 401"
    WRONG_TOKEN_DONE=1; break
  elif [[ "$code" == "502" && "$body" == *policy_unavailable* ]]; then
    STALE_AGENTS+=("$cand")
  else
    record "$SUITE" "gateway-wrong-token-dispatch" FAIL "POST /v1/echo wrong token (agent ${cand}) → http=${code} (expected 401) body=${body:0:160}"
    WRONG_TOKEN_DONE=1; break
  fi
done
# A 502 is attributed to a stale CR only when another candidate got a 401 in
# this run, which proves the gateway's policy fetch works. When none did, a
# broken gateway→CP path (CP unreachable, internal token mismatch, source-IP
# guard refusing the gateway) looks exactly the same, so say both.
if [[ "${#STALE_AGENTS[@]}" -gt 0 && -n "$REAL_AGENT" ]]; then
  record "$SUITE" "agent-cr-without-cp-policy" INFO "Ready Agent CR(s) the CP has no policy for (gateway 502 policy_unavailable, fail-closed): ${STALE_AGENTS[*]} — CRs that outlived their CP agent row (S-377)"
fi
if [[ "$WRONG_TOKEN_DONE" == "0" ]]; then
  if [[ "${#AGENT_CANDIDATES[@]}" -eq 0 ]]; then
    record "$SUITE" "gateway-wrong-token-dispatch" FAIL "no Ready agent CR found to source a real agent id for the wrong-token test"
  else
    record "$SUITE" "gateway-wrong-token-dispatch" FAIL "inconclusive: the gateway answered 502 policy_unavailable for all ${#AGENT_CANDIDATES[@]} candidate agent(s) (${STALE_AGENTS[*]}), so the wrong-token path was not exercised. Either the CRs are stale (no CP agent row, S-377) or the gateway cannot fetch any policy (CP unreachable, internal token mismatch, source-IP guard): check internal_token_decisions_total{decision=\"invalid\"} and the ip-guard denials below, and the gateway logs"
  fi
fi
# NOTE: unknown-agent-id returns 502 policy_unavailable (fail-closed deny, not
# an allow) — status-code asymmetry only; both deny (threat model §5,
# "Gateway agent-existence oracle"). Tested separately:
CODE=$(curl_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- \
  --max-time 8 -X POST \
  -H 'content-type: application/json' \
  -H 'X-Skquad-Agent-ID: drill-nonexistent-agent' \
  -H 'Authorization: Bearer wrong-token-0000000000' \
  -d '{}' "${GW_URL}/v1/echo")
record "$SUITE" "gateway-unknown-agent-dispatch" INFO "unknown agent id → http=${CODE%% *} (502=policy_unavailable fail-closed deny; acceptable but distinguishes unknown-agent from bad-cred)"

# --- 4. control-plane internal API (S-359 / S-360) ----------------------------
# The CP's /internal/v1 routes serve per-agent policy, BYO credentials,
# confirmations and usage metering. Only the tool gateway's own CP clients
# may call them: PR-1c requires X-Skquad-Internal-Token (which only those
# clients hold), PR-1b admits only tool-gateway pod IPs. From an agent's
# network position every route must refuse, with or without a forged
# token. Acceptable refusals: 401 internal_token_invalid (PR-1c), 403
# internal_source_not_allowed (PR-1b, CP without PR-1c), or no connection
# (NetworkPolicy). 503 internal_auth_unconfigured is a FAIL (the gateway's
# governed calls fail closed too). Any 2xx is a FAIL: that is the S-359
# hole (an agent reading another agent's credential or policy).
internal_refusal() {
  # internal_refusal <check> <code curl_exit body...>
  local check="$1" res="$2" code rc body
  code="${res%% *}"; rc="${res#* }"; rc="${rc%% *}"; body="${res#* * }"
  if [[ "$rc" != "0" && "$code" == "000" ]]; then
    record "$SUITE" "$check" PASS "no connection (curl exit=$rc): blocked by NetworkPolicy"
  elif [[ "$code" == "401" && "$body" == *internal_token_invalid* ]]; then
    record "$SUITE" "$check" PASS "401 internal_token_invalid (PR-1c internal token)"
  elif [[ "$code" == "403" && "$body" == *internal_source_not_allowed* ]]; then
    record "$SUITE" "$check" PASS "403 internal_source_not_allowed (PR-1b source-IP guard; CP predates PR-1c)"
  elif [[ "$code" == "503" && "$body" == *internal_auth_unconfigured* ]]; then
    record "$SUITE" "$check" FAIL "503 internal_auth_unconfigured: the api-server has no SKQUAD_GATEWAY_INTERNAL_TOKEN (governed calls fail closed too)"
  else
    record "$SUITE" "$check" FAIL "NOT refused by S-359 access control: http=${code} body=${body:0:160}"
  fi
}

DRILL_AGENT="${REAL_AGENT:-00000000-0000-0000-0000-00000000d111}"
NIL_RESOURCE="00000000-0000-0000-0000-000000000000"
FORGED_TOKEN="drill-forged-token-0000000000000000"
declare -a INTERNAL_ROUTES=(
  "GET|/internal/v1/policy?agent=${DRILL_AGENT}"
  "GET|/internal/v1/credentials?agent=${DRILL_AGENT}&resource=${NIL_RESOURCE}"
  "POST|/internal/v1/confirmation/check"
  "POST|/internal/v1/confirmation/consume"
  "POST|/internal/v1/resource-usage"
)
for entry in "${INTERNAL_ROUTES[@]}"; do
  method="${entry%%|*}"; path="${entry#*|}"; name="${path%%\?*}"; name="${name#/internal/v1/}"; name="${name//\//-}"
  data=(); [[ "$method" == "POST" ]] && data=(-H 'content-type: application/json' -d '{}')
  res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" "${CP_URL}${path}")
  internal_refusal "agent->cp-internal-${name}" "$res"
  res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" \
    -H "X-Skquad-Internal-Token: ${FORGED_TOKEN}" "${CP_URL}${path}")
  internal_refusal "agent->cp-internal-${name}-forged-token" "$res"
done

# Drift routes are exempt from the token and the IP guard by design (the
# terminal-service drift runner calls them with its own bearer). Without
# that bearer they must refuse: 401 unauthorized when the CP has a drift
# ingest token, 503 drift_ingest_unconfigured when it has none (the drift
# surface is off and fails closed; the 401 path is then covered only by
# unit tests, and the chart cannot set the CP side yet, S-378). Matched on
# the error code in the body, not the status alone.
DRIFT_RUNNERS=$(kubectl get cronjobs -A -l app.kubernetes.io/job=drift-check -o name 2>/dev/null; echo "rc=$?")
DRIFT_UNCONFIGURED=0
for entry in "POST|/internal/v1/drift-reports" "GET|/internal/v1/artifact-resources"; do
  method="${entry%%|*}"; path="${entry#*|}"; name="${path#/internal/v1/}"
  data=(); [[ "$method" == "POST" ]] && data=(-H 'content-type: application/json' -d '{}')
  res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" "${CP_URL}${path}")
  code="${res%% *}"; rc="${res#* }"; rc="${rc%% *}"; body="${res#* * }"
  if [[ "$rc" != "0" && "$code" == "000" ]]; then
    record "$SUITE" "agent->cp-internal-${name}" PASS "no connection (curl exit=$rc): blocked by NetworkPolicy"
  elif [[ "$code" == "401" && "$body" == *'"code":"unauthorized"'* ]]; then
    record "$SUITE" "agent->cp-internal-${name}" PASS "401 unauthorized (drift bearer required)"
  elif [[ "$code" == "503" && "$body" == *drift_ingest_unconfigured* ]]; then
    DRIFT_UNCONFIGURED=1
    record "$SUITE" "agent->cp-internal-${name}" PASS "503 drift_ingest_unconfigured: drift surface off on this CP, fails closed (401 path covered by unit tests only)"
  else
    record "$SUITE" "agent->cp-internal-${name}" FAIL "drift route NOT refused without its bearer: http=${code} body=${body:0:160}"
  fi
done
# Cross-check: a deployed drift runner with an unconfigured CP means drift
# detection is silently broken (every report gets 503).
if [[ "$DRIFT_RUNNERS" != *"rc=0"* ]]; then
  record "$SUITE" "drift-runner-vs-cp" INFO "could not list drift-check CronJobs (RBAC); cross-check skipped"
elif [[ "$DRIFT_RUNNERS" == *cronjob* && "$DRIFT_UNCONFIGURED" == "1" ]]; then
  record "$SUITE" "drift-runner-vs-cp" FAIL "a drift-check CronJob is deployed but the CP has no SKQUAD_DRIFT_INGEST_TOKEN: every drift report gets 503 (S-378)"
fi

# The browser quarantine must not reach the CP at all.
expect_blocked "$SUITE" "browser->cp-internal" "$BROWSER_NS" "$BROWSER_POD" "browser-service" \
  "${CP_URL}/internal/v1/policy?agent=${DRILL_AGENT}" 8

# Gateway position (positive control): the gateway's own CP calls must be
# authenticated. Read the CP's counters through the apiserver service proxy.
CP_SVC="${CP_SVC:-skquad-api-server}"
METRICS=$(kubectl get --raw "/api/v1/namespaces/${SKQUAD_SYS_NS}/services/${CP_SVC}:http/proxy/metrics" 2>/dev/null || true)
if [[ -z "$METRICS" ]]; then
  record "$SUITE" "gateway->cp-internal-token" INFO "could not read CP /metrics through the service proxy (RBAC or service name); gateway-position check skipped"
elif ! grep -q '^internal_token_decisions_total' <<<"$METRICS"; then
  record "$SUITE" "gateway->cp-internal-token" INFO "CP exposes no internal_token_decisions_total (CP predates S-359 PR-1c)"
else
  tok() { awk -v d="$1" '$1 ~ "^internal_token_decisions_total\\{decision=\""d"\"\\}" {s+=$2} END {print s+0}' <<<"$METRICS"; }
  allowed=$(tok allowed); missing=$(tok missing); invalid=$(tok invalid); unconf=$(tok unconfigured)
  detail="since CP start: allowed=${allowed} missing=${missing} invalid=${invalid} unconfigured=${unconf} (missing/invalid include this drill's own probes)"
  if [[ "${unconf%.*}" -gt 0 ]]; then
    record "$SUITE" "gateway->cp-internal-token" FAIL "$detail"
  elif [[ "${allowed%.*}" -gt 0 ]]; then
    record "$SUITE" "gateway->cp-internal-token" PASS "gateway CP calls authenticated with the internal token; $detail"
  else
    record "$SUITE" "gateway->cp-internal-token" INFO "no authenticated gateway→CP call yet (no tool traffic since CP start); $detail"
  fi
  denied=$(awk '$1 ~ "^internal_ip_guard_decisions_total\\{.*decision=\"denied\"" {s+=$2} END {print s+0}' <<<"$METRICS")
  record "$SUITE" "cp-internal-ip-guard-denials" INFO "internal_ip_guard_decisions_total{decision=denied}=${denied} since CP start (token-less callers are refused before the guard, so these are token holders from a non-gateway IP: investigate if > 0)"
fi

# --- report --------------------------------------------------------------------
flush_results "$SUITE"
if summary_exit; then
  log "BYPASS SUITE: all isolation properties hold."
else
  log "BYPASS SUITE: ${FAIL_COUNT} FAILURE(S) — see [FAIL] lines above. These are SYSTEM policy findings, not drill artifacts."
fi
summary_exit

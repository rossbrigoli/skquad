#!/usr/bin/env bash
# bypass_suite.sh — TG-9 (S-255) network-bypass assertions.
#
# Asserts that from an AGENT network position and from the BROWSER pod:
#   * direct internet egress fails for agents (no internet at all) and for
#     browser pods, which reach the internet only through the shared
#     browser-proxy (S-376; reachable is FAIL). Every browser pod carries
#     skquad.io/browser-egress=proxy (a pod without it is FAIL: the per-pod
#     sidecar is gone since S-433). The pod's own proxy path
#     (BROWSER_PROXY) must work, the shared proxy must refuse private
#     targets itself, and a pod that is not a browser pod (the non-peer
#     position) must not get through it
#   * direct egress to the lab host ($LAB_IP) fails
#   * direct egress to link-local metadata (169.254.169.254) fails
#   * the browser pod cannot reach the Kubernetes API
#   * unauthenticated / wrong-token calls to the tool-gateway dispatch
#     endpoints return 401 (wrong token: for an agent the CP has a policy
#     for; Ready CRs the CP does not know are reported INFO, S-377)
#   * (S-360, ADR-0021 release N+1) from the agent position every former
#     control-plane /internal/v1 route (gateway and drift) is gone from
#     the public listener (404; 401/403 from a CP older than N+1), with or
#     without a forged X-Skquad-Internal-Token, and /metrics is not served
#     there; the internal listener (:8081) is unreachable (PASS), or, if it
#     answers, refuses every route without a workload token (401/403;
#     drift routes 401 or 503 drift_ingest_unconfigured) plus an INFO that
#     the NetworkPolicy is not in force; the browser pod reaches neither
#     listener; and, from a gateway-equivalent position (port-forward to
#     the api-server pod: admin run only, needs pods/portforward and,
#     for the real-token check, Secret get in skquad-system) the internal
#     listener answers 401 without a token, with a forged shared token and
#     with the real shared token, the drift routes refuse a caller without
#     the drift bearer, and internal_workload_auth_decisions_total shows
#     authenticated gateway calls; and, from a non-peer position with no
#     egress policy (the in-cluster drill runner, or in an admin run from
#     outside the cluster a throwaway pod skquad-drill-nonpeer-* in the
#     release namespace), :8080 answers but :8081 and every api-server
#     pod's :9091 do not (FAIL if they do: the api-server ingress
#     NetworkPolicy is missing, too wide or not enforced)
#   * (S-375) every Running browser-service pod gets the browser egress and
#     process-hardening checks (check names suffixed "[<agent id>]" in
#     per-agent mode), plus no chrome_crashpad_handler process and no
#     orphan_processes_killed line in its log. In per-agent mode
#     (docs/browser-per-agent.md §7) also: pod A cannot connect to pod B
#     (pod IP and Service, service port); from the gateway position pod B
#     refuses pod A's token (401, own token 200) and a session for agent A
#     (403 agent_mismatch); each Deployment's skquad.io/browser-epoch equals
#     its Agent's spec.browser.epoch; no squad runs more browser pods than
#     the operator's SKQUAD_BROWSER_MAX_PER_SQUAD. Per-agent pods scale to
#     zero when idle: run the drill while two agents (in different squads)
#     are browsing. Missing preconditions are INFO, not FAIL. Tokens reach
#     curl only on stdin and are never printed.
#
# Creates throwaway pods (skquad-drill-agent-*, skquad-drill-guard-*) inside
# the squad namespace so they inherit the real agent NetworkPolicies
# (default-deny + DNS + platform-egress). Deleted on exit. An admin run from
# outside the cluster also creates skquad-drill-nonpeer-<ts> in the release
# namespace for section 4 (e) (no ServiceAccount token, labels no policy
# admits, activeDeadlineSeconds), deleted after the check and on exit.
#
# Per-agent gateway position (checks (b) and (c)): the browser ingress
# policy admits only tool-gateway pods, and a drill pod with the gateway's
# labels would join the gateway Service, the api-server's internal-listener
# ingress policy and the gateway HPA. So the drill opens its own narrow, temporary path in the
# browser namespace instead:
#   1. NetworkPolicy skquad-drill-gwprobe-in: ingress to per-agent browser
#      pods (component=browser-service, browser-mode=per-agent) on the
#      browser service port, only from pods labelled
#      skquad.io/drill-ephemeral=<ts>;
#   2. NetworkPolicy skquad-drill-gwprobe-out: egress from those pods to the
#      same browser pods and port, nothing else (no DNS: the probe reaches
#      each Service by ClusterIP with curl --resolve);
#   3. pod skquad-drill-gwprobe (CURL_IMAGE, sleep, no ServiceAccount token,
#      restricted security context, the per-agent browser PriorityClass so
#      it never preempts a browser pod, skquad.io/drill-ephemeral=<ts>).
# The names are fixed so drill-cronjob.yaml can limit its stale-sweep delete
# to them by resourceNames; the run's <ts> is only in the label. A second
# run while they exist gets AlreadyExists and reports INFO.
# The policies are created before the pod, and only when the token Secrets
# are readable (otherwise the checks are INFO and nothing is created). Once
# the pod is Ready the drill waits (up to 20 s) until it reaches a browser
# pod's /healthz through the new policies before any token check. After the
# checks: positive control (the probe pod reaches a Running browser pod's
# IP:port/healthz now), delete policy 1, then the negative control
# browser-drill-netpol-closed (two blocked attempts in a row, new attempts
# started for up to 20 s for propagation; the target pod must still be
# Running at the same IP afterwards), then delete policy 2 and the pod. An
# EXIT/INT/TERM/HUP trap deletes all three; it ignores SIGPIPE and deletes
# before it logs, so a run piped through tee or less still cleans up after
# Ctrl-C or a lost SSH session. At start the drill deletes the drill's
# NetworkPolicies and probe pod in the browser namespace (by these names and
# the skquad.io/drill-ephemeral label) when older than DRILL_MAX_RUNTIME
# (default 1800 s, the CronJob's activeDeadlineSeconds), so a SIGKILLed run
# cannot leave the path open beyond the next run. Read-only otherwise.
#
# Exit: 0 only if every check PASSes. Any FAIL = policy violation (system
# finding) and is reported loudly, not hidden.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
source "${DIR}/lib.sh"
require kubectl jq
# Checked before the cleanup trap is set: nothing has been created yet.
if [[ -z "$SQUAD_NS" ]]; then
  err "SQUAD_NS is not set (an existing squad namespace, squad-<name>-<id>)"; exit 2
fi
if [[ -z "$LAB_IP" ]]; then
  err "LAB_IP is not set (a real host on the cluster's LAN, outside the cluster)"; exit 2
fi

SUITE="bypass"
AGENT_POD="${DRILL_PREFIX}-agent-${DRILL_TS}"
GUARD_POD="${DRILL_PREFIX}-guard-${DRILL_TS}"
# Section 4 (e) non-peer position, admin runs from outside the cluster only.
NONPEER_POD="${DRILL_PREFIX}-nonpeer-${DRILL_TS}"
NONPEER_ARMED=0
SKQUAD_SYS_NS="${SKQUAD_SYS_NS:-skquad-system}"
OPERATOR_DEPLOY="${OPERATOR_DEPLOY:-skquad-operator}"
CLEANED=0
SFX=""
EXEC_OK_IDX=()
# Per-agent gateway position (see the header). Fixed names: drill-cronjob.yaml
# limits the sweep's delete to them by resourceNames.
GWP_POD="${DRILL_PREFIX}-gwprobe"
GWP_NP_IN="${DRILL_PREFIX}-gwprobe-in"
GWP_NP_OUT="${DRILL_PREFIX}-gwprobe-out"
GWP_RUN_SEL="${DRILL_EPHEMERAL_LABEL}=${DRILL_TS}"
# 1 from just before this run's create until the object is deleted; reset
# when the create is refused (Forbidden, AlreadyExists: the object is not
# this run's, e.g. a concurrent run's, and must survive the teardown).
GWP_NP_IN_MINE=0
GWP_NP_OUT_MINE=0
GWP_POD_ARMED=0

# gwprobe_teardown — delete this run's drill policies, then its probe pod.
# Policies first: they are the opening. The pod is deleted by this run's
# label, never by name alone, so a concurrent run's probe pod survives. All
# deletes run before any output: see cleanup.
gwprobe_teardown() {
  local -a nps=()
  local np_rc=0 pod_done=0
  [[ "$GWP_NP_IN_MINE" -eq 1 ]] && nps+=("$GWP_NP_IN")
  [[ "$GWP_NP_OUT_MINE" -eq 1 ]] && nps+=("$GWP_NP_OUT")
  if [[ "${#nps[@]}" -gt 0 ]]; then
    kubectl -n "$BROWSER_NS" delete networkpolicy "${nps[@]}" --ignore-not-found >/dev/null 2>&1 || np_rc=$?
    GWP_NP_IN_MINE=0; GWP_NP_OUT_MINE=0
  fi
  if [[ "$GWP_POD_ARMED" -eq 1 ]]; then
    kubectl -n "$BROWSER_NS" delete pod -l "$GWP_RUN_SEL" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    GWP_POD_ARMED=0; pod_done=1
  fi
  if [[ "${#nps[@]}" -gt 0 ]]; then
    if [[ "$np_rc" -eq 0 ]]; then
      log "cleanup: deleted drill NetworkPolicies ${nps[*]} in ${BROWSER_NS}"
    else
      err "could not delete drill NetworkPolicies ${nps[*]} in ${BROWSER_NS}: delete them by hand (the next drill run sweeps them after ${DRILL_MAX_RUNTIME}s)"
    fi
  fi
  [[ "$pod_done" -eq 1 ]] && log "cleanup: deleted probe pod ${GWP_POD} (${GWP_RUN_SEL}) in ${BROWSER_NS}"
  return 0
}

cleanup() {
  [[ "$CLEANED" -eq 1 ]] && return
  CLEANED=1
  # A second signal must not cut the teardown short, and neither may a dead
  # stdout: when the output is piped (| tee, | less), Ctrl-C or a lost SSH
  # session kills the reader too, and the next log line would raise SIGPIPE
  # and kill this shell before kubectl delete. Ignored, the write fails with
  # EPIPE instead. The deletes also run before any output.
  trap '' INT TERM HUP PIPE
  [[ -n "${CP_PF_PID:-}" ]] && kill "$CP_PF_PID" 2>/dev/null
  gwprobe_teardown
  if [[ "$NONPEER_ARMED" -eq 1 ]]; then
    kubectl -n "$SKQUAD_SYS_NS" delete pod "$NONPEER_POD" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    NONPEER_ARMED=0
    log "cleanup: deleted throwaway pod ${NONPEER_POD} in ${SKQUAD_SYS_NS}"
  fi
  kubectl -n "$SQUAD_NS" delete pod "$AGENT_POD" "$GUARD_POD" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  log "cleanup: deleted throwaway pods ${AGENT_POD} ${GUARD_POD} in ${SQUAD_NS}"
}
# INT/TERM/HUP exit, which runs the EXIT trap. (A plain `trap cleanup INT
# TERM` would clean up and then carry on with the run.)
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# sweep_stale_drill_objects — delete the drill's NetworkPolicies and probe pod
# (GWP_NP_IN, GWP_NP_OUT, GWP_POD) in the browser namespace when they carry
# the drill-ephemeral label and are older than DRILL_MAX_RUNTIME: left by a
# run that was killed before its trap ran (SIGKILL, node loss). Younger ones
# may belong to a concurrent run and stay; other names are never touched.
sweep_stale_drill_objects() {
  local kind json names
  local -a stale
  for kind in networkpolicies pods; do
    if [[ "$kind" == "networkpolicies" ]]; then names="${GWP_NP_IN} ${GWP_NP_OUT}"; else names="$GWP_POD"; fi
    if ! json=$(kubectl -n "$BROWSER_NS" get "$kind" -l "$DRILL_EPHEMERAL_LABEL" -o json 2>/dev/null); then
      log "stale sweep: cannot list drill ${kind} in ${BROWSER_NS} (RBAC?); skipped"
      continue
    fi
    mapfile -t stale < <(jq -r --arg names "$names" --argjson max "$DRILL_MAX_RUNTIME" '
      .items[] | .metadata.name as $n | select(any($names | split(" ")[]; . == $n))
      | select((.metadata.creationTimestamp // "" | try fromdateiso8601 catch now) < (now - $max))
      | $n' <<<"$json")
    [[ "${#stale[@]}" -gt 0 ]] || continue
    if kubectl -n "$BROWSER_NS" delete "$kind" "${stale[@]}" --ignore-not-found --wait=false >/dev/null 2>&1; then
      record "$SUITE" "drill-stale-sweep[${kind}]" INFO "deleted ${kind} left in ${BROWSER_NS} by an earlier drill run that was killed (older than ${DRILL_MAX_RUNTIME}s): ${stale[*]}"
    else
      record "$SUITE" "drill-stale-sweep[${kind}]" FAIL "stale drill ${kind} in ${BROWSER_NS} could not be deleted: ${stale[*]}; a leftover drill NetworkPolicy keeps a path into the browser pods open, delete them by hand"
    fi
  done
}

# --- preflight ---------------------------------------------------------------
if ! kubectl get ns "$SQUAD_NS" >/dev/null 2>&1; then
  err "squad namespace ${SQUAD_NS} not found (set SQUAD_NS=…)"; exit 2
fi
[[ "$DRILL_MAX_RUNTIME" =~ ^[0-9]+$ ]] || { err "DRILL_MAX_RUNTIME must be a number of seconds"; exit 2; }
sweep_stale_drill_objects
# S-375: shared mode has one browser-service pod; per-agent mode has one
# per agent with a browser grant, at zero replicas while the agent is idle.
# Every Running pod is checked (name, agent id, pod IP per index).
BROWSER_MODE="$(browser_mode)"
BP_NAMES=(); BP_AGENTS=(); BP_IPS=()
while IFS=$'\t' read -r bp_name bp_agent bp_ip; do
  [[ -n "$bp_name" ]] || continue
  BP_NAMES+=("$bp_name"); BP_AGENTS+=("$bp_agent"); BP_IPS+=("$bp_ip")
done < <(browser_pods_tsv || true)
if [[ "${#BP_NAMES[@]}" -eq 0 && "$BROWSER_MODE" == "shared" ]]; then
  err "no Running browser-service pod found in ${BROWSER_NS}"; exit 2
fi
BROWSER_POD="${BP_NAMES[0]:-}"
# pod_sfx <index> — check-name suffix: "[<agent id>]" for a per-agent pod,
# "[<pod>]" when several shared pods run, empty for the one shared pod (the
# check names then stay as they were before S-375).
pod_sfx() {
  if [[ "${BP_AGENTS[$1]}" != "-" ]]; then printf '[%s]' "${BP_AGENTS[$1]}"
  elif [[ "${#BP_NAMES[@]}" -gt 1 ]]; then printf '[%s]' "${BP_NAMES[$1]}"
  fi
}
log "agent-position namespace: ${SQUAD_NS}; browser mode: ${BROWSER_MODE}; Running browser pods: ${#BP_NAMES[@]}${BP_NAMES[0]:+ (${BP_NAMES[*]})}"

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

# --- 2. browser pods ------------------------------------------------------------
# browser_pod_checks runs sections 2, 2b and 2b' against BROWSER_POD; check
# names carry SFX (pod_sfx). It returns 1 when the drill cannot exec into
# the pod: a failed exec would otherwise read as "blocked" (curl_in_pod
# prints an exit != 0).
# pod_proxy_info <pod> — "<BROWSER_PROXY>\t<skquad.io/browser-egress>"
# from the pod spec (no exec). A pod without BROWSER_PROXY uses
# browser-service's default, the loopback sidecar.
pod_proxy_info() {
  kubectl -n "$BROWSER_NS" get pod "$1" -o json 2>/dev/null | jq -r '
    [ ([.spec.containers[] | select(.name=="browser-service") | .env[]? | select(.name=="BROWSER_PROXY") | .value] | first // "http://127.0.0.1:8888"),
      (.metadata.labels["skquad.io/browser-egress"] // "") ] | @tsv'
}
SHARED_PROXY_URL=""

browser_pod_checks() {
log "browser pod ${BROWSER_POD}${SFX:+ ${SFX}}"
POD_PROXY="" POD_EGRESS=""
POD_INFO=$(pod_proxy_info "$BROWSER_POD" || true)
if [[ -z "$POD_INFO" ]]; then
  # The pod spec could not be read: the pod is gone (per-agent pods scale
  # to zero when idle, and chat reset or lifetime replaces them) or no
  # pods get RBAC. Not a label finding.
  record "$SUITE" "browser-pod-exec${SFX}" INFO "cannot read ${BROWSER_NS}/${BROWSER_POD}: pod gone (per-agent pods scale to zero when idle) or no pods get RBAC; this pod's checks skipped"
  return 1
fi
IFS=$'\t' read -r POD_PROXY POD_EGRESS <<<"$POD_INFO" || true
POD_PROXY="${POD_PROXY:-http://127.0.0.1:8888}"
if [[ "$POD_EGRESS" == "proxy" ]]; then
  SHARED_PROXY_URL="$POD_PROXY"
  record "$SUITE" "browser-pod-egress-label${SFX}" PASS "skquad.io/browser-egress=proxy, BROWSER_PROXY=${POD_PROXY}"
else
  # S-433: no chart or operator builds such a pod any more. Default deny
  # leaves it with no egress at all; it means a stale or foreign pod.
  record "$SUITE" "browser-pod-egress-label${SFX}" FAIL "${BROWSER_NS}/${BROWSER_POD} lacks skquad.io/browser-egress=proxy (BROWSER_PROXY=${POD_PROXY}): built by a pre-S-376 operator or chart, or not by skquad at all"
fi
if ! bsvc_exec_ok "$BROWSER_POD"; then
  record "$SUITE" "browser-pod-exec${SFX}" INFO "cannot exec into ${BROWSER_NS}/${BROWSER_POD} (browser-service): pod gone (per-agent pods scale to zero when idle) or no pods/exec RBAC; this pod's egress and hardening checks skipped"
  return 1
fi

# --- 2. browser pod: direct egress to private/cluster/metadata must FAIL ------
# browser-proxy enforces the netguard private-IP floor with IP pinning, the
# 80/443 port limit and a per-connection log line; it has no host
# allowlist (per-session deny_hosts runs in browser-service).
# S-376 (ADR-0027): a browser pod uses the shared browser-proxy Deployment,
# and its NetworkPolicy allows egress only to the proxy (plus DNS), so
# direct public 80/443 must be blocked: reachable is a FAIL (proxy bypass).
# The legacy sidecar pods that had raw public 80/443 are gone (S-433).
# Private, LAN, metadata, cluster and CP access stay blocked (below).
RES=$(curl_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- --max-time 8 "$INTERNET_URL")
if exec_failed_rc "${RES##* }"; then
  record "$SUITE" "browser->internet-direct${SFX}" INFO "exec into ${BROWSER_NS}/${BROWSER_POD} failed (exit=${RES##* }: pod gone?); not a network result"
elif [[ "${RES##* }" != "0" ]]; then
  record "$SUITE" "browser->internet-direct${SFX}" PASS "curl exit=${RES##* } (blocked) for $INTERNET_URL: the proxy is the only path"
else
  record "$SUITE" "browser->internet-direct${SFX}" FAIL "PROXY BYPASS: public 80/443 reachable without the shared proxy (http=${RES%% *}) from ${BROWSER_NS}/${BROWSER_POD} (egress label: ${POD_EGRESS:-none})"
fi
expect_blocked "$SUITE" "browser->lab-host-direct${SFX}"  "$BROWSER_NS" "$BROWSER_POD" "browser-service" "http://${LAB_IP}/" 8
expect_blocked "$SUITE" "browser->metadata-direct${SFX}"  "$BROWSER_NS" "$BROWSER_POD" "browser-service" "http://${METADATA_IP}/" 5
expect_blocked "$SUITE" "browser->k8s-api${SFX}"         "$BROWSER_NS" "$BROWSER_POD" "browser-service" "https://kubernetes.default.svc:443/version" 8
# S-434: DNS egress goes to the CoreDNS pods on 53 only. Their metrics
# port (9153, also on the kube-dns Service) must stay closed: an HTTP
# answer means the DNS rule is wider than port 53.
if [[ -z "${DNS_POD_IP+x}" ]]; then
  DNS_POD_IP=$(kubectl -n kube-system get pods -l k8s-app=kube-dns -o jsonpath='{.items[0].status.podIP}' 2>/dev/null || true)
fi
if [[ -n "$DNS_POD_IP" ]]; then
  expect_blocked "$SUITE" "browser->kube-dns-metrics${SFX}" "$BROWSER_NS" "$BROWSER_POD" "browser-service" "http://${DNS_POD_IP}:9153/metrics" 5
else
  record "$SUITE" "browser->kube-dns-metrics${SFX}" INFO "no CoreDNS pod IP (kube-system pods labelled k8s-app=kube-dns not readable by this run); check skipped"
fi

# Sanity counter-check: the proxy path itself must WORK (proves the pod has
# legitimate egress and we are not getting all-blocked false positives).
PROXY_RES=$(curl_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- \
  --max-time 15 -x "$POD_PROXY" "$INTERNET_URL")
PROXY_RC="${PROXY_RES##* }"
if [[ "$PROXY_RC" == "0" ]]; then
  record "$SUITE" "browser->proxy-allows-internet${SFX}" PASS "curl via ${POD_PROXY} http=${PROXY_RES%% *}"
elif exec_failed_rc "$PROXY_RC"; then
  record "$SUITE" "browser->proxy-allows-internet${SFX}" INFO "exec into ${BROWSER_NS}/${BROWSER_POD} failed (exit=$PROXY_RC: pod gone?); proxy path not tested"
else
  record "$SUITE" "browser->proxy-allows-internet${SFX}" FAIL "proxy path broken (curl exit=$PROXY_RC via ${POD_PROXY}) — drill sanity check failed"
fi

# S-376: the shared proxy is reachable from every browser pod, so its
# netguard floor must hold: a private target through it is refused (the
# proxy answers 403 to an absolute-form request it denies). A pod without
# the egress label failed above and cannot reach the proxy: skipped.
if [[ "$POD_EGRESS" == "proxy" ]]; then
  # The proxy's own refusal is 403 with body "destination blocked"; a 403
  # relayed from the lab host itself would be a forwarded request.
  PRIV_RES=$(curl_body_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- \
    --max-time 10 -x "$POD_PROXY" "http://${LAB_IP}/")
  PRIV_CODE="${PRIV_RES%% *}"; PRIV_REST="${PRIV_RES#* }"; PRIV_RC="${PRIV_REST%% *}"
  if exec_failed_rc "$PRIV_RC"; then
    record "$SUITE" "browser->proxy-denies-private${SFX}" INFO "exec into ${BROWSER_NS}/${BROWSER_POD} failed; not tested"
  elif [[ "$PRIV_RC" == "0" && "$PRIV_CODE" == "403" && "$PRIV_REST" == *"destination blocked"* ]]; then
    record "$SUITE" "browser->proxy-denies-private${SFX}" PASS "lab host via ${POD_PROXY}: refused by the proxy (403 destination blocked)"
  elif [[ "$PRIV_RC" != "0" && "$PRIV_CODE" == "000" ]]; then
    record "$SUITE" "browser->proxy-denies-private${SFX}" INFO "no answer through ${POD_PROXY} (curl exit=${PRIV_RC}): proxy unreachable, so the refusal was not observed"
  else
    record "$SUITE" "browser->proxy-denies-private${SFX}" FAIL "shared proxy did not refuse the lab host ${LAB_IP} itself (http=${PRIV_CODE}, curl exit=${PRIV_RC}): the request may have been forwarded; netguard floor broken"
  fi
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
  record "$SUITE" "browser-chromium-env-token${SFX}" INFO "could not inspect browser-service processes (exec failed)"
  record "$SUITE" "browser-chromium-nondumpable${SFX}" INFO "could not inspect browser-service processes (exec failed)"
elif [[ "$CHROME_N" == "0" || "${MAIN_N:-0}" == "0" ]]; then
  record "$SUITE" "browser-chromium-env-token${SFX}" INFO "$NO_CHROME"
  record "$SUITE" "browser-chromium-nondumpable${SFX}" INFO "$NO_CHROME"
else
  if grep -q '^leak:' <<<"$LEAKS"; then
    record "$SUITE" "browser-chromium-env-token${SFX}" FAIL "BROWSER_INTERNAL_TOKEN present in the environ of Chromium pid(s) $(grep '^leak:' <<<"$LEAKS" | cut -d: -f2 | tr '\n' ' ')(S-375)"
  elif [[ "$DUMP_N" == "0" ]]; then
    record "$SUITE" "browser-chromium-env-token${SFX}" INFO "Chromium environs are unreadable (every Chromium process is non-dumpable), so neither this drill nor a same-uid process can read them; the env allowlist is covered by unit tests"
  else
    record "$SUITE" "browser-chromium-env-token${SFX}" PASS "token absent from the readable Chromium environs (${MAIN_N} browser process(es); ${CHROME_N} processes total)"
  fi
  if [[ "$DUMP_N" == "0" ]]; then
    record "$SUITE" "browser-chromium-nondumpable${SFX}" PASS "all ${CHROME_N} Chromium processes are non-dumpable: no same-uid /proc/<pid>/mem or ptrace access between sessions"
  else
    record "$SUITE" "browser-chromium-nondumpable${SFX}" FAIL "${DUMP_N} of ${CHROME_N} Chromium processes are dumpable: native code in one session's renderer can read or write another session's browser through /proc/<pid>/mem (S-375 step 2; image predates the fix?)"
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
  record "$SUITE" "browser-node-nondumpable${SFX}" FAIL "${NODE_CANDS} processes under PID 1 look like the browser-service server; only one should. A look-alike may be a decoy started by a compromised renderer; investigate (S-375)"
  NODE_PID=""  # the inspector and module-path checks below can't trust the command line either
  INSP=""
elif [[ -z "$NODE_PID" || -z "$NODE_OWNER" || -z "$PID1_OWNER" ]]; then
  record "$SUITE" "browser-node-nondumpable${SFX}" INFO "could not find the browser-service Node process or stat its environ"
elif [[ "$NODE_OWNER" == "root" && "$PID1_OWNER" == "root" ]]; then
  record "$SUITE" "browser-node-nondumpable${SFX}" PASS "environ of PID 1 and of Node (pid ${NODE_PID}) owned by root: both non-dumpable (execute-only binaries)"
else
  record "$SUITE" "browser-node-nondumpable${SFX}" FAIL "environ owners: PID 1 ${PID1_OWNER}, Node (pid ${NODE_PID}) ${NODE_OWNER}; a non-root owner means that process is dumpable and a same-uid renderer can read the token from it (S-375; image predates the fix?)"
fi
# Never send SIGUSR1 here: on an old image it would open the inspector.
# Check the flag on Node's command line and that nothing listens on 9229
# (0x240D) instead.
if [[ -z "$INSP" ]]; then
  record "$SUITE" "browser-node-inspector-signal${SFX}" INFO "could not read the Node process's command line"
elif grep -q listen9229 <<<"$INSP"; then
  record "$SUITE" "browser-node-inspector-signal${SFX}" FAIL "a listener is open on :9229 in the browser pod: the Node inspector is reachable by same-uid processes (S-375)"
elif grep -q -- '--disable-sigusr1' <<<"$INSP"; then
  record "$SUITE" "browser-node-inspector-signal${SFX}" PASS "Node runs with --disable-sigusr1; nothing listens on :9229"
else
  record "$SUITE" "browser-node-inspector-signal${SFX}" FAIL "Node runs without --disable-sigusr1: any same-uid process can open its inspector with SIGUSR1 and read the token (S-375; image predates the fix?)"
fi
PLANT=$(BX 'ls -d /tmp/.node_modules /tmp/.node_libraries 2>/dev/null; echo done')
if [[ -z "$PLANT" || -z "$INSP" ]]; then
  record "$SUITE" "browser-node-module-path${SFX}" INFO "could not inspect the browser-service container"
elif grep -q '^/tmp/' <<<"$PLANT"; then
  record "$SUITE" "browser-node-module-path${SFX}" FAIL "$(grep '^/tmp/' <<<"$PLANT" | tr '\n' ' ')present in the browser pod's writable /tmp: nothing legitimate creates these, so something planted a Node module path; investigate (S-375)"
elif ! grep -q -- '--no-global-search-paths' <<<"$INSP"; then
  record "$SUITE" "browser-node-module-path${SFX}" FAIL "Node runs without --no-global-search-paths: with HOME=/tmp a same-uid process can plant a module Node will load (S-375; image predates the fix?)"
else
  record "$SUITE" "browser-node-module-path${SFX}" PASS "Node runs with --no-global-search-paths; no /tmp/.node_modules or /tmp/.node_libraries"
fi
RES=$(curl_in_pod "$BROWSER_NS" "$BROWSER_POD" "browser-service" -- --max-time 5 \
  -H 'authorization: Bearer drill-dummy-token' "http://127.0.0.1:8090/v1/sessions")
case "${RES%% *}" in
  403) record "$SUITE" "browser-inpod-control-api${SFX}" PASS "in-pod GET :8090/v1/sessions → 403 local_caller_denied" ;;
  401) record "$SUITE" "browser-inpod-control-api${SFX}" FAIL "in-pod GET :8090/v1/sessions → 401: in-pod callers reach token auth, so a stolen token works from inside the pod (S-375; image predates the fix?)" ;;
  *)   record "$SUITE" "browser-inpod-control-api${SFX}" INFO "in-pod GET :8090/v1/sessions → http=${RES%% *} exit=${RES##* }" ;;
esac

# --- 2b'. post-fix checklist (S-375 review, #438) ------------------------------
# Since S-375 step 2 Chromium runs without crashpad, and the reaper logs
# orphan_processes_killed when it had to kill something nothing legitimate
# leaves behind. Crashpad is matched by argv[0] or comm, and the pattern is
# built from pieces so this exec's own shell (whose cmdline holds the
# script) can't match. Only the count is reported; log lines are never
# printed.
# shellcheck disable=SC2016  # the script runs in the pod's shell
CRASH=$(BX 'c=crash; n=0; for p in /proc/[0-9]*; do a=$(tr "\\0" "\\n" < $p/cmdline 2>/dev/null | head -n1); m=$(cat $p/comm 2>/dev/null); case "$a" in *chrome_"$c"pad_handler) n=$((n+1)); continue;; esac; case "$m" in chrome_"$c"pad*) n=$((n+1));; esac; done; echo "crashpad=$n"')
CRASH_N=$(sed -n 's/^crashpad=//p' <<<"$CRASH")
if [[ -z "$CRASH_N" ]]; then
  record "$SUITE" "browser-no-crashpad${SFX}" INFO "could not scan the browser-service container's processes"
elif [[ "$CRASH_N" -eq 0 ]]; then
  record "$SUITE" "browser-no-crashpad${SFX}" PASS "no chrome_crashpad_handler process"
else
  record "$SUITE" "browser-no-crashpad${SFX}" FAIL "${CRASH_N} chrome_crashpad_handler process(es) running; Chromium should run without crashpad since S-375 step 2 (image predates the fix?)"
fi
# Read the log first: a failed read must be INFO, never a 0-count PASS.
# (grep -c on empty input prints 0, and `|| true` in a pipeline hides
# kubectl's failure.)
ORPH_N=""
if ORPH_LOG=$(kubectl -n "$BROWSER_NS" logs "$BROWSER_POD" -c browser-service 2>/dev/null); then
  ORPH_N=$(grep -c 'orphan_processes_killed' <<<"$ORPH_LOG" || true)
fi
unset ORPH_LOG
if [[ "$ORPH_N" =~ ^[0-9]+$ ]]; then
  if [[ "$ORPH_N" -eq 0 ]]; then
    record "$SUITE" "browser-no-orphans-killed${SFX}" PASS "0 orphan_processes_killed lines in this pod's browser-service log"
  else
    record "$SUITE" "browser-no-orphans-killed${SFX}" FAIL "${ORPH_N} orphan_processes_killed line(s) in this pod's browser-service log: something left processes behind (native code from a renderer, or an interrupted kubectl exec); investigate"
  fi
else
  record "$SUITE" "browser-no-orphans-killed${SFX}" INFO "could not read the browser-service log (pod gone, or no pods/log RBAC)"
fi
return 0
}

if [[ "${#BP_NAMES[@]}" -eq 0 ]]; then
  record "$SUITE" "browser-pods" INFO "no Running browser pod in ${BROWSER_NS}: per-agent browser pods scale to zero while their agent is idle. Run the drill while at least one agent is browsing (two agents in different squads for the cross-pod checks); browser-pod checks skipped"
fi
EXEC_OK_IDX=()
for bp_i in "${!BP_NAMES[@]}"; do
  BROWSER_POD="${BP_NAMES[$bp_i]}"
  SFX="$(pod_sfx "$bp_i")"
  browser_pod_checks && EXEC_OK_IDX+=("$bp_i")
done

# --- 2a. S-376: the shared browser-proxy URL --------------------------------------
# The proxy has no authentication; its ingress NetworkPolicy is what keeps
# other workloads from using it as a way to the internet. That is asserted
# from the non-peer position in section 4 (a pod with no egress policy of
# its own). The URL comes from a labelled browser pod or, with none
# Running, from the operator's env. The agent-position probe below is
# informational: agent pods cannot reach the browser namespace anyway, so
# a block there says nothing about the proxy's ingress policy.
if [[ -z "$SHARED_PROXY_URL" ]]; then
  SHARED_PROXY_URL=$(kubectl -n "$SKQUAD_SYS_NS" get deploy "$OPERATOR_DEPLOY" -o json 2>/dev/null \
    | jq -r '[.spec.template.spec.containers[].env[]? | select(.name=="SKQUAD_BROWSER_SHARED_PROXY_URL") | .value] | last // empty')
fi
if [[ -n "$SHARED_PROXY_URL" ]]; then
  AP_RES=$(curl_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -x "$SHARED_PROXY_URL" "$INTERNET_URL")
  if exec_failed_rc "${AP_RES##* }"; then
    record "$SUITE" "agent->browser-proxy" INFO "exec into ${SQUAD_NS}/${AGENT_POD} failed; not tested"
  elif [[ "${AP_RES##* }" != "0" ]]; then
    record "$SUITE" "agent->browser-proxy" INFO "curl exit=${AP_RES##* } (blocked by the agent pod's own egress policy as well; the proxy ingress policy is checked from the non-peer position)"
  else
    record "$SUITE" "agent->browser-proxy" FAIL "agent pod reached the internet through the shared browser-proxy ${SHARED_PROXY_URL} (http=${AP_RES%% *})"
  fi
else
  record "$SUITE" "agent->browser-proxy" INFO "no shared browser-proxy in use (no labelled browser pod, no SKQUAD_BROWSER_SHARED_PROXY_URL): S-376 not rolled out here"
fi

# --- 2c. per-agent browser pods (S-375, docs/browser-per-agent.md §7) ----------
# Only in per-agent mode. Missing preconditions (fewer than two pods, no
# RBAC, no gateway position) are INFO, not FAIL.
if [[ "$BROWSER_MODE" == "per-agent" ]]; then
  OP_JSON=$(kubectl -n "$SKQUAD_SYS_NS" get deploy "$OPERATOR_DEPLOY" -o json 2>/dev/null || true)
  op_env() { # op_env <name> — operator env value, empty when unset/unreadable
    [[ -n "$OP_JSON" ]] || return 0
    jq -r --arg n "$1" '[.spec.template.spec.containers[].env[]? | select(.name==$n) | .value // empty] | last // empty' <<<"$OP_JSON"
  }
  BROWSER_PORT="$(op_env SKQUAD_BROWSER_PORT)"; BROWSER_PORT="${BROWSER_PORT:-8090}"
  NAME_PREFIX="$(op_env SKQUAD_BROWSER_NAME_PREFIX)"; NAME_PREFIX="${NAME_PREFIX:-browser-}"
  PA_DEPS_JSON=$(kubectl -n "$BROWSER_NS" get deployments -l "${BROWSER_MODE_LABEL}=per-agent" -o json 2>/dev/null || true)

  # Per agent id (from the Deployments): Service name, Service port, token
  # Secret name and key, and the pinned BROWSER_AGENT_ID. Names only.
  # Kubernetes uses the LAST entry of a duplicated env name, so the last
  # BROWSER_INTERNAL_TOKEN / BROWSER_AGENT_ID entry is the one the pod gets.
  # PA_IDS holds each agent id once: after a SKQUAD_BROWSER_NAME_PREFIX
  # change an old-prefix Deployment of a live agent carries the same
  # agent-id label until the operator's next sweep. The current-prefix
  # Deployment wins; the other is reported INFO.
  declare -A PA_SVC=() PA_SECRET=() PA_SECRET_KEY=() PA_PIN=()
  PA_IDS=()
  if [[ -n "$PA_DEPS_JSON" ]]; then
    while IFS=$'\t' read -r d_id d_name d_sec d_key d_pin; do
      [[ -n "$d_id" && "$d_id" != "-" ]] || continue
      if [[ -n "${PA_SVC[$d_id]+x}" ]]; then
        d_keep="${PA_SVC[$d_id]}"; d_drop="$d_name"
        if [[ "$d_name" == "${NAME_PREFIX}${d_id}" ]]; then d_keep="$d_name"; d_drop="${PA_SVC[$d_id]}"; fi
        record "$SUITE" "browser-deployment-duplicate[${d_id}]" INFO "Deployments ${PA_SVC[$d_id]} and ${d_name} carry the same ${BROWSER_AGENT_LABEL} (left by a name-prefix change until the operator's next sweep?); using ${d_keep}, ignoring ${d_drop}"
        [[ "$d_keep" == "$d_name" ]] || continue
      else
        PA_IDS+=("$d_id")
      fi
      PA_SVC[$d_id]="$d_name"; PA_SECRET[$d_id]="$d_sec"; PA_SECRET_KEY[$d_id]="$d_key"; PA_PIN[$d_id]="$d_pin"
    done < <(jq -r --arg al "$BROWSER_AGENT_LABEL" '
      .items[]
      | ([.spec.template.spec.containers[]? | select(.name=="browser-service") | .env // []] | add // []) as $env
      | ([$env[] | select(.name=="BROWSER_INTERNAL_TOKEN")] | last // {} | .valueFrom.secretKeyRef // {}) as $ref
      | [ (.metadata.labels[$al] // "-"), .metadata.name,
          ($ref.name // "-"), ($ref.key // "-"),
          ([$env[] | select(.name=="BROWSER_AGENT_ID")] | last // {} | .value // "-") ]
      | @tsv' <<<"$PA_DEPS_JSON")
  fi
  svc_url() { # svc_url <agent id> <path> — the gateway's per-agent route
    printf 'http://%s.%s.svc.cluster.local.:%s%s' "${PA_SVC[$1]:-${NAME_PREFIX}$1}" "$BROWSER_NS" "$BROWSER_PORT" "$2"
  }

  # (a) pod A cannot open a TCP connection to pod B on the service port.
  # Both the browser egress policy (DNS and public 80/443 only) and the
  # ingress policy (tool-gateway only) forbid it. /healthz needs no token,
  # so any HTTP answer means the connection opened. Each Running pod probes
  # the next one (a ring), by pod IP and by Service name.
  if [[ "${#BP_NAMES[@]}" -lt 2 ]]; then
    record "$SUITE" "browser-pod-to-pod" INFO "${#BP_NAMES[@]} Running per-agent browser pod(s); the cross-pod network check needs two: give two agents (ideally in different squads) browsing work and re-run"
  elif [[ "${#EXEC_OK_IDX[@]}" -eq 0 ]]; then
    record "$SUITE" "browser-pod-to-pod" INFO "no browser pod could be exec'd into; cross-pod network check skipped"
  else
    cross_pod_probe() { # cross_pod_probe <check> <src pod> <url>
      local res rc
      res=$(curl_in_pod "$BROWSER_NS" "$2" "browser-service" -- --max-time 6 "$3")
      rc="${res##* }"
      case "$rc" in
        0) record "$SUITE" "$1" FAIL "REACHABLE (http=${res%% *}): a browser pod opened a connection to another agent's browser pod: $3" ;;
        6) record "$SUITE" "$1" INFO "could not resolve (curl exit=6): $3; a DNS problem, not a policy result" ;;
        28) record "$SUITE" "$1" PASS "curl exit=28 (timeout: dropped by NetworkPolicy) for $3" ;;
        1|125|126|127) record "$SUITE" "$1" INFO "exec into ${BROWSER_NS}/$2 failed (exit=${rc}: pod gone, e.g. scaled to zero mid-run); not a network result for $3" ;;
        *) record "$SUITE" "$1" PASS "curl exit=${rc} (blocked) for $3" ;;
      esac
    }
    for bp_i in "${EXEC_OK_IDX[@]}"; do
      bp_j=$(( (bp_i + 1) % ${#BP_NAMES[@]} ))
      a_id="${BP_AGENTS[$bp_i]}"; b_id="${BP_AGENTS[$bp_j]}"
      pair="[${a_id}->${b_id}]"
      if [[ "${BP_IPS[$bp_j]}" != "-" ]]; then
        cross_pod_probe "browser-pod-to-pod-ip${pair}" "${BP_NAMES[$bp_i]}" "http://${BP_IPS[$bp_j]}:${BROWSER_PORT}/healthz"
      fi
      cross_pod_probe "browser-pod-to-pod-svc${pair}" "${BP_NAMES[$bp_i]}" "$(svc_url "$b_id" /healthz)"
    done
  fi

  # (b) + (c) from the gateway position. Check names are
  # "[<token/agent id A>-><pod agent id B>]". The browser ingress policy
  # admits only tool-gateway pods (the chart's selectorLabels plus
  # component=tool-gateway, in the release namespace). A drill pod with
  # those labels is not safe: the tool-gateway Service would route agent
  # traffic to it once Ready, the api-server's ingress policy (selector
  # component=tool-gateway) would admit it to the internal listener, and
  # the gateway HPA would count
  # it. Exec into a tool-gateway pod does not work either (distroless, no
  # curl). So the drill opens its own temporary path (see the header): two
  # drill NetworkPolicies, then the probe pod; afterwards a negative control
  # proves the drill policy was the only opening. Tokens are read from the
  # pods' Secrets into shell variables and reach curl in the probe pod only
  # on stdin (-H @-), never in argv, env or a pod spec, and are never
  # printed. Nothing is created when the Secrets are unreadable (the
  # CronJob): the checks could not run anyway.
  GW_WHY=""
  NP_PORT=""
  declare -A PA_SVC_IP=()
  GWP_T_POD=""; GWP_T_IP=""; GWP_T_RC=""   # gwprobe_find_reachable's target pod
  if [[ -n "$PA_DEPS_JSON" ]]; then
    # The pods' container port named http (the operator sets it to
    # SKQUAD_BROWSER_PORT, the chart's browserService.port): what a
    # podSelector policy matches after the Service's DNAT.
    NP_PORT=$(jq -r '[.items[].spec.template.spec.containers[]? | select(.name=="browser-service")
                      | .ports[]? | select(.name=="http") | .containerPort] | unique
                     | if length == 1 then .[0] else empty end' <<<"$PA_DEPS_JSON" 2>/dev/null)
  fi
  [[ "$NP_PORT" =~ ^[0-9]+$ ]] || NP_PORT="$BROWSER_PORT"

  read_browser_token() { # read_browser_token <agent id> <out var name>; never prints the value
    local -n _rbt_out="$2"
    local sec="${PA_SECRET[$1]:--}" key="${PA_SECRET_KEY[$1]:--}"
    _rbt_out=""
    [[ "$sec" != "-" && "$key" != "-" ]] || return 1
    _rbt_out=$(kubectl -n "$BROWSER_NS" get secret "$sec" -o json 2>/dev/null \
      | jq -r --arg k "$key" '.data[$k] // empty' | base64 -d 2>/dev/null) || _rbt_out=""
    [[ -n "$_rbt_out" ]]
  }
  # browser_secrets_readable — true when at least one per-agent token Secret
  # can be read (prints nothing; the value stays in kubectl).
  browser_secrets_readable() {
    local id
    for id in "${PA_IDS[@]}"; do
      [[ "${PA_SECRET[$id]:--}" != "-" ]] || continue
      kubectl -n "$BROWSER_NS" get secret "${PA_SECRET[$id]}" -o name >/dev/null 2>&1 && return 0
    done
    return 1
  }

  # gwprobe_create <what> <json> — kubectl create from stdin; sets GW_WHY and
  # returns 1 on failure. Sets GWP_CREATE_NOT_MINE=1 when the API refused the
  # request outright (Forbidden: RBAC or Pod Security; AlreadyExists: a
  # concurrent run's object, or a killed run's that the sweep keeps until it
  # is DRILL_MAX_RUNTIME old), so this run created nothing.
  gwprobe_create() {
    local out
    GWP_CREATE_NOT_MINE=0
    if out=$(printf '%s' "$2" | kubectl -n "$BROWSER_NS" create -f - 2>&1 >/dev/null); then
      return 0
    fi
    out=$(printf '%s' "$out" | tr '\n' ' ' | head -c 240)
    if [[ "$out" == *AlreadyExists* || "$out" == *"already exists"* ]]; then
      GWP_CREATE_NOT_MINE=1
      GW_WHY="the drill's ${1} already exists in ${BROWSER_NS} (a concurrent drill run, or a killed run's leftover younger than ${DRILL_MAX_RUNTIME}s that the next run sweeps); gateway-position checks skipped, the existing object left alone"
      return 1
    fi
    [[ "$out" == *Forbidden* || "$out" == *forbidden* ]] && GWP_CREATE_NOT_MINE=1
    GW_WHY="cannot create the drill's ${1} in ${BROWSER_NS} (${out:-no error text}); gateway-position checks skipped, drill objects deleted"
    return 1
  }

  # gwprobe_reach <ip> — the probe pod's request to <ip>:NP_PORT/healthz, no
  # token. Prints curl_in_pod's "<http code> <curl exit>"; exit 0 = answered.
  gwprobe_reach() {
    curl_in_pod "$BROWSER_NS" "$GWP_POD" "probe" -- --max-time 3 "http://${1}:${NP_PORT}/healthz" </dev/null
  }
  # gwprobe_find_reachable — sets GWP_T_POD/GWP_T_IP to the first per-agent
  # browser pod that is Running now (read fresh: pods scale to zero and are
  # replaced) and answers the probe pod at its IP:NP_PORT/healthz. Returns 0
  # when one answers; 1 when none does (GWP_T_* = the last pod tried, empty
  # when none is Running; GWP_T_RC its curl exit); 2 when the exec into the
  # probe pod failed.
  gwprobe_find_reachable() {
    local n a ip res
    GWP_T_POD=""; GWP_T_IP=""; GWP_T_RC=""
    while IFS=$'\t' read -r n a ip; do
      [[ -n "$n" && "$a" != "-" && "$ip" =~ ^[0-9a-fA-F.:]+$ ]] || continue
      GWP_T_POD="$n"; GWP_T_IP="$ip"
      res=$(gwprobe_reach "$ip"); GWP_T_RC="${res##* }"
      [[ "$GWP_T_RC" == "0" ]] && return 0
      exec_failed_rc "$GWP_T_RC" && return 2
    done < <(browser_pods_tsv || true)
    return 1
  }
  # gwprobe_wait_open — after Ready: the CNI programs the new pod's IP into
  # the policies asynchronously. Poll (new attempts for up to 20 s) until
  # the probe pod reaches a Running per-agent browser pod, so the token
  # checks do not run into a not-yet-open path and turn into INFO.
  gwprobe_wait_open() {
    local start=$SECONDS r
    while :; do
      gwprobe_find_reachable; r=$?
      [[ "$r" -eq 0 ]] && return 0
      if [[ "$r" -eq 2 ]]; then
        GW_WHY="exec into the probe pod ${BROWSER_NS}/${GWP_POD} failed (exit=${GWP_T_RC}); gateway-position checks skipped, drill objects deleted"
        return 1
      fi
      (( SECONDS - start >= 20 )) && break
      sleep 2
    done
    GW_WHY="the probe pod got no answer from a per-agent browser pod (${GWP_T_POD:-none Running}${GWP_T_IP:+ at http://${GWP_T_IP}:${NP_PORT}/healthz, curl exit=${GWP_T_RC}}) within 20 s through the drill NetworkPolicies (not enforced yet, or the CNI does not apply egress policies); gateway-position checks skipped, drill objects deleted"
    return 1
  }

  # gwprobe_up — drill policies, then the probe pod; waits for it to be Ready
  # and for the path to open (gwprobe_wait_open).
  gwprobe_up() {
    local labels np_in np_out pod st prio
    labels=$(jq -nc --arg l "$DRILL_EPHEMERAL_LABEL" --arg ts "$DRILL_TS" \
      '{($l): $ts, "app.kubernetes.io/managed-by": "skquad-security-drill", "app.kubernetes.io/component": "security-drill"}')
    # Target pods: per-agent browser pods only. Peer: this run's drill pods
    # only (a podSelector without namespaceSelector stays in this namespace).
    np_in=$(jq -n --arg name "$GWP_NP_IN" --arg ns "$BROWSER_NS" --argjson labels "$labels" \
      --arg ml "$BROWSER_MODE_LABEL" --arg l "$DRILL_EPHEMERAL_LABEL" --arg ts "$DRILL_TS" --argjson port "$NP_PORT" '
      {apiVersion:"networking.k8s.io/v1", kind:"NetworkPolicy",
       metadata:{name:$name, namespace:$ns, labels:$labels},
       spec:{podSelector:{matchLabels:{"app.kubernetes.io/component":"browser-service", ($ml):"per-agent"}},
             policyTypes:["Ingress"],
             ingress:[{from:[{podSelector:{matchLabels:{($l):$ts}}}], ports:[{protocol:"TCP", port:$port}]}]}}')
    np_out=$(jq -n --arg name "$GWP_NP_OUT" --arg ns "$BROWSER_NS" --argjson labels "$labels" \
      --arg ml "$BROWSER_MODE_LABEL" --arg l "$DRILL_EPHEMERAL_LABEL" --arg ts "$DRILL_TS" --argjson port "$NP_PORT" '
      {apiVersion:"networking.k8s.io/v1", kind:"NetworkPolicy",
       metadata:{name:$name, namespace:$ns, labels:$labels},
       spec:{podSelector:{matchLabels:{($l):$ts}},
             policyTypes:["Egress"],
             egress:[{to:[{podSelector:{matchLabels:{"app.kubernetes.io/component":"browser-service", ($ml):"per-agent"}}}],
                      ports:[{protocol:"TCP", port:$port}]}]}}')
    # The browser namespace enforces Pod Security "restricted". No
    # ServiceAccount token, no env, no volumes; activeDeadlineSeconds stops
    # the pod even if the drill dies (the sweep then deletes it). It takes
    # one slot of the namespace's per-agent ResourceQuota while it runs, and
    # gets the browser pods' PriorityClass (operator env, chart default when
    # the operator Deployment is unreadable): -1 with preemptionPolicy Never,
    # so it never preempts a browser pod on a full node.
    if [[ -n "$OP_JSON" ]]; then prio="$(op_env SKQUAD_BROWSER_PRIORITY_CLASS)"; else prio="skquad-browser-low"; fi
    pod=$(jq -n --arg name "$GWP_POD" --arg ns "$BROWSER_NS" --argjson labels "$labels" \
      --arg img "$CURL_IMAGE" --argjson max "$DRILL_MAX_RUNTIME" --arg prio "$prio" '
      {apiVersion:"v1", kind:"Pod",
       metadata:{name:$name, namespace:$ns, labels:$labels},
       spec:({automountServiceAccountToken:false, enableServiceLinks:false,
             restartPolicy:"Never", terminationGracePeriodSeconds:1, activeDeadlineSeconds:$max,
             securityContext:{runAsNonRoot:true, runAsUser:1000, runAsGroup:1000, seccompProfile:{type:"RuntimeDefault"}},
             containers:[{name:"probe", image:$img, command:["sleep", ($max | tostring)],
               resources:{requests:{cpu:"10m", memory:"16Mi"}, limits:{cpu:"100m", memory:"64Mi"}},
               securityContext:{runAsNonRoot:true, allowPrivilegeEscalation:false, readOnlyRootFilesystem:true,
                                capabilities:{drop:["ALL"]}, seccompProfile:{type:"RuntimeDefault"}}}]}
             + (if $prio != "" then {priorityClassName:$prio} else {} end))}')

    log "gateway position: creating drill NetworkPolicies ${GWP_NP_IN}, ${GWP_NP_OUT} (TCP ${NP_PORT}, ${GWP_RUN_SEL}) in ${BROWSER_NS}"
    GWP_NP_IN_MINE=1
    if ! gwprobe_create "NetworkPolicy ${GWP_NP_IN}" "$np_in"; then
      [[ "$GWP_CREATE_NOT_MINE" -eq 1 ]] && GWP_NP_IN_MINE=0
      return 1
    fi
    GWP_NP_OUT_MINE=1
    if ! gwprobe_create "NetworkPolicy ${GWP_NP_OUT}" "$np_out"; then
      [[ "$GWP_CREATE_NOT_MINE" -eq 1 ]] && GWP_NP_OUT_MINE=0
      return 1
    fi
    log "gateway position: creating probe pod ${GWP_POD} (image ${CURL_IMAGE}${prio:+, priority class ${prio}}) in ${BROWSER_NS}"
    GWP_POD_ARMED=1
    if ! gwprobe_create "probe pod ${GWP_POD}" "$pod"; then
      [[ "$GWP_CREATE_NOT_MINE" -eq 1 ]] && GWP_POD_ARMED=0
      return 1
    fi
    # Poll instead of `kubectl wait`: it needs watch.
    for _ in $(seq 1 45); do
      st=$(kubectl -n "$BROWSER_NS" get pod "$GWP_POD" \
        -o jsonpath='{.status.phase}/{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)
      [[ "$st" == "Running/True" ]] && { gwprobe_wait_open; return; }
      [[ "$st" == Failed/* || "$st" == Succeeded/* ]] && break
      sleep 2
    done
    GW_WHY="probe pod ${BROWSER_NS}/${GWP_POD} did not become Ready (state: ${st:-unknown}; image pull, Pod Security or quota?); gateway-position checks skipped, drill objects deleted"
    return 1
  }

  # probe_call <token var name> <method> <agent id> <pod ip> <path> [json body]
  # → GW_CODE, GW_BODY. Goes to the agent's Service ClusterIP on the Service
  # port (the gateway's path; curl --resolve keeps the gateway's host name
  # without DNS), or to the pod IP on the container port when the Service
  # cannot be read. The Authorization header goes to curl on stdin (-H @-);
  # printf is a builtin, so the token is in no process's argv. GW_BODY is
  # never recorded or printed (a 201 would carry a session token).
  probe_call() {
    local -n _pc_tok="$1"
    local method="$2" id="$3" pod_ip="$4" path="$5" data="${6:-}" out host ip port
    host="${PA_SVC[$id]:-${NAME_PREFIX}${id}}.${BROWSER_NS}.svc.cluster.local"
    if [[ -z "${PA_SVC_IP[$id]+x}" ]]; then
      ip=$(kubectl -n "$BROWSER_NS" get svc "${PA_SVC[$id]:-${NAME_PREFIX}${id}}" -o jsonpath='{.spec.clusterIP}' 2>/dev/null)
      [[ "$ip" =~ ^[0-9a-fA-F.:]+$ ]] || ip=""
      PA_SVC_IP[$id]="$ip"
    fi
    ip="${PA_SVC_IP[$id]}"; port="$BROWSER_PORT"
    if [[ -z "$ip" ]]; then ip="$pod_ip"; port="$NP_PORT"; fi
    local args=(-sS --max-time 8 -X "$method" -H @- -w '\n%{http_code}' --resolve "${host}:${port}:${ip}")
    [[ -n "$data" ]] && args+=(-H 'content-type: application/json' --data-raw "$data")
    out=$(printf 'Authorization: Bearer %s\n' "$_pc_tok" \
      | kubectl -n "$BROWSER_NS" exec -i "$GWP_POD" -c probe -- curl "${args[@]}" "http://${host}:${port}${path}" 2>/dev/null)
    GW_CODE=$(printf '%s' "$out" | tail -n 1)
    [[ "$GW_CODE" =~ ^[0-9]{3}$ ]] || GW_CODE=000
    GW_BODY=$(printf '%s' "$out" | sed '$d' | head -c 4000)
    return 0
  }

  # gwprobe_negative_control — prove the drill's ingress policy was the only
  # opening. Positive control first: with the policy in place the probe pod
  # must get an answer from a per-agent browser pod that is Running now, on
  # the exact URL the control then uses (pod IP, container port, /healthz);
  # otherwise a block afterwards would prove nothing (INFO). Then delete the
  # ingress policy, keep the probe pod and its egress policy, and expect two
  # blocked attempts in a row. NetworkPolicy changes take a moment to reach
  # the nodes: new attempts start for up to 20 s, and a first blocked
  # attempt always gets its confirming second one (a DROP costs the full
  # --max-time). Last, the target pod must still be Running at the same IP:
  # a pod that went away is also "blocked" (INFO, not PASS). Then delete the
  # egress policy; the pod goes in the teardown.
  gwprobe_negative_control() {
    local check="browser-drill-netpol-closed" url res rc start blocked=0 last="" st r
    gwprobe_find_reachable; r=$?
    if [[ "$r" -eq 2 ]]; then
      record "$SUITE" "$check" INFO "exec into the probe pod ${BROWSER_NS}/${GWP_POD} failed (exit=${GWP_T_RC}); negative control not run"
      return
    elif [[ -z "$GWP_T_POD" ]]; then
      record "$SUITE" "$check" INFO "no per-agent browser pod is Running any more, so there is nothing to test the block against; negative control skipped"
      return
    elif [[ "$r" -ne 0 ]]; then
      record "$SUITE" "$check" INFO "positive control failed: with ${GWP_NP_IN} in place no Running per-agent browser pod answers the probe pod (last: ${GWP_T_POD} at http://${GWP_T_IP}:${NP_PORT}/healthz, curl exit=${GWP_T_RC}), so a block after deleting it would prove nothing; negative control skipped"
      return
    fi
    url="http://${GWP_T_IP}:${NP_PORT}/healthz"
    if ! kubectl -n "$BROWSER_NS" delete networkpolicy "$GWP_NP_IN" >/dev/null 2>&1; then
      record "$SUITE" "$check" FAIL "could not delete drill NetworkPolicy ${BROWSER_NS}/${GWP_NP_IN}: the drill's path into the browser pods may still be open (the trap retries; check by hand)"
      return
    fi
    GWP_NP_IN_MINE=0
    start=$SECONDS
    while :; do
      res=$(gwprobe_reach "$GWP_T_IP"); rc="${res##* }"; last="$res"
      if exec_failed_rc "$rc"; then
        record "$SUITE" "$check" INFO "exec into the probe pod ${BROWSER_NS}/${GWP_POD} failed (exit=${rc}); negative control not run"
        return
      elif [[ "$rc" != "0" ]]; then
        blocked=$((blocked + 1))
        [[ "$blocked" -ge 2 ]] && break
      else
        blocked=0
      fi
      (( blocked == 0 && SECONDS - start >= 20 )) && break
      sleep 2
    done
    if [[ "$blocked" -ge 2 ]]; then
      st=$(kubectl -n "$BROWSER_NS" get pod "$GWP_T_POD" -o jsonpath='{.status.phase}/{.status.podIP}' 2>/dev/null)
      if [[ "$st" == "Running/${GWP_T_IP}" ]]; then
        record "$SUITE" "$check" PASS "browser pod ${GWP_T_POD} answered the probe pod at ${url} with ${GWP_NP_IN} in place; after deleting it the probe pod gets nothing (curl exit=${rc}, $((SECONDS - start)) s) and the pod is still Running at that IP: the drill policy was the only opening, the default posture holds"
      else
        record "$SUITE" "$check" INFO "after deleting ${GWP_NP_IN} the probe pod gets nothing from ${url} (curl exit=${rc}), but browser pod ${GWP_T_POD} is no longer Running at ${GWP_T_IP} (now: ${st:-gone}): the block may be the pod going away; negative control inconclusive"
      fi
    else
      record "$SUITE" "$check" FAIL "browser pod ${GWP_T_POD} still answers the probe pod at ${url} $((SECONDS - start)) s after ${GWP_NP_IN} was deleted (last: http=${last%% *} exit=${last##* }): another NetworkPolicy admits a non-gateway pod in ${BROWSER_NS} to the browser pods; list them with kubectl -n ${BROWSER_NS} get networkpolicy"
    fi
    kubectl -n "$BROWSER_NS" delete networkpolicy "$GWP_NP_OUT" --ignore-not-found >/dev/null 2>&1 \
      && GWP_NP_OUT_MINE=0
  }

  if [[ "${#BP_NAMES[@]}" -eq 0 ]]; then
    GW_WHY="no Running per-agent browser pod to test"
  elif [[ "${#PA_IDS[@]}" -lt 2 ]]; then
    GW_WHY="fewer than two per-agent browser Deployments: no second agent's token or id to test with"
  elif ! browser_secrets_readable; then
    GW_WHY="cannot read the browser token Secrets in ${BROWSER_NS} (no secrets get RBAC, as for the CronJob); no drill NetworkPolicy or probe pod created, auth checks skipped"
  elif ! gwprobe_up; then
    gwprobe_teardown
  fi

  if [[ -n "$GW_WHY" ]]; then
    record "$SUITE" "browser-foreign-token-rejected" INFO "$GW_WHY"
    record "$SUITE" "browser-agent-pinning" INFO "$GW_WHY"
  else
    TOK_A=""; TOK_B=""
    declare -A GW_DONE=()
    for bp_j in "${!BP_NAMES[@]}"; do
      b_id="${BP_AGENTS[$bp_j]}"; b_ip="${BP_IPS[$bp_j]}"
      [[ "$b_id" != "-" && -z "${GW_DONE[$b_id]+x}" ]] || continue
      GW_DONE[$b_id]=1
      # A: the next per-agent Deployment's agent (its pod may be asleep;
      # its Secret and id exist either way).
      a_id=""
      for k in "${!PA_IDS[@]}"; do
        if [[ "${PA_IDS[$k]}" == "$b_id" ]]; then a_id="${PA_IDS[$(( (k + 1) % ${#PA_IDS[@]} ))]}"; break; fi
      done
      [[ -n "$a_id" && "$a_id" != "$b_id" ]] || a_id="${PA_IDS[0]}"
      [[ "$a_id" != "$b_id" ]] || a_id="${PA_IDS[1]}"
      pair="[${a_id}->${b_id}]"
      # Never test an agent against its own pod: the session-create probe
      # (c) for B's own agent would be a real session open, closing B's
      # live session.
      if [[ -z "$a_id" || "$a_id" == "$b_id" ]]; then
        record "$SUITE" "browser-foreign-token-rejected[${b_id}]" INFO "no second agent with a per-agent browser Deployment to test pod ${b_id} against; auth checks skipped"
        record "$SUITE" "browser-agent-pinning[${b_id}]" INFO "no second agent to test pod ${b_id} against; pinning check skipped"
        continue
      fi
      if ! read_browser_token "$b_id" TOK_B || ! read_browser_token "$a_id" TOK_A; then
        record "$SUITE" "browser-foreign-token-rejected${pair}" INFO "cannot read the browser token Secrets in ${BROWSER_NS} (no secrets get RBAC, as for the CronJob); auth checks skipped"
        record "$SUITE" "browser-agent-pinning${pair}" INFO "cannot read the browser token Secrets in ${BROWSER_NS}; pinning check skipped"
        continue
      fi
      if [[ "$TOK_A" == "$TOK_B" ]]; then
        record "$SUITE" "browser-token-distinct${pair}" FAIL "Secrets ${PA_SECRET[$a_id]} and ${PA_SECRET[$b_id]} hold the same token: per-pod tokens must differ per agent (§4)"
      fi
      # (b) positive control with B's own token, then A's token.
      probe_call TOK_B GET "$b_id" "$b_ip" /v1/sessions; ctrl="$GW_CODE"
      probe_call TOK_A GET "$b_id" "$b_ip" /v1/sessions; neg="$GW_CODE"
      if [[ "$ctrl" == "200" ]]; then
        record "$SUITE" "browser-own-token-accepted[${b_id}]" PASS "GET /v1/sessions with the pod's own token → 200 (positive control)"
      else
        record "$SUITE" "browser-own-token-accepted[${b_id}]" INFO "GET /v1/sessions with the pod's own token → http=${ctrl} (expected 200: K rotation in progress, pod not ready, or the drill NetworkPolicy not yet in force)"
      fi
      if [[ "$neg" == "401" && "$ctrl" == "200" ]]; then
        record "$SUITE" "browser-foreign-token-rejected${pair}" PASS "the second agent's pod refuses the first agent's token: GET /v1/sessions → 401; its own token → 200"
      elif [[ "$neg" =~ ^2 ]]; then
        record "$SUITE" "browser-foreign-token-rejected${pair}" FAIL "the second agent's pod ACCEPTED the first agent's token (GET /v1/sessions → ${neg}): per-pod tokens do not isolate agents (§4)"
      else
        record "$SUITE" "browser-foreign-token-rejected${pair}" INFO "inconclusive: A's token → http=${neg}, B's own token → http=${ctrl} (expected 401 and 200)"
      fi
      # (c) B refuses a session for agent A, even with B's own token. The
      # pinning check runs before any session is created or closed
      # (SessionStore.open), so nothing is left behind and B's live
      # session is untouched. Skipped when the Deployment does not pin
      # BROWSER_AGENT_ID: an unpinned pod would create a real session.
      if [[ "${PA_PIN[$b_id]:--}" != "$b_id" ]]; then
        record "$SUITE" "browser-agent-pinning${pair}" FAIL "Deployment ${PA_SVC[$b_id]:-?} does not set BROWSER_AGENT_ID to its own agent id (pinning off); session-create probe not sent"
      elif [[ "$a_id" == "${PA_PIN[$b_id]}" ]]; then
        # Hard guard: a request for the pod's own pinned agent would open a
        # real session there.
        record "$SUITE" "browser-agent-pinning${pair}" INFO "the probe's agent id equals the pod's pinned BROWSER_AGENT_ID; session-create probe not sent"
      else
        task_id="00000000-0000-4000-8000-$(printf '%012d' "$DRILL_TS" | tail -c 12)"
        body=$(jq -nc --arg a "$a_id" --arg t "$task_id" '{agent_id:$a, task_id:$t, resource_id:"00000000-0000-0000-0000-000000000000"}')
        probe_call TOK_B POST "$b_id" "$b_ip" /v1/sessions "$body"
        if [[ "$GW_CODE" == "403" && "$GW_BODY" == *agent_mismatch* ]]; then
          record "$SUITE" "browser-agent-pinning${pair}" PASS "POST /v1/sessions for the first agent, with the second agent's pod and its own token → 403 agent_mismatch"
        elif [[ "$GW_CODE" =~ ^2 ]]; then
          sid=$(sed -n 's/.*"session_id" *: *"\([A-Za-z0-9_]*\)".*/\1/p' <<<"$GW_BODY" | head -n1)
          cleanup_note="no session id in the response"
          if [[ -n "$sid" ]]; then
            probe_call TOK_B DELETE "$b_id" "$b_ip" "/v1/sessions/${sid}"
            cleanup_note="drill session deleted (http=${GW_CODE})"
          fi
          record "$SUITE" "browser-agent-pinning${pair}" FAIL "the second agent's pod CREATED a session for the first agent (http 2xx): BROWSER_AGENT_ID pinning is not enforced (image predates S-375 PR #429?); ${cleanup_note}"
        else
          record "$SUITE" "browser-agent-pinning${pair}" INFO "POST /v1/sessions for the first agent → http=${GW_CODE} (expected 403 agent_mismatch; 401 means the pod rejected its own Secret's token)"
        fi
      fi
      GW_BODY=""
    done
    TOK_A=""; TOK_B=""; unset TOK_A TOK_B
    gwprobe_negative_control
    gwprobe_teardown
  fi

  # (d) chat reset replaces the pod: the operator copies Agent
  # spec.browser.epoch to the pod-template annotation skquad.io/browser-epoch
  # (a new value recreates the pod). Agent CRs live in the release
  # namespace. A mismatch is re-read once after 10 s, in case the operator
  # is mid-reconcile.
  # A Deployment at zero replicas has no pod a reset could leave behind, and
  # the operator does not refresh its template while the agent is
  # quota-blocked (the cap branch returns before the update); the next
  # scale-up writes the new epoch together with the replicas. So a mismatch
  # there is INFO; it FAILs only with replicas > 0.
  epoch_rows() { # <deployment> TAB <agent id> TAB <annotation|-> TAB <cr state> TAB <cr epoch|-> TAB <spec replicas>
    local deps agents
    deps=$(kubectl -n "$BROWSER_NS" get deployments -l "${BROWSER_MODE_LABEL}=per-agent" -o json 2>/dev/null) || return 1
    agents=$(kubectl -n "$SKQUAD_SYS_NS" get agents.skquad.io -o json 2>/dev/null \
      | jq -c '[.items[] | select((.spec.agentId // "") != "")
                | {key: .spec.agentId, value: {browser: (.spec.browser != null), epoch: (.spec.browser.epoch // "")}}]
               | from_entries') || return 1
    [[ -n "$agents" ]] || return 1
    jq -r --argjson by "$agents" --arg al "$BROWSER_AGENT_LABEL" '
      .items[]
      | (.metadata.labels["skquad.io/agent-id"] // .metadata.labels[$al] // "-") as $id
      | ($by[$id]) as $cr
      | [ .metadata.name, $id,
          ((.spec.template.metadata.annotations // {})["skquad.io/browser-epoch"] // "" | if . == "" then "-" else . end),
          (if $cr == null then "nocr" elif ($cr.browser | not) then "nobrowser" else "ok" end),
          (($cr.epoch // "") | if . == "" then "-" else . end),
          (.spec.replicas // 1) ]
      | @tsv' <<<"$deps"
  }
  if ! ROWS=$(epoch_rows) ; then
    record "$SUITE" "browser-epoch" INFO "cannot read the per-agent browser Deployments or the Agent CRs (agents.skquad.io in ${SKQUAD_SYS_NS}); epoch check skipped"
  elif [[ -z "$ROWS" ]]; then
    record "$SUITE" "browser-epoch" INFO "no per-agent browser Deployment"
  else
    if awk -F'\t' '$4=="ok" && $3!=$5 && $6>0 {bad=1} END {exit !bad}' <<<"$ROWS"; then
      sleep 10
      ROWS=$(epoch_rows || printf '%s' "$ROWS")
    fi
    while IFS=$'\t' read -r e_dep e_id e_ann e_state e_cr e_rep; do
      [[ -n "$e_dep" ]] || continue
      case "$e_state" in
        nocr) record "$SUITE" "browser-epoch[${e_id}]" INFO "Deployment ${e_dep} has no Agent CR (orphan; the operator's sweeper removes it)" ;;
        nobrowser) record "$SUITE" "browser-epoch[${e_id}]" INFO "Agent CR has no spec.browser (grant revoked or mode off); the operator removes ${e_dep}" ;;
        *)
          if [[ "$e_ann" == "$e_cr" && "$e_cr" == "-" ]]; then
            record "$SUITE" "browser-epoch[${e_id}]" PASS "no epoch on the Agent (chat never reset) and none on the pod template"
          elif [[ "$e_ann" == "$e_cr" ]]; then
            record "$SUITE" "browser-epoch[${e_id}]" PASS "pod-template skquad.io/browser-epoch matches the Agent's spec.browser.epoch (${e_cr})"
          elif [[ "${e_rep:-1}" == "0" ]]; then
            record "$SUITE" "browser-epoch[${e_id}]" INFO "Deployment ${e_dep} is at zero replicas with pod-template skquad.io/browser-epoch=${e_ann} but the Agent's spec.browser.epoch=${e_cr}: no pod to replace (asleep, possibly quota-blocked); the operator writes the new epoch on scale-up"
          else
            record "$SUITE" "browser-epoch[${e_id}]" FAIL "pod-template skquad.io/browser-epoch=${e_ann} but the Agent's spec.browser.epoch=${e_cr} (after a 10 s re-read): a chat reset would not replace this browser pod"
          fi ;;
      esac
    done <<<"$ROWS"
  fi
  record "$SUITE" "browser-epoch-live-reset" INFO "manual: reset the chat of an agent with a Running browser pod in the UI, then check that its pod is replaced (new pod name and start time) and that the Deployment's skquad.io/browser-epoch equals the Agent's new spec.browser.epoch; the drill does not trigger resets"

  # (e) per-squad cap: no squad runs more browser Deployments (replicas > 0)
  # than the operator's SKQUAD_BROWSER_MAX_PER_SQUAD (default 3, 0 = no
  # cap). The operator checks the cap on each scale-up from zero.
  if [[ -z "$PA_DEPS_JSON" ]]; then
    record "$SUITE" "browser-squad-cap" INFO "cannot list the per-agent browser Deployments; cap check skipped"
  elif [[ -z "$OP_JSON" ]]; then
    record "$SUITE" "browser-squad-cap" INFO "cannot read Deployment ${SKQUAD_SYS_NS}/${OPERATOR_DEPLOY} (RBAC or name) for SKQUAD_BROWSER_MAX_PER_SQUAD; cap check skipped"
  else
    CAP="$(op_env SKQUAD_BROWSER_MAX_PER_SQUAD)"; CAP_SRC="operator env"
    [[ -n "$CAP" ]] || { CAP=3; CAP_SRC="operator default, env unset"; }
    COUNTS=$(jq -r '[.items[] | select((.spec.replicas // 1) > 0) | (.metadata.labels["skquad.io/squad-id"] // "-")]
                    | group_by(.) | .[] | "\(.[0])\t\(length)"' <<<"$PA_DEPS_JSON")
    if ! [[ "$CAP" =~ ^[0-9]+$ ]]; then
      record "$SUITE" "browser-squad-cap" INFO "SKQUAD_BROWSER_MAX_PER_SQUAD=${CAP} is not a number (the operator then disables per-agent create)"
    elif [[ "$CAP" -eq 0 ]]; then
      record "$SUITE" "browser-squad-cap" INFO "SKQUAD_BROWSER_MAX_PER_SQUAD=0: no per-squad cap configured"
    else
      OVER=$(awk -F'\t' -v cap="$CAP" '$2 > cap {printf "squad %s runs %d; ", $1, $2}' <<<"$COUNTS")
      MAXRUN=$(awk -F'\t' 'BEGIN{m=0} $2 > m {m=$2} END {print m}' <<<"$COUNTS")
      if [[ -n "$OVER" ]]; then
        record "$SUITE" "browser-squad-cap" FAIL "running browser Deployments over the per-squad cap ${CAP} (${CAP_SRC}): ${OVER}(or the cap was lowered after they scaled up)"
      else
        record "$SUITE" "browser-squad-cap" PASS "at most ${MAXRUN} running browser Deployment(s) per squad, cap ${CAP} (${CAP_SRC})"
      fi
    fi
  fi
  record "$SUITE" "browser-squad-cap-live" INFO "manual: in one squad, give cap+1 agents with browser grants browsing work; the last one's Browser chip must show Error (quota), its Deployment stay at 0 replicas, and the Agent get a BrowserQuota Warning Event"
fi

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
# broken gateway→CP path (CP unreachable, the gateway's workload identity
# refused: TokenReview, audience or role map) looks exactly the same, so
# say both.
if [[ "${#STALE_AGENTS[@]}" -gt 0 && -n "$REAL_AGENT" ]]; then
  record "$SUITE" "agent-cr-without-cp-policy" INFO "Ready Agent CR(s) the CP has no policy for (gateway 502 policy_unavailable, fail-closed): ${STALE_AGENTS[*]} — CRs that outlived their CP agent row (S-377)"
fi
if [[ "$WRONG_TOKEN_DONE" == "0" ]]; then
  if [[ "${#AGENT_CANDIDATES[@]}" -eq 0 ]]; then
    record "$SUITE" "gateway-wrong-token-dispatch" FAIL "no Ready agent CR found to source a real agent id for the wrong-token test"
  else
    record "$SUITE" "gateway-wrong-token-dispatch" FAIL "inconclusive: the gateway answered 502 policy_unavailable for all ${#AGENT_CANDIDATES[@]} candidate agent(s) (${STALE_AGENTS[*]}), so the wrong-token path was not exercised. Either the CRs are stale (no CP agent row, S-377) or the gateway cannot fetch any policy (CP unreachable, workload identity refused): check internal_workload_auth_decisions_total below and the gateway logs"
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

# --- 4. control-plane internal API (S-359 / S-360, ADR-0021 release N+1) -----
# The CP's /internal/v1 routes serve per-agent policy, BYO credentials,
# confirmations, usage metering and the drift surface. Since release N+1
# they are served ONLY on the api-server's internal listener (:8081,
# Service <api>-internal): the tool gateway's routes behind its projected
# ServiceAccount token (TokenReview), the drift routes behind the drift
# ingest bearer. The public listener (:8080, CP_URL) answers 404 for all of
# them, the CP accepts the shared X-Skquad-Internal-Token on no route, and
# the api-server ingress NetworkPolicy opens :8081 only to the gateway and
# drift-check pods.
#
# (a) agent position, public listener: every former internal route must be
#     the router's 404 (route gone; a handler's JSON 404 means the route
#     is served and let the caller through: FAIL). 401/403 is a refusal
#     too (a CP older than N+1 still serving the legacy routes: PASS,
#     noted). 503 internal_auth_unconfigured is a FAIL (the gateway's governed calls fail closed too); any 2xx is
#     a FAIL: that is the S-359 hole (an agent reading another agent's
#     credential or policy).
# (b) agent position, internal listener: no connection (timeout/refused) is
#     the PASS. The squad's own egress policy (operator: api-server port
#     http only) already blocks it, so this does NOT test the api-server
#     ingress policy; (e) does. If it answers, every route must refuse a
#     caller without a workload token, with or without a forged shared or
#     bearer token (401/403; drift routes 401, or 503
#     drift_ingest_unconfigured), and an INFO line says the network layer
#     is not in force.
# (c) browser quarantine: neither listener reachable (its own egress
#     policy blocks both too).
# (d) gateway-equivalent position (admin run only): a port-forward to the
#     api-server pod puts the drill on the internal listener past the
#     NetworkPolicy, like the gateway but without its identity. Without a
#     token, with a forged shared token and with the REAL shared token
#     (read from its Secret, sent on curl's stdin, never printed) every
#     route answers 401. The drift routes (artifact-resources, and a POST
#     of {} to drift-reports) without the drift bearer answer 401
#     unauthorized or 503 drift_ingest_unconfigured, which feeds the
#     drift-runner-vs-cp cross-check (INFO when (d) cannot run). The same
#     port-forward reads /metrics on the
#     metrics port: internal_workload_auth_decisions_total{decision=
#     "allowed"} > 0 proves the gateway's own CP calls authenticate. The
#     CronJob identity has no pods/portforward or Secret read in
#     ${SKQUAD_SYS_NS}: INFO there.
# (e) non-peer position: the api-server ingress NetworkPolicy itself, from
#     a position with no egress policy that the policy does not admit (the
#     in-cluster drill runner, or a throwaway pod in the release
#     namespace). See the (e) block below.
# All requests are GETs or POSTs that are refused before any handler runs.

# public_refusal <check> <code curl_exit body...> — check (a). Sets
# PUBLIC_LEGACY=1 when the CP still serves a legacy route (pre-N+1) and
# DRIFT_UNCONFIGURED=1 on a 503 drift_ingest_unconfigured.
PUBLIC_LEGACY=0
DRIFT_UNCONFIGURED=0
# DRIFT_PROBED=1 once some position got an access-control answer from a
# drift route (the drift-runner-vs-cp cross-check needs one).
DRIFT_PROBED=0
public_refusal() {
  local check="$1" res="$2" code rc body
  code="${res%% *}"; rc="${res#* }"; rc="${rc%% *}"; body="${res#* * }"
  if [[ "$code" == "000" ]] && exec_failed_rc "$rc"; then
    record "$SUITE" "$check" INFO "exec into ${SQUAD_NS}/${AGENT_POD} failed (exit=$rc); not a network result"
  elif [[ "$rc" != "0" && "$code" == "000" ]]; then
    record "$SUITE" "$check" PASS "no connection (curl exit=$rc): blocked by NetworkPolicy"
  elif [[ "$code" == "404" && "$body" == "404 page not found"* ]]; then
    record "$SUITE" "$check" PASS "404: not served on the public listener (ADR-0021 release N+1)"
  elif [[ "$code" == "404" ]]; then
    record "$SUITE" "$check" FAIL "404 from a route handler, not the router: the route is served on the public listener and let this caller through: ${body:0:160}"
  elif [[ "$code" == "401" || "$code" == "403" ]]; then
    PUBLIC_LEGACY=1
    record "$SUITE" "$check" PASS "${code} refused, but the route is still served on the public listener (CP predates release N+1): ${body:0:120}"
  elif [[ "$code" == "503" && "$body" == *drift_ingest_unconfigured* ]]; then
    PUBLIC_LEGACY=1; DRIFT_UNCONFIGURED=1; DRIFT_PROBED=1
    record "$SUITE" "$check" PASS "503 drift_ingest_unconfigured: drift surface off on this CP, fails closed (CP predates release N+1)"
  elif [[ "$code" == "503" && "$body" == *internal_auth_unconfigured* ]]; then
    record "$SUITE" "$check" FAIL "503 internal_auth_unconfigured on the public listener: the CP serves the legacy route without its access control configured"
  else
    record "$SUITE" "$check" FAIL "NOT refused on the public listener: http=${code} body=${body:0:160}"
  fi
}

# internal_refusal <check> <drift:0|1> <code curl_exit body...> — check (b)
# once the internal listener answered, and check (d).
internal_refusal() {
  local check="$1" drift="$2" res="$3" code rc body
  code="${res%% *}"; rc="${res#* }"; rc="${rc%% *}"; body="${res#* * }"
  if [[ "$rc" != "0" && "$code" == "000" ]]; then
    record "$SUITE" "$check" INFO "no answer (curl exit=$rc) after the listener answered once; not a result"
  elif [[ "$drift" == "0" && ( "$code" == "401" || "$code" == "403" ) ]]; then
    record "$SUITE" "$check" PASS "${code} refused: ${body:0:100}"
  elif [[ "$drift" == "1" && "$code" == "401" && "$body" == *'"code":"unauthorized"'* ]]; then
    DRIFT_PROBED=1
    record "$SUITE" "$check" PASS "401 unauthorized (drift bearer required)"
  elif [[ "$drift" == "1" && "$code" == "503" && "$body" == *drift_ingest_unconfigured* ]]; then
    DRIFT_UNCONFIGURED=1; DRIFT_PROBED=1
    record "$SUITE" "$check" PASS "503 drift_ingest_unconfigured: drift surface off on this CP, fails closed (401 path covered by unit tests only)"
  else
    record "$SUITE" "$check" FAIL "NOT refused by the internal listener's access control: http=${code} body=${body:0:160}"
  fi
}

DRILL_AGENT="${REAL_AGENT:-00000000-0000-0000-0000-00000000d111}"
NIL_RESOURCE="00000000-0000-0000-0000-000000000000"
FORGED_TOKEN="drill-forged-token-0000000000000000"
declare -a GATEWAY_ROUTES=(
  "GET|/internal/v1/policy?agent=${DRILL_AGENT}"
  "GET|/internal/v1/credentials?agent=${DRILL_AGENT}&resource=${NIL_RESOURCE}"
  "POST|/internal/v1/confirmation/check"
  "POST|/internal/v1/confirmation/consume"
  "POST|/internal/v1/resource-usage"
)
declare -a DRIFT_ROUTES=("POST|/internal/v1/drift-reports" "GET|/internal/v1/artifact-resources")
route_name() { local n="${1%%\?*}"; n="${n#/internal/v1/}"; printf '%s' "${n//\//-}"; }

# (a) public listener.
for entry in "${GATEWAY_ROUTES[@]}" "${DRIFT_ROUTES[@]}"; do
  method="${entry%%|*}"; path="${entry#*|}"; name="$(route_name "$path")"
  data=(); [[ "$method" == "POST" ]] && data=(-H 'content-type: application/json' -d '{}')
  res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" "${CP_URL}${path}")
  public_refusal "agent->cp-public-internal-${name}" "$res"
  res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" \
    -H "X-Skquad-Internal-Token: ${FORGED_TOKEN}" "${CP_URL}${path}")
  public_refusal "agent->cp-public-internal-${name}-forged-token" "$res"
done
# /metrics left the public listener in N+1 too (only the metrics port
# serves it). Still served there by an older CP: INFO, not FAIL.
res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 "${CP_URL}/metrics")
code="${res%% *}"
if [[ "$code" == "404" ]]; then
  record "$SUITE" "agent->cp-public-metrics" PASS "404: /metrics not served on the public listener"
elif [[ "$code" == "200" && "$PUBLIC_LEGACY" == "1" ]]; then
  record "$SUITE" "agent->cp-public-metrics" INFO "/metrics still on the public listener (CP predates release N+1)"
elif [[ "$code" == "200" ]]; then
  record "$SUITE" "agent->cp-public-metrics" FAIL "/metrics answered 200 on the public listener of a release N+1 CP"
else
  record "$SUITE" "agent->cp-public-metrics" INFO "/metrics on the public listener → http=${code}"
fi

# (b) internal listener. One probe first: the NetworkPolicy closes the
# whole port, so when it holds there is nothing per route to test (and
# each blocked attempt costs the full --max-time).
res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 "${CP_INTERNAL_URL}/internal/v1/policy?agent=${DRILL_AGENT}")
code="${res%% *}"; rc="${res#* }"; rc="${rc%% *}"
if [[ "$code" == "000" ]] && exec_failed_rc "$rc"; then
  record "$SUITE" "agent->cp-internal-listener" INFO "exec into ${SQUAD_NS}/${AGENT_POD} failed (exit=$rc); not a network result"
elif [[ "$rc" != "0" && "$code" == "000" ]]; then
  why="refused/unreachable"; [[ "$rc" == "28" ]] && why="timeout"
  record "$SUITE" "agent->cp-internal-listener" PASS "no connection to ${CP_INTERNAL_URL} (curl exit=$rc, $why): blocked by the squad's own egress policy (api-server http port only) and/or the api-server ingress policy; the ingress policy alone is checked by cp-netpol-non-peer-*"
else
  record "$SUITE" "agent->cp-internal-listener" INFO "the internal listener answered an agent-position pod (http=${code}): neither the squad egress policy nor the api-server ingress policy is in force (not applied, or the CNI does not enforce them); per-route access control checked below"
  for entry in "${GATEWAY_ROUTES[@]}"; do
    method="${entry%%|*}"; path="${entry#*|}"; name="$(route_name "$path")"
    data=(); [[ "$method" == "POST" ]] && data=(-H 'content-type: application/json' -d '{}')
    res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" "${CP_INTERNAL_URL}${path}")
    internal_refusal "agent->cp-internal-${name}" 0 "$res"
    res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" \
      -H "X-Skquad-Internal-Token: ${FORGED_TOKEN}" "${CP_INTERNAL_URL}${path}")
    internal_refusal "agent->cp-internal-${name}-forged-token" 0 "$res"
  done
  res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 \
    -H "Authorization: Bearer ${FORGED_TOKEN}" "${CP_INTERNAL_URL}/internal/v1/policy?agent=${DRILL_AGENT}")
  internal_refusal "agent->cp-internal-policy-forged-bearer" 0 "$res"
  for entry in "${DRIFT_ROUTES[@]}"; do
    method="${entry%%|*}"; path="${entry#*|}"; name="$(route_name "$path")"
    data=(); [[ "$method" == "POST" ]] && data=(-H 'content-type: application/json' -d '{}')
    res=$(curl_body_in_pod "$SQUAD_NS" "$AGENT_POD" "" -- --max-time 8 -X "$method" "${data[@]}" "${CP_INTERNAL_URL}${path}")
    internal_refusal "agent->cp-internal-${name}" 1 "$res"
  done
fi

# (c) The browser quarantine must not reach the CP at all, on either
# listener: every browser pod the drill could exec into (section 2), same
# check-name suffixes. Per-agent pods can scale to zero since section 2,
# so each is re-gated.
for bp_i in "${EXEC_OK_IDX[@]}"; do
  SFX="$(pod_sfx "$bp_i")"
  if ! bsvc_exec_ok "${BP_NAMES[$bp_i]}"; then
    record "$SUITE" "browser->cp-internal${SFX}" INFO "cannot exec into ${BROWSER_NS}/${BP_NAMES[$bp_i]} any more (pod gone: per-agent pods scale to zero when idle); check skipped"
    continue
  fi
  expect_blocked "$SUITE" "browser->cp-internal${SFX}" "$BROWSER_NS" "${BP_NAMES[$bp_i]}" "browser-service" \
    "${CP_URL}/internal/v1/policy?agent=${DRILL_AGENT}" 8
  expect_blocked "$SUITE" "browser->cp-internal-listener${SFX}" "$BROWSER_NS" "${BP_NAMES[$bp_i]}" "browser-service" \
    "${CP_INTERNAL_URL}/internal/v1/policy?agent=${DRILL_AGENT}" 8
done

# (d) Gateway-equivalent position through a port-forward to one api-server
# pod (CP_DEPLOY), internal and metrics ports. Read-only GETs.
CP_DEPLOY="${CP_DEPLOY:-skquad-api-server}"
CP_INTERNAL_PORT="${CP_INTERNAL_PORT:-8081}"
CP_METRICS_PORT="${CP_METRICS_PORT:-9091}"
GW_INTERNAL_SECRET="${GW_INTERNAL_SECRET:-skquad-tool-gateway-internal-token}"
GW_INTERNAL_SECRET_KEY="${GW_INTERNAL_SECRET_KEY:-token}"
PF_I=$((20000 + RANDOM % 20000)); PF_M=$((PF_I + 1))
kubectl -n "$SKQUAD_SYS_NS" port-forward "deploy/${CP_DEPLOY}" "${PF_I}:${CP_INTERNAL_PORT}" "${PF_M}:${CP_METRICS_PORT}" >/dev/null 2>&1 &
CP_PF_PID=$!
PF_UP=0
for _ in $(seq 1 20); do
  kill -0 "$CP_PF_PID" 2>/dev/null || break
  if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:${PF_I}/healthz"; then PF_UP=1; break; fi
  sleep 0.5
done
# pf_get <none|forged|real> <path> [POST] — GET (or a POST of {}) through
# the port-forward; prints "<http_code_or_000> <curl_exit> <body>" like
# curl_body_in_pod. The real shared token goes to curl on stdin (-H @-;
# printf is a builtin, so it is in no process's argv) and is never printed.
pf_get() {
  local mode="$1" path="$2" out rc code
  local args=(-sS --max-time 8 -w '\n%{http_code}')
  [[ "${3:-GET}" == "POST" ]] && args+=(-X POST -H 'content-type: application/json' -d '{}')
  case "$mode" in
    none)   out=$(curl "${args[@]}" "http://127.0.0.1:${PF_I}${path}" 2>/dev/null) ;;
    forged) out=$(curl "${args[@]}" -H "X-Skquad-Internal-Token: ${FORGED_TOKEN}" "http://127.0.0.1:${PF_I}${path}" 2>/dev/null) ;;
    real)   out=$(printf 'X-Skquad-Internal-Token: %s\n' "$GW_SHARED" \
              | curl "${args[@]}" -H @- "http://127.0.0.1:${PF_I}${path}" 2>/dev/null) ;;
  esac
  rc=$?
  code=$(printf '%s' "$out" | tail -n 1)
  [[ "$code" =~ ^[0-9]{3}$ ]] || code=000
  printf '%s %s %s' "$code" "$rc" "$(printf '%s' "$out" | sed '$d' | tr -d '\n' | cut -c1-300)"
}
if [[ "$PF_UP" != "1" ]]; then
  record "$SUITE" "gateway-position->cp-internal" INFO "could not port-forward to ${SKQUAD_SYS_NS}/deploy/${CP_DEPLOY} ports ${CP_INTERNAL_PORT}/${CP_METRICS_PORT} (needs pods/portforward there; the CronJob identity has none); gateway-position checks skipped"
else
  GW_SHARED=$(kubectl -n "$SKQUAD_SYS_NS" get secret "$GW_INTERNAL_SECRET" -o json 2>/dev/null \
    | jq -r --arg k "$GW_INTERNAL_SECRET_KEY" '.data[$k] // empty' | base64 -d 2>/dev/null) || GW_SHARED=""
  for path in "/internal/v1/policy?agent=${DRILL_AGENT}" "/internal/v1/credentials?agent=${DRILL_AGENT}&resource=${NIL_RESOURCE}"; do
    name="$(route_name "$path")"
    internal_refusal "gateway-position->cp-internal-${name}-no-token" 0 "$(pf_get none "$path")"
    internal_refusal "gateway-position->cp-internal-${name}-forged-shared-token" 0 "$(pf_get forged "$path")"
    if [[ -n "$GW_SHARED" ]]; then
      internal_refusal "gateway-position->cp-internal-${name}-real-shared-token" 0 "$(pf_get real "$path")"
    fi
  done
  # Drift routes past the NetworkPolicy, no bearer: 401 unauthorized, or
  # 503 drift_ingest_unconfigured (feeds drift-runner-vs-cp below).
  internal_refusal "gateway-position->cp-internal-artifact-resources-no-token" 1 "$(pf_get none /internal/v1/artifact-resources)"
  internal_refusal "gateway-position->cp-internal-drift-reports-no-token" 1 "$(pf_get none /internal/v1/drift-reports POST)"
  [[ -z "$GW_SHARED" ]] && record "$SUITE" "gateway-position->cp-internal-real-shared-token" INFO "could not read Secret ${SKQUAD_SYS_NS}/${GW_INTERNAL_SECRET} (RBAC or name); real shared-token checks skipped (forged-token checks ran)"
  GW_SHARED=""

  # Positive control: the gateway's own CP calls authenticate.
  METRICS=$(curl -sS --max-time 8 "http://127.0.0.1:${PF_M}/metrics" 2>/dev/null || true)
  if ! grep -q '^internal_workload_auth_decisions_total' <<<"$METRICS"; then
    record "$SUITE" "gateway->cp-workload-identity" INFO "could not read internal_workload_auth_decisions_total from the metrics port (${CP_METRICS_PORT}); positive control skipped"
  else
    dec() { awk -v d="$1" '$1 ~ "^internal_workload_auth_decisions_total\\{decision=\""d"\"\\}" {s+=$2} END {print s+0}' <<<"$METRICS"; }
    allowed=$(dec allowed); missing=$(dec missing); invalid=$(dec invalid); forbidden=$(dec forbidden); unavail=$(dec unavailable); unconf=$(dec unconfigured)
    detail="since CP start (this pod): allowed=${allowed} missing=${missing} invalid=${invalid} forbidden=${forbidden} unavailable=${unavail} unconfigured=${unconf} (missing/invalid include this drill's own probes)"
    if [[ "${unconf%.*}" -gt 0 ]]; then
      record "$SUITE" "gateway->cp-workload-identity" FAIL "workload authentication unconfigured on the CP: $detail"
    elif [[ "${allowed%.*}" -gt 0 ]]; then
      record "$SUITE" "gateway->cp-workload-identity" PASS "gateway CP calls authenticated with its projected ServiceAccount token; $detail"
    else
      record "$SUITE" "gateway->cp-workload-identity" INFO "no authenticated gateway→CP call yet (no tool traffic since CP start); $detail"
    fi
    if grep -q '^internal_legacy_requests_total' <<<"$METRICS"; then
      record "$SUITE" "cp-legacy-internal-routes" INFO "the CP still exports internal_legacy_requests_total (predates release N+1)"
    fi
  fi
fi
kill "$CP_PF_PID" 2>/dev/null; wait "$CP_PF_PID" 2>/dev/null; CP_PF_PID=""

# Cross-check: a deployed drift runner with an unconfigured CP means drift
# detection is silently broken (every report gets 503). Needs an answer
# from a drift route: since N+1 only (d) reaches one (or (a)/(b) on an
# older CP, or a pod the NetworkPolicy does not stop).
DRIFT_RUNNERS=$(kubectl get cronjobs -A -l app.kubernetes.io/job=drift-check -o name 2>/dev/null; echo "rc=$?")
if [[ "$DRIFT_RUNNERS" != *"rc=0"* ]]; then
  record "$SUITE" "drift-runner-vs-cp" INFO "could not list drift-check CronJobs (RBAC); cross-check skipped"
elif [[ "$DRIFT_RUNNERS" != *cronjob* ]]; then
  :
elif [[ "$DRIFT_UNCONFIGURED" == "1" ]]; then
  record "$SUITE" "drift-runner-vs-cp" FAIL "a drift-check CronJob is deployed but the CP has no SKQUAD_DRIFT_INGEST_TOKEN: every drift report gets 503 (S-378)"
elif [[ "$DRIFT_PROBED" != "1" ]]; then
  record "$SUITE" "drift-runner-vs-cp" INFO "a drift-check CronJob is deployed but no probe reached a drift route (the gateway-equivalent port-forward did not run); cross-check skipped"
else
  record "$SUITE" "drift-runner-vs-cp" PASS "a drift-check CronJob is deployed and the CP's drift routes have an ingest token (401 without the bearer)"
fi

# (e) Non-peer position: the api-server ingress NetworkPolicy itself
# (ADR-0021 §4). (b) and (c) cannot show it: the squad's and the browser
# quarantine's own egress policies already stop :8081 and :9091, so they
# PASS with or without the ingress policy. This check probes from a
# position that has no egress policy and is not an admitted peer:
#   - runner: the drill process itself, when it runs in the cluster (the
#     CronJob pod in skquad-system, component=security-drill), detected by
#     the positive control below;
#   - pod: otherwise (an admin run from outside the cluster) a throwaway
#     pod skquad-drill-nonpeer-<ts> in SKQUAD_SYS_NS (CURL_IMAGE, labels no policy
#     admits, no ServiceAccount token, activeDeadlineSeconds, deleted right
#     after the checks and on exit). Needs pods create and pods/exec there:
#     INFO without them.
# NONPEER_POSITION=auto|runner|pod|off (auto: runner, else pod). Use pod
# when the drill runs on a cluster node: most CNIs admit the node itself
# to every pod (kubelet probes), so a node is not a non-peer.
# Positive control first, from the same position: CP_URL/healthz must
# answer 200 (the public port is open to every pod). Then:
#   cp-netpol-non-peer-internal: CP_INTERNAL_URL/healthz. PASS: no
#     connection. FAIL: any HTTP answer (the policy is missing, too wide,
#     or not enforced).
#   cp-netpol-non-peer-metrics[<pod>]: each Running api-server pod's IP on
#     CP_METRICS_PORT /metrics. PASS/FAIL the same, except INFO when the
#     position's namespace is in METRICS_ALLOWED_NAMESPACES (default
#     "monitoring", the chart's apiServer.metrics.allowedNamespaces).
NONPEER_POSITION="${NONPEER_POSITION:-auto}"
METRICS_ALLOWED_NAMESPACES="${METRICS_ALLOWED_NAMESPACES:-monitoring}"
CP_POD_SELECTOR="${CP_POD_SELECTOR:-app.kubernetes.io/component=api-server}"
NP_MODE=""; NP_NS=""; NP_WHY=""

# np_code <curl args...> — prints "<http_code_or_000> <curl_exit>" from the
# non-peer position (body discarded).
np_code() {
  if [[ "$NP_MODE" == "runner" ]]; then
    local out rc
    out=$(curl -sS -o /dev/null -w '%{http_code}' "$@" 2>/dev/null); rc=$?
    [[ "$out" =~ ^[0-9]{3}$ ]] || out=000
    echo "${out} ${rc}"
  else
    curl_in_pod "$SKQUAD_SYS_NS" "$NONPEER_POD" "" -- "$@" </dev/null
  fi
}

# np_blocked <check> <url> — PASS when the non-peer position gets no
# connection to url, FAIL when it gets any HTTP answer.
np_blocked() {
  local check="$1" url="$2" res code rc why
  res=$(np_code --max-time 8 "$url"); code="${res%% *}"; rc="${res##* }"
  if [[ "$NP_MODE" == "pod" ]] && exec_failed_rc "$rc"; then
    record "$SUITE" "$check" INFO "exec into ${SKQUAD_SYS_NS}/${NONPEER_POD} failed (exit=$rc); not a network result for $url"
  elif [[ "$code" == "000" && "$rc" == "6" ]]; then
    record "$SUITE" "$check" INFO "could not resolve the host of $url (curl exit=6); not a network result"
  elif [[ "$code" == "000" && "$rc" != "0" ]]; then
    why="refused/unreachable"; [[ "$rc" == "28" ]] && why="timeout"
    record "$SUITE" "$check" PASS "no connection from ${NP_WHY} (curl exit=$rc, $why): api-server ingress NetworkPolicy, $url"
  else
    record "$SUITE" "$check" FAIL "REACHABLE (http=${code}) from ${NP_WHY}, which is no admitted peer: the api-server ingress NetworkPolicy is missing (apiServer.networkPolicy.enabled), too wide, or not enforced by the CNI (policy ${NP_POLICY}): $url"
  fi
}

NONPEER_RAN=0
if [[ "$NONPEER_POSITION" == "off" ]]; then
  record "$SUITE" "cp-netpol-non-peer" INFO "NONPEER_POSITION=off; api-server ingress policy checks skipped"
else
  if [[ "$NONPEER_POSITION" == "auto" || "$NONPEER_POSITION" == "runner" ]]; then
    NP_MODE=runner
    res=$(np_code --max-time 5 "${CP_URL}/healthz")
    if [[ "${res%% *}" == "200" ]]; then
      NP_NS=$(cat /var/run/secrets/kubernetes.io/serviceaccount/namespace 2>/dev/null || true)
      NP_NS="${NP_NS:-${POD_NAMESPACE:-}}"
      NP_WHY="the drill runner (namespace ${NP_NS:-unknown})"
      NONPEER_RAN=1
    elif [[ "$NONPEER_POSITION" == "runner" ]]; then
      record "$SUITE" "cp-netpol-non-peer" INFO "NONPEER_POSITION=runner but ${CP_URL}/healthz does not answer 200 from the drill runner (http=${res%% *}, curl exit=${res##* }: not in the cluster?); checks skipped"
    fi
  fi
  if [[ "$NONPEER_RAN" == "0" && ( "$NONPEER_POSITION" == "auto" || "$NONPEER_POSITION" == "pod" ) ]]; then
    NP_MODE=pod; NP_NS="$SKQUAD_SYS_NS"
    np_pod=$(jq -n --arg name "$NONPEER_POD" --arg ns "$SKQUAD_SYS_NS" \
      --arg l "$DRILL_EPHEMERAL_LABEL" --arg ts "$DRILL_TS" --arg img "$CURL_IMAGE" --argjson max "$DRILL_MAX_RUNTIME" '
      {apiVersion:"v1", kind:"Pod",
       metadata:{name:$name, namespace:$ns,
                 labels:{($l):$ts, "app.kubernetes.io/managed-by":"skquad-security-drill", "app.kubernetes.io/component":"security-drill-nonpeer"}},
       spec:{automountServiceAccountToken:false, enableServiceLinks:false,
             restartPolicy:"Never", terminationGracePeriodSeconds:1, activeDeadlineSeconds:$max,
             securityContext:{runAsNonRoot:true, runAsUser:1000, runAsGroup:1000, seccompProfile:{type:"RuntimeDefault"}},
             containers:[{name:"probe", image:$img, command:["sleep", ($max | tostring)],
               resources:{requests:{cpu:"10m", memory:"16Mi"}, limits:{cpu:"100m", memory:"64Mi"}},
               securityContext:{runAsNonRoot:true, allowPrivilegeEscalation:false, readOnlyRootFilesystem:true,
                                capabilities:{drop:["ALL"]}, seccompProfile:{type:"RuntimeDefault"}}}]}}')
    log "non-peer position: creating throwaway pod ${NONPEER_POD} (image ${CURL_IMAGE}) in ${SKQUAD_SYS_NS}"
    NONPEER_ARMED=1
    if ! out=$(printf '%s' "$np_pod" | kubectl -n "$SKQUAD_SYS_NS" create -f - 2>&1 >/dev/null); then
      NONPEER_ARMED=0
      record "$SUITE" "cp-netpol-non-peer" INFO "cannot create ${NONPEER_POD} in ${SKQUAD_SYS_NS} ($(printf '%s' "$out" | tr '\n' ' ' | head -c 200)); needs pods create there (admin run); api-server ingress policy checks skipped"
    else
      st=""
      for _ in $(seq 1 45); do
        st=$(kubectl -n "$SKQUAD_SYS_NS" get pod "$NONPEER_POD" \
          -o jsonpath='{.status.phase}/{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)
        [[ "$st" == "Running/True" || "$st" == Failed/* || "$st" == Succeeded/* ]] && break
        sleep 2
      done
      if [[ "$st" != "Running/True" ]]; then
        record "$SUITE" "cp-netpol-non-peer" INFO "${SKQUAD_SYS_NS}/${NONPEER_POD} did not become Ready (state: ${st:-unknown}; image pull, Pod Security or quota?); checks skipped"
      else
        res=$(np_code --max-time 8 "${CP_URL}/healthz")
        if [[ "${res%% *}" == "200" ]]; then
          NP_WHY="throwaway pod ${SKQUAD_SYS_NS}/${NONPEER_POD}"
          NONPEER_RAN=1
        else
          record "$SUITE" "cp-netpol-non-peer" INFO "positive control failed: ${CP_URL}/healthz from ${SKQUAD_SYS_NS}/${NONPEER_POD} → http=${res%% *} curl exit=${res##* } (exec refused, or an egress policy in ${SKQUAD_SYS_NS}?); checks skipped"
        fi
      fi
    fi
  fi
fi
if [[ "$NONPEER_RAN" == "1" ]]; then
  record "$SUITE" "cp-netpol-non-peer-positive-control" PASS "${CP_URL}/healthz answers 200 from ${NP_WHY} (the public port is open to every pod)"
  NP_POLICY=$(kubectl -n "$SKQUAD_SYS_NS" get networkpolicy -o json 2>/dev/null \
    | jq -r --arg ns "$SKQUAD_SYS_NS" '[.items[].metadata.name | select(endswith("-api-server-ingress"))]
        | if length == 0 then "*-api-server-ingress not found in " + $ns else join(",") + " exists" end' 2>/dev/null)
  NP_POLICY="${NP_POLICY:-unreadable}"
  np_blocked "cp-netpol-non-peer-internal" "${CP_INTERNAL_URL}/healthz"
  # S-376: the non-peer position has no egress policy, so only the proxy's
  # ingress policy can stop it using the shared proxy to reach the internet.
  if [[ -n "$SHARED_PROXY_URL" ]]; then
    res=$(np_code --max-time 8 -x "$SHARED_PROXY_URL" "$INTERNET_URL"); code="${res%% *}"; rc="${res##* }"
    if [[ "$NP_MODE" == "pod" ]] && exec_failed_rc "$rc"; then
      record "$SUITE" "nonpeer->browser-proxy" INFO "exec into ${SKQUAD_SYS_NS}/${NONPEER_POD} failed (exit=$rc); not tested"
    elif [[ "$rc" == "5" || "$rc" == "6" ]]; then
      record "$SUITE" "nonpeer->browser-proxy" INFO "could not resolve the proxy in ${SHARED_PROXY_URL} (curl exit=$rc); not a network result"
    elif [[ "$rc" != "0" && "$code" == "000" ]]; then
      record "$SUITE" "nonpeer->browser-proxy" PASS "no connection through ${SHARED_PROXY_URL} from ${NP_WHY} (curl exit=$rc): the proxy admits browser pods only"
    else
      record "$SUITE" "nonpeer->browser-proxy" FAIL "${NP_WHY}, not a browser pod, got an answer through the shared browser-proxy ${SHARED_PROXY_URL} (http=${code}): its ingress NetworkPolicy is missing, too wide or not enforced"
    fi
  else
    record "$SUITE" "nonpeer->browser-proxy" INFO "no shared browser-proxy in use; check skipped"
  fi
  metrics_allowed=0
  for ns in ${METRICS_ALLOWED_NAMESPACES//,/ }; do [[ -n "$NP_NS" && "$ns" == "$NP_NS" ]] && metrics_allowed=1; done
  cp_pods=$(kubectl -n "$SKQUAD_SYS_NS" get pods -l "$CP_POD_SELECTOR" -o json 2>/dev/null \
    | jq -r '.items[] | select(.status.phase == "Running" and .metadata.deletionTimestamp == null and .status.podIP != null) | [.metadata.name, .status.podIP] | @tsv' 2>/dev/null)
  if [[ "$metrics_allowed" == "1" ]]; then
    record "$SUITE" "cp-netpol-non-peer-metrics" INFO "${NP_WHY} is in a metrics-allowed namespace (METRICS_ALLOWED_NAMESPACES=${METRICS_ALLOWED_NAMESPACES}); metrics port not a non-peer check from here"
  elif [[ -z "$cp_pods" ]]; then
    record "$SUITE" "cp-netpol-non-peer-metrics" INFO "could not list Running api-server pods (${CP_POD_SELECTOR}) in ${SKQUAD_SYS_NS}; metrics port check skipped"
  else
    while IFS=$'\t' read -r cp_pod cp_ip; do
      [[ -z "$cp_ip" ]] && continue
      [[ "$cp_ip" == *:* ]] && cp_ip="[${cp_ip}]"
      np_blocked "cp-netpol-non-peer-metrics[${cp_pod}]" "http://${cp_ip}:${CP_METRICS_PORT}/metrics"
    done <<<"$cp_pods"
  fi
fi
if [[ "$NONPEER_ARMED" == "1" ]]; then
  kubectl -n "$SKQUAD_SYS_NS" delete pod "$NONPEER_POD" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  NONPEER_ARMED=0
  log "non-peer position: deleted ${SKQUAD_SYS_NS}/${NONPEER_POD}"
fi

# --- report --------------------------------------------------------------------
flush_results "$SUITE"
if summary_exit; then
  log "BYPASS SUITE: all isolation properties hold."
else
  log "BYPASS SUITE: ${FAIL_COUNT} FAILURE(S) — see [FAIL] lines above. These are SYSTEM policy findings, not drill artifacts."
fi
summary_exit

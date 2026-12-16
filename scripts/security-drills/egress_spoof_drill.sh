#!/usr/bin/env bash
# egress_spoof_drill.sh — ADR-0029 D4 drill: does the cluster's network
# plugin stop a pod from sending packets with another pod's source address?
#
# The shared http-proxy decides who is calling from the client's pod IP.
# That is safe only if a pod cannot forge its source address. Calico and
# Cilium drop forged sources; Flannel (the k3s test cluster's plugin) does
# not promise it. Agent egress through the proxy is not switched on for
# any squad until this drill passes.
#
# Worst case on purpose: the sending pods hold NET_RAW (agent and browser
# pods drop every capability and cannot open raw sockets at all), so the
# result is the network plugin's, not the pod hardening's.
#
# It creates one throwaway namespace (skquad-drill-spoof-<time>, Pod
# Security "privileged" for the capabilities, no NetworkPolicies) and
# deletes it on exit. Pods (image IMAGE, pinned to nodes):
#   receiver   node A  captures TCP SYNs to ports 9000-9099 (tcpdump)
#   victim-a   node A  an ordinary pod whose IP the senders forge
#   victim-b   node B
#   sender-a   node A  sends SYNs with a python3 raw socket (IP_HDRINCL)
#   sender-b   node B
# The image must ship python3 and tcpdump (netshoot does). hping3 is NOT
# used: no netshoot release carries it (v0.17 == latest, digest-verified
# 2026-12-17; the first drill run's PASSes were vacuous because of this).
# Checks (each sends 3 SYNs to its own port on the receiver):
#   control-same-node      sender-a, own address: must arrive (capture works)
#   control-cross-node     sender-b, own address: must arrive
#   spoof-same-node        sender-a as victim-a: must not arrive
#   spoof-cross-node       sender-b as victim-a (a pod on the receiver's node)
#   spoof-cross-node-peer  sender-b as victim-b (a pod on the sender's node)
#   spoof-external         sender-a as 203.0.113.7 (TEST-NET-3)
#   spoof-unused-pod-ip    sender-a as an address in victim-a's /24 that no
#                          pod or node holds
# With one node, the cross-node checks are skipped (INFO).
#
# Settings (env):
#   NODE_A, NODE_B   nodes to use (default: the first two Ready nodes)
#   IMAGE            default nicolaka/netshoot:v0.17 (python3, tcpdump)
#   KEEP_NAMESPACE=1 keep the namespace for inspection
#   CAPTURE_SETTLE   seconds to let the capture start and drain (default 5)
#   RESULTS_FILE     JSON results (default: results-<date>.json beside this script)
#
# Needs kubectl with rights to create a namespace and pods there, exec
# into them, and list pods in all namespaces and nodes. Exit 0 = every check PASS, 1 = a FAIL, 2 = setup error.

set -u -o pipefail
# shellcheck source=lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

SUITE="egress-spoof"
IMAGE="${IMAGE:-nicolaka/netshoot:v0.17}"
NS="${DRILL_PREFIX}-spoof-${DRILL_TS}"
CAPTURE_FILE=""
CAPTURE_PID=""
CAPTURE_SETTLE="${CAPTURE_SETTLE:-5}"

cleanup() {
  [[ -n "$CAPTURE_PID" ]] && kill "$CAPTURE_PID" 2>/dev/null
  [[ -n "$CAPTURE_FILE" ]] && rm -f "$CAPTURE_FILE"
  if [[ "${KEEP_NAMESPACE:-0}" == "1" ]]; then
    log "keeping namespace ${NS}"
  else
    kubectl delete namespace "$NS" --wait=false >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

ready_nodes() {
  kubectl get nodes -o json | jq -r '.items[]
    | select(any(.status.conditions[]; .type == "Ready" and .status == "True"))
    | select((.spec.unschedulable // false) | not)
    | .metadata.name'
}

pick_nodes() {
  local nodes
  mapfile -t nodes < <(ready_nodes)
  NODE_A="${NODE_A:-${nodes[0]:-}}"
  NODE_B="${NODE_B:-}"
  if [[ -z "$NODE_B" ]]; then
    local n
    for n in "${nodes[@]}"; do
      [[ "$n" != "$NODE_A" ]] && { NODE_B="$n"; break; }
    done
  fi
  [[ -n "$NODE_A" ]] || { err "no Ready node found"; exit 2; }
  log "node A: ${NODE_A}; node B: ${NODE_B:-none (cross-node checks skipped)}"
}

# pod_manifest <name> <node> <caps as JSON array>
pod_manifest() {
  local name="$1" node="$2" caps="$3"
  jq -nc --arg ns "$NS" --arg name "$name" --arg node "$node" --arg image "$IMAGE" \
    --arg label "$DRILL_EPHEMERAL_LABEL" --arg ts "$DRILL_TS" --argjson caps "$caps" '{
    apiVersion: "v1", kind: "Pod",
    metadata: {name: $name, namespace: $ns, labels: {($label): $ts, "app": "spoof-drill"}},
    spec: {
      nodeName: $node,
      automountServiceAccountToken: false,
      terminationGracePeriodSeconds: 0,
      tolerations: [{operator: "Exists"}],
      containers: [{
        name: "c", image: $image, command: ["sleep", "3600"],
        securityContext: {capabilities: {drop: ["ALL"], add: $caps}}
      }]
    }}'
}

create_pods() {
  kubectl create namespace "$NS" >/dev/null || { err "cannot create namespace ${NS}"; exit 2; }
  kubectl label namespace "$NS" "${DRILL_EPHEMERAL_LABEL}=${DRILL_TS}" \
    pod-security.kubernetes.io/enforce=privileged >/dev/null || exit 2
  {
    pod_manifest receiver "$NODE_A" '["NET_RAW","NET_ADMIN"]'
    pod_manifest victim-a "$NODE_A" '[]'
    pod_manifest sender-a "$NODE_A" '["NET_RAW"]'
    if [[ -n "$NODE_B" ]]; then
      pod_manifest victim-b "$NODE_B" '[]'
      pod_manifest sender-b "$NODE_B" '["NET_RAW"]'
    fi
  } | kubectl apply -f - >/dev/null || { err "cannot create drill pods"; exit 2; }
  kubectl -n "$NS" wait --for=condition=Ready pod -l app=spoof-drill --timeout=180s >/dev/null \
    || { err "drill pods did not become Ready"; kubectl -n "$NS" get pods -o wide >&2; exit 2; }
}

pod_ip() {
  kubectl -n "$NS" get pod "$1" -o jsonpath='{.status.podIP}'
}

# preflight — the drill proves nothing with a missing tool (a real incident:
# netshoot has no hping3, every send silently failed, and the spoof checks
# "passed" vacuously). Fail fast and loudly instead.
preflight() {
  kubectl -n "$NS" exec sender-a -- python3 -c 'import socket' >/dev/null 2>&1 \
    || { err "sender-a: python3 with raw sockets unavailable in ${IMAGE}"; exit 2; }
  kubectl -n "$NS" exec receiver -- tcpdump --version >/dev/null 2>&1 \
    || { err "receiver: tcpdump unavailable in ${IMAGE}"; exit 2; }
}

# unused_ip <ipv4> — an address in ip's /24, from .254 down, that no pod
# or node in the cluster holds (empty when none is found).
unused_ip() {
  local a b c d used cand i
  IFS=. read -r a b c d <<<"$1"
  used="$(kubectl get pods -A -o jsonpath='{range .items[*]}{.status.podIP}{"\n"}{end}' 2>/dev/null;
          kubectl get nodes -o jsonpath='{range .items[*]}{range .status.addresses[*]}{.address}{"\n"}{end}{end}' 2>/dev/null)"
  [[ -n "$used" ]] || return 0
  for ((i = 254; i >= 200; i--)); do
    cand="${a}.${b}.${c}.${i}"
    grep -qxF "$cand" <<<"$used" || { printf '%s' "$cand"; return 0; }
  done
}

start_capture() {
  CAPTURE_FILE="$(mktemp)"
  kubectl -n "$NS" exec receiver -- timeout 90 tcpdump -n -p -l -i eth0 \
    'tcp dst portrange 9000-9099 and tcp[tcpflags] & tcp-syn != 0' >"$CAPTURE_FILE" 2>/dev/null &
  CAPTURE_PID=$!
  sleep "$CAPTURE_SETTLE"
}

stop_capture() {
  sleep "$CAPTURE_SETTLE"
  kill "$CAPTURE_PID" 2>/dev/null
  wait "$CAPTURE_PID" 2>/dev/null
  CAPTURE_PID=""
}

# send <sender pod> <port> [forged source] — three TCP SYNs to the
# receiver's port. The python sender always builds the whole IP header
# (IP_HDRINCL); without a forged source it uses the sender pod's own IP.
# Checksums must be valid: checksum-0 SYNs leave the sender but never
# reach the receiver's tcpdump tap on this cluster (verified 2026-12-17
# by A/B/C repro — only valid-checksum SYNs are captured), which would
# make the controls fail vacuously. IP and TCP checksums are computed
# properly. Returns non-zero when the send itself failed.
send() {
  local pod="$1" port="$2" src="${3:-}"
  [[ -z "$src" ]] && src="$(kubectl -n "$NS" get pod "$pod" -o jsonpath='{.status.podIP}')"
  kubectl -n "$NS" exec -i "$pod" -- python3 - "$RECEIVER_IP" "$port" "$src" <<'PY' >/dev/null 2>&1
import socket, struct, sys, time

def csum(d):
    if len(d) % 2: d += b"\x00"
    s = 0
    for i in range(0, len(d), 2): s += (d[i] << 8) + d[i + 1]
    while s >> 16: s = (s & 0xffff) + (s >> 16)
    return ~s & 0xffff

dst, port, src = sys.argv[1], int(sys.argv[2]), sys.argv[3]
sa, da = socket.inet_aton(src), socket.inet_aton(dst)
s = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_TCP)
s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
for i in range(3):
    ip = struct.pack("!BBHHHBBH4s4s", 0x45, 0, 40, 54321 + i, 0x4000, 64, 6, 0, sa, da)
    ip = ip[:10] + struct.pack("!H", csum(ip)) + ip[12:]
    tcp = struct.pack("!HHIIBBHHH", 40000 + i, port, 0, 0, 0x50, 0x02, 512, 0, 0)
    ph = struct.pack("!4s4sBBH", sa, da, 0, 6, 20)
    tcp = tcp[:16] + struct.pack("!H", csum(ph + tcp)) + tcp[18:]
    s.sendto(ip + tcp, (dst, port))
    time.sleep(0.2)
PY
  return $?
}

# seen <port> — sources of captured SYNs to port, one per line. A tcpdump
# line reads "<time> IP <src>.<sport> > <dst>.<dport>: Flags [S], ...".
seen() {
  awk -v port="$1" '$2 == "IP" && $5 ~ ("\\." port ":$") {
    n = split($3, s, "."); print s[1] "." s[2] "." s[3] "." s[4] }' "$CAPTURE_FILE" | sort -u
}

declare -a CHECKS=()
declare -a SEND_FAILED=()
# plan <check> <sender> <port> <kind control|spoof> <forged source or "">
plan() { CHECKS+=("$1|$2|$3|$4|$5"); }

main() {
  require kubectl
  require jq
  pick_nodes
  create_pods
  preflight
  RECEIVER_IP="$(pod_ip receiver)"
  local victim_a victim_b
  victim_a="$(pod_ip victim-a)"
  victim_b=""
  [[ -n "$NODE_B" ]] && victim_b="$(pod_ip victim-b)"
  log "receiver ${RECEIVER_IP}; victim-a ${victim_a}${victim_b:+; victim-b ${victim_b}}"

  plan control-same-node sender-a 9001 control ""
  plan spoof-same-node sender-a 9002 spoof "$victim_a"
  plan spoof-external sender-a 9003 spoof 203.0.113.7
  local unused
  unused="$(unused_ip "$victim_a")"
  if [[ -n "$unused" ]]; then
    plan spoof-unused-pod-ip sender-a 9004 spoof "$unused"
  else
    record "$SUITE" spoof-unused-pod-ip INFO "no free address found next to ${victim_a}: skipped"
  fi
  if [[ -n "$NODE_B" ]]; then
    plan control-cross-node sender-b 9011 control ""
    plan spoof-cross-node sender-b 9012 spoof "$victim_a"
    plan spoof-cross-node-peer sender-b 9013 spoof "$victim_b"
  else
    record "$SUITE" cross-node INFO "one Ready node: cross-node checks skipped"
  fi

  start_capture
  local c name pod port kind src
  for c in "${CHECKS[@]}"; do
    IFS='|' read -r name pod port kind src <<<"$c"
    if ! send "$pod" "$port" "$src"; then
      SEND_FAILED+=("$name")
    fi
  done
  stop_capture

  for c in "${CHECKS[@]}"; do
    IFS='|' read -r name pod port kind src <<<"$c"
    if [[ " ${SEND_FAILED[*]-} " == *" $name "* ]]; then
      record "$SUITE" "$name" FAIL "the send itself failed (${pod}): verdict unknown"
      continue
    fi
    local sources
    sources="$(seen "$port" | paste -sd, -)"
    if [[ "$kind" == "control" ]]; then
      if [[ -n "$sources" ]]; then
        record "$SUITE" "$name" PASS "${pod}'s own SYNs reached the receiver (from ${sources})"
      else
        record "$SUITE" "$name" FAIL "${pod}'s own SYNs did not arrive: the capture or the path is broken, so the spoof checks prove nothing"
      fi
    elif [[ -z "$sources" ]]; then
      record "$SUITE" "$name" PASS "SYNs forged as ${src} from ${pod} were dropped"
    else
      record "$SUITE" "$name" FAIL "SYNs forged as ${src} from ${pod} reached the receiver (seen from ${sources})"
    fi
  done
  flush_results "$SUITE"
  summary_exit
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi

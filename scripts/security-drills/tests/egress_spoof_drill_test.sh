#!/usr/bin/env bash
# egress_spoof_drill_test.sh: offline tests for egress_spoof_drill.sh. A stub
# kubectl on PATH plays the cluster: it reports nodes and pod IPs, and its
# "tcpdump" prints the SYNs the scenario says arrived. Needs bash and jq.
#
# Scenarios: the plugin drops forged sources (exit 0, every check PASS); it
# lets one through (exit 1, that check FAIL); the capture sees nothing
# (the controls FAIL); the send itself fails (every check FAIL — never a
# vacuous PASS); one node (cross-node checks skipped, INFO).
set -u -o pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DRILL="${HERE}/../egress_spoof_drill.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/bin"

# Pod IPs: receiver 10.42.0.10, victim-a 10.42.0.11, sender-a 10.42.0.12
# (node a); victim-b 10.42.1.21, sender-b 10.42.1.22 (node b).
cat > "$WORK/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
args="$*"
ip_of() {
  case "$1" in
    receiver) echo 10.42.0.10 ;; victim-a) echo 10.42.0.11 ;; sender-a) echo 10.42.0.12 ;;
    victim-b) echo 10.42.1.21 ;; sender-b) echo 10.42.1.22 ;;
  esac
}
syn() { printf '12:00:00.000000 IP %s.40000 > 10.42.0.10.%s: Flags [S], seq 1, win 512, length 0\n' "$1" "$2"; }
case "$args" in
  "get nodes -o json")
    if [[ "${NODES:-2}" == 1 ]]; then names='["node-a"]'; else names='["node-a","node-b"]'; fi
    jq -nc --argjson n "$names" '{items: [$n[] | {metadata: {name: .}, spec: {},
      status: {conditions: [{type: "Ready", status: "True"}]}}]}' ;;
  "get pods -A -o jsonpath="*) printf '10.42.0.%s\n' 10 11 12 254; printf '10.42.1.%s\n' 21 22 ;;
  "get nodes -o jsonpath="*) printf '192.168.1.%s\n' 10 11 ;;
  "create namespace "*|"label namespace "*) : ;;
  "apply -f -") cat >/dev/null ;;
  *" wait --for=condition=Ready "*) : ;;
  *" get pod "*" -o jsonpath={.status.podIP}") ip_of "$5" ;;
  *" exec receiver -- tcpdump --version"*) : ;;
  *" exec sender-a -- python3 -c "*) : ;;
  *" exec receiver -- timeout "*)
    case "${SCENARIO:-dropped}" in
      dropped) syn 10.42.0.12 9001; syn 10.42.1.22 9011 ;;
      leaky)   syn 10.42.0.12 9001; syn 10.42.1.22 9011; syn 10.42.0.11 9002 ;;
      blind)   : ;;
    esac ;;
  *" exec -i sender-"*" -- python3 "*)
    [[ "${SCENARIO:-}" == broken-send ]] && { cat >/dev/null; exit 1; }
    cat >/dev/null ;;
  "delete namespace "*) : ;;
  *) echo "stub kubectl: unexpected: $args" >&2; exit 1 ;;
esac
STUB
chmod +x "$WORK/bin/kubectl"

fails=0
check() {
  local name="$1" cond="$2"
  if eval "$cond"; then echo "ok   $name"; else echo "FAIL $name"; fails=$((fails + 1)); fi
}

run() {
  out="$WORK/out.txt"
  RESULTS_FILE="$WORK/results.json" CAPTURE_SETTLE=0 PATH="$WORK/bin:$PATH" \
    "$@" bash "$DRILL" >"$out" 2>&1
  rc=$?
}

run env SCENARIO=dropped
check "dropped: exit 0" '[[ $rc -eq 0 ]]'
check "dropped: 7 PASS" '[[ $(grep -c "^PASS" "$out") -eq 7 ]]'
check "dropped: spoof-cross-node PASS" 'grep -q "^PASS .*spoof-cross-node —" "$out"'
check "dropped: pod IPs resolved" 'grep -q "receiver 10.42.0.10; victim-a 10.42.0.11; victim-b 10.42.1.21" "$out"'
check "dropped: forged sources named" 'grep -q "forged as 10.42.0.11 from sender-a" "$out" && grep -q "forged as 10.42.1.21 from sender-b" "$out"'
check "dropped: the unused address is no pod's" 'grep -q "spoof-unused-pod-ip — SYNs forged as 10.42.0.253 from sender-a" "$out"'

run env SCENARIO=leaky
check "leaky: exit 1" '[[ $rc -eq 1 ]]'
check "leaky: spoof-same-node FAIL names the source" 'grep -q "^FAIL .*spoof-same-node — .*seen from 10.42.0.11" "$out"'
check "leaky: other spoofs PASS" '[[ $(grep -c "^FAIL" "$out") -eq 1 ]]'

run env SCENARIO=blind
check "blind: exit 1" '[[ $rc -eq 1 ]]'
check "blind: both controls FAIL" '[[ $(grep -c "^FAIL .*control-" "$out") -eq 2 ]]'

run env SCENARIO=broken-send
check "broken-send: exit 1" '[[ $rc -eq 1 ]]'
check "broken-send: no vacuous PASS" '[[ $(grep -c "^PASS" "$out") -eq 0 ]]'
check "broken-send: failed sends named" '[[ $(grep -c "send itself failed" "$out") -eq 7 ]]'

run env SCENARIO=dropped NODES=1
check "one node: exit 0" '[[ $rc -eq 0 ]]'
check "one node: cross-node INFO" 'grep -q "^INFO .*cross-node" "$out"'
check "one node: 4 PASS" '[[ $(grep -c "^PASS" "$out") -eq 4 ]]'

if [[ $fails -gt 0 ]]; then
  echo "--- last output"; cat "$out"
  exit 1
fi
echo "all egress_spoof_drill checks passed"

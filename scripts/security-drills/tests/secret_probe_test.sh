#!/usr/bin/env bash
# secret_probe_test.sh: offline tests for secret_probe.sh. A stub kubectl
# on PATH serves fixture objects, so no cluster is needed. Needs bash and jq.
#
# Covers the mounted-file path rule: a secret-ish env NAME may hold a
# literal value only when the name ends in _PATH/_FILE/_DIR and the value is
# a plain absolute path inside one of the same container's volumeMounts.
set -u -o pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROBE="${HERE}/../secret_probe.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/bin"

# Stub kubectl: answers from $FIX (a directory of fixture files).
cat > "$WORK/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
args="$*"
case "$args" in
  *"get deploy skquad-operator -o json"*) [[ -f "$FIX/operator.json" ]] && cat "$FIX/operator.json" && exit 0; exit 1 ;;
  *"get pods -A -l skquad.io/agent-id"*) [[ -f "$FIX/agent-pods.txt" ]] && cat "$FIX/agent-pods.txt"; exit 0 ;;
  *"get pod agent-pod -o json"*) cat "$FIX/agent-pod.json"; exit 0 ;;
  *"get deployments -l skquad.io/browser-mode=per-agent -o json"*) [[ -f "$FIX/deps.json" ]] && cat "$FIX/deps.json" || echo '{"items":[]}'; exit 0 ;;
  *"get deployments -l skquad.io/browser-mode=per-agent -o name"*) exit 0 ;;
  *"get pods -l skquad.io/browser-mode=per-agent -o name"*) exit 0 ;;
  *"get pods -o jsonpath"*) exit 0 ;;
  *) echo "stub kubectl: unexpected: $args" >&2; exit 1 ;;
esac
STUB
chmod +x "$WORK/bin/kubectl"

PASSES=0; FAILS=0
# agent_pod <env-json-array> <volumeMounts-json-array> [volumes-json-array]
# Default volumes: "credentials" is a Secret volume, as the operator makes it.
SECVOL='[{"name":"credentials","secret":{"secretName":"agent-a1-vk"}}]'
agent_pod() {
  jq -n --argjson env "$1" --argjson vm "$2" --argjson vols "${3:-$SECVOL}" \
    '{metadata:{name:"agent-pod",labels:{"skquad.io/agent-id":"a1"}},
      spec:{volumes:$vols,containers:[{name:"runtime",env:$env,volumeMounts:$vm}]}}'
}
# expect <name> <want exit 0|1> [FAIL detail substring] — runs the probe
# against $FIX. With a substring, the run must also have recorded a FAIL
# whose detail contains it, so a FAIL for another reason does not pass.
expect() {
  local name="$1" want="$2" reason="${3:-}" got out ok=1
  rm -f "$WORK/results.json"
  # A malformed fixture would make the probe see nothing and pass: refuse it.
  local f
  for f in "$FIX"/*.json; do
    [[ -e "$f" ]] || continue
    jq -e . "$f" >/dev/null 2>&1 || { FAILS=$((FAILS + 1)); echo "FAIL - $name (malformed fixture $(basename "$f"))"; return; }
  done
  out=$(PATH="$WORK/bin:$PATH" FIX="$FIX" RESULTS_FILE="$WORK/results.json" bash "$PROBE" 2>&1); got=$?
  [[ "$got" == "$want" ]] || ok=0
  if [[ -n "$reason" ]] && ! jq -e --arg r "$reason" \
      '[.["secret-probe"].checks[] | select(.status=="FAIL") | .detail | contains($r)] | any' \
      "$WORK/results.json" >/dev/null 2>&1; then ok=0; out+=$'\n(no FAIL detail containing: '"$reason"')'; fi
  if [[ "$ok" == 1 ]]; then PASSES=$((PASSES + 1)); echo "ok   - $name";
  else FAILS=$((FAILS + 1)); echo "FAIL - $name (exit $got, want $want)"; printf '%s\n' "$out" | sed 's/^/       /'; fi
}
new_fix() { FIX="$WORK/fix-$1"; mkdir -p "$FIX"; echo "squad-x/agent-pod" > "$FIX/agent-pods.txt"; }

CRED='[{"name":"credentials","mountPath":"/var/run/skquad/credentials"}]'

new_fix inside
agent_pod '[{"name":"SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH","value":"/var/run/skquad/credentials/llm-gateway"}]' "$CRED" > "$FIX/agent-pod.json"
expect "path inside the container's own mount passes" 0

new_fix mountroot
agent_pod '[{"name":"API_SECRET_DIR","value":"/var/run/skquad/credentials"}]' "$CRED" > "$FIX/agent-pod.json"
expect "the mount path itself passes" 0

new_fix outside
agent_pod '[{"name":"SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH","value":"/etc/llm-gateway"}]' "$CRED" > "$FIX/agent-pod.json"
expect "path outside every mount fails" 1 "runtime/SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH(literal:nonempty)"

new_fix nomount
agent_pod '[{"name":"SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH","value":"/var/run/skquad/credentials/llm-gateway"}]' '[]' > "$FIX/agent-pod.json"
expect "path with no volumeMounts fails" 1 "runtime/SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH(literal:nonempty)"

new_fix notapath
agent_pod '[{"name":"API_KEY_PATH","value":"sk-live-abc123"}]' "$CRED" > "$FIX/agent-pod.json"
expect "_PATH name with a non-path value fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix dotdot
agent_pod '[{"name":"API_KEY_PATH","value":"/var/run/skquad/credentials/../../../etc/k"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a .. segment fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix prefix
agent_pod '[{"name":"API_KEY_PATH","value":"/var/run/skquad/credentials-evil/k"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a sibling directory sharing the mount's prefix fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix nosuffix
agent_pod '[{"name":"API_KEY","value":"/var/run/skquad/credentials/k"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a secret-ish name without _PATH/_FILE/_DIR fails even with a path value" 1 "runtime/API_KEY(literal:nonempty)"

new_fix spaces
agent_pod '[{"name":"API_TOKEN_FILE","value":"/var/run/skquad/credentials/a b"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a path with characters outside [A-Za-z0-9._/-] fails" 1 "runtime/API_TOKEN_FILE(literal:nonempty)"

new_fix othercontainer
jq -n --argjson cred "$CRED" --argjson vols "$SECVOL" '{metadata:{name:"agent-pod"},spec:{volumes:$vols,containers:[
  {name:"runtime",env:[{name:"API_KEY_PATH",value:"/var/run/skquad/credentials/k"}],volumeMounts:[]},
  {name:"side",env:[],volumeMounts:$cred}]}}' > "$FIX/agent-pod.json"
expect "a mount in a different container does not count" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix initc
jq -n --argjson cred "$CRED" --argjson vols "$SECVOL" '{metadata:{name:"agent-pod"},spec:{volumes:$vols,
  initContainers:[{name:"init",env:[{name:"API_KEY_PATH",value:"/var/run/skquad/credentials/k"}],volumeMounts:$cred}],
  containers:[{name:"runtime",env:[],volumeMounts:[]}]}}' > "$FIX/agent-pod.json"
expect "init container: path inside its own mount passes" 0

# Only Secret-backed mounts count (Sherlock's #450 review): a path into a
# workspace PVC, an emptyDir or a ConfigMap is not "where a secret is mounted".
new_fix pvc
agent_pod '[{"name":"API_KEY_PATH","value":"/workspace/k"}]' '[{"name":"ws","mountPath":"/workspace"}]' '[{"name":"ws","persistentVolumeClaim":{"claimName":"ws"}}]' > "$FIX/agent-pod.json"
expect "a path into a PVC mount fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix emptydir
agent_pod '[{"name":"API_KEY_PATH","value":"/tmp/x/k"}]' '[{"name":"scratch","mountPath":"/tmp/x"}]' '[{"name":"scratch","emptyDir":{}}]' > "$FIX/agent-pod.json"
expect "a path into an emptyDir mount fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix cm
agent_pod '[{"name":"API_KEY_PATH","value":"/etc/cfg/k"}]' '[{"name":"cfg","mountPath":"/etc/cfg"}]' '[{"name":"cfg","configMap":{"name":"c"}}]' > "$FIX/agent-pod.json"
expect "a path into a ConfigMap mount fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

new_fix projected
agent_pod '[{"name":"API_KEY_PATH","value":"/var/run/p/k"}]' '[{"name":"p","mountPath":"/var/run/p"}]' '[{"name":"p","projected":{"sources":[{"configMap":{"name":"c"}},{"secret":{"name":"s"}}]}}]' > "$FIX/agent-pod.json"
expect "a path into a projected volume with a secret source passes" 0

new_fix projectednosecret
agent_pod '[{"name":"API_KEY_PATH","value":"/var/run/p/k"}]' '[{"name":"p","mountPath":"/var/run/p"}]' '[{"name":"p","projected":{"sources":[{"configMap":{"name":"c"}}]}}]' > "$FIX/agent-pod.json"
expect "a path into a projected volume without a secret source fails" 1 "runtime/API_KEY_PATH(literal:nonempty)"

# Per-agent browser Deployment template (S-375 §7): the same rule applies to
# other containers' env in the template.
DEPVOL='[{"name":"cfg","secret":{"secretName":"proxy-cfg"}}]'
dep_fix() {
  local vols="${3:-$DEPVOL}"
  new_fix "$1"; : > "$FIX/agent-pods.txt"
  jq -n '{spec:{template:{spec:{containers:[{name:"op",env:[{name:"SKQUAD_BROWSER_PER_AGENT",value:"true"}]}]}}}}' > "$FIX/operator.json"
  jq -n --argjson env "$2" --argjson vols "$vols" '{items:[{metadata:{name:"browser-a1",labels:{"skquad.io/browser-agent-id":"a1"}},
    spec:{template:{metadata:{labels:{"skquad.io/browser-agent-id":"a1"}},spec:{volumes:$vols,
      containers:[
        {name:"browser-service",env:[{name:"BROWSER_INTERNAL_TOKEN",valueFrom:{secretKeyRef:{name:"browser-a1",key:"token"}}}]},
        {name:"proxy",env:$env,volumeMounts:[{name:"cfg",mountPath:"/etc/proxy"}]}]}}}}]}' > "$FIX/deps.json"
}
# A browser template may mount no Secret but its own token, so a path into
# a Secret mount is not an inline secret but the mount itself still FAILs.
dep_fix depin '[{"name":"PROXY_KEY_FILE","value":"/etc/proxy/key.pem"}]'
expect "template: path into a Secret mount is not flagged, the Secret volume is" 1 "volume/cfg(secret proxy-cfg)"
dep_fix depinclean '[{"name":"PROXY_KEY_FILE","value":"/etc/proxy/key.pem"}]' '[{"name":"cfg","configMap":{"name":"proxy-cfg"}}]'
expect "template: the same path into a ConfigMap mount is an inline secret-ish value" 1 "proxy/PROXY_KEY_FILE(literal:nonempty)"
dep_fix depnone '[{"name":"PROXY_PORT","value":"3128"}]' '[]'
expect "template: no secrets at all passes" 0
dep_fix depout '[{"name":"PROXY_KEY_FILE","value":"/tmp/key.pem"}]'
expect "template: path outside the mount fails" 1 "proxy/PROXY_KEY_FILE(literal:nonempty)"
dep_fix deplit '[{"name":"PROXY_KEY","value":"hunter2"}]'
expect "template: inline secret-ish value still fails" 1 "proxy/PROXY_KEY(literal:nonempty)"

echo "secret_probe_test: ${PASSES} passed, ${FAILS} failed"
[[ "$FAILS" -eq 0 ]]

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
# agent_pod <env-json-array> <volumeMounts-json-array>
agent_pod() {
  jq -n --argjson env "$1" --argjson vm "$2" \
    '{metadata:{name:"agent-pod",labels:{"skquad.io/agent-id":"a1"}},
      spec:{containers:[{name:"runtime",env:$env,volumeMounts:$vm}]}}'
}
# expect <name> <want exit 0|1> — runs the probe against $FIX.
expect() {
  local name="$1" want="$2" got out
  out=$(PATH="$WORK/bin:$PATH" FIX="$FIX" RESULTS_FILE="$WORK/results.json" bash "$PROBE" 2>&1); got=$?
  if [[ "$got" == "$want" ]]; then PASSES=$((PASSES + 1)); echo "ok   - $name";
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
expect "path outside every mount fails" 1

new_fix nomount
agent_pod '[{"name":"SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH","value":"/var/run/skquad/credentials/llm-gateway"}]' '[]' > "$FIX/agent-pod.json"
expect "path with no volumeMounts fails" 1

new_fix notapath
agent_pod '[{"name":"API_KEY_PATH","value":"sk-live-abc123"}]' "$CRED" > "$FIX/agent-pod.json"
expect "_PATH name with a non-path value fails" 1

new_fix dotdot
agent_pod '[{"name":"API_KEY_PATH","value":"/var/run/skquad/credentials/../../../etc/k"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a .. segment fails" 1

new_fix prefix
agent_pod '[{"name":"API_KEY_PATH","value":"/var/run/skquad/credentials-evil/k"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a sibling directory sharing the mount's prefix fails" 1

new_fix nosuffix
agent_pod '[{"name":"API_KEY","value":"/var/run/skquad/credentials/k"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a secret-ish name without _PATH/_FILE/_DIR fails even with a path value" 1

new_fix spaces
agent_pod '[{"name":"API_TOKEN_FILE","value":"/var/run/skquad/credentials/a b"}]' "$CRED" > "$FIX/agent-pod.json"
expect "a path with characters outside [A-Za-z0-9._/-] fails" 1

new_fix othercontainer
jq -n --argjson cred "$CRED" '{metadata:{name:"agent-pod"},spec:{containers:[
  {name:"runtime",env:[{name:"API_KEY_PATH",value:"/var/run/skquad/credentials/k"}],volumeMounts:[]},
  {name:"side",env:[],volumeMounts:$cred}]}}' > "$FIX/agent-pod.json"
expect "a mount in a different container does not count" 1

new_fix initc
jq -n --argjson cred "$CRED" '{metadata:{name:"agent-pod"},spec:{
  initContainers:[{name:"init",env:[{name:"API_KEY_PATH",value:"/var/run/skquad/credentials/k"}],volumeMounts:$cred}],
  containers:[{name:"runtime",env:[],volumeMounts:[]}]}}' > "$FIX/agent-pod.json"
expect "init container: path inside its own mount passes" 0

# Per-agent browser Deployment template (S-375 §7): the same rule applies to
# other containers' env in the template.
dep_fix() {
  new_fix "$1"; : > "$FIX/agent-pods.txt"
  jq -n '{spec:{template:{spec:{containers:[{name:"op",env:[{name:"SKQUAD_BROWSER_PER_AGENT",value:"true"}]}]}}}}' > "$FIX/operator.json"
  jq -n --argjson env "$2" '{items:[{metadata:{name:"browser-a1",labels:{"skquad.io/browser-agent-id":"a1"}},
    spec:{template:{metadata:{labels:{"skquad.io/browser-agent-id":"a1"}},spec:{
      containers:[
        {name:"browser-service",env:[{name:"BROWSER_INTERNAL_TOKEN",valueFrom:{secretKeyRef:{name:"browser-a1",key:"token"}}}]},
        {name:"proxy",env:$env,volumeMounts:[{name:"cfg",mountPath:"/etc/proxy"}]}]}}}}]}' > "$FIX/deps.json"
}
dep_fix depin '[{"name":"PROXY_KEY_FILE","value":"/etc/proxy/key.pem"}]'
expect "template: path inside the container's mount passes" 0
dep_fix depout '[{"name":"PROXY_KEY_FILE","value":"/tmp/key.pem"}]'
expect "template: path outside the mount fails" 1
dep_fix deplit '[{"name":"PROXY_KEY","value":"hunter2"}]'
expect "template: inline secret-ish value still fails" 1

echo "secret_probe_test: ${PASSES} passed, ${FAILS} failed"
[[ "$FAILS" -eq 0 ]]

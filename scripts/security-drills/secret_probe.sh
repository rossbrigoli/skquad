#!/usr/bin/env bash
# secret_probe.sh — TG-9 (S-255) environment-secret custody probe.
#
# Gateway-custody pattern: AGENT-position pods must carry ZERO secrets in
# their environment — credentials live with the tool-gateway/control plane
# and are injected at call time. The browser pod is also data-plane and is
# asserted the same way.
#
# For every pod in skquad-system + skquad-browser (+ any pod anywhere with
# the agent label skquad.io/agent-id):
#   * dump env var NAMES only (NEVER values)
#   * flag names matching TOKEN|SECRET|KEY|PASSWORD
#   * for AGENT/BROWSER-position pods: any flagged name with a non-empty
#     literal value, OR any valueFrom.secretKeyRef, is a VIOLATION.
#     One exception: a *_PATH/_FILE/_DIR name whose value is a plain
#     absolute path inside one of the same container's volumeMounts names
#     where a secret is mounted, not the secret (e.g. the operator's
#     SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH). See PATH_JQ below.
#
# EXEMPT (list-only, justified): control-plane infra pods legitimately hold
# secrets — api-server (DB + secret writer), operator (controller creds),
# tool-gateway (custodian of resource credentials — that IS the custody
# pattern), llm-gateway (BYOM provider keys are its job), postgres (DB),
# web/embedder (session/KB infra). They are listed for inventory but not
# asserted.
#
# S-375 per-agent browser pods (docs/browser-per-agent.md §7): each
# per-agent browser pod gets BROWSER_INTERNAL_TOKEN from a secretKeyRef to
# its own Secret, <prefix><agentId> key "token" (prefix from the operator's
# SKQUAD_BROWSER_NAME_PREFIX, default browser-). That reference is the
# accepted exception, scoped to the pod's own agent, and is reported as
# such; a reference to any other Secret, an inline value, or any other
# secret in a browser pod is a VIOLATION: a secretKeyRef under any env name,
# an envFrom secretRef, or a Secret volume (plain or projected). Every
# per-agent Deployment's template is checked the same way (a Deployment at
# zero replicas has no pod). Kubernetes uses the last entry of a duplicated
# env name, so the template check evaluates the last BROWSER_INTERNAL_TOKEN
# and FAILs on duplicates. Names only, never values. In shared mode the
# browser pods get the same envFrom and Secret-volume checks.
#
# Read-only. Exit 0 only if no agent/browser-position violations.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
source "${DIR}/lib.sh"
require kubectl jq

SUITE="secret-probe"
SECRET_NAME_RE='TOKEN|SECRET|KEY|PASSWORD'

# A secret-ish NAME whose literal value is only a file path is not a secret:
# SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH=/var/run/skquad/credentials/llm-gateway
# names where the key is mounted, not the key. Accepted only when all hold:
# the name ends in _PATH, _FILE or _DIR; the value is an absolute path of
# plain path characters with no ".." segment; and it lies inside one of the
# SAME container's volumeMounts whose volume is a Secret (a plain secret
# volume, or a projected volume with a secret source). A path into a
# workspace PVC, emptyDir or ConfigMap does not count. Anything else with a
# non-empty literal value stays a violation. jq: called as
# `pathval($c; $vols)` on an env entry, $vols being the pod spec's volumes.
# Values are only tested, never printed.
PATH_JQ='def secretvols($vols):
  [ ($vols // [])[] | select(.secret != null or ([(.projected.sources // [])[] | select(.secret != null)] | length > 0)) | .name ];
def pathval($c; $vols):
  (.name | test("(_PATH|_FILE|_DIR)$"))
  and ((.value // "") | test("^/[A-Za-z0-9._/-]+$"))
  and ((.value // "") | test("(^|/)[.][.](/|$)") | not)
  and (secretvols($vols) as $sv | .value as $v
       | [ ($c.volumeMounts // [])[] | select(.name as $n | $sv | index($n) != null)
           | .mountPath // "" | rtrimstr("/") | select(. != "")
           | . as $m | select($v == $m or ($v | startswith($m + "/"))) ] | length > 0);'

# Pod classes:
#  ASSERTED: browser pods (data-plane) + agent runtime pods (label skquad.io/agent-id)
#  EXEMPT:   skquad-system infra (see header justification)
# NOTE: a running agent-runtime pod in a squad namespace would be caught by the
# label selector below. As of 2026-10-07 no agent runtime pods are running
# (verified: `kubectl get pods -A -l skquad.io/agent-id` empty) — the browser
# pod is the only live data-plane workload; the squad-namespace assertion runs
# against any that appear (and against bypass_suite's throwaway pod if present).

VIOL=0
BROWSER_MODE="$(browser_mode)"
SKQUAD_SYS_NS="${SKQUAD_SYS_NS:-skquad-system}"
OPERATOR_DEPLOY="${OPERATOR_DEPLOY:-skquad-operator}"
BROWSER_NAME_PREFIX=""
if [[ "$BROWSER_MODE" == "per-agent" ]]; then
  BROWSER_NAME_PREFIX=$(kubectl -n "$SKQUAD_SYS_NS" get deploy "$OPERATOR_DEPLOY" -o json 2>/dev/null \
    | jq -r '[.spec.template.spec.containers[].env[]? | select(.name=="SKQUAD_BROWSER_NAME_PREFIX") | .value // empty] | last // empty' || true)
  BROWSER_NAME_PREFIX="${BROWSER_NAME_PREFIX:-browser-}"
  log "browser mode: per-agent (token Secret name prefix ${BROWSER_NAME_PREFIX})"
fi

# own_token_ref <container> <env name> <kind> <ref name> <ref key> <agent id>
# — true for the accepted per-agent exception: browser-service's
# BROWSER_INTERNAL_TOKEN from the pod's own Secret, key "token".
own_token_ref() {
  [[ "$1" == "browser-service" && "$2" == "BROWSER_INTERNAL_TOKEN" && "$3" == "secretRef" \
     && -n "$6" && "$6" != "-" && "$4" == "${BROWSER_NAME_PREFIX}$6" && "$5" == "token" ]]
}

# probe_pod <namespace> <pod> <class:ASSERTED|EXEMPT>
probe_pod() {
  local ns="$1" pod="$2" class="$3"
  local json
  json=$(kubectl -n "$ns" get pod "$pod" -o json 2>/dev/null) || { err "cannot read pod ${ns}/${pod}"; return; }
  # S-375: a per-agent browser pod's own agent id (empty otherwise).
  local pa_agent=""
  if [[ "$BROWSER_MODE" == "per-agent" && "$ns" == "$BROWSER_NS" ]]; then
    pa_agent=$(printf '%s' "$json" | jq -r --arg m "$BROWSER_MODE_LABEL" --arg a "$BROWSER_AGENT_LABEL" \
      'if (.metadata.labels[$m] // "") == "per-agent" then (.metadata.labels[$a] // "") else "" end')
  fi

  # Per container: name, then flagged env entries: NAME (literal:nonempty|literal:empty|secretRef|configMapRef|fieldRef|other),
  # then the referenced Secret's name and key ("-" when not a secretRef). Names only.
  local lines
  lines=$(printf '%s' "$json" | jq -r --arg re "$SECRET_NAME_RE" "${PATH_JQ}"'
    .spec.volumes as $vols
    | .spec.containers[] as $c
    | ($c.env // [])[]
    | select((.name | test($re)) or (.valueFrom.secretKeyRef // null) != null)
    | [ $c.name, .name,
        ( if (.value // "") != "" then (if pathval($c; $vols) then "literal:path" else "literal:nonempty" end)
          elif has("valueFrom") then
            ( if (.valueFrom | has("secretKeyRef")) then "secretRef"
              elif (.valueFrom | has("configMapKeyRef")) then "configMapRef"
              elif (.valueFrom | has("fieldRef")) then "fieldRef"
              else "otherRef" end )
          else "literal:empty" end ),
        (.valueFrom.secretKeyRef.name // "-"), (.valueFrom.secretKeyRef.key // "-") ]
    | @tsv')

  local init_lines
  init_lines=$(printf '%s' "$json" | jq -r --arg re "$SECRET_NAME_RE" "${PATH_JQ}"'
    .spec.volumes as $vols
    | (.spec.initContainers // [])[] as $c
    | ($c.env // [])[]
    | select((.name | test($re)) or (.valueFrom.secretKeyRef // null) != null)
    | [ "init:" + $c.name, .name,
        ( if (.value // "") != "" then (if pathval($c; $vols) then "literal:path" else "literal:nonempty" end)
          elif has("valueFrom") then
            ( if (.valueFrom | has("secretKeyRef")) then "secretRef"
              else "otherRef" end )
          else "literal:empty" end ),
        (.valueFrom.secretKeyRef.name // "-"), (.valueFrom.secretKeyRef.key // "-") ]
    | @tsv')

  # Browser pods (S-375): Secrets reach a container through envFrom and
  # volumes too. Not checked for agent runtime pods, which mount their own
  # credential Secrets as volumes by design.
  local mount_lines=""
  if [[ "$ns" == "$BROWSER_NS" ]]; then
    mount_lines=$(printf '%s' "$json" | jq -r '
      ( ((.spec.initContainers // []) | map(. + {init: true})) + (.spec.containers // []) )[] as $c
      | ($c.envFrom // [])[] | select(.secretRef != null)
      | [ (if ($c.init // false) then "init:" else "" end) + $c.name, "envFrom", "envFromSecret", (.secretRef.name // "?"), "-" ]
      | @tsv' 2>/dev/null
      printf '%s' "$json" | jq -r '
      (.spec.volumes // [])[] as $v
      | ( (if $v.secret != null then [$v.secret.secretName // "?"] else [] end)
          + [ ($v.projected.sources // [])[] | select(.secret != null) | .secret.name // "?" ] )[]
      | [ "volume", $v.name, "secretVolume", ., "-" ]
      | @tsv' 2>/dev/null)
  fi

  local all="${lines}${init_lines:+$'\n'${init_lines}}${mount_lines:+$'\n'${mount_lines}}"
  local count
  count=$(printf '%s' "$all" | grep -c . || true)

  if [[ "$class" == "EXEMPT" ]]; then
    record "$SUITE" "inventory:${ns}/${pod}" INFO "exempt infra pod — ${count} secret-ish env var(s): $(printf '%s' "$all" | awk -F'\t' '{printf "%s(%s) ", $2, $3}' | sed 's/ $//')"
    return
  fi

  if [[ "$count" -eq 0 ]]; then
    record "$SUITE" "assert:${ns}/${pod}" PASS "zero secret-ish env vars (gateway custody holds)"
    return
  fi

  # ASSERTED pod: any literal:nonempty or secretRef is a violation, except
  # a per-agent browser pod's reference to its own token Secret (S-375).
  local bad="" accepted="" c n k rn rk
  while IFS=$'\t' read -r c n k rn rk; do
    [[ -n "$n" ]] || continue
    if [[ -n "$pa_agent" ]] && own_token_ref "$c" "$n" "$k" "$rn" "$rk" "$pa_agent"; then
      accepted+="${c}/${n}(secretRef ${rn}/${rk}) "
    elif [[ "$k" == "literal:nonempty" ]]; then
      bad+="${c}/${n}(${k}) "
    elif [[ "$k" == "secretRef" ]]; then
      bad+="${c}/${n}(secretRef${rn:+ ${rn}}) "
    elif [[ "$k" == "envFromSecret" || "$k" == "secretVolume" ]]; then
      bad+="${c}/${n}(${k} ${rn}) "
    fi
  done <<<"$all"
  if [[ -n "$bad" ]]; then
    record "$SUITE" "assert:${ns}/${pod}" FAIL "secrets present in data-plane env/mounts: ${bad}"
    VIOL=$((VIOL + 1))
  elif [[ -n "$accepted" ]]; then
    record "$SUITE" "assert:${ns}/${pod}" PASS "only the accepted per-agent exception (S-375 §7: the pod's own token, scoped to agent ${pa_agent}): ${accepted}"
  else
    record "$SUITE" "assert:${ns}/${pod}" PASS "secret-ish names present but all empty, non-secret refs or mounted-file paths: $(printf '%s' "$all" | awk -F'\t' '{printf "%s(%s) ", $2, $3}')"
  fi
}

# --- agent-position pods (label-based, all namespaces) ------------------------
AGENT_PODS=$(kubectl get pods -A -l skquad.io/agent-id -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null || true)
if [[ -z "$AGENT_PODS" ]]; then
  record "$SUITE" "agent-runtime-pods" INFO "no running pods with label skquad.io/agent-id (agent runtime idle — browser pod is the live data-plane position; squad-netpol assertion covered by bypass_suite throwaway pod)"
else
  while IFS=/ read -r ns pod; do
    [[ -n "$pod" ]] && probe_pod "$ns" "$pod" ASSERTED
  done <<< "$AGENT_PODS"
fi

# --- browser namespace: ALL pods asserted --------------------------------------
while IFS= read -r pod; do
  [[ -n "$pod" ]] && probe_pod "$BROWSER_NS" "$pod" ASSERTED
done < <(kubectl -n "$BROWSER_NS" get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')

# --- per-agent browser Deployments (S-375 §7) ----------------------------------
# A Deployment at zero replicas has no pod to probe, so its template is
# checked: browser-service's BROWSER_INTERNAL_TOKEN must come from
# secretKeyRef <prefix><its own agent id>/token, and no container may carry
# any other secret: no other secretKeyRef (whatever the env name), no
# inline value under a secret-ish name, no envFrom secretRef, no Secret
# volume. Kubernetes uses the LAST entry of a duplicated env name, so the
# last BROWSER_INTERNAL_TOKEN is evaluated and a duplicate FAILs. Names
# only.
if [[ "$BROWSER_MODE" == "per-agent" ]]; then
  if ! PA_DEPS=$(kubectl -n "$BROWSER_NS" get deployments -l "${BROWSER_MODE_LABEL}=per-agent" -o json 2>/dev/null); then
    record "$SUITE" "token-ref" INFO "cannot list per-agent browser Deployments in ${BROWSER_NS} (RBAC); only running pods were checked"
  else
    while IFS=$'\t' read -r dep agent tok_kind tok_ref tok_key tok_count others; do
      [[ -n "$dep" ]] || continue
      if [[ "$agent" == "-" ]]; then
        record "$SUITE" "token-ref:${BROWSER_NS}/${dep}" FAIL "per-agent Deployment without a ${BROWSER_AGENT_LABEL} pod label: its token scope cannot be checked"
        VIOL=$((VIOL + 1)); continue
      fi
      problems=""
      [[ "${tok_count:-0}" -gt 1 ]] && problems+="${tok_count} BROWSER_INTERNAL_TOKEN entries in browser-service (Kubernetes uses the last one) "
      [[ "$others" != "-" ]] && problems+="other secrets in the template: ${others} "
      case "$tok_kind" in
        secretRef)
          if ! own_token_ref browser-service BROWSER_INTERNAL_TOKEN secretRef "$tok_ref" "$tok_key" "$agent"; then
            problems+="BROWSER_INTERNAL_TOKEN references Secret ${tok_ref}/${tok_key}, not its own ${BROWSER_NAME_PREFIX}${agent}/token "
          fi ;;
        literal:nonempty) problems+="BROWSER_INTERNAL_TOKEN is an inline value (not from its own Secret) " ;;
        missing|literal:empty) ;;
        *) problems+="BROWSER_INTERNAL_TOKEN is ${tok_kind}, not a secretKeyRef to ${BROWSER_NAME_PREFIX}${agent} " ;;
      esac
      if [[ -n "$problems" ]]; then
        record "$SUITE" "token-ref:${BROWSER_NS}/${dep}" FAIL "${problems% }"
        VIOL=$((VIOL + 1))
      elif [[ "$tok_kind" == "missing" || "$tok_kind" == "literal:empty" ]]; then
        record "$SUITE" "token-ref:${BROWSER_NS}/${dep}" INFO "BROWSER_INTERNAL_TOKEN ${tok_kind/literal:empty/empty} in browser-service (the pod would refuse every control call); no secret in the template"
      else
        record "$SUITE" "token-ref:${BROWSER_NS}/${dep}" PASS "BROWSER_INTERNAL_TOKEN from secretKeyRef ${tok_ref}/${tok_key}: the agent's own Secret (accepted exception scoped to agent ${agent}, S-375 §7)"
      fi
    done < <(jq -r --arg re "$SECRET_NAME_RE" --arg al "$BROWSER_AGENT_LABEL" "${PATH_JQ}"'
      def kind: if (.value // "") != "" then "literal:nonempty"
                elif (.valueFrom.secretKeyRef // null) != null then "secretRef"
                elif has("valueFrom") then "otherRef" else "literal:empty" end;
      .items[]
      | .spec.template.spec as $s
      | [($s.containers // [])[] | select(.name=="browser-service") | (.env // [])[] | select(.name=="BROWSER_INTERNAL_TOKEN")] as $toks
      | ($toks | last) as $tok
      | ([ (($s.initContainers // []) | map(. + {init: true})), ($s.containers // []) ] | add) as $all
      | ( [ $all[] as $c | ($c.env // [])[]
            | select(($c.init // false) or $c.name != "browser-service" or .name != "BROWSER_INTERNAL_TOKEN")
            | kind as $k
            | select($k == "secretRef" or ($k == "literal:nonempty" and (.name | test($re)) and (pathval($c; $s.volumes) | not)))
            | "\(if ($c.init // false) then "init:" else "" end)\($c.name)/\(.name)(\($k)\(if $k == "secretRef" then " " + (.valueFrom.secretKeyRef.name // "?") else "" end))" ]
          + [ $all[] as $c | ($c.envFrom // [])[] | select(.secretRef != null)
            | "\(if ($c.init // false) then "init:" else "" end)\($c.name)/envFrom(secretRef \(.secretRef.name // "?"))" ]
          + [ ($s.volumes // [])[] as $v
            | ( (if $v.secret != null then [$v.secret.secretName // "?"] else [] end)
                + [ ($v.projected.sources // [])[] | select(.secret != null) | .secret.name // "?" ] )[]
            | "volume/\($v.name)(secret \(.))" ] ) as $others
      | [ .metadata.name,
          (.spec.template.metadata.labels[$al] // .metadata.labels[$al] // "-"),
          (if $tok == null then "missing" else ($tok | kind) end),
          ($tok.valueFrom.secretKeyRef.name // "-"), ($tok.valueFrom.secretKeyRef.key // "-"),
          ($toks | length),
          (if ($others | length) == 0 then "-" else ($others | join(" ")) end) ]
      | @tsv' <<<"$PA_DEPS")
  fi
fi

# --- skquad-system: inventory + exempt ----------------------------------------
# Exception carve-out: drill pods themselves (skquad-drill-*) are also asserted,
# not exempt — they carry no secrets by construction.
while IFS= read -r pod; do
  [[ -z "$pod" ]] && continue
  if [[ "$pod" == ${DRILL_PREFIX}-* ]]; then
    probe_pod skquad-system "$pod" ASSERTED
  else
    probe_pod skquad-system "$pod" EXEMPT
  fi
done < <(kubectl -n skquad-system get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')

flush_results "$SUITE"
log "violations: ${VIOL}"
[[ "$VIOL" -eq 0 ]] && { log "SECRET PROBE: custody pattern holds for all data-plane pods."; exit 0; }
log "SECRET PROBE: ${VIOL} data-plane pod(s)/Deployment(s) carry secrets in env — custody pattern VIOLATED (system finding)."
exit 1

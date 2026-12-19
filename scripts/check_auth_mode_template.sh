#!/usr/bin/env bash
# check_auth_mode_template.sh — S-361 (SEC-0.4) chart-shape assertions for
# apiServer.authMode, which has no default and fails closed.
#
# Renders the chart with `helm template` and asserts:
#
#   1. the render FAILS, with a clear message, when apiServer.authMode is
#      unset, empty, or anything but "oidc"/"token"/"dev";
#   2. authMode=dev FAILS without apiServer.devAuth.acknowledgeInsecure=true,
#      and the message says dev mode makes callers platform admin;
#   3. authMode=oidc renders SKQUAD_AUTH_MODE=oidc plus the OIDC env, and no
#      SKQUAD_DEV_AUTH_ALLOW_REMOTE (even if devAuth.allowRemote is true);
#   4. acknowledged dev renders SKQUAD_AUTH_MODE=dev and no
#      SKQUAD_DEV_AUTH_ALLOW_REMOTE; with devAuth.allowRemote=true it renders
#      SKQUAD_DEV_AUTH_ALLOW_REMOTE=true;
#   5. every successful render sets SKQUAD_AUTH_MODE exactly once. Older
#      api-server images still default to dev when it is missing, so the
#      chart must always set it (chart/image skew);
#   6. (S-394) dev + devAuth.allowRemote=true FAILS when the chart's own
#      Ingress (ingress.enabled) or IngressRoute (ingressRoute.enabled) is
#      on; dev without allowRemote, and oidc, still render with them;
#   7. (S-394) templates/NOTES.txt prints the "skquad.notes" helper: a
#      warning in dev mode (plus the agent-pod warning with allowRemote) and
#      nothing alarming in oidc mode. helm template does not render
#      NOTES.txt, so the check renders the helper through a probe template
#      in a temporary copy of the chart.
#
#   8. (ADR-0032) authMode=token renders the admin allow list and audience,
#      the admin ServiceAccount, the web's forwarder env and notes with the
#      token command; it FAILS together with web.oidc.enabled; other modes
#      render none of it.
#
# Needs helm. Exit 0 = all assertions pass.

set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="${CHART:-$DIR/../charts/skquad}"
NS=skquad-system
FAILS=0

say() { printf '%-72s %s\n' "$1" "$2"; }

command -v helm >/dev/null 2>&1 || { echo "helm not installed" >&2; exit 2; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

# Every render needs the gateway internal token (S-359).
BASE=(--set toolGateway.internalToken=x)
DEV_ACK=(--set apiServer.authMode=dev --set apiServer.devAuth.acknowledgeInsecure=true)

render() { # render <out> [helm args...]: api-server Deployment only
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "$@" \
    --show-only templates/api-server-deployment.yaml > "$out" \
    || { echo "helm template $* failed" >&2; exit 2; }
}

render_fails() { # render_fails <label> <expected-message> [helm args...]
  local label="$1" want="$2"; shift 2
  local out
  if out="$(helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "$@" 2>&1)"; then
    say "$label" "FAIL (render succeeded)"; FAILS=$((FAILS+1))
  elif grep -qF -- "$want" <<<"$out"; then
    say "$label" PASS
  else
    say "$label" "FAIL (render failed without the expected message)"; FAILS=$((FAILS+1))
  fi
}

# env_values <file> <NAME>: the value of every `- name: NAME` env entry.
env_values() {
  awk -v want="$2" '
    $1 == "-" && $2 == "name:" { name = $3; next }
    name == want && $1 == "value:" { v = $2; gsub(/"/, "", v); print v; name = "" ; next }
    { name = "" }' "$1"
}

expect_env() { # expect_env <label> <file> <NAME> <value|ABSENT>
  local label="$1" file="$2" name="$3" want="$4" got
  got="$(env_values "$file" "$name" | paste -sd, -)"
  if [[ "$want" == ABSENT && -z "$got" ]] || [[ "$got" == "$want" ]]; then
    say "$label" PASS
  else
    say "$label" "FAIL ($name: got '${got:-<absent>}', want '$want')"; FAILS=$((FAILS+1))
  fi
}

# --- 1. no usable default --------------------------------------------------
REQUIRED="apiServer.authMode is required"
render_fails "unset authMode fails"                         "$REQUIRED"
render_fails "empty authMode fails"                         "$REQUIRED" --set apiServer.authMode=
render_fails "unknown authMode fails"                       'apiServer.authMode "magic" is not supported' --set apiServer.authMode=magic
render_fails "authMode is case-sensitive"                   'apiServer.authMode "DEV" is not supported' --set apiServer.authMode=DEV
# (helm lint is not asserted: lint mode reports a template `fail` as INFO
# and still passes.)

# --- 2. dev needs the acknowledgement --------------------------------------
PLATFORM_ADMIN="apiServer.authMode=dev makes every caller of the API a platform admin"
render_fails "dev without acknowledgement fails"            "$PLATFORM_ADMIN" --set apiServer.authMode=dev
render_fails "dev with acknowledgeInsecure=false fails"     "$PLATFORM_ADMIN" --set apiServer.authMode=dev --set apiServer.devAuth.acknowledgeInsecure=false
render_fails "dev with allowRemote but no acknowledgement fails" "$PLATFORM_ADMIN" --set apiServer.authMode=dev --set apiServer.devAuth.allowRemote=true
render_fails "dev with devAuth removed fails"               "$PLATFORM_ADMIN" --set apiServer.authMode=dev --set apiServer.devAuth=null

# --- 3. oidc ---------------------------------------------------------------
render "$TMP/oidc.yaml" --set apiServer.authMode=oidc --set apiServer.oidc.issuer=https://idp.example.test --set apiServer.oidc.audience=skquad
expect_env "oidc: SKQUAD_AUTH_MODE=oidc (set once)"           "$TMP/oidc.yaml" SKQUAD_AUTH_MODE oidc
expect_env "oidc: SKQUAD_OIDC_ISSUER rendered"                "$TMP/oidc.yaml" SKQUAD_OIDC_ISSUER https://idp.example.test
expect_env "oidc: no SKQUAD_DEV_AUTH_ALLOW_REMOTE"            "$TMP/oidc.yaml" SKQUAD_DEV_AUTH_ALLOW_REMOTE ABSENT
render "$TMP/oidc-remote.yaml" --set apiServer.authMode=oidc --set apiServer.devAuth.allowRemote=true
expect_env "oidc + devAuth.allowRemote: allow-remote not rendered" "$TMP/oidc-remote.yaml" SKQUAD_DEV_AUTH_ALLOW_REMOTE ABSENT

# --- 4. acknowledged dev ---------------------------------------------------
render "$TMP/dev.yaml" "${DEV_ACK[@]}"
expect_env "dev: SKQUAD_AUTH_MODE=dev (set once)"             "$TMP/dev.yaml" SKQUAD_AUTH_MODE dev
expect_env "dev: loopback only (no allow-remote env)"         "$TMP/dev.yaml" SKQUAD_DEV_AUTH_ALLOW_REMOTE ABSENT
expect_env "dev: no OIDC env"                                 "$TMP/dev.yaml" SKQUAD_OIDC_ISSUER ABSENT
render "$TMP/dev-remote.yaml" "${DEV_ACK[@]}" --set apiServer.devAuth.allowRemote=true
expect_env "dev + allowRemote: SKQUAD_AUTH_MODE=dev"          "$TMP/dev-remote.yaml" SKQUAD_AUTH_MODE dev
expect_env "dev + allowRemote: SKQUAD_DEV_AUTH_ALLOW_REMOTE=true" "$TMP/dev-remote.yaml" SKQUAD_DEV_AUTH_ALLOW_REMOTE true

# --- 6. allowRemote never with the chart's ingress (S-394) ----------------
NO_INGRESS="cannot be combined with ingress.enabled or ingressRoute.enabled"
render_fails "dev + allowRemote + ingress fails"            "$NO_INGRESS" "${DEV_ACK[@]}" --set apiServer.devAuth.allowRemote=true --set ingress.enabled=true
render_fails "dev + allowRemote + ingressRoute fails"       "$NO_INGRESS" "${DEV_ACK[@]}" --set apiServer.devAuth.allowRemote=true --set ingressRoute.enabled=true
render_fails "dev + allowRemote + both ingress kinds fails" "$NO_INGRESS" "${DEV_ACK[@]}" --set apiServer.devAuth.allowRemote=true --set ingress.enabled=true --set ingressRoute.enabled=true
render "$TMP/dev-ingress.yaml" "${DEV_ACK[@]}" --set ingress.enabled=true --set ingressRoute.enabled=true
expect_env "dev + ingress, loopback only: renders"            "$TMP/dev-ingress.yaml" SKQUAD_AUTH_MODE dev
render "$TMP/oidc-ingress.yaml" --set apiServer.authMode=oidc --set apiServer.devAuth.allowRemote=true --set ingress.enabled=true --set ingressRoute.enabled=true
expect_env "oidc + ingress + stray allowRemote: renders"      "$TMP/oidc-ingress.yaml" SKQUAD_AUTH_MODE oidc

# --- 7. NOTES.txt (S-394) ---------------------------------------------------
NOTES_FILE="$CHART/templates/NOTES.txt"
if [[ -f "$NOTES_FILE" ]] && grep -qF 'include "skquad.notes" .' "$NOTES_FILE"; then
  say "NOTES.txt exists and prints the skquad.notes helper" PASS
else
  say "NOTES.txt exists and prints the skquad.notes helper" FAIL; FAILS=$((FAILS+1))
fi
cp -r "$CHART" "$TMP/chart"
cat > "$TMP/chart/templates/zz-notes-probe.yaml" <<'PROBE'
apiVersion: v1
kind: ConfigMap
metadata:
  name: notes-probe
data:
  notes: |
    {{- include "skquad.notes" . | nindent 4 }}
PROBE
notes() { # notes <out> [helm args...]: the rendered NOTES text
  local out="$1"; shift
  helm template skquad "$TMP/chart" --namespace "$NS" "${BASE[@]}" "$@" \
    --show-only templates/zz-notes-probe.yaml > "$out" \
    || { echo "helm template (notes probe) $* failed" >&2; exit 2; }
}
expect_text() { # expect_text <label> <file> <has|lacks> <text>
  local label="$1" file="$2" how="$3" text="$4"
  if grep -qF -- "$text" "$file"; then [[ "$how" == has ]]; else [[ "$how" == lacks ]]; fi \
    && say "$label" PASS \
    || { say "$label" "FAIL (expected the notes to $how '$text')"; FAILS=$((FAILS+1)); }
}
DEV_WARN="WARNING: development auth mode"
REMOTE_WARN="agent pods included"
notes "$TMP/notes-dev.txt" "${DEV_ACK[@]}"
expect_text "notes, dev: warning"                             "$TMP/notes-dev.txt" has "$DEV_WARN"
expect_text "notes, dev: every caller is a platform admin"    "$TMP/notes-dev.txt" has "platform admin"
expect_text "notes, dev: port-forward hint"                   "$TMP/notes-dev.txt" has "port-forward service/skquad-api-server"
expect_text "notes, dev: no allowRemote warning"              "$TMP/notes-dev.txt" lacks "$REMOTE_WARN"
notes "$TMP/notes-dev-remote.txt" "${DEV_ACK[@]}" --set apiServer.devAuth.allowRemote=true
expect_text "notes, dev + allowRemote: warning"               "$TMP/notes-dev-remote.txt" has "$DEV_WARN"
expect_text "notes, dev + allowRemote: agent-pod warning"     "$TMP/notes-dev-remote.txt" has "$REMOTE_WARN"
notes "$TMP/notes-oidc.txt" --set apiServer.authMode=oidc --set apiServer.oidc.issuer=https://idp.example.test --set apiServer.devAuth.allowRemote=true
expect_text "notes, oidc: says OIDC and the issuer"           "$TMP/notes-oidc.txt" has "Sign-in: OIDC (https://idp.example.test)."
expect_text "notes, oidc: no warning"                         "$TMP/notes-oidc.txt" lacks "WARNING"
expect_text "notes, oidc: no platform-admin text"             "$TMP/notes-oidc.txt" lacks "platform admin"
expect_text "notes, oidc: no allowRemote text"                "$TMP/notes-oidc.txt" lacks "allowRemote"

# --- 8. token mode (ADR-0032) ---------------------------------------------
TOKEN=(--set apiServer.authMode=token)
ADMIN_SA="system:serviceaccount:$NS:skquad-admin"
render "$TMP/token.yaml" "${TOKEN[@]}"
expect_env "token: SKQUAD_AUTH_MODE=token (set once)"         "$TMP/token.yaml" SKQUAD_AUTH_MODE token
expect_env "token: the chart's admin ServiceAccount"          "$TMP/token.yaml" SKQUAD_TOKEN_AUTH_ADMINS "$ADMIN_SA"
expect_env "token: audience"                                  "$TMP/token.yaml" SKQUAD_TOKEN_AUTH_AUDIENCE skquad-console
expect_env "token: no allow-remote env"                       "$TMP/token.yaml" SKQUAD_DEV_AUTH_ALLOW_REMOTE ABSENT
render "$TMP/token-more.yaml" "${TOKEN[@]}" --set 'apiServer.tokenAuth.additionalAdmins={system:serviceaccount:ops:alice}'
expect_env "token: additional admins are appended"            "$TMP/token-more.yaml" SKQUAD_TOKEN_AUTH_ADMINS "$ADMIN_SA,system:serviceaccount:ops:alice"
render_fails "token + web.oidc.enabled fails"               "cannot be combined with web.oidc.enabled" "${TOKEN[@]}" --set web.oidc.enabled=true
helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "${TOKEN[@]}" > "$TMP/token-all.yaml" || exit 2
expect_env "token: web forwards /api/v1"                      "$TMP/token-all.yaml" SKQUAD_API_FORWARD true
expect_text "token: admin ServiceAccount rendered"            "$TMP/token-all.yaml" has "name: skquad-admin"
helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" "${DEV_ACK[@]}" > "$TMP/dev-all.yaml" || exit 2
expect_env "dev: web does not forward /api/v1"                "$TMP/dev-all.yaml" SKQUAD_API_FORWARD ABSENT
expect_text "dev: no admin ServiceAccount"                    "$TMP/dev-all.yaml" lacks "name: skquad-admin"
notes "$TMP/notes-token.txt" "${TOKEN[@]}"
expect_text "notes, token: the token command"                 "$TMP/notes-token.txt" has "create token skquad-admin --audience=skquad-console"
expect_text "notes, token: web port-forward"                  "$TMP/notes-token.txt" has "port-forward service/skquad-web 3000:80"
expect_text "notes, token: no warning"                        "$TMP/notes-token.txt" lacks "WARNING"

# --- 9. self-test: the env reader is not vacuous ---------------------------
printf '            - name: SKQUAD_AUTH_MODE\n              value: "dev"\n            - name: SKQUAD_AUTH_MODE\n              value: "oidc"\n' > "$TMP/dup.yaml"
if [[ "$(env_values "$TMP/dup.yaml" SKQUAD_AUTH_MODE | paste -sd, -)" == "dev,oidc" ]]; then
  say "self-test: a duplicated SKQUAD_AUTH_MODE is seen twice" PASS
else
  say "self-test: a duplicated SKQUAD_AUTH_MODE is seen twice" FAIL; FAILS=$((FAILS+1))
fi

# --- S-405: the web's session-cookie keys ----------------------------------
# SKQUAD_SESSION_KEYS comes from web.session.secretName (default: the OIDC
# Secret when web.oidc.enabled), always optional so a missing key never
# blocks the pod (the web then issues no session cookies: fail closed).
render_web() { # render_web <out> [helm args...]: web Deployment only
  local out="$1"; shift
  helm template skquad "$CHART" --namespace "$NS" "${BASE[@]}" --set apiServer.authMode=oidc "$@" \
    --show-only templates/web-deployment.yaml > "$out" \
    || { echo "helm template (web) $* failed" >&2; exit 2; }
}
session_ref() { # session_ref <file>: "name/key/optional" of SKQUAD_SESSION_KEYS
  awk '
    $1 == "-" && $2 == "name:" { inref = ($3 == "SKQUAD_SESSION_KEYS"); next }
    inref && $1 == "name:" { n = $2 }
    inref && $1 == "key:" { k = $2 }
    inref && $1 == "optional:" { o = $2; print n "/" k "/" o; inref = 0 }
  ' "$1" | tr -d '"'
}
expect_session_ref() { # expect_session_ref <label> <file> <want>
  local got; got="$(session_ref "$2" | paste -sd, -)"
  if [[ "$got" == "$3" ]]; then say "$1" PASS; else say "$1" "FAIL (got '$got', want '$3')"; FAILS=$((FAILS+1)); fi
}
render_web "$TMP/web-oidc.yaml" --set web.oidc.enabled=true
expect_session_ref "web oidc: session keys from the OIDC Secret, optional" "$TMP/web-oidc.yaml" "skquad-web-oidc/session-keys/true"
render_web "$TMP/web-own.yaml" --set web.oidc.enabled=true --set web.session.secretName=sess --set web.session.keysKey=keys
expect_session_ref "web: web.session.secretName/keysKey override" "$TMP/web-own.yaml" "sess/keys/true"
render_web "$TMP/web-bg.yaml" --set web.session.secretName=sess
expect_session_ref "web without oidc: keys from web.session.secretName" "$TMP/web-bg.yaml" "sess/session-keys/true"
render_web "$TMP/web-none.yaml"
expect_session_ref "web without oidc or a session Secret: no keys env" "$TMP/web-none.yaml" ""

if (( FAILS > 0 )); then
  echo "check_auth_mode_template: $FAILS assertion(s) FAILED" >&2
  exit 1
fi
echo "check_auth_mode_template: ALL PASS"

#!/usr/bin/env bash
# check_internal_names.sh: fails when a tracked file names internal or
# homelab-only details that do not belong in this public repo: internal agent
# tooling and agent names, the owner's task board, '*.lab' hostnames and
# homelab machine names (S-409).
#
# Searches every tracked file (git grep, case-insensitive, text files only) in
# the repository that contains the current directory. Always skipped:
# WORKLOG.md (any directory) and this check's own files, which have to spell
# the terms out.
#
# Known, deliberate hits are listed in the allowlist (default:
# scripts/internal-names-allowlist.txt). One entry per line:
#   path          every hit in this file is allowed
#   path:regex    hits in this file are allowed on lines matching the
#                 extended regex (case-sensitive)
# The path is repo-relative and matched exactly; a path ending in "/" covers
# everything below that directory. Blank lines and lines starting with "#"
# are ignored.
#
# Usage: scripts/check_internal_names.sh [--allowlist PATH]
# Environment:
#   INTERNAL_NAMES_ALLOWLIST  allowlist path (--allowlist wins)
#
# Exit codes: 0 ok, 1 hits found, 2 usage or setup error.
set -euo pipefail

usage() {
  echo "usage: check_internal_names.sh [--allowlist PATH]" >&2
  exit 2
}

if ! ROOT="$(git rev-parse --show-toplevel 2>/dev/null)"; then
  echo "check_internal_names: not inside a git work tree" >&2
  exit 2
fi
ALLOWLIST="${INTERNAL_NAMES_ALLOWLIST:-$ROOT/scripts/internal-names-allowlist.txt}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --allowlist) [[ $# -ge 2 ]] || usage; ALLOWLIST="$2"; shift 2 ;;
    -h|--help) usage ;;
    *) echo "check_internal_names: unknown argument: $1" >&2; usage ;;
  esac
done

if [[ ! -f "$ALLOWLIST" ]]; then
  echo "check_internal_names: allowlist not found: $ALLOWLIST" >&2
  exit 2
fi

# Names must stand alone: a letter or digit on either side means a different
# word. '_' and '-' count as separators so identifiers such as sync_<name> or
# <NAME>_URL are still caught. '.lab' must not be followed by a letter, so
# 'label', '.labels' and 'collab' pass.
NAMES='openclaw|sherlock|groot|botioc|kanbunny|halogen|optiplex'
PATTERN="(^|[^[:alnum:]])(${NAMES})([^[:alnum:]]|\$)|\\.lab([^[:alpha:]]|\$)"

# Load the allowlist into parallel arrays.
AL_PATHS=()
AL_REGEX=()
AL_LINE=()
AL_USED=()
lineno=0
while IFS= read -r raw || [[ -n "$raw" ]]; do
  lineno=$((lineno + 1))
  entry="${raw#"${raw%%[![:space:]]*}"}"   # trim leading whitespace
  entry="${entry%"${entry##*[![:space:]]}"}" # trim trailing whitespace
  [[ -z "$entry" || "$entry" == \#* ]] && continue
  if [[ "$entry" == *:* ]]; then
    AL_PATHS+=("${entry%%:*}")
    AL_REGEX+=("${entry#*:}")
  else
    AL_PATHS+=("$entry")
    AL_REGEX+=("")
  fi
  AL_LINE+=("$lineno")
  AL_USED+=(0)
done <"$ALLOWLIST"

# allowed <path> <content>: 0 when an allowlist entry covers the hit.
allowed() {
  local path="$1" content="$2" i p
  for i in "${!AL_PATHS[@]}"; do
    p="${AL_PATHS[$i]}"
    if [[ "$path" == "$p" || ( "$p" == */ && "$path" == "$p"* ) ]]; then
      if [[ -z "${AL_REGEX[$i]}" || "$content" =~ ${AL_REGEX[$i]} ]]; then
        AL_USED[$i]=1
        return 0
      fi
    fi
  done
  return 1
}

MATCHES="$(mktemp)"
trap 'rm -f "$MATCHES"' EXIT
# git grep exits 1 when nothing matches; anything above 1 is a real error.
rc=0
(cd "$ROOT" && git grep -z -n -I -i -E -e "$PATTERN" -- . \
  ':(exclude,glob)**/WORKLOG.md' \
  ':(exclude)scripts/check_internal_names.sh' \
  ':(exclude)scripts/internal-names-allowlist.txt' \
  ':(exclude)scripts/tests/check_internal_names_test.sh') >"$MATCHES" || rc=$?
if [[ "$rc" -gt 1 ]]; then
  echo "check_internal_names: git grep failed (exit $rc)" >&2
  exit 2
fi

HITS=0
ALLOWED=0
# -z: "path NUL line NUL content LF", so paths may contain ':'.
while IFS= read -r -d '' path && IFS= read -r -d '' line && IFS= read -r content; do
  if allowed "$path" "$content"; then
    ALLOWED=$((ALLOWED + 1))
    continue
  fi
  HITS=$((HITS + 1))
  content="${content#"${content%%[![:space:]]*}"}"
  printf '%s:%s: %s\n' "$path" "$line" "${content:0:200}"
done <"$MATCHES"

# Entries that no longer match anything are stale: report them so the
# allowlist shrinks as follow-ups land. Not a failure.
for i in "${!AL_PATHS[@]}"; do
  if [[ "${AL_USED[$i]}" == 0 ]]; then
    echo "note: allowlist entry on line ${AL_LINE[$i]} matched nothing: ${AL_PATHS[$i]}${AL_REGEX[$i]:+:${AL_REGEX[$i]}}"
  fi
done

if [[ "$HITS" -gt 0 ]]; then
  echo "check_internal_names: $HITS line(s) name internal or homelab-only details." >&2
  echo "Rewrite them generically, or, when the value is functional, add an entry with a reason to ${ALLOWLIST#"$ROOT"/}." >&2
  exit 1
fi
echo "internal names check ok ($ALLOWED allowlisted hit(s))"

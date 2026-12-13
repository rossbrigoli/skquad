#!/usr/bin/env bash
# check_docs_freshness.sh: checks the "Last reviewed: YYYY-MM-DD" line of
# docs/implementation-status.md, the ledger that reconciles the docs with the
# code.
#
# Two modes:
#   default (pull requests): fails only when the line is missing, malformed or
#     dated in the future. "Future" allows one day of grace, because "today"
#     is taken in UTC and a reviewer east of UTC may already be a day ahead.
#     A stale date prints a GitHub "::warning::" and exits 0, so an unrelated
#     pull request never fails on it.
#   --enforce-age (scheduled run): also fails when the date is more than
#     MAX_AGE_DAYS days old.
#
# Usage: scripts/check_docs_freshness.sh [--enforce-age] [--file PATH]
#                                        [--max-age-days N]
# Environment:
#   MAX_AGE_DAYS          default 45 (--max-age-days wins)
#   DOCS_FRESHNESS_FILE   default docs/implementation-status.md under the repo
#                         root (--file wins)
#   DOCS_FRESHNESS_TODAY  override today's date (YYYY-MM-DD, UTC); for tests
#
# Exit codes: 0 ok (or stale in default mode), 1 check failed, 2 usage error.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FILE="${DOCS_FRESHNESS_FILE:-$ROOT/docs/implementation-status.md}"
MAX_AGE="${MAX_AGE_DAYS:-45}"
ENFORCE=0

usage() {
  echo "usage: check_docs_freshness.sh [--enforce-age] [--file PATH] [--max-age-days N]" >&2
  exit 2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --enforce-age) ENFORCE=1; shift ;;
    --file) [[ $# -ge 2 ]] || usage; FILE="$2"; shift 2 ;;
    --max-age-days) [[ $# -ge 2 ]] || usage; MAX_AGE="$2"; shift 2 ;;
    -h|--help) usage ;;
    *) echo "check_docs_freshness: unknown argument: $1" >&2; usage ;;
  esac
done

if ! [[ "$MAX_AGE" =~ ^[0-9]+$ ]]; then
  echo "check_docs_freshness: MAX_AGE_DAYS must be a non-negative integer, got '$MAX_AGE'" >&2
  exit 2
fi
# Force base 10: bash arithmetic would read a leading zero ("08") as octal.
MAX_AGE=$((10#$MAX_AGE))

# Path shown in annotations: relative to the repo root when it is inside it.
SHOWN="${FILE#"$ROOT"/}"

fail() {
  local line="$1" msg="$2"
  if [[ -n "$line" ]]; then
    echo "::error file=${SHOWN},line=${line}::${msg}"
  else
    echo "::error file=${SHOWN}::${msg}"
  fi
  exit 1
}

# to_epoch YYYY-MM-DD: prints seconds since the epoch (UTC midnight) only if
# the string is a real calendar date. GNU date first, BSD date as fallback.
to_epoch() {
  local d="$1" norm
  if norm="$(date -u -d "$d" +%F 2>/dev/null)"; then
    [[ "$norm" == "$d" ]] || return 1
    date -u -d "$d" +%s
  elif norm="$(date -j -u -f '%Y-%m-%d' "$d" +%F 2>/dev/null)"; then
    [[ "$norm" == "$d" ]] || return 1
    date -j -u -f '%Y-%m-%d %H:%M:%S' "$d 00:00:00" +%s
  else
    return 1
  fi
}

[[ -f "$FILE" ]] || fail "" "file not found: ${SHOWN}"

# Every line that starts with "Last reviewed" (any case), with line numbers.
matches="$(grep -n -i '^Last reviewed' "$FILE" || true)"
if [[ -z "$matches" ]]; then
  fail "" "missing 'Last reviewed: YYYY-MM-DD' line near the top of ${SHOWN}"
fi
if [[ "$(printf '%s\n' "$matches" | wc -l)" -gt 1 ]]; then
  fail "$(printf '%s\n' "$matches" | sed -n '2s/:.*//p')" \
    "more than one 'Last reviewed' line in ${SHOWN}; keep exactly one"
fi

lineno="${matches%%:*}"
text="${matches#*:}"
text="${text%$'\r'}"
if ! [[ "$text" =~ ^Last\ reviewed:\ ([0-9]{4}-[0-9]{2}-[0-9]{2})[[:space:]]*$ ]]; then
  fail "$lineno" "malformed line '${text}'; expected 'Last reviewed: YYYY-MM-DD'"
fi
reviewed="${BASH_REMATCH[1]}"

reviewed_epoch="$(to_epoch "$reviewed")" \
  || fail "$lineno" "'${reviewed}' is not a valid calendar date"

today="${DOCS_FRESHNESS_TODAY:-$(date -u +%F)}"
today_epoch="$(to_epoch "$today")" || {
  echo "check_docs_freshness: DOCS_FRESHNESS_TODAY '$today' is not a valid YYYY-MM-DD date" >&2
  exit 2
}

# One day of grace for reviewers east of UTC (see the header).
if (( reviewed_epoch > today_epoch + 86400 )); then
  fail "$lineno" "Last reviewed date ${reviewed} is in the future (today is ${today} UTC)"
fi

age=$(( (today_epoch - reviewed_epoch) / 86400 ))
(( age >= 0 )) || age=0
if (( age > MAX_AGE )); then
  msg="${SHOWN} was last reviewed ${reviewed}, ${age} days ago (limit ${MAX_AGE}). Re-check it against the code and update the 'Last reviewed' line."
  if (( ENFORCE )); then
    fail "$lineno" "$msg"
  fi
  echo "::warning file=${SHOWN},line=${lineno}::${msg}"
  exit 0
fi

echo "docs freshness ok: ${SHOWN} last reviewed ${reviewed} (${age} days ago, limit ${MAX_AGE})"

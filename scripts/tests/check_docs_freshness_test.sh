#!/usr/bin/env bash
# check_docs_freshness_test.sh: offline tests for check_docs_freshness.sh.
# Each case writes a small ledger file and runs the check against it with a
# fixed "today" (DOCS_FRESHNESS_TODAY), so the result does not depend on the
# real date. Needs only bash and GNU or BSD date.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="${HERE}/../check_docs_freshness.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

TODAY="2026-12-14"
PASSES=0
FAILS=0

# ledger <date-line>: writes a ledger whose third line is <date-line>.
ledger() {
  printf '# Implementation Status\n\n%s\n\nThis ledger reconciles the docs.\n' "$1" >"$WORK/status.md"
}

# expect <name> <want-exit> <want-substring|-> <forbidden-substring|-> [args...]
# Runs the check on $WORK/status.md. The output must contain want-substring
# and must not contain forbidden-substring ("-" skips either test).
# MAX_AGE_DAYS is set only when TEST_MAX_AGE is; otherwise it is unset, so the
# script's built-in default applies.
expect() {
  local name="$1" want="$2" has="$3" hasnt="$4" out got ok=1
  local envs=(DOCS_FRESHNESS_TODAY="${TEST_TODAY:-$TODAY}")
  if [[ -n "${TEST_MAX_AGE+set}" ]]; then envs+=(MAX_AGE_DAYS="$TEST_MAX_AGE"); fi
  shift 4
  set +e
  out="$(env -u MAX_AGE_DAYS "${envs[@]}" \
    bash "$CHECK" --file "$WORK/status.md" "$@" 2>&1)"
  got=$?
  set -e
  [[ "$got" == "$want" ]] || ok=0
  if [[ "$has" != "-" && "$out" != *"$has"* ]]; then ok=0; fi
  if [[ "$hasnt" != "-" && "$out" == *"$hasnt"* ]]; then ok=0; fi
  if [[ "$ok" == 1 ]]; then
    PASSES=$((PASSES + 1)); echo "ok   - $name"
  else
    FAILS=$((FAILS + 1)); echo "FAIL - $name (exit $got, want $want)"
    printf '%s\n' "$out" | sed 's/^/       /'
  fi
}

# Fresh.
ledger "Last reviewed: 2026-12-10"
expect "fresh, PR mode" 0 "docs freshness ok" "::warning"
expect "fresh, enforce mode" 0 "docs freshness ok" "::error" --enforce-age
ledger "Last reviewed: 2026-12-14"
expect "reviewed today" 0 "0 days ago" "-" --enforce-age
ledger "Last reviewed: 2026-12-14   "
expect "trailing whitespace is accepted" 0 "docs freshness ok" "-"

# Age boundary with the built-in default (MAX_AGE_DAYS unset): 2026-10-30 is
# exactly 45 days before 2026-12-14.
ledger "Last reviewed: 2026-10-30"
expect "exactly the default 45 days old passes enforce mode" 0 "45 days ago, limit 45" "::error" --enforce-age
ledger "Last reviewed: 2026-10-29"
expect "one day over passes PR mode with a warning" 0 "::warning file=" "::error"
expect "one day over the default fails enforce mode" 1 "(limit 45)" "-" --enforce-age

# Stale.
ledger "Last reviewed: 2026-09-01"
expect "stale, PR mode warns and passes" 0 "::warning file=" "::error"
expect "stale, enforce mode fails" 1 "104 days ago" "::warning" --enforce-age
expect "stale annotation carries the line number" 1 "line=3::" "-" --enforce-age

# MAX_AGE_DAYS from the environment and from the flag.
ledger "Last reviewed: 2026-12-01"
TEST_MAX_AGE=10 expect "MAX_AGE_DAYS=10, 13 days old, enforce fails" 1 "limit 10" "-" --enforce-age
expect "--max-age-days 20 wins over the default" 0 "limit 20" "-" --enforce-age --max-age-days 20
TEST_MAX_AGE=30 expect "--max-age-days wins over MAX_AGE_DAYS" 0 "limit 20" "-" --enforce-age --max-age-days 20
TEST_MAX_AGE=abc expect "non-numeric MAX_AGE_DAYS is a usage error" 2 "non-negative integer" "-"

# Leading zeros are read as base 10, not octal.
TEST_MAX_AGE=08 expect "MAX_AGE_DAYS=08 is 8 days, enforce fails" 1 "limit 8)" "-" --enforce-age
expect "--max-age-days 09 is 9 days, enforce fails" 1 "limit 9)" "-" --enforce-age --max-age-days 09
ledger "Last reviewed: 2026-10-29"
TEST_MAX_AGE=045 expect "MAX_AGE_DAYS=045 is 45 days, 46 days old fails" 1 "(limit 45)" "-" --enforce-age

# Missing line.
printf '# Implementation Status\n\nNo date here.\n' >"$WORK/status.md"
expect "missing line, PR mode fails" 1 "missing 'Last reviewed" "-"
expect "missing line, enforce mode fails" 1 "missing 'Last reviewed" "-" --enforce-age

# Malformed.
ledger "Last reviewed: 14/12/2026"
expect "day/month/year format fails" 1 "malformed line" "-"
ledger "Last reviewed 2026-12-10"
expect "missing colon fails" 1 "malformed line" "-"
ledger "Last reviewed: 2026-12-1"
expect "one-digit day fails" 1 "malformed line" "-"
ledger "Last reviewed: 2026-12-10 by Ross"
expect "trailing text fails" 1 "malformed line" "-"
ledger "last reviewed: 2026-12-10"
expect "wrong case fails as malformed, not missing" 1 "malformed line" "-"
ledger "Last reviewed: 2026-02-30"
expect "impossible calendar date fails" 1 "not a valid calendar date" "-"
ledger "Last reviewed: 2026-13-01"
expect "month 13 fails" 1 "not a valid calendar date" "-"
printf '# Status\n\nLast reviewed: 2026-12-10\nLast reviewed: 2026-12-11\n' >"$WORK/status.md"
expect "two date lines fail" 1 "more than one" "-"

# Future.
ledger "Last reviewed: 2026-12-16"
expect "two days ahead fails in PR mode" 1 "in the future" "-"
expect "two days ahead fails in enforce mode" 1 "in the future" "-" --enforce-age
ledger "Last reviewed: 2027-01-01"
expect "next year fails" 1 "in the future" "-"
ledger "Last reviewed: 2026-12-15"
expect "one day ahead passes (UTC grace for reviewers east of UTC)" 0 "docs freshness ok" "-" --enforce-age

# Usage errors.
ledger "Last reviewed: 2026-12-10"
expect "unknown argument is a usage error" 2 "unknown argument" "-" --bogus
TEST_TODAY="2026-99-99" expect "bad DOCS_FRESHNESS_TODAY is a usage error" 2 "DOCS_FRESHNESS_TODAY" "-"

# Missing file.
rm -f "$WORK/status.md"
expect "missing file fails" 1 "file not found" "-"

# The real doc (docs/ARCHITECTURE.md) has a well-formed, non-future date (format check only; the
# age is the scheduled workflow's job).
set +e
out="$(bash "$CHECK" 2>&1)"; got=$?
set -e
if [[ "$got" == 0 && "$out" != *"::error"* ]]; then
  PASSES=$((PASSES + 1)); echo "ok   - repository doc passes PR mode"
else
  FAILS=$((FAILS + 1)); echo "FAIL - repository doc passes PR mode (exit $got)"
  printf '%s\n' "$out" | sed 's/^/       /'
fi

echo "${PASSES} passed, ${FAILS} failed"
[[ "$FAILS" == 0 ]]

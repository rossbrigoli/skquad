#!/usr/bin/env bash
# check_internal_names_test.sh: offline tests for check_internal_names.sh.
# Every case runs the check inside a throwaway git repository, never against
# the real tree. Needs only bash and git.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="${HERE}/../check_internal_names.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

PASSES=0
FAILS=0
REPO=""

# fresh_repo: a new repo with a clean file, an empty allowlist and a
# WORKLOG.md that names every term (it must always be ignored).
fresh_repo() {
  REPO="$(mktemp -d "$WORK/repo.XXXXXX")"
  git -C "$REPO" init -q
  mkdir -p "$REPO/scripts" "$REPO/docs"
  printf 'A clean README.\n' >"$REPO/README.md"
  printf '# allowlist\n' >"$REPO/scripts/internal-names-allowlist.txt"
  printf 'openclaw sherlock groot botioc kanbunny halogen optiplex host.lab\n' >"$REPO/WORKLOG.md"
  track
}

# put <path> <content>: writes a file in the repo and tracks it.
put() {
  mkdir -p "$(dirname "$REPO/$1")"
  printf '%s\n' "$2" >"$REPO/$1"
  track
}

track() { git -C "$REPO" add -A >/dev/null; }

# expect <name> <want-exit> <want-substring|-> <forbidden-substring|-> [args...]
# Runs the check from the repo root. The output must contain want-substring
# and must not contain forbidden-substring ("-" skips either test).
expect() {
  local name="$1" want="$2" has="$3" hasnt="$4" out got ok=1
  shift 4
  set +e
  out="$(cd "$REPO" && env -u INTERNAL_NAMES_ALLOWLIST bash "$CHECK" "$@" 2>&1)"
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

# Clean tree; WORKLOG.md is ignored even though it names every term.
fresh_repo
expect "clean tree passes" 0 "internal names check ok (0 allowlisted" "WORKLOG"
put sub/WORKLOG.md "Groot fixed it"
expect "WORKLOG.md in a subdirectory is ignored too" 0 "check ok" "-"

# Every term fails, reported as path:line.
for term in OpenClaw Sherlock Groot Botioc Kanbunny Halogen Optiplex; do
  fresh_repo
  put docs/notes.md "$(printf 'first line\nsee %s for details' "$term")"
  expect "term '$term' fails with path:line" 1 "docs/notes.md:2: see $term" "check ok"
done
fresh_repo
put docs/hosts.md "open http://skquad.lab/ now"
expect "'.lab' hostname fails" 1 "docs/hosts.md:1:" "-"
fresh_repo
put docs/hosts.md "the host is skquad.lab"
expect "'.lab' at end of line fails" 1 "docs/hosts.md:1:" "-"
fresh_repo
put scripts/gate.py "def sync_kanbunny(): pass"
expect "identifier with '_' separator fails" 1 "scripts/gate.py:1:" "-"
fresh_repo
put ci.yml "KANBUNNY_URL: http://x"
expect "upper-case env name fails" 1 "ci.yml:1:" "-"

# Untracked files are not checked (the check reads tracked files only).
fresh_repo
printf 'Sherlock\n' >"$REPO/untracked.md"
expect "untracked file is ignored" 0 "check ok" "-"

# Word-boundary false positives pass.
fresh_repo
put docs/words.md "$(printf '%s\n' \
  'Add a label; the labels field; .label and .labels selectors.' \
  'We collaborate; collab mode; a lab host; the Lab machine; laboratory.' \
  'halogenated solvents; Grootendorst; sherlockian; kanbunnyish; openclawed.' \
  'dehalogenase; ungroot; mysherlock; xkanbunny; reopenclaw; nobotioc; preoptiplex.' \
  'example.labs.io and foo.Labrador')"
expect "word-boundary false positives pass" 0 "check ok" "words.md"

# Allowlist: whole path.
fresh_repo
put docs/legacy.md "Sherlock wrote this"
put scripts/internal-names-allowlist.txt "$(printf '# why: frozen\ndocs/legacy.md\n')"
expect "allowlisted path passes" 0 "check ok (1 allowlisted" "legacy.md:"

# Allowlist: path:regex covers only matching lines.
fresh_repo
put ci.yml "$(printf 'KANBUNNY_URL: http://x\n# ask Kanbunny\n')"
put scripts/internal-names-allowlist.txt "ci.yml:KANBUNNY_URL"
expect "path:regex allows the matching line only" 1 "ci.yml:2: # ask Kanbunny" "ci.yml:1:"

# Allowlist regex is case-sensitive.
fresh_repo
put ci.yml "kanbunny_url: http://x"
put scripts/internal-names-allowlist.txt "ci.yml:KANBUNNY_URL"
expect "allowlist regex is case-sensitive" 1 "ci.yml:1:" "-"

# Allowlist: paths with glob characters are matched literally.
fresh_repo
put 'web/app/[id]/page.tsx' "// Sherlock review"
put web/app/x/page.tsx "// Sherlock review"
put scripts/internal-names-allowlist.txt 'web/app/[id]/page.tsx'
expect "bracketed path is literal, not a glob" 1 "web/app/x/page.tsx:1:" "[id]/page.tsx:1:"

# Allowlist: directory prefix.
fresh_repo
put vendor/a/b.md "Groot"
put scripts/internal-names-allowlist.txt "vendor/"
expect "trailing '/' covers a directory" 0 "check ok (1 allowlisted" "-"

# Stale allowlist entries are reported but do not fail.
fresh_repo
put scripts/internal-names-allowlist.txt "docs/gone.md"
expect "stale allowlist entry is a note, not a failure" 0 "matched nothing: docs/gone.md" "-"

# --allowlist and INTERNAL_NAMES_ALLOWLIST.
fresh_repo
put docs/x.md "OpenClaw"
printf 'docs/x.md\n' >"$WORK/other-allowlist.txt"
expect "--allowlist flag is honoured" 0 "check ok" "-" --allowlist "$WORK/other-allowlist.txt"
expect "missing allowlist is a setup error" 2 "allowlist not found" "-" --allowlist "$WORK/nope.txt"
expect "unknown argument is a usage error" 2 "unknown argument" "-" --bogus
set +e
out="$(cd "$REPO" && INTERNAL_NAMES_ALLOWLIST="$WORK/other-allowlist.txt" bash "$CHECK" 2>&1)"
got=$?
set -e
if [[ "$got" == 0 ]]; then
  PASSES=$((PASSES + 1)); echo "ok   - INTERNAL_NAMES_ALLOWLIST is honoured"
else
  FAILS=$((FAILS + 1)); echo "FAIL - INTERNAL_NAMES_ALLOWLIST is honoured (exit $got)"
  printf '%s\n' "$out" | sed 's/^/       /'
fi

# Outside a git repository.
mkdir -p "$WORK/not-a-repo"
set +e
out="$(cd "$WORK/not-a-repo" && GIT_CEILING_DIRECTORIES="$WORK" bash "$CHECK" 2>&1)"
got=$?
set -e
if [[ "$got" == 2 && "$out" == *"not inside a git work tree"* ]]; then
  PASSES=$((PASSES + 1)); echo "ok   - outside a git repo is a setup error"
else
  FAILS=$((FAILS + 1)); echo "FAIL - outside a git repo is a setup error (exit $got)"
  printf '%s\n' "$out" | sed 's/^/       /'
fi

echo "check_internal_names_test: $PASSES passed, $FAILS failed"
[[ "$FAILS" == 0 ]]

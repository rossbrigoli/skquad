# Skquad Versioning (S-141)

Skquad uses semantic versioning in the shape **`major.minor.build`** (e.g. `0.1.100`).
Every component in a release carries the same version, and the build number
auto-increments on every release — nobody edits a version file by hand, and CI
never commits back to git.

## Where the numbers live

| Concern | Source of truth |
|---|---|
| `major`, `minor` | `version.json` (repo root) — edited by hand when you intentionally bump |
| `build` | Derived per release: `build = buildBase + (releaseRunNumber - runBase)` |
| Commit hash | The SHA the release pipeline checked out (`github.sha`) |
| Baseline (`buildBase`, `runBase`) | `version.json` — the last already-released (run, build) pair |

`version.json` as it stands:

```json
{ "major": 0, "minor": 2, "buildBase": 99, "runBase": 148 }
```

**0.1 → 0.2 (S-404, 2026-12-14).** The minor version moved to 2 when the
UI v3 redesign landed. At Ross's request `buildBase` and `runBase` were kept,
so the build number keeps counting across the bump: the first 0.2 release is
`0.2.<last 0.1 build + 1>`, not `0.2.0` or `0.2.1`. Builds stay monotonic
across the whole history and a build number alone still identifies one
release.

The baseline means: *Images run 148 is already accounted for* (it failed on an
invalid tag and published nothing, so its run number was folded into `runBase`).
The next release run (149) is therefore **0.1.100**, the one after (150) is
**0.1.101**, and so on.

## How the pipeline does it

`.github/actions/skquad-version` (composite action + `compute_version.py`) turns
`(version.json, run_number, commit)` into outputs `version`, `version_tag`,
`build`, `commit`, `commit_short`.

`images.yml` (the release pipeline) runs it once in the `version` job, then every
component image is tagged with that version:

```
ghcr.io/rossbrigoli/skquad-api-server:0.1.100     (+ :0.1, :sha-<sha>, :latest)
ghcr.io/rossbrigoli/skquad-operator:0.1.100
ghcr.io/rossbrigoli/skquad-agent-runtime:0.1.100
ghcr.io/rossbrigoli/skquad-llm-gateway:0.1.100
ghcr.io/rossbrigoli/skquad-web:0.1.100
```

and passes `SKQUAD_VERSION` / `SKQUAD_COMMIT` as Docker build args.

**Why the Images workflow, not the test workflow, owns the counter:** the build
number only advances when something is actually published, so released versions
have no gaps. PR runs execute the same code under test (`ci.yml` → `versioning`
job) but do not consume build numbers. If you would rather every CI run burned a
number, feed the CI `run_number` into the same action instead — the math is
identical.

**Monotonicity guard:** `compute_version.py` exits 1 if `run_number <= runBase`.
Replaying an older pipeline run cannot publish a *lower* version than what is
already out there.

**Tag-shape guard:** the action emits `version_series` (`0.1`) as a single value.
Images run 148 failed because the workflow built the series tag itself as
`${{ ...major }}.${{ ...minor }}` while the job forgot to forward those outputs,
so every image got the invalid tag `repo:.`. The `version` job now validates
`version` / `version_series` / `commit` shapes before the matrix starts, so that
class of mistake fails in one 5-second job instead of five build jobs.

## How it reaches the UI

- **Web UI** bakes both values at build time: Dockerfile `ARG` → `SKQUAD_VERSION` /
  `SKQUAD_COMMIT` env → `next.config.ts` `env` inlines `NEXT_PUBLIC_SKQUAD_VERSION` /
  `NEXT_PUBLIC_SKQUAD_COMMIT` into the client bundle. `web/src/lib/buildInfo.ts` is
  the single accessor. A local `npm run dev` shows `unknown` on purpose — a dev
  build must not claim a release version.
- **Other components** keep the existing S-130 path: the Helm chart maps the deployed
  image tag to `SKQUAD_*_VERSION`, and `GET /api/v1/versions` returns them.
- **Commit hash** (api-server): the image bakes the `SKQUAD_COMMIT` build
  arg into its env (control-plane/Dockerfile). `GET /api/v1/versions`
  `commit` uses `git.commit` (chart values → `SKQUAD_GIT_COMMIT`) when it
  is set to something other than "unknown", otherwise the baked commit.
  `GET /api/v1/versionz` reports the baked `SKQUAD_COMMIT`, falling back to
  the same value. Before this, the api-server image ignored the build arg
  and the chart default rendered "unknown", so both endpoints said
  "unknown" on every deploy.

### Displayed

- **Left rail**, directly under the `skquad` wordmark: `v0.1.100` (the UI's own
  baked version).
- **About page**: the release version + commit under the heading, plus the
  per-component version table from `/api/v1/versions`.

## Bumping major/minor

Pick one, and say which in the PR:

- **Keep the build counter** (what 0.2 did): change only `major` / `minor`.
  The next release is `<major>.<minor>.<previous build + 1>`.
- **Restart the build counter:** set `buildBase` to `0` (or `1`) and `runBase`
  to the current latest Images run number. The next release is
  `<major>.<minor>.1` (or `.0`).

Then commit and merge; the next Images run publishes the new version.

Never lower a published version. The guard in `compute_version.py` will refuse a
replay rather than silently go backwards.

## Tests

```bash
# version math
python3 -m unittest discover -s .github/actions/skquad-version -p 'test_*.py'
# UI identity (baked values, fallbacks, labels)
cd web && npx vitest run src/lib/buildInfo.test.ts
# API surface (commit field)
cd control-plane && go test ./internal/httpapi/ ./internal/config/
```

# Orbit for magiceverse (midego1/orbit)

This fork builds the Orbit that runs at <https://orbit.magiceverse.nl>: coollabsio/orbit `main` plus the Ask AI
assistant (`docs/assistant.md`). Upstream's own files and workflows stay as they are; the fork adds only the files
named here.

## Branches

- **`magiceverse`** is the deploy branch: coollabsio/orbit (its releases, see below), merged in (never rebased), plus
  Ask AI. It was created from upstream `main` at `e925d126` (after v0.6.0). Every
  change goes in through a pull request. Merge those pull requests with **Create a merge commit**: a squash or a
  rebase drops upstream's history, and the next sync then conflicts.
- **`main`** of the fork is an old mirror of upstream. Nothing here reads or writes it.
- **`sync/upstream-<date>`** are the branches of the daily sync (below).

## Image

`.github/workflows/magiceverse-build.yml` runs on Boat CI. It tests and builds upstream's `Dockerfile` for
`linux/amd64` and `linux/arm64`, smoke-tests the amd64 image (`deploy/smoke.sh`), and pushes it to
`ghcr.io/midego1/orbit` with `GITHUB_TOKEN` only.

| Trigger | Tags |
| - | - |
| push to `magiceverse` | `magiceverse` (moves), `magiceverse-<version>-<short sha>` (fixed) |
| push of a tag `mv-*` | `<the tag>`, `magiceverse-<version>-<short sha>`; `magiceverse` does not move |
| pull request into `magiceverse`, manual run | none: tests and an amd64 test build only |

`<version>` is upstream's version (`apps/web/package.json`), `<short sha>` the first 7 characters of the commit of
`magiceverse`. The digest (`sha256:…`) is in the summary of each build run.

Deploy by digest (`ghcr.io/midego1/orbit@sha256:…`) or by the fixed tag, not by `magiceverse`, so a deploy never
changes without a decision.

### Roll back

1. Find the digest of the earlier image: the summary of its build run (Actions → Magiceverse build), or
   `gh api /users/midego1/packages/container/orbit/versions --jq '.[] | [.name, (.metadata.container.tags | join(" ")), .created_at] | @tsv'`
   (needs a token with `read:packages`).
2. Deploy `ghcr.io/midego1/orbit@sha256:<that digest>`.
3. **Database migrations:** an older Orbit does not start on a database that a newer one migrated ("database schema
   version … is newer than binary schema version …"). When the newer image brought a migration (the sync pull request
   lists new migrations), stop Orbit, restore a backup made before the upgrade (`orbit backup list`,
   `orbit backup restore <id>`, with the same `ORBIT_APP_KEY`), then start the older image. Data written after the
   upgrade is lost. Make a backup (Admin → Backups) before you deploy an image with new migrations.

## Upstream sync

`.github/workflows/magiceverse-upstream-sync.yml` runs every day at 04:23 UTC and on demand (Actions → Magiceverse
upstream sync → Run workflow):

1. It fetches coollabsio/orbit and picks what to merge:
   - **`release`** (default): the newest stable release tag `vX.Y.Z` (pre-releases such as `v0.7.0-rc.1` are skipped).
   - **`main`**: the tip of upstream `main`, with everything not released yet.

   The switch is the repository variable `MAGICEVERSE_UPSTREAM_TRACK` (`release` or `main`; Settings → Secrets and
   variables → Actions → Variables), and a manual run can choose it for that run. When `magiceverse` already contains
   the chosen commit, it stops.

   `magiceverse` started at upstream `main` after v0.6.0, so in `release` mode the first sync pull request comes with
   the next upstream release.
2. It merges it into a new branch `sync/upstream-<date>` that starts at `magiceverse`. When a sync pull request
   is still open, it merges into that branch instead (first `magiceverse`, then upstream), so the pull request
   moves forward. It only ever pushes that branch, with a plain push: never `magiceverse`, never a force push.
3. It runs the checks of `.github/workflows/magiceverse-checks.yml` on the merge: the Go tests on SQLite and Postgres,
   gofmt, vet, the OpenAPI check, web lint, build and tests, the packages, mobile types and tests, and the amd64
   image with its smoke test.
4. Checks green: it opens or updates the pull request into `magiceverse` and sets the commit status
   `magiceverse/upstream-sync`. The text names the upstream tag or branch and commit, its version, the newest upstream release
   (`v*` tag) that the merge contains and whether that release is new, the new migrations, any change to upstream's
   workflows, and the upstream commits. Nothing merges by itself: review, then merge it with a merge commit.
5. A conflict, red checks or a refused push: it opens or updates the issue **Upstream sync needs attention** with
   the details and the commands to merge by hand. The next green sync closes it. After red checks the branch stays
   pushed (no pull request), to look at.

Limits:

- A schedule runs only from the **default branch**. While `main` is the default branch the daily run does not
  happen; set the default branch to `magiceverse` (Settings → General) to turn it on.
- `GITHUB_TOKEN` may not push changes to `.github/workflows`. When upstream changes a workflow, the push of the sync
  branch is refused and the issue asks for a merge by hand. Check then that none of upstream's workflows runs on this
  fork's branches (today `image.yml` and `testflight.yml` run only on `main`).
- A pull request that `GITHUB_TOKEN` opens starts no workflow: the checks ran in the sync run itself, and the commit
  status links to it.
- The pull request names the release tag the merge contains, and in `release` mode how far upstream `main` is ahead.

## Runners

Every job runs on Boat CI (`boat` for the tests and images, `boat-small` for the sync's git and API steps). None
runs on GitHub-hosted runners or on self-hosted runners. If a job stays queued, Boat CI is not available for this
repository: install the Boat CI GitHub App for the `midego1` account (with access to `midego1/orbit`), then run the
job again.

## Web tests that fail upstream

Some web tests fail on coollabsio/orbit `main` itself (upstream runs no web tests in CI). They are listed in
`.github/magiceverse/web-test-known-failures.txt`; `.github/scripts/magiceverse-web-tests.sh` fails only on a test that
is not in that list, and runs a new failure once more on its own file to tell a flaky test from a broken one. Remove a
line when the test passes again (the run says which ones do).

## Ask AI configuration

This build has Ask AI's server, its API (AG-UI run endpoint) and **Settings → AI** (web and mobile). The in-app chat
panel of the older Rust branches is not in it yet (`docs/assistant.md`).

Ask AI speaks the **Anthropic Messages API** only (`https://api.anthropic.com`). There is no OpenAI-compatible
mode, and in production the base URL cannot be changed: Ask AI cannot be routed through a gateway such as LiteLLM in
this build. The older Rust branch `feat/ask-ai-gateway` had `ORBIT_AI_ANTHROPIC_BASE_URL`,
`ORBIT_AI_GATEWAY_HEADERS` and `ORBIT_AI_GATEWAY_USER_HEADER` for that; they are not ported yet. Do not set them:
Orbit refuses to start in production with an `ORBIT_*` variable it does not know.

Environment (all optional; see `docs/assistant.md` and `docs/operations.md`):

| Variable | What |
| - | - |
| `ORBIT_APP_KEY` | Required by Orbit anyway; Ask AI seals each workspace's Anthropic key with it. |
| `ORBIT_AI_ANTHROPIC_KEY` | A server-wide Anthropic key for workspaces without their own key (single-tenant servers only). |
| `ORBIT_AI_ANTHROPIC_KEY_FILE` | The same key from a file; do not set both. |
| `ORBIT_AI_MAX_DAILY_TOKENS` | The daily token cap of a workspace on the server-wide key (default 2000000). |
| `ORBIT_DEV_AI_ANTHROPIC_BASE_URL` | Development only (`ORBIT_ENV=development`, loopback `http`): a stand-in model. |

Without a server-wide key, a workspace owner or admin saves an Anthropic key in **Settings → AI**.

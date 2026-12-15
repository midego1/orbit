# Orbit for magiceverse (midego1/orbit)

This fork builds the Orbit that runs at <https://orbit.magiceverse.nl>: coollabsio/orbit `main` plus the Ask AI
assistant (`docs/assistant.md`) and the MagicEverse colors (below). Upstream's own files and workflows stay as they are;
the fork adds only the files named here.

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
| push of a tag `mv-*` on a commit of `magiceverse` | `<the tag>`, `magiceverse-<version>-<short sha>`; `magiceverse` does not move. A tag on any other commit publishes nothing (the job checks it). |
| pull request into `magiceverse`, manual run | none: tests and an amd64 test build only |

The base images of upstream's `Dockerfile` are pinned by digest in `.github/magiceverse/base-images.txt` without
changing the `Dockerfile` (buildx named contexts); the build checks the pins in the provenance of the smoke build and
of the published amd64 and arm64 images, and fails when upstream moves to a base image that the list does not pin: add
its index digest there. The check of the published images runs after the push, so it reports a wrong pin but does not
stop that publish; the check of the smoke build, before the login, is what stops one.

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
4. **Restore test after a sync with migrations.** The fork's migrations and upstream's are numbered by date, and
   upstream sometimes lands a migration with an older date than one it already has. A backup restore replays
   migrations up to the highest number it recorded, so such an order can break a restore. After each sync pull
   request that lists new migrations, run the Orbit restore test (runbook §7 of magiceverse#2354) on the new image
   before you rely on its backups.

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
4. Checks green: it opens or updates the pull request into `magiceverse`, sets the commit status
   `magiceverse/upstream-sync` and starts *Magiceverse build* on the branch, so the pull request gets the usual checks. The text names the upstream tag or branch and commit, its version, the newest upstream release
   (`v*` tag) that the merge contains and whether that release is new, the new migrations, any change to upstream's
   workflows, and the upstream commits. Nothing merges by itself: review, then merge it with a merge commit.
5. A conflict, red checks, a refused push or a pull request that cannot be opened: it opens or updates the issue
   **Upstream sync needs attention** with the details, the branch and the commands to merge by hand (the run stays
   red as well). The next green sync closes it. After red checks the branch stays
   pushed (no pull request), to look at.

Limits:

- A schedule runs only from the **default branch**. While `main` is the default branch the daily run does not
  happen; set the default branch to `magiceverse` (Settings → General) to turn it on.
- `GITHUB_TOKEN` may not push changes to `.github/workflows`. When upstream changes a workflow, the push of the sync
  branch is refused and the issue asks for a merge by hand. Check then that none of upstream's workflows runs on this
  fork's branches (today `image.yml` and `testflight.yml` run only on `main`).
- A pull request that `GITHUB_TOKEN` opens starts no workflow by itself: the checks ran in the sync run, the commit
  status links to it, and the sync starts *Magiceverse build* on the branch with a dispatch.
- The sync only adopts an open pull request (and only closes or updates an issue) that `github-actions` opened: a
  person's `sync/upstream-*` branch is left alone.
- The pull request names the release tag the merge contains, and in `release` mode how far upstream `main` is ahead.

## Runners

Every job of the `magiceverse-*` workflows runs on Boat CI (`boat` for the tests and images, `boat-small` for the
sync's git and API steps), never on GitHub-hosted or self-hosted runners. Upstream's `image.yml` and `testflight.yml`
are still in the tree and use GitHub-hosted runners: they run only on `main` or by hand, and should be turned off
(repository settings, item 6). If a job stays queued, Boat CI is not available for this
repository: install the Boat CI GitHub App for the `midego1` account (with access to `midego1/orbit`), then run the
job again.

## Web tests that fail upstream

Some web tests fail on coollabsio/orbit `main` itself (upstream runs no web tests in CI), and a few of upstream's fail
only in some runs (they depend on the order of the run). They are listed as `<file>::<test>` in
`.github/magiceverse/web-test-known-failures.txt`. `.github/scripts/magiceverse-web-tests.py` reads bun's JUnit report
and fails on:

- every failure that is not listed (file and name: the same name in another file is not excused);
- a test file that does not load: bun counts it as a failure, or a file, that its report does not name;
- an error outside any test (bun's ` N error`, "Unhandled error between tests": a timer or promise that throws after
  its test ended), unless it is listed as `<file>::(unhandled error) <first line>` with the file bun was running when
  it surfaced. Not caught, when every failure of the run is listed: an error that surfaces only after bun's summary
  (bun then only exits 1), or one that lands while a listed failing test runs (bun charges it to that test);
- a failure that passes when it runs alone: it depends on the order of the run. Fix it, or, if it is upstream's test,
  list it. The run reruns each unlisted failure alone only to say which of the two it is.

Only upstream's tests belong in the list, never the fork's (`AiPage.test.tsx`, `features/assistant`). Remove a line once
the test passes in several runs (each run lists the listed tests that passed). `magiceverse-web-tests-selftest.sh`
tests the gate itself in CI.

## Repository settings (for the owner)

The workflows assume these settings of `midego1/orbit`. They are not in the repository; set them once:

1. **Default branch:** Settings → General → Default branch → `magiceverse`. Without it the daily sync does not run
   (a schedule and a dispatch run only from the default branch).
2. **Merge button:** Settings → General → Pull Requests: keep **Allow merge commits**, turn off **Allow squash
   merging** and **Allow rebase merging** (a squash or rebase of a sync drops upstream's history).
3. **Protect `magiceverse`:** Settings → Rules → Rulesets → New branch ruleset, target `magiceverse`, enforcement
   Active:
   - Require a pull request before merging (allowed merge method: Merge).
   - Require status checks to pass: `checks / server (Go, SQLite and Postgres)`, `checks / web, packages and mobile`
     and `checks / image (amd64 build and smoke test)` (the sync starts the build on its branch, so sync pull requests
     get them too).
   - Block force pushes; restrict deletions. Do not require a linear history.
4. **Tags `mv-*`:** Settings → Rules → Rulesets → New tag ruleset, target `mv-*`: restrict creations, updates and
   deletions, with only the owner in the bypass list. (The build also refuses a tag that is not on `magiceverse`.)
5. **Let the sync open its pull request:** Settings → Actions → General → Workflow permissions → turn on **Allow GitHub
   Actions to create and approve pull requests**. It only creates the pull request; a person still reviews and merges,
   and auto-merge stays off. Without it the sync opens the issue with the branch instead.
6. **Turn off upstream's workflows:** `gh workflow disable image.yml --repo midego1/orbit` (Actions → Container image
   → Disable workflow), and the same for `testflight.yml` if it shows up. Otherwise a manual run of upstream's
   `Container image` would push `ghcr.io/midego1/orbit:latest` and others from a GitHub-hosted runner without these
   checks.
7. **Outside pull requests:** Settings → Actions → General → Approval for running fork pull request workflows →
   **Require approval for all external contributors** (they would run on Boat CI).
8. Optional: Settings → Actions → General → Actions permissions → allow only selected actions and require actions to
   be pinned to a full-length commit SHA. Upstream's own workflows pin by tag, so they would not run (they should be
   off anyway, see 6).

## Theme

Orbit on this build wears the MagicEverse colors in light and dark, on the web and on mobile. All of it is one file:
**`apps/web/src/magiceverse-theme.css`**. It re-declares Orbit's design tokens (`--background`, `--primary`, `--ring`,
`--sidebar-*`, … the shadcn variables of `apps/web/src/index.css`) in a `:root` block (light) and a `.dark` block, so no
component and no Tailwind class changed. Orbit's accent was already pink (`--primary`); this moves it to MagicEverse's
pink and puts MagicEverse's plum-tinted neutrals under it.

### Palette

Sources: `magiceverse/branding/favicon` (the icon: `#EA357D` with a `#0D0D0C` M), `magiceverse/apps/my/public/images`
(the logo: `#EA357D`, `#1A1420` on light, `#F4F1F6` on dark), `magiceverse/apps/my/resources/views/workspace/show.blade.php`
and `packages/app-switcher/src/styles.ts` (pink `#EA357D`, hover `#D62A6D`, and the note that `#EA357D` on white is 3.96:1),
and the CSS of <https://magiceverse.nl> (`ink` `#1A1420`, `ink-soft` `#5B5563`, `line` `#EDE7EF`, surface `#F8F7FA`, pink
tint `#F9E8F0`, pink hover `#D12D6D`). `magiceverse-laravel-go/apps/my` has no brand tokens of its own (stock Tailwind and
shadcn); the Filament panels of `apps/my` use stock `Color::Indigo` and `Color::Blue`, which are not brand colors.

| Token | Light | Dark | From |
| - | - | - | - |
| `--primary` (buttons, links, active marks) | `#B31C5B` | `#F27AA7` | brand pink `#EA357D`, moved along its hue until every listed pair passes AA (below) |
| `--primary-foreground` | `#FFFFFF` | `#1A1420` | white; brand ink (the favicon has dark ink on pink) |
| `--ring`, `--sidebar-ring` (focus) | `#EA357D` | `#EA357D` | the brand pink itself |
| `--background` | `#FFFFFF` | `#130E17` | site `paper`; ink, darkened |
| `--foreground` | `#1A1420` | `#F4F1F6` | site and logo `ink`; logo-on-dark text |
| `--card`, `--popover` | `#FFFFFF` | `#1F1825`, `#231B29` | ink lifted in steps |
| `--muted`, `--sidebar` | `#F8F7FA` | `#261E2C`, `#1A1420` | site surface; the brand ink |
| `--secondary`, `--accent` (hover) | `#F3EFF5` | `#2A2130` | between surface and line |
| `--muted-foreground` | `#5B5563` | `#B3AABB` | site `ink-soft` |
| `--border`, `--input` | `#EDE7EF`, `#E2DAE6` | `#F4F1F6` at 10% and 15% | site `line` |
| `--sidebar-nav`, `-nav-active`, `-nav-muted` | `#4A4352`, `#1A1420`, `#686170` | `#C9BFD0`, `#F4F1F6`, `#9D93A6` | ink and ink-soft ramps |
| `--sidebar-popover` (command palette, user menu) | `#FFFFFF` | `#301E2E` | the popover with 10% primary in it, as `index.css` mixes it |

`html { accent-color: var(--primary) }` makes native controls (the checkboxes in a task description) pink, and the print block
keeps a printed doc light (`--primary` and a white `--primary-foreground`).

Not changed: the state colors. `--destructive` (red), the `--chart-*` blues and the Ask AI state lights
(`--assistant-thinking` blue, `-changing` amber, `-waiting` violet) stay as upstream has them: they read on the new
surfaces (red 4.8:1 on white and 6:1 on dark) and are far from the brand pink. User-chosen label and status colors, the
Orbit logo, the favicon and the PWA manifest are not changed either: the logo marks (`apps/web/public/logo.svg`,
`favicon.svg`, `icon-*.png`, the mobile app icon and `OrbitLoader`) are Orbit's, and MagicEverse's icon exists only as the
favicon set of the `magiceverse` repository. To use it: copy `branding/favicon/dist` over `apps/web/public` and set
`theme-color` (`index.html`) and the manifest colors to `#EA357D`.

### Contrast (WCAG 2.1 AA)

The exact brand pink does not pass: it is 3.96:1 on white, so as text and under white text it fails, and it is too dark
for ink text on its hover state in dark mode. So `--primary` is the same hue moved until the pairs below pass:
`#B31C5B` in light (white on it 6.5:1, 4.6:1 on its 80% hover, it as text on white 6.5:1 and on its own 15% tint 5.1:1)
and `#F27AA7` in dark (the brand ink on it 7.0:1, 4.9:1 on its hover, it as text 7.4:1 on the page and 4.7:1 on its 20%
tint over a card). The brand pink itself stays as the focus color.

`apps/web/src/magiceverse-theme.test.ts` checks exactly this, in both modes (a pair that is not listed there is not
checked):

- text at 4.5:1: body, card, popover and sidebar-popover text; muted text on the page, cards, muted and hover rows; sidebar
  nav text; button text on `--primary`; `text-primary` on the page, cards, popovers and the muted and hover rows;
- the button hover (`--primary` at 80%) under its text, on the page, a card and a popover;
- `text-primary` on its own 10, 12 and 15% fill in light, 10 and 20% in dark (chips, mentions, badges), on the surfaces
  that carry them;
- the text of the bulk-selection bar on `--primary` at 12 and 25%;
- the focus border (`--ring`, which components draw as `border-ring`) at 3:1 on the page, cards, popovers, and the muted,
  hover and secondary surfaces, and `--sidebar-ring` on the sidebar. The soft 3px `ring-ring/50` around it is not counted
  (it is under 3:1 alone); it only adds to the border.

Not checked: user-chosen label, status and project colors, upstream's state colors, text on the images and gradients of
the sign-in page, and translucent fills that no source draws under text. A source test also fails when a class string
puts `text-primary-foreground` on `bg-primary/<n>`, or `dark:` white text on a `dark:` `bg-primary`, because the dark
`--primary-foreground` is ink and the dark `--primary` is light: white on it would be about 2:1.

### Change a color

Edit the value in `apps/web/src/magiceverse-theme.css`, then:

```bash
bun apps/mobile/scripts/generate-theme.ts   # rewrites apps/mobile/src/theme/{tokens.gen.ts,theme.gen.css}
cd apps/web && bun test src/magiceverse-theme.test.ts
```

Keep to the rules at the top of the file (plain `--name: value;` lines, the block ends with `}` in column 0): the
mobile generator reads them with a regular expression. To add a token, it must already exist in `index.css`.

### Upstream sync

The theme touches upstream's files in a few small places, so a sync rarely conflicts:

- `apps/web/src/main.tsx`: one added line, `import './magiceverse-theme.css'`, after `import './index.css'`. Keep both.
- `apps/mobile/scripts/generate-theme.ts`: reads the theme file and lays its two blocks over `index.css`'s (a few lines).
  It also needs the theme file to give `--sidebar-accent` as a plain color, because the generator cannot read
  upstream's `color-mix(in oklch, …)` for it (upstream's generated files are stale for that reason).
- `apps/mobile/src/theme/tokens.gen.ts` and `theme.gen.css`: generated. On a conflict, take either side and run the
  generator; never merge them by hand.
- Three one-class changes in web components, because a dark primary that is light cannot carry the white or primary-foreground
  text they set (when upstream edits these lines, apply the same change again; the source test in
  `magiceverse-theme.test.ts` fails if one comes back):
  - `features/tasks/components/TaskList.tsx` (the bulk-selection bar): `dark:text-primary-foreground` became
    `dark:text-foreground`;
  - `app/shell/SidebarNav.tsx` (the active nav tile, in dark): `dark:group-data-[active=true]/nav-item:text-white` became
    `…:text-primary-foreground`;
  - `features/profile/components/CustomThemeDialog.tsx` (`ORBIT_COLORS`, the "Orbit" thumbnail in Appearance → Custom): the
    theme's colors, as hex.
- Mobile: `src/ui/PriorityIcon.tsx` (the urgent `!` is white, as on the web, not `primaryForeground`) and
  `src/components/Drawer.tsx` (the active tile's icon in dark is `primaryForeground`, not white).
- `apps/web/src/magiceverse-theme.test.ts`: fork-only.

A new upstream token needs nothing (it keeps upstream's color; the tests do not fail). When upstream changes a token
that the theme overrides, the theme wins, because it loads later; look at the new value if the screen looks off. When
upstream renames or removes a token that the theme sets, the theme test fails ("only tokens that index.css has"):
update the file. The custom colors in Account settings → Appearance still work: they are set inline on the page and
beat the theme.

## Ask AI configuration

This build has Ask AI's server, its API (AG-UI run endpoint), **Settings → AI** (web and mobile) and the chat panel on
the web (`Ctrl+/`, ported from the older Rust branch). The mobile app has no chat panel yet (`docs/assistant.md`).

Ask AI speaks the **Anthropic Messages API** only; there is no OpenAI-compatible mode. On this build it runs through
our LiteLLM, as an Anthropic-compatible gateway: `ORBIT_AI_ANTHROPIC_BASE_URL` points at LiteLLM's Anthropic route,
and the key in Settings → AI (or `ORBIT_AI_ANTHROPIC_KEY`) is a LiteLLM virtual key (`sk-…`). Details: `docs/assistant.md`
("Through a gateway"). Orbit refuses to start in production with an `ORBIT_*` variable it does not know, or with a
gateway setting that is not valid.

When the gateway is turned on, replace every Anthropic key that is already saved (workspace keys in Settings → AI, and
`ORBIT_AI_ANTHROPIC_KEY`) with a LiteLLM virtual key: Ask AI would otherwise send the Anthropic key to LiteLLM.

Environment (all optional; see `docs/assistant.md` and `docs/operations.md`):

| Variable | What |
| - | - |
| `ORBIT_APP_KEY` | Required by Orbit anyway; Ask AI seals each workspace's key with it. |
| `ORBIT_AI_ANTHROPIC_KEY` | A server-wide Anthropic key for workspaces without their own key (single-tenant servers only). |
| `ORBIT_AI_ANTHROPIC_KEY_FILE` | The same key from a file; do not set both. |
| `ORBIT_AI_MAX_DAILY_TOKENS` | The daily token cap of a workspace on the server-wide key (default 2000000). |
| `ORBIT_AI_ANTHROPIC_BASE_URL` | The gateway (our LiteLLM): `https`, no user info, query or fragment; a trailing `/v1` is dropped. |
| `ORBIT_AI_GATEWAY_HEADERS` | Fixed `x-` headers for LiteLLM, as `name=value,name=value` (at most 10). |
| `ORBIT_AI_GATEWAY_USER_HEADER` | An `x-` header with an HMAC-SHA256 of the member's id (keyed from the app key; rotating that key changes every value), for usage per member in LiteLLM. |
| `ORBIT_DEV_AI_ANTHROPIC_BASE_URL` | Development only (`ORBIT_ENV=development`, loopback `http`): a stand-in model. |

Without a server-wide key, a workspace owner or admin saves the workspace's key (behind the gateway: its LiteLLM
virtual key) in **Settings → AI**.

## Upstream candidates

Changes worth offering to upstream rather than keeping in the fork:

- **`list_tasks` filters** (the Rust branch's `c45ba7ff`, not ported here): `assignee_id` (a user id, `me` for the
  member the connection acts for, resolved from the connection, or `none`), `status_id`, `priority`, `due_before`,
  `due_after` and `has_due_date`, all combined, on the MCP tool and so for Ask AI. Today Ask AI can only page through
  `list_tasks` and filter by project, query, parent, milestone and cycle, so "my overdue tasks" reads more than it
  needs. It is a change to the MCP server (`server/internal/mcp/tools_tasks.go`, `docs/mcp.md`) that every MCP client
  would use, so it belongs upstream; Ask AI's prompt then only names the filters.

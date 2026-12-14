#!/usr/bin/env bash
# Merges coollabsio/orbit (its newest release, or main) into a sync branch for magiceverse (.github/workflows/magiceverse-upstream-sync.yml).
# It runs git only, never code of the merged tree. It never pushes to $BASE and never force-pushes: a new branch
# starts at $BASE, and an open sync branch ($EXISTING_BRANCH) only moves forward.
#
# Environment:
#   BASE             the deploy branch (default magiceverse)
#   UPSTREAM_URL     default https://github.com/coollabsio/orbit.git
#   UPSTREAM_TRACK   release (default): the newest stable upstream release tag vX.Y.Z; main: the tip of
#                    UPSTREAM_BRANCH
#   UPSTREAM_BRANCH  default main
#   EXISTING_BRANCH  the head branch of the open sync pull request, if there is one
#   REPORT_DIR       where report.md (the pull request or issue text) goes
#   DRY_RUN=1        do not push (for a local test)
#   GITHUB_OUTPUT    gets state, branch, sha, upstream_sha, upstream_short, upstream_version, upstream_release,
#                    upstream_name (the tag, or main)
#
# state: up-to-date (nothing to merge), proposed (the open sync branch has it already), merged (pushed),
# conflict (nothing pushed), push-failed (merged, but the push was refused).
set -euo pipefail

base=${BASE:-magiceverse}
upstream_url=${UPSTREAM_URL:-https://github.com/coollabsio/orbit.git}
upstream_branch=${UPSTREAM_BRANCH:-main}
track=${UPSTREAM_TRACK:-release}
existing=${EXISTING_BRANCH:-}
report_dir=${REPORT_DIR:?REPORT_DIR is required}
out=${GITHUB_OUTPUT:-/dev/null}
upstream_web=https://github.com/coollabsio/orbit
mkdir -p "$report_dir"
report=$report_dir/report.md
: > "$report"

output() {
  echo "$1=$2" >> "$out"
  echo "$1=$2"
}

case "$track" in
  release | main) ;;
  *) echo "UPSTREAM_TRACK must be release or main: $track" >&2; exit 1 ;;
esac

case "$existing" in
  "" | sync/upstream-*) ;;
  *) echo "EXISTING_BRANCH must be a sync/upstream-* branch: $existing" >&2; exit 1 ;;
esac

git fetch --quiet --no-tags origin "+refs/heads/$base:refs/remotes/origin/$base"
# Upstream tags go to a namespace of their own, so they never mix with the tags of this repository.
git fetch --quiet --no-tags "$upstream_url" "+refs/heads/$upstream_branch:refs/remotes/upstream/$upstream_branch" \
  "+refs/tags/v*:refs/upstream-tags/v*"
upstream_main=refs/remotes/upstream/$upstream_branch
origin_base=refs/remotes/origin/$base
if [ "$track" = release ]; then
  # the highest stable release: vX.Y.Z without a pre-release suffix
  upstream_name=$(git -c versionsort.suffix=- for-each-ref --sort=-v:refname --format='%(refname:strip=2)' \
    refs/upstream-tags/ | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -n 1 || true)
  [ -n "$upstream_name" ] || { echo "coollabsio/orbit has no vX.Y.Z release tag" >&2; exit 1; }
  upstream=refs/upstream-tags/$upstream_name
else
  upstream_name=$upstream_branch
  upstream=$upstream_main
fi
upstream_sha=$(git rev-parse "$upstream^{commit}")
upstream=$upstream_sha
upstream_short=${upstream_sha:0:7}
upstream_version=$(git show "$upstream:apps/web/package.json" | sed -n 's/^  "version": "\([^"]*\)",$/\1/p' | head -n 1)

# The highest upstream release tag (v*) that a commit contains; a pre-release sorts before its release.
release_in() {
  git -c versionsort.suffix=- for-each-ref --merged "$1" --sort=-v:refname --format='%(refname:strip=2)' \
    refs/upstream-tags/ | head -n 1
}
upstream_release=$(release_in "$upstream")
base_release=$(release_in "$origin_base")

output upstream_sha "$upstream_sha"
output upstream_short "$upstream_short"
output upstream_version "$upstream_version"
output upstream_release "${upstream_release:-none}"
output upstream_name "$upstream_name"

if git merge-base --is-ancestor "$upstream" "$origin_base"; then
  echo "$base already contains coollabsio/orbit $upstream_name ($upstream_short)."
  output state up-to-date
  exit 0
fi

git config user.name "github-actions[bot]"
git config user.email "41898282+github-actions[bot]@users.noreply.github.com"

# What to fetch for a merge by hand.
if [ "$track" = release ]; then fetch_ref="tag $upstream_name"; else fetch_ref=$upstream_branch; fi

# The text of the issue when a merge does not go through.
conflict_report() {
  local what=$1 files=$2
  {
    echo "Merging $what into \`${branch}\` stopped on a conflict, so no pull request was opened."
    echo
    echo "- Upstream: [\`$upstream_short\`]($upstream_web/commit/$upstream_sha) (version \`$upstream_version\`, release \`${upstream_release:-none}\`)"
    echo "- Base: \`$base\` at \`$(git rev-parse --short "$origin_base")\`"
    echo
    echo "Conflicting files:"
    echo
    echo '```'
    echo "$files"
    echo '```'
    echo
    echo "Resolve it by hand: keep upstream's behaviour and keep Ask AI working, run the tests, then open a pull request into \`$base\`:"
    echo
    echo '```sh'
    echo "git fetch origin $base"
    echo "git fetch $upstream_url $fetch_ref"
    echo "git switch -c sync/upstream-manual-$(date -u +%F) origin/$base"
    echo "git merge --no-ff ${upstream_sha:0:12}"
    echo '```'
  } > "$report"
}

merge() {
  local ref=$1 message=$2 what=$3
  if git merge --quiet --no-ff --no-edit -m "$message" "$ref"; then
    return 0
  fi
  local files
  files=$(git diff --name-only --diff-filter=U)
  git merge --abort
  conflict_report "$what" "$files"
  output state conflict
  exit 0
}

if [ -n "$existing" ]; then
  git fetch --quiet --no-tags origin "+refs/heads/$existing:refs/remotes/origin/$existing"
  branch=$existing
  output branch "$branch"
  if git merge-base --is-ancestor "$upstream" "refs/remotes/origin/$existing"; then
    echo "The open sync branch $existing already contains $upstream_short."
    output state proposed
    exit 0
  fi
  git checkout --quiet -B magiceverse-sync "refs/remotes/origin/$existing"
  if ! git merge-base --is-ancestor "$origin_base" HEAD; then
    merge "$origin_base" "Merge $base into $branch" "\`$base\`"
  fi
else
  branch="sync/upstream-$(date -u +%F)"
  if git ls-remote --exit-code --heads origin "$branch" > /dev/null 2>&1; then
    branch="$branch-${GITHUB_RUN_ID:-$(date -u +%H%M%S)}"
  fi
  output branch "$branch"
  git checkout --quiet -B magiceverse-sync "$origin_base"
fi

merge "$upstream" "Merge coollabsio/orbit $upstream_name ($upstream_short, $upstream_version) into $base" \
  "coollabsio/orbit \`$upstream_name\`"
sha=$(git rev-parse HEAD)
output sha "$sha"

# The pull request text. Commit subjects go in a code block: no @mentions, and no #123 that would link to an issue
# of this fork.
{
  echo "Merges coollabsio/orbit \`$upstream_name\` at [\`$upstream_short\`]($upstream_web/commit/$upstream_sha) into \`$base\`."
  echo
  if [ "$track" = release ]; then
    ahead=$(git rev-list --count "$upstream..$upstream_main")
    echo "- Tracking: upstream releases (\`UPSTREAM_TRACK=release\`). Upstream \`$upstream_branch\` is $ahead commits ahead of \`$upstream_name\`."
  else
    echo "- Tracking: upstream \`$upstream_branch\` (\`UPSTREAM_TRACK=main\`), not only releases."
  fi
  echo "- Upstream version (\`apps/web/package.json\`): \`$upstream_version\`"
  if [ -z "$upstream_release" ]; then
    echo "- Upstream release: none (no \`v*\` tag in it)"
  elif [ "$upstream_release" = "$base_release" ]; then
    echo "- Upstream release: no new release. The newest release that \`$base\` and this merge contain is [\`$upstream_release\`]($upstream_web/releases/tag/$upstream_release); this merge adds commits after it."
  else
    echo "- Upstream release: this merge contains [\`$upstream_release\`]($upstream_web/releases/tag/$upstream_release) (\`$base\` had \`${base_release:-none}\`)."
    mapfile -t new_releases < <(git -c versionsort.suffix=- for-each-ref --merged "$upstream" --no-merged "$origin_base" \
      --sort=v:refname --format='%(refname:strip=2)' refs/upstream-tags/)
    if [ "${#new_releases[@]}" -gt 1 ]; then
      echo "  New releases: $(printf '`%s` ' "${new_releases[@]}")"
    fi
  fi
  count=$(git rev-list --count --no-merges "$origin_base..$upstream")
  echo "- New upstream commits: $count ([compare]($upstream_web/compare/$(git merge-base "$origin_base" "$upstream")...$upstream_sha))"
  workflows=$(git diff --name-only "$origin_base" HEAD -- .github/workflows)
  migrations=$(git diff --name-only --diff-filter=A "$origin_base" HEAD -- apps/server/migrations)
  if [ -n "$migrations" ]; then
    echo "- New database migrations (they run when the new image starts; check the backup first):"
    echo "$migrations" | sed 's/^/  - `/; s/$/`/'
  fi
  if [ -n "$workflows" ]; then
    echo "- Upstream changes GitHub Actions workflows (check that none runs on this fork's branches or on GitHub-hosted runners):"
    echo "$workflows" | sed 's/^/  - `/; s/$/`/'
  fi
  echo
  echo '<details><summary>Upstream commits</summary>'
  echo
  echo '```'
  # a backtick in a subject would end the code block early
  git log --no-merges --format='%h %s' "$origin_base..$upstream" | head -n 200 | tr '`' "'"
  [ "$count" -le 200 ] || echo "... and $((count - 200)) more"
  echo '```'
  echo
  echo '</details>'
} > "$report"

if [ "${DRY_RUN:-}" = 1 ]; then
  echo "DRY_RUN: not pushing $branch ($sha)"
  output state merged
  exit 0
fi

# A plain push: the remote branch is new or an ancestor of HEAD, so it never rewrites history.
if git push --quiet origin "HEAD:refs/heads/$branch" 2> "$report_dir/push.err"; then
  output state merged
  exit 0
fi
cat "$report_dir/push.err" >&2
reason="The push of \`$branch\` was refused."
if grep -q 'workflows\? permission\|without `workflows`' "$report_dir/push.err"; then
  reason="The push of \`$branch\` was refused because the merge changes files in \`.github/workflows\`, which \`GITHUB_TOKEN\` may not push. Merge this one by hand."
fi
{
  echo "$reason"
  echo
  echo "- Upstream: [\`$upstream_short\`]($upstream_web/commit/$upstream_sha) (version \`$upstream_version\`, release \`${upstream_release:-none}\`)"
  echo
  echo '```sh'
  echo "git fetch origin $base"
  echo "git fetch $upstream_url $fetch_ref"
  echo "git switch -c sync/upstream-manual-$(date -u +%F) origin/$base"
  echo "git merge --no-ff ${upstream_sha:0:12}"
  echo '```'
} > "$report"
output state push-failed

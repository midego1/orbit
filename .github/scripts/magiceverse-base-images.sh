#!/usr/bin/env bash
# Pins the base images of the Dockerfile by digest without changing it (.github/magiceverse/base-images.txt).
# Writes to $GITHUB_OUTPUT:
#   contexts  the buildx named contexts, one `<image>=docker-image://<image>@<digest>` per line
#   syntax    the pinned Dockerfile frontend, for the build argument BUILDKIT_SYNTAX
# Fails when the Dockerfile names a base image or a frontend that the list does not pin.
set -euo pipefail
list=.github/magiceverse/base-images.txt
dockerfile=${1:-Dockerfile}
out=${GITHUB_OUTPUT:-/dev/stdout}
digest='@sha256:[0-9a-f]{64}$'

declare -A pinned
syntax=""
while read -r first second; do
  case "$first" in "" | \#*) continue ;; esac
  if [ "$first" = syntax ]; then
    [[ $second =~ $digest ]] || { echo "::error::$list: the syntax line needs a digest" >&2; exit 1; }
    syntax=$second
    continue
  fi
  [[ $first =~ $digest ]] || { echo "::error::$list: '$first' has no digest" >&2; exit 1; }
  pinned[${first%@*}]=$first
done < "$list"

# the stage names (FROM … AS <name>) are not images
mapfile -t stages < <(sed -nE 's/^FROM[[:space:]].*[[:space:]][Aa][Ss][[:space:]]+([^[:space:]]+).*$/\1/p' "$dockerfile")
mapfile -t images < <(sed -nE 's/^FROM[[:space:]]+(--platform=[^[:space:]]+[[:space:]]+)?([^[:space:]]+).*$/\2/p' "$dockerfile")
contexts=()
missing=0
for image in "${images[@]}"; do
  if printf '%s\n' "${stages[@]}" | grep -qxF -- "$image"; then continue; fi
  if [ -z "${pinned[$image]:-}" ]; then
    echo "::error::$dockerfile uses $image, which $list does not pin: add its digest" >&2
    missing=1
    continue
  fi
  contexts+=("$image=docker-image://${pinned[$image]}")
done
frontend=$(sed -nE '1s/^#[[:space:]]*syntax=([^[:space:]]+).*$/\1/p' "$dockerfile")
if [ -n "$frontend" ] && [ "${syntax%@*}" != "$frontend" ]; then
  echo "::error::$dockerfile uses the frontend $frontend, which $list does not pin: add its digest" >&2
  missing=1
fi
[ "$missing" = 0 ] || exit 1
{
  echo "contexts<<EOF_CONTEXTS"
  printf '%s\n' "${contexts[@]}" | sort -u
  echo "EOF_CONTEXTS"
  echo "syntax=$syntax"
} >> "$out"

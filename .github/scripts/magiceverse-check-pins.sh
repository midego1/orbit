#!/usr/bin/env bash
# Checks that a build used the base images that .github/magiceverse/base-images.txt pins: each digest must be in the
# build's metadata (its provenance), given in $METADATA (the `metadata` output of docker/build-push-action).
set -euo pipefail
: "${METADATA:?METADATA is required}"
missing=0
while read -r first second; do
  case "$first" in "" | \#*) continue ;; esac
  pin=${second:-$first}
  if ! grep -qF "${pin##*@}" <<< "$METADATA"; then
    echo "::error::$pin is not in the build's provenance"
    missing=1
  fi
done < .github/magiceverse/base-images.txt
if [ "$missing" != 0 ]; then
  echo "$METADATA"
  exit 1
fi
echo "The build used every pinned base image."

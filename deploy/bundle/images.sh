#!/usr/bin/env bash
# Prints "local-name upstream-name" for every third-party image the chart uses,
# read from the chart's values.yaml so the bundle and the chart never disagree.
set -euo pipefail
values=${1:-deploy/helm/sanset/values.yaml}
upstream() {
  case $1 in
    netapp/*) echo "ghcr.io/$1" ;;
    *) echo "docker.io/$1" ;;
  esac
}
sed -n '/^images:/,/^[^ ]/p' "$values" |
  sed -nE 's/^ +[a-z]+: *\{repository: *([^,]+), *tag: *"?([^"}]+)"?\}.*/\1 \2/p' |
  while read -r repo tag; do
    [ "$repo" = sanset/sanset ] && continue
    echo "$repo:$tag $(upstream "$repo"):$tag"
  done

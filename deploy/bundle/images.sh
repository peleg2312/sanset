#!/usr/bin/env bash
# Prints "local-name upstream-name" for every third-party image the chart uses,
# read from the chart's values.yaml so the bundle and the chart never disagree.
# EXTERNAL lists what the site already runs, so its images stay out:
#   EXTERNAL="harvest victoriametrics"  (victoriametrics also drops vmauth;
#   vmagent stays, it writes to the site's VictoriaMetrics).
set -euo pipefail
values=${1:-deploy/helm/sanset/values.yaml}
upstream() {
  case $1 in
    netapp/*) echo "ghcr.io/$1" ;;
    *) echo "docker.io/$1" ;;
  esac
}
skip=" ${EXTERNAL:-} "
case $skip in *" victoriametrics "*) skip="$skip vmauth " ;; esac
sed -n '/^images:/,/^[^ ]/p' "$values" |
  sed -nE 's/^ +([a-z]+): *\{repository: *([^,]+), *tag: *"?([^"}]+)"?\}.*/\1 \2 \3/p' |
  while read -r key repo tag; do
    [ "$repo" = sanset/sanset ] && continue
    case $skip in *" $key "*) continue ;; esac
    echo "$repo:$tag $(upstream "$repo"):$tag"
  done

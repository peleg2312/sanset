#!/usr/bin/env bash
# Smoke test against a running full-scale estate (scripts/fullscale.sh up):
# the main pages' API calls answer 200 with data, each within a time limit.
#
#   scripts/fullscale-smoke.sh [--slot N]
set -euo pipefail
slot=0
[ "${1:-}" = --slot ] && slot=$2
env=${SANSET_FS_WORK:-$HOME/fullscale}/slot$slot/env
[ -f "$env" ] || { echo "slot $slot is not up: scripts/fullscale.sh up --slot $slot" >&2; exit 1; }
# shellcheck disable=SC1090
. "$env"

fail=0
check() { # path, limit in seconds
	local out code t size
	out=$(curl -s -o /tmp/smoke.$$ -w '%{http_code} %{time_total} %{size_download}' "$SANSET_API$1")
	read -r code t size <<<"$out"
	if [ "$code" != 200 ] || [ "$size" -lt 3 ] || awk "BEGIN{exit !($t > $2)}"; then
		printf 'FAIL %-60s %s %6.3fs %8d bytes (limit %ss)\n' "$1" "$code" "$t" "$size" "$2"
		head -c 300 /tmp/smoke.$$; echo
		fail=1
	else
		printf 'ok   %-60s %s %6.3fs %8d bytes\n' "$1" "$code" "$t" "$size"
	fi
}

# The URLs the pages ask first (internal/api/warm.go: the api pre-warms them)...
check /api/summary 1
check '/api/search?q=db' 0.5
check '/api/vms?sort=-lat&offset=0&limit=100' 3
check '/api/hosts?sort=name&offset=0&limit=100' 1
check '/api/luns?sort=-lat&offset=0&limit=100' 3
check /api/clusters 1
check /api/estate 5
check /api/estate/slow 5
check /api/fabric 2
check /api/fabric/health 5
check '/api/capacity?window=30d' 5
check '/api/reclaim?offset=0&limit=15' 5
check /api/checks 3
check /api/sources 2
check /api/freshness 3
check /api/problems 5
check /api/ocp 3
# ...and some it has not seen (other pages and sorts).
check '/api/vms?sort=-iops&offset=100&limit=50' 3
check '/api/luns?sort=-iops&offset=50&limit=50' 3
check '/api/heatmap?range=6h&sort=worst&limit=15' 5
vm=$(curl -s "$SANSET_API/api/vms?limit=1" | jq -r '(.Rows // .rows)[0] | "\(.VC // .vc)/\(.Name // .name)"')
check "/api/vms/$vm" 1
check "/api/vms/$vm/diagnosis" 5
rm -f /tmp/smoke.$$

# Every GET route the api registers (read from its router), with real targets
# from this estate, warmed once then timed against the page budget (300 ms)
# or a route's own (exports): internal/api/speed_test.go, docs/testing.md
# "Speed check over every route". SMOKE_ROUTES=0 leaves it out;
# SANSET_SPEED_ONLY=<regexp> times only the matching routes.
if [ "${SMOKE_ROUTES:-1}" != 0 ]; then
	echo "== every GET route (warm answer, sorted by time)"
	if ! (cd "$(dirname "$0")/.." && SANSET_SPEED_URL="$SANSET_API" go test ./internal/api -run '^TestSpeedEveryRoute$' -count=1 -v -timeout 30m |
		grep -vE '^(=== RUN|--- )' ); then
		fail=1
	fi
fi
exit $fail

#!/usr/bin/env bash
# Full-scale test estate in seconds instead of ~6 minutes (docs/testing.md).
#
#   scripts/fullscale.sh up [--fresh] [--slot N] [--day bad] [-- more sansim flags]
#   scripts/fullscale.sh status|down [--slot N]
#
# up starts VictoriaMetrics, sansim (36,180 VMs), the collector and the api.
# With a saved snapshot for this simulator (same internal/sim + cmd/sansim
# code and the same flags) it restores the warmed metrics (timestamps moved to
# now) and the collector's saved inventories, so the collector builds the full
# topology at once with this checkout's code. Without one it warms up the slow
# way (~6 min) and saves the snapshot for every later run and every thread.
# When up returns, the API answers with the complete topology and metrics.
# Then: source "$WORK/env" for SANSET_API, SANSET_VM, SANSET_CONFIG...
#
# Slots run side by side: slot N moves every port (api 18100+N, collector
# 18080+N, VictoriaMetrics 8428+N, sources 19000+200N).
set -euo pipefail

cmd=${1:-}
[ $# -gt 0 ] && shift
slot=0 fresh=0 day=normal extra=()
while [ $# -gt 0 ]; do
	case $1 in
	--slot) slot=$2; shift 2 ;;
	--fresh) fresh=1; shift ;;
	--day) day=$2; shift 2 ;;
	--) shift; extra=("$@"); break ;;
	*) echo "unknown flag $1" >&2; exit 2 ;;
	esac
done

repo=$(cd "$(dirname "$0")/.." && pwd)
if [ -z "${SANSET_FS_CACHE:-}" ]; then
	# A shared folder that outlives the machine (several threads and restarts
	# reuse one snapshot), else the home cache.
	if [ -d /mnt/project-files ] && [ -w /mnt/project-files/ ]; then
		SANSET_FS_CACHE=/mnt/project-files/dev-cache/fullscale
	else
		SANSET_FS_CACHE=$HOME/.cache/sanset-fullscale
	fi
fi
cache=$SANSET_FS_CACHE
work=${SANSET_FS_WORK:-$HOME/fullscale}/slot$slot
api=127.0.0.1:$((18100 + slot)) col=127.0.0.1:$((18080 + slot)) vm=127.0.0.1:$((8428 + slot))
simport=$((19000 + 200 * slot)) meter=127.0.0.1:$((19099 + 200 * slot))
vmver=v1.158.0

log() { printf '%s fullscale: %s\n' "$(date +%T)" "$*" >&2; }
since() { echo $(($(date +%s) - t0)); }
up_port() { (exec 3<>"/dev/tcp/${1%:*}/${1#*:}") 2>/dev/null; }

stop() {
	[ -f "$work/pids" ] || return 0
	while read -r pid _; do kill "$pid" 2>/dev/null || true; done <"$work/pids"
	sleep 1
	while read -r pid _; do kill -9 "$pid" 2>/dev/null || true; done <"$work/pids"
	rm -f "$work/pids"
}

status() {
	if [ ! -f "$work/env" ]; then
		echo "slot $slot: not running"
		return 1
	fi
	cat "$work/env"
	curl -fsS -H 'Accept: application/json' "http://$api/healthz" && echo
}

# VictoriaMetrics: on PATH, else built once from the Go module proxy
# (github.com release downloads are often blocked here) and kept in the cache.
# The shared folder may not run programs, so it runs from a local copy.
vmbin() {
	local b local=$HOME/.cache/sanset-fullscale/bin/victoria-metrics-$vmver
	for b in "${SANSET_VM_BIN:-}" "$(command -v victoria-metrics-prod || true)" "$(command -v victoria-metrics || true)" "$local"; do
		if [ -n "$b" ] && [ -x "$b" ]; then
			echo "$b"
			return
		fi
	done
	mkdir -p "$(dirname "$local")"
	if [ -f "$cache/bin/victoria-metrics-$vmver" ]; then
		cp "$cache/bin/victoria-metrics-$vmver" "$local.tmp"
	else
		log "building VictoriaMetrics $vmver from the Go module proxy (once, ~1 min)"
		local dir src
		dir=$(cd "$repo" && go mod download -json "github.com/VictoriaMetrics/VictoriaMetrics@$vmver" | sed -n 's/.*"Dir": "\(.*\)".*/\1/p')
		src=$(mktemp -d "$HOME/.vmsrc.XXXXXX")
		cp -r "$dir/." "$src" && chmod -R u+w "$src"
		(cd "$src" && go build -o "$local.tmp" ./app/victoria-metrics)
		rm -rf "$src"
		mkdir -p "$cache/bin" && cp "$local.tmp" "$cache/bin/.victoria-metrics-$vmver.$$" &&
			mv "$cache/bin/.victoria-metrics-$vmver.$$" "$cache/bin/victoria-metrics-$vmver"
	fi
	chmod +x "$local.tmp" && mv "$local.tmp" "$local"
	echo "$local"
}

# The snapshot belongs to the simulated estate's code and flags; anything else
# (collector, topology builder, api) runs from this checkout.
simkey() {
	(
		cd "$repo"
		# The estate's code: not the snapshot, backfill and load tools beside it.
		git ls-files -co --exclude-standard internal/sim cmd/sansim/main.go cmd/sansim/brain.go | grep -v '_test\.go$' | sort | xargs cat
		echo "day=$day ${extra[*]:-}"
	) | sha256sum | cut -c1-16
}

start() { # name, command...
	local name=$1
	shift
	setsid nohup "$@" >"$work/logs/$name.log" 2>&1 </dev/null &
	echo "$! $name" >>"$work/pids"
}

wait_for() { # seconds, description, test command...
	local limit=$1 what=$2
	shift 2
	local end=$(($(date +%s) + limit))
	until "$@"; do
		local pid name
		while read -r pid name; do # a process that died will not get there
			if ! kill -0 "$pid" 2>/dev/null; then
				log "$name stopped while waiting for $what:"
				tail -5 "$work/logs/$name.log" >&2
				exit 1
			fi
		done <"$work/pids"
		if [ "$(date +%s)" -ge "$end" ]; then
			log "gave up waiting for $what after ${limit}s; logs in $work/logs"
			exit 1
		fi
		sleep 2
	done
}

# The collector built a topology with every configured switch, and the api
# swapped in that same file.
topology_ready() {
	local want got sum
	want=$(grep -c 'type: mds' "$work/sim/config.yaml")
	got=$(grep '"topology rebuilt"' "$work/logs/collector.log" 2>/dev/null | tail -1 | sed -n 's/.*"switches":\([0-9]*\).*/\1/p')
	# SANSET_FS_MISSING: switches a fault keeps unreadable (mds-auth-fail), so never in the topology.
	[ -n "$got" ] && [ "$got" -ge $((want - ${SANSET_FS_MISSING:-0})) ] || return 1
	sum=$(cut -c1-12 "$work/sim/topology.db.sha256" 2>/dev/null) || return 1
	grep -q "\"topology snapshot swapped in\",\"sha256\":\"$sum\"" "$work/logs/api.log"
}

metrics_ready() {
	curl -fs "http://$vm/api/v1/query" --data-urlencode 'query=count(last_over_time(sanset_vm_write_latency_ms[10m]))' 2>/dev/null | grep -q '"value":\[[0-9.]*,"[1-9]'
}

case $cmd in
down)
	stop
	rm -f "$work/env"
	log "slot $slot stopped"
	exit 0
	;;
status)
	status
	exit
	;;
up) ;;
*)
	sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac

t0=$(date +%s)
stop
for p in $api $col $vm 127.0.0.1:$simport $meter; do
	if up_port "$p"; then
		log "$p is in use (another slot or a leftover run): stop it, or pick --slot N"
		ss -ltnp 2>/dev/null | grep -F ":${p##*:} " >&2 || true
		exit 1
	fi
done
mkdir -p "$work/bin" "$cache"
rm -rf "$work/sim" "$work/vmdata" "$work/logs"
mkdir -p "$work/sim" "$work/logs"

# The binary embeds web/dist: rebuild it when the UI source is newer, or the stack serves an old UI
# (seen: a stack built from main at 21:59 served the UI built at 18:51, without PRs merged in between).
if [ -d "$repo/web/node_modules" ] && { [ ! -f "$repo/web/dist/index.html" ] ||
	[ -n "$(find "$repo/web/src" "$repo/web/index.html" -newer "$repo/web/dist/index.html" -print -quit 2>/dev/null)" ]; }; then
	log "building the UI (web/dist is older than web/src)"
	(cd "$repo/web" && npx vite build >"$work/logs/ui-build.log" 2>&1) || { log "UI build failed: $work/logs/ui-build.log"; exit 1; }
fi
log "building sansim and sanset"
# The binary embeds web/dist as it is: rebuild it when the UI sources are newer,
# so a hand-started estate does not serve an old UI (pages "not found").
if [ -d "$repo/web/node_modules" ] && { [ ! -f "$repo/web/dist/index.html" ] ||
	[ -n "$(find "$repo/web/src" "$repo/web/index.html" -newer "$repo/web/dist/index.html" -print -quit 2>/dev/null)" ]; }; then
	log "web/dist is older than web/src: building the UI"
	(cd "$repo/web" && npm run build >/dev/null) || { log "UI build failed"; exit 1; }
fi
(cd "$repo" && go build -o "$work/bin/sansim" ./cmd/sansim && go build -o "$work/bin/sanset" ./cmd/sanset)
vmb=$(vmbin)
key=$(simkey)
snap=$cache/$key
restore=0
if [ "$fresh" = 0 ] && [ -f "$snap/metrics.json.gz" ] && [ -f "$snap/state.tar.gz" ]; then
	restore=1
	tar -xzf "$snap/state.tar.gz" -C "$work/sim"
	log "restoring snapshot $key (saved $(cat "$snap/saved-at" 2>/dev/null || echo '?'))"
fi

# The collector's own metrics (sanset_pull_*, last success, errors) as vmagent
# scrapes them on site (deploy/helm vmagent.yaml): without them the Sources
# page says every source is "not reported".
printf 'scrape_configs:\n  - job_name: sanset-collector\n    scrape_interval: 30s\n    honor_labels: true\n    static_configs: [{targets: ["%s"]}]\n' "$col" >"$work/scrape.yml"
start victoriametrics "$vmb" -storageDataPath "$work/vmdata" -httpListenAddr "$vm" -search.maxQueryLen=262144 -search.maxSamplesPerQuery=5000000000 -search.cacheTimestampOffset=30m -dedup.minScrapeInterval=1m -promscrape.config "$work/scrape.yml"
wait_for 60 VictoriaMetrics curl -fs -o /dev/null "http://$vm/health"
start sansim "$work/bin/sansim" -dir "$work/sim" -scale full -day "$day" -port "$simport" -meter "$meter" \
	-vm "http://$vm" -api-listen "$api" -collector-listen "$col" "${extra[@]}"
if [ "$restore" = 1 ]; then # alongside sansim's start
	"$work/bin/sansim" metrics-load -vm "http://$vm" -in "$snap/metrics.json.gz" 2>>"$work/logs/metrics-load.log" &
	loader=$!
fi
wait_for 120 sansim grep -q 'fake sources' "$work/logs/sansim.log"
start collector env SIM_PW=x "$work/bin/sanset" collector -config "$work/sim/config.yaml"
start api env SIM_PW=x "$work/bin/sanset" api -config "$work/sim/config.yaml"

if [ "$restore" = 1 ]; then
	wait "$loader" || { log "metrics-load failed, see $work/logs/metrics-load.log"; exit 1; }
	log "metrics in after $(since)s ($(tail -1 "$work/logs/metrics-load.log" | sed 's/.*metrics-load: //'))"
	wait_for 300 "the full topology" topology_ready
else
	log "no snapshot $key yet: warming up the slow way (~6 min), then saving it"
	wait_for 900 "the full topology" topology_ready
	wait_for 600 "Aria metrics" metrics_ready
	tmp=$(mktemp -d "$cache/.save.XXXXXX")
	"$work/bin/sansim" metrics-save -vm "http://$vm" -since 30m -out "$tmp/metrics.json.gz" 2>>"$work/logs/metrics-save.log"
	tar -czf "$tmp/state.tar.gz" -C "$work/sim" inventory kuparashit-api
	date -u +%FT%TZ >"$tmp/saved-at"
	rm -rf "$snap" && mv "$tmp" "$snap"
	log "snapshot $key saved to $snap ($(du -sh "$snap" | cut -f1))"
fi
wait_for 120 "Aria metrics" metrics_ready

cat >"$work/env" <<EOF
SANSET_API=http://$api
SANSET_COLLECTOR=http://$col
SANSET_VM=http://$vm
SANSET_CONFIG=$work/sim/config.yaml
SANSET_TOPOLOGY=$work/sim/topology.db
SANSET_SIM_METER=http://$meter/load
SANSET_LOGS=$work/logs
SIM_PW=x
EOF
log "slot $slot ready in $(since)s: api http://$api, VictoriaMetrics http://$vm; env in $work/env; stop with: scripts/fullscale.sh down --slot $slot"

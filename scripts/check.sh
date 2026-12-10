#!/usr/bin/env bash
# Test tiers (docs/testing.md).
#
#   scripts/check.sh fast   # every change: seconds to a minute or two
#   scripts/check.sh full   # once per batch, before merging: CI's steps plus
#                           # the slow Go tests and the full-scale estate
#
# fast: gofmt, go build, go vet and go test -short on the Go packages changed
# since origin/main (and their tests), the UI typecheck and UI tests when web/ changed.
# full: every CI step (gofmt, vet, go test -race -short, topology at scale,
# static build, UI build + tests + no-internet check, wasm demo smoke, helm
# lint when helm is installed), go test without -short (the demo-estate
# tests), then scripts/fullscale.sh up and scripts/fullscale-smoke.sh.
# It ends with a summary to paste into the PR comment.
# FULLSCALE=0 skips the full-scale estate; KEEP_UP=1 leaves it running;
# FULLSCALE_SLOT picks its slot (default 9, see scripts/fullscale.sh).
set -uo pipefail
tier=${1:-fast}
cd "$(dirname "$0")/.."
results=()
failed=0
step() { # name, command...
	local name=$1 t0=$SECONDS
	shift
	echo "== $name"
	if "$@"; then
		results+=("ok   $(printf '%-44s' "$name") $((SECONDS - t0))s")
	else
		results+=("FAIL $(printf '%-44s' "$name") $((SECONDS - t0))s")
		failed=1
	fi
}
summary() {
	echo
	echo "scripts/check.sh $tier on $(git rev-parse --short HEAD)$(git diff --quiet || echo ' (uncommitted changes)'), $(nproc) cores:"
	printf '%s\n' "${results[@]}"
	[ "$failed" = 0 ] && echo "all passed" || echo "FAILED"
	exit $failed
}
gofmt_clean() {
	local bad
	bad=$(gofmt -l "$@")
	[ -z "$bad" ] || { echo "gofmt needed: $bad"; return 1; }
}
web_deps() { [ -d web/node_modules ] || (cd web && npm ci --no-audit --no-fund >/dev/null); }

case $tier in
fast)
	base=$(git merge-base HEAD origin/main 2>/dev/null || echo HEAD)
	mapfile -t changed < <({ git diff --name-only "$base"; git ls-files -o --exclude-standard; } | sort -u)
	gofiles=() pkgs=() web=0
	# the Go package a changed path belongs to: its folder or the nearest one
	# above with .go files (testdata fixtures, go:embed files such as
	# internal/brain/sample, a deleted .go file); nothing for top-level files
	gopkg() {
		local d
		d=$(dirname "$1")
		while [ "$d" != . ] && [ "$d" != / ]; do
			if compgen -G "$d/*.go" >/dev/null; then
				echo "./$d"
				return
			fi
			d=$(dirname "$d")
		done
	}
	for f in "${changed[@]}"; do
		case $f in
		web/node_modules) continue ;; # the symlink to shared UI dependencies
		web/*) web=1 ;;
		go.mod | go.sum) pkgs+=(./...) ;;
		esac
		case $f in
		*.go) [ -f "$f" ] && gofiles+=("$f") ;;
		docs/* | web/src/* | web/public/* | *.tsbuildinfo) continue ;;
		deploy/helm/*) pkgs+=(./deploy/helm/ci); continue ;; # chart_test.go renders the chart
		esac
		p=$(gopkg "$f")
		[ -z "$p" ] || pkgs+=("$p")
	done
	mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" | sort -u | grep -v '^$')
	# a package removed by the change has nothing left to vet or test
	mapfile -t pkgs < <(for p in "${pkgs[@]}"; do [ "$p" = ./... ] || compgen -G "$p/*.go" >/dev/null && echo "$p"; done)
	# js/wasm-only packages have no files for the host build: vet them for js/wasm
	mapfile -t wasmpkgs < <(printf '%s\n' "${pkgs[@]}" | grep -E '^\./(cmd/sanset-wasm|internal/sqlitejs)$')
	mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" | grep -v -E '^$|^\./(cmd/sanset-wasm|internal/sqlitejs)$')
	if [ ${#gofiles[@]} -gt 0 ] || [ ${#pkgs[@]} -gt 0 ] || [ ${#wasmpkgs[@]} -gt 0 ]; then
		[ ${#gofiles[@]} -eq 0 ] || step "gofmt (changed files)" gofmt_clean "${gofiles[@]}"
		step "go build ./..." go build ./...
		if [ ${#pkgs[@]} -gt 0 ]; then
			step "go vet (${#pkgs[@]} changed packages)" go vet "${pkgs[@]}"
			step "go test -short (changed packages)" go test -short "${pkgs[@]}"
		fi
		[ ${#wasmpkgs[@]} -eq 0 ] || step "vet js/wasm (changed)" env GOOS=js GOARCH=wasm go vet "${wasmpkgs[@]}"
	else
		echo "no Go changes since $(git rev-parse --short "$base")"
	fi
	if [ "$web" = 1 ]; then
		step "UI deps" web_deps
		step "UI typecheck" bash -c 'cd web && npm run typecheck'
		[ "${UI_TESTS:-1}" = 0 ] || step "UI tests" bash -c 'cd web && npm test'
	fi
	summary
	;;
full)
	step gofmt gofmt_clean .
	step "go vet ./..." go vet ./...
	step "go test -race -short ./..." go test -race -short -timeout 35m ./...
	step "topology build at full scale" go test -run TestBuildAtScale ./internal/topology/
	step "go test ./... (slow tests, no -short)" go test -timeout 30m ./...
	step "static build" bash -c 'CGO_ENABLED=0 go build -o /dev/null ./cmd/sanset'
	step "UI deps" web_deps
	step "UI build" bash -c 'cd web && npm run build'
	step "UI tests" bash -c 'cd web && npm test'
	step "nothing loaded from the internet" bash -c "! grep -rEn 'fonts\.(googleapis|gstatic)|unpkg\.com|jsdelivr|cdnjs|(src|href)=\"https?://' web/dist"
	step "binary with embedded UI" bash -c 'CGO_ENABLED=0 go build -o bin/sanset ./cmd/sanset'
	step "vet js/wasm" bash -c 'GOOS=js GOARCH=wasm go vet ./cmd/sanset-wasm ./internal/sqlitejs'
	step "wasm demo smoke" web/demo/smoke.sh
	if command -v helm >/dev/null; then
		step "helm lint" bash -c 'helm lint deploy/helm/sanset && helm lint deploy/helm/sanset -f deploy/helm/ci/full-values.yaml && helm lint deploy/helm/sanset -f deploy/helm/ci/external-values.yaml'
	else
		results+=("skip helm lint (helm not installed; CI renders the chart)")
	fi
	if [ "${FULLSCALE:-1}" = 1 ]; then
		# Its own slot (ports), so an estate someone started by hand on slot 0
		# neither blocks this run nor gets stopped by it.
		slot=${FULLSCALE_SLOT:-9}
		step "full-scale estate up (scripts/fullscale.sh, slot $slot)" scripts/fullscale.sh up --slot "$slot"
		step "full-scale smoke" scripts/fullscale-smoke.sh --slot "$slot"
		[ "${KEEP_UP:-0}" = 1 ] || scripts/fullscale.sh down --slot "$slot"
	fi
	summary
	;;
*)
	sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac

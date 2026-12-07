#!/usr/bin/env bash
# Builds the clickable browser demo into web/dist-demo: the real UI, the real
# API compiled to WebAssembly (cmd/sanset-wasm), SQLite's WebAssembly build and
# a prebuilt demo topology.db. Static files only: open it from any web server,
# or publish it as a page. A developer tool: nothing here ships to the site.
#
#   web/demo/build.sh [VMS HOSTS]     # default: the real site's scale
set -euo pipefail
cd "$(dirname "$0")/../.."
VMS=${1:-36180}
HOSTS=${2:-2540}
SQLITE_WASM=@sqlite.org/sqlite-wasm@3.54.1-build1
OUT=web/dist-demo
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

(cd web && VITE_DEMO=1 npx tsc -b && VITE_DEMO=1 npx vite build --base ./ --outDir dist-demo --emptyOutDir)
mkdir -p "$OUT/demo/sqlite3"
cp web/demo/worker.js web/demo/sqlshim.js "$OUT/demo/"
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$OUT/demo/"

npm install --silent --no-save --prefix "$TMP/npm" "$SQLITE_WASM" >/dev/null
cp "$TMP/npm/node_modules/@sqlite.org/sqlite-wasm/dist/index.mjs" "$TMP/npm/node_modules/@sqlite.org/sqlite-wasm/dist/sqlite3.wasm" "$OUT/demo/sqlite3/"

GOOS=js GOARCH=wasm go build -trimpath -ldflags "-s -w" -o "$TMP/sanset.wasm" ./cmd/sanset-wasm
gzip -9 -c "$TMP/sanset.wasm" > "$TMP/sanset.wasm.gz"
# Static hosts often refuse .gz: both big files travel gzipped inside a .wasm wrapper.
node web/demo/wrap.mjs "$TMP/sanset.wasm.gz" "$OUT/demo/api.wasm"

# Same generator and scale as the in-page estate (demo.Build is deterministic).
go run ./cmd/sanset-demo -out "$TMP/estate" -listen "" -vms "$VMS" -hosts "$HOSTS"
gzip -9 -c "$TMP/estate/topology.db" > "$TMP/topology.db.gz"
node web/demo/wrap.mjs "$TMP/topology.db.gz" "$OUT/demo/topology.wasm"
printf '{"vms": %d, "hosts": %d}\n' "$VMS" "$HOSTS" > "$OUT/demo/estate.json"
du -sh "$OUT" "$OUT"/demo/*.wasm

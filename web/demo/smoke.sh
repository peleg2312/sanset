#!/usr/bin/env bash
# CI: builds the browser demo's API (cmd/sanset-wasm) and runs web/demo/smoke.mjs in Node.
set -euo pipefail
cd "$(dirname "$0")/../.."
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
GOOS=js GOARCH=wasm go build -o "$TMP/sanset.wasm" ./cmd/sanset-wasm
npm install --silent --no-save --prefix "$TMP/npm" @sqlite.org/sqlite-wasm@3.54.1-build1 >/dev/null
node web/demo/smoke.mjs "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$TMP/npm/node_modules/@sqlite.org/sqlite-wasm/dist/node.mjs" "$TMP/sanset.wasm"

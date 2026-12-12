#!/usr/bin/env bash
# Rebuilds the guide's screenshots, the offline guide page (from web/src/guide/content.ts) and the slide deck,
# and optionally zips the guide.
#   docs/guide/build/build.sh [BASE_URL] [ZIP_OUT]
# BASE_URL: a running SANset with the demo estate (default http://127.0.0.1:8081; see docs/demo.md:
#   bin/sanset-demo -out DIR, then DEMO_PW=x bin/sanset api -config DIR/config.yaml).
# Needs: playwright (global), python3 + Pillow, and pptxgenjs react react-dom react-icons sharp in $DECK_MODULES.
# APPLY_THEME (optional): path to apply_theme.js, writes the theme colours into the .pptx.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
guide="$(dirname "$here")"
base="${1:-http://127.0.0.1:8081}"
NODE_PATH="$(npm root -g)" node "$here/shots.cjs" "$base" "$guide/shots"
node "$here/standalone.cjs" "$guide/index.html"
python3 "$here/crops.py"
NODE_PATH="${DECK_MODULES:?set DECK_MODULES to a node_modules with pptxgenjs, react, react-dom, react-icons, sharp}" \
  node "$here/deck.cjs" "$guide/sanset-overview.pptx"
if [ -n "${2:-}" ]; then
  tmp="$(mktemp -d)"; mkdir -p "$tmp/sanset-guide"
  cp -r "$guide/index.html" "$guide/guide.css" "$guide/fonts" "$guide/shots" "$guide/sanset-overview.pptx" "$guide/README.txt" "$tmp/sanset-guide/"
  (cd "$tmp" && rm -f "$2" && zip -qr "$2" sanset-guide)
  rm -rf "$tmp"; echo "zip: $2"
fi

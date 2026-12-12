#!/usr/bin/env bash
# Wraps a built bundle into the install zip handed to the site:
#   deploy/bundle/zip.sh dist/sanset-bundle-<v>.tar.gz [OUT_DIR]
# gives OUT_DIR/sanset-install-<v>.zip (default dist/) and its .sha256:
#   sanset-install-<v>/
#     README-FIRST.html        start here (deploy/bundle/README-FIRST.html, filled in)
#     sanset-bundle-<v>.tar.gz the bundle itself; also the upgrade file for later versions
#     offline-install.md       the full checklist and troubleshooting (docs/offline-install.md)
#     guide/                   the SANset guide and slide deck (GUIDE_DIR, default docs/guide)
#     release.pub              the release key, when the bundle is signed
#     SHA256SUMS               of every file above
# The tar.gz is stored, not compressed again. The zip opens with Windows Explorer;
# on the nodes only tar is needed (minimal RHEL has no unzip).
set -euo pipefail
cd "$(dirname "$0")/../.."
tgz=${1:?usage: deploy/bundle/zip.sh dist/sanset-bundle-<version>.tar.gz [OUT_DIR]}
out=${2:-dist}
[ -f "$tgz" ] || { echo "zip.sh: no $tgz"; exit 1; }
command -v zip > /dev/null || { echo "zip.sh: needs zip"; exit 1; }
base=$(basename "$tgz" .tar.gz)
v=${base#sanset-bundle-}
guide=${GUIDE_DIR:-docs/guide}
tmp=$(mktemp -d) && trap 'rm -rf "$tmp"' EXIT
d=$tmp/sanset-install-$v
mkdir -p "$d"

# The bundle's own files, read from the tar without unpacking it all.
tar -xzf "$tgz" -C "$tmp" "$base/SHA256SUMS" "$base/k3s/VERSION" 2> /dev/null || tar -xzf "$tgz" -C "$tmp" "$base/SHA256SUMS"
tar -xzf "$tgz" -C "$tmp" "$base/release.pub" 2> /dev/null || true
(cd "$tmp/$base" && sha256sum -c --quiet SHA256SUMS --ignore-missing) || { echo "zip.sh: bundle checksums do not match"; exit 1; }

ln "$tgz" "$d/$base.tar.gz" 2> /dev/null || cp "$tgz" "$d/$base.tar.gz"
cp docs/offline-install.md "$d/offline-install.md"
keyid=unsigned
if [ -f "$tmp/$base/release.pub" ]; then
  cp "$tmp/$base/release.pub" "$d/release.pub"
  keyid=$(sed -n 's/^sanset-release-key ed25519 //p' "$d/release.pub" | head -1 | base64 -d | sha256sum | cut -c1-16)
fi
if [ -f "$guide/index.html" ]; then
  cp -r "$guide" "$d/guide"
  rm -rf "$d/guide/build"
else
  echo "zip.sh: WARNING no guide at $guide (GUIDE_DIR): the zip goes without guide/" >&2
fi

sha=$(sha256sum "$tgz" | cut -d' ' -f1)
size=$(du -m "$tgz" | cut -f1)
k3s=$(cat "$tmp/$base/k3s/VERSION" 2> /dev/null || echo "none")
commit=$(git rev-parse --short=12 HEAD 2> /dev/null || echo unknown)
sed -e "s|__VERSION__|$v|g" -e "s|__BUNDLE_SIZE__|$size MB|g" -e "s|__K3S__|$k3s|g" -e "s|__KEYID__|$keyid|g" \
  -e "s|__COMMIT__|$commit|g" -e "s|__DATE__|$(date -u +%Y-%m-%d)|g" -e "s|__BUNDLE_SHA__|$sha|g" \
  deploy/bundle/README-FIRST.html > "$d/README-FIRST.html"
if grep -q '__[A-Z_]*__' "$d/README-FIRST.html"; then echo "zip.sh: README-FIRST.html has an unfilled field" >&2; exit 1; fi

# Hash first, then write: SHA256SUMS is not created while find walks the folder.
sums=$(cd "$d" && find . -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort | xargs -d '\n' sha256sum)
printf '%s\n' "$sums" > "$d/SHA256SUMS"
mkdir -p "$out"
zipf=$(cd "$out" && pwd)/sanset-install-$v.zip
rm -f "$zipf"
# -n: store the tar.gz as is; -X: no extra uid/gid fields.
(cd "$tmp" && zip -q -r -X -n .gz:.zip:.pptx:.woff2:.png:.jpg "$zipf" "sanset-install-$v")
(cd "$(dirname "$zipf")" && sha256sum "$(basename "$zipf")" > "$(basename "$zipf").sha256")
unzip -tq "$zipf" > /dev/null
echo "zip: $zipf ($(du -m "$zipf" | cut -f1) MB)"
cat "$zipf.sha256"

#!/usr/bin/env bash
# Seals a bundle folder: writes SHA256SUMS, then, with SANSET_SIGNING_KEY,
# release.json and release.sig over every file, so the bundle can be used
# for upgrades (docs/upgrades.md). Run by build.sh and test-bundle.sh.
#   deploy/bundle/sign.sh DIR
# The folder holds VERSION, one sanset-*.tgz chart, images.tar, bin/sanset,
# bin/helm, release.pub, and k3s/VERSION when it carries k3s.
# Env: SANSET_SIGNING_KEY  private key file (sanset release keygen)
#      SANSET              command that runs sanset (default: DIR/bin/sanset)
#      MIN_UPGRADE_FROM    oldest version that may upgrade straight to this one
#      TOPOLOGY_SCHEMA     topology schema number, RELEASE_NOTES  one line of notes
set -euo pipefail
dir=$(cd "${1:?usage: sign.sh DIR}" && pwd)

# key id: first 8 bytes of the sha256 of the raw ed25519 key, hex (as sanset prints it)
keyids() { sed -n 's/^sanset-release-key ed25519 //p' "$1" | while read -r k; do
  printf '%s' "$k" | base64 -d | sha256sum | cut -c1-16; done; }

rm -f "$dir/release.json" "$dir/release.sig" "$dir/SHA256SUMS"
sums=$(cd "$dir" && find . -type f -printf '%P\n' | LC_ALL=C sort | xargs -d '\n' sha256sum --)
printf '%s\n' "$sums" > "$dir/SHA256SUMS"

if [ -z "${SANSET_SIGNING_KEY:-}" ]; then
  cat >&2 <<'MSG'
################################################################################
# WARNING: SANSET_SIGNING_KEY is not set, so this bundle is NOT SIGNED.        #
# It installs, but it CANNOT be used for upgrades (sanset-upgrade and the      #
# Settings > System upload refuse it). Build again with the release key.       #
################################################################################
MSG
  exit 0
fi

version=$(cat "$dir/VERSION")
charts=("$dir"/sanset-*.tgz)
[ "${#charts[@]}" = 1 ] && [ -f "${charts[0]}" ] || { echo "sign.sh: want exactly one sanset-*.tgz in $dir" >&2; exit 1; }
[ -s "$dir/release.pub" ] || { echo "sign.sh: $dir/release.pub missing (SANSET_PUBLIC_KEY)" >&2; exit 1; }
read -ra sanset <<< "${SANSET:-$dir/bin/sanset}"
args=(release sign -key "$SANSET_SIGNING_KEY" -dir "$dir" -version "$version"
  -chart "$(basename "${charts[0]}")" -images images.tar -binary bin/sanset -helm bin/helm)
[ -n "${MIN_UPGRADE_FROM:-}" ] && args+=(-min-from "$MIN_UPGRADE_FROM")
[ -f "$dir/k3s/VERSION" ] && args+=(-k3s "$(cat "$dir/k3s/VERSION")")
[ -n "${TOPOLOGY_SCHEMA:-}" ] && args+=(-schema "$TOPOLOGY_SCHEMA")
[ -n "${RELEASE_NOTES:-}" ] && args+=(-notes "$RELEASE_NOTES")
"${sanset[@]}" "${args[@]}"

# The bundle must carry the public half of the key that signed it.
signed_by=$(cut -d' ' -f1 "$dir/release.sig")
keyids "$dir/release.pub" | grep -qx "$signed_by" ||
  { echo "sign.sh: signed by key $signed_by, which is not in release.pub" >&2; exit 1; }
echo "signed $version with key $signed_by"

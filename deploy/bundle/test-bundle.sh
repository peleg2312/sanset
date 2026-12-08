#!/usr/bin/env bash
# Builds a FAKE mini bundle (no docker, no downloads), signs it with a throwaway
# key the way build.sh does (sign.sh + `sanset release sign`), and checks it with
# the real verifier: packed file, install.sh verify, ./install.sh agent into a
# temporary ROOT (the registered copy must verify too), tampering, a wrong key,
# trust-key, and an unsigned bundle. Run from anywhere: deploy/bundle/test-bundle.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
repo=$PWD
tmp=$(mktemp -d) && trap 'rm -rf "$tmp"' EXIT
ok() { echo "ok   $*"; }
fail() { echo "FAIL $*"; exit 1; }
rt() { go run ./deploy/bundle/ci/releasetest "$@"; }
export SANSET=${SANSET:-go run ./cmd/sanset}

mkdir -p "$tmp/keys" "$tmp/other"
rt keygen "$tmp/keys" && rt keygen "$tmp/other"

v=v9.9.9
b=$tmp/dist/sanset-bundle-$v
mkdir -p "$b/bin" "$b/k3s"
echo "fake binary" > "$b/bin/sanset" && echo "fake helm" > "$b/bin/helm" && chmod +x "$b/bin/"*
echo "fake images" > "$b/images.tar" && echo "sanset/sanset:$v" > "$b/images.txt"
if command -v helm > /dev/null; then helm package deploy/helm/sanset --app-version "$v" -d "$b" > /dev/null
else echo "fake chart" > "$b/sanset-0.0.0.tgz"; fi
cp deploy/bundle/install.sh deploy/bundle/sanset-upgrade-agent.service deploy/bundle/upgrade-agent.yaml "$b/"
echo "$v" > "$b/VERSION" && echo "v1.36.7+k3s1" > "$b/k3s/VERSION"
cp "$tmp/keys/release.pub" "$b/release.pub"

SANSET_SIGNING_KEY=$tmp/keys/release.key MIN_UPGRADE_FROM=v9.0.0 deploy/bundle/sign.sh "$b"
[ -f "$b/release.json" ] && [ -f "$b/release.sig" ] && [ -f "$b/SHA256SUMS" ] || fail "signed files missing"
grep -q '"SHA256SUMS"' "$b/release.json" || fail "release.json does not cover SHA256SUMS"
grep -q '"min_upgrade_from": "v9.0.0"' "$b/release.json" || fail "min_upgrade_from not set"
grep -q '"k3s": "v1.36.7+k3s1"' "$b/release.json" || fail "k3s version not set"
ok "signed"
(cd "$b" && ./install.sh verify > /dev/null) && ok "install.sh verify"
tar -C "$tmp/dist" -czf "$b.tar.gz" "$(basename "$b")"
rt verify "$tmp/keys/release.pub" "$b.tar.gz" && ok "packed file verifies"
! rt verify "$tmp/other/release.pub" "$b.tar.gz" 2> /dev/null || fail "accepted with the wrong key"
ok "wrong key refused"

# Agent install into a temporary root, with a file added on site that must not be copied.
echo "site values" > "$b/my-values.yaml"
root=$tmp/root
(cd "$b" && ROOT=$root NAMESPACE=sanset-x ./install.sh agent > /dev/null)
for f in usr/local/bin/sanset-upgrade usr/local/lib/sanset/helm etc/sanset/release.pub \
  etc/systemd/system/sanset-upgrade-agent.service etc/sanset/upgrade-agent.yaml; do
  [ -f "$root/$f" ] || fail "agent: $f missing"
done
[ -L "$root/usr/bin/sanset-upgrade" ] && [ -L "$root/usr/local/bin/helm" ] || fail "agent: links missing"
grep -qx 'namespace: sanset-x' "$root/etc/sanset/upgrade-agent.yaml" || fail "agent: namespace not set"
grep -qx 'port: 9440' "$root/etc/sanset/upgrade-agent.yaml" || fail "agent: port not set"
[ "$(cat "$root/var/lib/sanset/upgrade/installed")" = "$v" ] || fail "agent: installed version"
[ ! -e "$root/var/lib/sanset/upgrade/releases/$v/my-values.yaml" ] || fail "agent: copied a site file"
rt verify "$root/etc/sanset/release.pub" "$root/var/lib/sanset/upgrade/releases/$v" && ok "agent install, registered copy verifies"

# Key change: trust a second key, twice (no duplicate line).
(cd "$b" && ROOT=$root ./install.sh trust-key "$tmp/other/release.pub" > /dev/null)
(cd "$b" && ROOT=$root ./install.sh trust-key "$tmp/other/release.pub" > /dev/null)
[ "$(grep -c '^sanset-release-key ' "$root/etc/sanset/release.pub")" = 2 ] || fail "trust-key"
! (cd "$b" && ROOT=$root ./install.sh trust-key "$b/VERSION" > /dev/null 2>&1) || fail "trust-key took a non-key"
ok "trust-key"

# Tampering after signing is refused.
rm "$b/my-values.yaml"
cp -r "$b" "$tmp/tampered" && echo "evil" >> "$tmp/tampered/bin/helm"
! rt verify "$tmp/keys/release.pub" "$tmp/tampered" 2> /dev/null || fail "accepted a changed file"
cp -r "$b" "$tmp/extra" && echo "x" > "$tmp/extra/extra.sh"
! rt verify "$tmp/keys/release.pub" "$tmp/extra" 2> /dev/null || fail "accepted an added file"
ok "tampering refused"

# No key: still sealed with SHA256SUMS, loud warning, no signature.
rm -f "$b/release.json" "$b/release.sig" "$b/release.pub"
SANSET_SIGNING_KEY='' deploy/bundle/sign.sh "$b" 2> "$tmp/warn"
grep -q 'NOT SIGNED' "$tmp/warn" || fail "unsigned bundle: no warning"
[ ! -f "$b/release.json" ] || fail "unsigned bundle: has release.json"
(cd "$b" && ./install.sh verify > /dev/null) || fail "unsigned bundle: SHA256SUMS"
ok "unsigned bundle warns"
cd "$repo" && echo "test-bundle: all ok"

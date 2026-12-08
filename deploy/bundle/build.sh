#!/usr/bin/env bash
# Builds the air-gap bundle on a CONNECTED build machine:
#   dist/sanset-bundle-<version>.tar.gz
#     images.tar      every image (sanset + VictoriaMetrics, vmagent, vmauth, Harvest)
#     images.txt      their names inside images.tar
#     sanset-<v>.tgz  the Helm chart, appVersion = image tag
#     bin/sanset      the static binary: upgrade agent, sanset-upgrade, config check
#     bin/helm        Helm (HELM_VERSION), so the site needs none
#     install.sh, cluster.sh (one-command 3-node install), cluster.env.example,
#     site-values.example.yaml, config.example.yaml, config.md, deploy.md, upgrades.md, VERSION, SHA256SUMS
#     sanset-upgrade-agent.service, upgrade-agent.yaml   the node agent (./install.sh agent)
#     release.pub, release.json, release.sig   signature (docs/upgrades.md); only when signed
#     grafana/       dashboards, alert rules and provisioning examples (docs/grafana.md)
#     k3s/            k3s binary, its air-gap images and install script, kube-vip for the UI
#                     virtual IP, k3s-selinux rpms for el8/el9 (K3S=0 to leave out)
# Needs: go, node/npm, curl, docker or podman (ENGINE=podman). helm on the build
# machine is optional (the downloaded linux one is used if there is none).
# Build machines behind a filtering proxy:
#   HELM_BIN=/path/helm   use this linux helm instead of downloading get.helm.sh
#                         (e.g. built with: CGO_ENABLED=0 go install helm.sh/helm/v4/cmd/helm@$HELM_VERSION)
#   PULL_MIRROR=mirror.gcr.io   pull docker.io images through this mirror (same digests)
#   KUBE_VIP_PULL=docker.io/plndr/kube-vip   kube-vip's own Docker Hub copy when ghcr.io is blocked
#                         (saved under its ghcr.io name, which the manifest uses)
# EXTERNAL lists what the site already runs, whose images stay out. Default
# "harvest": the site runs its own Harvest VM and SANset only reads it.
# EXTERNAL="harvest victoriametrics" also drops VictoriaMetrics; EXTERNAL= keeps
# every image (docs/deploy.md, "Use the Harvest and VictoriaMetrics you have").
# Signing (needed for upgrades): SANSET_SIGNING_KEY=release.key SANSET_PUBLIC_KEY=release.pub,
# made once with `sanset release keygen` (SANSET="go run ./cmd/sanset" when the build
# machine is not linux/amd64). MIN_UPGRADE_FROM=v1.2.0: oldest version
# that may upgrade straight to this one. Without a key the bundle installs but cannot upgrade.
set -euo pipefail
cd "$(dirname "$0")/../.."
ENGINE=${ENGINE:-docker}
VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
CHART_VERSION=${CHART_VERSION:-$(sed -n 's/^version: *//p' deploy/helm/sanset/Chart.yaml)}
PLATFORM=${PLATFORM:-linux/amd64}
K3S=${K3S:-1}
EXTERNAL=${EXTERNAL-harvest}
K3S_VERSION=${K3S_VERSION:-v1.36.7+k3s1}
KUBE_VIP_VERSION=${KUBE_VIP_VERSION:-v1.3.2}
HELM_VERSION=${HELM_VERSION:-v4.3.3}
export MIN_UPGRADE_FROM=${MIN_UPGRADE_FROM:-}
arch=${PLATFORM#linux/}
# k3s-selinux release tag and rpm version (check the release page when bumping).
K3S_SELINUX_TAG=${K3S_SELINUX_TAG:-v1.6.stable.1}
K3S_SELINUX_RPM=${K3S_SELINUX_RPM:-1.6-1}
# A site bundle must say exactly what it holds: a tagged, clean tree.
if [ "${FORCE:-0}" != 1 ]; then
  case $VERSION in
    dev|*-dirty) echo "build.sh: VERSION=$VERSION (untagged or uncommitted changes). Commit and tag, or FORCE=1 for a test bundle." >&2; exit 1 ;;
  esac
  if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
    echo "build.sh: the working tree has uncommitted changes. Commit them, or FORCE=1 for a test bundle." >&2; exit 1
  fi
fi
out=dist/sanset-bundle-$VERSION

if [ -n "${SANSET_SIGNING_KEY:-}" ]; then
  # Fail now, not after an hour of building.
  [ -r "$SANSET_SIGNING_KEY" ] || { echo "SANSET_SIGNING_KEY: cannot read $SANSET_SIGNING_KEY"; exit 1; }
  [ -r "${SANSET_PUBLIC_KEY:-}" ] || { echo "set SANSET_PUBLIC_KEY to the public key file of SANSET_SIGNING_KEY"; exit 1; }
  [[ $VERSION =~ ^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
    { echo "VERSION=$VERSION: a signed release needs vMAJOR.MINOR.PATCH"; exit 1; }
else
  echo "WARNING: SANSET_SIGNING_KEY not set: this bundle will NOT be usable for upgrades." >&2
fi
rm -rf "$out" && mkdir -p "$out/bin"

make build VERSION="$VERSION"
install -m 0755 bin/sanset "$out/bin/sanset"
"$ENGINE" build --platform "$PLATFORM" -t "sanset/sanset:$VERSION" .

# Helm, checked against its published sha256.
tmp=$(mktemp -d) && trap 'rm -rf "$tmp"' EXIT
if [ -n "${HELM_BIN:-}" ]; then
  "$HELM_BIN" version --short | grep -q "^${HELM_VERSION}" ||
    { echo "HELM_BIN $HELM_BIN is not helm $HELM_VERSION ($("$HELM_BIN" version --short))"; exit 1; }
  install -m 0755 "$HELM_BIN" "$out/bin/helm"
else
  helm_tgz=helm-$HELM_VERSION-linux-$arch.tar.gz
  curl -fsSL --retry 3 -o "$tmp/$helm_tgz" "https://get.helm.sh/$helm_tgz"
  curl -fsSL --retry 3 -o "$tmp/$helm_tgz.sha256sum" "https://get.helm.sh/$helm_tgz.sha256sum"
  (cd "$tmp" && sha256sum -c --quiet "$helm_tgz.sha256sum")
  tar -xzf "$tmp/$helm_tgz" -C "$tmp" "linux-$arch/helm"
  install -m 0755 "$tmp/linux-$arch/helm" "$out/bin/helm"
fi
HELM=${HELM:-helm}
command -v "$HELM" > /dev/null || HELM=$out/bin/helm

images=("sanset/sanset:$VERSION")
while read -r local remote; do
  if [ -n "${PULL_MIRROR:-}" ] && [[ $remote == docker.io/* ]]; then
    "$ENGINE" pull --platform "$PLATFORM" "$PULL_MIRROR/${remote#docker.io/}"
    "$ENGINE" tag "$PULL_MIRROR/${remote#docker.io/}" "$remote"
  else
    "$ENGINE" pull --platform "$PLATFORM" "$remote"
  fi
  "$ENGINE" tag "$remote" "$local"
  images+=("$local")
done < <(EXTERNAL="$EXTERNAL" deploy/bundle/images.sh)

printf '%s\n' "${images[@]}" > "$out/images.txt"
"$ENGINE" save -o "$out/images.tar" "${images[@]}"
"$HELM" lint deploy/helm/sanset
"$HELM" package deploy/helm/sanset --version "$CHART_VERSION" --app-version "$VERSION" -d "$out"
cp deploy/bundle/install.sh deploy/config.example.yaml docs/config.md docs/deploy.md docs/upgrade.md docs/upgrades.md docs/signin.md docs/grafana.md "$out/"
cp deploy/bundle/sanset-upgrade-agent.service deploy/bundle/upgrade-agent.yaml "$out/"
cp deploy/bundle/cluster.sh deploy/bundle/cluster.env.example deploy/bundle/site-values.example.yaml "$out/"
cp -r deploy/grafana "$out/grafana"
echo "$VERSION" > "$out/VERSION"
[ -n "${SANSET_SIGNING_KEY:-}" ] && install -m 0644 "$SANSET_PUBLIC_KEY" "$out/release.pub"
if [ "$K3S" = 1 ]; then
  # k3s itself, so the bundle is the only thing carried in. Checked against k3s's own sha256 list.
  mkdir -p "$out/k3s"
  rel="https://github.com/k3s-io/k3s/releases/download/${K3S_VERSION//+/%2B}"
  for f in k3s k3s-airgap-images-amd64.tar.zst sha256sum-amd64.txt; do
    curl -fsSL --retry 3 -o "$out/k3s/$f" "$rel/$f"
  done
  (cd "$out/k3s" && grep -E ' (k3s|k3s-airgap-images-amd64\.tar\.zst)$' sha256sum-amd64.txt | sha256sum -c --quiet)
  curl -fsSL --retry 3 -o "$out/k3s/install.sh" "https://raw.githubusercontent.com/k3s-io/k3s/${K3S_VERSION//+/%2B}/install.sh"
  echo "$K3S_VERSION" > "$out/k3s/VERSION"
  # SELinux policy for RHEL/Rocky 8 and 9; install.sh preflight installs it offline.
  mkdir -p "$out/k3s/selinux"
  for el in el8 el9; do
    f="k3s-selinux-${K3S_SELINUX_RPM}.${el}.noarch.rpm"
    curl -fsSL --retry 3 -o "$out/k3s/selinux/$f" "https://github.com/k3s-io/k3s-selinux/releases/download/$K3S_SELINUX_TAG/$f"
  done
  # kube-vip: the UI's virtual IP (docs/deploy.md "Reaching the UI: a virtual IP"). k3s imports
  # the tar at start; install.sh writes the manifest only when VIP is set.
  if [ -n "${KUBE_VIP_PULL:-}" ]; then
    "$ENGINE" pull --platform "$PLATFORM" "$KUBE_VIP_PULL:$KUBE_VIP_VERSION"
    "$ENGINE" tag "$KUBE_VIP_PULL:$KUBE_VIP_VERSION" "ghcr.io/kube-vip/kube-vip:$KUBE_VIP_VERSION"
  else
    "$ENGINE" pull --platform "$PLATFORM" "ghcr.io/kube-vip/kube-vip:$KUBE_VIP_VERSION"
  fi
  "$ENGINE" save -o "$out/k3s/kube-vip.tar" "ghcr.io/kube-vip/kube-vip:$KUBE_VIP_VERSION"
  sed "s/__TAG__/$KUBE_VIP_VERSION/" deploy/bundle/kube-vip.yaml > "$out/k3s/kube-vip.yaml"
fi
# SHA256SUMS, then release.json + release.sig over every file (warns loudly without a key).
deploy/bundle/sign.sh "$out"
# release.json and release.sig go first: the upgrade agent reads and checks
# them before it unpacks anything (docs/upgrades.md).
top=$(basename "$out")
(cd dist && {
  echo "$top"
  for f in release.json release.sig; do [ -f "$top/$f" ] && echo "$top/$f"; done
  find "$top" -mindepth 1 ! -path "$top/release.json" ! -path "$top/release.sig" | LC_ALL=C sort
}) > "$tmp/bundle-order"
tar -C dist --no-recursion -czf "$out.tar.gz" -T "$tmp/bundle-order"
echo "bundle: $out.tar.gz"
cat "$out/images.txt"

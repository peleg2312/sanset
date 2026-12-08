#!/usr/bin/env bash
# Builds the air-gap bundle on a CONNECTED build machine:
#   dist/sanset-bundle-<version>.tar.gz
#     images.tar      every image (sanset + VictoriaMetrics, vmagent, vmauth, Harvest)
#     images.txt      their names inside images.tar
#     sanset-<v>.tgz  the Helm chart, appVersion = image tag
#     install.sh, config.example.yaml, deploy.md, SHA256SUMS
#     grafana/       dashboards, alert rules and provisioning examples (docs/grafana.md)
#     k3s/            k3s binary, its air-gap images and install script, kube-vip for the UI
#                     virtual IP, k3s-selinux rpms for el8/el9 (K3S=0 to leave out)
# Needs: go, node/npm, helm, curl, docker or podman (ENGINE=podman).
# EXTERNAL="harvest victoriametrics" leaves out the images of what the site
# already runs (docs/deploy.md, "Use the Harvest and VictoriaMetrics you have").
set -euo pipefail
cd "$(dirname "$0")/../.."
ENGINE=${ENGINE:-docker}
VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
CHART_VERSION=${CHART_VERSION:-$(sed -n 's/^version: *//p' deploy/helm/sanset/Chart.yaml)}
PLATFORM=${PLATFORM:-linux/amd64}
K3S=${K3S:-1}
K3S_VERSION=${K3S_VERSION:-v1.36.7+k3s1}
KUBE_VIP_VERSION=${KUBE_VIP_VERSION:-v1.3.2}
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
rm -rf "$out" && mkdir -p "$out"

make build VERSION="$VERSION"
"$ENGINE" build --platform "$PLATFORM" -t "sanset/sanset:$VERSION" .

images=("sanset/sanset:$VERSION")
while read -r local remote; do
  "$ENGINE" pull --platform "$PLATFORM" "$remote"
  "$ENGINE" tag "$remote" "$local"
  images+=("$local")
done < <(deploy/bundle/images.sh)

printf '%s\n' "${images[@]}" > "$out/images.txt"
"$ENGINE" save -o "$out/images.tar" "${images[@]}"
helm lint deploy/helm/sanset
helm package deploy/helm/sanset --version "$CHART_VERSION" --app-version "$VERSION" -d "$out"
cp deploy/bundle/install.sh deploy/config.example.yaml docs/deploy.md docs/upgrade.md docs/signin.md docs/grafana.md "$out/"
cp -r deploy/grafana "$out/grafana"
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
  # kube-vip: the UI's virtual IP (docs/deploy.md "Reaching the UI"). k3s imports
  # the tar at start; install.sh writes the manifest only when VIP is set.
  "$ENGINE" pull --platform "$PLATFORM" "ghcr.io/kube-vip/kube-vip:$KUBE_VIP_VERSION"
  "$ENGINE" save -o "$out/k3s/kube-vip.tar" "ghcr.io/kube-vip/kube-vip:$KUBE_VIP_VERSION"
  sed "s/__TAG__/$KUBE_VIP_VERSION/" deploy/bundle/kube-vip.yaml > "$out/k3s/kube-vip.yaml"
fi
(cd "$out" && find . -type f ! -name SHA256SUMS -printf '%P\n' | sort | xargs sha256sum -- > SHA256SUMS)
tar -C dist -czf "$out.tar.gz" "$(basename "$out")"
echo "bundle: $out.tar.gz"
cat "$out/images.txt"

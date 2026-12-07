#!/usr/bin/env bash
# Builds the air-gap bundle on a CONNECTED build machine:
#   dist/sanset-bundle-<version>.tar.gz
#     images.tar      every image (sanset + VictoriaMetrics, vmagent, vmauth, Harvest)
#     images.txt      their names inside images.tar
#     sanset-<v>.tgz  the Helm chart, appVersion = image tag
#     install.sh, config.example.yaml, deploy.md, SHA256SUMS
# Needs: go, node/npm, helm, docker or podman (ENGINE=podman).
# EXTERNAL="harvest victoriametrics" leaves out the images of what the site
# already runs (docs/deploy.md, "Use the Harvest and VictoriaMetrics you have").
set -euo pipefail
cd "$(dirname "$0")/../.."
ENGINE=${ENGINE:-docker}
VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
CHART_VERSION=${CHART_VERSION:-$(sed -n 's/^version: *//p' deploy/helm/sanset/Chart.yaml)}
PLATFORM=${PLATFORM:-linux/amd64}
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
cp deploy/bundle/install.sh deploy/config.example.yaml docs/deploy.md "$out/"
(cd "$out" && sha256sum -- * > SHA256SUMS)
tar -C dist -czf "$out.tar.gz" "$(basename "$out")"
echo "bundle: $out.tar.gz"
cat "$out/images.txt"

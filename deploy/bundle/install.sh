#!/usr/bin/env bash
# Runs ON SITE, inside the unpacked bundle. Makes no outbound calls.
#   ./install.sh verify                      check SHA256SUMS
#   REGISTRY=reg.local:5000 ./install.sh push   load images, push to the internal registry
#   ./install.sh k3s                         import images into this node's k3s containerd
#                                            (run on every node)
# Then: helm upgrade --install sanset sanset-*.tgz -n sanset --create-namespace -f my-values.yaml
#   (with push: --set global.imageRegistry=$REGISTRY)
set -euo pipefail
cd "$(dirname "$0")"
ENGINE=${ENGINE:-docker}

verify() { sha256sum -c --quiet SHA256SUMS && echo "checksums ok"; }

case ${1:-} in
  verify) verify ;;
  push)
    : "${REGISTRY:?set REGISTRY, e.g. REGISTRY=registry.local:5000}"
    verify
    "$ENGINE" load -i images.tar
    while read -r img; do
      "$ENGINE" tag "$img" "$REGISTRY/$img"
      "$ENGINE" push "$REGISTRY/$img"
    done < images.txt
    echo "pushed; install with --set global.imageRegistry=$REGISTRY"
    ;;
  k3s)
    verify
    # k3s also imports anything placed in /var/lib/rancher/k3s/agent/images/ at start.
    k3s ctr images import images.tar
    echo "imported; install with global.imageRegistry=\"\" and global.pullPolicy=IfNotPresent"
    ;;
  *) sed -n '2,9p' "$0"; exit 2 ;;
esac

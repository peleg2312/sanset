#!/usr/bin/env bash
# Runs ON SITE, inside the unpacked bundle. Makes no outbound calls.
#   ./install.sh verify                      check SHA256SUMS
#   ./install.sh k3s-node [server args]      install k3s from the bundle on this node (no downloads);
#                                            args go to k3s, e.g. --cluster-init on the first node,
#                                            --server https://<first>:6443 on the others (K3S_TOKEN set);
#                                            VIP_INTERFACE=ens192 also starts kube-vip for the UI's virtual IP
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
  k3s-node)
    verify
    shift
    [ -f k3s/k3s ] || { echo "this bundle has no k3s/ (built with K3S=0)"; exit 1; }
    install -m 0755 k3s/k3s /usr/local/bin/k3s
    install -d /var/lib/rancher/k3s/agent/images
    install -m 0644 k3s/k3s-airgap-images-amd64.tar.zst /var/lib/rancher/k3s/agent/images/
    extra=""
    if [ -n "${VIP_INTERFACE:-}" ]; then
      # kube-vip replaces k3s' own service load balancer (it would also claim the port on every node).
      install -m 0644 k3s/kube-vip.tar /var/lib/rancher/k3s/agent/images/
      install -d /var/lib/rancher/k3s/server/manifests
      sed "s/__INTERFACE__/$VIP_INTERFACE/" k3s/kube-vip.yaml > /var/lib/rancher/k3s/server/manifests/kube-vip.yaml
      extra="--disable servicelb"
    fi
    INSTALL_K3S_SKIP_DOWNLOAD=true INSTALL_K3S_EXEC="server $extra $*" sh k3s/install.sh
    echo "k3s $(cat k3s/VERSION) installed; now run ./install.sh k3s on this node"
    ;;
  *) sed -n '2,12p' "$(basename "$0")"; exit 2 ;;
esac

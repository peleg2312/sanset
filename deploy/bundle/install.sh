#!/usr/bin/env bash
# Runs ON SITE, inside the unpacked bundle. Makes no outbound calls.
#   ./install.sh verify                      check SHA256SUMS
#   ./install.sh preflight                   check and prepare this node (firewall, swap, NTP, /tmp,
#                                            NetworkManager, SELinux); k3s-node runs it first
#   ./install.sh k3s-node [server args]      install k3s from the bundle on this node (no downloads);
#                                            args go to k3s, e.g. --cluster-init on the first node,
#                                            --server https://<first>:6443 on the others (K3S_TOKEN set);
#                                            VIP_INTERFACE=ens192 also starts kube-vip for the UI's virtual IP
#   REGISTRY=reg.local:5000 ./install.sh push   load images, push to the internal registry
#                                            (k3s then pulls through /etc/rancher/k3s/registries.yaml)
#   ./install.sh k3s                         import images into this node's k3s containerd and keep
#                                            a copy that k3s re-imports at every start (run on every node)
# Then: helm upgrade --install sanset sanset-*.tgz -n sanset --create-namespace -f my-values.yaml
#   (with push: --set global.imageRegistry=$REGISTRY)
set -euo pipefail
cd "$(dirname "$0")"
ENGINE=${ENGINE:-docker}
# Full path: sudo's secure_path usually leaves out /usr/local/bin.
K3S_BIN=/usr/local/bin/k3s
# The chart's NodePorts (UI, vmauth for Grafana). Change with the values.
NODEPORTS=${NODEPORTS:-"30081 30427"}

verify() { sha256sum -c --quiet SHA256SUMS && echo "checksums ok"; }

fail() { echo "preflight: $*" >&2; exit 1; }

# k3s_config_add LINE [FILE]: append LINE to k3s' config.yaml on a line of its
# own. A file written by hand often lacks the last newline, and a plain append
# would glue "selinux: true" onto its last setting, breaking that setting.
k3s_config_add() {
  local f=${2:-/etc/rancher/k3s/config.yaml}
  install -d "$(dirname "$f")"
  if [ -s "$f" ] && [ -n "$(tail -c1 "$f")" ]; then echo >> "$f"; fi
  echo "$1" >> "$f"
}

# preflight checks this node and opens what k3s needs. Read-only toward
# everything but this node. SKIP_PREFLIGHT=1 skips it (not advised).
preflight() {
  [ "$(id -u)" = 0 ] || fail "run as root (sudo)"
  # Swap: the kubelet refuses to start with swap on.
  if [ -n "$(swapon --noheadings 2>/dev/null)" ]; then
    fail "swap is on. Turn it off: swapoff -a, and remove it from /etc/fstab"
  fi
  # Clocks: etcd and certificates need them in step.
  if command -v timedatectl >/dev/null; then
    [ "$(timedatectl show -p NTPSynchronized --value 2>/dev/null)" = yes ] ||
      fail "the clock is not NTP-synchronized (timedatectl). Point chronyd at the site NTP servers first"
  fi
  # k3s and containerd unpack and run helpers from /tmp.
  if findmnt -no OPTIONS /tmp 2>/dev/null | tr ',' '\n' | grep -qx noexec; then
    fail "/tmp is mounted noexec. Remount it exec, or set TMPDIR for k3s"
  fi
  # NetworkManager must leave the CNI interfaces alone; nm-cloud-setup breaks routes.
  if systemctl is-enabled nm-cloud-setup.service >/dev/null 2>&1 || systemctl is-enabled nm-cloud-setup.timer >/dev/null 2>&1; then
    systemctl disable --now nm-cloud-setup.service nm-cloud-setup.timer 2>/dev/null || true
    echo "preflight: disabled nm-cloud-setup (reboot the node before installing k3s)"
  fi
  if [ -d /etc/NetworkManager/conf.d ]; then
    cat > /etc/NetworkManager/conf.d/k3s.conf <<'NM'
[keyfile]
unmanaged-devices=interface-name:cni0;interface-name:flannel.*
NM
    systemctl reload NetworkManager 2>/dev/null || true
  fi
  # Firewall: API server, etcd, kubelet, flannel VXLAN, the NodePorts; trust the pod and service networks.
  local tcp="6443 2379-2380 10250" p
  if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    for p in $tcp $NODEPORTS; do firewall-cmd --permanent --add-port="$p/tcp" >/dev/null; done
    firewall-cmd --permanent --add-port=8472/udp >/dev/null
    firewall-cmd --permanent --zone=trusted --add-source=10.42.0.0/16 >/dev/null
    firewall-cmd --permanent --zone=trusted --add-source=10.43.0.0/16 >/dev/null
    firewall-cmd --reload >/dev/null
    echo "preflight: firewalld opened $tcp $NODEPORTS/tcp, 8472/udp; trusted 10.42.0.0/16, 10.43.0.0/16"
  elif command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
    for p in $tcp $NODEPORTS; do ufw allow "${p/-/:}/tcp" >/dev/null; done
    ufw allow 8472/udp >/dev/null
    ufw allow from 10.42.0.0/16 >/dev/null
    ufw allow from 10.43.0.0/16 >/dev/null
    echo "preflight: ufw opened $tcp $NODEPORTS/tcp, 8472/udp; allowed 10.42.0.0/16, 10.43.0.0/16"
  else
    echo "preflight: no active firewalld or ufw; make sure the network allows $tcp $NODEPORTS/tcp and 8472/udp between nodes"
  fi
  # SELinux enforcing (RHEL, Rocky): k3s needs its policy, from the bundle.
  if command -v getenforce >/dev/null && [ "$(getenforce)" = Enforcing ]; then
    if ! rpm -q k3s-selinux >/dev/null 2>&1; then
      rpm -q container-selinux >/dev/null 2>&1 ||
        fail "SELinux is enforcing and container-selinux is missing. Install it from the site's RHEL/Rocky repo (dnf install container-selinux), then run again"
      local el rpmf
      el=$(rpm -E '%{rhel}' 2>/dev/null || true)
      rpmf=$(ls k3s/selinux/k3s-selinux-*.el"${el}".noarch.rpm 2>/dev/null | head -n1 || true)
      [ -n "$rpmf" ] || fail "SELinux is enforcing and the bundle has no k3s-selinux rpm for el${el} (k3s/selinux/)"
      rpm -i "$rpmf"
      echo "preflight: installed $(basename "$rpmf")"
    fi
    if ! grep -qs '^selinux:' /etc/rancher/k3s/config.yaml; then
      k3s_config_add "selinux: true"
    fi
  fi
  echo "preflight ok"
}

case ${1:-} in
  verify) verify ;;
  preflight) preflight ;;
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
    # Imported now, and kept where k3s imports again at every start: in an
    # air gap an image the kubelet garbage-collects cannot be pulled back.
    install -d /var/lib/rancher/k3s/agent/images
    install -m 0644 images.tar /var/lib/rancher/k3s/agent/images/sanset-images.tar
    "$K3S_BIN" ctr images import images.tar
    echo "imported; install with global.imageRegistry=\"\" and global.pullPolicy=IfNotPresent"
    ;;
  k3s-node)
    verify
    shift
    [ -f k3s/k3s ] || { echo "this bundle has no k3s/ (built with K3S=0)"; exit 1; }
    [ "${SKIP_PREFLIGHT:-0}" = 1 ] || preflight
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
    # k3s-selinux comes from the bundle (preflight); never from the internet.
    INSTALL_K3S_SKIP_SELINUX_RPM=true INSTALL_K3S_SKIP_DOWNLOAD=true INSTALL_K3S_EXEC="server $extra $*" sh k3s/install.sh
    echo "k3s $(cat k3s/VERSION) installed; now run ./install.sh k3s on this node"
    ;;
  *) sed -n '2,17p' "$(basename "$0")"; exit 2 ;;
esac

#!/usr/bin/env bash
# Runs ON SITE, inside the unpacked bundle. Makes no outbound calls.
#   ./install.sh verify                      check SHA256SUMS
#   ./install.sh k3s-node [server args]      install k3s from the bundle on this node (no downloads);
#                                            args go to k3s, e.g. --cluster-init on the first node,
#                                            --server https://<first>:6443 on the others (K3S_TOKEN set);
#                                            VIP_INTERFACE=ens192 also starts kube-vip for the UI's virtual IP;
#                                            with SELinux on, installs the bundled k3s-selinux policy
#   ./install.sh k3s                         import images into this node's k3s containerd
#                                            (run on every node)
#   REGISTRY=reg.local:5000 ./install.sh push   load images, push to the internal registry
#   ./install.sh agent                       install the upgrade agent on this node (run on every node,
#                                            after k3s-node; NAMESPACE, RELEASE, AGENT_PORT if not
#                                            sanset, sanset, 9440); also puts helm in /usr/local/bin
#   ./install.sh upgrade [FILE]              upgrade to this bundle: sanset-upgrade apply FILE
#                                            (default ../sanset-bundle-<version>.tar.gz)
#   ./install.sh trust-key FILE              trust another release key on this node (key change)
# Then: helm upgrade --install sanset sanset-*.tgz -n sanset --create-namespace -f my-values.yaml
#   (with push: --set global.imageRegistry=$REGISTRY). Upgrades after that: docs/upgrades.md.
set -euo pipefail
cd "$(dirname "$0")"
ENGINE=${ENGINE:-docker}
# ROOT: install the agent under another folder and skip systemd and firewalld (tests only).
ROOT=${ROOT:-}
KEYS=$ROOT/etc/sanset/release.pub
STATE=$ROOT/var/lib/sanset/upgrade

verify() { sha256sum -c --quiet SHA256SUMS && echo "checksums ok"; }
need_root() { [ -n "$ROOT" ] || [ "$(id -u)" = 0 ] || { echo "run as root"; exit 1; }; }
bundle_version() {
  if [ -f release.json ]; then sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' release.json | head -1
  else cat VERSION; fi
}
# key id: first 8 bytes of the sha256 of the raw ed25519 key, hex (as sanset prints it)
keyids() { sed -n 's/^sanset-release-key ed25519 //p' "$1" | while read -r k; do
  printf '%s' "$k" | base64 -d | sha256sum | cut -c1-16; done; }

# link TARGET NAME: a symlink, unless NAME already exists.
link() { [ -e "$2" ] || [ -L "$2" ] || ln -s "$1" "$2"; }

# Copy this bundle's own files (those it lists, nothing added on site) to the
# agent's release store, so a rollback to it needs no file.
register() {
  local v dest
  v=$(bundle_version)
  dest=$STATE/releases/$v
  rm -rf "$dest.tmp" && mkdir -p "$dest.tmp"
  local files=(SHA256SUMS)
  [ -f release.json ] && files+=(release.json release.sig)
  while read -r _ f; do files+=("$f"); done < SHA256SUMS
  cp --parents -p -- "${files[@]}" "$dest.tmp/"
  rm -rf "$dest" && mv "$dest.tmp" "$dest"
  echo "$v" > "$STATE/installed.tmp" && mv "$STATE/installed.tmp" "$STATE/installed"
  echo "registered $v as installed ($dest)"
}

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
    # SELinux (RHEL): k3s needs the k3s-selinux policy, from the bundle (needs
    # container-selinux from the RHEL repo), and runs with --selinux.
    if command -v getenforce > /dev/null && [ "$(getenforce)" != Disabled ]; then
      if ! rpm -q k3s-selinux > /dev/null 2>&1; then
        rpms=(k3s/k3s-selinux-*.rpm)
        [ -f "${rpms[0]}" ] || { echo "SELinux is on and this bundle has no k3s-selinux RPM (K3S_SELINUX=0)"; exit 1; }
        dnf install -y --disablerepo='*' "./${rpms[0]}" || {
          echo "k3s-selinux needs container-selinux: dnf install container-selinux (RHEL AppStream), then run this again"
          exit 1
        }
      fi
      extra="$extra --selinux"
    fi
    INSTALL_K3S_SKIP_DOWNLOAD=true INSTALL_K3S_SKIP_SELINUX_RPM=true INSTALL_K3S_EXEC="server $extra $*" sh k3s/install.sh
    echo "k3s $(cat k3s/VERSION) installed; now run ./install.sh k3s on this node"
    ;;
  agent)
    need_root
    verify
    [ -f bin/sanset ] || { echo "this bundle has no bin/sanset (built before upgrades existed)"; exit 1; }
    port=${AGENT_PORT:-9440}
    # The binary, as sanset-upgrade (that name means "sanset upgrade"); also on
    # sudo's PATH on RHEL, which leaves out /usr/local/bin.
    install -D -m 0755 bin/sanset "$ROOT/usr/local/bin/sanset-upgrade"
    mkdir -p "$ROOT/usr/bin"
    link /usr/local/bin/sanset-upgrade "$ROOT/usr/bin/sanset-upgrade"
    # Helm: always ours in /usr/local/lib/sanset; /usr/local/bin/helm only if the node has none.
    install -D -m 0755 bin/helm "$ROOT/usr/local/lib/sanset/helm"
    if [ -n "$ROOT" ] || ! command -v helm > /dev/null; then
      link /usr/local/lib/sanset/helm "$ROOT/usr/local/bin/helm"
    fi
    # Trust: the first install trusts the key carried in with the bundle.
    if [ -s "$KEYS" ]; then
      echo "release keys kept: $(keyids "$KEYS" | tr '\n' ' ')"
    elif [ -f release.pub ]; then
      install -D -m 0644 release.pub "$KEYS"
      echo "trusting release key $(keyids "$KEYS" | tr '\n' ' ')- check it against the one you were given"
    else
      echo "WARNING: this bundle is not signed (no release.pub): upgrades will be refused until a key is"
      echo "         trusted with ./install.sh trust-key FILE"
    fi
    conf=$ROOT/etc/sanset/upgrade-agent.yaml
    if [ -f "$conf" ]; then
      echo "kept $conf"
    else
      install -d "$ROOT/etc/sanset"
      sed -e "s/^namespace: .*/namespace: ${NAMESPACE:-sanset}/" -e "s/^release: .*/release: ${RELEASE:-sanset}/" \
        -e "s/^port: .*/port: $port/" upgrade-agent.yaml > "$conf"
      chmod 0644 "$conf"
    fi
    install -d -m 0700 "$STATE" "$STATE/releases"
    register
    install -D -m 0644 sanset-upgrade-agent.service "$ROOT/etc/systemd/system/sanset-upgrade-agent.service"
    [ -n "$ROOT" ] && { echo "ROOT set: systemd and firewalld left alone"; exit 0; }
    command -v restorecon > /dev/null && restorecon -R /usr/local/bin/sanset-upgrade /usr/local/lib/sanset \
      /etc/sanset /etc/systemd/system/sanset-upgrade-agent.service "$STATE" || true
    if systemctl is-active -q firewalld 2> /dev/null; then
      # The other agents and this node's api pod call the agent here.
      firewall-cmd -q --permanent --add-port="$port/tcp" && firewall-cmd -q --reload
      echo "firewalld: opened $port/tcp"
    fi
    systemctl daemon-reload
    systemctl enable --now sanset-upgrade-agent.service
    systemctl restart sanset-upgrade-agent.service
    echo "upgrade agent running on port $port; status: sanset-upgrade status"
    ;;
  upgrade)
    file=${2:-../$(basename "$PWD").tar.gz}
    [ -f "$file" ] || { echo "usage: ./install.sh upgrade [sanset-bundle-<version>.tar.gz] (the packed file; $file not found)"; exit 2; }
    [ -x /usr/local/bin/sanset-upgrade ] || { echo "no upgrade agent on this node: run ./install.sh agent first"; exit 1; }
    exec /usr/local/bin/sanset-upgrade apply "$file"
    ;;
  trust-key)
    need_root
    key=${2:?usage: ./install.sh trust-key FILE}
    id=$(keyids "$key")
    [ -n "$id" ] || { echo "$key: not a sanset release public key"; exit 1; }
    install -d "$(dirname "$KEYS")"
    while read -r line; do
      case $line in sanset-release-key\ *) grep -qxF "$line" "$KEYS" 2> /dev/null || echo "$line" >> "$KEYS" ;; esac
    done < "$key"
    chmod 0644 "$KEYS"
    echo "trusting key $(echo "$id" | tr '\n' ' ')on this node; now trusted: $(keyids "$KEYS" | tr '\n' ' ')"
    ;;
  *) awk 'NR > 1 && /^#/ { print; next } NR > 1 { exit }' "$(basename "$0")"; exit 2 ;;
esac

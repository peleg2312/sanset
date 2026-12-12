#!/usr/bin/env bash
# Runs ON SITE, inside the unpacked bundle. Makes no outbound calls.
# EASIEST: the whole 3-node cluster from node 1 in one command (cluster.sh):
#   cp cluster.env.example cluster.env; cp site-values.example.yaml site-values.yaml  (fill both in)
#   sudo ./install.sh cluster                checks, k3s on all 3 nodes, images, agents, Helm, summary
#   sudo ./install.sh check                  read-only checks of this node
#   sudo ./install.sh status                 health summary
#   sudo ./install.sh support                read-only tarball of logs and state (no Secrets) for troubleshooting
#   sudo ./install.sh node init|join         one node only (what cluster runs on each node)
# The single steps below are what cluster does for you:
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
#   ./install.sh agent                       install the upgrade agent on this node (run on every node,
#                                            after k3s-node; NAMESPACE, RELEASE, AGENT_PORT if not
#                                            sanset, sanset, 9440); also puts helm in /usr/local/bin
#   NODES="ip ip ip" ./install.sh firewall   open the k3s ports and trust the pod/service networks
#                                            and the nodes again (preflight does it; cluster re-runs it)
#   ./install.sh agent-firewall              let only the nodes and the pod network reach the agent port
#                                            again (after adding a node; agent does it too)
#   ./install.sh upgrade [FILE]              upgrade to this bundle: sanset-upgrade apply FILE
#                                            (default ../sanset-bundle-<version>.tar.gz)
#   ./install.sh trust-key FILE              trust another release key on this node (key change)
# Then: helm upgrade --install sanset sanset-*.tgz -n sanset --create-namespace -f my-values.yaml
#   (with push: --set global.imageRegistry=$REGISTRY). Upgrades after that: docs/upgrades.md.
set -euo pipefail
cd "$(dirname "$0")"
ENGINE=${ENGINE:-docker}
# Full path: sudo's secure_path usually leaves out /usr/local/bin.
K3S_BIN=/usr/local/bin/k3s
# The chart's NodePorts (UI, vmauth for Grafana). Change with the values.
NODEPORTS=${NODEPORTS:-"30081 30427"}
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

# k3s_cluster_cidr: the pod network(s) from k3s' config.yaml
# (cluster-cidr: "a,b" or a list), one per line; 10.42.0.0/16 when not set.
k3s_cluster_cidr() { k3s_cidr cluster-cidr 10.42.0.0/16; }
# k3s_service_cidr: the service network(s), 10.43.0.0/16 when not set.
k3s_service_cidr() { k3s_cidr service-cidr 10.43.0.0/16; }

# k3s_cidr KEY DEFAULT: a CIDR setting of k3s' config.yaml (K3S_CONFIG), one per line.
k3s_cidr() {
  local key=$1 def=$2 f=${K3S_CONFIG:-/etc/rancher/k3s/config.yaml} out=""
  if [ -f "$f" ]; then
    out=$(awk -v k="$key" '
      index($0, k ":") == 1 { v=$0; sub(/^[^:]*:[ \t]*/, "", v); inlist=(v==""); if (!inlist) print v; next }
      inlist && /^[ \t]*-/ { v=$0; sub(/^[ \t]*-[ \t]*/, "", v); print v; next }
      { inlist=0 }' "$f" | tr -d "\"'" | tr ',' '\n' | sed 's/^[ \t]*//; s/[ \t]*$//; /^$/d')
  fi
  if [ -n "$out" ]; then echo "$out"; else echo "$def"; fi
}

# trusted_sources: what firewalld trusts on a node: the pod and service
# networks, and the nodes (NODES="ip ip ip"). Node to node: a pod reached
# through a NodePort or the virtual IP on another node arrives from the first
# node's own address when flannel runs host-gw (plain routing, no VXLAN), and
# firewalld does not forward that from its public zone.
trusted_sources() {
  k3s_cluster_cidr
  k3s_service_cidr
  tr -s ' ,' '\n' <<< "${NODES:-}" | sed '/^$/d'
}

# agent_node_ips: the IPs of every node (AGENT_NODE_IPS="ip ip ip" overrides),
# one per line, read from k3s.
agent_node_ips() {
  if [ -n "${AGENT_NODE_IPS:-}" ]; then tr -s ' ,' '\n' <<< "$AGENT_NODE_IPS" | sed '/^$/d'; return; fi
  "$K3S_BIN" kubectl get nodes -o \
    jsonpath='{range .items[*]}{range .status.addresses[?(@.type=="InternalIP")]}{.address}{"\n"}{end}{end}' 2> /dev/null
}

# agent_rich_rules PORT SOURCE...: the firewalld rich rules that let only
# these sources reach the agent port, in firewalld's own listing format.
agent_rich_rules() {
  local port=$1 src fam
  shift
  for src in "$@"; do
    [ -n "$src" ] || continue
    case $src in *:*) fam=ipv6 ;; *) fam=ipv4 ;; esac
    echo "rule family=\"$fam\" source address=\"$src\" port port=\"$port\" protocol=\"tcp\" accept"
  done | sort -u
}

# agent_firewall PORT: the agent port only from the nodes and the pod
# network; the old rule that opened it to everyone goes, and so do rules
# for nodes that left. Run again after adding a node (./install.sh agent-firewall).
agent_firewall() {
  local port=$1 r want
  systemctl is-active -q firewalld 2> /dev/null || {
    echo "firewalld not running: allow $port/tcp only from the nodes and $(k3s_cluster_cidr | tr '\n' ' ')in your firewall"
    return 0
  }
  local nodes
  nodes=$(agent_node_ips || true)
  [ -n "$nodes" ] || echo "WARNING: could not list the nodes (k3s not up?): the other agents are let in only after ./install.sh agent-firewall"
  # shellcheck disable=SC2046,SC2086
  want=$(agent_rich_rules "$port" $nodes $(k3s_cluster_cidr))
  if firewall-cmd -q --permanent --query-port="$port/tcp"; then
    firewall-cmd -q --permanent --remove-port="$port/tcp"
    echo "firewalld: closed $port/tcp to everyone"
  fi
  { firewall-cmd --permanent --list-rich-rules | grep -F "port port=\"$port\" protocol=\"tcp\" accept" || true; } |
    while read -r r; do grep -qxF "$r" <<< "$want" || firewall-cmd -q --permanent --remove-rich-rule="$r"; done
  while read -r r; do firewall-cmd -q --permanent --add-rich-rule="$r"; done <<< "$want"
  firewall-cmd -q --reload
  # shellcheck disable=SC2001
  echo "firewalld: $port/tcp open only to: $(sed 's/.*address="\([^"]*\)".*/\1/' <<< "$want" | tr '\n' ' ')"
}

# node_firewall: open what k3s needs between the nodes (firewalld or ufw):
# API server, etcd, kubelet, flannel VXLAN, the NodePorts; trust the pod and
# service networks and the other nodes (trusted_sources). Safe to run again.
node_firewall() {
  local tcp="6443 2379-2380 10250" p trusted
  trusted=$(trusted_sources | tr '\n' ' ')
  if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    for p in $tcp $NODEPORTS; do firewall-cmd --permanent --add-port="$p/tcp" >/dev/null; done
    firewall-cmd --permanent --add-port=8472/udp >/dev/null
    for p in $trusted; do
      firewall-cmd -q --permanent --zone=trusted --query-source="$p" ||
        firewall-cmd --permanent --zone=trusted --add-source="$p" >/dev/null
    done
    firewall-cmd --reload >/dev/null
    echo "preflight: firewalld opened $tcp $NODEPORTS/tcp, 8472/udp; trusted $trusted"
  elif command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
    for p in $tcp $NODEPORTS; do ufw allow "${p/-/:}/tcp" >/dev/null; done
    ufw allow 8472/udp >/dev/null
    for p in $trusted; do ufw allow from "$p" >/dev/null; done
    echo "preflight: ufw opened $tcp $NODEPORTS/tcp, 8472/udp; allowed $trusted"
  else
    echo "preflight: no active firewalld or ufw; make sure the network allows $tcp $NODEPORTS/tcp and 8472/udp between nodes"
  fi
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
  node_firewall
  # SELinux enforcing (RHEL, Rocky): k3s needs its policy, from the bundle.
  if command -v getenforce >/dev/null && [ "$(getenforce)" = Enforcing ]; then
    if ! rpm -q k3s-selinux >/dev/null 2>&1; then
      rpm -q container-selinux >/dev/null 2>&1 ||
        fail "SELinux is enforcing and container-selinux is missing. Install it from the site's RHEL/Rocky repo (dnf install container-selinux), then run again"
      local el rpmf
      el=$(rpm -E '%{rhel}' 2>/dev/null || true)
      rpmf=""
      for f in k3s/selinux/k3s-selinux-*.el"${el}".noarch.rpm; do [ -f "$f" ] && { rpmf=$f; break; }; done
      [ -n "$rpmf" ] || fail "SELinux is enforcing and the bundle has no k3s-selinux rpm for el${el} (k3s/selinux/)"
      rpm -i "$rpmf"
      echo "preflight: installed $(basename "$rpmf")"
    fi
    # Folders made before the policy came (a separate /var/lib/rancher mount,
    # an earlier try) keep the wrong labels; the policy's own relabel misses them.
    command -v restorecon > /dev/null && restorecon -R /var/lib/rancher /etc/rancher 2> /dev/null || true
    if ! grep -qs '^selinux:' /etc/rancher/k3s/config.yaml; then
      k3s_config_add "selinux: true"
    fi
  fi
  tune_node
  echo "preflight ok"
}

# k3s_why: after k3s failed to start, its last errors and what they usually mean.
k3s_why() {
  local log
  log=$(journalctl -u k3s --no-pager -n 300 2> /dev/null | grep -E 'level=(fatal|error)' | tail -5)
  echo "k3s did not start. Its last errors (journalctl -u k3s -n 300):" >&2
  printf '    %s\n' "${log//$'\n'/$'\n'    }" >&2
  case $log in
    *cgroup\ v1*|*cgroupv1*|*CgroupV1*) echo "  -> cgroup v1 (RHEL 8): switch the node to cgroup v2 (docs/offline-install.md), or run again: the install now allows v1" >&2 ;;
    *"no bootstrap data"*) echo "  -> a first start failed earlier: run the install again (it starts etcd fresh on a node that was never Ready)" >&2 ;;
    *"bootstrap data already found and encrypted with different token"*) echo "  -> the token differs from the cluster's: use the join line printed on node 1" >&2 ;;
    *selinux*|*SELinux*) echo "  -> SELinux: rpm -q container-selinux k3s-selinux; ausearch -m avc -ts recent" >&2 ;;
    *"address already in use"*) echo "  -> a port k3s needs is taken: ss -ltnp | grep -E ':(6443|2379|2380|10250)'" >&2 ;;
  esac
}

# SYSCTL_FILE: kernel settings for a k3s node (docs/deploy.md "Node tuning").
SYSCTL_FILE=${SYSCTL_FILE:-/etc/sysctl.d/90-sanset.conf}

# sanset_sysctls: the settings, one "key = value" per line.
#  - inotify: RHEL's 128 instances per user run out with kubelet, containerd and
#    pods watching files ("too many open files" from kubectl logs -f, failed starts).
#  - overcommit/panic: what the kubelet expects (k3s CIS hardening guide); with
#    overcommit 1 a Go or VictoriaMetrics mmap never fails while RAM is free.
#  - min_free_kbytes is left to the kernel; swappiness comes from tuned.
sanset_sysctls() {
  cat << 'SYSCTL'
fs.inotify.max_user_instances = 8192
fs.inotify.max_user_watches = 1048576
vm.overcommit_memory = 1
vm.panic_on_oom = 0
kernel.panic = 10
kernel.panic_on_oops = 1
SYSCTL
}

# tuned_profile: Red Hat's profile for this machine: virtual-guest in a VM
# (throughput-performance plus lower swappiness), throughput-performance on metal.
tuned_profile() {
  local v
  v=$(systemd-detect-virt 2> /dev/null) || true # prints "none" and fails on metal
  case ${v:-none} in
    none) echo throughput-performance ;;
    *) echo virtual-guest ;;
  esac
}

# tune_node: tuned profile and kernel settings. SKIP_TUNING=1 leaves both alone.
tune_node() {
  [ "${SKIP_TUNING:-0}" = 1 ] && { echo "preflight: SKIP_TUNING set, node tuning left alone"; return 0; }
  local want cur
  if command -v tuned-adm > /dev/null; then
    want=$(tuned_profile)
    systemctl enable --now tuned > /dev/null 2>&1 || true
    cur=$(tuned-adm active 2> /dev/null | sed -n 's/^Current active profile: //p')
    if [ "$cur" != "$want" ]; then
      tuned-adm profile "$want" && echo "preflight: tuned profile $want (was ${cur:-none})"
    fi
  else
    echo "preflight: no tuned (dnf install tuned, then run again) - swappiness and I/O left at defaults"
  fi
  install -d "$(dirname "$SYSCTL_FILE")"
  # Not cmp: diffutils is not on every minimal RHEL.
  if [ "$(sanset_sysctls)" != "$(cat "$SYSCTL_FILE" 2> /dev/null)" ]; then
    sanset_sysctls > "$SYSCTL_FILE"
    sysctl -q -p "$SYSCTL_FILE" > /dev/null || echo "preflight: some kernel settings could not be applied (see sysctl -p $SYSCTL_FILE)"
    echo "preflight: kernel settings in $SYSCTL_FILE"
  fi
}

case ${1:-} in
  cluster | check | node | status | support) exec ./cluster.sh "$@" ;;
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
    # No proxy for k3s: its installer copies any proxy variable of this shell
    # (sudo -i reads /etc/environment) into k3s' service, and containerd and the
    # node would then send cluster traffic to it. Nothing here needs the internet.
    if ! env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY -u all_proxy -u ALL_PROXY \
      -u no_proxy -u NO_PROXY -u CONTAINERD_HTTP_PROXY -u CONTAINERD_HTTPS_PROXY -u CONTAINERD_NO_PROXY \
      INSTALL_K3S_SKIP_SELINUX_RPM=true INSTALL_K3S_SKIP_DOWNLOAD=true INSTALL_K3S_EXEC="server $extra $*" sh k3s/install.sh; then
      k3s_why
      exit 1
    fi
    # k3s' installer skips the start when its unit file did not change (a re-run
    # after a failed first start, or k3s stuck restarting): restart it here.
    if ! systemctl is-active -q k3s; then
      systemctl restart k3s || { k3s_why; exit 1; }
    fi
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
    # The other agents and the api pods call the agent here; nobody else.
    agent_firewall "$port"
    [ -f /var/lib/rancher/k3s/server/tls/server-ca.key ] ||
      echo "NOTE: no k3s server CA on this node: set tls_cert/tls_key/tls_ca in $conf (docs/upgrades.md, Agent security)"
    systemctl daemon-reload
    systemctl enable --now sanset-upgrade-agent.service
    systemctl restart sanset-upgrade-agent.service
    echo "upgrade agent running on port $port (HTTPS); status: sanset-upgrade status"
    ;;
  firewall)
    need_root
    node_firewall
    ;;
  agent-firewall)
    need_root
    agent_firewall "${AGENT_PORT:-9440}"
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

#!/usr/bin/env bash
# The 3-node install in one command. Runs ON SITE, as root, inside the unpacked
# bundle on node 1, and makes no outbound calls. Called through install.sh:
#   cp cluster.env.example cluster.env && vi cluster.env   # 3 node IPs, VIP, values file
#   sudo ./install.sh cluster
#
#   ./install.sh cluster        the whole cluster from node 1: checks every node, installs
#                               k3s (embedded etcd) on node 1, joins nodes 2 and 3 over SSH
#                               (or prints a one-liner to paste there), loads the images,
#                               installs the upgrade agents, runs Helm, prints a health
#                               summary. Safe to run again: what is done is kept.
#   ./install.sh check          read-only checks of this node (CPU, RAM, disk, swap, clock,
#                               hostname, DNS, SELinux, firewall, ports); changes nothing
#   ./install.sh node init|join set up this node only (cluster does it; the join one-liner
#                               runs "node join")
#   ./install.sh status         health summary of the cluster and SANset
#   ./install.sh support        read-only tarball of logs and state from the nodes (no Secrets)
# Plain-language guide: docs/deploy.md "Install the 3 nodes".
set -euo pipefail
cd "$(dirname "$0")"
BUNDLE=$PWD

K3S_BIN=${K3S_BIN:-/usr/local/bin/k3s}
CLUSTER_ENV=${CLUSTER_ENV:-$BUNDLE/cluster.env}
# The sanset drop-in for k3s' config (k3s reads config.yaml.d/*.yaml after config.yaml).
DROPIN=${DROPIN:-/etc/rancher/k3s/config.yaml.d/50-sanset.yaml}
# Ports k3s and SANset listen on (checked free before k3s is installed).
PORTS="6443 2379 2380 10250 9440 30081 30427"

# Minimums. The layout (docs/deploy.md "Layout on 3 nodes") is sized for 16 vCPU,
# 32 GiB and 600 GB per node; less works for a lab, much less does not.
# The *_MIN values can be lowered for a lab (environment or cluster.env).
CPU_OK=16 CPU_MIN=${CPU_MIN:-8}
MEM_OK_GIB=30 MEM_MIN_GIB=${MEM_MIN_GIB:-24} # a 32 GiB VM shows about 31 GiB
DISK_OK_GB=450 DISK_MIN_GB=${DISK_MIN_GB:-100} # free, where /var/lib/rancher lives

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
k() { "$K3S_BIN" kubectl "$@"; }

# ---------------------------------------------------------------- settings

# load_env: cluster.env (if there), then defaults. Values already in the
# environment win, so the join one-liner needs no file.
ENV_VARS="NODES VIP VIP_INTERFACE VALUES SSH_USER JOIN CREDENTIALS_DIR CA_DIR TLS_CERT TLS_KEY NAMESPACE RELEASE WAIT_MINUTES FLANNEL_BACKEND"
load_env() {
  local v
  local -A keep=()
  for v in $ENV_VARS; do [ -n "${!v+x}" ] && keep[$v]=${!v}; done
  if [ -f "$CLUSTER_ENV" ]; then
    # shellcheck disable=SC1090
    . "$CLUSTER_ENV"
  fi
  for v in "${!keep[@]}"; do printf -v "$v" '%s' "${keep[$v]}"; done
  NODES=${NODES:-}
  VIP=${VIP:-}
  VIP_INTERFACE=${VIP_INTERFACE:-}
  VALUES=${VALUES:-site-values.yaml}
  SSH_USER=${SSH_USER:-root}
  JOIN=${JOIN:-ssh}
  CREDENTIALS_DIR=${CREDENTIALS_DIR:-}
  CA_DIR=${CA_DIR:-}
  TLS_CERT=${TLS_CERT:-}
  TLS_KEY=${TLS_KEY:-}
  NAMESPACE=${NAMESPACE:-sanset}
  RELEASE=${RELEASE:-sanset}
  WAIT_MINUTES=${WAIT_MINUTES:-15}
  read -ra NODE_LIST <<< "${NODES//,/ }"
}

# check_env: the settings make sense (no I/O beyond the values file).
check_env() {
  local n=${#NODE_LIST[@]} ip
  [ "$n" -gt 0 ] || die "set NODES in $CLUSTER_ENV: the 3 node IPs, node 1 (this one) first"
  [ "$n" = 1 ] || [ "$n" = 3 ] || die "NODES has $n IPs: use 3 (or 1 for a lab). 2 servers cannot survive losing either (etcd needs a majority)"
  for ip in "${NODE_LIST[@]}"; do
    is_ipv4 "$ip" || die "NODES: '$ip' is not an IPv4 address (use the IPs, not names)"
  done
  [ "$(printf '%s\n' "${NODE_LIST[@]}" | sort -u | wc -l)" = "$n" ] || die "NODES lists an IP twice"
  if [ -n "$VIP" ]; then
    is_ipv4 "$VIP" || die "VIP: '$VIP' is not an IPv4 address"
    [ -n "$VIP_INTERFACE" ] || die "VIP is set: set VIP_INTERFACE too (the nodes' network card, e.g. ens192)"
    case " ${NODE_LIST[*]} " in *" $VIP "*) die "VIP $VIP is one of the nodes: it must be a free address" ;; esac
  fi
  case $JOIN in ssh | manual) ;; *) die "JOIN is '$JOIN': use ssh or manual" ;; esac
}

# same_file A B: same bytes. Not cmp: diffutils is not on every minimal RHEL.
same_file() { [ "$(sha256sum < "$1")" = "$(sha256sum < "$2")" ]; }

is_ipv4() {
  local IFS=. o
  # shellcheck disable=SC2206
  local p=($1)
  [[ $1 =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 1
  for o in "${p[@]}"; do [ "$o" -le 255 ] || return 1; done
}

# my_ip: the NODES address that sits on this machine ("" if none).
my_ip() {
  local ip mine
  mine=$(ip -o -4 addr show 2> /dev/null | awk '{print $4}' | cut -d/ -f1)
  for ip in "${NODE_LIST[@]}"; do
    grep -qxF "$ip" <<< "$mine" && { echo "$ip"; return; }
  done
}

# current_flannel: the backend this node's cluster already uses ("" before k3s
# was set up here). A cluster never changes backend on a re-run: nodes with
# different backends cannot reach each other's pods.
current_flannel() {
  [ -f "$DROPIN" ] || return 0
  local b
  b=$(sed -n 's/^flannel-backend: *//p' "$DROPIN" | head -1)
  echo "${b:-vxlan}"
}

# pick_flannel: the backend in use (a re-run never switches), else vxlan, k3s'
# default. vxlan wraps pod traffic in node-to-node UDP, so it passes anything that
# filters by IP between the VMs (NSX SpoofGuard, a distributed firewall by IP,
# switch IP source guard): proven in the offline rig, where such a filter dropped
# every host-gw packet and pods on different nodes could not reach each other
# (DNS timeouts, api never ready). FLANNEL_BACKEND=host-gw (plain routing: less
# CPU per packet) only when every node is on node 1's own subnet.
pick_flannel() {
  local cur ip
  cur=$(current_flannel)
  [ -n "$cur" ] && { echo "$cur"; return; }
  case ${FLANNEL_BACKEND:-vxlan} in
    host-gw)
      for ip in "${NODE_LIST[@]}"; do
        on_link "$ip" || { echo "FLANNEL_BACKEND=host-gw needs every node on node 1's subnet ($ip is routed): using vxlan" >&2; echo vxlan; return; }
      done
      echo host-gw ;;
    *) echo "${FLANNEL_BACKEND:-vxlan}" ;;
  esac
}

# k3s_cidrs: k3s' IPv4 pod and service networks (config.yaml, else 10.42.0.0/16 10.43.0.0/16).
k3s_cidrs() {
  local f=${K3S_CONFIG:-/etc/rancher/k3s/config.yaml} k v found
  for k in cluster-cidr:10.42.0.0/16 service-cidr:10.43.0.0/16; do
    found=""
    if [ -f "$f" ]; then
      for v in $(sed -n "s/^${k%%:*}: *//p" "$f" | tr -d "\"'" | tr ',' ' '); do
        [[ $v == *:* ]] || { echo "$v"; found=1; }
      done
    fi
    [ -n "$found" ] || echo "${k#*:}"
  done
}

# site_addrs: this machine's IPv4 addresses on the site network (not k3s' own interfaces).
site_addrs() {
  ip -o -4 addr show 2> /dev/null | awk '$2 !~ /^(lo|cni0|flannel|kube-ipvs|veth)/ {print $4}' | cut -d/ -f1
}

# ip4num A.B.C.D: the address as one number.
ip4num() {
  local IFS=. a b c d
  read -r a b c d <<< "$1"
  echo $(((a << 24) + (b << 16) + (c << 8) + d))
}

# in_cidr IP NET/BITS: IP is inside NET.
in_cidr() {
  local bits=${2#*/} mask
  is_ipv4 "$1" && is_ipv4 "${2%/*}" || return 1
  mask=$(((0xFFFFFFFF << (32 - bits)) & 0xFFFFFFFF))
  [ $(($(ip4num "$1") & mask)) = $(($(ip4num "${2%/*}") & mask)) ]
}

# on_link IP: IP is reached directly (same subnet), not through a router.
on_link() { ip route get "$1" 2> /dev/null | head -1 | grep -qv ' via '; }

# new_token: 64 hex characters for k3s' cluster token.
new_token() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }

# current_token: the token this cluster already uses, if any (re-runs keep it).
current_token() {
  local t=""
  [ -f "$DROPIN" ] && t=$(sed -n 's/^token: *"\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "$DROPIN" | head -1)
  [ -z "$t" ] && [ -f /var/lib/rancher/k3s/server/token ] && t=$(cat /var/lib/rancher/k3s/server/token)
  echo "$t"
}

# render_dropin ROLE MY_IP TOKEN SERVER NODE...: the k3s config this node gets.
# Kubelet reservations and etcd snapshots are the layout's (docs/deploy.md).
render_dropin() {
  local role=$1 me=$2 token=$3 server=$4 n
  shift 4
  echo "# Written by the SANset bundle (./install.sh cluster). Re-running it rewrites this file."
  echo "token: \"$token\""
  echo "node-ip: $me"
  echo "tls-san+:"
  for n in "$@"; do echo "  - $n"; done
  [ "$role" = join ] && echo "server: $server"
  cat << 'YAML'
write-kubeconfig-mode: "0600"
# SANset needs no ingress controller: the UI is on the virtual IP / NodePort.
disable+:
  - traefik
kubelet-arg+:
  - system-reserved=cpu=1,memory=2Gi,ephemeral-storage=10Gi
  - kube-reserved=cpu=1,memory=2Gi
  - eviction-hard=memory.available<500Mi,nodefs.available<10%,imagefs.available<10%
YAML
  # Kubernetes 1.35+ refuses cgroup v1 (RHEL 8's default) unless told otherwise.
  # Inside the one kubelet-arg list: a second list would be a duplicate YAML key.
  cgroup_v2 || echo "  - fail-cgroupv1=false # cgroup v1 here (RHEL 8): allowed until switched to v2"
  cat << 'YAML'
etcd-snapshot-schedule-cron: "0 */6 * * *"
etcd-snapshot-retention: 28
YAML
  echo "flannel-backend: ${FLANNEL_BACKEND:-vxlan}"
}

# cgroup_v2: this node runs the unified cgroup hierarchy (CGROUP_FS for tests).
cgroup_v2() { [ "$(stat -fc %T "${CGROUP_FS:-/sys/fs/cgroup}" 2> /dev/null)" = cgroup2fs ]; }

# ---------------------------------------------------------------- checks

# judge VALUE OK MIN: ok, WARN or FAIL for a number that should be at least OK.
judge() {
  if [ "$1" -ge "$2" ]; then echo ok; elif [ "$1" -ge "$3" ]; then echo WARN; else echo FAIL; fi
}

CHECK_FAILS=0 CHECK_WARNS=0
# line STATE TEXT [HINT]
line() {
  printf '  %-4s  %s\n' "$1" "$2"
  [ -n "${3:-}" ] && [ "$1" != ok ] && printf '        -> %s\n' "$3"
  case $1 in FAIL) CHECK_FAILS=$((CHECK_FAILS + 1)) ;; WARN) CHECK_WARNS=$((CHECK_WARNS + 1)) ;; esac
  return 0
}

# node_name: the name k3s gives this node: the kernel hostname, lowercased (k3s
# lowercases it). uname, not hostname: minimal RHEL images can lack the hostname tool.
node_name() { uname -n | tr '[:upper:]' '[:lower:]'; }

# valid_node_name NAME: Kubernetes node names are lowercase DNS names.
valid_node_name() {
  [[ $1 =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$ ]] && [ ${#1} -le 253 ]
}

# check: read-only checks of this node. Returns 1 if anything must be fixed first.
check() {
  CHECK_FAILS=0 CHECK_WARNS=0
  local host el os cpu mem disk dir me used p k3s_up=0
  host=$(node_name)
  echo "Checks on $host"
  if [ "$(id -u)" = 0 ]; then line ok "running as root"; else line FAIL "not root" "run with sudo"; fi

  # shellcheck disable=SC1091
  os=$(. /etc/os-release 2> /dev/null && echo "${ID:-?} ${VERSION_ID:-?}")
  el=$(rpm -E '%{rhel}' 2> /dev/null || true)
  case $os in
    rhel\ [89]* | rocky\ [89]* | almalinux\ [89]* | ol\ [89]* | rhel\ 10* | rocky\ 10*) line ok "OS $os" ;;
    *) line WARN "OS $os" "made for RHEL/Rocky 8 or 9; other Linux works but is not what the site runs" ;;
  esac

  cpu=$(nproc)
  line "$(judge "$cpu" "$CPU_OK" "$CPU_MIN")" "CPU: $cpu cores (layout wants $CPU_OK)" "give the VM $CPU_OK vCPU"
  mem=$(awk '/^MemTotal:/ {printf "%d", $2/1048576}' /proc/meminfo)
  line "$(judge "$mem" "$MEM_OK_GIB" "$MEM_MIN_GIB")" "RAM: $mem GiB (layout wants 32 GiB VMs)" "give the VM 32 GiB, fully reserved"
  dir=/var/lib/rancher
  [ -d "$dir" ] || dir=/var/lib
  disk=$(df -BG --output=avail "$dir" | tail -1 | tr -dc 0-9)
  line "$(judge "$disk" "$DISK_OK_GB" "$DISK_MIN_GB")" "disk: $disk GB free for $dir (built-in metrics need ~430 GB)" \
    "grow the disk, or use your own VictoriaMetrics (docs/deploy.md) which needs ~70 GB"

  if [ -n "$(swapon --noheadings 2> /dev/null)" ]; then
    line FAIL "swap is on" "swapoff -a, and remove the swap line from /etc/fstab"
  else line ok "swap off"; fi
  if command -v timedatectl > /dev/null; then
    if [ "$(timedatectl show -p NTPSynchronized --value 2> /dev/null)" = yes ]; then line ok "clock NTP-synchronized"
    else line FAIL "clock not NTP-synchronized" "point chronyd at the site NTP servers (/etc/chrony.conf), systemctl restart chronyd, wait a minute"; fi
  else line WARN "no timedatectl: cannot tell if the clock is synced" "make sure chronyd/ntpd runs"; fi
  if cgroup_v2; then line ok "cgroup v2"
  else line WARN "cgroup v1 (RHEL 8 default): k3s is set to allow it" "better: switch to v2 before installing: grubby --update-kernel=ALL --args=systemd.unified_cgroup_hierarchy=1, reboot"; fi
  if findmnt -no OPTIONS /tmp 2> /dev/null | tr ',' '\n' | grep -qx noexec; then
    line FAIL "/tmp is mounted noexec" "remount /tmp without noexec (k3s runs helpers from it)"
  else line ok "/tmp allows exec"; fi
  # Inodes: containerd's image layers are many small files; a filesystem made
  # with few inodes (ext4 -T largefile) fills up with GBs still free.
  local inodes
  inodes=$(df -i --output=iavail "$dir" 2> /dev/null | tail -1 | tr -dc 0-9)
  if [ -n "$inodes" ] && [ "$inodes" -gt 0 ] && [ "$inodes" -lt 1000000 ]; then
    line WARN "only $inodes free inodes for $dir" "images and VictoriaMetrics need many files: use XFS (RHEL default) or more inodes"
  fi
  # A proxy in the environment goes into k3s' service file (its installer copies
  # it). Nothing is pulled from the internet, so it is never needed here.
  local pv
  pv=$(env | grep -iE '^(https?|all)_proxy=.' | cut -d= -f1 | tr '\n' ' ' || true)
  if [ -n "$pv" ]; then
    line WARN "proxy set in the environment ($pv)" "k3s is installed without it (nothing here needs the internet); SANset pods never see it"
  fi

  if ! valid_node_name "$host"; then
    line FAIL "hostname '$host' is not a valid Kubernetes node name" "lowercase letters, digits, '-' and '.': hostnamectl set-hostname sanset-01"
  elif [[ $host == localhost* ]]; then
    line FAIL "hostname is '$host'" "give each node its own name: hostnamectl set-hostname sanset-01"
  else line ok "hostname $host"; fi
  if getent hosts "$host" > /dev/null; then line ok "hostname resolves"
  else line WARN "hostname $host does not resolve" "add it to DNS or /etc/hosts (k3s uses the node IP, so this is not blocking)"; fi
  if grep -q '^nameserver' /etc/resolv.conf 2> /dev/null; then line ok "DNS server set in /etc/resolv.conf"
  else line WARN "no nameserver in /etc/resolv.conf" "pods resolve the sources' names through it: add the site DNS servers"; fi
  if ip route show default 2> /dev/null | grep -q .; then line ok "default route"
  else line WARN "no default route" "k3s needs one to pick its network card: add one (any gateway on the node subnet)"; fi

  if [ ${#NODE_LIST[@]} -gt 0 ]; then
    me=$(my_ip)
    if [ -n "$me" ]; then line ok "node IP $me (from NODES)"
    else line FAIL "none of NODES (${NODE_LIST[*]}) is on this machine" "fix NODES in cluster.env: this node's IP must be in it"; fi
  fi
  # k3s' pod and service networks must not be in use on the site network:
  # pods could not reach a source or a desk there (their traffic stays inside).
  local cidrs net addr hit=""
  cidrs=$(k3s_cidrs)
  for addr in "${NODE_LIST[@]}" $VIP $(site_addrs); do
    for net in $cidrs; do
      in_cidr "$addr" "$net" && hit="$hit $addr in $net;"
    done
  done
  if [ -n "$hit" ]; then
    line FAIL "the site network uses k3s' pod/service range:$hit" \
      "put cluster-cidr and service-cidr with free ranges in /etc/rancher/k3s/config.yaml on all 3 nodes before the install (docs/deploy.md)"
  else line ok "pod/service networks $(tr "\n" " " <<< "$cidrs")free on this node" \
    "no source, desk or Grafana may sit in them either"; fi
  if [ -n "$VIP_INTERFACE" ]; then
    if ip link show "$VIP_INTERFACE" > /dev/null 2>&1; then line ok "network card $VIP_INTERFACE (for the virtual IP)"
    else line FAIL "no network card $VIP_INTERFACE" "set VIP_INTERFACE to the card that holds the node IP (ip -br addr)"; fi
  fi

  # VMware: paravirtual devices are much cheaper per I/O and per packet than emulated ones.
  if [ "$(systemd-detect-virt 2> /dev/null)" = vmware ]; then
    local nic drv
    nic=${VIP_INTERFACE:-$(ip route show default 2> /dev/null | awk '{print $5; exit}')}
    drv=$(basename "$(readlink -f "/sys/class/net/$nic/device/driver" 2> /dev/null)" 2> /dev/null || true)
    if [ "$drv" = vmxnet3 ]; then line ok "network card $nic is VMXNET3"
    else line WARN "network card ${nic:-?} uses ${drv:-an unknown driver}, not VMXNET3" "change the VM's adapter to VMXNET3 (less CPU per packet)"; fi
    if [ -d /sys/module/vmw_pvscsi ]; then line ok "disk on VMware Paravirtual SCSI"
    else line WARN "disk not on VMware Paravirtual SCSI" "use the PVSCSI controller for the VM's disk (more I/O per CPU, deeper queues)"; fi
  fi

  if command -v getenforce > /dev/null && [ "$(getenforce)" = Enforcing ]; then
    if rpm -q k3s-selinux > /dev/null 2>&1; then line ok "SELinux enforcing, k3s-selinux installed"
    elif ! rpm -q container-selinux > /dev/null 2>&1; then
      line FAIL "SELinux enforcing, container-selinux missing" "dnf install container-selinux (from the site's RHEL repo or DVD), then run again"
    elif compgen -G "k3s/selinux/k3s-selinux-*.el${el}.noarch.rpm" > /dev/null; then
      line ok "SELinux enforcing: k3s-selinux will be installed from the bundle"
    else line FAIL "SELinux enforcing, the bundle has no k3s-selinux rpm for el$el" "use a bundle built with k3s (not K3S=0)"; fi
  else line ok "SELinux $(getenforce 2> /dev/null || echo 'not present')"; fi

  if command -v firewall-cmd > /dev/null && firewall-cmd --state > /dev/null 2>&1; then
    line ok "firewalld running (ports will be opened)"
  else line WARN "firewalld not running" "nothing is opened for you: the network must allow 6443, 2379-2380, 10250, 9440 tcp and 8472 udp between nodes"; fi

  if systemctl is-active -q k3s 2> /dev/null; then
    k3s_up=1
    line ok "k3s already running here (kept)"
  elif systemctl cat k3s > /dev/null 2>&1; then
    # Installed but failing (a restart loop holds its own ports between tries).
    k3s_up=1
    line WARN "k3s is installed here but not running" "the install restarts it; if it fails again: journalctl -u k3s -n 200"
  fi
  if [ $k3s_up = 0 ]; then
    used=$(ss -Hltn 2> /dev/null | awk '{print $4}' | sed 's/.*://' | sort -u)
    for p in $PORTS; do
      if grep -qxF "$p" <<< "$used"; then line FAIL "port $p already in use" "stop what listens there (ss -ltnp | grep :$p)"; fi
    done
  fi
  if [ -f k3s/k3s ]; then line ok "bundle has k3s $(cat k3s/VERSION 2> /dev/null)"
  else line FAIL "this bundle has no k3s/" "use a bundle built with k3s (not K3S=0)"; fi

  echo "  -- $CHECK_FAILS to fix, $CHECK_WARNS warnings"
  [ "$CHECK_FAILS" = 0 ]
}

# ---------------------------------------------------------------- one node

# Written once k3s on this node was Ready: from then on its etcd holds the cluster.
READY_MARK=${READY_MARK:-/var/lib/sanset/k3s-ready}

# reset_unborn_etcd: k3s' very first start on a node can fail half way (a missing
# kernel setting, a wrong flag). Its etcd folder is then left without the cluster's
# bootstrap data, and every later start fails with "no bootstrap data found in
# datastore", so running the install again could never fix the node. Only on a
# node that was never Ready (no READY_MARK) and that logs exactly that, the empty
# etcd folder is moved aside (never deleted) so k3s starts fresh.
reset_unborn_etcd() {
  local db=/var/lib/rancher/k3s/server/db
  [ -d "$db" ] && [ ! -f "$READY_MARK" ] || return 0
  # grep without -q: with pipefail, -q quitting early fails the pipe on a long log.
  journalctl -u k3s --no-pager -n 400 2> /dev/null | grep "no bootstrap data found in datastore" > /dev/null || return 0
  local aside
  aside=$db.failed-$(date +%Y%m%d%H%M%S)
  systemctl stop k3s 2> /dev/null || true
  mv "$db" "$aside"
  echo "k3s' first start here had failed and left an empty etcd: moved it to $aside, starting fresh"
}

# wait_node_ready NAME MINUTES
wait_node_ready() {
  local i
  for ((i = 0; i < $2 * 12; i++)); do
    [ "$(k get node "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}' 2> /dev/null)" = True ] && return 0
    sleep 5
  done
  return 1
}

# wait_readyz MINUTES: this node's own API server answers /readyz.
wait_readyz() {
  local i
  for ((i = 0; i < $1 * 12; i++)); do
    k get --raw /readyz > /dev/null 2>&1 && return 0
    sleep 5
  done
  return 1
}

# node_setup init|join: k3s, images and the upgrade agent on this node.
# Settings come from the environment (or cluster.env): NODES, VIP_INTERFACE,
# SANSET_TOKEN, and SANSET_SERVER for join.
node_setup() {
  local role=$1 me token server="" host tmp
  case $role in init | join) ;; *) die "usage: ./install.sh node init|join" ;; esac
  if [ -z "${SKIP_CHECK:-}" ]; then check || die "fix the FAIL lines above, then run again"; fi
  me=$(my_ip)
  host=$(node_name)
  token=${SANSET_TOKEN:-$(current_token)}
  [ -n "$token" ] || { [ "$role" = init ] && token=$(new_token); }
  local had
  had=$(current_flannel)
  if [ -n "$had" ] && [ "$had" != "${FLANNEL_BACKEND:-vxlan}" ]; then
    echo "this node already uses flannel $had: kept"
    FLANNEL_BACKEND=$had
  fi
  [ -n "$token" ] || die "join needs SANSET_TOKEN (the one-liner printed on node 1 has it)"
  if [ "$role" = join ]; then
    server=${SANSET_SERVER:?join needs SANSET_SERVER=https://<node 1>:6443}
    local h=${server#https://}
    h=${h%:*}
    timeout 5 bash -c "exec 3<>/dev/tcp/$h/6443" 2> /dev/null ||
      die "cannot reach node 1 at $h:6443. Is k3s up there, and does the network/firewall allow 6443/tcp between the nodes?"
    # Clocks: etcd members more than a second or two apart misbehave. The
    # SSH install checks it; a pasted join line checks it here, against the
    # Date of node 1's API server.
    local d1 skew
    d1=$(curl -sk -m 5 -o /dev/null -D - "https://$h:6443/ping" 2> /dev/null | sed -n 's/^[Dd]ate: *//p' | tr -d '\r')
    if [ -n "$d1" ]; then
      skew=$(($(date +%s) - $(date -d "$d1" +%s)))
      [ ${skew#-} -le 2 ] || die "this clock is ${skew}s off node 1: fix NTP (chronyc tracking) on both, then run again"
      echo "clock within 2 s of node 1"
    fi
  fi

  tmp=$(mktemp)
  render_dropin "$role" "$me" "$token" "$server" "$host" "${NODE_LIST[@]}" > "$tmp"
  install -d -m 0755 "$(dirname "$DROPIN")"
  local changed=0
  if [ -f "$DROPIN" ] && same_file "$tmp" "$DROPIN"; then rm -f "$tmp"
  else install -m 0600 "$tmp" "$DROPIN" && rm -f "$tmp" && changed=1 && echo "wrote $DROPIN"; fi

  if systemctl is-active -q k3s 2> /dev/null; then
    # A cluster set up before the nodes were trusted gets that now.
    NODES="${NODE_LIST[*]}" ./install.sh firewall
    if [ $changed = 1 ]; then
      echo "k3s already running on $host: restarting it for the new settings"
      systemctl restart k3s
    else echo "k3s already running on $host: kept"; fi
  else
    reset_unborn_etcd
    local args=()
    [ "$role" = init ] && args=(--cluster-init)
    NODES="${NODE_LIST[*]}" VIP_INTERFACE=$VIP_INTERFACE ./install.sh k3s-node "${args[@]}"
  fi
  echo "waiting for $host to be Ready..."
  # The local API server (and so this etcd member) first: right after a
  # restart the node object still says Ready from before.
  wait_readyz 5 || die "the API server on $host does not answer after 5 minutes: journalctl -u k3s -n 100"
  wait_node_ready "$host" 5 || die "$host is not Ready after 5 minutes: journalctl -u k3s -n 100"
  echo "$host Ready"
  install -d /var/lib/sanset && date -u +%FT%TZ > "$READY_MARK"

  if [ -f images.tar ]; then
    echo "loading the images into k3s..."
    ./install.sh k3s 2>&1 | tail -1
    # Tells node 1 this node holds this bundle's images: Helm waits for every
    # node, or a pod placed here first would try the internet (ErrImagePull).
    k label node "$host" --overwrite "$IMAGES_LABEL=$(images_label)" > /dev/null
  else echo "no images.tar in this bundle: images come from the registry"; fi
  if [ -f bin/sanset ]; then
    AGENT_NODE_IPS="${NODE_LIST[*]}" NAMESPACE=$NAMESPACE RELEASE=$RELEASE ./install.sh agent
  else echo "no bin/sanset in this bundle: upgrade agent skipped"; fi
}

# ---------------------------------------------------------------- remote nodes

SSH_DIR=${SSH_DIR:-/root/.ssh}
SUDO_PW=""
ssh_opts() {
  echo "-o ControlMaster=auto -o ControlPath=$SSH_DIR/sanset-%C -o ControlPersist=15m"
  echo "-o StrictHostKeyChecking=accept-new -o ServerAliveInterval=15 -o ConnectTimeout=10"
}
# shellcheck disable=SC2046,SC2029
sshn() { ssh $(ssh_opts) "$SSH_USER@$1" "${@:2}"; }

# remote_dir: where the bundle goes on nodes 2 and 3.
remote_dir() {
  if [ "$SSH_USER" = root ]; then echo "/opt/sanset/$(basename "$BUNDLE")"
  else echo "sanset/$(basename "$BUNDLE")"; fi # in the user's home
}

# rrun NODE CMD: CMD as root inside the bundle on NODE, output prefixed with the node.
rrun() {
  local node=$1 cmd=$2 d sudo=""
  d=$(remote_dir)
  if [ "$SSH_USER" != root ]; then
    if [ -n "$SUDO_PW" ]; then sudo="sudo -S -p '' "; else sudo="sudo -n "; fi
  fi
  printf '%s\n' "$SUDO_PW" | sshn "$node" "cd $d && ${sudo}bash -c $(printf %q "$cmd")" 2>&1 |
    sed -u "s/^/  [$node] /"
}

# copy_bundle NODE: the bundle folder to NODE (skipped if the same one is there).
# .copied is written only after the whole copy unpacked: a copy cut short (SSH
# dropped, disk full) has SHA256SUMS but not .copied, and is copied again.
copy_bundle() {
  local node=$1 d
  d=$(remote_dir)
  if [ "$(sshn "$node" "cat $d/.copied 2>/dev/null" 2> /dev/null)" = "$(cat SHA256SUMS)" ]; then
    echo "  [$node] bundle already there ($d)"
    return
  fi
  echo "  [$node] copying the bundle to $d ($(du -sh . | cut -f1))..."
  tar -C "$BUNDLE" --exclude=./cluster.env --exclude=./.copied -cf - . |
    sshn "$node" "mkdir -p $d && rm -f $d/.copied && tar -C $d -xf - && cp $d/SHA256SUMS $d/.copied"
}

# env_line: the settings a remote "node" run needs, as NAME=value words.
env_line() {
  printf 'NODES=%q VIP_INTERFACE=%q NAMESPACE=%q RELEASE=%q SANSET_TOKEN=%q SANSET_SERVER=%q' \
    "${NODE_LIST[*]}" "$VIP_INTERFACE" "$NAMESPACE" "$RELEASE" "$1" "$2"
  printf ' FLANNEL_BACKEND=%q' "${FLANNEL_BACKEND:-vxlan}"
  [ "$CPU_MIN" = 8 ] || printf ' CPU_MIN=%q' "$CPU_MIN"
  [ "$MEM_MIN_GIB" = 24 ] || printf ' MEM_MIN_GIB=%q' "$MEM_MIN_GIB"
  [ "$DISK_MIN_GB" = 100 ] || printf ' DISK_MIN_GB=%q' "$DISK_MIN_GB"
}

# join_one_liner TOKEN SERVER: what to paste on nodes 2 and 3 (JOIN=manual).
join_one_liner() { echo "sudo env $(env_line "$1" "$2") ./install.sh node join"; }

# ---------------------------------------------------------------- whole cluster

cluster() {
  [ "$(id -u)" = 0 ] || die "run as root: sudo ./install.sh cluster"
  check_env
  local me token server others=() n h t now skew i
  local nodes=${#NODE_LIST[@]}
  [ "$nodes" = 1 ] || others=("${NODE_LIST[@]:1}")

  say "1/7 Checking the bundle and this node"
  ./install.sh verify
  me=$(my_ip)
  [ "$me" = "${NODE_LIST[0]}" ] || die "run this on node 1 (${NODE_LIST[0]}), the first IP in NODES${me:+; this machine is $me}"
  check || die "fix the FAIL lines above, then run again"
  if [ -z "${SKIP_HELM:-}" ] && [ ! -f "$VALUES" ]; then
    die "no values file $VALUES: copy your site values there (docs/deploy.md \"Install the 3 nodes\"), or SKIP_HELM=1 for k3s only"
  fi

  if [ ${#others[@]} -gt 0 ] && [ "$JOIN" = ssh ]; then
    say "2/7 Checking nodes 2 and 3 over SSH (as $SSH_USER)"
    install -d -m 0700 "$SSH_DIR"
    for n in "${others[@]}"; do
      sshn "$n" true || die "cannot SSH to $SSH_USER@$n. Set up a key (ssh-copy-id $SSH_USER@$n), or set JOIN=manual"
    done
    if [ "$SSH_USER" != root ] && ! sshn "${others[0]}" "sudo -n true" 2> /dev/null; then
      read -rsp "sudo password for $SSH_USER on nodes 2 and 3: " SUDO_PW
      echo
    fi
    for n in "${others[@]}"; do copy_bundle "$n"; done
    local fails=0
    for n in "${others[@]}"; do
      rrun "$n" "$(env_line "" "") ./install.sh check" || fails=1
    done
    [ $fails = 0 ] || die "fix the FAIL lines above on that node, then run again (here)"
    # Across the nodes: one name each, clocks together.
    local names=("$(node_name)")
    for n in "${others[@]}"; do names+=("$(sshn "$n" uname -n | tr '[:upper:]' '[:lower:]')"); done
    [ "$(printf '%s\n' "${names[@]}" | sort -u | wc -l)" = "$nodes" ] ||
      die "two nodes share a hostname (${names[*]}): give each its own (hostnamectl set-hostname)"
    echo "  hostnames: ${names[*]}"
    for n in "${others[@]}"; do
      now=$(date +%s)
      t=$(sshn "$n" date +%s)
      skew=$((t - now))
      [ ${skew#-} -le 2 ] || die "clock on $n is ${skew}s off node 1: fix NTP on both, then run again"
    done
    echo "  clocks within 2 s"
  fi
  if [ -n "$VIP" ] && ! systemctl is-active -q k3s 2> /dev/null && ping -c 2 -W 1 "$VIP" > /dev/null 2>&1; then
    die "the virtual IP $VIP already answers ping: is it taken? Pick a free address on the nodes' subnet"
  fi

  say "3/7 k3s on node 1 ($(node_name), $me)"
  token=$(current_token)
  [ -n "$token" ] || token=$(new_token)
  FLANNEL_BACKEND=$(pick_flannel)
  echo "pod network: flannel $FLANNEL_BACKEND"
  SKIP_CHECK=1 SANSET_TOKEN=$token node_setup init
  server="https://$me:6443"

  if [ ${#others[@]} -gt 0 ]; then
    say "4/7 Joining nodes 2 and 3"
    if [ "$JOIN" = ssh ]; then
      # One at a time: etcd adds members one by one.
      for n in "${others[@]}"; do
        rrun "$n" "SKIP_CHECK=1 $(env_line "$token" "$server") ./install.sh node join" || die "node $n did not join (output above)"
      done
    else
      echo "Copy this bundle folder to node 2 (${others[0]}) and node 3 (${others[1]}). Inside it, on node 2 and then on node 3, run:"
      echo
      echo "  $(join_one_liner "$token" "$server")"
      echo
      echo "(it holds the cluster token: do not keep it anywhere). Waiting up to 60 minutes for both nodes..."
      for ((i = 0; i < 720; i++)); do
        [ "$(ready_nodes)" -ge "$nodes" ] && break
        sleep 5
      done
    fi
    [ "$(ready_nodes)" -ge "$nodes" ] || die "only $(ready_nodes) of $nodes nodes Ready: k3s kubectl get nodes"
    if [ -f images.tar ]; then
      echo "  waiting for every node to finish loading the images..."
      for ((i = 0; i < 240; i++)); do
        [ "$(image_nodes)" -ge "$nodes" ] && break
        sleep 5
      done
      [ "$(image_nodes)" -ge "$nodes" ] ||
        die "only $(image_nodes) of $nodes nodes loaded the images ($IMAGES_LABEL=$(images_label)): finish ./install.sh node join there"
    fi
  fi
  echo "  $(ready_nodes) of $nodes nodes Ready, $(etcd_members) etcd members"

  if [ -n "${SKIP_HELM:-}" ]; then
    say "SKIP_HELM set: k3s is ready, SANset not installed"
    status
    return
  fi
  say "5/7 Installing SANset with Helm"
  helm_install
  say "6/7 Waiting for SANset to start (up to $WAIT_MINUTES minutes)"
  wait_pods "$WAIT_MINUTES" || true
  say "7/7 Summary"
  status
}

# The node label that says which bundle's images a node holds.
IMAGES_LABEL=sanset.io/images
# images_label: this bundle's version as a label value (letters, digits, - _ .).
images_label() { tr -c 'A-Za-z0-9._-' '_' < VERSION | cut -c1-63 | sed 's/_*$//'; }
image_nodes() {
  k get nodes -l "$IMAGES_LABEL=$(images_label)" --no-headers 2> /dev/null | wc -l
}

ready_nodes() {
  k get nodes --no-headers 2> /dev/null | awk '$2 == "Ready"' | wc -l
}
etcd_members() {
  k get nodes -l node-role.kubernetes.io/etcd=true --no-headers 2> /dev/null | wc -l
}

helm_bin() {
  if [ -x bin/helm ]; then echo "$BUNDLE/bin/helm"
  elif command -v helm > /dev/null; then command -v helm
  else die "no helm: the bundle's bin/helm is missing"; fi
}

helm_install() {
  local helm chart args=()
  helm=$(helm_bin)
  chart=$(compgen -G 'sanset-*.tgz' | head -1 || true)
  [ -n "$chart" ] || die "no chart (sanset-*.tgz) in the bundle"
  export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
  k create namespace "$NAMESPACE" --dry-run=client -o yaml | k apply -f - > /dev/null
  local secret
  secret=$(credentials_secret)
  if [ -n "$CREDENTIALS_DIR" ]; then
    [ -d "$CREDENTIALS_DIR" ] || die "CREDENTIALS_DIR $CREDENTIALS_DIR is not a folder"
    # One key per file (aria-1, unisphere-1, harvest-credentials.yaml, ...). Applied every run.
    k -n "$NAMESPACE" create secret generic "$secret" --from-file="$CREDENTIALS_DIR" \
      --dry-run=client -o yaml | k apply -f - > /dev/null
    echo "  secret $secret: $(find "$CREDENTIALS_DIR" -maxdepth 1 -type f | wc -l) keys from $CREDENTIALS_DIR"
  elif ! k -n "$NAMESPACE" get secret "$secret" > /dev/null 2>&1; then
    # The pods mount it: without it they never start. Empty for now.
    k -n "$NAMESPACE" create secret generic "$secret" > /dev/null
    echo "  WARN secret $secret made EMPTY: sources cannot sign in until you fill it (set CREDENTIALS_DIR, run again)"
  fi
  site_objects
  [ -n "$VIP" ] && args+=(--set-string "api.service.virtualIP=$VIP")
  # Images were imported into every node (./install.sh k3s): no registry.
  [ -f images.tar ] && args+=(--set-string global.imageRegistry= --set-string global.pullPolicy=IfNotPresent)
  # One-node lab: one of each (api, collector, VictoriaMetrics and vmagent want a
  # node each). Before your values, so they still win.
  local pre=() one
  if [ "${#NODE_LIST[@]}" = 1 ]; then
    one=$(mktemp --suffix=.yaml)
    one_node_values > "$one"
    pre=(-f "$one")
  fi
  "$helm" upgrade --install "$RELEASE" "$chart" -n "$NAMESPACE" "${pre[@]}" -f "$VALUES" "${args[@]}" \
    --timeout 10m | helm_summary
  [ -z "${one:-}" ] || rm -f "$one"
}

# helm_summary: Helm's output without the NOTES, except their NOTE and
# WARNING paragraphs (sign-in over plain HTTP, no kuparashit source...).
helm_summary() {
  awk '/^NOTES:/ { notes = 1; next }
    !notes { print; next }
    /^(NOTE|WARNING)/ { keep = 1 }
    /^$/ { keep = 0 }
    keep { print "  " $0 }'
}

# one_node_values: Helm values for a one-node lab.
one_node_values() {
  printf '%s: {replicas: 1}\n' api collector victoriametrics vmagent vmauth
}

# site_objects: the CA bundle (credentials.caConfigMap or caSecret) and the UI's
# certificate (api.tls.secret) the values name. The namespace only exists once
# k3s is up, so they cannot be made by hand before the first run: made here from
# CA_DIR and TLS_CERT/TLS_KEY (every run), else they must exist already. A
# missing one stops here: the pods would wait for it forever, or the api would
# stop on its missing ca_file. Adds to the caller's args.
site_objects() {
  local ca_cm ca_sec tls
  ca_cm=$(yaml_get "$VALUES" credentials.caConfigMap)
  ca_sec=$(yaml_get "$VALUES" credentials.caSecret)
  tls=$(yaml_get "$VALUES" api.tls.secret)
  if [ -n "$CA_DIR" ]; then
    [ -d "$CA_DIR" ] || die "CA_DIR $CA_DIR is not a folder"
    if [ -n "$ca_sec" ]; then
      k -n "$NAMESPACE" create secret generic "$ca_sec" --from-file="$CA_DIR" --dry-run=client -o yaml | k apply -f - > /dev/null
      echo "  CA secret $ca_sec: $(find "$CA_DIR" -maxdepth 1 -type f | wc -l) files from $CA_DIR"
    else
      [ -n "$ca_cm" ] || { ca_cm=sanset-ca; args+=(--set-string "credentials.caConfigMap=$ca_cm"); }
      k -n "$NAMESPACE" create configmap "$ca_cm" --from-file="$CA_DIR" --dry-run=client -o yaml | k apply -f - > /dev/null
      echo "  CA configmap $ca_cm: $(find "$CA_DIR" -maxdepth 1 -type f | wc -l) files from $CA_DIR"
    fi
  elif [ -n "$ca_sec" ]; then
    k -n "$NAMESPACE" get secret "$ca_sec" > /dev/null 2>&1 ||
      die "the values name the CA Secret $ca_sec (credentials.caSecret) but there is none: set CA_DIR in cluster.env to the folder with the CA .pem files, then run again"
  elif [ -n "$ca_cm" ]; then
    k -n "$NAMESPACE" get configmap "$ca_cm" > /dev/null 2>&1 ||
      die "the values name the CA ConfigMap $ca_cm (credentials.caConfigMap) but there is none: set CA_DIR in cluster.env to the folder with the CA .pem files (or kubectl -n $NAMESPACE create configmap $ca_cm --from-file=<ca.pem>), then run again"
  fi
  if [ -n "$TLS_CERT$TLS_KEY" ]; then
    if [ ! -f "$TLS_CERT" ] || [ ! -f "$TLS_KEY" ]; then
      die "TLS_CERT and TLS_KEY must both name files (the UI's certificate and its key)"
    fi
    [ -n "$tls" ] || { tls=sanset-tls; args+=(--set-string "api.tls.secret=$tls"); }
    k -n "$NAMESPACE" create secret tls "$tls" --cert="$TLS_CERT" --key="$TLS_KEY" --dry-run=client -o yaml | k apply -f - > /dev/null
    echo "  TLS secret $tls from $TLS_CERT"
  elif [ -n "$tls" ]; then
    k -n "$NAMESPACE" get secret "$tls" > /dev/null 2>&1 ||
      die "the values name the UI's TLS Secret $tls (api.tls.secret) but there is none: set TLS_CERT and TLS_KEY in cluster.env, then run again (or api.tls.secret: \"\" for plain HTTP, where sign-in refuses passwords)"
  fi
}

# yaml_get FILE a.b.c: the plain value at a.b.c of a block-style YAML file ("" if
# none, or if written in {flow} style).
yaml_get() {
  awk -v want="$2" '
    /^[[:space:]]*(#|$)/ { next }
    {
      match($0, /^ */); ind = RLENGTH
      line = substr($0, ind + 1)
      if (line !~ /^[A-Za-z0-9_.-]+:/) next
      key = line; sub(/:.*/, "", key)
      val = line; sub(/^[^:]*:[[:space:]]*/, "", val); sub(/[[:space:]]+#.*$/, "", val)
      while (n > 0 && ind <= indent[n]) n--
      n++; indent[n] = ind; name[n] = key
      path = name[1]; for (i = 2; i <= n; i++) path = path "." name[i]
      if (path == want) { gsub(/^["\047]|["\047]$/, "", val); print val; exit }
    }' "$1" 2> /dev/null || true
}

# credentials_secret: the Secret name the values ask for (default sanset-credentials).
credentials_secret() {
  local s
  s=$(awk '/^credentials:/ {c=1; next} c && /^[^ #]/ {c=0} c && /existingSecret:/ {print $2; exit}' "$VALUES" 2> /dev/null | tr -d "\"'" || true)
  echo "${s:-sanset-credentials}"
}

# wait_pods MINUTES: until every pod but the api is Ready and the api pods run.
wait_pods() {
  local i not
  for ((i = 0; i < $1 * 6; i++)); do
    not=$(pods_not_ready)
    [ -z "$not" ] && { echo "  all pods up"; return 0; }
    ((i % 6 == 0)) && echo "  waiting for: $(echo "$not" | tr '\n' ' ')"
    sleep 10
  done
  return 1
}

# pods_not_ready: names of pods not yet where they should be. An api pod only
# turns Ready once it has a topology snapshot, which needs the first source
# sync: Running is enough here, status says the rest.
pods_not_ready() {
  k -n "$NAMESPACE" get pods --no-headers 2> /dev/null | awk '
    { split($2, r, "/"); api = ($1 ~ /-api-/) }
    api && $3 == "Running" { next }
    !api && $3 == "Running" && r[1] == r[2] { next }
    $3 == "Completed" { next }
    { print $1 }'
}

# ---------------------------------------------------------------- health summary

status() {
  [ "$(id -u)" = 0 ] || die "run as root: sudo ./install.sh status"
  load_env
  export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
  local problems=() n nodes ready etcd pods pvc bound total running notready url code port proto
  k get nodes > /dev/null 2>&1 || die "k3s does not answer on this node: systemctl status k3s"

  echo "Nodes"
  k get nodes -o 'custom-columns=NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].status,IP:.status.addresses[?(@.type=="InternalIP")].address,K3S:.status.nodeInfo.kubeletVersion' |
    sed 's/^/  /'
  nodes=$(k get nodes --no-headers | wc -l)
  ready=$(ready_nodes)
  etcd=$(etcd_members)
  [ "$ready" = "$nodes" ] || problems+=("$((nodes - ready)) node(s) not Ready")
  local etcd_up
  etcd_up=$(k get nodes -l node-role.kubernetes.io/etcd=true --no-headers 2> /dev/null | awk '$2 == "Ready"' | wc -l)
  if [ "$etcd" -ge 3 ] && [ "$etcd_up" = "$etcd" ]; then echo "  etcd: $etcd members, all up: survives one node down"
  elif [ "$etcd" -ge 3 ]; then
    echo "  etcd: $etcd_up of $etcd members up: still working, but losing one more node stops the cluster"
  else
    echo "  etcd: $etcd member(s): NO redundancy yet"
    [ "${#NODE_LIST[@]}" = 1 ] || problems+=("etcd has $etcd members, want 3")
  fi

  echo
  echo "SANset pods ($NAMESPACE)"
  pods=$(k -n "$NAMESPACE" get pods -o wide --no-headers 2> /dev/null || true)
  if [ -z "$pods" ]; then
    echo "  none"
    problems+=("no SANset pods: helm list -n $NAMESPACE")
  else
    # The node is third from the end: RESTARTS can be "3 (11m ago)", two more words.
    awk '{printf "  %-44s %-6s %-18s %s\n", $1, $2, $3, $(NF-2)}' <<< "$pods"
    total=$(wc -l <<< "$pods")
    running=$(awk '$3 == "Running"' <<< "$pods" | wc -l)
    echo "  $running of $total running. Per node: $(awk '{print $(NF-2)}' <<< "$pods" | sort | uniq -c | awk '{printf "%s %s  ", $2, $1}')"
    notready=$(pods_not_ready)
    [ -z "$notready" ] || problems+=("pods not up: $(echo "$notready" | tr '\n' ' ')")
    if awk '$1 ~ /-api-/ && $3 == "Running" { split($2, r, "/"); if (r[1] != r[2]) f=1 } END { exit !f }' <<< "$pods"; then
      echo "  api pods running but not Ready: normal until the collector's first topology (a few minutes after the sources answer;"
      echo "  if kuparashit does not answer, about 10 minutes, then the UI opens empty so Settings > Sources can fix it)"
    fi
  fi
  pvc=$(k -n "$NAMESPACE" get pvc --no-headers 2> /dev/null || true)
  if [ -n "$pvc" ]; then
    total=$(wc -l <<< "$pvc")
    bound=$(awk '$2 == "Bound"' <<< "$pvc" | wc -l)
    echo "  volumes: $bound of $total bound"
    [ "$bound" = "$total" ] || problems+=("$((total - bound)) volume(s) not bound")
  fi

  echo
  echo "Reaching the UI"
  port=$(k -n "$NAMESPACE" get svc "$RELEASE-api" -o 'jsonpath={.spec.ports[0].nodePort}' 2> /dev/null || true)
  proto=http
  [ "$(k -n "$NAMESPACE" get svc "$RELEASE-api" -o 'jsonpath={.spec.ports[0].name}' 2> /dev/null)" = https ] && proto=https
  for url in ${VIP:+$proto://$VIP/} ${port:+$proto://${NODE_LIST[0]:-127.0.0.1}:$port/}; do
    code=$(curl -ks -o /dev/null -m 5 -w '%{http_code}' "${url}healthz" || true)
    case $code in
      200) echo "  $url  answers, ready" ;;
      503) echo "  $url  answers, waiting for the first topology" ;;
      *) echo "  $url  no answer (${code:-none})"; problems+=("$url does not answer") ;;
    esac
  done

  if command -v systemctl > /dev/null; then
    if systemctl is-active -q sanset-upgrade-agent 2> /dev/null; then echo "  upgrade agent: running on this node"
    elif [ -f /etc/systemd/system/sanset-upgrade-agent.service ]; then problems+=("upgrade agent not running here: systemctl status sanset-upgrade-agent"); fi
  fi

  echo
  if [ ${#problems[@]} = 0 ]; then
    echo "ALL GOOD${VIP:+. Open $proto://$VIP/}"
  else
    echo "TO LOOK AT:"
    for n in "${problems[@]}"; do echo "  - $n"; done
    return 1
  fi
}

# ---------------------------------------------------------------- support

# support: a read-only tarball of what is needed to see why something fails,
# from this node, and from nodes 2 and 3 over SSH when JOIN=ssh works. Never
# Secrets: the cluster token and passwords are cut out. Changes nothing.
support() {
  [ "$(id -u)" = 0 ] || die "run as root: sudo ./install.sh support"
  local host ts out d
  host=$(node_name)
  ts=$(date +%Y%m%d-%H%M%S)
  out=${SUPPORT_DIR:-/tmp}/sanset-support-$host-$ts
  d=$out/$host
  mkdir -p "$d"
  node_facts "$d"
  if systemctl is-active -q k3s 2> /dev/null; then
    cluster_facts "$out/cluster"
  fi
  if [ "$JOIN" = ssh ] && [ ${#NODE_LIST[@]} -gt 1 ]; then
    local n me
    me=$(my_ip)
    for n in "${NODE_LIST[@]}"; do
      [ "$n" = "$me" ] && continue
      if sshn "$n" true 2> /dev/null; then
        echo "  collecting from $n..."
        rrun "$n" "SUPPORT_NODE_ONLY=1 SUPPORT_DIR=/tmp ./install.sh support" > /dev/null || true
        # shellcheck disable=SC2029
        sshn "$n" "f=\$(ls -t /tmp/sanset-support-*.tar.gz 2>/dev/null | head -1); [ -n \"\$f\" ] && cat \"\$f\"" 2> /dev/null |
          tar -C "$out" -xzf - --strip-components=1 2> /dev/null || echo "  $n: could not fetch (run ./install.sh support there)"
      else
        echo "  $n: no SSH: run 'sudo ./install.sh support' there too"
      fi
    done
  fi
  tar -C "$(dirname "$out")" -czf "$out.tar.gz" "$(basename "$out")"
  rm -rf "$out"
  echo "support bundle: $out.tar.gz ($(du -h "$out.tar.gz" | cut -f1)). Look through it before it leaves the site."
}

# redact: cut tokens, passwords and keys out of text.
redact() {
  sed -E 's/((token|password|passwd|secret|key)[^:=]*[:=][[:space:]]*)[^[:space:]]+/\1<cut>/Ig'
}

# node_facts DIR: this node: OS, resources, clock, SELinux, firewall, k3s logs and config.
node_facts() {
  local d=$1
  set +e # collect what can be collected; a missing tool is no reason to stop
  {
    echo "== $(node_name) $(date -Is)"
    cat /etc/os-release 2> /dev/null
    uname -a
    echo "== cpu/mem/disk"
    nproc
    free -m
    df -h / /var /var/lib/rancher /tmp 2> /dev/null
    df -i /var/lib/rancher 2> /dev/null
    echo "== cgroup: $(stat -fc %T /sys/fs/cgroup 2> /dev/null)"
    echo "== clock"
    timedatectl 2> /dev/null
    chronyc tracking 2> /dev/null
    echo "== network"
    ip -br addr 2> /dev/null
    ip route 2> /dev/null
    cat /etc/resolv.conf 2> /dev/null
    env | grep -iE '^(https?|no|all)_proxy=' | redact
    echo "== selinux: $(getenforce 2> /dev/null)"
    rpm -q container-selinux k3s-selinux selinux-policy 2> /dev/null
    ausearch -m avc -ts today 2> /dev/null | tail -200
    echo "== firewall"
    firewall-cmd --state 2> /dev/null && firewall-cmd --list-all-zones 2> /dev/null
    echo "== listening"
    ss -ltnup 2> /dev/null
  } > "$d/node.txt" 2>&1
  ./install.sh check > "$d/check.txt" 2>&1 || true
  journalctl -u k3s --no-pager -n 3000 > "$d/k3s.log" 2>&1 || true
  journalctl -u sanset-upgrade-agent --no-pager -n 1000 > "$d/upgrade-agent.log" 2>&1 || true
  for f in /etc/rancher/k3s/config.yaml /etc/rancher/k3s/config.yaml.d/*.yaml /etc/sanset/upgrade-agent.yaml; do
    [ -f "$f" ] && { echo "== $f"; redact < "$f"; }
  done > "$d/config.txt" 2> /dev/null
  [ -f cluster.env ] && redact < cluster.env > "$d/cluster.env.txt"
  /usr/local/bin/sanset-upgrade status > "$d/upgrade-status.txt" 2>&1 || true
  [ -n "${SUPPORT_NODE_ONLY:-}" ] && tar -C "$(dirname "$(dirname "$d")")" -czf "$(dirname "$d").tar.gz" "$(basename "$(dirname "$d")")" && rm -rf "$(dirname "$d")"
  set -e
  return 0
}

# cluster_facts DIR: Kubernetes state of SANset and kube-system, and pod logs. No Secrets.
cluster_facts() {
  local d=$1 ns p c
  set +e
  mkdir -p "$d/logs"
  {
    k get nodes -o wide
    k get pods -A -o wide
    k get pvc,svc,endpoints -A
    k -n "$NAMESPACE" get events --sort-by=.lastTimestamp
    k -n kube-system get events --sort-by=.lastTimestamp
    "$(helm_bin)" --kubeconfig /etc/rancher/k3s/k3s.yaml history "$RELEASE" -n "$NAMESPACE"
  } > "$d/kubernetes.txt" 2>&1
  k -n "$NAMESPACE" describe pods > "$d/describe-pods.txt" 2>&1
  k -n "$NAMESPACE" get configmap "$RELEASE-config" -o jsonpath='{.data.config\.yaml}' 2> /dev/null | redact > "$d/config.yaml.txt"
  for ns in "$NAMESPACE" kube-system; do
    for p in $(k -n "$ns" get pods -o name 2> /dev/null); do
      for c in $(k -n "$ns" get "$p" -o jsonpath='{.spec.containers[*].name}' 2> /dev/null); do
        k -n "$ns" logs "$p" -c "$c" --tail=3000 2>&1 | redact > "$d/logs/$ns.${p#pod/}.$c.log"
        k -n "$ns" logs "$p" -c "$c" --tail=500 --previous > "$d/logs/$ns.${p#pod/}.$c.previous.log" 2> /dev/null || rm -f "$d/logs/$ns.${p#pod/}.$c.previous.log"
      done
    done
  done
  ./install.sh status > "$d/status.txt" 2>&1
  set -e
  return 0
}

# ---------------------------------------------------------------- main

load_env
case ${1:-} in
  cluster) cluster ;;
  check) check ;;
  node) node_setup "${2:-}" ;;
  status) status ;;
  support) support ;;
  *) awk 'NR > 1 && /^#/ { print; next } NR > 1 { exit }' "$0"; exit 2 ;;
esac

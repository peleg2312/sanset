# Offline install: checklist, proof and troubleshooting

What it takes to install SANset on the site's 3 RHEL VMs with no internet, every problem we could think of
(and the ones a real no-network test found), and what to do about each. The install itself is in
[deploy.md](deploy.md) ("Install the 3 nodes"); upgrades in [upgrades.md](upgrades.md).

## What you carry in

One file, `sanset-install-<version>.zip` (deploy/bundle/zip.sh):

| In the zip | What it is |
|---|---|
| `README-FIRST.html` | The short version of this page: prepare, install, first minutes, problems. |
| `sanset-bundle-<version>.tar.gz` | Everything the nodes need (below). Also the upgrade file for the next version. |
| `offline-install.md` | This page. |
| `guide/` | The SANset guide (`guide/index.html`) and slide deck. No network needed. |
| `release.pub` | The release signing key. The first install trusts it; later upgrades must be signed with it. |
| `SHA256SUMS` | Of every file in the zip. The zip itself has a `.sha256` next to it. |

Open the zip on a Windows desk (Explorer) and copy the `.tar.gz` to node 1 (WinSCP). The nodes need only `tar`:
minimal RHEL has no `unzip`.

The bundle (`sanset-bundle-<version>.tar.gz`) holds, and the install fetches nothing else:

| Part | Where from at build time | Checked |
|---|---|---|
| `bin/sanset` (static, UI embedded: fonts, JS, icons) | the repo | in SHA256SUMS and the signature |
| `images.tar`: sanset, VictoriaMetrics, vmagent, vmauth, VictoriaLogs | Docker Hub (or `PULL_MIRROR`) | names in `images.txt` = the chart's `images:` (images.sh reads values.yaml) |
| Helm chart `sanset-*.tgz` | the repo | `helm lint` at build |
| `bin/helm` | get.helm.sh (sha256 checked), or `HELM_BIN` | version must match `HELM_VERSION` |
| `k3s/k3s`, `k3s-airgap-images-amd64.tar.zst` (pause, coredns, local-path, metrics-server, flannel inside k3s) | k3s GitHub release | k3s' own sha256 list |
| `k3s/install.sh` | k3s repo at the same tag | run with `INSTALL_K3S_SKIP_DOWNLOAD=true` |
| `k3s/selinux/k3s-selinux-*.el8/.el9.noarch.rpm` | k3s-selinux release | installed with `rpm -i` only when SELinux is enforcing |
| `k3s/kube-vip.tar` + manifest | ghcr.io (or `KUBE_VIP_PULL=docker.io/plndr/kube-vip`, the same image) | written only when `VIP` is set |
| Not inside: Harvest | the site runs its own | SANset only reads it |
| Not inside: `container-selinux` | RHEL AppStream | see below |

No pod pulls anything: images are imported into every node's containerd and kept in
`/var/lib/rancher/k3s/agent/images/`, where k3s imports them again at each start (an image the kubelet
garbage-collects comes back at the next restart). The chart runs with `imageRegistry=""` and `pullPolicy=IfNotPresent`.
At run time SANset calls only the sources in its config, AD, the site's Harvest/VictoriaMetrics and, if set, the AI gateway
(`api.ai.base_url` has no default: nothing is called when it is empty).

## Before the install day

| # | What | Check on each VM | If not |
|---|---|---|---|
| 1 | RHEL 8 or 9, 16 vCPU, 32 GiB fully reserved, 600 GB flash, VMXNET3, PVSCSI, DRS anti-affinity | `./install.sh check` | WARN below the layout, FAIL below 8 vCPU / 24 GiB / 100 GB (lower with `CPU_MIN` etc. for a lab) |
| 2 | Own lowercase hostname, all 3 different | `uname -n` | `hostnamectl set-hostname sanset-01` |
| 3 | Static IPs on one subnet, one more free IP there for the UI (`VIP`) | `ping <VIP>` no answer | the install refuses a VIP that answers |
| 4 | NTP synced (chronyd to the site NTP), clocks within 2 s of each other | `chronyc tracking`; `timedatectl` says synchronized | FAIL: etcd and certificates need it |
| 5 | Swap off | `swapon --show` empty | `swapoff -a`, remove from `/etc/fstab` |
| 6 | `/tmp` not `noexec` | `findmnt /tmp` | FAIL |
| 7 | SELinux enforcing: `container-selinux` installed | `getenforce`; `rpm -q container-selinux` | FAIL. From the RHEL ISO: `dnf --disablerepo='*' --repofrompath=baseos,file:///mnt/rhel/BaseOS --repofrompath=appstream,file:///mnt/rhel/AppStream install container-selinux` |
| 8 | RHEL 8: cgroup v2 preferred | `stat -fc %T /sys/fs/cgroup` = `cgroup2fs` | v1 works (the install sets `fail-cgroupv1=false`, Kubernetes 1.35+ refuses v1 otherwise); switch when you can: `grubby --update-kernel=ALL --args=systemd.unified_cgroup_hierarchy=1`, reboot |
| 9 | Site DNS in `/etc/resolv.conf`, the sources' names resolve | `getent hosts <kuparashit host>` | pods resolve through the node's DNS |
| 10 | A default route (any gateway) | `ip route show default` | k3s picks its network card from it |
| 11 | k3s' ranges 10.42.0.0/16 (pods) and 10.43.0.0/16 (services) unused on the site | the check compares the node, VIP and node addresses | set `cluster-cidr`/`service-cidr` in `/etc/rancher/k3s/config.yaml` on all 3 before the install. A source or desk inside them cannot be reached from pods |
| 12 | Between the nodes: 6443, 2379-2380, 10250, 9440 tcp and 8472 udp. Desks to the VIP: 443 (NodePort 30081 as a fallback); Grafana to 30427 | | the install opens them in firewalld; a firewall between the VMs must allow them |
| 13 | No proxy needed. If `http_proxy` is set in root's environment, unset it for the install | `env \| grep -i proxy` | WARN: k3s' installer copies it into k3s' service |
| 14 | XFS (RHEL default) or ext4 with normal inodes for `/var/lib/rancher` | `df -i /var/lib/rancher` | WARN under 1M free inodes |
| 15 | Root SSH node 1 to 2 and 3 (`ssh-copy-id`), or a sudo user, or `JOIN=manual` | `ssh root@<node 2> true` | `JOIN=manual` prints a line to paste on nodes 2 and 3 |
| 16 | Files for `cluster.env`: `CA_DIR` (internal CA PEMs), `TLS_CERT`/`TLS_KEY` (the UI name, SAN with the VIP and the DNS name), `CREDENTIALS_DIR` (one file per password/token) | | the install stops before Helm if the values name a CA or TLS object it cannot make |
| 17 | `site-values.yaml`: AD (`ldap_urls`, `domain`, `group`, `ca_file`), kuparashit API URL + token file, Harvest URL | | sources can be added later on Settings > Sources |

## Install

```
mkdir -p /opt/sanset && cd /opt/sanset
tar xzf sanset-bundle-<version>.tar.gz && cd sanset-bundle-<version>
cp cluster.env.example cluster.env && cp site-values.example.yaml site-values.yaml && vi cluster.env site-values.yaml
sudo ./install.sh check        # on each node: fix every FAIL
sudo ./install.sh cluster      # on node 1; safe to run again after any fix
```

## Proven with no network (rig, Dec 8-9 2026)

Three `redhat/ubi9-init` (RHEL 9.9 userland, systemd) machines on a Docker `--internal`
network: no route out, a default gateway that leads nowhere, a DNS server that does not exist, time zone
Asia/Jerusalem. `curl https://github.com` from a node fails. The signed bundle was copied in, unpacked, and
`./install.sh cluster` run on node 1 with `JOIN=manual`, the printed line pasted on nodes 2 and 3.

| Result | |
|---|---|
| ✓ k3s 1.36 with embedded etcd on 3 nodes, 3 etcd members | from the bundle only |
| ✓ every pod started from bundled images: 4 k3s system pods, kube-vip on each node, 11 SANset pods | no pull attempted after the image-wait fix |
| ✓ Helm from `bin/helm`, chart from the bundle, 6 volumes bound (local-path) | |
| ✓ CA ConfigMap, TLS Secret, credentials Secret made from the folders in `cluster.env` | |
| ✓ api serves HTTPS with the given certificate, time zone from the chart | |
| ✓ upgrade agent on each node, release key trusted, bundle registered as installed | |
| ✓ kuparashit, Harvest and AD unreachable on day one: collector keeps running, says what failed, UI opens after 10 minutes | after fix 6 |
| ✓ signed upgrade v0.9.1 to v0.9.2 with `sanset-upgrade apply`: signature, preflight, images staged on 3 nodes, etcd snapshot + values backup, Helm, health | about 1.5 minutes |
| ✓ rollback to the previous version, incidents kept | after fixes 11 and 12 |
| ✓ one node stopped: the UI on the virtual IP answered throughout (one failed request while Kubernetes moved the endpoints); `status` said "2 of 3 etcd members"; the node came back Ready by itself | |
| ✓ `./install.sh support` collects logs from the nodes with the cluster token cut out | |
| ✓ the sign-in page renders with its own fonts from a desk on the isolated network | |

The rig needed three tricks of its own that a real VM does not: the sandbox kernel refuses negative
`oom_score_adj` (a wrapper runtime clamps it), and systemd inside a container on cgroup v1 kills pod sandboxes
(containerd set to cgroupfs). Neither touches the bundle.

### What the test found and fixed

| # | Found | Effect on site | Fix |
|---|---|---|---|
| 1 | Kubernetes 1.35+ (k3s 1.36) kubelet refuses cgroup v1 | **k3s never starts on RHEL 8** (v1 is its default) | the drop-in adds `fail-cgroupv1=false` on a v1 node; the check warns and says how to switch to v2 |
| 2 | A failed first k3s start leaves etcd without bootstrap data; every later start fails "no bootstrap data found" | re-running the install can never fix the node | on a node that was never Ready (no `/var/lib/sanset/k3s-ready`) and that logs exactly that, the empty etcd folder is moved aside (not deleted) |
| 3 | k3s' installer skips the start when its unit file did not change | a re-run waits 5 minutes for a k3s that is stopped | the install restarts k3s when it is not active; prints k3s' last errors with what they mean |
| 4 | k3s stuck restarting holds its own ports | the check said "port 6443 in use, stop what listens there" | a node with k3s installed skips the port check and says k3s is installed but not running |
| 5 | Helm ran when nodes were Ready, while node 3 was still loading images | `ErrImagePull` (tries Docker Hub, fails) until the import ends | each node labels itself `sanset.io/images=<version>` after loading; Helm waits for all |
| 6 | With a kuparashit API source configured, the collector waited for its first download forever | **the UI never opens** when kuparashit's URL or token is wrong on day one, so Settings > Sources where it is fixed cannot be reached | it waits at most 10 minutes, then builds a topology without it; the first real vCenter inventory starts the change history instead of logging every VM as "added" |
| 7 | flannel `host-gw` sends pod addresses between the VMs; a filter by IP dropped them | pods on different nodes cannot reach each other: DNS timeouts, the api never Ready. NSX SpoofGuard, a distributed firewall by IP or switch IP source guard do the same | `vxlan` (k3s' default) unless `FLANNEL_BACKEND=host-gw` |
| 8 | The chart's first settings overlay is a comment only; read as an error | an ERROR in every pod's log at every start, sections "salvaged" | a comment-only overlay is empty |
| 9 | `hostname` and `cmp` missing on a minimal RHEL | the check failed "hostname '' is not valid" | `uname -n`, sha256sum |
| 11 | Helm 4 rolls back with server-side apply; the api's own ConfigMaps (incidents) conflicted | **every rollback failed** once an incident had been written, automatic ones too | `helm rollback --force-conflicts`; the agent saves incidents, memory, plans and advisories before and puts them back after (the old revision's copy would have dropped them) |
| 12 | After that failed rollback Helm had no deployed revision | **every later upgrade stopped** at backup ("no deployed SANset release") | the agent upgrades over the newest revision and says so |
| 13 | `install.sh status` read the node from a fixed column | pods with restarts showed "11m" as their node | node read from the end of the line |
| 10 | get.helm.sh and ghcr.io blocked on the build machine's proxy | bundle could not be built there | `HELM_BIN`, `PULL_MIRROR`, `KUBE_VIP_PULL` in build.sh |

Also added: k3s is installed with every proxy variable removed, a WARN for a proxy in the environment and
for few free inodes, a clock check (2 s) when a pasted join line runs on node 2 or 3, `restorecon` of
`/var/lib/rancher` and `/etc/rancher` after the SELinux policy goes in, `./install.sh support`, and
`sanset-upgrade status` saying "v0.9.1 to v0.9.2: done" instead of "v0.9.2 to v0.9.2".

### Not proven in the rig (check on site)

- **SELinux enforcing**: a container cannot enforce SELinux. The el8/el9 `k3s-selinux` rpms are in the bundle
  and installed by preflight; `container-selinux` must come from RHEL. After the install: `ausearch -m avc -ts recent`
  should be empty.
- **firewalld**: not in the UBI image. The install opens 6443, 2379-2380, 10250, the NodePorts and 8472/udp and puts
  the pod and service networks and the 3 nodes in the `trusted` zone (k3s' documented setup). If desks cannot reach
  the UI while `curl -k https://<node IP>:30081/` works on the node, look at firewalld's forwarding
  (`firewall-cmd --list-all-zones`); k3s' own advice is to turn firewalld off when the network already protects the VMs.
- **kube-vip on VMware**: in the rig the VIP is announced with ARP on a Docker bridge. On VMware it is the same ARP;
  a port group with MAC changes / forged transmits refused does not affect it (kube-vip uses the node's own MAC).
- **Real 16 vCPU / 32 GiB sizing**: the rig ran small requests (`site-values` with low resources) on 4 shared cores.

## Things that bite on RHEL, and what the install does

| Risk | What happens without care | What the bundle does | Your part |
|---|---|---|---|
| SELinux enforcing (RHEL default) | k3s' containers are denied (AVCs), pods crash | installs the bundled `k3s-selinux` for el8/el9, sets `selinux: true` for k3s, relabels `/var/lib/rancher` | `container-selinux` from the RHEL ISO/Satellite before; after the install `ausearch -m avc -ts recent` is empty |
| firewalld running (RHEL default) | nodes cannot reach each other's API/etcd/pod network | opens 6443, 2379-2380, 10250, 30081, 30427 tcp, 8472 udp; trusts 10.42/16, 10.43/16 and the 3 nodes; the agent port only to the nodes | allow 443 to the VIP from desks; if the UI answers on a node but not from a desk, see firewalld above |
| `HTTP(S)_PROXY` in `/etc/environment` or the shell | k3s' installer copies it into k3s' service; containerd and node traffic go to the proxy | k3s installed with all proxy variables removed; the check warns | nothing; pods never see it |
| Small `/var` | images (~1.2 GB per node incl. k3s), etcd, VictoriaMetrics (~220 GB per copy for a year) fill it; at 10% free the kubelet evicts pods | the check FAILs under 100 GB free and WARNs under 450 GB where `/var/lib/rancher` lives | one 600 GB disk, or `/var/lib/rancher` on its own large XFS volume. With the site's own VictoriaMetrics ~70 GB is enough |
| Disk full anyway | VictoriaMetrics goes read-only, pods evicted | `install.sh status` lists evicted pods; `df -h /var/lib/rancher` | lower `victoriametrics.retention` (values), free space, pods come back by themselves |
| Clock skew | etcd elections flap, certificates "not yet valid" | the check needs NTP synced; SSH install and pasted joins refuse more than 2 s between nodes | chronyd to the site NTP on all 3 |
| Certificates of the sources | the image has no CA roots: every https source and LDAPS fails "certificate signed by unknown authority" | `CA_DIR` becomes ConfigMap `sanset-ca`, mounted at `/etc/sanset/ca/` | the internal CA PEM; for a self-signed Unisphere/vCenter/PowerFlex certificate put that certificate itself in `CA_DIR` and set `ca_file: /etc/sanset/ca/<file>` on the source. `insecure_skip_verify: true` exists per source for a lab only |
| AD over LDAPS | sign-in fails; 5 wrong passwords lock the account | one bind per pod per 30 minutes after a failure; `config.api.auth.ca_file` | the AD CA PEM in `CA_DIR`; test with one account |
| RHEL 8 vs 9 | RHEL 8 is cgroup v1 (see fix 1); el8 needs its own SELinux rpm | both rpms bundled; v1 allowed | prefer cgroup v2 on RHEL 8 |
| DNS | pods cannot resolve the sources | pods use the node's `/etc/resolv.conf` through CoreDNS | the site DNS in `/etc/resolv.conf` before the install |

## When something fails: collect the logs

```
sudo ./install.sh support      # on node 1, inside the bundle folder
```
Writes `/tmp/sanset-support-<node>-<time>.tar.gz`: per node the OS, CPU/RAM/disk/inodes, clock, cgroup,
network, proxy variables, SELinux state and today's AVCs, firewalld zones, listening ports, `install.sh check`,
the k3s and upgrade-agent journals, k3s config (token cut); for the cluster: nodes, pods, events, PVCs,
Helm history, `describe pods`, the SANset config (passwords cut), every pod's log (and the previous one after
a restart), `install.sh status`. With `JOIN=ssh` it fetches the same from nodes 2 and 3; otherwise run it there
too. It only reads, and never takes Secrets. Look through it before it leaves the site.

## Troubleshooting

| You see | Why | Do |
|---|---|---|
| `FAIL` in `./install.sh check` | the line says | fix, run again |
| `k3s did not start` + errors | the errors say; the hint under them names the usual cause | fix, run `./install.sh cluster` again |
| `no bootstrap data found in datastore` | a first start failed earlier | run again: the install resets a never-Ready node |
| `bootstrap data already found and encrypted with different token` | a node joined with another token | use the join line printed on node 1 |
| `ErrImagePull` / `ImagePullBackOff` | that node did not load the images | on it: `sudo ./install.sh k3s` |
| api `Running` not Ready, collector log `first fetch failed` | a source URL, token, CA or DNS | fix on Settings > Sources once the UI opens (10 minutes), or in `site-values.yaml` and run `cluster` again |
| api log `lookup ... i/o timeout` | pods on different nodes cannot reach each other | 8472/udp between nodes; with `FLANNEL_BACKEND=host-gw` an IP filter drops pod traffic: reinstall with vxlan |
| UI does not answer on the VIP, answers on `https://<node>:30081/` | VIP not announced or 443 blocked | `k3s kubectl -n kube-system logs ds/kube-vip-ds`; VIP free and on the nodes' subnet; firewall |
| one node down | etcd keeps a majority with 2 of 3 | bring it back; SANset keeps working |
| two nodes down | etcd lost its majority: the API is read-only/stopped | bring one back; if gone for good: [deploy.md](deploy.md) "k3s certificates and etcd" (restore a snapshot) |
| disk full on a node | kubelet evicts pods at 10% free | free space; VictoriaMetrics retention in values; see [deploy.md](deploy.md) Layout |
| sign-in fails | LDAP URL, CA, group, or a locked account | `k3s kubectl -n sanset logs deploy/sanset-api \| grep -i ldap`; AD locks after 5 wrong passwords |

## How to rerun this proof

Scripts used (not in the repo, rig only): 3 privileged `ubi9-init` containers on `docker network create --internal`,
the bundle copied in, `./install.sh cluster` with `JOIN=manual`. The details and the sandbox-only tricks are in the
project notes (install.md).

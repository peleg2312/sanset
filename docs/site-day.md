# Site day

First run on the real estate. One command checks every assumption the docs and the bug hunt
left "to check on site". It only reads: GET, plus POST for logins and queries (the probe's
own transport refuses PUT, PATCH and DELETE, and line R1 counts every call it sent).
Nothing leaves the site until you have looked at it.

## Before

- A machine inside the site that reaches every source (the collector node is fine).
- `sanset` binary (from the air-gap bundle) and a config with every source, read-only accounts,
  a `type: kuparashit` source (the kuparashit API: URL and token from Gilad) or `collector.kuparashit_dir`,
  and `api.vmauth_url` (the VictoriaMetrics with Harvest's metrics).
- Passwords in files the config points at.
- About 1 GB free memory and 200 MB disk.

## Run, in order

```sh
# 1. One source first, to check the account and the URL.
sanset probe -config site.yaml -source <one aria name>

# 2. Everything. The first block is one line per source: OK, CHECK or FAILED and why.
#    Use a new capture folder each time.
sanset probe -config site.yaml -capture /tmp/sanset-site-day > /tmp/probe-onsite.txt
head -80 /tmp/probe-onsite.txt                       # the summary
sanset probe -config site.yaml -format json > /tmp/probe-onsite.json   # the same, for scripts

# 3. Look through the capture before it leaves.
less /tmp/sanset-site-day/probe.md
grep -rniE '<domain>|<site name>|<a known host>|<a known VM>' /tmp/sanset-site-day

# 4. Topology from the real exports (no writes to any source).
sanset topology -kuparashit <kuparashit dir> -out /tmp/topology.db

# 5. The team brain (with a brain: section and the token in its token_file).
sanset probe brain -config site.yaml > /tmp/probe-brain.txt
```

Options: `-summary` prints only the summary block. `-format markdown|json`. `-source NAME`
(or `kuparashit`, `harvest`) runs one part; the checks across sources (A5, A8, U2, U3, M9, P6)
need the whole run. `-kuparashit DIR` and `-vm URL` override the config. `-no-extra` skips the
few extra calls. `-capture-kb 256` caps each file, `-capture-per-call 3` files per kind of call.

Load: the same as one collector cycle per source, plus about 5 calls per Unisphere server and
PowerFlex system, 2 per Aria, 1 per OpenShift (storage classes) and about 90 small GETs to
VictoriaMetrics. 3 to 5 minutes.

## Reading the output

Each source gets one summary line:

- `OK`: every check below is ok or info. Nothing to do.
- `CHECK`: the line names the first thing to look at, by id, and `(+N more)`. Find every
  `WARN` line of that source in the details (or `"level": "WARN"` in the JSON) and do what
  the checklist says for its id.
- `FAILED`: the cycle failed; the line has the error. Fix it (account, URL, CA) and run that
  source again with `-source`. kuparashit API: 401 is the token (`token_header`, `token_prefix`),
  404 a path (`esx_path`, `vms_path`, `ds_path`); an unknown shape names the top-level keys it saw.

A FAILED line ends with `-> what it means and what to do`, chosen from the error text
(internal/probe/diagnose.go). The usual ones:

| The line says | Meaning | Do |
|---|---|---|
| `connection refused` | nothing listens on that port | the port in `url`, the service, a host firewall |
| `no such host` | the name does not resolve here | `url` host, DNS, /etc/hosts |
| `timeout awaiting response headers`, `TLS handshake timeout`, `i/o timeout` | the source takes the call and never answers | firewall dropping, source overloaded; curl the URL from this machine |
| `context deadline exceeded` | the source did not finish in 60% of its interval | as above; a `(the source's last answer: HTTP 503 ...)` tail says what it said before |
| `x509: ... unknown authority` | CA not trusted | `ca_file` with the source's CA (never `insecure_skip_verify` on a real source) |
| `x509: ... IP SANs` or `valid for` | the certificate is for another name | use the name in the certificate as host in `url` |
| `server gave HTTP response to HTTPS client` | the port speaks plain HTTP | wrong port, or a proxy in front |
| `HTTP 401` / `HTTP 403` | wrong account / account lacks the read role | password file, role (docs/sources.md) |
| `HTTP 404` | address answers, path unknown | `url`, or a version without this API (docs/versions.md) |
| `invalid character '<'` | the answer is a web page | login page, proxy or wrong port |
| `decode: EOF`, `unexpected EOF` | empty or cut answer | proxy limit, source restart; run again |
| `env X is not set` | the password is not where the config says | set the variable or file on the machine running the probe |
| `internal error while reading the answers` | the probe hit a bug on this site's data | send the line and the log line `probe panicked` |

A dead VictoriaMetrics ends the `harvest` line after one wait (30 s) with "does not answer".
`-source NAME` with a wrong name lists the names it takes.


In the details every check is `check <level> <id> <name>: <detail>`. In JSON each report has
`status`, `why` and `checks[]` (`name` starts with the id).

## The checklist

Go through it in order. "WARN: do" is what to do when the line says WARN. Every line also
answers an open question: write its detail into docs/probe-results.md.

### Every source

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| R1 | read-only | calls sent: GETs, POSTs by path (logins, queries), no write | Never WARN. If a POST path is not a login or a query, stop and report it. |
| R2 | cycle over its deadline | the cycle fits in 60% of the interval | Note the source and its step times; raise its budget or lower batch sizes. |
| F1 | field check: N MISSING | every field a parser uses is in the real answer | Each MISSING row in the field check is a parser fix: bring back the capture of that call. Optional fields (empty means none, planned features) are listed but do not count. |
| S1 | step ... failed | a best-effort call (replication, VTrees, storage classes) answered an error | Note the error; the collector skips that part for this source. |
| T1 | clock (HTTP Date) | source clock within 30 s of this machine | Fix NTP on the source (or here, T3). Samples keep the source's time. |
| T2 | newest sample | newest sample is not in the future | Same as T1. |
| T3 | ntp (local) | this machine is synchronized | Fix NTP here first, then run again. |
| T4 | timezone (local) | this machine's time zone | Info: the site is Asia/Jerusalem (Helm `global.timeZone`). |
| T5 | FAILED with HTTP 503/429 | the source was busy | Run that source again in a few minutes. Note which code it answered (503 vs 429). |

### kuparashit (the API source)

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| K1 | esx/vm/ds download size | bytes of each download and whether the server gzips | Info only: a big answer without gzip is slow, not wrong. Ask the owner to turn on gzip. |
| K2 | esx/vm/ds first byte | how long the server builds the answer (limit 5 min) | Over 2.5 min: ask the owner to cache the answer; until then expect failed hourly syncs on a slow day. |
| K3 | change check | the API sends ETag or Last-Modified | Info: no validators means every hourly fetch downloads all three. |
| K4 | pwwn forms | how HBA WWPNs are written (colons expected) | Some values are not read as a WWPN: send the quoted form back; those hosts have no SAN path. |
| K5 | datastore device forms | naa., eui. (PowerFlex), none (NFS), several (extents), vSAN | `unknown` forms are taken as "not on a SAN device": if they are SAN datastores, send the form back. |
| K6 | eui devices on hosts | ESXi hosts list PowerFlex eui.* devices | Info. P6 compares the eui prefixes with the PowerFlex system ids. |
| K7 | vCenter spellings / vCenter X | the same vCenter name in esx, vm and ds | A vCenter missing from one download: ask the owner why; its hosts or VMs vanish. Spelling differences are joined ignoring case (info). |
| K8 | escaped VM names | VM names holding %2f %25 %5c | Open one such VM in Aria: if Aria shows "/" instead of %2f, those VMs get no numbers: report it. |
| K9 | VMs without a host; VM datastores not in the ds download | templates and powered-off VMs; datastore cluster names | A VM naming a datastore the ds download lacks (a datastore cluster?): send an example back. |
| K10 | hosts with HBA WWNs | every ESXi host carries its WWPNs | Hosts without WWNs get no path: check they are FC hosts; UCS or MDS FLOGI must name them. |
| K11 | duplicate VM names, download problems | names unique per vCenter; no rows without vCenter | Ask the owner to key by moref or path; only the last one is kept. |
| | kuparashit vcNN: per-path state (field check) | the folder exports carry per-path state (CLAUDE.md open question) | Expected MISSING today; note it. |

### Aria

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| A1 | samples per stat key | every stat key returns samples (the _peak keys and cpu ready are the least certain) | Write the keys with 0 into docs/probe-results.md with the Aria version; set `aria.stat_keys` to the names this version uses. |
| A2 | timestamps on 5-minute boundaries | samples are 5-minute roll-ups | Raw collection times: report it; the gap checker would count buckets wrong. |
| A3 | lag per vCenter | every vCenter's newest sample within 20 min | A vCenter far behind: its remote collector or adapter is slow or stopped. Fix in Aria. |
| A4 | VMs without data | retained (deleted) VMs answer no stats | Info: one re-fetch batch per cycle. |
| A5 | vCenter in two Aria sources | two Aria sources are separate clusters | The same vCenter in two sources: they are nodes of one cluster. Keep one source. |
| A6 | auth header | `OpsToken` works | Only `vRealizeOpsToken` works: old vROps; record the version, the collector needs a change. |
| A7 | aria version | 8.6 to 8.18, or 9.0 | Record it; look at A1 and the field check. |
| A8 | vCenter names against kuparashit | Aria's vCenter names match kuparashit's (or their first label) | No match: those VMs get no numbers. Report both spellings. |

### Unisphere

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| U1 | unisphere version, arrays | 10.1 or later; array models and ucode | Below 10.1: upgrade Unisphere; SANset does not read it. |
| U2 | remote arrays | arrays seen only remotely are local on another configured Unisphere | An array local nowhere in the config: add the Unisphere where it is local. |
| U3 | array local on two Unisphere servers | each array is local on one server | List the array (`unisphere.arrays`) only under the server registered for its performance data. |
| U4 | masking objects | enhanced masking-views, port-groups, hosts, host-groups answer | 0 views: no VM-to-port path for this server; bring back the capture. Classic (info) is fine. |
| U5 | storage groups in performance | StorageGroup metrics cover every storage group | Unisphere leaves some (empty ones) out: fine, they are re-asked by id; watch `sanset_pull_missing_objects`. |
| U6 | effective_wwn and storage groups | Metro/NDM volumes (wwn != effective_wwn); volumes in several groups (cascaded) | Info: write the counts down. |

### MDS

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| M1 | nx-os version, modules | 8.4 to 9.4 | Record it; look at the field check for missing keys. |
| M2 | switch wwn | `show wwn switch` prints "Switch WWN is ..." | Not read: interface zone members stay unresolved. Bring back the switch's answer to `show wwn switch`. |
| M3 | device-alias database | the alias database is read | Empty: no alias zoning, or refused (look at the field check). |
| M4 | zone members | members by pwwn, device-alias, interface, fcid; how many resolve | Aliases not in the database or unknown forms: bring back the `show zoneset active` capture. |
| M5 | chunk mode, NX-API answer size | the zoneset fits in one reply, or was read in pieces | Info only: chunk mode works; note which commands needed it. |
| M6 | counter keys | which keys feed TxWait, RxWait, credit loss | No matching key: that counter stays empty on this release. A key containing another (credit_loss and credit_loss_recovery): counted twice, report it. |
| M7 | SAN Analytics | capable switches answer `show analytics` | Refused on capable hardware: `feature analytics` off or ports not in analytics. No flow pages until on. |
| M8 | 64G ports | RxWait on 64G needs 9.3(2)+ | Plan the upgrade if RxWait is wanted. |
| M9 | interface zone members on other switches | every switch WWN named by interface members is a configured switch | A WWN no source has: a switch missing from the config, or a per-VSAN WWN. Report it. |

### UCS Central

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| C1 | ucs version | Central 2.0 or 2.1 | Record it. |
| C2 | fcPIo.adminState, fcPIo.ifRole | the fields that leave disabled and storage ports out of the uplinks | Not filled: unused FC ports count as uplinks (amber "uplinks 2 / 4 up"). Bring back the fcPIo capture. |
| C3 | FC uplinks | uplinks per domain, breakout ports (6536) | Compare with the cabled uplinks of two domains. |
| C4 | domains, domains with no servers | every domain has vHBAs | Probably Intersight-managed (IMM): its hosts map through MDS FLOGI only. |
| | (by hand) | an unassociated blade keeps its old WWPN in adaptorHostFcIf? | Look at one disassociated blade in Central. |

### PowerFlex

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| P1 | powerflex version | 3.5 to 4.x (Gen1) or 5.x (Gen2) | Below 3.5 or above 5.x: leave the system out. |
| P2 | login | 4.x `/rest/auth/login`, or 3.6's fallback to `/api/login` | FAILED with a 500 on login: the fallback does not try; report it. |
| P3 | bulk querySelectedStatistics (5.x: /dtapi metrics) | one bulk statistics call works | Check the account role and the gateway version; bring back the step error. |
| P4 | SDC os types | ESXi SDCs say `Esx` | No `Esx`: ESXi hosts are not found as SDCs. Report the values. |
| P5 | pool names | each pool name is in one protection domain | Same name in several PDs: Capacity shows PD/pool; check the Impact page tells them apart. |
| P6 | eui datastores against PowerFlex systems | ESXi's eui.<system id><volume id> uses the REST system id | Prefixes that are no system id: a system missing from the config, or another eui form (matched by volume id only). On one host compare `esxcli storage core device list` with PowerFlex Manager. |
| P7 | 5.x checks | units and names on 5.x | Bring back the step errors. |

### OpenShift

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| O1 | kubernetes version | 1.25 to 1.30 | Record it. |
| O2 | token expiry | the token lives more than 30 days | Make a new token (versions.md) and update the Secret. |
| O3 | csi ... handle forms, unmapped handles | PowerMax and PowerFlex volume handles in the known forms (Metro has `:`) | Bring back the `handle forms` line. Those PVs show no device. |
| O4 | Failed PVs | no PV in phase Failed | `oc get pv | grep Failed`: their volume may be gone. |
| O5 | Trident backend types | ontap-san / ontap-nas, no ontap-san-economy | Economy PVs map to their shared FlexVol, not their own LUN. Note how many. |
| O6 | static FC PVs | static FC PVs give a WWID | targetWWNs + lun only: no device for them. |

### Harvest (in VictoriaMetrics)

| Id | Line | What it confirms | WARN: do |
|---|---|---|---|
| H1 | ONTAP clusters | Harvest writes to this VictoriaMetrics | No cluster: point `-vm` at the right VictoriaMetrics. |
| H2 | Harvest metric prefix | plain names (lun_labels, not netapp_lun_labels) | Remove `global_prefix` from Harvest's Prometheus exporter. |
| H3 | ONTAP clusters with no serial_hex on lun_labels | LUN serials on every cluster | Stock Harvest has no LUN serial before 26.02, whatever the ONTAP version: upgrade Harvest or add `sanset_lun_serial.yaml` (docs/vendor/harvest.md). Until then those LUNs do not map to ESXi. |
| H4 | snapmirror_labels | the `source_cluster` label is there | Without it a source volume is matched by SVM:volume only. Update Harvest. |
| H5 | fc_lif_labels | SANset's fc_lif template runs | No series: add SANset's fc_lif template (docs/sources.md); no NetApp LIFs on the path until then. |
| H6 | qos_detail_volume_resource_latency, fcp_util_percent, headroom_aggr_current_utilization | templates on every cluster | Turn on the template (fcp, headroom) for those clusters. Delay centers: Harvest 25.02+ ships no workload_detail_volume template; add SANset's (docs/diagnosis.md). |
| H7 | harvest version | read from labels | Read it on the Harvest host (`bin/harvest version`). |
| H8 | victoriametrics flags, search.*, retentionPeriod | VictoriaMetrics limits | `/flags` unreachable: run again with `-vm http://<victoriametrics>:8428`. Set `-search.maxQueryLen=256KB`, `-search.maxQueryDuration=5m`, `-retentionPeriod=35d` or more. |

### By hand (the probe cannot see these)

- Aria: does it list retained (deleted) VMs? (A4 counts them if it does.)
- Unisphere: does `volumes.storage_groups` list the parent of a cascaded group? (U6 counts volumes in several groups.)
  Is SRDF reported for the R2 side's storage group (Replication page lists a pair twice if so)?
- Unisphere device latency chart: open one device page; an empty chart means the POST answer shape differs.
- ESXi: `esxcli storage core device list | grep -i eui` on one host against PowerFlex Manager (P6).
- vSphere: a VM with "/" in its name in kuparashit and in Aria (K8).

## Bring back

- The folder `/tmp/sanset-site-day` (it holds `probe.md`, the sanitized report with the summary first).
- Nothing else. `/tmp/probe-onsite.txt` and `.json` have real names: they stay on site.

What the capture holds and how it is sanitized: `README.txt` in the folder. Names, addresses,
serials and WWN tails are hashed with a key that is never written; secrets say REDACTED.
When in doubt about a file, delete it. The field check in `probe.md` does not need the files.

## After

Paste the tables of `probe.md` into docs/probe-results.md. Every `CHECK` line has an id above.

## Vendor behaviour the FAILED hints rely on

- Go net/http (pkg.go.dev/net/http, Transport): `net/http: timeout awaiting response headers` is
  ResponseHeaderTimeout, `net/http: TLS handshake timeout` is TLSHandshakeTimeout, `http: server gave HTTP
  response to HTTPS client` is a plain HTTP answer to a TLS hello. A URL error's text carries the full URL
  with its query string; the summary line shortens it, the details keep it.
- Go crypto/x509 (pkg.go.dev/crypto/x509): `certificate signed by unknown authority` (CA missing in `ca_file`),
  `doesn't contain any IP SANs` and `is valid for X, not Y` (host in `url` is not a name in the certificate),
  `has expired or is not yet valid` (certificate dates or this machine's clock).
- A 503 or 429 with `Retry-After` (RFC 9110 section 10.2.3) is waited out by the probe's client up to its cap;
  when the wait uses up the source's deadline the error keeps the answer ("last answer: HTTP 503").
- VictoriaMetrics (docs.victoriametrics.com, single-node): `/flags` lists the running flags and exists on VictoriaMetrics
  itself, not behind vmauth; `-search.maxQueryDuration` defaults to 30s, so a query that takes longer fails with
  a 422 and a timeout message. The probe asks 36 count queries first and stops at the first call that gets no
  answer at all (refused, timeout, TLS).

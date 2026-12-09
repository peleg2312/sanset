# Production risks

What can go wrong on site, what SANset now does about it, and what only the site can confirm.
Review of 2026-12-08: vendor docs and release notes for every source, plus a code audit of
sources, collector, topology, deploy and sign-in. Support matrix per version: docs/versions.md.
Checks to run on site: docs/site-day.md.

## Versions

| Source | Works | Breaks or limited | What SANset does |
|---|---|---|---|
| Unisphere for PowerMax | 10.1 to 10.5 | 10.0 and older (no enhanced API) | Refuses below 10.1 with a clear error. Performance categories return KPI metrics only by default, so SANset asks `metric_type=All` and falls back on 400. Classic calls use the server's own API version, so Dell dropping old version prefixes does not matter. |
| PowerFlex | 3.5, 3.6, 4.0 to 4.6, 5.x | 5.x metric units and pool activity names are read from Dell's clients, not seen on a real system yet | Login tries 4.x, falls back to 3.x on 400/401/403/404/405. If the bulk statistics call is missing, switches to the per-type call. A 5.x system (genType EC) reads `/dtapi/rest/v1/metrics/query` instead; the probe checks names and units. |
| Aria / vROps / VCF Ops | 8.6 to 8.18, 9.0 | 8.6 to 8.10 may only accept the old `vRealizeOpsToken` header | Tries `OpsToken`, falls back to `vRealizeOpsToken` on 401 and remembers it. |
| MDS NX-OS | 8.4 to 9.4 | No public JSON reference for 8.4 | Tolerant parser; a rejected command no longer stops counters. RxWait only on 64G ports from 9.3(2). SAN Analytics only on 32G/64G hardware. |
| UCS Central | 2.0, 2.1 | Domains in Intersight Managed Mode are invisible | Probe warns on domains with 0 vHBAs. |
| ONTAP via Harvest | ONTAP 9.12.1 and later | 9.8 to 9.11 need ZAPI. Stock Harvest has no LUN serial before 26.02 (any ONTAP) and no `lun_total_ops` before 25.11, so NetApp LUNs can't map to ESXi devices without `sanset_lun_serial.yaml` | Chart lists `Rest, Zapi` and `RestPerf, ZapiPerf`. Probe lists clusters with no `serial_hex`. ZAPI is gone in ONTAP 9.18.1. |
| OpenShift | 4.12 to 4.17 (k8s 1.25 to 1.30) | Bound service account tokens expire in 1 h | Use a manual token Secret or `oc create token --duration`. Probe warns when the token ends in under 30 days. |
| k3s | | Certificates expire after 12 months; renewed only on restart | docs/deploy.md: yearly rolling restart or `k3s certificate rotate`. |

## Fixed in this round

Hangs and timeouts
- A source that accepts the connection and never answers could stop its job forever (and freeze leader hand-over). Now 30 s for response headers, 10 s for logout.
- Retry-After as a date, capped at 60 s; Unisphere's `retry_after_ms`; a cut GET body is retried.
- New `tls_server_name` per source, for connecting by IP to a certificate with a host name.

Partial outages (one array, one vCenter, one system down)
- One bad or half-written kuparashit file stopped every topology rebuild. Now that file is skipped and that vCenter's last good copy is used (also after a restart). With no good copy at all, nothing is called safe to remove.
- The full topology build at site scale takes about 23 s, but its job had an 18 s deadline: on a real estate the topology would never have finished. The build now has its own budget (found in the full-scale run).
- A vCenter export with 0 hosts, or half its hosts gone, replaced the good one and made its LUNs look unused (false "safe to remove"). Now the old copy stays for 1 hour.
- Empty answers (PowerFlex during MDM switchover, an array with 0 volumes, OpenShift with 0 PVs, a UCS domain with 0 vHBAs) wiped that system from the topology. Now the last good inventory stays until the smaller answer repeats 3 times.
- An ONTAP cluster whose Harvest stopped for 2 hours vanished. Now kept, marked stale, up to 7 days.
- One failing PowerMax array stopped inventory for every array on that Unisphere. Now per array.
- Unisphere lists remote SRDF arrays too. They are now skipped, so the same array is not counted twice.
- A switch that rejects one command lost all its counters. Now counters run alone.
- One missing object, or VictoriaMetrics being down, opened the source's circuit breaker and skipped whole cycles. Now only real failures count.
- Samples could be lost when the write failed after the "pulled up to" mark moved. The mark now moves only after a good write.
- Inventories of removed sources kept old arrays and switches alive. Now only configured sources load.

Clock and leadership
- Leader election trusted the other node's clock: with skew both collectors polled. Now each node judges by its own clock; the leader steps down early if renewals fail.
- Aria or Unisphere clocks ahead or behind could stall pulls or force 1-hour re-reads every cycle. Now clamped; new metric `sanset_source_newest_sample_age_seconds` (was `sanset_source_clock_skew_seconds`).
- Capacity and other state values looked current for 24 h after a source died. Now they stop 15 min after the last real value.
- The gap checker took the biggest bucket of 24 h as "expected", so retiring VMs looked like a gap for a day. Now the median.

Topology file and upgrades
- A crash during the build could leave a corrupt file that froze the topology. Now fsync before rename, and a bad previous file is skipped.
- During `helm upgrade`, old API pods downloaded the new-schema file every 30 s and threw it away. Now the schema is sent in a header and checked first. docs/upgrade.md has the order and `--timeout 15m`.

Install and deploy
- API pods crash-looped when the AI key or MCP tokens file was set (secret not mounted). Fixed.
- VictoriaMetrics default limits (16 KB query, 30 s) are too small for SANset's queries. Chart sets them; docs/deploy.md lists them for an external VictoriaMetrics; probe checks them.
- Disk: VictoriaMetrics stopped writing at the same point the kubelet evicts pods and deletes images. Raised to 120 GB free; images are re-imported at every k3s start.
- install.sh: preflight (firewall ports, swap, NTP, noexec /tmp, NetworkManager), SELinux on RHEL/Rocky (bundled k3s-selinux rpm), full path to k3s under sudo.
- Harvest: CA mount for ONTAP certificates.

Sign-in
- LDAPS needs `ca_file` (the image has no CA list): now required.
- AD lockout (site locks after 5): the per-user limit was 5 per pod (15 across 3 pods). Now 1 per pod per 30 minutes (3 in all), counted before the bind, never retried, plus a per-IP limit; not-in-group does not count. The Settings test allows one wrong password per 30 minutes.
- `user@domain` and `DOMAIN\user` both work; next DC is tried on timeout or busy.
- HTTPS for the UI (`api.tls`); sign-in over plain HTTP is refused unless allowed.
- The session key is re-read when it changes, so a rotation no longer gives random sign-outs.

## Still to check on site

Run `sanset probe` (docs/site-day.md). Each of these is a row in its "Site checks" table.
- Unisphere: accepts `metric_type=All`? Storage group allocated capacity arrives? `local` field on arrays?
- PowerFlex: version string format; bulk or per-type statistics; latency unit (assumed microseconds). On 5.x: the `5.x ...` checks (metric names, capacity unit, pool activity names, NVMe/TCP device ids).
- Aria: which token header works; `VMEntityVCID` and `VCURL` names on 9.x.
- MDS: JSON key names on 8.4; answer sizes on the big directors (over 1 MB NX-API switches to XML); which switches answer SAN Analytics.
- UCS Central: endpoint and classes; any domains in Intersight mode.
- Harvest: version, whether `qos_detail_volume_resource_latency` still exists, `serial_hex` per cluster, ONTAP versions.
- OpenShift: CSI volume handle formats (SRDF/Metro), token expiry.
- kuparashit: does it write files in place (half-written files possible) or by rename? Duplicate VM names?
- Clocks: every source and node within 30 s (probe reads each source's Date header).
- VictoriaMetrics (built-in or yours): flags and retention of 35 days or more.
- AD: whether the ingress sets X-Forwarded-Proto.
- Nodes (RHEL): SELinux mode (install assumes enforcing), firewalld.

## Known limits left

- A kuparashit file that was never readable has no last good copy (copies are kept in `<inventory_dir>/kuparashit-last-good`, so restarts are covered). That vCenter is left out, and while it is, Reclaim and the LUN page answer "check first" for everything.
- `helm rollback` re-applies the Settings screen values stored with the older release. Back up the `-settings` ConfigMap before an upgrade (docs/upgrade.md).
- Intersight-managed UCS domains are not read at all.
- PowerFlex 5.x: the node-down impact still counts like the 2-copy mirror (two nodes of one domain down = lose access), which is on the safe side for erasure-coded pools. Pool health is a state, not bytes.
- No alert yet on k3s certificate expiry (no metric reaches VictoriaMetrics); docs give a yearly check.

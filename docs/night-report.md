# Night report, 8-9 December 2026

Gilad's ask (21:56 UTC, 23:56 Israel): keep everything working overnight. Make it easy for real users, add the
tools NDFC and Nexus Dashboard give, make it look good, pull FI port data from UCS Central, and prove the
offline bundle really installs. Then build the install zip and an explanation zip (HTML guide and PowerPoint)
last, from the final code.

## The result

- **Final code:** main `c3e0b83` (code), `3b19251` (adds `docs/guide/`). The whole full tier passed on `c3e0b83`
  (race, scale build, slow tests, UI build and tests, no-internet check, wasm demo, full-scale estate smoke).
- **Install zip:** `/mnt/project-files/release/sanset-install-v1.0.0.zip` (386 MB, sha256 `2a14bee2…b203`,
  `SHA256SUMS` and `.sha256` next to it). It holds README-FIRST.html, the signed bundle, offline-install.md,
  `guide/` and release.pub. It was installed from the zip on 3 fresh RHEL 9 nodes **with no network**: 3 etcd
  members, 11 pods from the bundled images, 0 image pulls. The UI opened with no source reachable, and
  `install.sh status` said ALL GOOD.
- **Explanation zip:** `/mnt/project-files/release/sanset-guide.zip` (7.4 MB). It has the offline HTML guide
  (why SANset, the SAN in two minutes, 10 everyday jobs, every page, install, FAQ) and a 15-slide
  `sanset-overview.pptx`. The same files are inside the install zip under `guide/`.
- **Live demo:** https://claude.ai/artifact/EhWqhCwoLgDCFSZt1Gq7Wv, rebuilt from `c3e0b83`.

## What was done (PRs 215-239)

| Area | PRs | What changed |
|---|---|---|
| Offline bundle | 229 | 12 install and upgrade fixes found by a real no-network install. k3s never started on RHEL 8 (cgroup v1). The UI never opened when kuparashit failed on day one (now it opens after about 10 min). Helm 4 rollback always failed and then blocked upgrades. Images raced on join. NSX-style IP filters dropped pod traffic (now vxlan). Also added `./install.sh support` (read-only log tarball from all nodes), a clock check on joins, proxy vars stripped, and `docs/offline-install.md` (checklist, failure cases, troubleshooting). |
| UCS FI data | 224, 231 | From UCS Central: FI uplinks (state, speed, SFP), SAN port-channels, faults, vHBA pinning and port counters (best effort). New FI page `/fabric/fi/<domain>/<A|B>`, the FI on every SAN path, FI causes in Why is it slow, and FI root causes on Home. When Central gives no counters, the page says so and shows the MDS port each uplink lands on. |
| NDFC / Nexus Dashboard tools | 222, 230, 234 | Fabric map (ISLs per site and fabric), Zones browser, End devices, Top ports with traffic history, and Switch inventory (hardware, licences, VSANs, port use). The Fabric hub is grouped into Health / Inventory / Traffic. Maintenance impact gained array and PowerFlex targets, and transit is checked against the ISL map. |
| Home and navigation | 215, 218, 220 | Dense Home. Repeated problems are folded into one row. One problem count everywhere. Full array names. Cascading list filters. A switch picker. |
| Sites | 216 | Site filter on every page. |
| Easy for non-experts | 219, 225, 235 | Plain answer at the top of each page, 14 new glossary tooltips, and an honest LUN verdict. Normal things (FI uplinks "in no zone", unused ports) are no longer flagged. |
| UX sweep | 217, 221, 223, 228, 236 | One error look with Retry. The 8 admin tasks were walked on the bad-day estate (slow VM, remove LUN, reboot impact, capacity, fabric health, what changed, morning check, search by WWPN/NAA). Fixes: culprit links, honest counts, and search by WWPN and NAA. |
| Correctness | 232, 233, 237, 238 | No false green before the first array data ("not measured yet"). Diagnosis is never stale after array data lands. Demo tests run on a fixed clock, which removed the evening and midnight failures; the 3 real bugs behind them are fixed. New verdict: host side first when the VM-minus-array gap is bigger than the group's latency. An answer that cannot be encoded is now a 500 with a reason, not an empty 200. |

Acceptance passes: 4 runs as a storage admin and as a non-expert on the full-scale simulator (36,180 VMs). Each run
visited every page plus detail pages (48 in the last run), cold and warm. The last pass, on `c3e0b83`, found no
console errors, no API errors and no internet requests.

## Night of 2026-12-09/10: metrics, UI, diagnostics and resilience hunt (PRs 259, 261, 263)

Two rounds, 18 agents in teams (metrics pipeline, UI, diagnostics, resilience), checked against vendor docs
(VictoriaMetrics, Harvest, k3s, client-go, Go TLS). Every fix has a test. Findings per area: docs/diagnostics.md,
docs/tls.md, docs/logging.md, docs/deploy.md, docs/freshness.md, docs/versions.md ("Vendor behaviour" sections).

| Area | What was wrong on a real site | Now |
|---|---|---|
| Metrics writes | A 429 from vmauth/vmagent dropped the batch. A writeURL with no path lost all data silently (vmagent drops 400s). NaN/Inf samples poisoned sums. | 429 retried with Retry-After; chart refuses a path-less writeURL; bad samples dropped and counted; write failures shown on Home and Sources and mark the cycle half working. |
| Metrics reads | VictoriaMetrics limit errors and proxy pages printed as raw text or "invalid character". Harvest exporting `vserver` instead of `svm` left NetApp pages empty. | One readable line naming the `-search.*` flag; every Harvest query works with `svm` or `vserver` (sansim `harvest-vserver`). |
| Settings test | Passed a database that refuses SANset's long queries; showed "VictoriaMetrics 2.24.0"; cluster URLs could not be saved. | 20 KB POST query check, real version, `/select`→`/insert`, Harvest label warnings. |
| UI on partial data | A quiet site sent `null` lists: 20 of 25 pages crashed. Home, Neighbours, Ransomware, Capacity showed green zeros with VictoriaMetrics down or empty. Pages could spin forever. | `[]` everywhere, "not readable / not in yet" everywhere, 100 s timeout with Retry, stale notes and Reclaim per site, heatmap "history starts at". |
| Long names | Names left their boxes on Home, VM, arrays, fabrics, zones, Settings (1555 px wide), incidents. | Wrap or ellipsis with tooltip; scanned 45 routes at 1440 and 1180. |
| Why a source fails | Only "failing" in the UI; reason only in the collector log; half-working sources read as failing; paused sources vanished; with VictoriaMetrics down no reason at all. | State (working / half working / late / failing / paused / circuit breaker until HH:MM) with reason and hint; collector fallback when metrics are unreadable; alerts SansetSourcePartial, SansetTwoCollectorLeaders. |
| Logs | Secrets could reach logs; one panic in a source killed every source; 5xx without a log line; repeated lines. | Scrubbing handler, panic recovery everywhere, every 5xx logged, repeat limiter, `SANSET_LOG_FORMAT/LEVEL`. |
| Probe | A dead VictoriaMetrics hung it 5 min; FAILED lines without advice; ignored `tls_server_name`. | Stops in 30 s, "what to do" per failure, same transport as the collector. |
| Failover | One slow etcd write made the leader step down and restart every job; lease errors were silent; failover waited a whole lease; shutdown cut requests. | Renew retries, logged reasons, lease released on shutdown (~0.3 s), graceful shutdown. PDBs no longer block `kubectl drain` at 1 replica. |
| Old gear | TLS 1.0/1.1-only switches could not connect. | Opt-in `sources[].tls_legacy`. |

Needs Gilad:
1. **VictoriaMetrics disk full:** below `minFreeDiskSpace` a VictoriaMetrics goes read-only but stays "healthy", and vmauth keeps reading
   from it, so every page shows stale data while the other replica is current. Pick: alert only, or let vmauth prefer the fresher replica.
2. **External cluster without vmauth** (vminsert and vmselect on different ports) needs a separate `write_url` setting. Add it?
3. **Same NetApp cluster/SVM/volume names at two sites?** If yes, NetApp keys need the datacenter label.
## MDS and UCS Central end-to-end hunt (night of 2026-12-09/10, PRs 258 and this round)

Two rounds, 15 agents, checked against Cisco's own docs, Cisco mdssdk, real 9.4 captures (NetApp Harvest test data)
and ucscsdk. Vendor facts: docs/research/mds-ucs-vendor-facts.md; per-release keys: docs/mds-version-matrix.md.

- A wrong switch password is held 15 min per switch (all switches after 2 refusals): no AD/TACACS lockout.
- NX-API cookie renewed at 7 min (NX-OS ends it at 600 s); chunked reads re-log in on any piece.
- 9.4: optics key `interface_sfp` (no optics from JSON before), temperature thresholds, `tx_b2b_credit_to_zero`.
- Utilisation on the FC data rate (a full 32G port read 80%); same rule on the FI side now.
- Switch health page no longer blank most of every 6 h; switch-local times (creditmon, cores) read in the switch's zone (`show clock`).
- Counters arriving = success; side failures show "partial" with the reason on Sources and Home.
- FLOGI cut short or empty -> text re-read or last good kept; unread switch = "login unknown", not "not logged in".
- IVR zones read; zones in another VSAN no longer count as zoned; FI F-port-channel uplinks matched; port names normalised.
- UCS Central: no leaked sessions on login timeout (32-session cap); HTML 200 = error; lost-visibility domains stale-kept, shown on the FI page.
- SAN Analytics: bounded queries (`limit 20000`, capped answers said), text answers are errors, no-I/O LUNs show "–".
- Same switch configured twice is flagged; slow-switch mode decays after 24 h; chunked answers capped at 64 MB.
- 20+ new sansim fault modes; full-scale estate now scrapes the collector (Sources shows real status); UCS vHBAs log in behind FI uplinks (NPV) in the sim.

Still needs a site capture (`sanset probe -capture`): 9.4 `show zoneset active` keys, `show interface counters detailed`
keys per release, `show clock` JSON key, NX-API 400 body and Set-Cookie on 8.2/9.4, analytics row cap, fc-nvme views, UCS 572 code.

## Only Gilad can answer

1. **Release signing key.** The private key is in `/mnt/project-files/release-key/sanset-release.key`
   (id 1cb2daf7376ce35e). Every future upgrade must be signed with it. Move it to a safe place you control,
   and say where it should live.
2. **UCS Central version.** Cisco's Central 2.0 notes say port statistics were removed. Does your Central answer
   `fcStats`/`fcErrStats` and `dcxVc`? `sanset probe` on site prints both. If it doesn't, FI load and errors
   come from the MDS port each uplink lands on (already built).
3. **Storage group naming pattern** for capacity owners (still open from the Capacity thread).

## On the install day (no answer needed, just do)

- On each RHEL node: SELinux enforcing needs `container-selinux` from the RHEL ISO. Real SELinux and firewalld
  could not run in the test containers, so `docs/offline-install.md` lists the exact commands to check them.
- Run `sanset probe` against every source and record the results in `docs/probe-results.md`.

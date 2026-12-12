# Game days review, 2026-12-11: fix plan

Source: all 35 cases played in Detective mode on the demo (`/tmp/.../gd-results/case-NN.json`, `page-ux.json`). Every issue below was checked against the code or the running demo.

## 1. Summary

- **Solve rate and time.** 33 of 35 cases were played. case-06 (one-leg-short) and case-08 (one-lane-road) have no simulated version, so they cannot be played in practice. Every case that was played was solved. In the 18 scored runs players took 0.3 to 1.7 minutes against a par of 10 to 25 minutes, and scored 136 to 139 of 140. Only two runs lost real points: case-29 scored 82 because the cause counted only as "close", and case-30 scored 105 because the layer was marked wrong. Players who were not scored reported 1 to 3 minutes.
- **Too easy, because Detective mode leaks the answer.**
  - The VM page's "What changed" card names the neighbour VM, the changed setting (DQLEN 64 to 16, QoS policy, host I/O limit) and the CRC port.
  - The switch port panel shows "What it means / How to fix".
  - The array page headline names the cause ("Pool SP_ESX rebuilding").
  - The plan API returns `lab.do`, the vars and a "why" text.
  - The public scenario list shows `lab.wait`.
  - Permanent demo objects are named after their cause (SP_REBUILD, vol_esx_qosmin, app-pf-sds-network).
- **Contradictions, from the simulation.**
  - Each rule overwrites one metric. Parents, siblings, MB/s and totals stay at normal. Examples: a pool at 900k IOPS while its volumes add up to 518k; 420k IOPS at 8 MB/s; a 2000 IOPS limit while the group does 7.5k; headroom 55% while CPU busy is 95%.
  - The story says the whole volume, pool or host slows down, but only the test VM is slow.
  - The worst-20-s value is lower than the 5-minute average.
- **Leaks and false pointers, from engine bugs.**
  - The overlay ignores the `resource` label, so every NetApp delay center shows up as "Waiting in QoS (throttle)".
  - `blinded()` wipes the multipathing values and the port names.
  - The demo topology gives every UCS vHBA its own MDS F-port. With FIs in NPV mode on SAN port-channels that cannot happen, and FC cases contradict the FI step because of it.
- **Specificity.** 17 cases score only cause + layer + fix. A player who names the wrong object (case-24: port 0f instead of 0e) still gets full points. The root answer stops at the LUN or device, while the fix acts on the VM behind it.
- **Runtime.**
  - In the demo everyone is "anonymous": one simulated game at a time, every player's reveals listed in My games, and a silent fallback to normal data when you open a game that belongs to someone else.
  - The memory API returns 503 inside a game.

## 2. Cross-case root causes

| # | Root cause | Code location | Cases |
|---|---|---|---|
| R1 | **The overlay ignores the `resource` label.** `labelsAsked` skips `resource`, so a rule on the Disk, WAFL, Frontend or Network delay center is added to the throttle-only query `resource=~"(?i)throttle"`. | `internal/gameday/overlay.go` `labelsAsked`; read in `internal/api/obj_netapp.go` (volume `throttle` ~312, `naQoSContention` ~1281) | 21, 22, 23, 25 |
| R2 | **A rule sets one metric to an absolute value, and nothing derives the rest.** There is no add-to-base mode, no scale-the-base mode and no per-rule timing, so siblings, parents, MB/s, `_peak_ms`, headroom, DAVG and the FE port or director totals keep their normal values. | `internal/gameday/gameday.go` `Rule`; `overlay.go` `apply`/`active`; `counterScale` (24 h read < 1 h read) | 01, 03, 04, 05, 11, 13, 15, 17, 21-23, 28-35 |
| R3 | **The spread is too narrow.** `spreadGameRules` copies only `sanset_vm_*` rules, and only to VMs on the player's own naa. It covers array layers only. There is no spread to the other LUNs of a volume, the devices of an SG, the volumes of a pool, the VMs on the same host, or the blades on the same FI port-channel. | `internal/api/gameday_routes.go` `spreadGameRules`, `spreadAggrVolRules` | 05, 14, 15-18, 21, 22, 25, 28, 31, 32, 34, 35 |
| R4 | **The overlay covers metrics and ESXi log lines only. Inventory is not overlaid.** Zones, path state, PSP, port-channel member state, LIF state, SDS state and Changes rows all come from the real snapshot. | `overlay.go`; `practiceSet.entry` in `gameday_routes.go`; `topology/changes_read.go` | 03, 06, 07, 08, 14, 24, 33 |
| R5 | **Detective mode leaks.** The blind pass covers only `obj.go` `blindObj`, `diagnose.go` and `contention.go`. Not covered: (a) neighbour, setting and port rows in "What changed"; (b) healthscore deduction titles on the array page; (c) port cause and state, plus `CauseHelp`; (d) `/api/gameday/plan` without `mode=sim` (`lab.do`, vars, `rootWords` in Why); (e) `lab.wait` in `publicScenario`; (f) My games lists every anonymous player's reveals; (g) the LUN page verdict text. | `internal/api/vmrises.go` `loadVMRises`; `healthscore.go`, `arrayview.go`, `web/src/pages/ArrayPage.tsx`; `internal/api/fabric.go` `fabricPortState`/`classifyPort`, `web/src/components/PortLoad.tsx`; `gameday_routes.go` `gamedayPlan`, `gamedayHome`; `internal/api/gameday.go` `publicScenario`, `buildPlan`; `web/src/pages/LunPage.tsx` `why()` | 01, 09-11, 13-16, 19, 20, 35 |
| R6 | **`blinded()` blanks `Check.Note` everywhere.** For `Unit:"text"` checks the Note *is* the value (PSP, path count, SATP, queue depth). It also carries the port name ("port 0e: …"). | `gameday_routes.go` `blinded`; `diagnose_mp.go` `mpItem`; `diagnose_platforms.go` ~729; `diagnose_ontap_deep.go` ~309 | 03, 05, 07, 09, 12, 15, 17, 20, 24, 27 |
| R7 | **Demo objects are named after causes, and permanent demo faults sit on case paths.** Examples: `vol_esx_<code>`, `SP_<code>`, `app-<code>`; a slow vmhba3 on the first host with `i%97==5`; mds-b-02 fc4/38 at 70%; BE director DN-1C at 88%. The plan accepts a VM even when its path already has a finding. | `internal/demo/cases.go` (~317, `pfCase`), `internal/demo/esxhosts.go`; `internal/api/gameday.go` `buildPlan` | 03, 04, 13, 14, 21, 25, 28, 31-34 |
| R8 | **UCS/NPV realism.** `estate.go` calls `login(sw, wwpn, …)` once per vHBA, which gives each vHBA a private 32G F-port. `fi.go` `fiFabric` then builds a separate port-channel10x that no host uses. Fabric games target `{{port}}` (the private port), so the FI step (`pcMemberCheck`) never sees the fault. Fixes say "replace the HBA SFP" on blades with a VIC. `internal/sim/servers.go` already does this correctly (FDISC on the FI uplink). | `internal/demo/estate.go`, `internal/demo/fi.go`; `catalogue.go`/`catalogue_fabric_host.go` fabric Sims; `internal/api/diagnose_hostfab.go` | 05, 06, 11, 16, 18, 19 |
| R9 | **The scoring rule is inconsistent.** pm-greedy-device counts the mechanism as the cause. pm-loud-front counts the mechanism only as near and wants the load. `fixOptions` gives the most weight to decoys whose cause is accepted as near, so they are near-synonyms of the right fix. Where is "backend" in pm-cold-reads although nothing shows in the back end. There is no IP/SDS network layer. | `internal/api/gameday.go` `scoreAnswer`, `fixOptions`; `internal/gameday/catalogue_pmax_pflex.go`; `internal/gameday/gameday.go` `Layers` | 16, 28, 29, 30, 34 |
| R10 | **Root missing or too coarse.** 17 scenarios have `Root == nil`. waiting-room and static-on-the-line hardcode `0e` in Explain, Fix and Sim. `volume-lun`, `sg-device` and `pool-volume` stop at the LUN, device or volume. `rootVMIOPS` exists but no scenario uses it, and it uses Query-only rules that do not apply to `vm=~"a\|b"` list queries. GameShares labels a share with one VM (LIMIT 1). | `internal/gameday/catalogue*.go`, `catalogue_root.go`; `internal/api/gameday.go` `pickRoot`, `ownShare`, `gameVars` (other_port = the VM's own fabric-B path); `internal/topology/gameday.go` `GameShares`; `overlay.go` `ruleHits` | 01-03, 05-14, 18-20, 21-35 |
| R11 | **One game per player, and a silent practice fallback.** `gamedayStart` allows one sim per Player ("anonymous" in the demo) and returns a 409 without a run id. `practiceView` requires `Player == requestUser` and otherwise falls back silently to normal data. `ps.Memory = nil` makes the memory API return 503. | `gameday_routes.go` `gamedayStart`, `gamedayHome`, `practiceView`, `practiceSet.entry`; `internal/api/memory.go` | 12, 14, 19, page-ux |

## 3. Per case

"Data on pages" says whether the answer to the proposed root question is already visible.

| Case | Scenario | Verdict | Proposed root question | Data on pages | What to add |
|---|---|---|---|---|---|
| 01 | quiet-throttle | too easy (What changed names the policy) | Which LUN got which QoS policy, and when? → ds_na_01 / pg_sql_std, max 300 IOPS, 20:20. Stretch: which VMs lose the most I/O. | yes | QoS card on the LUN page; VM IOPS capped by the policy and spread to every VM on the device; LUN read + write = total |
| 02 | crooked-writes | fair, slightly easy | Which VM on DS_NA_02 sends the misaligned writes? → na-sql-02 (of 9) | partly | Per-VM write I/O size; "Misaligned writes %" on the LUN page; LUN verdict text; vmSlow(11, 1.3); herring starts at a different time |
| 03 | wrong-side | unfair (LIFs shown up and busy) | Which LIFs are down, on which node? → lif_fc_a2/lif_fc_b2 (ntap-01-02 0e/0f) | no | LIF oper state from Harvest, overlaid down; owner ports at 0 util; `Rule.Factor` for remote/total; ESXi ALUA path state; multipathing cells kept in blind mode |
| 04 | busy-neighbour | fair | Which volume and which VM(s) on aggr1_02 make the load? → vol_na-sql-142_rdm, na-sql-142 (RDM shared with -143) | partly | Root volume's LUN ops and MB/s raised; noisy-neighbours page sees them; root labels list all VMs; member charts ranked by Now; herring text |
| 05 | narrow-pipe | too easy, NPV-unrealistic | Which link is full and who fills it? → the FI-A port-channel member / FI uplink, filled by app-1373's backup; split over vmhba2 and vmhba3 | partly | NPV topology; spread to the other VMs on the host and FI; backup MB/s reaches FE ports and SG; DAVG; per-HBA MB/s; MB/s thousands separator |
| 06 | one-leg-short | not playable (no sim) | Which port-channel member is down, and since when? → FI-A uplink 1/28 = mds-a-02 member of port-channel105; busiest blades on the other 7 members | partly | Inventory overlay (member down); "since" taken from MDS port state; busiest hosts/VMs per port-channel |
| 07 | ghost-path | unfair (zone intact, flapping log) | What removed the paths? → zone z_esx-r52-02_hba0_0745 lost the vmhba2 WWPN at HH:MM; no fabric-A redundancy left | no | Inventory overlay: zone member removed, 2 of 4 paths dead, LUN routes 62/64, a config change row; one log burst for T0 and T1; C:T:L mapped to target, array port and zone; History "from" fix |
| 08 | one-lane-road | not playable (no sim) | Which device on which host runs MRU, and which single path carries all I/O? Scope: one device, the SATP default, or the whole cluster | partly | Inventory overlay (PSP=MRU); per-HBA MB/s; count of non-RR devices per host and cluster; multipathing cells kept in blind mode |
| 09 | queue-jam | unfair (Little's law breaks; cause label) | Which virtual disk of app-2272 has which IOPS limit, set when and by whom? → Hard disk 2, 150 IOPS, Reconfigure VM 21:00 | no | Collect per-VMDK limits; VmReconfiguredEvent as a Changes row; OIO about 2-4; new cause `vm-iops-limit`; detector for metrics that fell |
| 10 | starved-cpu | too easy, unrealistic | Which setting starves the VM? → app-2273 CPU limit = N MHz (not host overcommit, not too many vCPUs) | no | VM CPU limit, reservation and vCPU count; host CPU usage % (already collected, not shown); CPU ready of the other VMs; VM vSCSI latency about 1.2x, guest-seen latency as the symptom |
| 11 | dirty-fibre | too easy; CRC numbers disagree | Which link and which part (MDS SFP, FI SFP or cable)? Which VMs ride that member? | partly | `counterScale` fix; Rx dBm drop; FI-side optics and errors; NPV member; DAVG; abort log lines; blind port panel |
| 12 | queue-full | unfair (no flooder, flat 13 ms) | Which array port runs out of slots, and which host(s)/VM(s) flood it? → FA-1D:4 via vmhba2:C0:T1, app-NNNN bursts of 128 OIO | no | QUEUE FULL logs from several hosts; director queue utilisation at 100% at peak; spiky `_peak`; `arrayport-vm` root; C:T:L mapping; fixed Explain |
| 13 | the-ceiling | unfair (limit does not cap) | Which setting caps SG_GEN_07, and to what value must it go? → host I/O limit 2000 at 20:20, usual load ~8.7k, so ≥10k or remove | yes | SG host_ios/reads/writes flat at the limit; VM IOPS flat at its share; clue text "no TxWait"; refuse VMs with an existing finding on their path |
| 14 | rebuild | too easy (array verdict, demo names); root unfindable | Which SDS/disk failed in SP_ESX, and which other volumes slow down? | no | Array health text hidden in blind mode; neutral demo names; SDS down via inventory overlay; degraded bytes shrinking; all pool volumes slower |
| 15 | crowded-house | too easy (neighbour named) | Keep: which VM on esx-r35-12 fills the HBA queues? → e.g. app-1485 | yes | Neighbour row hidden in blind mode; 35k IOPS at 8 KB reaches HBA and datastore; other VMs on the host slowed; HBA queue latency limits |
| 16 | midnight-copy | too easy (neighbour named) | Which VM reads at full speed, through which HBA/fabric/link, and why only fabric A? → app-1582, vmhba2, FI-A member | yes | Neighbour row hidden; per-HBA MB/s; NPV port; host spread; DAVG; drop near-synonym fix decoys |
| 17 | burst-at-the-door | fair, root too narrow | Which VM, on *any* host zoned to FA-2D:4, sends the bursts, and when? | partly | `arrayport-vm` root; IOPS-max column on the host page; top talkers on the array port; director queue raised; MB/s consistent; log per device |
| 18 | one-eye-shut | fair, UCS-unrealistic fix | Which vHBA and which segment: VIC, IOM-to-FI server port, FI uplink member, or MDS optic? → vmhba2 fabric A on esx-r35-15 | partly | UCS fix and Explain variant; UCS server-port/IOM counters; host health flags an HBA imbalance; host spread; DAVG |
| 19 | lost-credits | too easy (port panel) | Which link and which end's SFP? → mds-a-02 fc4/41 (NPV: FI-A member), MDS end or FI end | partly | Blind port panel; "credit loss" state before "slow drain"; credit-loss series and a What changed row; far-end optics |
| 20 | narrow-door | too easy for medium | Which host, which LUN, which setting and its source? → esx-r35-16, naa…346, DQLEN 16 vs cluster 64, driver parameter or host-profile drift | yes | Cluster peer value on the DQLEN check; outlier finding; vMotion rows; re-level to easy or require the source |
| 21 | dinner-rush | fair after fixes; numbers inconsistent | Which LUN and which VM run the read storm? → e.g. ds_na_15 / na-sql-141 | yes | Volume and aggregate siblings slowed; read MB/s consistent; totals add up; aggregate headroom; "Rose at" on the LUN table; R1 fix |
| 22 | flush-hour | fair; same layout as 21 | Which VM streams the large writes? → na-sql-101 on ds_na_17 (~650 MB/s) | partly | Per-VM MB/s with "vs normal" on the LUN page; VM write IOPS consistent with MB/s; node write latency; peak in seconds; siblings |
| 23 | chatterbox | fair | Which VM floods ntap-01-01 with tiny commands? → na-sql-10 (41k IOPS, 0.4 KB) | yes | Node CPU headroom raised; I/O size (KB) column per VM; R1 fix |
| 24 | waiting-room | unfair (solved while naming the herring) | Which target port refuses commands, and which hosts crowd it? → ntap-01-02 0e (queue full 38/s; 0f is only busy) | partly | Port name kept in blind mode; per-port items; `lun_queue_full`; new-initiator and zone Changes rows; root over the node ports (`root_port` var); fix `/targets` link |
| 25 | weak-link | fair-ish; root unfindable | Which disk in aggr1_01 is slow? → shelf.bay, ~93% busy vs ~30%, RAID group | no | Per-disk table (`disk_busy`, latency, RG) on the aggregate page; volumes on the aggregate slowed; R1 fix |
| 26 | night-shift-overtime | fair; headroom contradicts | Which volumes' efficiency jobs run on ntap-01-01 in business hours? → volumes X/Y, dedupe from ~20:20 | no | Volume efficiency state, schedule and last-op table on the node page; headroom raised; kahuna at 42-45 |
| 27 | static-on-the-line | fair-ish; port unnamed | Which array FC port has the bad optic, and which MDS port is at the other end? → ntap-01-02 0e ↔ its mds-a-02 port | partly | Link errors column in the target-port step; port name kept; MDS peer port and Rx power; second-long peak and abort logs; herring text |
| 28 | pm-greedy-device | fair, numbers break | Which VM on DS_GEN_13_08 (04E53) uses up SG_GEN_13's host I/O limit, and what is the limit value? | partly | Limit value; group IOPS at the limit; device total ≤ group; root VM IOPS lift; second root step for the VM; scoring rule; "Busiest device" check |
| 29 | pm-loud-front | unfair scoring vs 28 | Which VM on DS_GEN_11_08 (03E50) sends ~60k 3 KB I/Os into FA-1D/FA-4D? | partly | Busy rule on path directors only, with their IOPS/MB/s; group reads+writes = total; device RT; root VM; `AcceptFull` |
| 30 | pm-cold-reads | unfair layer | Which VM on DS_GEN_7_19 (036DD) runs the big cold read, since when? | partly | IOPS consistent with MB/s; group MB/s includes the device; back end visibly loaded (or `AcceptWhere array`); root VM read MB/s; device table sorted by change |
| 31 | pm-full-cache | unfair (no writer anywhere) | Which SG (and device/VM) floods the cache with writes since 20:30? | no | Writer-SG root and Sim; WP events; write IOPS/MB/s columns with "vs normal" on the SG table; `_peak_ms`; other SGs slowed a little |
| 32 | pf-one-loud-volume | unfair (absurd numbers) | Which VM on vol_ds_pf_01 runs the heavy write job? | partly | Volume ~30k IOPS at 16 KB; pool = baseline + delta; Explain "about three times"; root VM; pool spread; neutral demo names |
| 33 | pf-moving-day | unfair (herring = case-32's cause) | Which SDS was added to the protection domain, and when did the rebalance start? | no | Drop or shrink the 900k herring; "SDS added" Changes row; rebalance shown as its own row; per-SDS rebalance MB/s |
| 34 | pf-mirror | fair by elimination; fix text gives it away | Which SDS data-network link is slow or mis-set (NIC speed, MTU, drops)? | no | IP-network layer; neutral fix text; DAVG; `_peak_ms`; pool spread; per-SDS network data if the gateway has it, otherwise say elimination-only in NotCollected |
| 35 | shared-limit | fair after fixes; policy invisible | Which LUN and VM eat the volume's shared QoS limit, and which policy is it? → ds_na_08 / na-sql-08 under pg_vol_shared | partly | QoS workload and policy labels on the volume; use vs limit on the page; volume totals include the culprit; siblings slowed; neutral plan Why; LUN + VM root |

## 4. Work packages

Six packages with disjoint file sets. A must merge first; C and part of D depend on its schema. B, E and F can start at once.

### A. Overlay engine and game runtime (highest value; unblocks C and D)

**Goal.** Rules that keep numbers consistent across levels; label matching that is correct; spreads to everything that shares the resource; an inventory overlay; a correct blind pass; several players at once; no silent fallback.

**Files.**
- `internal/gameday/overlay.go`, `overlay_list_test.go`, `counterscale_test.go`
- `internal/gameday/gameday.go` (types, `Layers`, `Causes`)
- `internal/api/gameday_routes.go`, `internal/api/memory.go`
- `internal/api/gameday_test.go`
- new `internal/api/gameday_inv.go` (inventory overlay wrapper)

**Changes.**
1. **`labelsAsked`:** honour `resource="x"` and `resource=~"re"`, keeping `(?i)`. Skip the check only when the query has no resource matcher.
2. **New `Rule` fields:**
   - `Plus`: add to the base value.
   - `Factor`: multiply the base value.
   - `From` / `Until`: offsets so herrings start at a different time.
   - `Drop`: remove a series, e.g. an SDS going down.
3. **New `Scenario` fields:**
   - `Spread`: `device|lun-siblings|volume|aggr|sg|pool|array|host|fi-pc`, with a sibling factor.
   - `AcceptFull []string`.
   - `Inv []InvRule`: zone member removed, path dead, PSP, pc member down, LIF down, SDS down/added, DQLEN.
   - `Changes []ChangeRow`.
   - `Events.Hosts`: log lines from several hosts.
4. **`Layers` and `Causes`:** add the `ipnet` layer and the `vm-iops-limit` cause.
5. **`counterScale`:** for windows over 15 minutes, scale by `min(d, time since Start+SimLead)/900`.
6. **`spreadGameRules`:** implement each `Spread` scope from topology:
   - LUNs of the volume from `ontap_luns`
   - devices of the SG
   - volumes of the pool
   - VMs on the host
   - hosts pinned to the same FI port-channel member

   Copy VM latency and `esx_lun_device_latency_ms` rules at `Value × factor` to the VMs on those objects.
7. **Inventory overlay:** wrap the snapshot reads in `practiceSet.entry`: HostPaths, Zones, LUN routes, FI uplinks, LIF state, SDS state, Changes, and multipath PSP/DQLEN.
8. **`blinded()`:**
   - keep Note when `Unit=="text"`;
   - keep the identity part before `:` ("port 0e");
   - clear only the explanation.
9. **`gamedayPlan`:**
   - strip `Lab.Do/Before/Undo` and Vars unless the caller asked for a lab plan explicitly (`master=1`);
   - never return them while the caller has a running sim of that scenario.
10. **Players:**
    - when sign-in is off, key the player by a per-tab client id (header `X-Sanset-Client`);
    - return the blocking run's id and start time in the 409;
    - `gamedayHome` lists only the client's own runs;
    - `practiceView` returns 403 "this game belongs to X" instead of falling back to normal data;
    - keep Memory read-only in the practice server, so it no longer answers 503.

**Tests.**
1. Overlay unit tests:
   - a Disk rule does not add a series to a throttle query;
   - `Plus`, `Factor` and `From` work;
   - a 24 h counter read ≥ a 1 h counter read.
2. **TestGameDaySimulated** walks every scenario and every clue in the practice view and asserts:
   - a parent total ≥ the sum of its members (LUN→volume→aggregate→node, device→SG→array, volume→pool, VM→HBA→host);
   - MB/s ≈ IOPS × I/O size, with size between 0.5 KB and 1 MB;
   - read + write = total;
   - `_peak_ms` ≥ the average;
   - when `Spread` names a shared saturated resource, at least 50% of its siblings are above 1.5× normal;
   - DAVG ≥ VM latency − (VM minus array) − 1 ms;
   - headroom ≥ 90 when busy ≥ 90;
   - a host I/O limit rule means group IOPS ≤ the limit.

   Scenarios that do not pass yet go on an explicit `knownBad` list. C empties it.
3. Blind test:
   - multipathing cells are not empty;
   - port names are kept;
   - the plan without `master` has no vars.
4. Two client ids can run two sims at once.

**How to check.** `go test ./internal/gameday/ ./internal/api/ -run 'GameDay|Overlay'`. In the demo:
- case-21 practice view, volume page: throttle shows 0;
- crowded-house: the other VMs on the host are slowed;
- two browser tabs: two games.

### B. Detective-mode leaks outside the game files

**Goal.** A blind game shows numbers, not conclusions.

**Files.**
- `internal/api/vmrises.go`, `healthscore.go`, `arrayview.go`, `fabric.go`, `obj.go`
- `web/src/components/PortLoad.tsx`, `web/src/pages/ArrayPage.tsx`, `web/src/pages/LunPage.tsx`

**Changes.**
1. `loadVMRises` with `s.gameBlind`: collapse neighbour rows to "a VM on the same host: IOPS 140×", with an empty VM and no LoadName. Do not mark herrings "usual at this hour". Setting-change rows say "a setting on its path changed at 20:25", without the values.
2. Add the `port-creditloss` row (`increase(sanset_mds_port_credit_loss_total[5m])`).
3. Add a detector for metrics that fell (IOPS 500 → 150).
4. Count log lines per device: match the naa.
5. Clip the sample around `Failed:` so `D:0x28` stays visible.
6. healthscore and arrayview in blind mode: neutral deduction titles ("Pool SP_ESX: see numbers").
7. `fabricPortState`: check credit loss before TxWait (state "Credit loss"). In blind mode, drop Cause and the state words.
8. `PortLoad.tsx`: skip `CauseHelp` in a blind practice game.
9. `LunPage.tsx` `why()`: name the dominant delay center or the misaligned % (not blind), and give a neutral text in blind mode.

**Tests.**
- A table test per handler with `gameBlind` set: the JSON contains no cause code or cause words, and no neighbour VM name.
- `fabricPortState` with credit loss > 0 returns credit loss.

**How to check.** Replay cases 14, 15, 16, 19 and 20 blind: the first screen names nothing.

### C. Catalogue: roots, consistent Sims, texts, scoring

Needs A's schema.

**Goal.** Every case asks the specific root question from section 3. Every Sim is a consistent set of numbers. One scoring rule everywhere.

**Files.**
- `internal/gameday/catalogue.go`, `catalogue_fabric_host.go`, `catalogue_netapp_vast.go`, `catalogue_pmax_pflex.go`, `catalogue_root.go`, `clues.go`, `internal/gameday/gameday_test.go`
- `internal/api/gameday.go` (`scoreAnswer`, `fixOptions`, `pickRoot`, `ownShare`, `gameVars`, `publicScenario`, `buildPlan`)
- `internal/topology/gameday.go` (`GameShares`)
- `docs/gamedays.md`

**Changes.**
1. **Helpers:**
   - `rootLoad(rIOPS, wIOPS, kb)`: LUN/device/volume ops and data at every level with `Plus`, plus the VM IOPS/kbps with Labels;
   - `vmSlowW` / `vmSlowR`: also set `_peak_ms`;
   - `davg()`: sets `esx_lun_device_latency_ms`;
   - fix `rootVMIOPS` to use Labels.
2. **NetApp Sims:**
   - Spread for dinner-rush, flush-hour, weak-link and shared-limit;
   - headroom for chatterbox, night-shift-overtime and dinner-rush;
   - kahuna at 42-45 in night-shift-overtime;
   - quiet-throttle caps every VM on the device;
   - busy-neighbour gets a `root_lun`;
   - wrong-side: `Factor` on remote ops, owner LIFs down, ALUA state;
   - waiting-room: `lun_queue_full`, Changes rows, `root_port` var;
   - static-on-the-line: second-long peak and aborts;
   - shared-limit: QoS workload and policy labels and the max.
3. **PowerMax and PowerFlex Sims:**
   - the-ceiling and greedy-device: SG flat at the limit;
   - loud-front: path directors only, with their IOPS;
   - cold-reads: consistent IOPS and MB/s, back-end rules or `AcceptWhere array`;
   - full-cache: writer SG and WP events;
   - pf-one-loud-volume: ~30k IOPS at 16 KB; Explain "about three times";
   - pf-moving-day: herring removed, "SDS added" row;
   - rebuild: degraded bytes, SDS down.
4. **Host and fabric Sims:**
   - Spread host / fi-pc for crowded-house, midnight-copy, one-eye-shut, narrow-pipe;
   - `rootLoad` for crowded-house and burst-at-the-door;
   - DAVG on every fabric Sim;
   - ghost-path: one burst for T0 and T1, plus Inv;
   - queue-jam: OIO about 3, cause `vm-iops-limit`;
   - starved-cpu: vSCSI latency ~1.2×;
   - dirty-fibre: Rx power;
   - queue-full: several hosts, director queue at 100%, flooder var;
   - Sims for one-leg-short and one-lane-road through Inv;
   - fabric games target `{{pc_switch}}` `{{pc_member}}`;
   - UCS variant of one-eye-shut's Fix and Explain.
5. **Roots:** kinds `node-port`, `path-lif`, `aggr-disk`, `node-volume-efficiency`, `device-vm`, `arrayport-vm`, `array-sg`, `pc-member`, `zone-member`, `vmdk-limit`, `sds`. Add a VM second step for `volume-lun`, `sg-device` and `pool-volume` (the object alone earns partial credit). Remove `0e` from all texts.
6. **Scoring:** the rule is "cause = mechanism, root = who" (written down in `docs/gamedays.md`).
   - `AcceptFull` gives full cause credit when the root is right.
   - `fixOptions` excludes decoys whose cause is accepted as near, or gives them FixNear.
   - Fix options are filtered to the case's platform plus 2 from other platforms.
   - Ticket words are removed from fix texts (pf-mirror).
7. **Texts:**
   - herring CRC and flap texts say "this VM's fabric-B path", or `other_port` is picked from another host;
   - the-ceiling clue says "no TxWait";
   - queue-full Explain mentions adaptive queue depth.
8. **Plan:**
   - neutral Why;
   - `publicScenario` returns `Lab` without `Wait`;
   - refuse or warn when the candidate VM's (unblinded) diagnosis has a warn or bad finding.
9. **GameShares:** VM count plus the first 2-3 names (`group_concat`).
10. **Levels:** re-level the cases section 3 marks too easy, including dirty-fibre and narrow-door.

**Tests.**
- Catalogue tests:
  - every `sanset_vm_*_latency_ms` rule has a `_peak_ms` rule;
  - every game with `node_cpu_busy` > 90 has headroom;
  - every sg-device or pool-volume game has the sum of device rules ≤ the group rule;
  - no Fix or Explain text contains a literal object id;
  - every scenario has a Root, or an explicit `NoRoot` reason.
- Empty A's `knownBad` list, so TestGameDaySimulated passes for all 35.

**How to check.** Play 03, 13, 24, 28, 32 in the demo: the numbers agree and the root choices name the object.

### D. Data the roots need, on the pages

Uses A's Inv/Changes for the simulated values; the page work can start at once.

**Files.**
- `internal/api/obj_netapp.go`, `obj_netapp_lif.go`, `obj_powermax.go`, `obj_members.go`, `neighbours_more.go`
- `internal/api/diagnose_platforms.go`, `diagnose_ontap_deep.go`, `diagnose_pmax_deep.go`, `diagnose_hostfab.go`, `diagnose_mp.go`, `fi.go`, `events.go`, `diagnose_events.go`, `esxpaths.go`, `flows.go`
- `internal/topology/changes_read.go`
- `internal/sources/vcenter/`, `internal/sources/ucs/`, `internal/sources/powerflex/` collectors
- `web/src/pages/HostVMs.tsx`, `HostPage.tsx`, `VmAnswer.tsx`, `HistoryPage.tsx`

**Changes.**
1. **NetApp:**
   - one item per FC target port, with Link errors (1 h) and Queue full;
   - LIF oper state from Harvest `lif_labels{status}`;
   - per-disk table on the aggregate page (series: chart `sanset_disk.yaml`, 2026-12-12, docs/vendor/harvest.md);
   - volume efficiency / background-work table on the node page;
   - QoS policy use vs limit on the volume page, and a QoS card plus misaligned % on the LUN page;
   - "Rose at" and "vs normal" on the volume's LUN table;
   - per-VM MB/s chart on the LUN page;
   - LIF link points to `/array-ports`;
   - `neighbours_more` falls back to `volume_total_ops`;
   - `memberSet` sorts by max(Now, Avg).
2. **PowerMax:**
   - SG checks "IOPS vs host I/O limit" and "Busiest device";
   - device table with "vs normal", sorted by change;
   - array SG table with write IOPS and write MB/s "vs normal";
   - "who fills this director" (IOPS by SG).
3. **PowerFlex:**
   - SDS state and a join-time column;
   - per-SDS rebalance rows;
   - NotCollected mentions SDS-to-SDS traffic.
4. **Host and fabric:**
   - collect per-VMDK limits, VM CPU limit and reservation, and VmReconfigured events;
   - host CPU usage on HostPage;
   - CPU ready and IOPS max columns in HostVMs, with a thousands separator for MB/s;
   - DQLEN cluster peer value and an outlier finding;
   - HBA queue latency warn 1 / bad 2 ms;
   - HBA imbalance > 3× in host health;
   - per-HBA MB/s in the multipathing step;
   - C:T:L → target WWPN → array port / zone, and decoded H:/D: status;
   - FI port-channel member down from MDS `port_up` every 5 minutes, with "since";
   - UCS server-port and IOM counters (done 2026-12-12: docs/ucs.md "Server ports, IOMs and VIC", cause `fi-server-link`);
   - top talkers on the array port by peak.
5. **VmAnswer:** "1 of its 29 devices".
6. **History:** `Changes.From = min(changes_from, MIN(At))`, and the UI says "history starts then" only when that is true.

**Tests.**
- Parser tests on fixtures for the new collector fields.
- Handler tests for each new column and check (per-port items, LIF state, `From`).

**How to check.** The root question of each case in section 3 can be answered from a page in the practice view.

### E. Demo estate realism

**Files.** `internal/demo/estate.go`, `fi.go`, `cases.go`, `esxhosts.go`, `metrics.go`, the demo flow generator, and their tests.

**Changes.**
1. UCS vHBAs log in by FDISC on the FI's MDS port-channel10x (as `internal/sim/servers.go` does). Run `fiFabric` before the host logins.
2. Rename the cause-named objects (`vol_esx_<code>`, `SP_<code>`, `vol_app-pf-*`, `app-<code>`, `app-na-*`) to neutral names, with a private mapping table.
3. Keep permanent faults (slow vmhba3, fc4/38 at 70%, DN-1C at 88%, SP_REBUILD) off the hosts, arrays, pools and aggregates that case VMs use.
4. Device `io_rate` ≥ the sum of its VMs' IOPS.
5. Flow IOPS scaled to the HBA's Aria IOPS.

**Tests.**
- `nisl_test`/`fi_test`: no UCS WWPN on a non-port-channel F-port.
- A test that no demo object name contains a cause code.
- Device IOPS ≥ the sum of its VMs.

**How to check.** VM path card shows port-channel10x and its members. The FI step and the port page agree on CRC and load.

### F. Game days page UX

**Files.** `web/src/pages/GamedayPage.tsx`, `web/src/pages/GamedayLab.tsx`.

**Changes.**
1. Send the per-tab client id header, and show "X's game started 21:25" from the 409.
2. My games shows only own runs.
3. Show the 403 "belongs to X" message in the banner.
4. Placeholders: `{{host}}` → "its host", `{{vm}}` → "the VM", other vars → neutral words.
5. Cause dropdown grouped by layer, with type-to-filter.
6. Timer label "elapsed m:ss".
7. Banner shows the case number.
8. Reveal "Open it" links get the note "restart the case to see these numbers".
9. Lab page: "start the clock after the next inventory sync" for inventory cases.
10. Render the second root step (VM) once C ships it.

**Tests.** Vitest for the placeholder fill and the cause grouping.

**How to check.** Two tabs play two cases at once, and neither tab shows the other's reveal.

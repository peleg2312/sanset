# Game days

Practise storage problems in SANset (page **Game days**, `/gameday`). Idea 13 of
docs/research/2026-12-10-ideas.md. SANset never runs a command on any source: it
shows commands, marks time windows and reads its own data. The one exception is
**lab mode** (below): off by default, lab systems only, lab-only accounts, every change
confirmed by a person and undone by SANset.

## Two modes

- **Simulated.** SANset lays a made-up problem over its real numbers for one VM's
  path (VM latency, LUN, delay centers, switch port counters, ESXi log lines). Only the
  player's browser tab sees it: the tab sends `X-SANset-Practice: <game id>` with every
  API read (`web/src/practice.ts`, sessionStorage), and the API answers those reads from a
  separate practice view of the server (its own caches, `gameday_routes.go` practiceSet).
  Every other request, user, page, alert, incident, report, export and MCP call gets the
  normal SANset. Nothing is written to VictoriaMetrics. Changes (POST, PUT, DELETE) are
  refused in the practice view. A dark bar (orange edge) says the tab is in the practice view. Stop,
  answer or give up ends it at once; a game left running ends after 4 hours.
  **Detective** option: the VM's diagnosis hides its verdict, the steps and numbers stay
  (+20 points).
- **Real lab.** A person (the player alone, or a colleague as game master) makes the
  problem on test gear with the commands the page fills in from what SANset already
  reads: NetApp cluster, SVM, volume, LUN path, owning node, LIFs on the owning node,
  MDS switch, port, VSAN, zone, active zoneset, HBA and array WWPNs, FI port-channel
  member, ESXi host, device NAA, vCenter. Values only the gear knows (the QoS policy now,
  the port speed setting, the path policy, the disk IOPS limit) are read in the Before
  steps and typed in; Undo puts exactly those back. Each command has a Copy button.
  While a lab game runs, every user sees a short "practice in progress on <objects>" line,
  and incidents on those objects during the game are tagged **practice** on the
  Incidents page. Stop shows the undo steps first; afterwards "Check again" says whether
  SANset's reads are back to normal.

Both modes: the complaint as a user would say it, a par time, 3 hints (10 points each),
an answer (cause from a list, where, fix from 6) scored out of 120 (cause 50, where 25,
fix 25, up to 20 for time; a case with a root: cause 35, where 15, root 35, fix 15; see "Scoring"), the reveal with the red herrings, and **SANset's own
scorecard**: the VM's diagnosis rerun at up to 8 times across the game window
(`evalAt`: every diagnosis query evaluated at that time), whether and when it named the
cause, and the pages that showed it.

The player is always the signed-in user who starts the game. Ticking "Game master" lets you set it up for a colleague instead: the master sees the commands and the answer, the
player sees only the complaint under My games.

## The page (web/src/pages/GamedayPage.tsx, web/src/gdtext.ts)

- **One tab, one player.** Every API call carries `X-Sanset-Client: <id>`, made once per browser tab
  (`web/src/practice.ts`, sessionStorage). With sign-in off the API keys games by it, so two tabs (or two people) can
  play at once and My games lists only the tab's own runs (the page also drops a run that names another client).
- **Busy.** When a start answers 409, the page says whose game is in the way and since when (the 409 may carry `run`,
  `start`, `player`, flat or under `blocking`; without them the API's own words), links to that game, and can
  "Start mine when it ends" (tries again every 20 s while the page is open).
- **Belongs to someone else.** When a practice-view read answers 403 "this game belongs to X", the practice bar says so and
  the tab stops sending the practice id: it shows the normal SANset, and says it does.
- **Red bar:** the case number, the clock (m:ss elapsed) and the time against par.
- **Case cards** fill `{{vars}}` with neutral words ("the VM", "its host"), never "…".
- **Answer form:** numbered questions. Causes grouped by layer and platform (VM and ESXi host, UCS FI, SAN fabric,
  IP network, NetApp, PowerMax, PowerFlex) with a filter box; the server's `group` or `layer` on a cause wins over the
  code prefix. The root question stands out with its choices listed (filter past 8); a root kind with a VM step
  (`run.root_vms`) asks "And the VM behind it?" under it and sends `root_vm`. Fix choices grouped by where the
  fix is done (the server's `group`/`platform` wins over the words). The clock says "elapsed (m:ss)" and minutes left.
- **Detective, explained:** "What Detective mode hides, and what is real" under the switch and on the ticket: SANset's
  verdict, suspect step, candidates and explaining notes are hidden; every number, chart, path, log and setting stays;
  in a simulated game the problem's numbers on the test objects (and what shares them) are made up, the rest is real.
- **Reveal:** a simulated game's walkthrough says its numbers were simulated and the "Open it" links now show real
  numbers; "Play this case again" restarts it on the same VM to follow the steps with the problem on the pages.
- **Lab:** a case whose wait text names an inventory read (zoning, path policy, UCS, topology build) tells the master
  to start the clock after the next inventory sync.

## Rules for the commands

- ONTAP: admin privilege only, same syntax on ONTAP 9.8 to 9.16 (`qos policy-group create
  -max-throughput Niops`, `lun modify -qos-policy-group`, `network interface modify
  -status-admin`, `lun mapping show -fields reporting-nodes`).
- MDS: same on NX-OS 8.2 to 9.4. `zone commit vsan` only with enhanced zoning (Before shows
  `show zone status`). `switchport speed` takes only speeds the module supports.
- ESXi: **never on the host's shell.** Everything goes through vCenter: PowerCLI
  connected to vCenter (`Get-ScsiLun | Set-ScsiLun -MultipathPolicy`, `Get-ScsiLunPath`,
  `Get-VMHostStorage -RescanAllHba`, `Set-VMResourceConfiguration -DiskLimitIOPerSecond /
  -CpuLimitMhz`) with the vSphere Client path named in each step. Load comes from fio or
  diskspd inside a test VM, on a test folder, never a raw device.
- The page warns when the names do not look like test gear (test, tst, lab, dev, poc,
  sandbox), when other VMs share the LUN, and when the switch port carries other VMs
  (Maintenance impact).

## Lab mode (SANset makes the change on a lab system)

Approved by Gilad on 2026-12-11 as the only exception to "SANset never writes". In a
real-lab game, the steps that change one setting can be applied by SANset itself instead of
being typed by hand. The collectors stay read-only and never link the code that changes
systems (`internal/gamelab`, guarded by `TestGamelabImportGuard`; the api gets it only through
`api.NewLabExecutor`, set in `cmd/sanset`).

- **Off by default.** `game_lab.enabled` in config.yaml, or Settings > Game lab.
- **Lab systems only**, listed in config.yaml `game_lab.systems` (docs/config.md) or added, edited and
  removed on Settings > Game lab (admins; once saved there, the screen's list replaces config.yaml's).
  The password is a key of the credentials Secret (a file under `api.settings.secrets_dir`), as for
  sources; a password typed for **Test connection** (read only: signs in, reads name and version) is
  never stored. Fields: name (the ONTAP
  cluster, MDS switch or vCenter as SANset names it), type, https URL, a **lab-only account**.
  Config validation refuses a lab system that uses a source's password file or variable, or
  the same user name on the same host as a source.
- **Allow-list** (`internal/gamelab/spec`): a QoS limit on one LUN, one FC LIF down (ONTAP REST,
  9.12+); a port's speed, shut one port, one member out of a zone plus zoneset activate (and
  `zone commit` with enhanced zoning) (NX-API, NX-OS 8.x-9.4); a LUN's path policy on one
  host, one disk's IOPS limit, a VM's CPU limit (**vCenter API only**, never esxcli or the
  host). Every value is checked against a strict shape before it reaches a call.
  Steps with an `Act` in the catalogue: Cases quiet-throttle, wrong-side, narrow-pipe,
  one-leg-short, ghost-path, one-lane-road, queue-jam, starved-cpu. Load steps stay by hand.
- **Confirm.** The page shows the exact calls (CLI lines, REST requests or vSphere methods),
  the target and the undo; the person types the system's name to apply. Only the game master
  (or the player of a game with no master) may apply.
- **Undo.** SANset reads the state before each change and stores it with the game first.
  "Undo all now" puts every change back, newest first, then reads again and says whether the
  system is back as it was. It also runs by itself when the timer ends (default 60 min,
  `game_lab.auto_undo_minutes`, 5-240; one api replica claims it) and when the game is
  answered, given up or stopped. A failed undo is retried every 5 minutes and shown in red.
- Every change and undo is logged (`game lab: change` / `game lab: undo`, with user, system,
  kind and values).
- API: `GET /api/gameday/runs/{id}/lab`, `POST .../lab/apply {step, confirm}`,
  `POST .../lab/rollback`. Test: `TestGameLab` (internal/api) against the sansim lab gear
  (`sansim -lab`: ONTAP :19060, MDS :19061, vCenter simulator :19062, writes gamelab.yaml).

## Scenarios

`internal/gameday/catalogue.go`: The quiet throttle (na-throttle), Crooked writes
(na-misaligned), Wrong side of the cluster (na-indirect), The busy neighbour (na-aggr),
Narrow pipe (fab-slow-drain-host), One leg short (fi-uplink-down, lab only), Ghost path
(path-dead-events), One lane road (host-psp-not-rr, lab only), Queue jam (host-queue),
Starved (host-cpu), Dirty fibre (fab-crc), The array says wait (host-queue-full,
simulated only), The ceiling (pmax-io-limit, simulated only), After the failure
(pf-rebuild, simulated only). A scenario's `Sim` rules set numbers in each query's own
unit; the 4-week normals are never touched, so the problem shows as off normal.

Round 4 (`internal/gameday/catalogue_round4.go`, appended last by `clues.go`'s init so earlier case numbers do not
move; research/gameday-cases.md C1, C2, C4, C5, C6, C8): Out of touch (pf-sdc-disconnected: the host's SDC
Disconnected, inventory kind `sdc-down`; rebalance herring), Moving house (pmax-xcopy: VAAI XCOPY 850 MB/s on the VM's
group; FE queue herring 8 minutes later), Gone dark (na-ems-space: `wafl.vol.full` then `LUN.offline` EMS events,
PDL and dead-path lines as herring), Carrying two (na-takeover: the partner `{{na_partner}}` taken over in
`node_labels`/`node_new_status`, dead paths as herring), Two arrays, one write (pmax-rdf-director: SRDF/S write time
9 ms and SRDF directors 91/86% busy; write pending herring), Halfway there (path-dead-events: after an FI firmware
change the host's vHBA on it stays dead; the readiness question "can we reboot the other FI?"). All simulated only,
NoRoot. Engine additions for them (add-only): game var `na_partner` (the LUN node's HA partner, from `node_labels`),
inventory kind `sdc-down` {host, vc, system?}, overlay reads of `ems_events` (by message only) and of SRDF state and
RDF write time (by array and group) see the added series, and `pf-sdc-disconnected` explains `host-wide`,
`host-peer-outlier`, `host-davg` and `pf-rebalance` (diagnose_rank.go).
A path-dead verdict whose dead paths are all on one HBA, with no zoning change, now says what to do: keep the other
fabric up (no reboot, upgrade or rezone) and get that HBA logged in again (`refinePathDead`).

Tests: `TestGameDaySimulated` plays every simulated scenario on a healthy VM of the demo
estate and checks the practice view names the cause while the normal view stays healthy
and POST is refused; `TestCatalogue` checks every command uses only values SANset reads
or asks for, no esxcli, valid cause codes.

## What changed (simulated games)

SAN Analytics (per-path ECT) is not simulated: in a simulated game's practice view `/api/paths/latency` answers
empty, so the real "1.0 ms on its paths, normal" line no longer sits next to a made-up 20 ms VM and points the
player at the host. The VM page's "Changes, 24 h" line counts the settings "What changed" shows (QoS policy, host
I/O limit, queue depth, path policy); it said "Nothing changed on its path" right above "Setting changed at 14:50".

A simulated problem starts an hour before the game (gameday.SimLead), in the
numbers and in the ESXi log lines, so every chart shows it rise and the VM
page's "What changed, last 6 hours" and the port card name what rose and when.
Counter rules for TxWait are an increase per 15 minutes; a query over another
window (a chart's 5-minute step) gets the value scaled (overlay perWindow).

## Data the roots need, on the pages

Each root question in docs/gamedays-review-2026-12-11.md (section 3) can be answered from a page. What the pages show
for it, and the series a simulated game sets to move it (a rule on the series is enough; the pages read it live):

| Root question | Where | Series a Sim sets |
|---|---|---|
| Which target port refuses commands, or has the bad optic (24, 27) | VM diagnosis, "Array target ports, per path": each NetApp LIF with its home port's "Queue full answers (port 0e)" and "Link errors (port 0e, worst minute of the last hour)"; the label names the port, so blinding the notes keeps it | `fcp_threshold_full`, `fcp_invalid_crc` (and the other link-error counters) on `{cluster,node,port}` |
| Which LIFs are down (03) | the same step's "LIF state"; LIF, node and SVM pages | `fc_lif_labels{cluster,svm,lif,state="down"}` (the state is read every poll, not from the hourly topology) |
| Which disk in the aggregate is slow (25) | aggregate page, "Disks of this aggregate, busiest first": busy, normal, vs normal, RAID group, latency | `disk_busy{cluster,aggr,disk,raid_group}` (the demo has twelve disks per aggregate) |
| Which LUN and VM rose, and when (21, 22, 23, 35) | volume page LUN table: "IOPS vs normal", "Rose at" (first 5 minutes at 1.5x its range median and 500 IOPS over it); LUN page "Throughput of each VM" | `lun_*_ops` on the LUN, `sanset_vm_*_kbps` on the VM |
| Which policy caps the LUN or volume (01, 35) | volume page fact "QoS use" (9.9k of 12.0k IOPS); LUN page card "QoS and write alignment" (policy on the LUN or its volume, use, waiting in QoS) | `qos_workload_labels`, `qos_policy_fixed_*`, `volume_total_ops` / `lun_*` |
| Which VM sends the misaligned writes (02) | LUN page card "Misaligned writes" against its normal; per-VM charts | `lun_write_partial_blocks` |
| Which setting caps the storage group, and which device fills it (13, 28) | VM diagnosis, storage group: "Load against its host I/O limit" (7.5k of 2.0k IOPS), "Busiest device (IOPS)" with its share and the MB/s leader | `sanset_powermax_sg_host_io_limit_iops`, `sanset_powermax_storage_group_host_ios`, `sanset_powermax_device_io_rate` / `_host_mbs` |
| Which device or group changed (30, 31) | storage group page device table: "IOPS vs normal", "MB/s vs normal", the most changed first; array and SRP groups tables: "Writes/s", "Write MB/s" and their "vs normal" | `sanset_powermax_device_*`, `sanset_powermax_storage_group_host_writes`, `_mb_written` |
| Who fills this director (29) | director page groups table: "IOPS on this director (est.)", sorted by it | the group's `host_ios` |
| Which VM on any host bursts into this array port (12, 17) | array port page "Who drives the load through it, by peak": every VM on the devices masked through the port, by its highest IOPS of the last hour | `sanset_vm_*_iops_peak` on the VM |
| Which SDS failed, or receives the rebalance (14, 33) | VM diagnosis, "PowerFlex disks": one row per SDS of the pool, "SDS state", slowest disk, "Rebalance traffic on this SDS" | `sanset_powerflex_sds_state{system,sds,state}`, `sanset_powerflex_sds_rebalance_bytes_per_second{system,pool,sds}` |
| Which HBA or fabric carries the load (05, 08, 16, 18) | VM diagnosis "ESXi multipathing": "HBAs on <host>" with MB/s per HBA and the busiest one's share; "ESXi HBAs": MB/s, queue latency (warn 1 ms, bad 2 ms); host page "HBA load" (one HBA over 3x the other) | `sanset_esx_hba_*_kbps`, `sanset_esx_hba_queue_ms` |
| Which host's queue depth differs (20) | VM diagnosis "ESXi latency": DQLEN with the other hosts' median as its normal, warn at half of it | `sanset_esx_lun_queue_depth{host,naa}` |
| Limit or contention (09, 10) | host page "CPU" (usage against its 7-day median); "VMs on this host": "CPU ready", "IOPS max" | `sanset_esx_cpu_usage_pct`, `sanset_vm_cpu_ready_pct`; the VM's limits as `sanset_vm_disk_iops_limit`, `sanset_vm_cpu_limit_mhz` (vCenter source) |
| Which path, target and zone the log names (07, 12, 17) | VM diagnosis "ESXi log": each path's HBA mapped to the array ports and zone it reaches; status codes in words ("D:0x28 QUEUE FULL") | the ESXi log lines (events) |
| Which port-channel member is down, since when (06) | the FI step's "down" list from the MDS port state every 5 minutes ("mds-a-02 fc1/28 down since 20:33 (MDS)") | `sanset_mds_port_up` on the member |

Also: the VM path card says "1 of its 29 devices" for a storage group; History's "history starts then" uses the
earliest recorded change, not the first build; member charts rank by the higher of now and the range average, so a
member that jumped is drawn; the noisy-neighbour page counts a volume by its own ops when they exceed its LUNs'.

## Replay

**Replay a past incident**: pick a VM and a window (or an incident to set it); SANset
reruns its diagnosis at 12 points from stored history. "Guess first" hides what it said
until you reveal it. Only VictoriaMetrics and the event store are read; ESXi log lines
older than 24 hours are not in the replay.

## Where runs are kept

ConfigMap `<release>-gamedays` (key `gamedays.json`), or `gamedays.json` next to the
settings overlay; in memory in the browser demo. 300 runs, 90 days.

## Fair play (no give-aways)

- Cases show as codenames ("Case 07") with a symptom-only ticket; the real title, cause and root show only when the game ends.
- Detective is on by default (sim and lab): the practice view hides SANset's verdict, the blamed step, the time-split bar
  and the notes under numbers; the numbers and limits stay. Lab games blind the player's tab the same way (no overlay).
- The player sees only the VM and its host as test objects. Six fix choices: the right one, three from the case's
  platform and two from others (see "Scoring").
- Root: many cases ask for the exact root (which LUN in the volume, device in the storage group, volume in the pool,
  VM on the host, port, LIF, disk, zone, SDS...). The game picks it at start from `topology.GameShares` (kinds in
  "Root kinds" below); the choices are shuffled per run. Score: cause 35, where 15, root 35, fix 15.
- The plan's "does not fit" text is neutral ("does not fit this VM's storage path", "needs a VM with more
  neighbours"): it never says which platform or which neighbours the case needs. The case list sends `lab` without its
  `wait` (an "after the inventory sync" wait says what kind of problem it is); the master's plan (`master=1`) keeps it.
- A plan warns when SANset's own (unblinded) diagnosis of the VM already marks a step warn or bad: the game's numbers
  would mix with real trouble (`pathTrouble`).
- Herrings "in the other fabric" (`{{other_switch}}` `{{other_port}}`) sit on a port of the other fabric that carries
  none of the game host's HBAs (`topology.GameOtherPort`), never on the VM's own fabric-B path.
- Clues (`gameday.Clue`): every case has a clue path (page, number, meaning). Hints hand them out one by one,
  the walkthrough shows them all after the game. `TestGameDaySimulated` walks every clue in the practice view:
  the number must show bad or warn, and a root clue's page must list the root first.
- Detective also blinds the object pages (`blindObj`: verdict, problem lines, metric notes) and "Who is hurting it"
  (`/api/contention` answers nodata); the LUN page says "Off" instead of "Cause". Before Start a simulated game shows
  no device or fabric picker.
- Detective outside the game files (`s.gameBlind` on the practice server; `TestGameDayBlindPages`, `blind_test.go`):
  - VM page "What changed" (`vmrises.go`): the biggest neighbour rise stays as "a VM on the same host" (or datastore),
    with no VM name and no chart load name; the other neighbours go. A changed setting reads "a setting on its path"
    with its time only (no object, no before and after). No "usual at this hour" judgement, so a herring is not
    marked as one.
  - Always (not only blind): a port's credit-loss recoveries per 5 minutes are a row (`port-creditloss`); the VM's
    own IOPS or MB/s that FELL (an IOPS limit: 500 to 150) is a row (`fallOf`); ESXi log lines count for the VM only
    when they name one of its devices or no device at all; the sample keeps the NMP status (`Failed: ... D:0x28`).
  - Health scores (`blindHealth`): a deduction that names a cause reads "Pool SP_ESX: see the numbers" (or its
    category), with no detail; symptoms ("3 volumes slow", "1 port down") stay. The array page's "Why:" line uses them.
  - Fabric (`fabric.go`): a port with credit loss in the last hour is "errors" ("Credit loss: check the SFP and
    cable"), checked before TxWait. Blind, errors, slow drain and busy become one state `look` ("Off normal") with no
    cause; down, flapping and not zoned stay. The congestion answer keeps its numbers and drops Cause and Text.
    The port card's "What it means / How to fix" (`CauseHelp`) is off in a blind practice tab.
  - Object pages: a table's "Why it is marked" column is blanked (`blindObj`).
  - LUN page: not blind, the NetApp "Why" names the biggest delay center or the misaligned share
    (`device_why.go`, `VolumeHealth.Delay/DelayMs/Misaligned`); blind, it says how many layers are off normal and
    marks no row as the cause. The browser knows a blind game from `Practice.blind` (`blindPractice()`).
- A cause in the scenario's `Accept` list (a symptom of the root, or a vaguer name for it) earns half the cause points
  and no detective bonus; My games says "Partly solved". Fixes of those near causes are never decoys (see "Scoring").
- Root kind aggr-volume: another volume on the VM's NetApp aggregate (Case 04). The VM's own LUN, volume or the VM
  itself is always among the root choices, so the list never says "it is not yours".
- Overlay: a query naming several metrics (`lun_total_ops or (read + write)`) takes the rule of the first one it names.
- Nothing in the network tab spoils it: while a game runs, the player's API answers carry case ids (`case-04`, as the
  codename "Case 04"), not the real ids, in the case list (`GET /api/gameday`) and in the run (`run.scenario`); the run's
  `naa` and `fabric` are empty and `run.vars` holds only vm, vc and host. A simulated plan sends no values. The server
  takes either id on start and plan. The master (`is_master`), and everyone once the game ends, get the run whole.
- Ticket time matches the data: a simulated problem starts `gameday.SimLead` (1 hour) before the game, so simulated
  stories say "for about an hour" or "about an hour ago", never "since this morning" or "since the weekend"
  (`TestSimStoryTime`). Lab-only stories keep their own times: the person makes the problem when they like.
- A busy aggregate slows its volumes in the sim too (Case 04): the VM's volume reads as slow as its LUN, the other
  volumes on the aggregate rise a little, the writer stays low. A volume rule labelled by aggregate is spread to one
  rule per volume when the game starts (`spreadAggrVolRules`).

## Scoring (review 2026-12-11, package C)

The rule is **cause = mechanism, root = who**. The cause names the mechanism (a QoS limit, busy disks, a dead
path); the root names who or what is behind it (the LUN, the VM, the port, the zone). `scoreAnswer`
(`internal/api/gameday.go`):

- Cause: the scenario's `Cause` earns full points. A code in `AcceptFull` is another fair name for the same mechanism:
  full points when the root is named right, half (near) without it. A code in `Accept` (a symptom, a vaguer name)
  earns half. Detective bonus (+20) only with full cause points.
- Root: 35 points. Kinds with a VM step (volume-lun, sg-device, pool-volume) ask for the object and then the VM behind
  it (`run.root_vms`, answer `root_vm` as vc/vm): the object alone earns 20, the VM with it 15 more. The VM choices are
  the root's VMs, the first VM of each other choice and the game VM itself, shuffled per run.
- Speed bonus only for a full answer (cause, where, fix and the whole root).
- Fix choices (`fixOptions`): the right fix, the two closest decoys of the case's platform (`casePlatform`: netapp,
  pmax, pflex, or fc for host, fabric and UCS cases) plus one more per run, and two from other platforms. A case whose
  cause this case accepts (its own cause, `Accept`, `AcceptFull`) has a fix that is fair here too: never a decoy. A
  decoy that repeats a telling word of the ticket (`gameday.TicketWords`: six letters or more, common storage words
  out) is never offered, and the right fix must not repeat one either (catalogue rule `ticket`). Each choice carries
  `group` (where the fix is done: `Scenario.FixAt` or from the layer and platform) and `platform`; each cause in
  `GET /api/gameday` carries its `layer`.

## Root kinds

`Root.Kind` (`gameday.RootKinds`, candidates from `topology.GameShares`; aggr-disk from the API). Every root sets
`root` (the object), `root_vm`/`root_vc` (a VM that uses it, never the game's), `root_naa`, `root_ds`,
`root_container`, `root_peer_1..7` (the other objects offered, for `rootAndPeers`) and the root's objects
(`topology.GameRootVars`: `root_host`, `root_na_cluster/svm/volume/lun/node/aggr`, `root_pmax_array/dev/sg`,
`root_pf_system/pool/volume`; a VM root's datastore device). Candidate rows carry `VMCount` and the first 3 VMs.
A NotRoot candidate is offered but never the root.

| Kind | Candidates | Extra vars | Example |
| --- | --- | --- | --- |
| host-vm | other VMs on the game VM's host | | `Root{Kind: "host-vm", Ask: "Which VM on the host fills its queues?"}` |
| device-vm | other VMs on the game device | | `Root{Kind: "device-vm", Ask: "Which VM sends the misaligned writes?"}` |
| arrayport-vm | VMs on any host zoned to `{{target_wwpn}}` | | `Root{Kind: "arrayport-vm", Ask: "Which VM sends the bursts?"}` |
| volume-lun (VM step) | other LUNs in the NetApp volume | | `Root{Kind: "volume-lun", Ask: "Which LUN, and which VM on it?"}` |
| aggr-volume | other volumes on the aggregate | | `Root{Kind: "aggr-volume", Ask: "Which volume?"}` |
| node-port | FC target ports of the cluster's nodes; root only on the owner node | root_node, root_port | `fcp_threshold_full{node="{{root_node}}",port="{{root_port}}"}` |
| path-lif | FC LIFs of the SVM; root only on the owner node | root_node, root_port, root_lif_wwpn | `InvRule{Kind: InvLIFDown, Args: {"cluster": "{{na_cluster}}", "lif": "{{root}}"}}` |
| aggr-disk | disks of the aggregate (`disk_busy{cluster,aggr,disk,raid_group}`, else 24 shelf.bay names) | root_aggr | `rootAndPeers("disk_busy", "disk", {...}, 93, 30)` |
| node-volume-efficiency | other volumes on the owner node | root_svm, root_aggr | `Root{Kind: "node-volume-efficiency", Ask: "Which volume's job?"}` |
| sg-device (VM step) | other devices in the storage group | | `Root{Kind: "sg-device", Ask: "Which device, and which VM?"}` |
| array-sg | other storage groups on the array with a VM | root_array | `Root{Kind: "array-sg", Ask: "Which group floods the cache?"}` |
| pool-volume (VM step) | other volumes in the PowerFlex pool | | `Root{Kind: "pool-volume", Ask: "Which volume, and which VM?"}` |
| sds | SDSs of the pool's protection domain | root_pd | `InvRule{Kind: InvSDSDown, Args: {"system": "{{pf_system}}", "sds": "{{root}}"}}` |
| pc-member | port-channel members on `{{pc_switch}}` ("switch member"); root only in the FI's channel | root_switch, root_channel, root_member | `InvRule{Kind: InvPCMemberDown, Args: {"switch": "{{root_switch}}", "member": "{{root_member}}"}}` |
| zone-member | zones holding one of the host's HBAs (min 2); root only `{{hba_wwpn}}`'s | root_fabric, root_member, root_vsan | `InvRule{Kind: InvZoneMemberRemoved, Args: {"zone": "{{root}}", "wwpn": "{{root_member}}"}}` |
| vmdk-limit | the VM's own virtual disks, "scsi0:N" as `sanset_vm_disk_iops_limit{disk}` names them (padded to 3 on its first device until the per-VMDK inventory lands) | root_disk_naa | `Root{Kind: "vmdk-limit", Ask: "Which virtual disk is capped?"}` |
| own-disk | the VM's own datastores and RDMs | | `Root{Kind: "own-disk", Ask: "Which of its disks?"}` |

A case needs 3 candidates (2 for zone-member) and one that can be the root, or the plan says it does not fit.
A case with no exact root says why in `Scenario.NoRoot`.

## Catalogue helpers

`internal/gameday/catalogue_helpers.go`:

- `rootLoad(rIOPS, wIOPS, kb)`: the root's extra load, Plus at every level it passes: the root VM's IOPS and KB/s
  (by Labels, so list reads `vm=~"a|b"` see it; its `_peak`/`_max` reads get the same rise), half on each HBA of its
  host, NetApp LUN/volume/node ops and data, PowerMax device/group/SRP IOPS and MB/s, PowerFlex volume/pool IOPS and
  bytes. Rules whose root vars a game lacks drop, so one call fits every platform. `rootLoad(13000, 400, 0.8)`.
- `vmSlowW(w)`, `vmSlowR(r)`: the game VM's write or read latency with its `_peak_ms` (1.6x); `vmSlow(w, r)` for both.
- `davg(ms)`: `sanset_esx_lun_device_latency_ms` on the game host and device. `davg(17)`.
- `rootVM(metric, v)`: one set number of the root VM (by Labels and query). `rootVM("sanset_vm_write_iops_peak", 52000)`.
- `rootVMIOPS(w, r)`: the root VM's write and read IOPS (set, by Labels). Prefer rootLoad.
- `rootAndPeers(metric, key, labels, root, peers)`: the root object and the other offered ones (`root_peer_N`) as
  added series, so a per-disk, per-SDS or per-port table lists the root among its peers.
- `of(var, rules)` (catalogue_pmax_pflex.go): the rules' values become multiples of a usual number read at the start
  (`Rule.Of`): `of("pmax_sg_iops", rootLoad(0.2, 0.3, 16))` is a load of half the group's usual IOPS. `pmCeiling(x)`: a
  host I/O limit at x times the group's usual IOPS with the group held under it.

## Catalogue rules

`TestCatalogueRules` (`internal/gameday/catalogue_rules_test.go`): every `sanset_vm_*_latency_ms` rule has its
`_peak_ms` rule (`peak`); `node_cpu_busy` over 90 comes with `headroom_cpu_current_utilization` >= 90 (`headroom`);
sg-device and pool-volume games: the device (volume) rules add up to no more than the group (pool) rule (`sums`); no
literal object id in Fix or Explain (`literal`: port 0e, FA-1D, fc4/38, vmhba2, an array serial, SG_/SP_/aggr_/vol_
names); a Root or a NoRoot (`root`); the fix repeats no ticket word (`ticket`). Scenarios that break a rule are on
their platform's pending list (`pending_netapp_test.go`, `pending_dell_test.go`, `pending_hostfabric_test.go`, one per
platform agent): they only log; a pending scenario that keeps the rule fails until it is taken off.
`TestFixOptionsRule`, `TestScoreRootRule`, `TestPickRootKinds`, `TestGameSharesKinds` (internal/api) cover scoring,
fix choices and root kinds.

Puzzles live in `internal/gameday/catalogue*.go` (one file per area). The demo's NetApp datastores share a volume six
at a time and a VM's RDMs share one, so volume-wide puzzles have neighbours.

## Overlay engine (review 2026-12-11, package A)

Schema in `internal/gameday/gameday.go` (types `Rule`, `Spread`, `InvRule`, `ChangeRow`, `LogLine`, `Scenario`):

- **Rule modes.** `Value` alone replaces the real number (as before). `Plus: true` adds `Value` to it; `Factor` (not 0)
  multiplies it. Use Plus on every level a load passes (LUN, volume, aggregate, node; device, group, array; volume,
  pool; VM, HBA, host) so parents stay at least the sum of their members, and set read and write with total so they add
  up. Counter (`_total`) values are per 15 minutes; `increase`/`rate` reads are scaled to their window, and a window
  longer than 15 minutes counts only the time since the rule began (`counterScale`: a 24 h read is never less than the 1 h read).
- **Rule timing.** `From`/`Until`: offsets from the overlay start (game start minus `SimLead`); a negative From starts
  earlier. Give herrings their own From so they do not rise at the cause's minute. `Drop` removes a series' points
  while on (an SDS that stops reporting). A 24-hour worst (`max_over_time[24h]`) is never lowered.
- **Label matching.** A rule with `Add` adds a series only to reads that select it: the read's own matchers on a label
  (`resource="Disk"`, `resource=~"(?i)throttle"`, `vm=~"a|b"`) must pass, so a Disk delay center never reads as QoS throttle.
- **Spread** (`Scenario.Spread`, scopes `device`, `lun-siblings`/`volume`, `aggr`, `sg`, `pool`, `array`, `host`,
  `fi-pc`, each with a `Factor`, 0 = 1): the game VM's latency rules go to the scope's other VMs at Value x Factor
  (the device scope copies every `sanset_vm_` rule), its `sanset_esx_lun_*` latency rules to the scope's devices, its
  object latency rules (`lun_` on `{{na_lun}}`, `volume_` on `{{na_volume}}`, `sanset_powermax_device_` on the game
  device, `sanset_powerflex_volume_` on `{{pf_volume}}`) to the scope's other objects. Copies go before the game's
  own rules. No Spread: an array, back-end or array-port cause spreads to its device, others stay with the VM
  (`api spreadGameRules`, at most 800 VMs a scope: at 200 the VMs past the 200th of a big pool or group, such as
  app-0221 and pf-app-221 on the root's own datastore, kept their normal latency). Copies carry `Jitter` 0.12.
- **Parents follow their members** (review 2026-12-12). A read that folds members into one series (`max(...)`,
  `sum(...)`, `avg(...)`, or a latency weighted by I/O, `sum(a * b) / sum(b)`) carries none of a member rule's labels:
  it gets the rule when every matcher of the read is on a label the rule has and passes, and at most one rule label,
  the member's own name (`volume`, `lun`, `device`, `vm`, `wwpn`...), has none (`Overlay aggCovers`): a pool's
  volumes `{system, pool}`, a group's devices `{array, device=~"a|b"}`, an aggregate's volumes `{cluster,
  volume=~"..."}`, a host's HBAs `{vc, host}`. max takes the member's value when it is higher, sum adds a Plus load,
  an average takes the mean of the members' set values. A read naming one member exactly is that member's.
  A query that selects its metric by `__name__=~"..._(read|write)_iops"` (the LUN page's "Load now") is matched by
  the regex. `api parentRules`: an HBA rule on a whole host becomes one rule per HBA WWPN (its Plus split over them);
  a PowerMax group's set response time puts its device on the game's path at 1.05x it (when the game sets none), and a
  device rule under the group's pulls the group down to 0.95x it; an aggregate's `aggr_disk_busy` sets each of its
  disks (`disk_busy`, Jitter 0.08). `cappedGroup`: a group with a host I/O limit rule and its IOPS set under it scales
  its devices' and VMs' IOPS and MB/s to the share the limit leaves after the game's Plus loads, so they never add up
  past the cap. `memberLabels` gives PowerFlex volume rules their pool. `lifDownRules`: an `lif-down` LIF's node port
  (when all its LIFs are down) and its MDS port (when all its logins are) read idle from the LIF's down time.
- **Jitter** (`Rule.Jitter`): a set Value or Factor differs by up to +-Jitter per object, fixed by the series' labels.
- **Inventory** (`Scenario.Inv`, kinds in `gameday.InvKinds`): `zone-member-removed` {zone, wwpn}, `path-dead` {host,
  hba or wwpn, naa?}, `psp` {host, value, naa?}, `dqlen` {host, value, naa?}, `pc-member-down` {switch, member},
  `lif-down` {cluster, lif, host?: its FDISC login goes and every host's paths through it read dead}, `sds-down` {system, sds}, `sds-added` {system, sds, like?}. The practice view
  reads the live snapshot through temporary SQLite views on its own connections (`topology.OpenShadowed`,
  `api/gameday_inv.go`); the file is never written, nobody else sees them, and a new snapshot rebuilds them.
- **Changes** (`Scenario.Changes`): rows added to the change history at `At` after the overlay start, with refs
  (`host:{{vc}}/{{host}}`, `lun:{{naa}}`, `port:{{switch}}/{{port}}`) so the VM's "Changes, 24 h" and What changed see them.
- **Logs:** `LogLine.Once` logs one burst; `LogLine.Hosts` (comma list, vars allowed) or `Events.Hosts` log on several hosts.
- **AcceptFull:** cause codes that earn full cause points when the root is right (scoring: cause = mechanism, root = who).
- New layer `ipnet` (IP storage network) and cause `vm-iops-limit`. `GET /api/gameday` sends each cause with its `layer`.

Runtime (`internal/api/gameday_routes.go`):

- **Players.** With sign-in off the player is the anonymous user plus the tab's `X-SANset-Client` id
  (`anonymous#3f2a9c1d`; `run.client` keeps the whole id). One simulated game per tab; a second start answers 409 with
  `run`, `start`, `player`, `title` of the game in the way. My games lists the caller's own runs only. A practice-view
  read carrying another player's game id answers 403 "this game belongs to X" (it used to fall back to normal data).
- **Plan.** `GET /api/gameday/plan` sends commands, values and test objects only with `master=1` (the lab setup
  screen), and never while the caller plays a simulated game of that scenario. In sim mode a VM whose path SANset
  already marks warn or bad (`pathTrouble`) does not fit (`whyBusy`, with the findings): the demo's permanent
  incidents (the slow pool of 000197900745, the NetApp case volumes) would contradict the ticket. A lab plan warns.
- **Detective.** `blinded()` keeps a text check's value (path policy, paths, SATP, queue depth) and the object a number
  belongs to ("port 0e", "device 04E53"); only SANset's explanation after ": " goes. A limit is shown as a fact
  (`blindLimit`): "Virtual disk IOPS limit" keeps "scsi0:2 at 150 IOPS" without "the VM does 150" and with no state;
  "Load against its host I/O limit" becomes "Host I/O limit (Unisphere)" with the limit alone (the group's IOPS stay
  in their own cell). SANset's own scorecard ("SANset did not name it") gives its verdict titles, never codes.
- **Root.Also**: other vars that are the root just as well (wrong-side: either owner LIF), full points; the reveal
  names them all. Kinds with a VM step say so: `root_ask` "Pick the exact root, then the VM behind it", and the case
  file lists what the answer needs.
- **Memory** stays on, read only, in the practice view (notes and similar incidents answered 503 in a game).

Tests: `TestOverlayResourceMatcher`, `TestOverlayPlusFactorFrom`, `TestCounterLongWindow`, `TestEventsHosts`
(internal/gameday); `TestBlindKeepsValues`, `TestGameDayClientsAndPlan`, `TestGameDayInventoryOverlay`, and the
consistency checks in `TestGameDaySimulated` (`gameday_consist_test.go`: read + write = total, I/O size 0.5 KB-1 MB,
worst 20 s >= average, volume >= its LUNs, group IOPS <= its host I/O limit, pool >= its volume, headroom >= 90 at
90% CPU, DAVG near the VM's latency past the host, half the Spread siblings above 1.5x normal; and parents against
members: the host's HBAs together >= the game VM and the root VM, a group's response time <= its slowest device's, a
capped group's devices add up to no more than the limit, the pool's worst volume >= each volume, a volume's "Load now"
= the pool table's IOPS, the aggregate's IOPS = its volumes added up, its worst volume >= each volume). A check fails only
where the normal view passes it. Scenarios that still fail are on `knownBadConsistency` until package C fixes their Sims.

## NetApp cases (review 2026-12-11, package C)

Each case asks the most specific question the pages answer; the numbers are one consistent set (`rootLoad` Plus at
every level, read + write = total, MB/s = IOPS x size, `_peak_ms` >= average, headroom past 100% with its latency past
the optimal point's when CPU or disks are past it, DAVG near the VM's latency) and herrings start at their own time
(`herring(rule, From)`: hours before the cause, so What changed does not show them at the cause's minute).

| Case | Root (kind) | What the Sim sets |
|---|---|---|
| 01 quiet-throttle | NoRoot: the policy sits on the VM's own LUN | LUN held at the 300 IOPS max (read 180 + write 120, 16/8 KB), policy on the LUN, every VM on the datastore at 0.12x its IOPS (Spread device) |
| 02 crooked-writes | device-vm: the VM on the datastore whose new app writes 2.4k misaligned 4 KB writes | LUN misaligned 46%, the root VM the slowest writer; the other VMs on the LUN slowed (Spread device) |
| 03 wrong-side | path-lif: either owner LIF (`Root.Also`; the first is `{{root}}`, the other `{{root_mate}}`, both named in History) | both owner LIFs down (fc_lif_labels, Inv lif-down with the host's paths) and carrying nothing (fcp_lif_* 0), the root 15 minutes earlier (lif.down rows in History), remote ops 85% of the usual load (Factor) |
| 04 busy-neighbour | aggr-volume | the root volume's LUN and VM write 21k x 32 KB (rootLoad), aggregate headroom 138% and its latency 2x optimal |
| 21 dinner-rush | volume-lun + VM | 12.6k x 8 KB reads (rootLoad), aggregate disks 84%, headroom 112%; the volume's LUNs (0.8) and the aggregate's (0.5) slowed |
| 22 flush-hour | volume-lun + VM | 2.6k x 256 KB writes (650 MB/s), back-to-back CPs; LUN siblings and aggregate slowed |
| 23 chatterbox | volume-lun + VM | 41k x 0.5 KB I/Os, node CPU 93% with headroom 114%; siblings slowed |
| 24 waiting-room | node-port: the target port out of command slots | queue full 38/s on the root port (22% busy), the node's other ports 78% busy (herring), LUN queue full, QUEUE FULL log, a zoning row in History |
| 25 weak-link | aggr-disk | the root disk 93% busy, the offered peers 30% (rootAndPeers), aggregate average 33%; the aggregate's volumes slowed |
| 26 night-shift-overtime | NoRoot: volume efficiency state is not collected | wafl_exempt 300%, node CPU 95% with headroom 118%, kahuna 44% (under its warning level) |
| 27 static-on-the-line | node-port: the port with the bad optic | 18 link errors on the root port, worst 20 s 900 ms, host abort lines (H:0x5) |
| 35 shared-limit | volume-lun + VM | volume policy pg_vol_shared (max 12k), the root adds 9.2k IOPS (rootLoad); the volume's LUNs slowed (0.9) |

node-port and path-lif choices are the LIFs (and their ports) zoned to the game host's HBAs, and only the owner
node's LIFs on the VM's own paths (`lif_owner_a/b`) or their ports can be the root (`topology.GameShares`).

Overlay: a read of alternatives (`lun_total_ops or (lun_read_ops + lun_write_ops)`) takes only the rules of the
metric it answers with (Plus rules on the others counted the load twice), and an `fc_lif_labels` rule adds its
`state` series to a read by cluster (`TestOverlayAlternativesAndLIFState`).

## The demo estate under a game (review 2026-12-11, package E)

- NPV, as on the site: a UCS vHBA logs in by FDISC on its FI's F port-channel, so a host's switch-side hop is
  `port-channel1NN`, shared by every host of the UCS domain, and the FI step and the port page read the same
  members (docs/demo.md, "Fabric shape"). A fabric game on a UCS host therefore lands on the FI's port-channel:
  The fabric games target the port-channel's members (below, "Host, fabric and UCS cases").
- Nothing in the demo is named after its cause: a case VM keeps its own name, case volumes and pools are numbered
  (`vol_esx_31`, `SP_02`, `vol_etl_01`). The map from case to VM stays in `demo.Estate.Scenarios`.
- Permanent background faults (a flapping link, weak optics, the optics forecasts, the port-normal surges, the slow
  vmhba3) sit in one UCS domain no case uses. `demo.Estate.Unfit()` names the VMs a game should skip (a case's
  host, group, array or UCS domain, a faulted domain, a host with fewer active paths, slow VMs);
  `TestGameDaySimulated` plays on the others.
- An RDM set shared by several VMs is named after all of them (`na-sql-01-03_rdm01`, `vol_na-sql-01-03_rdm`), so the
  third VM's page does not read another VM's disks. `/devices/<naa>` redirects to the LUN page.
- Numbers add up: a PowerMax device carries the I/O of the VMs on it (never fewer IOPS than they send it), and a SAN
  Analytics flow carries its HBA's share of the host's VMs' IOPS, as Aria's per-HBA numbers do.

## Host, fabric and UCS cases (review 2026-12-11, package C)

The site is NPV: a blade's vHBA logs in on its FI's MDS F port-channel, so "the switch port toward the host" is a
port-channel shared by every blade of the FI. The fabric cases name the member link, not a per-host port.

- **Vars** (`api gameVars`/`pcVars`): `pc_switch`, `pc_channel` (the FI's MDS port-channel), `pc_member` (one member
  port, never the channel: the lab steps shut or slow that one link), and, for Sims only, `pc_member_1..16` (every
  member) and `target_fe`/`target_array` (the PowerMax front-end port of the path, for its page). Helpers
  (`catalogue_fabric_host.go`): `pcEach(metric, v)` sets every member, `pcRoot(metric, v)` the root member (after it),
  `startAt(d, rules...)` starts rules a little after the overlay's start. A channel's own numbers follow its members as
  NX-OS counts them (errors and credit losses summed, busy and TxWait averaged), on `{{switch}} {{port}}`.
- **pc-member down** (`InvPCMemberDown`): when the FI's uplinks logged in on the channel, the member's place among the
  channel's members names the FI uplink at the same place (`gameday_inv.go` `fpcUplink`), which reads down in UCS.
- **Diagnosis additions** (add-only): the VM step shows "Virtual disk IOPS limit (vCenter)", a text check ("scsi0:2 at
  150 IOPS; the VM does 150 IOPS", kept whole in Detective; bad when the VM's IOPS sit at 90% of a disk's limit; cause
  `vm-iops-limit`) and "CPU limit (vCenter)" where one is set
  (`sanset_vm_disk_iops_limit`, `sanset_vm_cpu_limit_mhz`).
- **zone-member** candidates: the host's own zones, then up to six zones of other hosts to the same array port (never the root).

| Case | Cause (full / near) | Root | What the Sim sets |
|---|---|---|---|
| narrow-pipe | `fi-pc-imbalance` (`fab-overload`, `fi-uplink-busy` full with the root) | pc-member | the VM's 256 KB backup on both HBAs; members 28% busy, the root 97% and TxWait 7%; channel the average; Spread fi-pc; DAVG |
| one-leg-short | `fi-uplink-down` | pc-member | Inv member down (and its FI uplink), a port change row; the members left 88% busy, TxWait 3%; Spread fi-pc; DAVG |
| ghost-path | `path-dead-events` | zone-member | Inv zone member removed + that HBA's paths dead; one log burst and a zone change row at the same minute (+10 min); DAVG |
| one-lane-road | `host-psp-not-rr` | NoRoot (the step names the device) | Inv PSP MRU on the device, a config change row, the fabric-A HBA carries its load; DAVG |
| queue-jam | `vm-iops-limit` (`host-queue` full) | vmdk-limit | the disk's limit 150, VM IOPS flat at 150 (peaks too), OIO 2 (Little's law), KB/s at 8 KB |
| starved-cpu | `host-cpu` | NoRoot (a setting on the VM) | CPU ready 17%, CPU limit 600 MHz; the host's CPU unchanged |
| dirty-fibre | `fi-port-errors` (`fab-crc` full; `fab-credit-loss` near: the same bad optic, so Lost credits' fix is no decoy) | pc-member | 640 CRC/15 min and Rx -11.6 dBm on the root member, the channel's sum; Spread fi-pc; DAVG; herrings daily |
| queue-full | `host-queue-full` | arrayport-vm | QUEUE FULL logs on the game and the root's hosts; root VM 9k IOPS, peaks 85k, OIO 96; DAVG; platforms fc + pmax |
| crowded-house | `host-kavg` | host-vm | rootLoad 35k IOPS at 8 KB; QAVG/KAVG/HBA queue on the host; Spread host 0.7 |
| midnight-copy | `fab-slow-drain-host` | host-vm | rootLoad 9,600 reads of 256 KB (2.4 GB/s); TxWait 14% on every member and the channel; Spread host; DAVG |
| burst-at-the-door | `host-queue-full` | host-vm | root VM peaks 52k/18k IOPS on an ordinary average (rootLoad 1.5k); QUEUE FULL logs; DAVG |
| one-eye-shut | `host-hba-one` (`fi-server-link` accepted, where fi) | NoRoot (the host's own HBA) | one HBA 24/19 ms; Spread host; UCS-right fix (VIC, IOM, FI server port); the slow vHBA's VIC counts 45 receive errors per 15 min (`sanset_ucs_vhba_rx_errors_total`), read on the host page's "Blade side of each HBA" and the FI step (docs/ucs.md) |
| lost-credits | `fab-credit-loss` | pc-member | credit loss 6, CRC 35, TxWait 3%, Rx -10.8 dBm on the root member; channel sums; Spread fi-pc; DAVG |
| narrow-door | `host-lun-qdepth` | NoRoot (the step names host and device) | Inv DQLEN 16 on the device; QAVG/KAVG on it |

Root clues: Top ports by load or errors filtered on `{{pc_switch}}` (narrow-pipe, dirty-fibre, lost-credits), Changes
(one-leg-short, ghost-path), the VM's diagnosis (queue-jam), the array's VM list sorted by IOPS max, after the
PowerMax port's "Who drives the load, by peak" (queue-full), the host's VM list sorted by IOPS, MB/s or IOPS max (crowded-house, midnight-copy, burst-at-the-door).

## PowerMax and PowerFlex cases (review 2026-12-11, package C, Dell)

Each case asks its root question from the review (section 3); numbers add up from the VM to the pool.

| Case | Root (kind) | What the Sim sets |
|---|---|---|
| the-ceiling (13), easy | none: the setting is the cause; its value and time are read on the group step ("Load against its host I/O limit", the group at its limit) and in What changed | limit 0.6x the group's usual IOPS added at the start (`pmCeiling`); group IOPS flat just under it (reads + writes = total, MB/s scaled), over the limit 88% of the time; the VM's IOPS flat at 0.6x its usual; Spread sg 0.8; DAVG |
| rebuild (14), medium | which SDS failed (`sds`) | `sds-down` on the root; its disk series dropped; rebuild 420 MB/s; data with one copy only 1.4 TB, 900 GB, 450 GB as it runs; Spread pool 0.7; DAVG |
| pm-greedy-device (28), medium | which device and which VM use up the group's limit (`sg-device`, VM step) | limit 1.25x the group's usual IOPS, set 8 days before (not a change); group held at 1.245x (reads + writes = total); the root VM, device and HBAs +0.5x the group's usual IOPS of 16 KB (`rootLoad` without the group rules); Spread sg 0.8; CRC herring from 3 hours before |
| pm-loud-front (29), hard | which device and which VM fill the directors (`sg-device`, VM step) | `rootLoad` of 2.4x the group's usual IOPS in 3 KB I/Os: device, group, SRP, VM and HBAs; the VM's two path directors (`pmax_dir_1`, `pmax_dir_2`, from its targets' FE ports) 91% and 88% busy, half the load each; Spread sg 0.7; `AcceptFull` pmax-fe-director |
| pm-cold-reads (30), hard | which device and which VM read the cold data (`sg-device`, VM step) | `rootLoad(2000, 0, 256)`: +500 MB/s of reads at every level; read hits 24%; back-end directors 68% busy; WP herring from 3 hours before; `AcceptWhere` array |
| pm-full-cache (31), medium | which storage group floods the cache (`array-sg`) | the root group +30k writes of 64 KB (writes, IOPS, MB/s, MB written; SRP too); WP 86%, 6 write-pending limit hits; director herring from 2.5 hours before; Spread array 0.5 |
| pf-one-loud-volume (32), medium | which volume and which VM (`pool-volume`, VM step) | `rootLoad` of 2x the pool's usual writes (and 0.25x in reads), 16 KB: about three times the pool's writes; Spread pool 0.6; CPU-ready herring from 3 hours before |
| pf-moving-day (33), easy (played in under a minute: the rebalance row and the change row lead straight to it) | which SDS joined (`sds`) | an "SDS added" Changes row at the start; pool rebalance 280 MB/s, 200 MB/s of it into the root SDS, 16 MB/s from each other one (`rootAndPeers` on `sanset_powerflex_sds_rebalance_bytes_per_second`); no load herring; Spread pool 0.6 |
| pf-mirror (34), hard | none: the gateway reports no per-SDS network numbers, so the case is solved by elimination (NoRoot) | writes slow on every pool volume (Spread pool 0.7), reads normal; layer `ipnet` (backend accepted); fix text shares no ticket word; rebuild trickle from 3 hours before |

Engine additions for these: `Rule.Of` (Value is a multiple of a usual number read at the start: game vars `pmax_sg_iops`,
`pf_pool_wiops`, `vm_iops`, 7-day medians; the demo's groups run from 2k to 200k IOPS, so a fixed load or limit fits
none of them); game vars `pmax_dir_1`/`pmax_dir_2`; a PowerMax NVMe namespace is not a PowerMax game device (no
device numbers); an added `sanset_powerflex_sds_*` series is listed in per-SDS reads (they select by system and pool).
The case VM step clues read `/api/vms?group=<array>/<sg>&sort=-iops` (or `-mbps`).

## What each case teaches (2026-12-13)

Every case has `techs` (the technologies the player works through: ESXi, VM, UCS, MDS, NetApp, PowerMax, PowerFlex,
OpenShift, VAST) and `teaches` (the skill, one line), in `internal/gameday/teaches.go` (round-4 cases in
`catalogue_round4.go`). The case list sends techs in `gameday.TechOrder` (never cause first) and the card shows them;
the lesson sits behind "What it teaches (a small hint)". The reveal shows both. A teaches line names the skill, never
the mechanism ("Splitting a NetApp LUN's latency into where ONTAP spends the time", not "spotting a QoS cap").
`TestTeaches` requires both on every case. Linux hosts are not a tech: SANset collects nothing from them.

The answer's `fix` may be the choice's value or its exact words; anything else is refused (it used to score +0 silently).

## Answer check rounds (2026-12-12/13)

Agent teams played every case blind and then graded SANset's own (unblinded) answer on four questions: why (mechanism
and the exact culprit object), how we know (numbers vs normal or limit, same on every page), what changed and when, and
what to do (a fix naming the object, platform-correct, ESXi only via vCenter/PowerCLI). Rules the fixes settled:

- The verdict names a culprit (`Verdict.Culprit`: kind, name, its VM, number vs normal, when it rose) for load causes,
  and the first Next step acts on it. Non-load causes name their object (LIF, disk, SDS, zone, member, policy, limit).
- A suspect must sit on the cause's scope (a throttle: its volume's LUNs; an aggregate cause: that aggregate's volumes)
  and rise within 5 minutes of the victim's onset. One that rose later, or is usual at this hour, is never named.
- "Who is hurting it" agrees with the verdict: under a non-load verdict it says the load fits or is not the cause.
- Findings under their limit and side effects in Also are tagged ("under its limit: not the cause", "follows from the
  cause above"). Evidence text gives the same limit as the step ("limit X, warning from Y").
- What changed shows the cause's own row (QoS, misaligned writes, neighbour rise, SDS state, takeover, XCOPY, RDF
  busy, CPU domain, port errors, snapshot, VM limits). A state with no history reads "already there when its history
  starts", never an invented time.
- Every new conclusion is hidden in a blind game like the verdict; the numbers stay.

## SANset picks the VM (2026-12-13)

Gilad: "select the best matching VM, don't let me select". The page has no VM, device or fabric picker. Picking a case
asks `GET /api/gameday/plan?scenario=..&mode=..` with no `vm`; the API picks (`internal/api/gameday_pick.go`): VMs on
an array of the case's platform first (NetApp cluster, PowerMax array, PowerFlex system), else ten random windows of
the whole VM list, shuffled; the first whose plan fits wins (path has what the case needs, enough neighbours for the
root, nothing off already). After three VMs of one cluster fail with trouble already on their path, that cluster is
skipped. Up to 400 VMs a draw, 8 s (the API answers within 10 s), several draws; the page retries twice. The pick is
kept 15 minutes per player and tab and case, so the plan and the start agree (`plan.vm`). A start with no `vm` picks
too; "Surprise me" picks a random case that some VM fits. Lab games pick only VMs that look like test gear
(`gameday.TestNames`: test, lab, dev, poc, sandbox...) or sit in a lab vCenter, never a production VM. The API still
takes a `vm` when a caller sends one (Replay keeps its VM picker). Full demo (36k VMs): every sim case picks a VM,
most in under 2 s. `TestGameDayAutoPick`.


### Site, vCenter and "choose the VM myself" (2026-12-13, round 3)

Gilad: "let me also select site and vc and after this select automatic but make it optional; if the case is NetApp
select a VM that connects to NetApp". Step 3 of a new game (and a "Where to look" step for Surprise me) has optional
Site and vCenter selects (`GET /api/gameday` returns `vcenters` with their site; "Any" by default). The plan and the
start send `site`/`vc`; the pick looks only there (`pickWhere`). A "Choose the VM myself" tick shows the VM search and
sends `vm`; auto stays the default.

Platform rule: a case with an array platform (NetApp, PowerMax, PowerFlex) picks only among VMs on that platform's
arrays, and the game's device is the VM's disk on that platform, its datastore before an RDM (`platformDevice`). A VM
chosen by hand with no disk there does not fit ("this VM has no disk on NetApp"). When nothing fits the answer says
why: "no VM in vCenter X has a disk on NetApp", or "SANset already sees trouble on the paths of the VMs it tried
(n of m)". A pick runs 6 plans at once. Full demo, every case with a random site and a random vCenter (108 picks):
every pick stayed inside the chosen site or vCenter and on the case's platform; the rest were "no NetApp there" (28),
"everything tried already in trouble" (16, mostly site dr on the bad-day demo) or no fit (2).

### Look (2026-12-13, Gilad: "make the GameDay look better")

New game: compact case cards, four across at 1440 px (number + level, three-line story, technology tags, minutes),
filters for level and technology; the picked case, the test VM (site, vCenter, "Choose the VM myself") and Start sit in
the sticky side panel, so nothing is far below the grid (page 6,470 px -> about 2,400 px). The practice bar is ink
with an orange edge (calm rule: red is a signal, not a fill). guide.css rules for its own `.gd-cards` are scoped to
`.gx` (they leaked onto the game cards and stacked the tags).

## Round 5 (2026-12-13): order by platform, new cases, fast pick

- Order: `sortCatalogue` (internal/gameday/clues.go) sorts the whole catalogue by `CaseGroup` (NetApp, PowerMax,
  ESXi, MDS, PowerFlex, OpenShift, VAST), then by level (easy, medium, hard). Case numbers follow that order, so they
  changed in this round; stored runs keep the real ids, so old runs still read.
- New cases (catalogue_round5.go): `na-left-out` and `pm-left-out` (an HBA left out of the NetApp igroup or the
  PowerMax initiator group: inventory rule `initiator-unmasked` drops it from `ontap_igroups` / `pmax_ig_wwpns`, plus
  its paths dead), `dim-light` (low light and CRC errors on the switch port toward the array), `rush-hour` (the array
  port near line rate). The zoning mistake is Case `ghost-path` (a zone member removed).
- New diagnosis cause `lun-masking` (internal/api/diagnose_mask.go): the multipathing step gets a "Masking" check per
  device. It compares the host's HBAs zoned to the device's array (NetApp LIFs of the SVM, PowerMax ports of the
  array) with the members of the device's groups (LUN maps' igroups, masking views' initiator groups). It blames
  masking only when another HBA of the host IS presented, so missing or partial group data never does.
- "What changed" reads the switch ports toward the array too (up to 4 more), so an optic or a full link on the array
  side shows as a change.
- Fast pick (gameday_quiet.go): a quiet index of VMs whose paths SANset already diagnosed clean, per vCenter and
  per array platform, warmed in the background (at most every 10 minutes, 4 workers) from the Game Day page and from
  every pick. The first pick round reads only the index; later rounds and "choose the VM myself" share the same
  cached diagnosis. Full scale: 0.1 to 0.4 s per pick after warm-up (was 1 to 8 s). In simulated mode, when every
  fitting VM already shows trouble, the pick takes the least troubled one with a warning instead of refusing.
- UCS cases need only a vHBA that logs in to an MDS port-channel (the FI's uplinks), not the FI-to-MDS uplink map
  from UCS Central, which F-port-channels often lack. A refused VM names what the case needs ("a disk on NetApp",
  "an MDS switch port toward the array that SANset reads").
- Not built: an OpenShift case (needs a PV root kind); a whole new LUN no host sees (no VM uses it, so no VM to play).

### Pick speed at full scale (2026-12-13, round 6)

Measured on the full-size demo (36k VMs, 14 vCenters, 25 PowerMax arrays), every case, auto pick and "choose the VM
myself", right after an API restart and warm. Before: auto pick up to 9 s on the first picks after a restart, own pick
up to 2 s. Fixed:
- The API fills the quiet index a minute after it starts (RunGameDayWarm), a few VMs per storage platform first.
- Platform candidate lists read 4 arrays and 3 windows each (was 6 arrays, 10 windows: tens of ms per read).
- The pick's diagnosis leaves out who caused it and when (stepsOnly; the What changed read, about 1 s on a slow VM
  with many RDMs). The VM page's diagnosis is unchanged and cached apart.
- Root kind arrayport-vm reads VMs by host first (3 ms, was 0.5 to 2 s on a busy array port).
- "Host reports per-disk numbers for the device" is one metric read (esxReportsLUN), not the whole ESXi page.
After: warm, every case under 0.6 s for both picks (median 0.1 s); the first request after a restart about 1 s; picks
made in the first minute after a restart, while the index fills, up to about 4 s.

## End to end (2026-12-14): every connected object reacts

Gilad: "end to end simulate everything that connected, MDS, VM, UCS and all". A
6-agent audit played cases and listed what stayed calm. What a simulated game
now moves, besides the catalogue's own rules (internal/api/gameday_path.go,
`pathRules`, run in spreadGameRules after parentRules):

- **Host numbers.** A LUN's device latency (DAVG) rule also sets the host's
  total latency for that LUN (DAVG + 0.3 ms) and adds the LUN row when the
  host's list lacks it. Past the host, the host's HBA read/write latency rises
  part of the way (FI/switch cases 0.6 of DAVG, array-wide spreads 0.5, one
  LUN 0.25; `AtLeast`, never lower than the real number).
- **Load along the path.** An HBA's extra load (Plus kbps per WWPN) is added on
  the MDS port it logged in on and that port-channel's members (evenly, with
  utilisation from the port speed), on the FI uplinks its vHBA is pinned to
  (counter rules = 15-minute increase), on the zoned array ports of the loaded
  array (NetApp `fcp_lif_*_data`, PowerMax FE port MB/s) and on the MDS ports
  those array ports logged in on. A series the catalogue already sets is left alone.
- **Port-channel rows follow their members.** Error counters summed, TxWait
  and the like the worst member, load untouched (the channel's own traffic
  already holds its members').
- **Dead paths.** `path-dead` and `lif-down` (with host) lower the host's
  `sanset_esx_paths_active` (by the I-T rows' active paths, or by the dead
  HBA's share when there is no per-target list) and the dead HBA reads no I/O.
- **Neighbours.** A `switch` or `fi` case with no Spread slows the VMs behind
  the same FI at 0.6 (`fi-pc`). Spread copies of a latency are `AtLeast`: a
  neighbour already slower keeps its own number.
- **Home and lists.** The practice view keeps the real open problems
  (incidents read-only: seed, cycle and naming do nothing in a game) and puts
  the game's VM first in the slow list and the estate's slow VMs, then the
  VMs it spreads to. Outside detective mode one cause row for the game
  (`game:<id>`, kind from the cause: fi, fabric, aggr, group, pool, host) heads
  the causes (gameday_focus.go).
- **20 s data and live numbers.** The fine store (`sanset_vm20s_*`) is overlaid
  by the same rules as `sanset_vm_*`, and /live answers go through the overlay.
- **FI page.** An uplink that lands on the MDS port-channel itself (member not
  known, F port-channels) no longer repeats the channel's MDS numbers on every
  uplink: they show once, on the channel row, and that row takes the worse of
  its own and its members' errors and TxWait.
- Practice bar is one line ("Practice · case NN", time, Back, Leave).

Not done: per-uplink pairing to MDS members (never guessed); the surviving
HBA taking over a dead HBA's load; MDS syslog lines for link events.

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
  refused in the practice view. A red bar says the tab is in the practice view. Stop,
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
an answer (cause from a list, where, fix from 4) scored out of 120 (cause 50, where 25,
fix 25, up to 20 for time), the reveal with the red herrings, and **SANset's own
scorecard**: the VM's diagnosis rerun at up to 8 times across the game window
(`evalAt`: every diagnosis query evaluated at that time), whether and when it named the
cause, and the pages that showed it.

The player is always the signed-in user who starts the game. Ticking "Game master" lets you set it up for a colleague instead: the master sees the commands and the answer, the
player sees only the complaint under My games.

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
- The player sees only the VM and its host as test objects. Six fix choices, the closest ones from the same platform.
- Root: many cases ask for the exact root (which LUN in the volume, device in the storage group, volume in the pool,
  VM on the host). The game picks it at start from `topology.GameShares` (kinds host-vm, volume-lun, sg-device,
  pool-volume, own-disk); the choices are shuffled per run. Score: cause 35, where 15, root 35, fix 15.
- Clues (`gameday.Clue`): every case has a clue path (page, number, meaning). Hints hand them out one by one,
  the walkthrough shows them all after the game. `TestGameDaySimulated` walks every clue in the practice view:
  the number must show bad or warn, and a root clue's page must list the root first.
- Detective also blinds the object pages (`blindObj`: verdict, problem lines, metric notes) and "Who is hurting it"
  (`/api/contention` answers nodata); the LUN page says "Off" instead of "Cause". Before Start a simulated game shows
  no device or fabric picker.
- A cause in the scenario's `Accept` list (a symptom of the root, or a vaguer name for it) earns half the cause points
  and no detective bonus; My games says "Partly solved". Fix choices always include the fixes of those near causes.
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

Puzzles live in `internal/gameday/catalogue*.go` (one file per area). The demo's NetApp datastores share a volume six
at a time and a VM's RDMs share one, so volume-wide puzzles have neighbours.

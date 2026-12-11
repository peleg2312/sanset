# Game days

Practise storage problems in SANset (page **Game days**, `/gameday`). Idea 13 of
docs/research/2026-12-10-ideas.md. SANset never runs a command on any source: it
shows commands, marks time windows and reads its own data.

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

Puzzles live in `internal/gameday/catalogue*.go` (one file per area). The demo's NetApp datastores share a volume six
at a time and a VM's RDMs share one, so volume-wide puzzles have neighbours.

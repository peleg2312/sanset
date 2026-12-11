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

## The page (web/src/pages/GamedayPage.tsx, web/src/gdtext.ts)

- **One tab, one player.** Every API call carries `X-Sanset-Client: <id>`, made once per browser tab
  (`web/src/practice.ts`, sessionStorage). With sign-in off the API keys games by it, so two tabs (or two people) can
  play at once and My games lists only the tab's own runs (the page also drops a run that names another client).
- **Busy.** When a start answers 409, the page says whose game is in the way and since when (the 409 may carry `run`,
  `start`, `player`, flat or under `blocking`; without them the API's own words), links to that game, and can
  "Start mine when it ends" (tries again every 20 s while the page is open).
- **Belongs to someone else.** When a practice-view read answers 403 "this game belongs to X", the red bar says so and
  the tab stops sending the practice id: it shows the normal SANset, and says it does.
- **Red bar:** the case number, the clock (m:ss elapsed) and the time against par.
- **Case cards** fill `{{vars}}` with neutral words ("the VM", "its host"), never "…".
- **Answer form:** numbered questions. Causes grouped by layer and platform (VM and ESXi host, UCS FI, SAN fabric,
  IP network, NetApp, PowerMax, PowerFlex) with a filter box; the server's `group` or `layer` on a cause wins over the
  code prefix. The root question stands out with its choices listed (filter past 8). Fix choices grouped by where the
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

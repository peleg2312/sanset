# Time machine: an object as it was

For post-mortems: "what did this VM's path look like at 03:12 on Tuesday?". The VM, ESXi host and LUN pages
have a **View as of…** button. Pick a time and the page switches to a past view: a yellow banner with the
time and a **Back to now** button, then

- **Then vs now**: every field of the path that differs from today, in one list;
- **Storage path then**: the VM, the host it ran on then, and each of its LUNs (or the host, or the LUN),
  field by field, then and now;
- **Latency around then**: from 2 hours before to 2 hours after, with a dashed line at the chosen time
  (VM: Aria latency and IOPS; host: its worst HBA; LUN: its storage group then, PowerFlex or NetApp volume);
- **Who was hurting it**: the "who is hurting it" check (docs/contention.md) for the 3 hours ending then
  (VMs, and PowerMax LUNs by their storage group then);
- **Open at that time**: incidents open then whose members touch the path (docs/incidents.md), and
  maintenance windows that covered it (docs/triage.md);
- **Changes in the 24 h before**: the change history on the path (docs/changes.md), and how many came after;
- **What this view cannot show**: fields kept only as current values, and builds where a source was not compared.

The link is shareable: `/vms/<vc>/<name>?at=2026-12-08T03:12:00+02:00` (also `/hosts/...`, `/luns/<naa>`).

## How the past is rebuilt

The change table (docs/changes.md) is written for people: free text, grouped rows, at most 500 rows per kind
and build. It cannot be undone exactly. So each topology build also keeps a small per-object history next to
it, in the same `topology.db`:

    obj_history (ref, until, since, state)      -- state: JSON {field: old value}
    obj_history_gaps (until, since, what)

When a build finds that a field of a VM, host or LUN differs from the previous build, it stores the **old**
value of each changed field (a reverse delta), with the two build times. The state at time T is today's state
with every delta recorded after T undone, newest first (`topology.ReverseApply`). An object added after T gets
`{exists: no}` (it did not exist then); a removed one keeps its whole last state. Unchanged objects cost nothing.

Fields kept per object:

| Object | Fields |
| --- | --- |
| VM | ESXi host, cluster, datastores, datastore LUNs, RDMs, LUNs its host did not see, fabrics in use |
| ESXi host | cluster, HBAs, number of LUNs it sees; per HBA: switch and port it is logged in to with the port state (or "not logged in"), UCS domain and FI, active zones, the array ports zoned to it |
| LUN | array and device (PowerMax device, NetApp cluster/SVM/volume/LUN, PowerFlex volume), size, storage groups, mapped SDCs, datastores, hosts that see it (count and list), RDM count |

Everything else on the live pages (multipath policy and path counts, datastore free space, HBA firmware,
optics, allocation) is shown as today's value only and the page says so; version and size changes are in
What changed.

Honest by design:

- A field is compared only when its source answered in **both** builds: a switch that did not report is not
  "every HBA logged out", a missing vCenter export is not "its VMs were deleted". Such a build is recorded in
  `obj_history_gaps` and listed under "What this view cannot show".
- A change is known to have happened between two builds. When T falls between them, the field shows **≈**:
  "changed between 02:30 and 04:30; at this time it may already have been the newer value".
- A time before the oldest kept history (`obj_history_from`: the first build that kept it, at most 90 days
  back) says so, and the path shown is the oldest known.
- A switch port spelled another way by an older release (`fc01/01`) is the same port.

## Cost

- Build: only objects whose rows differ between the two builds are read in full. The candidates come from
  comparisons in SQLite (EXCEPT, or joins on unique keys for the 83k LUNs and 57k PowerMax devices), as the
  change differ does. About 1 to 1.5 s per build at site scale on a busy 4-core test box (TestTimeMachineAtScale),
  next to a ~27 s build.
- Size: one row per changed object per build, typically a few hundred bytes. At most 20,000 objects per build
  (more is a gap row) and 400,000 rows in all (oldest builds go first); 90 days, as the change table.
- Read: a VM at T is about 10 to 30 indexed queries (the VM, its host then, up to 24 LUNs): 1 to 25 ms at
  site scale, 5 to 110 ms on the demo estate with latency and "who was hurting it". The path part is cached per
  snapshot and minute.

## API and MCP

    GET /api/timemachine/{vm|host}/{vcenter}/{name}?at=RFC3339
    GET /api/timemachine/lun/{naa}?at=RFC3339

`at` takes RFC 3339 or Unix seconds; a time in the future is a 400. The answer has `Sections` (objects with
`Fields`: Field, Then, Now, Changed, Unsure), `BeforeHistory`, `HistoryFrom`, `Gaps`, `NotKept`,
`ChangesBefore` (24 h), `ChangesAfter`, `Incidents`, `Maintenance`, `Latency` and `Diagnosis`.

MCP / Ask SANset: the `as_of` tool (vm, host or naa, and at).

## Demo

The demo history (internal/demo/history.go) gives `sql-prd-03` a story: its host's fabric A HBA logged out
30 hours ago and came back two hours later, and one of its LUNs moved into `SG_SQL_PRD` from
`SG_SQL_STAGE` 10 hours ago. Open the VM and pick a time 29 hours ago: the HBA shows "not logged in" (≈, between
the two builds) and the storage group differs; 20 hours ago only the group differs.
The browser demo moves the history's times to now with the rest of the snapshot (demo.Rebase).

## Assumptions

- The per-object history starts with the first build of a release that has it; nothing before is invented.
- Latency for a LUN uses today's mapping to its storage object, except a PowerMax storage group that changed,
  which uses the group it was in then.

Code: `internal/topology/timemachine.go` (record), `timemachine_read.go` (rebuild),
`internal/api/timemachine.go` (endpoint), `web/src/components/TimeMachine.tsx` (past view).
Tests: `TestReverseApply`, `TestDeltaScope`, `TestTimeMachineBuilds`, `TestTimeMachineAtScale` (topology),
`TestTimeMachineDemo`, `TestParseAt` (api), `web/test/timemachine.test.ts`.

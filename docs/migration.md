# Migration wave tracker

Arrays > **Migrations** (`/migrations`, also under Plan), one migration at `/migrations/{id}`. API
`GET|POST /api/migrations`, `GET|DELETE /api/migrations/{id}`, `GET /api/migrations/{id}/csv`; MCP tool
`migration_status`. Research idea N2 (docs/research/2026-12-10-ideas.md, section F). No model.

## A migration

A name, one or more **old** arrays and one or more **new** arrays (any platform), and the time it was saved: the
start. Saved in SANset's own state, never on a source: `migrations.json` next to the settings overlay, or the
ConfigMap `<release>-migrations` in a cluster (shared by every api replica, as saved plans). Up to 50; anyone
signed in can add or delete one (it only changes SANset's own list).

POST body: `{"Name": "...", "Old": [{"Platform": "powermax", "Name": "000197901300"}], "New": [...], "Note": "..."}`.
Every array must be in the topology; an array cannot be both old and new.

## The VMs and PVs

A VM belongs to the migration when it had a datastore or RDM device on an old array at the start or at any
topology build since (per-object history, docs/time-machine.md), or has one now. Its state now:

| State | Meaning |
| --- | --- |
| Still on old | every device it uses that is on a migration array is on an old one |
| Moved | it uses devices on the new arrays and none on the old |
| Split | devices on both (a datastore moved, an RDM left behind, or a disk on each) |
| Gone | deleted, or moved to an array outside the migration |

The move time is the topology build that first saw it off the old arrays (with the build before it, so the move
happened between the two). Devices map to arrays by NAA; devices removed since are found from their history.
OpenShift PVs are shown as they are now (no PV history): on old, or on new.

Counts are given per vCenter cluster or OpenShift cluster with its owner (owner rules), and progress over time is
one point per day from the start (at most 90), replayed from the history.

## After each move

**Paths**: for every moved or split VM, its host's paths to its devices on the new arrays (docs/multipath.md):
devices its host does not see, dead paths, fewest paths to one device (under 2 is a warning), and the fabrics on
which the host's HBAs are zoned and logged in with a new array port (one fabric only: warning; none: bad).

**Latency**: write latency of the same VM (`sanset_vm_write_latency_ms`, Aria) in the same hours of the week, before
and after. After = from the move (or the last 24 h, the later start) to now, at least 2 hours; before = the same
window shifted back whole weeks so it ends before the move. Median and p95 of 15-minute samples. **Slower after**:
median or p95 at least 1.5x before and at least 1 ms (median) or 2 ms (p95) worse. For the slowest 20 the
layer at fault is named from the latency budget (docs/latency-budget.md).

## Cost

One history read per migration (VMs touching the old and new devices, with their deltas), one path read for the
moved VMs, and one metric range read per vCenter, week shift and 100 VMs. Cached 10 minutes per snapshot and
migration; paging, filters and sorting are done on the cached rows. CSV: every row (up to 100,000).

## Demo

"Web farm to the new PowerMax": old PowerMax `000197901300`, new = the array of the first WEB-PROD cluster.
Created 5 days ago; wave 1 moved 4 days ago, wave 2 two days ago, 35% still on old, one VM split (an RDM left on
old). One wave-2 VM landed on a busy group and is 3 ms slower after the move, layer "array"; its paths are fine.

## Assumptions

- Write latency only (Aria gives it for every VM); read latency would double the reads for little gain.
- Same hours of the week, not a fixed hour: VM load follows the week, and a week back is the closest like-for-like.
- With no per-object history (an old topology), "moved" means on the new arrays now and there is no progress line.
- History that starts after the migration was created misses VMs that moved before it: the page says so.

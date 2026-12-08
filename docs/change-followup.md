# Change follow-up, plan gaps and quiet windows

Built on **Check a change** (docs/ai.md section 3) and **What changed**
(docs/changes.md). Everything here is SANset code reading the topology
snapshot, its change history and the metrics database. A model, when set up,
only splits the plan text into steps when the plan is checked or saved; no
verdict comes from it, and without a model all of it works the same.

## Plan gaps (on every check)

After the per-step verdicts, SANset looks for what is missing **between** the steps:

| Gap | How SANset finds it |
| --- | --- |
| Fabric A step, then a fabric B step, with no wait | Consecutive outage steps on different fabrics (switch, port, fabric, FI side), and no line between them (or in either step) that says wait, verify, check, confirm, FLOGI, paths up |
| No rollback | No line says rollback, back out, revert or fall back |
| PowerFlex SDS step while its domain rebuilds | The SDS's protection domain has degraded or rebuilding capacity, or is not Active, in the hourly inventory: Stop |
| Two SDSs of one protection domain | In one step, or in two steps with no wait between them: Stop |
| Another saved plan in an overlapping window | Saved plans whose window overlaps and that work on the same switch, array, host, cluster or PowerFlex system (needs a window: when saving, or `from`/`to` on the check) |
| Firmware on a switch carrying the only path | The maintenance-impact answer for that switch: hosts whose VMs lose every path |

## Quiet windows

For the storage groups (named, or of the LUNs named) and switches (named, of
the ports named, or all of a fabric) a plan touches, SANset reads 4 weeks of
hourly load in one range query per kind (`sanset_powermax_storage_group_host_ios`
for at most 20 groups; `avg by (instance)` of `sanset_mds_port_utilization_ratio`
for at most 12 switches), folds it into the 168 hours of a week, normalises
each kind to its busiest hour and suggests the 3 quietest 2-4 h windows of the
next 7 days, at least 6 h apart: "Quietest: Tue 02:00-05:00 (load 18% of peak)".
Hours are the api pod's local time (set `TZ` on the pod).

## Saving a plan and following it up

On the check result, **Follow it up**: ticket ID, window start and end (at most
7 days). SANset checks the plan again and saves the text, the window and the
parsed steps. Saved plans are one JSON document shared by the api replicas:
the ConfigMap `<release>-plans` (key `plans.json`; the api's Role may get and
update it), or `plans.json` next to the Settings overlay file outside
Kubernetes. At most 300 plans, kept 120 days after their window. Anyone who can
use SANset may save and delete plans (logged with the user).

The **Follow up** tab lists saved plans with their window and status
(scheduled, in window, ended) and, once the window ended, the result in one
line. Opening one (or `verify_change` with the ticket) compares each step with
the change history of the window (window end + 90 min, as a change shows at the
next topology build) and the topology now:

| Step | Verdict |
| --- | --- |
| Storage group move or add ("Move 12 devices 00A30-00A3B from SG_FIN_01 to SG_FIN_02") | Per device, its storage groups now: done, **partly** ("11 of 12 LUNs moved; 00A3F still in SG_FIN_01") or not done. Without a device list: the LUNs the history shows added to (removed from) the group vs the count the step gives |
| LUN removal (NAAs) | Hosts that still see each LUN |
| Zoning | Zone changes in the window on the step's hosts, switches or fabric |
| Anything else (reboot, SFP, firmware) | Changes in the window on its objects: done; else **no trace** (a reboot shorter than one hourly build leaves none) |
| PowerFlex SDS steps | Not checked: the history has no SDS changes |

Lines that start with rollback / back out are not steps to have happened.

**Unplanned changes**: changes in the window on the same objects, their
fabrics (from the switches and host HBAs named) or arrays (from the storage
groups and array ports named) that no step accounts for, e.g. a zone created
on fabric A that the ticket does not name.

**Regressions**: problems that appeared in the window on those objects
(single path, logged-out HBA, ...), hosts the plan names that have a problem
now, and write latency of the storage groups named, 2 h after vs 2 h before the
window (off when 1.5x and 0.5 ms worse; from 30 min after the window).

API: `GET /api/plans`, `POST /api/plans {Text, Ticket, From, To}`,
`GET /api/plans/{id-or-ticket}` (the report), `DELETE /api/plans/{id}`,
`POST /api/plan/check {Text, From?, To?}` (Gaps, Quiet). MCP: `check_change`
(gaps and quiet windows; optional `from`, `to`), `verify_change` (`ticket`;
empty lists the saved plans).

Demo: CHG0012377 moved 11 of 12 FIN devices seven hours ago (1FA3F stays in
SG_FIN_01), with an unplanned zone on fabric A; CHG0012420 (NX-OS on
mds-a-03 then mds-b-03, two SDSs of pflex-dc1 PD-A, no rollback) shows every
gap, and overlaps CHG0012433 on mds-a-03.

## Assumptions to check on site

- PowerMax device IDs in tickets are 5 hex digits ("00A3F"), ranges written `00A30-00A3B`.
- Storage group names in tickets are written as in Unisphere (case does not matter).
- `protectionDomainState` "Active" means healthy; pool degraded / rebuild bytes come from the hourly inventory.
- The api pods' time zone is the site's, for the hour-of-week profile and the labels.
- Saved plans fit in one ConfigMap (1 MB): past 900 KB the oldest plans are dropped (plans are usually 1-2 KB).

# kuparashit API: downloads, required or optional (sweep 2026-12-10)

| Download | Needed? | If it fails |
|---|---|---|
| `esx` (hosts, HBA WWPNs, paths) | required | nothing is written, last files kept |
| `vm` | required | same |
| `ds` (datastores, NAA, size) | optional for the cycle | hosts and VMs are still written; every vCenter file keeps its last datastores, said once an hour as `ds_unavailable` (a first sync with no files still fails) |

Waiting: the wait for the first byte is the cycle deadline (60% of the interval), not a fixed 5 minutes, because
the export is built before it is sent. A call that timed out waiting is not sent again in the same cycle (it
would start the same build twice). A body that stops for 2 minutes is a cut answer and is read again (GET).
Not resumable: a download is read whole each cycle (304 Not Modified when the server gives validators).

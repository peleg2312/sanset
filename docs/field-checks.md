# Site assumptions checked on the Sources page

SANset reads dozens of vendor field, key and label names that were written from documentation and could not be
checked before the site: Aria stat keys, Unisphere attributes and metrics, MDS NX-API keys, kuparashit export keys,
PowerFlex statistics, UCS attributes, OpenShift PV fields, VAST and ONTAP REST fields, Harvest metrics and labels.
`sanset probe` checks them once by hand. This feature checks them all the time and says what a missing one breaks.

## One list

The expected fields are the probe's list (`internal/probe/fields.go`, plus VAST and ONTAP REST in
`internal/probe/fieldpages.go`, and `probe.HarvestMetrics` for Harvest). A field can list several spellings
(`effective_wwn | wwn`): the readers take the first one there, and so does the check. Each field names the pages it
fills (`probe.PagesOf`). The main pages are the VM page, Hosts and VMs, the LUN list, the device page, the SAN path
and search.

## How it is checked (no extra calls)

Every source cycle runs with a field watch on its context (`internal/collector/fieldwatch.go`, with the drift
sentinel of [drift.md](drift.md)). It looks only at answers the cycle reads anyway:

- each kind of call is checked about once an hour (`collector.drift_every`); in other cycles the client does not
  even copy the answer for it;
- at most the first 1 MiB of an answer is read: the keys are in the first objects;
- a field's state comes from all answers of its call in that cycle: **found**, **empty** (the key comes, its values
  are always empty), **missing**, or **not checked** (its call was not made: hourly inventory not due yet, or a
  call this version does not have, such as PowerFlex 5.x metrics on 4.x);
- a cut answer or a failed cycle never makes a field missing; a field not asked keeps its last state;
- MDS commands match exactly (`show interface` is not `show interface counters`);
- the states are kept in `inventory_dir/fields/` across restarts.

Each checked field is exported as `sanset_source_field_found{source,instance,field,used}`: 1 found, 0.5 always
empty, 0 missing. `used` is the spelling the answers carry when the field has several.

Harvest (NetApp through Harvest) is checked by the API on the metrics store: per cluster, one
`limitk(1, last_over_time(<metric>[2h])) by (cluster)` per metric SANset reads, and the labels of that series
(cached 5 minutes). A metric is missing only when its family is there (`lun_labels` present, `lun_queue_full` not);
a cluster with no `<family>_labels` at all (no LUNs, no namespaces) is not checked for that family.
`lun_serial_labels` is not needed when `lun_labels` carries `serial_hex`.

## Where it shows

- Sources page: under each source "fields: 41 found, 2 missing (x, y): pages affected: ...", and a **Site
  assumptions** section listing the sources with a missing, always-empty or differently spelled field, with what each
  missing field empties and where the assumption is written down.
- `GET /api/sources/fields` (all sources: counts, line, missing and differently spelled fields);
  `?source=unisphere&instance=unis03` or `?all=1` adds every field.
- MCP tool `source_fields`.
- Home Problems: one entry per missing field a main page needs ("Unisphere answers lack StorageGroup
  WriteResponseTime: VM page, Device page empty"), over the instances that miss it.

What to do: run `sanset probe -source <name>` against it and read its field table, check the release, fix the
parser or the field list.

## Not covered

- vCenter: it is read through govmomi with property paths asked by name; a property the server does not know is an
  error of the call (shown as a source error), not a quiet gap. `sanset probe` covers it.
- kuparashit export files read from a folder (not through the kuparashit API) are not seen by the watch.

## Assumptions

- Keys sit in the first 1 MiB of an answer (true for lists of like objects).
- The page each field fills is a rule table (`pageRules`), written from the docs; a field with no rule names no page.
- Harvest families without a `_labels` anchor (qos_detail, fcp, headroom, node, wafl) count as present when any of
  their metrics has series on the cluster.

## Demo and simulator

Demo: `unis03` misses FEPort `PercentBusy` (as in the drift demo) and the guessed ransomware field names; MDS switches
send `speed`, not `oper_speed`. The demo Harvest data lacks a few minor metrics (`lun_queue_full` on ntap-02,
`namespace_size` on the OpenShift clusters), which show too.
sansim: `-fault drop-field` takes `WriteResponseTime` out of `unisphere-1`'s StorageGroup answers: a missing field on
the VM page, so it is also a Problem on Home.

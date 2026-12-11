# Latency budget: which layer owns a VM's latency

A slow VM's latency is split into layers, each from its own measurement, and SANset names the layer that
holds most of it: "Layer at fault: array (4.1 of 5.3 ms)". It is shown:

- on every VM page, under the disk chart, as **Where the latency comes from**: stacked columns over the
  chosen range (1 hour to 7 days), writes or reads (default: the slower), the owner over the range, the last
  5 minutes and the slowest step;
- in **Why is it slow**, under the "Where the time goes" bar, as one line;
- in **Ask SANset** answers about a slow VM, with or without a model;
- on **incident pages**, from the incident's sample VMs.

Code: `internal/api/latency_budget.go` (the formula), `internal/api/latency_budget_api.go` (history, incidents),
`web/src/components/LatencyBudget.tsx`.

## The layers

| Layer | Measured by | Source | When it is "not measured" |
|---|---|---|---|
| ESXi host (kernel and queue) | KAVG on the VM's LUNs, the highest of them (KAVG holds QAVG, the wait for a device queue slot); QAVG alone when KAVG is missing | Aria `disk:<naa>|kernelLatency_average` / `queueLatency_average`, or the vCenter source's `disk.kernelLatency.average` / `disk.queueLatency.average` (`sanset_esx_lun_kernel_latency_ms`, `sanset_esx_lun_queue_latency_ms`) | Aria's host disk instance metrics are off (Aria's default policy) and no vCenter source reads the host |
| Path (HBA, FI, fabric) | SAN Analytics exchange completion time minus data access latency (ECT - DAL) of the VM's flows, the highest flow set | MDS `sanset_mds_flow_*_time_us_total`, `*_dal_us_total`, `*_ios_total` | the switches on the VM's paths have no `feature analytics` |
| Array service time | the array's own response time for the VM's slowest storage object (PowerMax device, else its storage group; NetApp LUN via Harvest `lun_avg_*_latency`; PowerFlex volume); or the switches' DAL on the VM's flows when that is higher | Unisphere, Harvest, PowerFlex gateway, MDS | no array number for the VM's devices (an array SANset does not read, or the first minutes after a start) |
| Unexplained | the VM's latency minus every measured layer | | never: it is what is left |

The VM's latency is Aria's (`sanset_vm_write_latency_ms` / `sanset_vm_read_latency_ms`), as everywhere else.

## The formula (one for every view)

`splitLayers` is the only implementation. The diagnosis bar (`budget` in `diagnose_where.go`), the history
endpoint, Ask and incidents all call it. For one moment, with T the VM's latency:

1. **Array** = min(A, T), where A = max(the array's response time, DAL on the VM's flows). DAL (time until the
   array's first answer) is a lower bound of the array's time, so the higher of the two is the better
   measure: a storage group's average hides the VM's few slow devices (`pmax-few-devices`).
2. **Path** = min(ECT - DAL, T - array).
3. **Host** = min(KAVG, T - array - path).
4. **Unexplained** = T - array - path - host.
5. **Owner** = the layer with the most ms, unexplained included. When unexplained is the largest, the line
   says "Layer at fault: not measured (9.2 of 10.4 ms unexplained; largest measured: array 0.8 ms)" and
   SANset does not guess which unmeasured layer it is: the verdict above it (cause code, evidence) says that.

A layer with no number is `null` ("not measured"), never 0. A measured number above what is left of the VM's
latency is cut to it (`Trimmed` says by how much): the sources average differently (Aria 5-minute VM average,
Unisphere 5-minute interval, Harvest 1-minute, SAN Analytics over 10 minutes), so the parts can add up to a
little more than the VM's own number. The array is taken first because it is the most direct measure.

What unexplained can hold is said in its source text: always the guest and vSCSI layer (never measured on its
own: Aria's VM latency is what the VM sees at its virtual disk); the HBA, the FI and the link to the switch even
when SAN Analytics is on (the switch starts timing at its own port); and every layer with no number.

In the diagnosis bar the parts are the same, with the array part split further by the array's own numbers
(ONTAP delay centers; PowerMax SRDF/S, SRDF/A pacing, host I/O limit, read hits and misses), and the cause's
part in red. A host or fabric cause marks its measured layer, and the unexplained part too when that is
larger. The ranking's "share" (`shareOf`, docs/diagnosis.md step 4) counts the unexplained part as "explains up
to" for host and fabric causes (as the old "VM minus array" host part did), and array causes get the array layer
above, DAL included. Every demo verdict and the accuracy scorer's cases are unchanged.

## History

`GET /api/vms/{vc}/{name}/budget?range=6h&kind=write|read` (MCP `latency_budget`). Steps of range/144, at
least 5 minutes. Reads, all from VictoriaMetrics, in parallel:

- the VM's write and read latency (2 queries),
- each of at most 6 devices' array latency, write and read (2 queries each, 4 when a PowerMax device has no
  numbers of its own and its storage group stands in),
- per distinct set of flow ends (initiators x array ports, from the fabric logins), the 6 SAN Analytics
  counters as rates over max(step, 10 min),
- KAVG and QAVG on the VM's LUNs on its host now (2 queries).

No source is called. Each step is split by the formula; `Owner` and `Text` are over the range's means, `Now`
is the last step, `Worst` the slowest. The answer says, in `Notes`, which layers are not measured and why.

## Incidents

`GET /api/incidents/{id}/layers` reads the cached diagnoses of up to 3 of the incident's sample VMs and
returns the split of the slowest slow one: "Layer at fault: array (4.1 of 5.3 ms) on vc01/ora-prod-db71
(2 of 3 slow sample VMs agree)". None slow: says so. The incident page asks for it in its own request, so the
page shows first. The MCP `incident` tool returns it as `LayerAtFault`.

## Ask SANset

The keyword router's slow-VM answer (`explainPlain`) adds the diagnosis's `Layers.Text` after the verdict. With
a model, `diagnose_vm` returns `Layers` (every number, the owner and the text) and the system prompt asks the
model to name the layer with those numbers; the guardrails' number check finds them in the tool result. No
"explain" button: the line is data.

## Demo

Every demo diagnosis case's largest layer matches its cause family (`TestDemoLatencyBudget`): array causes
own the array layer; fabric causes the path layer where SAN Analytics sees it (`fab-crc`, `fab-overload`,
`fab-between`, `fab-noisy-neighbour`), else unexplained, whose text then names the HBA and FI; host causes the
host layer where KAVG shows it (`host-lun-qdepth`), else unexplained; `fab-slow-drain-array` may own the array
layer (an array's latency counts the wait for write data held at its own slow port); `host-queue-full` sits on
the host side (refused commands wait in ESXi, not in the array's service time).

## Assumptions

- Aria metric keys `disk:<naa>|kernelLatency_average`, `queueLatency_average` (host, per device instance): the
  vSphere counters `disk.kernelLatency.average` and `disk.queueLatency.average` exist (vSphere API); their Aria
  key names follow Aria's `<group>|<counter>_average` pattern and are already in the Aria collector and in the
  probe's field check (docs/vendor/aria.md), still "to confirm on site". The vCenter source reads the vSphere
  counters directly. No new field or call was added.
- KAVG and DAVG mix reads and writes; the split uses KAVG against the VM's write (or read) latency. Queue time
  is rarely op-specific, so this is close; DAVG is not used for the path (array write response against a mixed
  DAVG would be wrong when reads are cache hits).
- KAVG is that of the VM's host now; after a vMotion the history shows the new host's KAVG for the same LUNs.
- Several devices: the slowest storage object and the slowest flow set count, as in the diagnosis.

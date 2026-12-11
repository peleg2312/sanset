# Incidents

Problems that start close together on one part of the SAN become **one incident**: one row on the
Incidents page, one card line on Home, one Grafana alert, one run of the investigation agent.
Code: `internal/incidents` (grouping, store, webhook parsing, series), `internal/api/incidents.go`
(signals, element mapping, endpoints), `internal/topology/elements.go` (path index).

## Signals

| Source | What | Key |
| --- | --- | --- |
| `rootcause` | each root cause on Home (busy FE directors, write pending, SRDF/S, slow groups, PowerFlex pool, ONTAP aggregate, slow-drain or busy host ports, host side) | `rc:<cause key>` |
| `offnormal` | a storage group, PowerFlex or NetApp volume far off its normal that no root cause covers, nor sits under a cause's director, array, pool or aggregate (worst 100); new ones count from their second cycle in a row | `off:<element>` |
| `check` | a setup-check finding (crit or warn) first seen in the last 2 hours; findings from SANset's first build are the estate as found and never count | `check:<id>:<object>` |
| `stale` | a source past its staleness limit (docs/freshness.md); about the arrays, systems, switch or vCenters it covers | `stale:<type>/<name>` |
| `grafana` | an alert from Grafana's webhook contact point, mapped to an object by its labels | `grafana:<fingerprint>` |

SANset's own sources are read in full each cycle: a signal missing from a source that was read has ended.
A source that could not be read (metrics down) keeps its signals as they were. Grafana alerts end when
Grafana sends them resolved, or 6 hours after they were last sent.

## Elements and grouping

Every signal names one **element** and carries every element on its path, from the topology snapshot:
`vm:vc/name`, `host:vc/name`, `cluster:vc/cluster`, `lun:naa`, `ds:vc/name`, `sg:array/sg`,
`director:array/FA-1D`, `array:id`, `port:switch/port`, `switch:name`, `fabric:A`, `fi:domain/A`,
`pfvol`, `pfpool`, `pfsystem`, `navol`, `aggr`, `ontap`, `pv:cluster/name`, `ocp:cluster`, `vcenter:name`,
`source:type/name`. Specific to broad: VM, PV (0); device, datastore (1); host, port, storage group,
volume (2); director, RDF group, ESXi cluster, pool, aggregate (3); array, switch, FI, PowerFlex system,
ONTAP cluster, OpenShift cluster (4); fabric, vCenter, source (5).

A new signal joins an open incident when (deterministic, no model):

- it starts within **15 minutes** of the incident's newest member (start gap),
- the incident started at most **90 minutes** before it (merge cutoff, as Dynatrace does), and
- they share a path element that relates them: one of level 3 or below (same host, port, storage
  group, director, pool, ESXi cluster), or one that the signal or a member is directly about (a VM
  alert joins "busy FE directors on array X" through the array; a stale Unisphere joins it through
  the arrays it covers). Sharing only a switch or a fabric with 400 hosts is not enough, and a whole
  fabric or vCenter relates nothing even when a signal is about it (a stale Aria is its own incident).

Of several candidates the one whose shared element stays most specific wins, then the oldest.
The incident is named after the **lowest element all members share**: the lowest element above every
member's own element (two host-side causes in one cluster: the cluster), else the lowest shared
element no more specific than any member's own (a VM alert and a director cause: the array).
It closes 10 minutes after its last member ended; a signal that comes back within 15 minutes is the
same signal and reopens it (later, it is a new problem and is placed afresh, once). Closed incidents
are kept 30 days (500 at most, open ones always); an incident keeps its newest 60 member signals
(older ended ones are counted, not kept). An incident closed for more than 15 minutes keeps only each
member's element, not its path (the path only groups). The stored document stays under 512 KiB
(a ConfigMap holds 1 MiB, and Helm's release Secret keeps a copy of it with the chart): past it the
oldest closed incidents go.

A Grafana alert whose labels name nothing SANset knows yet (no snapshot on a fresh install or new pod,
an array not yet read) is filed under `alert:<alertname>`. Each cycle maps such alerts again by the
labels they came with (and a resend from Grafana does the same); once they map, they leave that
incident and join the one where they belong. An incident left empty goes away.

**Blast radius**: the VMs, ESXi hosts and OpenShift PVs the incident's signals affect: the union over
its members of each member's own subjects (`affectedOf`). A subject named for context does not count every
VM on it: busy FE directors and cache write pending hit the VMs on the slow storage groups under them
(`Signal.Affects`), and a whole array is dropped when the signal also names its directors, groups or SRDF
group. What runs through the incident's element is shown apart as **reachable** (`Blast.ReachVMs`,
`ReachHosts`) when it is more: "affected 227 VMs (of 2,270 reachable)". Members about a stale source hit
nothing: they count apart (`Blast.StaleVMs`, "numbers old for 7,450 VMs"). An incident with no member
left counts its element. Sort `impact` (Investigations' first pick) is critical first, then VMs affected.

**Array-side switch ports**: the element index follows the fabric login (FLOGI) of each switch port where an
array target logs in (PowerMax FE port, ONTAP FC LIF) to the zones that hold that target, the hosts whose HBAs
are in them, and their VMs that use a device on that array (`Elements.addTargetPorts`). Slow drain on
`mds-a-03 fc9/13` then has the VMs behind `PowerMax 000197900745 FA-3D:4` as its blast radius, not
"nothing mapped", and the incident page names what is attached (`IncidentDetail.Attached`, linked to the
port or LIF page). Before, only host-facing ports were on any VM's path.

Later-round rules: an off-normal signal already in an incident stays while it is off normal, even when it
falls below the worst 100. A root cause on an array whose Unisphere is late says "as of HH:MM <zone>" in
its detail. While NetApp site labels are not read yet (pod just started), NetApp keys would change to
`cluster@site` a minute later: root causes and off-normal signals are then left out (they keep their state).
Times in text carry the site's zone (`MST` abbreviation); incident IDs are UTC.

**IDs** are stable and readable: `INC-<start UTC yyyymmdd-hhmm>-<4 hex of the first signal's key>`.

**Titles**: SANset's own title is the leading member's (an active root cause first). Of equal weight, the cause highest on the SAN path leads (the busy director before the storage group that suffers from it). With a model
gateway (api.ai) the replica that computes asks for a title of at most 8 words once per open incident;
the page shows it with SANset's own title next to it. Everything else (grouping, element, numbers) is
SANset's. Without a model nothing changes but the title.

## Where the state lives (and why)

One document (gzipped JSON, base64) in a **Store**: in Kubernetes the ConfigMap `<release>-incidents`
(the api's Role may get and update that one name), else a file (`api.incidents.file`, default
`<snapshot_dir>/incidents.state`), and memory in the browser demo.

- Every write is versioned (resourceVersion): read, change, write; a conflict rereads and retries.
- One api replica computes SANset's signals at a time: a 5-minute lease kept in the document itself
  (`Owner`, `OwnerUntil`), renewed each 2-minute cycle. A pod that stops (rolling upgrade) gives the
  lease up, so another takes over within 30 s; one that dies takes over after the lease runs out.
- Grafana's webhook lands on any replica; that replica adds the alerts with the same versioned write,
  so alerts need no hop to the computing replica or the collector.
- Every replica reads the document (30 s cache) for the page, the MCP tools and `/metrics`.

Why not the alternatives: the topology snapshot is built hourly (too slow for alerts) and by the
collector, which has neither Home's root causes nor the webhook; VictoriaMetrics series alone cannot
hold member signals, titles and history in a way that reads back cheaply. A ConfigMap needs nothing new
to run, survives restarts and upgrades (`helm.sh/resource-policy: keep`), and a bad day's few hundred
incidents stay far under its 1 MiB.

## API, MCP, UI, series

- `GET /api/incidents?state=open|closed|all&since=24h&q=&limit=&offset=&sort=` open first, then newest;
  `sort` start, minutes, blast, signals, title, where (`-` for descending) or impact (critical, then VMs affected).
- `GET /api/incidents/{id}` one incident with members, blast radius samples and the element's path.
- `POST /api/alerts/grafana` Grafana's webhook contact point (JSON as Grafana sends it). Token:
  `Authorization: Bearer <token>` or basic auth with the token as password; token file
  `api.incidents.webhook_token_file` (one token per line; Helm `api.incidents.webhookTokenKey`).
  The scheme is case-insensitive; a bare token in the header works too. Not behind sign-in.
  Answers `{"accepted", "mapped", "skipped"}`. Alert times are stored in UTC whatever offset Grafana sends.
- MCP: `list_incidents`, `incident` (read-only); past incidents, close-outs and notes: `similar_incidents`, `object_notes` (docs/memory.md).
- UI: Incidents page (`/incidents`), one incident (`/incidents/<id>`), a card on Home.
- `/metrics` of every api replica (open, no sign-in, for vmagent). With sign-in on it names nothing:
  `sanset_incidents_open`, `sanset_incident_open{incident,kind,severity}` and the blast radius as counts,
  `sanset_incident_vms{incident}`, `sanset_incident_hosts{incident}` (names: `/api/incidents/{id}`, signed in).
  With sign-in off it also names the element (`sanset_incident_open{...,element,...}`) and lists the blast radius,
  `sanset_incident_vm{incident,vc,vm}`, `sanset_incident_host{incident,vc,host}` (20,000 lines in all, built once
  per snapshot and set of open incidents). At most 500 open incidents get series. Grafana pack rules
  `SansetIncidentCritical` and `SansetIncident`; contact point and muting: docs/grafana.md.

Go API for the investigation agent (runs once per incident): `(*api.Server).IncidentList(ctx)` and
`(*api.Server).Incident(ctx, id)`; or `incidents.Engine.Get(ctx)` on the same Store. Pick incidents by
`ID` (stable) and `Updated`.

## Config

```yaml
api:
  incidents:
    disabled: false
    configmap: sanset-incidents        # the chart sets it; empty: file
    namespace: ""                      # default: the pod's
    file: /data/api/incidents.state    # without configmap
    webhook_token_file: /etc/sanset/secrets/grafana-webhook-token
```

Demo: the browser demo replays a made-up week (unis02 quiet with a director alert, a VM and its host,
a PowerFlex rebuild) and a firing alert on ora-prod-db71, then groups the demo's live root causes.
`sansim -day bad -alerts http://127.0.0.1:18100/api/alerts/grafana` posts a bad day's alerts every 5 minutes.

## Assumptions to check on site

- Label names on the site's Grafana alerts: SANset maps `vm`, `vc`, `host`, `esxi_host`, `naa`, `device`,
  `array`, `sg`, `storage_group`, `director`, `switch`, `instance`, `port`, `system`, `pool`, `volume`,
  `cluster`, `svm`, `aggr`, `pv`, `ocp_cluster`, `datastore`, `fabric`. Others land on `alert:<alertname>`.
- Grafana's repeat interval for those alerts is 4 h or less (6 h without a resend ends the alert).
- `first_seen` of check findings is RFC 3339 (it is today); a first build marks every finding as the baseline.
- The apiserver allows a ~100 KB ConfigMap update every 2 minutes (k3s embedded etcd: yes).

## One storage system per signal (2026-12-11 SAN admin review)

- A signal about a NetApp aggregate, PowerFlex pool or PowerMax object keeps only its own system's storage
  elements (`storageSystem` in internal/api/incidents.go). The path of an aggregate used by a few VMs is
  everything those VMs share, PowerMax array of their other datastores included: 18 slow NetApp volumes on
  18 aggregates had joined a PowerMax SRDF incident through it, and PowerFlex pools joined busy PowerMax directors.
- Root-cause signals of an aggregate or a PowerFlex pool name only the aggregate or pool as subject, no longer the
  cluster or system: 26 slow volumes on 26 aggregates of ntap-01 had become one incident titled after aggr1_01.
  A cluster-wide signal (takeover) still joins them: the cluster is on their path.
- One slow volume on an aggregate is named as the volume ("NetApp ntap-01 volume vol_x (aggregate aggr1_03)"),
  as a lone slow PowerMax storage group is; several read "N slow volumes on aggregate X". Home opens the volume or
  aggregate page.
- Port-normal incident titles keep the switch name's case (`mds-a-06 fc2/42`, not `Mds-a-06`).

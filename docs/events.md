# Events from syslog

SANset has metrics and topology but no event stream. Syslog fills that gap:
ESXi (vmkernel, vobd), MDS, UCS fabric interconnects and PowerFlex **push** it,
so it adds no load to any source. Off by default.

What you get:

- **Per device, host and path** (ESXi): QUEUE FULL / BUSY from the array, other
  failed commands (aborts, sense data), dead paths, redundancy lost, APD, PDL,
  lost access to a datastore. Per-path error data no other source gives.
- **Per switch and FI port**: port-monitor trips (`%PMON`, portguard
  error-disable), link failures, credit loss, FPIN, zone changes, ports down.
- **New log patterns since yesterday**: templates (Drain) new in the last 24 h
  or 5x their usual rate over the 7 days before, at most 20.
- Where it shows: **Events** page (left menu), "From syslog" cards on the LUN,
  host and switch pages, Congestion and What changed; the VM diagnosis step
  "ESXi log (syslog)" with two causes; Home's morning brief "From the logs";
  MCP tools `events` and `new_log_patterns`.

FPIN notices the PowerMax arrays themselves logged (Unisphere 10.5 REST) are read by the collector,
not from syslog, and show on this page and in `events` as `ArrayFPIN` even when syslog is off
(docs/powermax-105.md).

## Why VictoriaLogs

One more single binary from the VictoriaMetrics team (same operations, same air-gap
image story). It takes RFC 3164 and RFC 5424 over UDP and TCP itself, keeps 30
days in a few GB, and answers LogsQL over HTTP. A SANset-native receiver would
have to store, index, retain and count lines itself; that is not simpler. So SANset
does not receive syslog at all: it only reads VictoriaLogs.

## Turn it on

```yaml
# Helm values
victorialogs:
  enabled: true
  syslog: {type: NodePort, port: 514, nodePort: 30514}   # or virtualIP: 10.1.2.50 (kube-vip, port 514)
```

The chart then deploys one VictoriaLogs pod (`<release>-vlogs`, 50 Gi volume,
30 days, stops at 40 GiB) and a syslog Service, and sets `api.events.url`.
Without the chart: `api.events.url: http://victorialogs:9428` (basic auth,
bearer token and CA fields as for `api.metrics`).

| Port | What | Who connects |
|---|---|---|
| UDP and TCP 514 (Service) / 30514 (NodePort) | syslog in | ESXi, MDS, FIs, PowerFlex, or the SIEM's forward |
| 1514 (container) | the same listener inside the pod (no root needed) | the Service |
| TCP 9428 | LogsQL queries | SANset API pods only (NetworkPolicy) |

Extra listeners tag lines with `sanset_src` (one port per team):
`victorialogs.listeners: [{name: syslog, containerPort: 1514, src: ""}, {name: esxi, containerPort: 1515, port: 1515, nodePort: 30515, src: esxi}]`.
Untagged lines are told apart by app name and message shape.

**The senders are a change on their side, made by their teams** (SANset changes
nothing on any system). Examples to hand them:

- ESXi: `esxcli system syslog config set --loghost='udp://<node>:30514'` then `esxcli system syslog reload`
  (opens the outgoing syslog firewall rule: `esxcli network firewall ruleset set -r syslog -e true`).
- MDS: `logging server <vip> 6 facility local7` (port 514 by default; with a NodePort add `port 30514` where supported).
- UCS Manager: Admin > Faults, Events and Audit Log > Syslog > remote server `<vip>` (514 only: use `virtualIP`).
- PowerFlex: the MDM's remote syslog (`scli --start_remote_syslog` or the gateway's syslog settings).
- Or the SIEM forwards a copy of these hosts' lines.

## How SANset reads it (bounded)

| Read | Query | Bound | How often |
|---|---|---|---|
| Events | regexp filter on the storage words (QUEUE FULL, `D:0x28`, dead, APD, `%PMON`, LINK_FAILURE, credit loss, FPIN, `%ZONE`…), minus the ILLEGAL REQUEST noise every host logs (`Cmd 0x85/0x4d/0x1a/0x12…`) | `api.events.max_lines` (20,000) lines; above that pages say "at least" | once per 5 min per window (24 h, 7 d), shared by every page, the diagnosis and the brief |
| Templates | `copy _msg as raw \| replace_regexp` (keeps `H:0x D:0x` status) `\| collapse_nums \| stats by (sanset_src, app_name, _msg) count(), any(raw)` | 5,000 rows, counted in VictoriaLogs | twice an hour (24 h and the 7 days before) |

A VictoriaLogs that does not answer is tried again once a minute, not per page.

## Diagnosis causes

| Code | When |
|---|---|
| `path-dead-events` | a path to the VM's device went dead or redundancy was lost in the last hour, or APD/PDL/lost access in 24 h |
| `host-queue-full` | 10 or more QUEUE FULL / BUSY for one of the VM's devices on its host in the last hour |
| `host-thinprov-space` | the array's thin pool behind one of the VM's devices out of space (sense `0x7 0x27 0x7`) in 24 h; soft threshold (`0x6 0x38 0x7`, `thinprov.atquota`) is a warning |
| `host-reservation-conflict` | 10 or more `D:0x18` in the last hour on one of the VM's devices, not a raw device shared by 2+ VMs |
| `host-vmfs-heartbeat` | 3 or more VMFS heartbeat failures (ATS miscompare, HB timed out, lost access with no dead path near) in 24 h on the VM's datastore, one in the last hour |
| `host-scsi-aborts` | 5 or more aborts or resets (`H:0x5`, `H:0x8`, state in doubt, Power-on Reset) in the last hour on one of the VM's devices |

Both come after the array and fabric causes and before "the host or the guest".
The four host-side ones (internal/api/diagnose_esxlog.go) widened the Events filter with "state in doubt",
"Power-on Reset", "Cancelled from device layer", `D:0x18`, "reservation conflict", "thinprov", "space allocation
failed", "ATS Miscompare", "HB at offset", `vmfs.heartbeat` and "restored access to volume": lines that carry no
`Failed: H:` or sense data. They are new event kinds (`scsi-abort`, `thinprov`, `vmfs-heartbeat`,
`reservation-conflict`); `H:0x5`/`H:0x8` lines used to be "other failed commands". A heartbeat line that names
only the volume's UUID cannot be placed on a datastore and is not counted for a VM.

## New log patterns

Drain (He et al. 2017, as in logpai's Drain3) in plain Go (`internal/events/drain.go`): mask device IDs,
paths, WWNs, IPs, hex and numbers; route by token count, the first two tokens and the SCSI status;
join a template at 40 % similarity. The 7 days before build the tree per source type; each template
of the last 24 h that matches nothing is **new**, one at 5x its daily average and 20+ lines is a
**spike**. New first, spikes keep a quarter of the 20 rows. With a model set up (`api.ai`), it adds
a short label and why it may matter, from the sample lines only; counts stay SANset's.

## Demo and sansim

Browser demo and `sanset-demo`: made-up lines about the estate (`demo.Events`); the VMs of the cases
`host-queue-full` and `path-dead-events`. sansim: a fake LogsQL endpoint and
`-syslog-to` (docs/simulation.md).

## Assumptions to check on site

- VictoriaLogs image tag in values (`v1.36.1`) is a guess: pin the version the bundle mirrors.
  Needs `collapse_nums`, `replace_regexp`, `copy` and `any()` (VictoriaLogs 1.x); `-retention.maxDiskSpaceUsageBytes`.
- Repeated `-syslog.listenAddr.*` with `-syslog.extraFields.*` in the same order per listener (and an empty value
  for an untagged one).
- ESXi 7/8 vmkernel wording: `nmp_ThrottleLogForDevice ... to dev "naa..." on path "vmhbaN:C:T:L" Failed: H: D: P:`,
  vobd `[vob.scsi.scsipath.pathstate.dead]`, `[esx.problem.storage.redundancy.degraded]`, `.apd.`, `permanentloss`.
- NX-OS mnemonics: `%PMON-SLOT1-3-RISING_THRESHOLD_REACHED`, `PMON_PORTGUARD`, `%PORT-5-IF_DOWN_*` with "(Link failure ...)",
  "credit loss" in the reason, FPIN lines (`%FPM-...FPIN`), `%ZONE-2-ZS_CHANGE_ACTIVATION`. Port as `port=fc1/12` or `Interface fc1/12`.
- UCS FI app names (`svc_sam_*`) and PowerFlex MDM app names (`mdm`, `sds`) for telling senders apart without tags.
- Syslog hostnames match topology host and switch names without the domain (`esx-r07-15` vs `esx-r07-15.corp.local`).
- RFC 3164 time zone of the senders (`victorialogs.timezone`).

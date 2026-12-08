# Site day

First run on the real estate. One command answers the open assumptions in every docs page.
Everything is read-only. Nothing leaves the site until you have looked at it.

## Before

- A machine inside the site that reaches every source (the collector node is fine).
- `sanset` binary (from the air-gap bundle) and a config with every source, read-only accounts,
  a `type: kuparashit` source (the kuparashit API: URL and token from Gilad) or `collector.kuparashit_dir`,
  and `api.vmauth_url` (the VictoriaMetrics with Harvest's metrics).
- Passwords in files the config points at.
- About 1 GB free memory and 200 MB disk.

## Run, in order

```sh
# 1. One source first, to check the account and the URL.
sanset probe -config site.yaml -source <one aria name>

# 1b. The kuparashit API: three GETs (esx, vm, ds), nothing written.
#     Shows the shape of each download, counts per vCenter and the field check.
#     401: check token_header / token_prefix. 404: check esx_path / vms_path / ds_path.
sanset probe -config site.yaml -source <kuparashit source name> -capture /tmp/sanset-kup

# 2. Everything, with the capture. Use a new folder each time.
sanset probe -config site.yaml -format markdown -capture /tmp/sanset-site-day > /tmp/probe-onsite.md

# 3. Look through the capture before it leaves.
less /tmp/sanset-site-day/probe.md
grep -rniE '<domain>|<site name>|<a known host>|<a known VM>' /tmp/sanset-site-day

# 4. Topology from the real exports (also no writes to any source).
sanset topology -kuparashit <kuparashit dir> -out /tmp/topology.db

# 5. The team brain (with a brain: section and the token in its token_file).
#    Two GitLab GETs (branch head, archive), then initialize + tools/list once
#    per usable MCP server. Prints the layout SANset found (plugin folder,
#    plugin.json, .mcp.json, hooks.json, team.json, skill/agent/doc folders),
#    counts per kind, the hooks, each MCP server with usable or why not, and
#    per server the offered tools and the hidden ones with the reason. Tokens
#    are never printed. -no-mcp asks GitLab only.
sanset probe brain -config site.yaml > /tmp/probe-brain.txt
```

Options: `-kuparashit DIR` and `-vm URL` override the config. `-no-extra` skips the few extra calls of the site checks. `-capture-kb 256` caps each file.
`-capture-per-call 3` caps files per kind of call. `-source kuparashit` or `-source harvest` runs one part.

## What it does

- Every source: one normal cycle, plus a few hourly calls on one array or system (volume fields,
  SRP capacity, Aria vCenter adapters, PowerFlex net capacity and VTrees).
- kuparashit API source: the three downloads once. Per download the shape it found (by-vcenter,
  rows, by-name, wrapped in data/items/results), top-level keys, item keys with counts, items per
  vCenter, and `found`/`MISSING` for every field the parser uses. An unknown shape fails with the
  top-level keys it saw: send those (sanitized capture) back and the parser gets the shape.
- kuparashit folder: every export. Counts, HBA WWNs per host, any per-path state, parse errors, and a `multipath`
  note (per-LUN path policy, IOPS limit, SATP, queue depth, path states, HBA driver/firmware; docs/multipath.md).
- Harvest: per metric SANset reads, the series count and the label names (GET only).
- Field check: each field a parser relies on is `found`, `empty`, `MISSING` or `not asked`.
- Site checks: versions, clocks and limits (table below). Most read the answers above; extra calls are
  Unisphere version plus one GET per array, Aria login, versions/current and logout, VictoriaMetrics `/flags`.

## Site checks: what to do for each WARN

Supported versions: [versions.md](versions.md). `ok` and `info` need nothing.

| Source | Check | WARN means | Do |
|---|---|---|---|
| every source | clock (HTTP Date) | source clock more than 30 s from this machine | Fix NTP on the source (or here, see `ntp`). Samples keep the source's time. |
| unisphere, aria | newest sample | newest sample is in the future | Same as above. |
| local | ntp | this machine is not synchronized | Fix NTP here first, then run again. |
| unisphere | unisphere version | below 10.1 | Upgrade Unisphere; SANset does not read it. |
| unisphere | remote arrays | array not local to this Unisphere | Add the Unisphere where it is local to the config. |
| powerflex | powerflex version | 5.x (Gen2) or below 3.5 | Leave this system out of the config. |
| powerflex | bulk querySelectedStatistics | bulk stats call failed | Check the account role and the gateway version. Bring back the step error. |
| aria | auth header | only `vRealizeOpsToken` works | Old vROps: record the version, the collector needs a change. |
| aria | aria version | outside 8.6 to 8.18 / 9.0 | Record it; check the field check for missing keys. |
| mds | nx-os version | outside 8.4 to 9.4 | Record it; check the field check for missing keys. |
| mds | SAN Analytics | capable hardware, query refused | `feature analytics` is off, or ports not in analytics. No flow pages for that switch until on. |
| mds | 64G ports | 64G on a release before 9.3(2) | No RxWait. Fine; plan the upgrade if RxWait is wanted. |
| mds | NX-API answer size | an answer over 800 KB | Bring back the command name. Lower `mds.counter_commands` or split them. |
| ucs | domains with no servers | domain has no vHBA | Probably IMM. Its hosts map through MDS FLOGI only. |
| openshift | kubernetes version | outside 1.25 to 1.30 | Record it. |
| openshift | token expiry | token ends within 30 days | Make a new token (versions.md, OpenShift) and update the Secret. |
| openshift | csi ... unmapped handles | PowerMax handles not in the known form | Bring back the `handle forms` line. Those PVs show no device. |
| kuparashit | duplicate VM names | same VM name twice in one vCenter export | Only the last one is kept. Ask the kuparashit owner to key by moref or path. |
| harvest | ONTAP clusters with no serial_hex on lun_labels | those clusters have no LUN serial | ONTAP below 9.12.1 or a ZAPI collector: switch the poller to Rest. Until then NetApp LUNs on them are not mapped to ESXi. |
| harvest | qos_detail_volume_resource_latency, fcp_util_percent, headroom_aggr_current_utilization | template off on those clusters | Turn on the Harvest template (fcp, headroom) for them. Delay centers: Harvest 25.02+ ships no workload_detail_volume template; add SANset's (docs/diagnosis.md). |
| harvest | Harvest metric prefix | Harvest's exporter writes `netapp_lun_labels`... (global_prefix) | Remove `global_prefix` from Harvest's Prometheus exporter; SANset reads the plain names. |
| harvest | victoriametrics flags | `/flags` not reachable | Run again with `-vm http://<victoriametrics>:8428` (not vmauth). |
| harvest | search.maxQueryLen, search.maxQueryDuration, retentionPeriod | below what SANset needs | Set `-search.maxQueryLen=256KB`, `-search.maxQueryDuration=5m`, `-retentionPeriod=35d` or more. |

## How long, how much load

- 3 to 5 minutes. Sources run in parallel; each stays inside its own budget and deadline.
- The same load as one collector cycle. Extra: about 5 calls per Unisphere server and PowerFlex
  system, 2 per Aria, about 90 small GETs to VictoriaMetrics (10 per second at most).

## Bring back

- The folder `/tmp/sanset-site-day` (it holds `probe.md`, the sanitized report).
- Nothing else. `/tmp/probe-onsite.md` has real names: it stays on site.

What the capture holds and how it is sanitized: `README.txt` in the folder. Names, addresses,
serials and WWN tails are hashed with a key that is never written; secrets say REDACTED.
When in doubt about a file, delete it. The field check in `probe.md` does not need the files.

## After

Paste the tables of `probe.md` into docs/probe-results.md. Every `MISSING` and `empty` row is a fix,
every `WARN` in the site checks has a line above.

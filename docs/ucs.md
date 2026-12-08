# UCS collector

`type: ucs`, in one of two modes (`ucs.mode`):

- **central** (default). One source per UCS Central. Hourly it logs in to the
  Central XML API (`POST /xmlIM/central-mgr`), reads `computeSystem` (the
  registered UCS domains), `adaptorHostFcIf` (each blade or rack server vHBA:
  WWPN, FI side, the service profile vHBA it carries) and `fcPIo` (FI FC uplink
  ports), and logs out: 5 calls for every domain at once. Rows are split per
  domain by the `compute/sys-<id>` prefix of their dn; the domain is named as in
  Central (`sys-<id>` when Central has no name for it).
- **manager**. One source per UCS Manager domain (`POST /nuova`): `lsServer`,
  `vnicFc`, `fcPIo`. Kept for a site where a UCS Manager is reachable.

The client can only build `aaaLogin`, `configResolveClass` and `aaaLogout`,
because the same endpoint also takes writes. Use a user with the read-only role.

Each domain is saved to `collector.inventory_dir/ucs-<source>--<domain>.json`
(Central) or `ucs-<domain>.json` (manager). A domain that leaves Central has its
file removed on the next hourly read. The topology puts the FI on each HBA lane
of the SAN path, the host page shows it per HBA, and maintenance impact answers
"what breaks if FI-A of this domain reboots".

SAN port-channels: one more call reads `fabricFcSanPcEp` (FC uplink
port-channel members). The path graph's FI card then says how the vHBA leaves
the FI: "SAN port-channel 10 (1/25, 1/26 ...)", and the switch port card next
to it names the MDS port or port-channel it lands on, with the port-channel's
member ports. The uplinks of a lane are the FI uplinks whose own pWWN logged in
on the same MDS port as the vHBA (FI in NPV mode); when that does not match,
the FI's only port-channel. Best effort: a Central that refuses the class
leaves the card as before.

The VM diagnosis has an FI step and four causes (`fi-uplink-down`, `fi-uplink-busy`,
`fi-port-errors`, `fi-fault`, docs/diagnosis.md): the lane's uplinks down, their load
and errors from UCS counters or the MDS port they land on, and open UCS faults.

## Assumptions to check

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.

- Class and attribute names come from Cisco's UCS Central Python SDK (ucscsdk
  0.9): `adaptorHostFcIf.wwn`, `switchId`, `vnicDn`; `computeSystem.id`, `name`;
  `fcPIo` under `compute/sys-<id>/switch-<A|B>/slot-<n>/switch-fc/port-<n>`.
  Not yet run against a real Central. `sanset probe -source <name>` prints
  vHBAs and FC uplinks per domain; if a domain shows 0 vHBAs, Central may not
  have finished its inventory sync for it.
- FC uplinks: an `fcPIo` that is admin disabled, has a role other than
  `network` (FC storage port, direct attach) or has no SFP (`sfp-not-present`:
  an uncabled port of a converted unified-port block) is not an uplink and is
  left out, so the fabric page's "uplinks up" is not amber for ports nobody
  uses. Breakout FC ports (`.../switch-fc/aggr-port-<n>/port-<m>`, 6536) are
  kept as `slot/n/m`. Check with the probe that `adminState` and `ifRole` are
  filled on Central's `fcPIo`.
- `fabricFcSanPcEp` dn `.../san/<A|B>/pc-<id>/ep-slot-<n>-port-<m>` (UCS
  Manager `fabric/san/...`, under `compute/sys-<id>/` on Central) is from the
  UCS Manager object model; check it on Central with the probe.
- Hosts and blades are joined by WWPN only (vHBA = ESXi HBA), never by host,
  service profile or blade name, so FQDN vs short names and profile names that
  differ from the host name do not matter.
- Domains in Intersight Managed Mode are not in UCS Central: their vHBAs have
  no FI and count as "unknown" in FI impact.
- Only vHBAs of servers with an associated service profile show up (the adaptor
  reports a WWPN only then). That is all the SAN path needs.
- One `configResolveClass` per class returns every domain. At this site's size
  (about 2,540 hosts, so about 10,000 vHBAs) that is a few MB of XML per hour.
- vHBA WWPNs in UCS are the same values kuparashit reports as ESXi `pwwns`.
  The Fabrics page shows how many are known ESXi HBAs.
- Several Central versions are in use on site; the classes used here exist
  since Central 1.1.

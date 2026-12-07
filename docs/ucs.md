# UCS collector

One source per UCS domain (`type: ucs`). Hourly it logs in to the XML API
(`POST /nuova` on UCS Manager), reads `lsServer`, `vnicFc` and `fcPIo`, and
logs out: 5 calls. The client can only build `aaaLogin`, `configResolveClass`
and `aaaLogout`, because the same endpoint also takes writes. Use a local
user with the read-only role.

It saves `collector.inventory_dir/ucs-<domain>.json` with every service
profile vHBA (WWPN, FI A or B, profile, blade) and the FC uplinks. The topology
puts the FI on each HBA lane of the SAN path, the host page shows it per
HBA, and maintenance impact answers "what breaks if FI-A of this domain reboots".

## Assumptions to check

- **UCS Manager vs UCS Central.** The plan names UCS Central. This collector
  speaks the UCS Manager XML API, which is documented and stable. If only
  Central is reachable, set `ucs.endpoint` to Central's XML API path; the
  class names are the same, but this is not yet verified.
- vHBA WWPNs in UCS are the same values kuparashit reports as ESXi `pwwns`.
  `sanset probe -source ucs-dc1` prints vHBAs per FI; the Fabrics page shows
  how many are known ESXi HBAs.

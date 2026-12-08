---
name: trace-path
description: Trace a VM, datastore, NAA or host end to end (UCS vHBA, FI, MDS login and zone, array port, masking) on both fabrics and flag broken or uneven hops. Triggers - "trace naa.xxx end to end", "is host X zoned to the array", "why does host Y have only 2 paths"
---
# Trace the SAN path

1. Start in SANset (`vm`, `host` or `lun`): it already joins VM, host, HBA, FI, switch port, array port and device.
2. For each fabric, confirm live on the switch with mds `show_flogi` (logged in, which port) and `zone_check` (zones holding the WWPN).
3. On the array, powermax `get_storage_group` for the masking view and port group.
4. Expected paths per LUN = host HBAs on the fabric x array ports zoned and in the port group. Flag one-fabric-only and A/B differences.
5. Answer with a table per fabric: WWPN, switch port, zone, array port, state.

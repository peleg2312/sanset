# Vendor KB research: new slow / at-risk causes (2026-12-12)

Six research teams (Dell PowerMax/PowerFlex, NetApp/VAST, VMware/Broadcom, Cisco MDS/UCS + SAN Analytics,
Red Hat OpenShift/CSI, cross-layer tools like DII/CloudIQ/SANnav) read vendor KBs and docs and listed ~80 candidates,
each with signal, data, verdict, fix and source. Files: dell.md, netapp.md, vmware.md, cisco.md, ocp.md, crosslayer.md.

## Built (data SANset already had; docs/diagnosis.md)

| Cause | Data |
|---|---|
| fab-timeout-drops, fab-path-aborts, fab-write-host-delay | MDS timeout discards, SAN Analytics aborts/failures and write host delay per path (already stored) |
| na-takeover, na-aggr-full | Harvest node_labels state / ha_partner, aggr_space_used / total |
| pmax-srp-full | Unisphere SRP used / capacity |
| pf-sdc-disconnected | PowerFlex SDC state (topology) |
| host-scsi-aborts, host-thinprov-space, host-vmfs-heartbeat, host-reservation-conflict | ESXi syslog lines (ingest filter widened, no source call) |
| host-vm-swap, host-vm-snapshot, host-ds-full (host-vm-iops-limit dropped: main built it as vm-iops-limit) | vCenter: device list and datastore free space already fetched, now exported; swap adds 3 counter ids to the existing VM QueryPerf (same number of calls, ~20 % larger requests) |
| health check na_ha_no_takeover | Harvest health_ha_alerts (needs Harvest's Health template on) |

## Not built: need an extra field in a call already made (SAME-CALL)

pmax-metro-bias (witness), pf-volume-limit, pf-rebuild-unthrottled/disabled, pf-sds-maintenance, pf-pool-critical,
pf-device-error, pf-mdm-degraded, pmax-fe-port-down, na-lun-space-alloc-off, na-vol-move, na-nvram-battery,
na-objstore-down, na-smas-mediator (EMS filter), vast-qos-wait, fab-dirl-active, fab-link-reset, fab-scsi-reservation,
fab-target-busy, fab-fec-degrading, host-vm-costop, host-vm-vscsi-queue, host-sioc-throttle, ocp-attach-stale,
ocp-full-no-expand, ocp-node-fenced, ocp-csi-node-down.

## Not built: need a new call

pmax-alert (Unisphere alerts, 5 calls / 5 min), pmax-eds-director, pmax-rdp-full, na-disk-single-path (ontap-rest),
na-ip-port-errors (ontap-rest), fab-zone-tcam (daily), ocp-node-over-device / ocp-path-lost / ocp-no-multipath /
ocp-storage-op-failing (Thanos node-exporter queries).

## Existing data, left for a later round

na-ha-overcommit, pf-pool-unbalanced, fi-nfnic-path-storm, fab-login-scale, fi-uplink-low-speed, fi-pc-not-formed,
fab-zone-activation, host-unmap-storm, host-alua-flap, host-latency-spike-log, recurring-window, host-vm-storm,
host-io-shape, host-ds-extents, ocp-resize-pending.

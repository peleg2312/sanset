---
name: fabric-health
context: fork
description: Check both fabrics - port errors, slow drain (TxWait, credit loss), flapping ports, logged-out HBAs, ISL balance. Triggers - "is the fabric ok", "slow drain", "port errors on mds"
---
# Fabric health

1. SANset `fabric_health` for both fabrics at once.
2. For a suspect port, mds `show_interface_for` for the counters now; compare with the last hour.
3. A slow-drain device: name its host and VMs (SANset `host`), never bounce the port without a change ticket.

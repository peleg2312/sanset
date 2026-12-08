# Runbook: remove a LUN

Pre-checks: SANset `lun` says "safe to remove"; no I/O 30 days; owner agreed in the ticket.
1. Unmask (remove from the storage group), wait 14 days.
2. Check no host logged a path loss (vCenter events, SANset changes).
3. Delete the device. Verify capacity returned to the SRP.
Rollback: before step 3, add the device back to its storage group.

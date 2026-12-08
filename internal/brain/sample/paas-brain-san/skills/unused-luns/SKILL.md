---
name: unused-luns
description: Find LUNs nobody uses (no datastore, no RDM, no PVC, no I/O for 30 days) and say how to confirm each before removal. Triggers - "unused luns", "what can I reclaim", "orphan devices"
---
# Unused LUNs

1. SANset `reclaim` lists orphan LUNs, stale RDMs and unused OpenShift volumes; `idle_storage` adds groups with no I/O for 30 days.
2. For each candidate run SANset `lun` (the "can I remove it" check). Never call a LUN unused when SANset says "in use" or "check first".
3. Team rule (rules/storage.md R4): a removal needs two people and a 14-day unmask-first window.
4. Group the answer by array and owner; give the total TB.

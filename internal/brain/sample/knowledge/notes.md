# Team notes (catalog)

- PowerMax arrays: 0197 (DC1 prod), 0198 (DC2 prod), 0211 (dev). Unisphere uni01 serves 0197 and 0211.
- SG naming: SG_<APP>_<ENV><nn>; owner = APP. SG_OCP_* belong to the OpenShift team.
- Fabric A = mds-a-*, fabric B = mds-b-*. VSAN 10 (A) and 20 (B).
- Slow drain on fabric B came back twice from esx-r07 hosts: see incidents/2026-11-20-fabric-b-slow-drain.md.
- Change freeze: every Friday 14:00 to Sunday 20:00.
- Topic files: notes/powermax.md, notes/mds.md. Runbooks: runbooks/.

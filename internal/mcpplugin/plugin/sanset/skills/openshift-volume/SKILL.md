---
name: openshift-volume
description: Find why an OpenShift PVC or persistent volume is slow or full, following it to the PowerMax, PowerFlex, NetApp or VAST device behind it with SANset.
argument-hint: "<namespace>/<pvc> [cluster]"
---

# Slow or full OpenShift volume

The claim: $ARGUMENTS

1. `openshift_volumes` with `namespace` and `query` (the PVC name), plus
   `cluster` when it is in more than one. It gives the backend and the array
   object behind the claim, and its latency.
2. By backend:
   - PowerMax: `lun` with the device NAA, then `who_is_hurting` kind `sg`
     (array, sg).
   - PowerFlex: `who_is_hurting` kind `pf-volume` (system, volume); check
     `perf_headroom` platform `powerflex` for a busy pool or a rebuild.
   - NetApp (Trident ontap-san): `who_is_hurting` kind `na-lun`
     (cluster, svm, volume, lun) and `ontap_events` for the node.
3. Full or barely used: `pvc_fullness`.
4. The MCP prompt `openshift_volume_slow` is the full plan if more is needed.

Answer with the layer at fault and its numbers, what was ruled out, and which
system to change. SANset is read-only.

# Leave out NetApp clusters and SVMs

Settings > NetApp lists every NetApp cluster and SVM SANset knows: from
volume_labels and lun_labels (with volume and LUN counts), any common Harvest
object (aggregate, node, cluster, SVM, volume or LUN performance, namespace,
QoS; counted 0) in the last 6 hours, and the topology (clusters Harvest
stopped reporting are kept 7 days). The Arrays page lists no cluster this
list misses. Untick a cluster or an SVM to leave it out.
Harvest is never changed: SANset only stops using what is left out.

Saved in the settings overlay as `netapp_exclude` (or set in config.yaml):

```yaml
netapp_exclude:
  - cluster: ntap-05          # the whole cluster
  - cluster: ntap-02          # one SVM of a cluster (SVM names repeat, so always with the cluster)
    svm: svm_san3
```

How it applies (one place each):

- Every read of a Harvest metric goes through `VMClient.QueryRange`, which drops
  answer series of an excluded cluster, or of an excluded SVM of a cluster
  (`svm` or `vserver` label). Diagnosis, capacity, reclaim, LUN numbers, EMS
  events and the ONTAP inventory all read this way, so they lose them at once
  (cached answers are dropped when the list changes).
- The ONTAP inventory file drops them on load (never kept as "stale"), and
  keeps their LUNs' NAAs (`excluded`, read hourly from Harvest). The topology
  build removes those devices from the vCenter side too: hosts' LUNs, VMs'
  RDMs and datastores on them. So no LUN list, search, count, path, VM disk,
  diagnosis, capacity or reclaim answer shows them; the VMs and hosts stay.
  Their saved NetApp (EMS) events are dropped too.
- Timing: metric reads change at once. The topology changes at the next
  build: within 5 minutes (6 minutes after a collector restart). Taking a
  cluster off the list brings its LUNs back at the next build and their
  NetApp details at the next hourly Harvest read.
- Series aggregated past the cluster label are kept. Aggregate and node
  series belong to the cluster, so they stay unless the whole cluster is out.
- `GET /api/settings/netapp` lists everything, excluded included
  (`metrics.WithAllNetApp`). Excluded entries Harvest no longer has are listed
  as "not in Harvest now" so they can be taken off.

Checking: `scripts/fullscale.sh up`, put that exclude list in the api's
settings file, wait for the next topology build, then run
`scripts/netapp-exclude-walk.sh`. After a change to the list, the next
snapshots for 20 minutes also drop every cached answer, so no page keeps an
answer built from the old topology.

The Latency heatmap (Performance) lists NetApp LUNs as well as volumes
(platform `ontap_lun`, rows svm/volume/lun from Harvest lun_avg_write_latency).

A cluster read directly (`type: ontap-rest`, docs/vendor/ontap-rest.md) is excluded the same way: its
series go through the same `VMClient.QueryRange` drop, after the direct/Harvest split, and its source
keeps polling (unticking it leaves ONTAP untouched too). To stop reading it, disable the source.

Every NetApp source (docs/sources.md "Any NetApp address"): the one list applies to Harvest, a cluster read
directly, Unified Manager and Console alike. A cluster read directly, through Unified Manager or through Console
that is excluded whole is not asked at all (a direct source asks only `/api/cluster` once an hour, to notice a
rename); an excluded SVM's series are dropped before they are stored. Settings > NetApp still lists the cluster
(from the source's `sanset_netapp_cluster_state{state="excluded"}`), so it can be ticked back.

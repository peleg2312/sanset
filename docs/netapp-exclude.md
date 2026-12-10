# Leave out NetApp clusters and SVMs

Settings > NetApp lists every NetApp cluster and SVM that Harvest reports
(volume_labels and lun_labels of the last 6 hours, with Harvest's datacenter
label and volume and LUN counts). Untick a cluster or an SVM to leave it out.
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
- The ONTAP inventory file drops them on load, so an excluded cluster is not
  kept as "stale" and the next topology build (within ~5 minutes, or 6 minutes
  after a collector restart) has no paths to them. Their LUNs still show on
  the ESXi side (by NAA), with no array.
- Series aggregated past the cluster label are kept. Aggregate and node
  series belong to the cluster, so they stay unless the whole cluster is out.
- `GET /api/settings/netapp` lists everything, excluded included
  (`metrics.WithAllNetApp`). Excluded entries Harvest no longer has are listed
  as "not in Harvest now" so they can be taken off.

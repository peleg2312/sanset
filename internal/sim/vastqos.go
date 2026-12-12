package sim

// VAST QoS policies (qospolicies/). Three per cluster, in the shapes VMS
// releases differ in: 5.x nests limits under static_limits /
// capacity_limits, the 4.x cluster (release 1) sends them flat and names a
// view's policy instead of giving its id. The block view (id 4) of vast-01
// uses the 20000 IOPS policy, the other clusters' block views the
// bandwidth one, vast-01's /k8s view the per-TB one. On the bad day the
// volumes of vast-01's block view run at about 97% of its IOPS cap.

// VASTQoSIOPS is the combined IOPS cap of policy 1.
const VASTQoSIOPS = 20000

// vastQoSPolicies are the policies of a cluster of the given release.
func vastQoSPolicies(release int) []map[string]any {
	if release == 1 {
		return []map[string]any{
			{"id": 1, "name": "block-20k-iops", "policy_type": "STATIC", "max_iops": VASTQoSIOPS},
			{"id": 2, "name": "bw-1000r-500w", "policy_type": "STATIC", "max_reads_bw_mbps": 1000, "max_writes_bw_mbps": 500},
			{"id": 3, "name": "per-tb-capacity", "policy_type": "USED_CAPACITY", "max_reads_iops_per_tb": 500, "max_writes_iops_per_tb": 250},
		}
	}
	return []map[string]any{
		{"id": 1, "name": "block-20k-iops", "mode": "STATIC", "static_limits": map[string]any{"max_iops": VASTQoSIOPS, "max_reads_iops": nil}},
		{"id": 2, "name": "bw-1000r-500w", "mode": "STATIC", "static_limits": map[string]any{"max_reads_bw_mbps": 1000, "max_writes_bw_mbps": 500, "min_reads_iops": 0}},
		{"id": 3, "name": "per-tb-capacity", "mode": "USED_CAPACITY", "capacity_limits": map[string]any{"max_reads_iops_per_tb": 500, "max_writes_iops_per_tb": 250,
			"max_reads_bw_mbps_per_tb": 50, "max_writes_bw_mbps_per_tb": 25}},
	}
}

// VASTViewQoS is the QoS policy id of a view of cluster k (0 = none).
func VASTViewQoS(k, viewID int) int {
	switch {
	case viewID == 4 && k == 0:
		return 1
	case viewID == 4:
		return 2
	case viewID == 5 && k == 0:
		return 3
	}
	return 0
}

// setVASTViewQoS puts each view's policy on it as the release sends it.
func setVASTViewQoS(k, release int, views []map[string]any) {
	names := map[int]string{1: "block-20k-iops", 2: "bw-1000r-500w", 3: "per-tb-capacity"}
	for _, v := range views {
		id, _ := v["id"].(int)
		p := VASTViewQoS(k, id)
		switch {
		case p == 0:
		case release == 1:
			v["qos_policy"] = names[p]
		default:
			v["qos_policy_id"], v["qos_policy"] = p, names[p]
		}
	}
}

// vastQoSHot says whether cluster k's view (by id) runs near its IOPS cap.
func (e *Estate) vastQoSHot(k int, viewID string) bool {
	return e.Bad.On && k == 0 && viewID == "4"
}

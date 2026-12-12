package gameday

// Helpers for the catalogue's Sim rules (docs/gamedays.md "Catalogue
// helpers"). They keep the levels consistent: a load is Plus on every level
// it passes, read + write = total, the worst 20 s is never under the
// 5-minute average, and the VM rules carry Labels so a list read
// (vm=~"a|b|c": the host's VM table, a datastore's VMs) sees them as well
// as a one-VM read (vm="x").
//
//	rootLoad(13000, 400, 0.8)    the root (LUN, device or volume, and its VM) does 13k reads and 400 writes of 0.8 KB on top of its usual load
//	vmSlowW(18)                  the game VM's writes take 18 ms (worst 20 s 28.8 ms)
//	vmSlowR(12)                  its reads take 12 ms
//	davg(17)                     the ESXi host sees 17 ms on the game device (DAVG)
//	rootVM("sanset_vm_read_kbps", 1.6e6)  the root VM's read KB/s reads 1.6 GB/s (a set value, not Plus)
//	rootVMIOPS(6000, 3000)       the root VM's write and read IOPS read 6000 and 3000 (set values)
//	rootAndPeers("disk_busy", "disk", map[string]string{"cluster": "{{na_cluster}}"}, 93, 30)
//	                             the root disk reads 93% busy and the other offered disks (root_peer_1..7) 30%

// vmLabels selects one VM by label and by query: pages that read one VM
// (vm="x", an aggregate with no labels) and pages that read a list of VMs
// both see the rule.
func vmLabels(vm, vc string) (map[string]string, []string) {
	return map[string]string{"vm": vm, "vc": vc}, []string{`vm="` + vm + `"`}
}

// plusRule is a Plus rule (a load added to the real number).
func plusRule(metric string, labels map[string]string, v float64) Rule {
	return Rule{Metric: metric, Labels: labels, Value: v, Plus: true}
}

// rootLoad is the root's extra load: rIOPS reads and wIOPS writes of kb KB
// each, added (Plus) to the usual numbers at every level the I/O passes, so
// parents stay at least the sum of their members, read + write = total and
// MB/s = IOPS x size:
//   - the root VM ({{root_vm}}): IOPS and KB/s (its _peak and _max reads see the same rise);
//   - the root VM's ESXi host ({{root_host}}): half on each HBA (two fabrics);
//   - NetApp: the root LUN, its volume and node (ops and data);
//   - PowerMax: the root device, its storage group and SRP (IOPS and MB/s);
//   - PowerFlex: the root volume and its pool.
//
// The object vars are the root's (root_na_lun, root_pmax_dev, root_pf_volume...,
// filled from the root at start); rules whose vars a game lacks are dropped,
// so one call fits every platform and root kind (a host-vm root loads its VM's
// datastore device). Example: rootLoad(13000, 400, 0.8).
func rootLoad(rIOPS, wIOPS, kb float64) []Rule {
	vm, q := vmLabels("{{root_vm}}", "{{root_vc}}")
	t := rIOPS + wIOPS
	rd, wd := rIOPS*kb*1024, wIOPS*kb*1024 // bytes/s
	rm, wm := rIOPS*kb/1024, wIOPS*kb/1024 // MB/s
	lun := map[string]string{"cluster": "{{root_na_cluster}}", "volume": "{{root_na_volume}}", "lun": "{{root_na_lun}}"}
	vol := map[string]string{"cluster": "{{root_na_cluster}}", "volume": "{{root_na_volume}}"}
	node := map[string]string{"cluster": "{{root_na_cluster}}", "node": "{{root_na_node}}"}
	dev := map[string]string{"array": "{{root_pmax_array}}", "device": "{{root_pmax_dev}}"}
	sg := map[string]string{"array": "{{root_pmax_array}}", "id": "{{root_pmax_sg}}"}
	arr := map[string]string{"array": "{{root_pmax_array}}"}
	pv := map[string]string{"system": "{{root_pf_system}}", "volume": "{{root_pf_volume}}"}
	pool := map[string]string{"system": "{{root_pf_system}}", "pool": "{{root_pf_pool}}"}
	hba := map[string]string{"vc": "{{root_vc}}", "host": "{{root_host}}"}
	out := []Rule{
		{Metric: "sanset_vm_read_iops", Labels: vm, Query: q, Value: rIOPS, Plus: true},
		{Metric: "sanset_vm_write_iops", Labels: vm, Query: q, Value: wIOPS, Plus: true},
		{Metric: "sanset_vm_read_kbps", Labels: vm, Query: q, Value: rIOPS * kb, Plus: true},
		{Metric: "sanset_vm_write_kbps", Labels: vm, Query: q, Value: wIOPS * kb, Plus: true},
		plusRule("sanset_esx_hba_read_iops", hba, rIOPS/2), plusRule("sanset_esx_hba_write_iops", hba, wIOPS/2),
		plusRule("sanset_esx_hba_read_kbps", hba, rIOPS*kb/2), plusRule("sanset_esx_hba_write_kbps", hba, wIOPS*kb/2),
		plusRule("lun_read_ops", lun, rIOPS), plusRule("lun_write_ops", lun, wIOPS), plusRule("lun_total_ops", lun, t),
		plusRule("lun_read_data", lun, rd), plusRule("lun_write_data", lun, wd),
		plusRule("volume_read_ops", vol, rIOPS), plusRule("volume_write_ops", vol, wIOPS), plusRule("volume_total_ops", vol, t),
		plusRule("volume_read_data", vol, rd), plusRule("volume_write_data", vol, wd),
		plusRule("node_read_ops", node, rIOPS), plusRule("node_write_ops", node, wIOPS), plusRule("node_total_ops", node, t),
		plusRule("sanset_powermax_device_io_rate", dev, t), plusRule("sanset_powermax_device_host_mbs", dev, rm+wm),
		plusRule("sanset_powermax_storage_group_host_ios", sg, t), plusRule("sanset_powermax_storage_group_host_reads", sg, rIOPS),
		plusRule("sanset_powermax_storage_group_host_writes", sg, wIOPS), plusRule("sanset_powermax_storage_group_host_mbs", sg, rm+wm),
		plusRule("sanset_powermax_storage_group_mb_read", sg, rm), plusRule("sanset_powermax_storage_group_mb_written", sg, wm),
		plusRule("sanset_powermax_srp_host_ios", arr, t), plusRule("sanset_powermax_srp_host_mbs", arr, rm+wm),
		plusRule("sanset_powerflex_volume_read_iops", pv, rIOPS), plusRule("sanset_powerflex_volume_write_iops", pv, wIOPS),
		plusRule("sanset_powerflex_volume_read_bytes_per_second", pv, rd), plusRule("sanset_powerflex_volume_write_bytes_per_second", pv, wd),
		plusRule("sanset_powerflex_pool_read_iops", pool, rIOPS), plusRule("sanset_powerflex_pool_write_iops", pool, wIOPS),
	}
	return out
}

// vmSlowW makes the game VM's writes take w ms, with the worst 20 s
// (_peak_ms) 1.6x that. Use vmSlow(w, r) when both sides are slow.
// Example: vmSlowW(18).
func vmSlowW(w float64) []Rule {
	l, q := vmLabels("{{vm}}", "{{vc}}")
	return []Rule{
		{Metric: "sanset_vm_write_latency_ms", Query: q, Labels: l, Value: w},
		{Metric: "sanset_vm_write_latency_peak_ms", Query: q, Labels: l, Value: w * 1.6},
		{Metric: "sanset_vm_latency_peak_ms", Query: q, Labels: l, Value: w * 1.6},
	}
}

// vmSlowR makes the game VM's reads take r ms (worst 20 s 1.6x). Example: vmSlowR(12).
func vmSlowR(r float64) []Rule {
	l, q := vmLabels("{{vm}}", "{{vc}}")
	return []Rule{
		{Metric: "sanset_vm_read_latency_ms", Query: q, Labels: l, Value: r},
		{Metric: "sanset_vm_read_latency_peak_ms", Query: q, Labels: l, Value: r * 1.6},
		{Metric: "sanset_vm_latency_peak_ms", Query: q, Labels: l, Value: r * 1.6},
	}
}

// davg is the ESXi host's device latency (DAVG) on the game device, ms: for
// a cause past the host it is most of the VM's wait. Example: davg(17).
func davg(ms float64) Rule {
	return esx("sanset_esx_lun_device_latency_ms", map[string]string{"naa": "{{naa}}"}, ms)
}

// rootVM sets one number of the root VM (a set value, not Plus): the
// _peak and _max reads that rootLoad's Plus does not cover.
// Example: rootVM("sanset_vm_write_iops_peak", 52000).
func rootVM(metric string, v float64) Rule {
	l, q := vmLabels("{{root_vm}}", "{{root_vc}}")
	return Rule{Metric: metric, Labels: l, Query: q, Value: v}
}

// rootVMIOPS: the root's VM reads w write and r read IOPS (set values, by
// label and query, so a list of VMs sees them). Prefer rootLoad, which
// also carries the rise to the objects under it. Example: rootVMIOPS(6000, 3000).
func rootVMIOPS(w, r float64) []Rule {
	return []Rule{rootVM("sanset_vm_write_iops", w), rootVM("sanset_vm_read_iops", r)}
}

// rootAndPeers sets metric on the root object ({{root}} in label key) to
// root and on the other offered objects ({{root_peer_1}}..{{root_peer_7}})
// to peers, adding the series when the source has none (Add): a table of
// disks, SDSs or ports then lists the root among its peers, not alone.
// Example: rootAndPeers("disk_busy", "disk", map[string]string{"cluster": "{{na_cluster}}", "aggr": "{{na_aggr}}"}, 93, 30).
func rootAndPeers(metric, key string, labels map[string]string, root, peers float64) []Rule {
	var out []Rule
	for i := 0; i <= 7; i++ {
		l := map[string]string{}
		for k, x := range labels {
			l[k] = x
		}
		v := peers
		if i == 0 {
			l[key], v = "{{root}}", root
		} else {
			l[key] = "{{root_peer_" + itoa(i) + "}}"
		}
		out = append(out, Rule{Metric: metric, Labels: l, Value: v, Add: true})
	}
	return out
}

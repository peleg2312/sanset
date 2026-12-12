package topology

// vSphere checks (docs/vsphere-facts.md): datastores filling or thin
// overcommitted as vSphere sees them, ESXi hosts near the LUN and path
// configuration maximum, VMFS 5 datastores and UNMAP turned off. Thresholds
// come from vsphere_meta (config vsphere.*), written by buildVSphere.

var vsphereChecks = []Check{
	{ID: "ds_full", Area: "vmware", Severity: "crit", needs: "vs:free",
		Title: "Datastore almost full (vSphere)",
		Why: "When a VMFS datastore fills, every thin disk on it that needs a new block stops its VM (\"no space left\", VMs hung or paused), " +
			"and snapshots and swap files cannot be created. The array may still show space free.",
		Fix: "Storage vMotion VMs off it, delete old snapshots, grow the LUN and the datastore, or add a datastore to its datastore cluster.",
		sql: `SELECT c.name || '/' || d.name, printf('%.0f%% used: %s free of %s (vSphere)', 100.0 * (d.size_bytes - x.free_bytes) / d.size_bytes,
    printf('%.1f GiB', x.free_bytes / 1073741824.0), printf('%.1f GiB', d.size_bytes / 1073741824.0)),
  'ds:' || c.name || '/' || d.name
FROM ds_space x JOIN datastores d ON d.id = x.ds_id JOIN vcenters c ON c.id = d.vc_id
WHERE x.free_bytes IS NOT NULL AND d.size_bytes > 0
  AND d.size_bytes - x.free_bytes >= d.size_bytes * (SELECT v FROM vsphere_meta WHERE k = 'ds_crit')`},
	{ID: "ds_filling", Area: "vmware", Severity: "warn", needs: "vs:free",
		Title: "Datastore filling (vSphere)",
		Why:   "Over the warning line of used space: a few snapshots or a thin disk growing can fill it.",
		Fix:   "Plan room now: move VMs, delete old snapshots, or grow it.",
		sql: `SELECT c.name || '/' || d.name, printf('%.0f%% used: %s free of %s (vSphere)', 100.0 * (d.size_bytes - x.free_bytes) / d.size_bytes,
    printf('%.1f GiB', x.free_bytes / 1073741824.0), printf('%.1f GiB', d.size_bytes / 1073741824.0)),
  'ds:' || c.name || '/' || d.name
FROM ds_space x JOIN datastores d ON d.id = x.ds_id JOIN vcenters c ON c.id = d.vc_id
WHERE x.free_bytes IS NOT NULL AND d.size_bytes > 0
  AND d.size_bytes - x.free_bytes >= d.size_bytes * (SELECT v FROM vsphere_meta WHERE k = 'ds_warn')
  AND d.size_bytes - x.free_bytes < d.size_bytes * (SELECT v FROM vsphere_meta WHERE k = 'ds_crit')`},
	{ID: "ds_overcommit", Area: "vmware", Severity: "warn", needs: "vs:unc",
		Title: "Datastore thin overcommitted",
		Why: "Its thin disks may grow to more than the datastore holds. If they do, the datastore fills and the VMs on it stop: " +
			"the overcommit is a bet that they will not all grow.",
		Fix: "Keep free space above the largest expected growth, or move big thin disks away; set an alarm in vCenter on datastore usage.",
		sql: `SELECT c.name || '/' || d.name, printf('%.0f%% provisioned: %s of %s', 100.0 * (d.size_bytes - x.free_bytes + x.uncommitted) / d.size_bytes,
    printf('%.1f GiB', (d.size_bytes - x.free_bytes + x.uncommitted) / 1073741824.0), printf('%.1f GiB', d.size_bytes / 1073741824.0)),
  'ds:' || c.name || '/' || d.name
FROM ds_space x JOIN datastores d ON d.id = x.ds_id JOIN vcenters c ON c.id = d.vc_id
WHERE x.free_bytes IS NOT NULL AND x.uncommitted IS NOT NULL AND d.size_bytes > 0
  AND d.size_bytes - x.free_bytes + x.uncommitted > d.size_bytes * (SELECT v FROM vsphere_meta WHERE k = 'overcommit')`},
	{ID: "esx_config_max_over", Area: "vmware", Severity: "crit",
		Title: "ESXi host over its LUN or path maximum",
		Why: "Past the ESXi configuration maximum (1,024 LUNs, 4,096 paths per host on 7.0 and 8.0) new devices are not claimed after a rescan, " +
			"and a host reboot can come back with some LUNs or paths missing.",
		Fix: "Unmask LUNs the host does not use, cut paths per LUN (fewer array ports per zone, 4 or 8 paths are enough), or split the cluster.",
		sql: `SELECT c.name || '/' || h.name, e.luns || ' LUNs of ' || e.lun_max || CASE WHEN e.paths IS NULL THEN ', paths not read' ELSE ', ' || e.paths || ' paths of ' || e.path_max END
    || CASE WHEN e.release <> '' THEN ' (ESXi ' || e.release || ')' ELSE '' END,
  'host:' || c.name || '/' || h.name
FROM host_esx e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE e.luns > e.lun_max OR COALESCE(e.paths, 0) > e.path_max`},
	{ID: "esx_config_max_near", Area: "vmware", Severity: "warn",
		Title: "ESXi host near its LUN or path maximum",
		Why:   "At 85% of the configuration maximum the next masking change or added array port can push the host over it.",
		Fix:   "Plan the cleanup now: unused LUNs, paths per LUN, or more hosts.",
		sql: `SELECT c.name || '/' || h.name, e.luns || ' LUNs of ' || e.lun_max || CASE WHEN e.paths IS NULL THEN ', paths not read' ELSE ', ' || e.paths || ' paths of ' || e.path_max END
    || CASE WHEN e.release <> '' THEN ' (ESXi ' || e.release || ')' ELSE '' END,
  'host:' || c.name || '/' || h.name
FROM host_esx e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE NOT (e.luns > e.lun_max OR COALESCE(e.paths, 0) > e.path_max)
  AND (e.luns >= 0.85 * e.lun_max OR COALESCE(e.paths, 0) >= 0.85 * e.path_max)`},
	{ID: "ds_vmfs5", Area: "vmware", Severity: "warn", needs: "vs:vmfs",
		Title: "VMFS 5 datastore",
		Why: "VMFS 5 does not give freed space back to the array on its own (no automatic UNMAP) and is not supported by vSphere 8 for new datastores; " +
			"vSphere 9 drops it. Thin LUNs under it keep growing on the array.",
		Fix: "Create a VMFS 6 datastore, Storage vMotion the VMs over, then remove the old one (there is no in-place upgrade).",
		sql: `SELECT c.name || '/' || d.name, 'VMFS ' || COALESCE(NULLIF(x.vmfs_version, ''), x.vmfs_major), 'ds:' || c.name || '/' || d.name
FROM ds_space x JOIN datastores d ON d.id = x.ds_id JOIN vcenters c ON c.id = d.vc_id WHERE x.vmfs_major IS NOT NULL AND x.vmfs_major < 6`},
	{ID: "ds_unmap_off", Area: "vmware", Severity: "warn", needs: "vs:unmap",
		Title: "Datastore with automatic UNMAP off",
		Why:   "Space freed inside the datastore (deleted or moved VMs) is never given back to the array: the thin LUN stays as full as it ever was.",
		Fix:   "Set space reclamation priority to Low on the datastore (Configure > General > Space Reclamation).",
		sql: `SELECT c.name || '/' || d.name, 'space reclamation priority: none', 'ds:' || c.name || '/' || d.name
FROM ds_space x JOIN datastores d ON d.id = x.ds_id JOIN vcenters c ON c.id = d.vc_id WHERE lower(x.unmap) = 'none'`},
}

func init() { Checks = append(Checks, vsphereChecks...) }

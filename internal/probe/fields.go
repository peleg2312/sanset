package probe

import (
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/peleg2312/sanset/internal/config"
)

// Field is one field, label or metric name a SANset parser relies on and the
// docs list as an assumption to check on site. The probe reports for each
// whether the real answers carry it.
type Field struct {
	Source string   // config source type, or "kuparashit"
	Call   string   // the field is looked for only in calls whose key holds this ("" = any call)
	Keys   []string // alternatives: a dotted key path suffix; "*" matches any one key, "~re" a regexp on the key squashed to [a-z0-9]
	Value  string   // optional: a string under Keys must match this regexp
	Label  string   // shown in the table; default Keys joined by " | "
	Doc    string   // where the assumption is written down
}

// Field states.
const (
	Found    = "found"
	Empty    = "empty"   // the key is there, its values are all empty
	Missing  = "MISSING" // the call answered, the key never came
	NotAsked = "not asked"
)

// FieldResult is one field's state on one source instance.
type FieldResult struct {
	Source string `json:"source"`
	Field  string `json:"field"`
	Doc    string `json:"doc"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"` // keys a regexp matched
}

func (f Field) label() string {
	if f.Label != "" {
		return f.Label
	}
	l := strings.Join(f.Keys, " | ")
	if f.Value != "" {
		l += " = " + strings.Trim(f.Value, "^$")
	}
	if f.Call != "" {
		l = f.Call + ": " + l
	}
	return l
}

// FieldsFor lists the fields to check for one source (stat keys and
// categories follow its config).
func FieldsFor(src config.Source) []Field {
	if src.Type == config.TypeKuparashit {
		return nil // the API's field check runs on the parsed items (kupapi.Probe), whatever the shape
	}
	var out []Field
	for _, f := range baseFields {
		if f.Source == src.Type {
			out = append(out, f)
		}
	}
	switch src.Type {
	case config.TypeAria:
		for _, k := range src.Aria.StatKeys {
			out = append(out, Field{Source: src.Type, Call: "stats/query", Keys: []string{"stat.statKey.key"}, Value: "^" + regexp.QuoteMeta(k) + "$",
				Label: "stat key " + k, Doc: "docs/probe-results.md, docs/plan.md (_peak)"})
		}
	case config.TypeUnisphere:
		for _, cat := range src.Unisphere.Categories {
			for _, m := range unisphereMetrics[cat] {
				out = append(out, Field{Source: src.Type, Call: "performance-categories/" + cat, Keys: []string{"metric_instances.metrics." + m},
					Label: cat + " " + m, Doc: "docs/diagnosis.md, docs/heatmap.md, docs/capacity.md"})
			}
		}
	}
	return out
}

// KuparashitFields are checked against the export files.
func KuparashitFields() []Field {
	var out []Field
	for _, f := range baseFields {
		if f.Source == "kuparashit" {
			out = append(out, f)
		}
	}
	return out
}

var unisphereMetrics = map[string][]string{
	"StorageGroup": {"HostIOs", "ReadResponseTime", "WriteResponseTime", "AllocatedCapacity", "HostIOLimitPercentTimeExceeded", "HostMBs", "HostReads", "HostWrites", "~^timestamp$"},
	"FEPort":       {"PercentBusy", "~^timestamp$"},
	"FEDirector":   {"PercentBusy", "QueueDepthUtilization", "~^timestamp$"},
	"SRP":          {"ResponseTime", "~^timestamp$"},
	"RDFA":         {"TimeSinceLastSwitch", "DurationOfLastCycle", "AvgCycleTime"},
}

const (
	docMDS    = "docs/mds.md"
	docUCS    = "docs/ucs.md"
	docPF     = "docs/powerflex.md"
	docOCP    = "docs/openshift.md"
	docRep    = "docs/replication.md"
	docDiag   = "docs/diagnosis.md"
	docCap    = "docs/capacity.md"
	docKup    = "CLAUDE.md open questions"
	docRansom = "docs/ransomware.md"
	docAdv    = "docs/advisories.md"
)

func f(src, call, doc string, keys ...string) Field {
	return Field{Source: src, Call: call, Keys: keys, Doc: doc}
}

var baseFields = []Field{
	// Aria / VCF Operations.
	f(config.TypeAria, "resources", "docs/probe-results.md", "pageInfo.totalCount"),
	f(config.TypeAria, "resources", "docs/probe-results.md", "resourceList.identifier"),
	f(config.TypeAria, "resources", "docs/probe-results.md", "resourceList.resourceKey.name"),
	{Source: config.TypeAria, Call: "resources", Keys: []string{"identifierType.name"}, Value: "^VMEntityVCID$", Doc: "internal/sources/aria (VM to vCenter)"},
	{Source: config.TypeAria, Call: "resources", Keys: []string{"identifierType.name"}, Value: "^VMEntityObjectID$", Doc: "internal/sources/aria (VM moref)"},
	{Source: config.TypeAria, Call: "resources", Keys: []string{"identifierType.name"}, Value: "^VCURL$", Doc: "internal/sources/aria (adapter to vCenter)"},
	f(config.TypeAria, "stats/query", "internal/sources/aria", "values.resourceId"),
	f(config.TypeAria, "stats/query", "internal/sources/aria (stat-list or stats)", "values.stat-list.stat", "values.stats.stat"),
	f(config.TypeAria, "stats/query", "internal/sources/aria", "stat.timestamps"),
	f(config.TypeAria, "stats/query", "internal/sources/aria", "stat.data"),

	// Unisphere for PowerMax.
	f(config.TypeUnisphere, "version", "docs/probe-results.md", "version"),
	f(config.TypeUnisphere, "version", "docs/probe-results.md", "api_version"),
	f(config.TypeUnisphere, "systems/*/volumes", "docs/probe-results.md", "id"),
	f(config.TypeUnisphere, "systems/*/volumes", "internal/sources/unisphere/inventory.go", "identifier"),
	f(config.TypeUnisphere, "systems/*/volumes", "internal/sources/unisphere/inventory.go", "effective_wwn", "wwn"),
	f(config.TypeUnisphere, "systems/*/volumes", "internal/sources/unisphere/inventory.go", "cap_gb", "cap_mb"),
	f(config.TypeUnisphere, "systems/*/volumes", "internal/sources/unisphere/inventory.go", "storage_groups.id", "storage_group_ids"),
	f(config.TypeUnisphere, "systems/*/volumes", "internal/sources/unisphere/inventory.go", "effective_used_capacity_gb", "allocated_percent"),
	f(config.TypeUnisphere, "systems/*/storage-groups", "docs/probe-results.md", "id"),
	// Ransomware signal: per-SG data reduction. Names guessed (docs/ransomware.md);
	// a 400 on the select falls back to ids only and these show as missing.
	f(config.TypeUnisphere, "systems/*/storage-groups", docRansom, "unreducible_data_gb", "unreducible_capacity_gb", "unreducible_gb", "unreducible_data_tb"),
	f(config.TypeUnisphere, "systems/*/storage-groups", docRansom, "reducible_data_gb", "reducible_capacity_gb", "reducible_gb", "reducible_data_tb"),
	f(config.TypeUnisphere, "systems/*/storage-groups", docRansom, "data_reduction_ratio", "reducible_data_reduction_ratio", "data_reduction_ratio_to_one", "drr", "compression_ratio_to_one"),
	// Advisories: model and microcode of each array (docs/advisories.md).
	f(config.TypeUnisphere, "sloprovisioning/symmetrix/*", docAdv, "ucode"),
	f(config.TypeUnisphere, "sloprovisioning/symmetrix/*", docAdv, "model"),
	f(config.TypeUnisphere, "systems/*/ports", "internal/sources/unisphere/inventory.go", "id"),
	f(config.TypeUnisphere, "systems/*/ports", "internal/sources/unisphere/inventory.go", "identifier", "wwn", "port_wwn", "wwpn"),
	f(config.TypeUnisphere, "symmetrix/*/srp", docCap, "srpId"),
	f(config.TypeUnisphere, "symmetrix/*/srp", docCap, "srp_capacity.usable_total_tb", "total_usable_cap_gb"),
	f(config.TypeUnisphere, "symmetrix/*/srp", docCap, "srp_capacity.usable_used_tb", "total_allocated_cap_gb"),
	f(config.TypeUnisphere, "symmetrix/*/srp", docCap, "srp_capacity.subscribed_total_tb", "total_subscribed_cap_gb"),
	f(config.TypeUnisphere, "replication", docRep, "rdfGroupID.rdfgNumber"),
	// Write pending and SRDF/S write time (docs/diagnosis.md); the collector takes the first key present.
	f(config.TypeUnisphere, "performance-categories/Array", docDiag, "metric_instances.metrics.PercentCacheWP", "metric_instances.metrics.PercentWP", "metric_instances.metrics.WPPercent"),
	f(config.TypeUnisphere, "performance-categories/Array", docDiag, "metric_instances.metrics.WPCount", "metric_instances.metrics.WritePendingCount", "metric_instances.metrics.SystemWPCount"),
	f(config.TypeUnisphere, "performance-categories/RDFS", docDiag, "metric_instances.metrics.ResponseTime", "metric_instances.metrics.AverageIOServiceTime", "metric_instances.metrics.AvgIOServiceTime", "metric_instances.metrics.WriteResponseTime"),
	f(config.TypeUnisphere, "replication", docRep, "remoteSymmetrix", "remote_symmetrix"),
	f(config.TypeUnisphere, "replication", docRep, "remoteRdfgNumber"),
	f(config.TypeUnisphere, "replication", docRep, "numDevices"),
	f(config.TypeUnisphere, "replication", docRep, "modes", "mode"),
	f(config.TypeUnisphere, "replication", docRep, "async"),
	f(config.TypeUnisphere, "replication", docRep, "metro"),
	f(config.TypeUnisphere, "replication", docRep, "rdfgs"),
	f(config.TypeUnisphere, "replication", docRep, "states", "state"),
	f(config.TypeUnisphere, "replication", docRep, "volumeRdfTypes", "rdfTypes"),
	f(config.TypeUnisphere, "replication", docRep, "totalTracks", "invalidTracks"),
	f(config.TypeUnisphere, "replication", docRep, "numSnapVXSnapshots", "snapVXSnapshots"),
	// SRDF/Metro witness and bias (docs/checks.md pmax_metro_*; names assumed, unisphere/metro.go).
	f(config.TypeUnisphere, "replication", "docs/checks.md (Metro witness, assumed)", "witnessConfigured", "witness"),
	f(config.TypeUnisphere, "replication", "docs/checks.md (Metro witness, assumed)", "biasEffective", "witnessEffective", "witnessProtectedPhysical", "witnessProtectedVirtual"),
	f(config.TypeUnisphere, "performance-categories", "internal/sources/unisphere", "metric_instances.id"),

	// PowerFlex.
	f(config.TypePowerFlex, "System", docPF, "id"),
	f(config.TypePowerFlex, "System", docPF, "systemVersionName"),
	f(config.TypePowerFlex, "Volume/instances", docPF, "sizeInKb"),
	f(config.TypePowerFlex, "Volume/instances", docPF, "storagePoolId"),
	f(config.TypePowerFlex, "Volume/instances", docPF, "volumeType"),
	f(config.TypePowerFlex, "Volume/instances", docPF, "mappedSdcInfo.sdcId"),
	f(config.TypePowerFlex, "Volume/instances", docPF+" (QoS, unverified)", "mappedSdcInfo.limitIops"),
	f(config.TypePowerFlex, "Volume/instances", docPF+" (QoS, unverified)", "mappedSdcInfo.limitBwInMbps", "mappedSdcInfo.bandwidthLimitInKbps"),
	f(config.TypePowerFlex, "Volume/instances", "reclaim (5.x: genType EC, no VTree)", "vtreeId", "genType"),
	f(config.TypePowerFlex, "Sdc", docPF, "sdcIp"),
	f(config.TypePowerFlex, "Sdc", docPF, "sdcGuid"),
	f(config.TypePowerFlex, "Sdc", docPF, "osType"),
	f(config.TypePowerFlex, "Sdc", docPF, "mdmConnectionState"),
	f(config.TypePowerFlex, "Device", "docs/diagnosis.md (5.x: nodeId)", "sdsId", "nodeId"),
	// Pool settings and SDS maintenance type (powerflex/risk.go; docs/checks.md, docs/diagnosis.md).
	f(config.TypePowerFlex, "StoragePool/instances", "docs/checks.md (pflex_rebuild_disabled)", "rebuildEnabled"),
	f(config.TypePowerFlex, "StoragePool/instances", "docs/checks.md (pflex_rebalance_disabled)", "rebalanceEnabled"),
	f(config.TypePowerFlex, "StoragePool/instances", "docs/diagnosis.md (pf-rebuild-unthrottled)", "rebuildIoPriorityPolicy"),
	f(config.TypePowerFlex, "StoragePool/instances", "docs/diagnosis.md (pf-rebuild-unthrottled)", "rebalanceIoPriorityPolicy"),
	f(config.TypePowerFlex, "StoragePool/instances", "docs/checks.md (pflex_pool_critical)", "capacityAlertCriticalThreshold", "capacityUsageState"),
	f(config.TypePowerFlex, "Sds", "docs/diagnosis.md (pf-sds-maintenance)", "maintenanceType"),
	f(config.TypePowerFlex, "querySelectedStatistics", "docs/checks.md (pflex_pool_critical)", "StoragePool.*.netCapacityInUseInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF, "Volume.*.userDataReadBwc.numOccured"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF, "Volume.*.userDataWriteBwc.totalWeightInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF+" (latency weight in µs)", "Volume.*.userDataSdcReadLatency.totalWeightInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF+" (latency weight in µs)", "Volume.*.userDataSdcWriteLatency.totalWeightInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF, "StoragePool.*.maxCapacityInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF, "StoragePool.*.capacityInUseInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", docPF, "StoragePool.*.capacityAvailableForVolumeAllocationInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", "docs/diagnosis.md", "StoragePool.*.fwdRebuildReadBwc"),
	f(config.TypePowerFlex, "querySelectedStatistics", "docs/diagnosis.md", "StoragePool.*.rebalanceReadBwc"),
	f(config.TypePowerFlex, "querySelectedStatistics", "docs/diagnosis.md", "StoragePool.*.degradedHealthyCapacityInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", "docs/diagnosis.md", "Device.*.avgReadLatencyInMicrosec"),
	// PowerFlex 5.x (Gen2): calls only 5.x systems get ("not asked" on 3.x and 4.x).
	// Pool spHealthState and deviceGroupId show in the "5.x ..." checks instead (not on 3.x/4.x).
	f(config.TypePowerFlex, "Node/instances", docPF+" (5.x storage nodes)", "protectionDomainId"),
	f(config.TypePowerFlex, "metrics/query", docPF+" (5.x numbers)", "timestamps"),
	f(config.TypePowerFlex, "metrics/query", docPF+" (5.x numbers)", "resources.id"),
	f(config.TypePowerFlex, "metrics/query", docPF+" (5.x numbers)", "resources.metrics.values"),
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^host_read_iops$", Label: "5.x metric host_read_iops", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^host_write_bandwidth$", Label: "5.x metric host_write_bandwidth", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^avg_host_read_latency$", Label: "5.x metric avg_host_read_latency", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^avg_host_write_latency$", Label: "5.x metric avg_host_write_latency", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^logical_used$", Label: "5.x metric logical_used", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^physical_used$", Label: "5.x metric physical_used", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^physical_free$", Label: "5.x metric physical_free", Doc: docPF},
	{Source: config.TypePowerFlex, Call: "metrics/query", Keys: []string{"resources.metrics.name"}, Value: "^avg_device_write_latency$", Label: "5.x metric avg_device_write_latency", Doc: docPF},
	f(config.TypePowerFlex, "querySelectedStatistics", "reclaim (planned)", "StoragePool.*.netCapacityInUseInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", "reclaim (planned)", "StoragePool.*.netUnusedCapacityInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", "reclaim (planned)", "VTree.*.netCapacityInUseInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", "reclaim (planned)", "VTree.*.baseNetCapacityInUseInKb"),
	f(config.TypePowerFlex, "querySelectedStatistics", "reclaim (planned)", "VTree.*.snapNetCapacityInUseInKb"),

	// Cisco MDS (NX-API), per show command.
	f(config.TypeMDS, "mds:show interface", docMDS, "interface"),
	f(config.TypeMDS, "mds:show interface", docMDS, "rx_invalid_crc"),
	f(config.TypeMDS, "mds:show interface", docMDS, "rx_bytes"),
	f(config.TypeMDS, "mds:show interface", docMDS, "rx_rate_bytes_ps"),
	f(config.TypeMDS, "mds:show interface", docMDS, "oper_speed", "speed"),
	f(config.TypeMDS, "mds:show interface", docMDS, "port_wwn"),
	f(config.TypeMDS, "mds:show interface counters detailed", docMDS+" (TxWait)", "~txwait"),
	f(config.TypeMDS, "mds:show interface counters detailed", docMDS+" (RxWait)", "~rxwait"),
	f(config.TypeMDS, "mds:show interface counters detailed", docMDS+" (credit loss)", "~creditloss"),
	f(config.TypeMDS, "mds:show interface counters detailed", docMDS, "~timeoutdiscard"),
	f(config.TypeMDS, "mds:show interface counters detailed", "docs/diagnosis.md (slow drain)", "~txb2?b?credittransitionstozero"),
	f(config.TypeMDS, "mds:show interface transceiver details", docMDS+" (optics)", "~(rxpwr|rxpower|rxoptical)"),
	f(config.TypeMDS, "mds:show interface transceiver details", docMDS+" (optics)", "~(txpwr|txpower|txoptical)"),
	f(config.TypeMDS, "mds:show interface transceiver details", docMDS+" (optics)", "~^temp"),
	f(config.TypeMDS, "mds:show interface transceiver details", docMDS+" (optics)", "~warnlo"),
	f(config.TypeMDS, "mds:show interface transceiver details", docMDS+" (optics)", "~(alrmlo|alarmlo)"),
	f(config.TypeMDS, "mds:show system resources", docMDS, "cpu_state_idle"),
	f(config.TypeMDS, "mds:show system resources", docMDS, "memory_usage_total"),
	f(config.TypeMDS, "mds:show system resources", docMDS, "current_memory_status"),
	f(config.TypeMDS, "mds:show system internal flash", docMDS, "~1kblocks"),
	f(config.TypeMDS, "mds:show system internal flash", docMDS, "~^use$"),
	f(config.TypeMDS, "mds:show cores", docMDS+" (empty body = no cores)", "process_name"),
	f(config.TypeMDS, "mds:show cfs lock", docMDS+" (empty = no locks)", "application_name"),
	f(config.TypeMDS, "mds:show zone status", docMDS, "vsan_id"),
	f(config.TypeMDS, "mds:show zone status", docMDS, "session"),
	f(config.TypeMDS, "mds:show fcns database local", docMDS, "fcid"),
	f(config.TypeMDS, "mds:show flogi database", docMDS, "port_name"),
	f(config.TypeMDS, "mds:show flogi database", docMDS, "node_name"),
	f(config.TypeMDS, "mds:show module", docMDS, "modinf"),
	f(config.TypeMDS, "mds:show module", docMDS, "status"),
	f(config.TypeMDS, "mds:show module", docMDS, "sw"),
	f(config.TypeMDS, "mds:show process creditmon credit-loss-events", docMDS+" (may be text-only)", "interface"),
	f(config.TypeMDS, "mds:show process creditmon credit-loss-events", docMDS, "~time"),
	f(config.TypeMDS, "mds:show version", docMDS, "kern_uptm_days"),
	f(config.TypeMDS, "mds:show version", docMDS, "rr_reason"),
	f(config.TypeMDS, "mds:show version", docMDS, "rr_ctime"),
	f(config.TypeMDS, "mds:show version", docMDS, "nxos_ver_str", "sys_ver_str", "kickstart_ver_str"),
	f(config.TypeMDS, "mds:show zoneset active", docMDS, "zone_name"),
	f(config.TypeMDS, "mds:show zoneset active", docMDS, "~wwn"),
	f(config.TypeMDS, "mds:show device-alias database", docMDS, "dev_alias_name"),
	f(config.TypeMDS, "mds:show device-alias database", docMDS, "pwwn"),
	f(config.TypeMDS, "mds:show port-channel database", "docs/portchannel.md", "~^(portchannel|portchannelname|pcname|interface)$"),
	f(config.TypeMDS, "mds:show port-channel database", "docs/portchannel.md", "~^(port|member|memberport)$"),
	f(config.TypeMDS, "mds:show port-channel database", "docs/portchannel.md", "~^(portstatus|status|state|portflag)$"),

	// UCS Manager / Central (XML; attributes are keys).
	f(config.TypeUCS, "aaaLogin", docUCS, "outVersion"),
	f(config.TypeUCS, "lsServer", docUCS+" (Manager)", "lsServer.dn"),
	f(config.TypeUCS, "lsServer", docUCS+" (Manager)", "lsServer.pnDn"),
	f(config.TypeUCS, "vnicFc", docUCS+" (Manager)", "vnicFc.addr"),
	f(config.TypeUCS, "vnicFc", docUCS+" (Manager)", "vnicFc.switchId"),
	f(config.TypeUCS, "computeSystem", docUCS+" (Central)", "computeSystem.id"),
	f(config.TypeUCS, "computeSystem", docUCS+" (Central)", "computeSystem.name"),
	f(config.TypeUCS, "extpolClient", docUCS+" (Central: domain registration, marks a domain stale)", "extpolClient.operState"),
	f(config.TypeUCS, "extpolClient", docUCS+" (Central: domain registration, marks a domain stale)", "extpolClient.id"),
	f(config.TypeUCS, "extpolClient", docUCS+" (Central: suspended domain)", "extpolClient.suspendState"),
	f(config.TypeUCS, "extpolClient", docUCS+" (Central: lost connectivity)", "extpolClient.connectionState"),
	f(config.TypeUCS, "adaptorHostFcIf", docUCS+" (Central)", "adaptorHostFcIf.wwn"),
	f(config.TypeUCS, "adaptorHostFcIf", docUCS+" (Central)", "adaptorHostFcIf.switchId"),
	f(config.TypeUCS, "adaptorHostFcIf", docUCS+" (Central)", "adaptorHostFcIf.vnicDn"),
	f(config.TypeUCS, "fcPIo", docUCS, "fcPIo.dn"),
	f(config.TypeUCS, "fcPIo", docUCS, "fcPIo.wwn"),
	f(config.TypeUCS, "fcPIo", docUCS, "fcPIo.operState"),
	f(config.TypeUCS, "fcPIo", docUCS+" (disabled ports are no uplink)", "fcPIo.adminState"),
	f(config.TypeUCS, "fcPIo", docUCS+" (storage ports are no uplink)", "fcPIo.ifRole"),
	f(config.TypeUCS, "etherSwitchIntFIo", docUCS+" (server ports: IOM fabric port to FI server port)", "etherSwitchIntFIo.peerDn"),
	f(config.TypeUCS, "etherSwitchIntFIo", docUCS+" (server ports)", "etherSwitchIntFIo.operState"),
	f(config.TypeUCS, "etherServerIntFIo", docUCS+" (IOM host port to blade)", "etherServerIntFIo.peerDn"),
	f(config.TypeUCS, "etherErrStats", docUCS+" (server-port counters; Central 2.0+: none)", "etherErrStats.fcs"),
	f(config.TypeUCS, "etherTxStats", docUCS+" (server-port load; Central 2.0+: none)", "etherTxStats.totalBytes"),
	f(config.TypeUCS, "adaptorVnicStats", docUCS+" (VIC vHBA counters; Central 2.0+: none)", "adaptorVnicStats.errorsRx"),

	// OpenShift.
	f(config.TypeOCP, "version", docOCP, "gitVersion"),
	f(config.TypeOCP, "persistentvolumes", docOCP, "spec.csi.driver"),
	f(config.TypeOCP, "persistentvolumes", docOCP, "spec.csi.volumeHandle"),
	f(config.TypeOCP, "persistentvolumes", docOCP+" (Trident FlexVol)", "spec.csi.volumeAttributes.internalName"),
	f(config.TypeOCP, "persistentvolumes", docOCP+" (Trident block or file)", "spec.csi.volumeAttributes.protocol"),
	f(config.TypeOCP, "persistentvolumes", docOCP+" (static FC, often absent)", "spec.fc.wwids"),
	f(config.TypeOCP, "persistentvolumes", docOCP, "spec.claimRef.name"),
	f(config.TypeOCP, "persistentvolumes", docOCP, "spec.capacity.storage"),
	f(config.TypeOCP, "persistentvolumes", docOCP, "status.phase"),
	f(config.TypeOCP, "pods", docOCP, "spec.volumes.persistentVolumeClaim.claimName"),

	// kuparashit exports.
	f("kuparashit", "", "internal/sources/kuparashit", "vc"),
	f("kuparashit", "", docKup+" (HBA WWNs)", "esx.*.pwwns"),
	f("kuparashit", "", "internal/sources/kuparashit", "esx.*.luns"),
	f("kuparashit", "", "internal/sources/kuparashit", "esx.*.cluster"),
	f("kuparashit", "", "docs/ucs.md (FI per host)", "esx.*.fi"),
	{Source: "kuparashit", Keys: []string{"esx.*.~(path|multipath|state|active|policy)"}, Label: "esx per-path state (any key naming path/state)", Doc: docKup + " (per-path state)"},
	{Source: "kuparashit", Keys: []string{"esx.*.~^(multipath|lunpaths|lunsdetail|devices|storagedevices|mpio|pathinfo|paths)$", "luns.~^(psp|pathpolicy|policy)$"},
		Label: "esx per-LUN multipath records (PSP, IOPS limit, SATP, queue depth, paths)", Doc: "docs/multipath.md"},
	{Source: "kuparashit", Keys: []string{"esx.*.~^(hbas|hba|adapters|hbainfo|hbadriver|hbafirmware|hbamodel)$"}, Label: "esx HBA model, driver, firmware", Doc: "docs/multipath.md"},
	f("kuparashit", "", "internal/sources/kuparashit", "vms.*.hostname"),
	f("kuparashit", "", "internal/sources/kuparashit", "vms.*.datastore"),
	f("kuparashit", "", "internal/sources/kuparashit (RDM)", "vms.*.naas"),
	f("kuparashit", "", "internal/sources/kuparashit", "ds.*.naa"),
	f("kuparashit", "", "internal/sources/kuparashit (bytes or \"1.65TB\", binary units)", "ds.*.size"),
	f("kuparashit", "", "internal/sources/kuparashit", "ds.*.cluster"),
}

// ---- checker ----

// Checker indexes the answers of one source instance and decides each
// field's state. Safe for concurrent use.
type Checker struct {
	fields []Field
	vals   []*regexp.Regexp

	mu       sync.Mutex
	answered map[string]bool            // call keys that answered 2xx
	paths    map[string]map[string]bool // call key -> key path -> has a non-empty value
	hits     map[int]bool               // value fields matched
	matched  map[int]map[string]bool    // regexp fields: real keys matched
}

const maxPaths = 50000

// NewChecker checks fields.
func NewChecker(fields []Field) *Checker {
	c := &Checker{fields: fields, answered: map[string]bool{}, paths: map[string]map[string]bool{}, hits: map[int]bool{}, matched: map[int]map[string]bool{}}
	c.vals = make([]*regexp.Regexp, len(fields))
	for i, f := range fields {
		if f.Value != "" {
			c.vals[i] = regexp.MustCompile(f.Value)
		}
	}
	return c
}

// Observe indexes one answered call.
func (c *Checker) Observe(callKey string, tree any) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answered[callKey] = true
	ps := c.paths[callKey]
	if ps == nil {
		ps = map[string]bool{}
		c.paths[callKey] = ps
	}
	c.walk(callKey, ps, nil, tree)
}

func (c *Checker) walk(callKey string, ps map[string]bool, path []string, v any) {
	switch t := v.(type) {
	case map[string]any:
		mapLike := isMapLike(path, t)
		for k, x := range t {
			seg := k
			if mapLike && !isFieldName(k) {
				seg = "*"
			}
			c.walk(callKey, ps, append(path[:len(path):len(path)], seg), x)
		}
		if len(path) > 0 {
			c.mark(ps, path, len(t) > 0)
		}
	case []any:
		for _, x := range t {
			c.walk(callKey, ps, path, x)
		}
		if len(path) > 0 {
			c.mark(ps, path, len(t) > 0)
		}
	case string:
		if len(path) > 0 {
			c.mark(ps, path, strings.TrimSpace(t) != "")
		}
		for i, re := range c.vals {
			if re != nil && !c.hits[i] && strings.Contains(callKey, c.fields[i].Call) && keysMatch(c.fields[i].Keys, path) && re.MatchString(t) {
				c.hits[i] = true
			}
		}
	case nil:
		if len(path) > 0 {
			c.mark(ps, path, false)
		}
	default: // numbers and booleans, zero included, are values
		if len(path) > 0 {
			c.mark(ps, path, true)
		}
	}
}

func (c *Checker) mark(ps map[string]bool, path []string, nonEmpty bool) {
	p := strings.Join(path, "\x00")
	if have, ok := ps[p]; ok || len(ps) < maxPaths {
		ps[p] = have || nonEmpty
	}
}

func keysMatch(keys []string, path []string) bool {
	for _, k := range keys {
		if suffixMatch(strings.Split(k, "."), path) {
			return true
		}
	}
	return false
}

// suffixMatch: the key path ends with want, "*" matching any key and "~re"
// a regexp on the squashed key.
func suffixMatch(want, path []string) bool {
	if len(want) > len(path) {
		return false
	}
	off := len(path) - len(want)
	for i, w := range want {
		p := path[off+i]
		switch {
		case w == "*":
		case strings.HasPrefix(w, "~"):
			if !regexp.MustCompile(w[1:]).MatchString(squash(p)) {
				return false
			}
		case w != p:
			return false
		}
	}
	return true
}

func squash(k string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 32
		}
		return -1
	}, k)
}

// callMatches: Call holds "*" for any one path part.
func callMatches(want, key string) bool {
	if want == "" {
		return true
	}
	if !strings.Contains(want, "*") {
		return strings.Contains(key, want)
	}
	re := regexp.QuoteMeta(want)
	re = strings.ReplaceAll(re, `\*`, `[^/]+`)
	return regexp.MustCompile(re).MatchString(key)
}

// Results gives every field's state.
func (c *Checker) Results() []FieldResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]FieldResult, 0, len(c.fields))
	for i, f := range c.fields {
		out = append(out, c.result(i, func(k string) bool { return callMatches(f.Call, k) }))
	}
	return out
}

// result is field i's state over the call keys match accepts (c.mu held).
func (c *Checker) result(i int, match func(string) bool) FieldResult {
	f := c.fields[i]
	r := FieldResult{Source: f.Source, Field: f.label(), Doc: f.Doc, Status: NotAsked}
	asked := false
	for k := range c.answered {
		if match(k) {
			asked = true
		}
	}
	if !asked {
		return r
	}
	r.Status = Missing
	if f.Value != "" {
		if c.hits[i] {
			r.Status = Found
		}
		return r
	}
	seen := map[string]bool{}
	for k, ps := range c.paths {
		if !match(k) {
			continue
		}
		for p, nonEmpty := range ps {
			path := strings.Split(p, "\x00")
			if !keysMatch(f.Keys, path) {
				continue
			}
			if nonEmpty {
				r.Status = Found
			} else if r.Status == Missing {
				r.Status = Empty
			}
			if hasRegexp(f.Keys) {
				seen[path[len(path)-1]] = true
			}
		}
	}
	if len(seen) > 0 {
		ks := sortedKeys(seen)
		if len(ks) > 6 {
			ks = append(ks[:6], "...")
		}
		r.Detail = "keys " + strings.Join(ks, " ")
	}
	return r
}

func hasRegexp(keys []string) bool {
	for _, k := range keys {
		if strings.Contains(k, "~") {
			return true
		}
	}
	return false
}

// MergeFields folds per-instance results into one row per field for the
// table: "found" when every instance that answered has it, else counts.
func MergeFields(reports []*Report) []FieldResult {
	type agg struct {
		r      FieldResult
		counts map[string]int
		detail map[string]bool
	}
	var order []string
	by := map[string]*agg{}
	for _, rep := range reports {
		for _, fr := range rep.Fields {
			k := fr.Source + "\x00" + fr.Field
			a := by[k]
			if a == nil {
				a = &agg{r: fr, counts: map[string]int{}, detail: map[string]bool{}}
				by[k] = a
				order = append(order, k)
			}
			a.counts[fr.Status]++
			if fr.Detail != "" {
				a.detail[fr.Detail] = true
			}
		}
	}
	out := make([]FieldResult, 0, len(order))
	for _, k := range order {
		a := by[k]
		r := a.r
		if len(a.counts) == 1 {
			for s, n := range a.counts {
				r.Status = s
				if n > 1 {
					r.Status += " (all " + itoa(n) + ")"
				}
			}
		} else {
			var parts []string
			for _, s := range []string{Missing, Empty, Found, NotAsked} {
				if n := a.counts[s]; n > 0 {
					parts = append(parts, s+" "+itoa(n))
				}
			}
			r.Status = strings.Join(parts, ", ")
		}
		ds := sortedKeys(a.detail)
		r.Detail = strings.Join(ds, "; ")
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

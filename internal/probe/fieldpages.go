package probe

// Site assumptions checked on the Sources page (docs/field-checks.md): the
// pages each expected field fills, so a missing field can say what it
// empties. Fields for VAST and ONTAP REST are added here; the rest are in
// fields.go (the probe's list, one registry for both).

import (
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// Pages people read. The main ones (the VM path and the device lists) make
// a Problems entry when a field they need is missing.
const (
	PageVM       = "VM page"
	PageHosts    = "Hosts and VMs"
	PageLUNs     = "LUN list"
	PageDevice   = "Device page"
	PagePath     = "SAN path"
	PageSearch   = "Search"
	PageLatency  = "Latency diagnosis"
	PageHeatmap  = "Heatmap"
	PageCapacity = "Capacity"
	PageReclaim  = "Reclaim"
	PageRepl     = "Replication"
	PageFabric   = "Fabric"
	PageCongest  = "Congestion"
	PageOptics   = "Optics"
	PageSwitch   = "Switch health"
	PageOCP      = "OpenShift"
	PageArrays   = "Arrays"
	PageAdvice   = "Advisories"
	PageRansom   = "Ransomware signals"
	PageMultip   = "Multipath"
	PageSources  = "Sources"
)

// MainPages are the pages a missing field raises a Problem for.
var MainPages = map[string]bool{PageVM: true, PageHosts: true, PageLUNs: true, PageDevice: true, PagePath: true, PageSearch: true}

// pageRule: fields of a source whose call holds Call (and, when set, whose
// key holds Key) fill Pages. The first rule that matches wins.
type pageRule struct {
	Source, Call, Key string
	Pages             []string
}

func pr(src, call, key string, pages ...string) pageRule {
	return pageRule{Source: src, Call: call, Key: key, Pages: pages}
}

var pageRules = []pageRule{
	// Aria
	pr(config.TypeAria, "resources", "", PageVM, PageHosts, PageSearch),
	pr(config.TypeAria, "stats", "", PageVM, PageLatency, PageHeatmap),
	// Unisphere
	pr(config.TypeUnisphere, "version", "", PageSources),
	pr(config.TypeUnisphere, "volumes", "capacity", PageLUNs, PageCapacity, PageReclaim),
	pr(config.TypeUnisphere, "volumes", "allocated", PageLUNs, PageCapacity, PageReclaim),
	pr(config.TypeUnisphere, "volumes", "", PageLUNs, PageDevice, PagePath),
	pr(config.TypeUnisphere, "storage-groups", "reduc", PageRansom),
	pr(config.TypeUnisphere, "storage-groups", "drr", PageRansom),
	pr(config.TypeUnisphere, "storage-groups", "ratio", PageRansom),
	pr(config.TypeUnisphere, "storage-groups", "", PagePath, PageLUNs),
	pr(config.TypeUnisphere, "sloprovisioning/symmetrix", "", PageArrays, PageAdvice),
	pr(config.TypeUnisphere, "ports", "", PagePath, PageFabric),
	pr(config.TypeUnisphere, "srp", "", PageCapacity),
	pr(config.TypeUnisphere, "replication", "", PageRepl),
	pr(config.TypeUnisphere, "performance-categories/StorageGroup", "Capacity", PageCapacity),
	pr(config.TypeUnisphere, "performance-categories/StorageGroup", "", PageVM, PageDevice, PageLatency, PageHeatmap),
	pr(config.TypeUnisphere, "performance-categories/RDF", "", PageRepl, PageLatency),
	pr(config.TypeUnisphere, "performance-categories/SRP", "", PageCapacity, PageLatency),
	pr(config.TypeUnisphere, "performance-categories", "", PageLatency),
	// PowerFlex
	pr(config.TypePowerFlex, "System", "", PageArrays),
	pr(config.TypePowerFlex, "Volume/instances", "vtree", PageReclaim),
	pr(config.TypePowerFlex, "Volume/instances", "genType", PageReclaim),
	pr(config.TypePowerFlex, "Volume/instances", "", PageLUNs, PageDevice, PagePath),
	pr(config.TypePowerFlex, "Sdc", "", PagePath, PageHosts),
	pr(config.TypePowerFlex, "Device", "", PageLatency),
	pr(config.TypePowerFlex, "StoragePool", "", PageLatency, PageArrays), // pool settings: why slow and the risk checks (powerflex/risk.go)
	pr(config.TypePowerFlex, "Sds", "", PageLatency, PageArrays),         // maintenance type
	pr(config.TypePowerFlex, "Node", "", PageArrays),
	pr(config.TypePowerFlex, "querySelectedStatistics", "Volume.", PageVM, PageDevice, PageLatency),
	pr(config.TypePowerFlex, "querySelectedStatistics", "VTree.", PageReclaim),
	pr(config.TypePowerFlex, "querySelectedStatistics", "net", PageReclaim),
	pr(config.TypePowerFlex, "querySelectedStatistics", "Capacity", PageCapacity),
	pr(config.TypePowerFlex, "querySelectedStatistics", "", PageLatency),
	pr(config.TypePowerFlex, "metrics/query", "used", PageCapacity),
	pr(config.TypePowerFlex, "metrics/query", "free", PageCapacity),
	pr(config.TypePowerFlex, "metrics/query", "", PageDevice, PageLatency),
	// MDS
	pr(config.TypeMDS, "show interface transceiver", "", PageOptics),
	pr(config.TypeMDS, "show interface counters", "", PageCongest, PageLatency),
	pr(config.TypeMDS, "show interface", "", PageFabric, PageCongest),
	pr(config.TypeMDS, "creditmon", "", PageCongest),
	pr(config.TypeMDS, "show zone", "", PagePath, PageFabric),
	pr(config.TypeMDS, "show fcns", "", PagePath, PageFabric),
	pr(config.TypeMDS, "show flogi", "", PagePath, PageFabric),
	pr(config.TypeMDS, "show device-alias", "", PagePath, PageFabric),
	pr(config.TypeMDS, "show port-channel", "", PageFabric),
	pr(config.TypeMDS, "", "", PageSwitch),
	// UCS
	pr(config.TypeUCS, "fcPIo", "", PageFabric),
	pr(config.TypeUCS, "extpolClient", "", PageSources),
	pr(config.TypeUCS, "aaaLogin", "", PageSources),
	pr(config.TypeUCS, "", "", PagePath, PageHosts),
	// OpenShift
	pr(config.TypeOCP, "", "", PageOCP),
	// kuparashit
	pr("kuparashit", "", "path", PageMultip, PagePath),
	pr("kuparashit", "", "hba", PageMultip),
	pr("kuparashit", "", "ds.", PageVM, PageCapacity),
	pr("kuparashit", "", "", PageVM, PageHosts, PagePath, PageSearch),
	// VAST
	pr(config.TypeVAST, "clusters", "", PageArrays, PageCapacity),
	pr(config.TypeVAST, "volumes", "used", PageCapacity),
	pr(config.TypeVAST, "volumes", "", PageLUNs, PageDevice, PagePath),
	pr(config.TypeVAST, "blockhosts", "", PagePath, PageHosts),
	pr(config.TypeVAST, "", "", PageCapacity),
	// ONTAP REST
	pr(config.TypeONTAPRest, "cluster/nodes", "", PageArrays),
	pr(config.TypeONTAPRest, "api/cluster", "", PageArrays, PageSources),
	pr(config.TypeONTAPRest, "luns", "space", PageLUNs, PageCapacity),
	pr(config.TypeONTAPRest, "luns", "", PageLUNs, PageDevice, PagePath),
	pr(config.TypeONTAPRest, "lun-maps", "", PagePath),
	pr(config.TypeONTAPRest, "fc/interfaces", "", PagePath, PageFabric),
	pr(config.TypeONTAPRest, "snapmirror", "", PageRepl),
	pr(config.TypeONTAPRest, "", "", PageCapacity),
}

// PagesOf names the pages a field fills (empty: none known).
func PagesOf(f Field) []string {
	keys := strings.Join(f.Keys, " ") + " " + f.Value + " " + f.Label
	for _, r := range pageRules {
		if r.Source != f.Source {
			continue
		}
		if r.Call != "" && !strings.Contains(f.Call, r.Call) {
			continue
		}
		if r.Key != "" && !strings.Contains(strings.ToLower(keys), strings.ToLower(r.Key)) {
			continue
		}
		return r.Pages
	}
	return nil
}

// HarvestPages names the pages a Harvest metric (or a label of it) fills.
func HarvestPages(metric, label string) []string {
	switch {
	case metric == "lun_labels" || metric == "lun_serial_labels":
		return []string{PageLUNs, PageDevice, PagePath}
	case metric == "fc_lif_labels":
		return []string{PagePath, PageFabric}
	case metric == "lun_avg_read_latency" || metric == "lun_avg_write_latency":
		return []string{PageVM, PageDevice, PageLatency}
	case metric == "lun_size" || metric == "lun_size_used":
		return []string{PageLUNs, PageCapacity}
	case metric == "lun_total_ops":
		return []string{PageReclaim}
	case metric == "volume_snapshot_count" || strings.HasPrefix(metric, "snapmirror_"):
		return []string{PageRepl}
	case metric == "volume_total_ops" || metric == "volume_write_latency":
		return []string{PageHeatmap}
	case strings.HasPrefix(metric, "volume_") || strings.HasPrefix(metric, "aggr_space") || metric == "aggr_labels":
		return []string{PageCapacity}
	case strings.HasPrefix(metric, "namespace_"):
		return []string{PageOCP}
	}
	return []string{PageLatency}
}

// HarvestFamily is the object a Harvest metric is about (lun, volume, ...):
// a cluster with no series of a whole family may simply have no such
// objects, so only a metric missing next to others of its family counts.
func HarvestFamily(metric string) string {
	if strings.HasPrefix(metric, "qos_detail_") {
		return "qos_detail"
	}
	f, _, _ := strings.Cut(metric, "_")
	return f
}

// MainOf: the main pages among pages.
func MainOf(pages []string) []string {
	var out []string
	for _, p := range pages {
		if MainPages[p] {
			out = append(out, p)
		}
	}
	return out
}

// FieldLabel is the name a field is shown and exported under.
func (f Field) FieldLabel() string { return f.label() }

// Fields for sources the probe list did not cover (field names: what the
// readers in internal/sources/vast and internal/sources/ontaprest ask for;
// alternatives as the readers try them).
var siteFields = []Field{
	// VAST VMS
	f(config.TypeVAST, "clusters", "internal/sources/vast", "name"),
	f(config.TypeVAST, "clusters", "internal/sources/vast", "sw_version", "build", "version", "sys_version"),
	f(config.TypeVAST, "clusters", "docs/capacity.md", "usable_capacity", "usable_capacity_tb", "usable_capacity_bytes", "physical_space", "physical_space_tb"),
	f(config.TypeVAST, "clusters", "docs/capacity.md", "physical_space_in_use", "physical_space_in_use_tb"),
	f(config.TypeVAST, "clusters", "docs/capacity.md", "drr", "data_reduction_ratio", "drr_text"),
	f(config.TypeVAST, "volumes", "internal/sources/vast", "id"),
	f(config.TypeVAST, "volumes", "internal/sources/vast (device id)", "nguid", "eui", "eui64", "uuid"),
	f(config.TypeVAST, "volumes", "internal/sources/vast", "size", "capacity"),
	f(config.TypeVAST, "volumes", "docs/capacity.md", "used", "used_capacity"),
	f(config.TypeVAST, "volumes", "internal/sources/vast (mapped hosts)", "block_host_ids", "block_hosts", "hosts", "mapped_block_host_count"),
	f(config.TypeVAST, "blockhosts", "internal/sources/vast", "nqn"),
	f(config.TypeVAST, "views", "docs/capacity.md", "path"),
	f(config.TypeVAST, "views", "docs/capacity.md", "logical_capacity", "used_capacity"),
	f(config.TypeVAST, "quotas", "docs/capacity.md", "hard_limit"),
	f(config.TypeVAST, "quotas", "docs/capacity.md", "used_effective_capacity", "used_capacity"),
	f(config.TypeVAST, "views", "docs/vendor/vast.md (QoS, unverified)", "qos_policy_id", "qos_policy"),
	f(config.TypeVAST, "qospolicies", "docs/vendor/vast.md (QoS, unverified)", "name"),
	f(config.TypeVAST, "qospolicies", "docs/vendor/vast.md (QoS, unverified)", "mode", "policy_type"),

	// ONTAP REST (direct, without Harvest)
	f(config.TypeONTAPRest, "api/cluster", "internal/sources/ontaprest", "version.full"),
	f(config.TypeONTAPRest, "cluster/nodes", "internal/sources/ontaprest", "model"),
	f(config.TypeONTAPRest, "luns", "internal/sources/ontaprest", "serial_number"),
	f(config.TypeONTAPRest, "luns", "internal/sources/ontaprest", "location.volume.name"),
	f(config.TypeONTAPRest, "luns", "internal/sources/ontaprest", "space.size"),
	f(config.TypeONTAPRest, "luns", "internal/sources/ontaprest", "space.used"),
	f(config.TypeONTAPRest, "lun-maps", "internal/sources/ontaprest", "igroup.name"),
	f(config.TypeONTAPRest, "lun-maps", "internal/sources/ontaprest", "logical_unit_number"),
	f(config.TypeONTAPRest, "igroups", "internal/sources/ontaprest", "initiators.name"),
	f(config.TypeONTAPRest, "fc/interfaces", "internal/sources/ontaprest", "wwpn"),
	f(config.TypeONTAPRest, "storage/volumes", "docs/capacity.md", "space.size"),
	f(config.TypeONTAPRest, "storage/volumes", "docs/capacity.md", "space.used"),
	f(config.TypeONTAPRest, "aggregates", "docs/capacity.md", "space.block_storage.size"),
	f(config.TypeONTAPRest, "aggregates", "docs/capacity.md", "space.block_storage.used"),
}

func init() {
	baseFields = append(baseFields, siteFields...)
	for _, w := range []string{"clusters", "cnodes", "dnodes", "tenants", "vippools", "views", "quotas", "blockhosts", "qospolicies", // VAST
		"cluster", "nodes", "storage", "aggregates", "luns", "lun-maps", "igroups", "protocols", "san", "network", "fc", "interfaces",
		"namespaces", "snapmirror", "relationships"} { // ONTAP REST
		callWords[w] = true
	}
}

// Expected lists the fields expected from src, with the default stat keys
// and categories when the source has none set (as the config fills them).
func Expected(src config.Source) []Field {
	if src.Type == config.TypeKuparashit {
		return KuparashitFields()
	}
	if src.Type == config.TypeAria && len(src.Aria.StatKeys) == 0 {
		src.Aria.StatKeys = config.DefaultAriaStatKeys
	}
	if src.Type == config.TypeUnisphere && len(src.Unisphere.Categories) == 0 {
		src.Unisphere.Categories = config.DefaultUnisphereCategories
	}
	return FieldsFor(src)
}

// HarvestAlt is the older Harvest name SANset also reads for metric ("" = none).
func HarvestAlt(metric string) string { return harvestAlt[metric] }

package api

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// Where the VM's time goes. Every verdict says, besides its title and detail:
//   - Where: the one place the time is lost (host, fabric, array front end,
//     array back end, array cache, replication, a limit set on purpose, ...),
//   - Evidence: the numbers that put it there, one line each,
//   - Budget: the VM's latency split into host, fabric and array parts, the
//     array part split further where the array says how (ONTAP delay centers,
//     PowerMax SRDF/S time).
//
// The table below maps every cause code to its place. A new cause adds one
// line here (docs/diagnosis.md, "Where the time goes").

// TimeSlice is one part of the VM's latency.
type TimeSlice struct {
	Part   string  // "ESXi host and guest", "SAN fabric", "Array: disks of the aggregate", ...
	Where  string  // one of the where codes below
	Ms     float64 // milliseconds of the VM's latency
	Source string  // how it is measured: "Aria minus array", "SAN Analytics ECT - DAL", "Harvest delay centers", ...
	Cause  bool    `json:",omitempty"` // the part the verdict names
}

// Places, in path order.
const (
	whereHost     = "host"            // guest, vSCSI queue, ESXi kernel queue, HBA driver
	whereFabric   = "fabric"          // FI uplinks, MDS ports, cables, optics
	whereFront    = "array-front-end" // array ports, FE directors, protocol CPU, command slots
	whereCPU      = "array-cpu"       // array node CPU / data processing
	whereCache    = "array-cache"     // write cache / NVRAM / write pending
	whereBack     = "array-back-end"  // disks, pool, rebuilds, drive groups, BE directors
	whereRepl     = "replication"     // SRDF/S, Metro, SnapMirror Sync: each write waits for the remote copy
	whereLimit    = "limit"           // a limit set on purpose (host I/O limit, QoS max)
	whereWorkload = "workload"        // the object's own workload grew: the array does what it is asked
	whereArray    = "array"           // inside the array, part not known
	whereSAN      = "san"             // below the ESXi host (fabric or array), part not known

	whereUnexplained = "unexplained" // the VM's latency no measured layer explains (latency_budget.go)
)

var whereText = map[string]string{
	whereHost:     "In the ESXi host or the guest, before the I/O reaches the SAN",
	whereFabric:   "In the SAN fabric between the host and the array",
	whereFront:    "In the array's front end: its ports and directors that take the I/O in",
	whereCPU:      "In the array's processors",
	whereCache:    "In the array's write cache",
	whereBack:     "In the array's back end: its disks and pool",
	whereRepl:     "In replication: each write waits for the remote array",
	whereLimit:    "A limit set on purpose holds the I/O back",
	whereWorkload: "In the array, because this workload asks more of it than usual",
	whereArray:    "Inside the array",
	whereSAN:      "Below the host: in the fabric or the array",
}

// caseWhere: cause code -> place. Exact codes first, then the longest prefix.
var caseWhere = map[string]string{
	// PowerMax
	"pmax-io-limit":      whereLimit,
	"pmax-fe-director":   whereFront,
	"pmax-fe-port":       whereFront,
	"port-one-of-n":      whereFront,
	"port-all-busy":      whereFront,
	"pmax-pool":          whereBack,
	"pmax-write-pending": whereCache,
	"pmax-srdf-sync":     whereRepl,
	"pmax-group-load":    whereWorkload,
	"pmax-group":         whereArray,
	"pmax-few-devices":   whereArray,
	"host-over-group":    whereHost,
	// PowerMax inside the array (diagnose_pmax_deep.go)
	"pmax-fe-queue":         whereFront,
	"pmax-be-director":      whereBack,
	"pmax-compression":      whereCPU,
	"pmax-drives":           whereBack,
	"pmax-wp-limit":         whereCache,
	"pmax-sg-write-pending": whereCache,
	"pmax-rdf-director":     whereRepl,
	"pmax-srdfa-pacing":     whereRepl,
	"pmax-xcopy":            whereWorkload,
	"pmax-read-miss":        whereBack,
	"pmax-hot-device":       whereArray,
	// PowerFlex
	"pf-rebuild":     whereBack,
	"pf-degraded":    whereBack,
	"pf-rebalance":   whereBack,
	"pf-disk":        whereBack,
	"pf-pool-load":   whereWorkload,
	"pf-sds-network": whereBack,
	"pf-volume":      whereArray,
	// NetApp
	"na-ems-space":     whereArray,
	"na-ems-port":      whereFront,
	"na-ems-lun":       whereArray,
	"na-ems-aggregate": whereBack,
	"na-ems-disk":      whereBack,
	"na-fcp-port":      whereFront,
	"na-misaligned":    whereArray,
	"na-throttle":      whereLimit,
	"na-qosmin":        whereLimit,
	"na-disk":          whereBack,
	"na-suspend":       whereBack,
	"na-nvlog":         whereCache,
	"na-cluster":       whereFront,
	"na-network":       whereFabric,
	"na-data":          whereCPU,
	"na-frontend":      whereCPU,
	"na-sync":          whereRepl,
	"na-cloud":         whereBack,
	"na-node":          whereCPU,
	"na-aggr":          whereBack,
	"na-indirect":      whereFront,
	"na-lun-load":      whereWorkload,
	"na-lun":           whereArray,
	"na-lun-nodetail":  whereArray,
	// NetApp, inside the node (diagnose_ontap_deep.go)
	"na-fcp-link-errors":     whereFront,
	"na-slow-disk":           whereBack,
	"na-snapmirror-transfer": whereBack,
	"na-neighbour":           whereBack,
	"na-back-to-back-cp":     whereBack,
	"na-cpu-kahuna":          whereCPU,
	"na-cpu-wafl":            whereCPU,
	"na-cpu-protocol":        whereFront,
	"na-cpu-raid":            whereBack,
	"na-disks-busy":          whereBack,
	"na-cp-nvlog-full":       whereCache, // NVLog (NVRAM) fills faster than CPs drain it
	"na-cp-deferred-b2b":     whereBack,
	"na-cp-time":             whereBack,
	// Fabric, FI, host
	"path-dead-events": whereFabric,
	"host-queue-full":  whereFront,
	"host-davg":        whereSAN,
	"host-psp-not-rr":  whereHost,
	"vm-iops-limit":    whereHost, // a limit on the VM's virtual disk, applied by ESXi

	// Host and fabric depth (diagnose_hostfab.go)
	"host-lun-qdepth":     whereHost,   // waits in ESXi's device queue, before the HBA
	"host-vm-swap":        whereHost,   // the guest waits for its memory read back from the swap file (diagnose_vmconf.go)
	"host-vm-snapshot":    whereHost,   // delta disks: VMFS sparse-file work in ESXi
	"host-ds-full":        whereHost,   // VMFS out of room: ESXi pauses the VM
	"host-lun-one":        whereSAN,    // one LUN slow below the host: its array object or its paths
	"host-hba-one":        whereFabric, // one HBA's path: the HBA, its FI lane, its switch port
	"fi-pc-imbalance":     whereFabric, // one member of the FI's port-channel carries the load
	"fab-rxwait-host":     whereFabric, // the switch holds the FI's frames back (congestion spreading)
	"fab-noisy-neighbour": whereFabric, // another host fills the array port

	// ESXi log, host side (diagnose_esxlog.go)
	"host-scsi-aborts":          whereSAN,  // commands time out below the host: the LUN, the array or the HBA's lane
	"host-thinprov-space":       whereBack, // the array's thin pool is out of space
	"host-vmfs-heartbeat":       whereSAN,  // heartbeat I/O to the LUN times out or miscompares, paths up
	"host-reservation-conflict": whereHost, // another host holds the reservation; this one retries

	// Array state (diagnose_arrays.go)
	"na-takeover":         whereCPU,  // one node runs the HA pair's work: CPU, NVRAM, ports
	"na-aggr-full":        whereBack, // WAFL hunts for free blocks, CPs run long
	"pmax-srp-full":       whereBack, // the SRP allocates space while each write waits
	"pf-sdc-disconnected": whereSAN,  // the host's SDC sends I/O on a stale map, retried below the host

	// PowerFlex settings and maintenance (diagnose_pflex_risk.go)
	"pf-volume-limit":        whereLimit, // the mapping's limit holds the host's I/O back in the SDC
	"pf-rebuild-unthrottled": whereBack,  // rebuild or rebalance with no limit takes the disks
	"pf-sds-maintenance":     whereBack,  // the SDSs left serve the data of the one in maintenance

	// Fabric path causes (diagnose_fabpath.go)
	"fab-timeout-drops":    whereFabric, // the switch drops frames past the timeout on a port of the path
	"fab-path-aborts":      whereFabric, // I/Os aborted on one host-to-array path
	"fab-write-host-delay": whereFabric, // the host side (HBA, FI) slow to send write data after XFER_RDY
	"fab-link-reset":       whereFabric, // a link of the path re-initialises (OLS/NOS/LRR): in-flight frames lost
	"fab-fec-degrading":    whereFabric, // FEC corrects far more blocks than usual on a link: the optic weakens
	"fab-dirl-active":      whereFabric, // DIRL rate-limits a port of the path (every host behind the FI)

	// OpenShift PVs, on the PV page (diagnose_ocp.go): the node takes the host's place.
	"ocp-node-over-device": whereHost,   // the node's multipath, HBA or iSCSI NIC (or the fabric), array fine
	"ocp-path-lost":        whereFabric, // paths from the node to the array are gone
	"ocp-no-multipath":     whereHost,   // the node runs the LUN on one sd device
	"ocp-node-fenced":      whereHost,   // the node is fenced off its storage
	"ocp-attach-stale":     whereHost,   // the PV is still attached to another node
}

var prefixWhere = []struct{ prefix, where string }{
	{"pmax-", whereArray}, {"pf-", whereArray}, {"na-ems-", whereArray}, {"na-", whereArray}, {"vast-", whereArray},
	{"fab-", whereFabric}, {"fi-", whereFabric}, {"host-", whereHost},
}

func whereOf(code string) string {
	if w, ok := caseWhere[code]; ok {
		return w
	}
	for _, p := range prefixWhere {
		if strings.HasPrefix(code, p.prefix) {
			return p.where
		}
	}
	return ""
}

// explainVerdict fills Where, WhereText, Evidence and Budget on a verdict.
func explainVerdict(d *Diagnosis, v *Verdict) {
	if v.State == "cause" {
		v.Where = whereOf(v.Case)
		v.WhereText = whereText[v.Where]
		v.Evidence = evidence(d, v)
	}
	v.Budget = budget(d, v)
	d.Layers = diagLayers(d) // the same split, as layers and the layer at fault (latency_budget.go)
}

// evidence: the VM's own number, then the bad and warn checks of the step the
// verdict names (bad first), at most 6 lines.
func evidence(d *Diagnosis, v *Verdict) []string {
	var out []string
	vm := d.VM.WriteNow
	kind, norm := "write", d.VM.WriteNormal
	if d.VM.SlowRead {
		vm, kind, norm = d.VM.ReadNow, "read", d.VM.ReadNormal
	}
	if vm != nil {
		out = append(out, fmt.Sprintf("The VM: %s latency %s (%s)", kind, msText(vm), normText(norm)))
	}
	var lines []struct {
		bad  bool
		text string
	}
	for _, h := range d.Hops {
		if h.Key != v.Layer {
			continue
		}
		for _, it := range h.Items {
			for _, c := range it.Checks {
				if c.State != "bad" && c.State != "warn" {
					continue
				}
				lines = append(lines, struct {
					bad  bool
					text string
				}{c.State == "bad", evidenceLine(it, c)})
			}
		}
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].bad && !lines[j].bad })
	seen := map[string]bool{}
	for _, l := range lines {
		if len(out) >= 6 {
			break
		}
		if !seen[l.text] {
			seen[l.text] = true
			out = append(out, l.text)
		}
	}
	return out
}

// arrayReadRT: the slowest read latency among the VM's array objects (PowerMax
// group read response, PowerFlex volume and NetApp LUN read latency).
func arrayReadRT(d *Diagnosis) *float64 {
	var w *float64
	for _, h := range d.Hops {
		if !slices.Contains(arrayHops, h.Key) {
			continue
		}
		for _, it := range h.Items {
			for _, c := range it.Checks {
				if strings.HasPrefix(c.Label, "Read ") && c.Unit == "ms" && c.Now != nil && (w == nil || *c.Now > *w) {
					w = c.Now
				}
			}
		}
	}
	if w == nil {
		return arrayRT(d)
	}
	return w
}

func evidenceLine(it DiagItem, c Check) string {
	s := it.Name + ": " + lowerFirst(c.Label) + " " + valText(c.Now, unitWord(c.Unit))
	if c.Unit == "text" && c.Now == nil && c.Note != "" { // a setting or state in words (diagnose_pflex_risk.go)
		return it.Name + ": " + lowerFirst(c.Label) + " " + c.Note
	}
	var extra []string
	if c.Normal != nil {
		extra = append(extra, "normally "+valText(c.Normal, unitWord(c.Unit)))
	}
	if c.Bad > 0 && c.Unit != "x" {
		extra = append(extra, "limit "+valText(&c.Bad, unitWord(c.Unit)))
	}
	if c.Bad > 0 && c.Warn > 0 && c.Warn < c.Bad && c.Unit != "x" { // the step marks it from its warning level: both, so the two pages agree
		extra[len(extra)-1] += ", warning from " + valText(&c.Warn, unitWord(c.Unit))
	}
	if c.Note != "" && len(c.Note) < 90 && !(c.Bad > 0 && strings.Contains(c.Note, "limit")) {
		extra = append(extra, c.Note)
	}
	if len(extra) > 0 {
		s += " (" + strings.Join(extra, "; ") + ")"
	}
	return s
}

func unitWord(u string) string {
	switch u {
	case "iops":
		return "IOPS"
	case "count", "x":
		return ""
	}
	return u
}

// budget is the diagnosis bar: the shared split (splitLayers,
// latency_budget.go) as time slices, the array part split further by the
// array's own breakdown where there is one (arrayParts). A layer with no
// number gets no slice; what no layer explains is its own "unexplained"
// slice. nil when the VM or its array has no latency.
func budget(d *Diagnosis, v *Verdict) []TimeSlice {
	in, ok := layerInOf(d)
	if !ok || in.Array == nil {
		return nil
	}
	sp := splitLayers(in)
	where := v.Where
	host, path, arr, un := sp.layer(layerHost), sp.layer(layerPath), sp.layer(layerArray), sp.layer(layerUnexplained)
	var out []TimeSlice
	unMs := 0.0
	if un.Ms != nil {
		unMs = *un.Ms
	}
	// A host or fabric cause marks its measured layer, and the unexplained
	// part too when that is larger (the guest, and the HBA, FI and link to
	// the switch that SAN Analytics does not see, sit in it).
	mark := func(l Layer, w string) (bool, bool) {
		if where != w {
			return false, false
		}
		if l.Ms == nil {
			return false, true
		}
		return true, unMs > *l.Ms
	}
	markUn := false
	if host.Ms != nil {
		c, u := mark(host, whereHost)
		markUn = markUn || u
		out = append(out, TimeSlice{Part: "ESXi host (kernel and queue)", Where: whereHost, Ms: *host.Ms, Source: host.Source, Cause: c})
	} else if _, u := mark(host, whereHost); u {
		markUn = true
	}
	if path.Ms != nil {
		c, u := mark(path, whereFabric)
		markUn = markUn || u
		out = append(out, TimeSlice{Part: "SAN fabric", Where: whereFabric, Ms: *path.Ms, Source: path.Source, Cause: c})
	} else if _, u := mark(path, whereFabric); u {
		markUn = true
	}
	if unMs > 0 {
		out = append(out, TimeSlice{Part: "Unexplained (not measured)", Where: whereUnexplained, Ms: unMs, Source: un.Source, Cause: markUn})
	}
	a := *arr.Ms
	parts := arrayParts(d, a)
	if len(parts) == 0 {
		parts = []TimeSlice{{Part: "Array", Where: whereArray, Ms: round2(a), Source: "the array's own response time"}}
	}
	// One part carries the cause: the largest of the verdict's place, or the
	// array as a whole when the array's split does not name that place.
	best := -1
	for i, p := range parts {
		if where != "" && p.Where == where && (best < 0 || p.Ms > parts[best].Ms) {
			best = i
		}
	}
	if best < 0 && len(parts) == 1 && where != "" && where != whereHost && where != whereFabric && where != whereSAN {
		best = 0
	}
	if best >= 0 {
		parts[best].Cause = true
	}
	return append(out, parts...)
}

// arrayParts splits the array's latency a by the array's own breakdown.
// ONTAP: the volume's delay centers (Harvest WorkloadDetail), scaled to a.
// PowerMax: SRDF/S write time is the replication part of the write response.
func arrayParts(d *Diagnosis, a float64) []TimeSlice {
	if p := pmaxDeepParts(d, a); len(p) > 0 { // read hits and misses, limit, SRDF/A pacing (diagnose_pmax_deep.go)
		return p
	}
	var out []TimeSlice
	for _, h := range d.Hops {
		switch h.Key {
		case "na-where":
			var sum float64
			type dc struct {
				name, code string
				ms         float64
			}
			var dcs []dc
			vol := ""
			for _, it := range h.Items {
				if vol == "" {
					vol = it.Sub
				}
				if it.Sub != vol { // one volume: the first, the slowest LUN's
					continue
				}
				if c := findCheck(&it, "Time spent here"); c != nil && c.Now != nil {
					dcs = append(dcs, dc{it.Name, strings.TrimPrefix(it.Link, "#"), *c.Now})
					sum += *c.Now
				}
			}
			if sum <= 0 {
				continue
			}
			for _, x := range dcs {
				ms := a * x.ms / sum
				if ms < 0.05 {
					continue
				}
				out = append(out, TimeSlice{Part: "NetApp: " + x.name, Where: whereOf("na-" + x.code), Ms: round2(ms), Source: "ONTAP delay centers (Harvest), scaled to the LUN's latency"})
			}
			return out
		case "group":
			for _, it := range h.Items {
				if c := findCheck(&it, "SRDF/S write time"); c != nil && c.Now != nil && *c.Now > 0 && !d.VM.SlowRead {
					r := math.Min(*c.Now, a)
					return []TimeSlice{
						{Part: "PowerMax: local (front end, cache, back end)", Where: whereArray, Ms: round2(a - r), Source: "write response minus SRDF/S time (Unisphere)"},
						{Part: "PowerMax: SRDF/S remote write", Where: whereRepl, Ms: round2(r), Source: "RDF group response time (Unisphere)"},
					}
				}
			}
		}
	}
	return out
}

package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/analysis"
)

// How the verdict is reached (docs/diagnosis.md, "How the verdict is reached").
//
//  1. Candidates: every rule that fires is recorded (diagVerdict's set), in
//     rule order, with the hop it names. A rule only fires on a measured check
//     past its limit; a candidate whose own step has no bad or warn check is
//     dropped, except the first one (kept, low confidence).
//  2. Folded: a catch-all or coarse finding is dropped when a finer one of the
//     same place fired ("storage group slow" when "XCOPY floods the group" did).
//  3. Chronic: a candidate whose number is no higher than its 4-week normal,
//     or whose series stayed flat while the VM's latency rose, was there
//     before the VM slowed: ruled out (kept, low, when it is the only one).
//  4. Share: the milliseconds of the VM's latency its place carries, from the
//     budget (host, fabric, array, and the array's own split).
//  5. Side effects: a candidate downstream of another that fired (caseDeps)
//     is a side effect of it, unless it rose first (timing).
//  6. The top: among the rest, the largest share; candidates within 80% of
//     it are a tie, and the first in rule order wins the tie.
//  7. Roles and confidence (rankConfidence).

// cand is one rule that fired.
type cand struct {
	key, code, title, detail string
	next                     []string
	order                    int
}

// candTiming: when a candidate's series rose, against the VM's latency.
type candTiming struct {
	Rose  bool    // a clear step up in the window
	Flat  bool    // no step: as high (or low) all window
	AtMin float64 // minutes from the window start to its rise
}

// rankedCand is a candidate after weighing.
type rankedCand struct {
	cand
	where    string
	share    float64 // ms of the VM's latency
	pct      float64
	strength string // bad | warn | "" (no own check past its limit)
	evidence []string
	lead     *Check
	role     string
	of       string // side-effect: the upstream code
	timing   string
	conf     string
	why      string
	out      string // ruled out: why
	stale    bool   // as high before the VM slowed, kept for want of a fresher candidate
}

// catchAll codes say "slow, and nothing more precise fired": low confidence by nature.
var catchAll = map[string]string{
	"host-guest":      "What happens inside the host and the guest: esxtop DAVG/KAVG/QAVG per LUN and the guest's own disk queue are not read.",
	"pmax-group":      "Where inside the array the group's time goes: per-device latency, and what SnapVX or replication costs (Unisphere has no number for them).",
	"na-lun":          "Why ONTAP is slow for this LUN: no delay center, node or aggregate is past its limit; QoS, SnapMirror and efficiency jobs per volume are not read.",
	"na-lun-nodetail": "ONTAP's delay centers for the LUN's volume (Harvest WorkloadDetailVolume template is off).",
	"pf-volume":       "The network between the host and the SDSs, and SDS CPU: PowerFlex does not report them.",
	"host-davg":       "Below the host: the array's or the fabric's numbers for this LUN.",
	"vast-volume":     "Where inside the VAST cluster the volume's time goes.",
}

// caseCoarse: a coarse finding -> the finer findings that replace it when
// both fire (the same place, said more precisely). Prefix patterns end in "*".
var caseCoarse = map[string][]string{
	"pmax-group":      {"pmax-*", "@array"},
	"pmax-pool":       {"pmax-drives", "pmax-be-director", "pmax-compression"},
	"pmax-srdf-sync":  {"pmax-rdf-director"},
	"na-lun":          {"na-*", "@array"},
	"na-lun-nodetail": {"na-*", "@array"},
	"na-node":         {"na-cpu-*"},
	"na-aggr":         {"na-disks-busy", "na-slow-disk", "na-back-to-back-cp"},
	// Consistency points (netapp_pressure.go): "in CPs most of the time" and
	// "deferred back-to-back" are the general and the milder forms of the
	// finer CP findings.
	"na-cp-time":         {"na-back-to-back-cp", "na-cp-deferred-b2b", "na-cp-nvlog-full"},
	"na-cp-deferred-b2b": {"na-back-to-back-cp"},
	"pf-volume":          {"pf-*", "@array"},
	"vast-volume":        {"vast-*", "@array"},
	"host-davg":          {"@array", "@fabric", "host-lun-one"},
	"host-guest":         {"host-*"},
	"fab-between":        {"fab-*", "fi-*"},
	"fab-fec-degrading":  {"fab-crc"}, // FEC no longer corrects: the CRC finding says it (diagnose_linkfab.go)
	// The same finding from two rules: counted once, under the more precise.
	"pmax-fe-port":      {"port-one-of-n", "port-all-busy"},
	"pf-degraded":       {"pf-rebuild"},
	"fi-fault":          {"fi-uplink-down", "fi-port-errors"},
	"host-peer-outlier": {"host-wide"},
	// PowerFlex settings (diagnose_pflex_risk.go): the rebuild or rebalance
	// that runs with no limit on its I/O is the same finding, said with why it hurts.
	"pf-rebuild":   {"pf-rebuild-unthrottled"},
	"pf-rebalance": {"pf-rebuild-unthrottled"},
	// One slow HBA and the errors UCS counts on its blade side are one finding:
	// the host's end of that path (the HBA, its VIC lane, IOM and FI server port).
	"fi-server-link": {"host-hba-one"},
}

// caseDeps: upstream -> downstream along the I/O path and inside the arrays.
// When both fire, the downstream is a side effect of the upstream unless it
// rose first. "@array" is any candidate inside an array, "@fabric" any in
// the fabric; "*" ends a prefix.
var caseDeps = []struct {
	up, down []string
	why      string
}{
	{[]string{"pmax-xcopy", "pmax-group-load"}, []string{"pmax-fe-queue", "pmax-fe-director", "pmax-fe-port", "port-*", "pmax-be-director", "pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending", "pmax-read-miss", "pmax-hot-device"},
		"the extra I/O fills the array's front end, cache and back end"},
	{[]string{"pmax-fe-director"}, []string{"pmax-fe-port", "pmax-fe-queue", "port-*"}, "a busy director slows its own ports and queues"},
	{[]string{"pmax-drives"}, []string{"pmax-be-director", "pmax-compression", "pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending", "pmax-pool", "pmax-read-miss"},
		"slow drives keep the back end busy and the cache full of writes not yet destaged"},
	{[]string{"pmax-be-director", "pmax-compression"}, []string{"pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending", "pmax-pool"}, "a busy back end destages slowly, so writes pile up in cache"},
	{[]string{"pmax-rdf-director", "pmax-srdf-sync", "pmax-srdfa-pacing"}, []string{"pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending"}, "writes wait in cache for the remote array"},
	{[]string{"fab-noisy-neighbour"}, []string{"port-one-of-n", "port-all-busy", "pmax-fe-port", "fab-slow-drain-array", "fab-overload"}, "another host fills the array port"},
	{[]string{"na-slow-disk", "na-disks-busy", "na-ems-disk", "na-ems-aggregate"}, []string{"na-back-to-back-cp", "na-cp-deferred-b2b", "na-cp-time", "na-suspend", "na-disk", "na-aggr", "na-nvlog"}, "slow disks make consistency points late, so writes wait"},
	{[]string{"na-snapmirror-transfer", "na-neighbour"}, []string{"na-cpu-*", "na-disks-busy", "na-aggr", "na-node", "na-data", "na-disk", "na-back-to-back-cp", "na-cp-*", "na-suspend"},
		"the transfer or the neighbour loads the node's CPU and the aggregate's disks"},
	{[]string{"na-lun-load"}, []string{"na-node", "na-cpu-*", "na-aggr", "na-disks-busy", "na-data", "na-disk", "na-cp-nvlog-full"}, "the LUN's own extra I/O loads the node and aggregate"},
	// Consistency points: a write surge (NVLog-full CPs) or late CPs (the
	// aggregate past its optimal point, a busy WAFL or RAID CPU) end in
	// back-to-back CPs, and writes wait in WAFL suspends.
	{[]string{"na-cp-nvlog-full"}, []string{"na-back-to-back-cp", "na-cp-deferred-b2b", "na-cp-time", "na-suspend", "na-nvlog"}, "writes come in faster than consistency points finish, so the next CP waits for this one"},
	{[]string{"na-aggr"}, []string{"na-back-to-back-cp", "na-cp-deferred-b2b", "na-cp-time", "na-suspend"}, "an aggregate past its optimal point writes each consistency point late"},
	{[]string{"na-cpu-wafl", "na-cpu-raid", "na-cpu-kahuna"}, []string{"na-cp-time", "na-cp-deferred-b2b"}, "a busy CPU builds each consistency point slowly"},
	{[]string{"na-back-to-back-cp", "na-cp-deferred-b2b", "na-cp-time"}, []string{"na-suspend", "na-nvlog"}, "writes wait while consistency points run into each other"},
	{[]string{"pf-rebuild", "pf-degraded", "pf-rebalance"}, []string{"pf-disk", "pf-pool-load", "pf-sds-network"}, "rebuild traffic keeps the disks and the SDS network busy"},
	{[]string{"fab-crc"}, []string{"path-dead-events"}, "bit errors corrupt frames and take paths down"},
	// One weak optic shows both: corrupt credit returns lose credits, corrupt
	// frames count as CRC errors. A credit-loss recovery stalls the whole
	// link for about a second; a CRC error costs one I/O: the recoveries lead.
	{[]string{"fab-credit-loss"}, []string{"fab-crc", "fi-port-errors"}, "the same weak optic that loses the credits corrupts a few frames too; the credit-loss stalls are what freeze the I/O"},
	{[]string{"fab-credit-loss", "fab-slow-drain-host", "fab-slow-drain-array", "fab-overload", "fab-rxwait-host", "fi-*"}, []string{"host-queue", "host-kavg", "host-lun-one", "host-hba-one", "port-one-of-n"},
		"I/O waiting in the fabric fills the host's queues"},
	{[]string{"host-hba-one"}, []string{"fab-slow-drain-host", "fab-rxwait-host", "port-one-of-n"}, "one slow HBA shows on its own path's ports"},
	{[]string{"host-hba-one"}, []string{"host-wide", "host-peer-outlier"}, "every VM of the host sends half its I/O down the slow HBA, so they all slow down"},
	{[]string{"fi-uplink-down"}, []string{"fab-overload", "fi-uplink-busy", "fab-slow-drain-host"}, "with an uplink down the ones left carry its load"},
	{[]string{"host-psp-not-rr"}, []string{"port-one-of-n", "pmax-fe-port", "host-hba-one", "fab-overload"}, "one path carries all the I/O, so its HBA and ports are busy"},
	{[]string{"lun-masking"}, []string{"path-dead-events", "port-one-of-n", "host-hba-one", "host-queue", "host-kavg"}, "the HBA left out of the group loses every path, and the other HBA carries all the I/O"},
	{[]string{"path-dead-events"}, []string{"port-one-of-n", "pmax-fe-port", "host-hba-one", "host-queue", "host-kavg"}, "the paths left carry all the I/O"},
	{[]string{"@array"}, []string{"host-queue", "host-queue-full", "host-kavg", "host-lun-one", "host-wide"},
		"the host's queues fill because the array answers slowly, and the host's other VMs wait on the same array"},
	{[]string{"host-queue-full"}, []string{"host-queue", "host-kavg"}, "the array refuses commands, so they queue in the host"},
	{[]string{"host-lun-qdepth"}, []string{"host-kavg", "host-queue"}, "a small device queue makes I/O wait in ESXi"},
	{[]string{"fi-uplink-down"}, []string{"fi-uplink-busy", "fi-pc-imbalance"}, "the uplinks left carry the load of the ones down"},
	// Fabric path causes (diagnose_fabpath.go): a congested or erroring port
	// drops frames, dropped or corrupt frames end in aborted I/Os.
	{[]string{"fab-slow-drain-host", "fab-slow-drain-array", "fab-credit-loss", "fab-overload"}, []string{"fab-timeout-drops"}, "frames that wait too long for credits are dropped"},
	{[]string{"fab-crc", "fab-credit-loss", "fab-timeout-drops", "fab-slow-drain-host", "fab-slow-drain-array", "fab-overload", "fi-port-errors"}, []string{"fab-path-aborts"},
		"dropped or corrupt frames end in aborted I/Os"},
	{[]string{"fab-slow-drain-host", "fab-rxwait-host", "host-hba-one", "fi-uplink-busy", "fi-pc-imbalance", "fi-uplink-down"}, []string{"fab-write-host-delay"}, "a congested or slow host side sends write data late"},
	{[]string{"fab-timeout-drops", "fab-path-aborts", "fab-write-host-delay"}, []string{"host-queue", "host-kavg", "host-lun-one", "port-one-of-n"}, "I/O retried or waiting in the fabric fills the host's queues"},
	// Link causes (diagnose_linkfab.go): credit loss recovers with a link
	// reset; a degrading optic ends in resets; resets lose frames in flight;
	// a slow-drain device makes DIRL slow the whole port.
	{[]string{"fab-credit-loss", "fab-crc", "fab-fec-degrading"}, []string{"fab-link-reset"}, "the link is reset to recover from lost credits or bad bits"},
	{[]string{"fab-link-reset", "fab-fec-degrading"}, []string{"fab-path-aborts", "fab-timeout-drops", "path-dead-events", "host-scsi-aborts"}, "frames lost on the link end in aborted I/Os"},
	{[]string{"fab-slow-drain-host", "fab-slow-drain-array"}, []string{"fab-dirl-active"}, "the switch rate-limits the port of the slow device"},
	{[]string{"fab-link-reset", "fab-fec-degrading", "fab-dirl-active"}, []string{"host-queue", "host-kavg", "host-lun-one", "port-one-of-n", "fab-write-host-delay"},
		"I/O retried or held back on the link fills the host's queues"},
	{[]string{"@fabric", "host-psp-not-rr"}, []string{"host-wide", "host-peer-outlier"}, "every VM behind that path waits, so the host stands out from its peers"},
	// VM configuration (diagnose_vmconf.go).
	{[]string{"host-vm-snapshot"}, []string{"host-queue", "host-kavg"}, "every I/O to a delta disk costs more in ESXi, so its queue fills"},
	{[]string{"host-vm-swap"}, []string{"host-wide", "host-peer-outlier", "host-queue"}, "a host short of memory swaps its VMs to the same datastores, so they all slow down"},
	{[]string{"host-vm-snapshot"}, []string{"host-ds-full"}, "the snapshot's delta files grow and fill the datastore"},
	// ESXi log, host side (diagnose_esxlog.go): a full thin pool, a held
	// reservation or a failing heartbeat make commands wait and time out.
	{[]string{"host-thinprov-space", "host-reservation-conflict", "host-vmfs-heartbeat"}, []string{"host-scsi-aborts", "host-queue", "host-kavg", "host-wide", "host-peer-outlier", "host-lun-one", "host-davg"},
		"commands the array refuses or does not answer are retried and time out in the host"},
	{[]string{"path-dead-events", "host-queue-full", "@array", "@fabric"}, []string{"host-scsi-aborts"}, "commands time out while paths fail or the array answers slowly, and ESXi aborts them"},
	{[]string{"host-scsi-aborts"}, []string{"host-queue", "host-kavg", "host-wide", "host-peer-outlier", "host-lun-one", "host-davg"}, "aborted commands wait for their timeout and are retried, so the host's queues fill"},
	// Array state (diagnose_arrays.go): a takeover, a full aggregate or SRP,
	// an SDC cut off from the MDM explain what the busy-ness rules see.
	{[]string{"na-takeover"}, []string{"na-node", "na-cpu-*", "na-back-to-back-cp", "na-cp-*", "na-suspend", "na-nvlog", "na-data", "na-frontend", "na-fcp-port", "na-indirect", "na-disks-busy", "na-aggr", "path-dead-events", "port-one-of-n"},
		"one node carries both nodes' work, and the paths through the taken-over node are gone"},
	{[]string{"na-aggr-full"}, []string{"na-back-to-back-cp", "na-cp-*", "na-aggr", "na-disks-busy", "na-suspend", "na-disk"}, "with little free space each consistency point reads before it writes and runs long"},
	{[]string{"pmax-srp-full"}, []string{"pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending", "pmax-pool"}, "writes wait for the array to allocate space, so they pile up in cache"},
	{[]string{"pf-sdc-disconnected"}, []string{"pf-sds-network", "pf-pool-load", "host-queue", "host-kavg"}, "I/O sent on a stale map fails and is retried"},
	{[]string{"pf-sdc-disconnected"}, []string{"host-wide", "host-peer-outlier", "host-davg", "pf-rebalance"}, "the host's client is the one cut off, so every VM of that host waits on retries while the pool's own work goes on"},
	// OpenShift PVs (diagnose_ocp.go): a node with paths gone, no multipath or fenced explains its wait.
	{[]string{"ocp-path-lost", "ocp-no-multipath", "ocp-node-fenced"}, []string{"ocp-node-over-device"}, "the node's I/O to the PV runs on fewer paths, or none"},
	// PowerFlex settings and maintenance (diagnose_pflex_risk.go).
	{[]string{"pf-volume-limit"}, []string{"host-queue", "host-kavg", "host-wide", "host-lun-one", "host-davg"}, "I/O held back at the cap waits in the host's queues"},
	{[]string{"pf-rebuild-unthrottled"}, []string{"pf-disk", "pf-pool-load", "pf-sds-network", "pf-degraded"}, "the unthrottled rebuild keeps the disks and the SDS network busy"},
	{[]string{"pf-sds-maintenance"}, []string{"pf-disk", "pf-pool-load", "pf-sds-network", "pf-rebalance", "pf-rebuild", "pf-degraded", "pf-rebuild-unthrottled"},
		"the SDSs left carry the data of the one in maintenance and copy its changes back"},
}

// candLabels: the check a code rests on (the hop is the candidate's key).
// Codes not listed use every bad or warn check of their hop.
var candLabels = map[string][]string{
	"pmax-io-limit": {"Time over its host I/O limit"}, "pmax-fe-director": {"Busy"}, "pmax-fe-port": {"Busy"},
	"pmax-fe-queue": {"Queue depth used"}, "pmax-pool": {"Pool response"}, "pmax-be-director": {"Back-end busy"},
	"pmax-compression": {"Back-end busy", "Compressed requests"}, "pmax-drives": {"Drive response time"},
	"pmax-write-pending": {"Cache write pending"}, "pmax-wp-limit": {"Write-pending limit hits"},
	"pmax-sg-write-pending": {"Group write pending"}, "pmax-rdf-director": {"SRDF director busy"},
	"pmax-srdf-sync": {"SRDF/S"}, "pmax-srdfa-pacing": {"SRDF/A write pacing"}, "pmax-xcopy": {"VAAI XCOPY"},
	"pmax-read-miss": {"Read cache hits"}, "pmax-hot-device": {"Slowest device"}, "pmax-group-load": {"IOPS"},
	"pmax-group": {"Write response", "Read response"}, "host-over-group": {"VM minus array"}, "host-guest": {"VM minus array"},
	"host-queue": {"Outstanding I/O"}, "vm-iops-limit": {"Virtual disk IOPS limit"}, "host-cpu": {"CPU ready"}, "host-wide": {"Other VMs on this host"},
	"host-peer-outlier": {"This host against other hosts"}, "host-psp-not-rr": {"Path policy"},
	"host-kavg": {"KAVG", "QAVG"}, "host-davg": {"DAVG"}, "host-lun-qdepth": {"Device queue depth"},
	"host-lun-one": {"Against the VM's other LUNs"}, "host-hba-one": {"Latency through this HBA"},
	"fab-credit-loss": {"Credit loss"}, "fab-slow-drain-host": {"TxWait"}, "fab-slow-drain-array": {"TxWait"},
	"fab-overload": {"Utilisation", "TxWait"}, "fab-crc": {"CRC errors"}, "fab-rxwait-host": {"RxWait"},
	"fab-noisy-neighbour": {"Busiest other host"}, "fab-between": {"Between host and array"},
	// Fabric path causes (diagnose_fabpath.go).
	"fab-timeout-drops": {"Timeout discards, last hour"}, "fab-path-aborts": {"Aborted or failed I/Os"},
	"fab-write-host-delay": {"Write data wait on the host side"},
	// Link causes (diagnose_linkfab.go).
	"fab-link-reset": {"Link resets"}, "fab-fec-degrading": {"FEC corrected blocks"}, "fab-dirl-active": {"DIRL rate limit"},

	"pmax-few-devices": {"Of which in the array"}, "host-queue-full": {"QUEUE FULL"},
	"pf-rebuild": {"Rebuild traffic"}, "pf-degraded": {"Data not fully protected"}, "pf-rebalance": {"Rebalance traffic"},
	"pf-disk": {"Slowest disk"}, "pf-pool-load": {"IOPS"}, "pf-sds-network": {"Write latency"}, "pf-volume": {"Write latency"},
	"na-fcp-port": {"FC target port queue full"}, "na-misaligned": {"Misaligned writes"}, "na-node": {"Node CPU headroom", "Node latency"},
	"na-aggr": {"Aggregate", "Latency of aggregate"}, "na-indirect": {"I/O through the partner node"}, "na-lun-load": {"IOPS"},
	"na-lun": {"Write latency"}, "na-lun-nodetail": {"Write latency"}, "na-fcp-link-errors": {"FC port link errors"},
	"na-slow-disk": {"Busiest disk"}, "na-snapmirror-transfer": {"SnapMirror transfer running"},
	"na-neighbour": {"Neighbour volume IOPS"}, "na-back-to-back-cp": {"Back-to-back consistency points"},
	"na-cpu-kahuna": {"Serialized work (kahuna", "Busiest CPU domain"}, "na-cpu-wafl": {"Busiest CPU domain"},
	"na-cpu-protocol": {"Busiest CPU domain"}, "na-cpu-raid": {"Busiest CPU domain"}, "na-disks-busy": {"Aggregate disk busy"},
	"na-cp-nvlog-full": {"CPs started by a full NVLog", "Time in consistency points"}, "na-cp-deferred-b2b": {"Deferred back-to-back"},
	"na-cp-time": {"Time in consistency points"},
	// VM configuration from vCenter (diagnose_vmconf.go).
	"host-vm-swap": {"Memory swapped in"}, "host-vm-snapshot": {"Running on a snapshot"},
	"host-ds-full": {"Datastore free space"},

	// ESXi log (diagnose_events.go, diagnose_esxlog.go)
	"path-dead-events": {"Paths dead", "All paths down"}, "lun-masking": {"Masking"}, "host-scsi-aborts": {"Commands aborted"},
	"host-thinprov-space": {"Array thin pool"}, "host-vmfs-heartbeat": {"VMFS heartbeat"},
	"host-reservation-conflict": {"Reservation conflicts"},
	// Array state (diagnose_arrays.go)
	"na-takeover": {"Nodes' work it carries"}, "na-aggr-full": {"Aggregate space used"},
	"pmax-srp-full": {"SRP space used"}, "pf-sdc-disconnected": {"Volumes behind a disconnected SDC"},
	// OpenShift PVs (diagnose_ocp.go; evidence lines of the PV page)
	"ocp-node-over-device": {"Node await"}, "ocp-path-lost": {"Paths on"}, "ocp-no-multipath": {"Multipath devices on"},
	"ocp-node-fenced": {"Taint on"}, "ocp-attach-stale": {"Attached to"},
	// PowerFlex settings and maintenance (diagnose_pflex_risk.go)
	"pf-volume-limit": {"Share of its host limit"}, "pf-rebuild-unthrottled": {"Rebuild I/O priority", "Rebalance I/O priority"},
	"pf-sds-maintenance": {"SDS in instant maintenance"},
}

// lowerIsWorse: checks where a drop is the problem (no "as high as normal" test).
// ("Node CPU headroom used" is not one: more of it used is worse.)
var lowerIsWorse = []string{"Read cache hits"}

func codeIn(code string, pats []string) bool {
	for _, p := range pats {
		switch {
		case p == "@array":
			if arrayWhere(whereOf(code)) {
				return true
			}
		case p == "@fabric":
			if whereOf(code) == whereFabric {
				return true
			}
		case strings.HasSuffix(p, "*"):
			if strings.HasPrefix(code, strings.TrimSuffix(p, "*")) {
				return true
			}
		case p == code:
			return true
		}
	}
	return false
}

// arrayWhere: a place inside an array.
func arrayWhere(w string) bool {
	return in(w, whereFront, whereCPU, whereCache, whereBack, whereRepl, whereLimit, whereWorkload, whereArray)
}

// depOf: why up is upstream of down ("" when it is not).
func depOf(up, down string) string {
	if up == down {
		return ""
	}
	for _, d := range caseDeps {
		if codeIn(up, d.up) && codeIn(down, d.down) {
			return d.why
		}
	}
	return ""
}

// leadOf: the candidate's own checks past their limits (bad first), and the worst one.
func leadOf(d *Diagnosis, c cand) (strength string, ev []string, lead *Check) {
	labels := candLabels[c.code]
	type hit struct {
		it DiagItem
		c  *Check
	}
	var hits []hit
	for hi := range d.Hops {
		h := &d.Hops[hi]
		if h.Key != c.key {
			continue
		}
		for ii := range h.Items {
			it := &h.Items[ii]
			for ci := range it.Checks {
				ck := &it.Checks[ci]
				if ck.State != "bad" && ck.State != "warn" {
					continue
				}
				if len(labels) > 0 && !slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(ck.Label, l) }) {
					continue
				}
				hits = append(hits, hit{*it, ck})
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		bi, bj := hits[i].c.State == "bad", hits[j].c.State == "bad"
		if bi != bj {
			return bi
		}
		return deref(hits[i].c.Now) > deref(hits[j].c.Now)
	})
	for _, h := range hits {
		if lead == nil {
			lead, strength = h.c, h.c.State
		}
		if len(ev) < 3 {
			if l := evidenceLine(h.it, *h.c); !slices.Contains(ev, l) {
				ev = append(ev, l)
			}
		}
	}
	return strength, ev, lead
}

// chronic: the check is no higher than its 4-week normal: it was there before the VM slowed.
func chronic(c *Check) bool {
	if c == nil || c.Now == nil || c.Normal == nil || *c.Normal <= 0 || c.Unit == "count" {
		return false
	}
	if slices.ContainsFunc(lowerIsWorse, func(l string) bool { return strings.HasPrefix(c.Label, l) }) {
		return false
	}
	return *c.Now <= 1.2**c.Normal
}

// shareOf: the ms of the VM's latency the place w of code carries in the
// budget parts. The array's own split (ONTAP delay centers, PowerMax
// Unisphere parts) only places that array's own codes (for ONTAP, the delay
// center codes themselves); a port or fabric
// finding gets the whole array part. A fabric finding gets the host part
// too: the HBA, the FI and the link to the switch sit in it.
// naDelayCodes: the ONTAP codes that ARE a delay center (diagnose_platforms.go
// delayCenter); the others speak of the whole LUN latency.
var naDelayCodes = map[string]bool{"na-throttle": true, "na-qosmin": true, "na-disk": true, "na-data": true, "na-suspend": true,
	"na-nvlog": true, "na-cluster": true, "na-network": true, "na-frontend": true, "na-sync": true, "na-cloud": true}

func shareOf(parts []TimeSlice, code, w string) float64 {
	if len(parts) == 0 || w == "" {
		return 0
	}
	var host, fab, arr, exact, generic float64
	hasFab, hasExact, hasGeneric := false, false, false
	for _, p := range parts {
		switch p.Where {
		case whereHost, whereUnexplained: // a host or fabric finding explains up to the part no layer measures
			host += p.Ms
		case whereFabric:
			fab, hasFab = fab+p.Ms, true
		default:
			arr += p.Ms
			own := strings.HasPrefix(p.Part, "NetApp") && naDelayCodes[code] ||
				strings.HasPrefix(p.Part, "PowerMax") && strings.HasPrefix(code, "pmax-")
			if p.Where == w && own {
				exact, hasExact = exact+p.Ms, true
			}
			if p.Where == whereArray {
				generic, hasGeneric = generic+p.Ms, true
			}
		}
	}
	switch {
	case w == whereHost:
		return host
	case w == whereFabric:
		if hasFab {
			return fab + host
		}
		return host // the host part includes the fabric when SAN Analytics does not split it
	case w == whereSAN:
		return fab + arr
	case hasExact:
		return exact
	case hasGeneric:
		return generic
	}
	return arr
}

// rankVerdict weighs every candidate and sets the verdict to the top one.
func rankVerdict(d *Diagnosis, v *Verdict, vmNow *float64) {
	d.ranked = nil
	if len(d.cands) == 0 || v.State != "cause" || vmNow == nil || *vmNow <= 0 {
		return
	}
	first := v.Case
	total := *vmNow
	parts := budget(d, &Verdict{})
	seen := map[string]bool{}
	var rs []*rankedCand
	for _, c := range d.cands {
		if seen[c.code] {
			continue // the same cause from two rules: the first wording
		}
		seen[c.code] = true
		r := &rankedCand{cand: c, where: whereOf(c.code)}
		r.strength, r.evidence, r.lead = leadOf(d, c)
		r.share = math.Min(shareOf(parts, r.code, r.where), total)
		r.pct = 100 * r.share / total
		rs = append(rs, r)
	}
	alive := func(r *rankedCand) bool { return r.out == "" && r.role != "side-effect" }
	// Folded: a coarse finding when a finer one fired.
	for _, r := range rs {
		fine, ok := caseCoarse[r.code]
		if !ok {
			continue
		}
		for _, o := range rs {
			if o != r && o.out == "" && catchAll[o.code] == "" && codeIn(o.code, fine) {
				r.out = fmt.Sprintf("counted with %q, the same finding said more precisely", o.title)
				for _, e := range r.evidence {
					if len(o.evidence) < 4 && !slices.Contains(o.evidence, e) {
						o.evidence = append(o.evidence, e)
					}
				}
				break
			}
		}
	}
	foldFICRC(d, rs) // CRC on the FI's port-channel seen from both ends: one finding
	// No measured evidence of its own: not a candidate (the first stays, low).
	for _, r := range rs {
		if r.out == "" && r.strength == "" && r.code != first && catchAll[r.code] == "" {
			r.out = "no check on its own step is past its limit"
		}
	}
	// Chronic: as high at its 4-week normal (a flat series alone only lowers
	// the confidence: a saturated port cannot rise past 100%). Ruled out when a fresh candidate with bad evidence explains the change;
	// alone, it stays with low confidence (a saturated port can still be why).
	vmT, vmKnown := d.timing["vm"]
	stale := map[*rankedCand]string{}
	for _, r := range rs {
		if r.out != "" {
			continue
		}
		if chronic(r.lead) {
			stale[r] = fmt.Sprintf("%s is %s, no higher than its normal (%s): it was like this before the VM slowed", lowerFirst(shortLabel(r.lead.Label)), valText(r.lead.Now, unitWord(r.lead.Unit)), valText(r.lead.Normal, unitWord(r.lead.Unit)))
		}
	}
	for r, why := range stale {
		// A fresh candidate: bad evidence, not stale, not downstream of this one.
		fresh := slices.ContainsFunc(rs, func(o *rankedCand) bool {
			return o != r && o.out == "" && stale[o] == "" && o.strength == "bad" && depOf(r.code, o.code) == ""
		})
		if fresh {
			r.out = why
		} else {
			r.why = "Was like this before the VM slowed: " + why + "."
			r.stale = true
		}
	}
	// Never rule out every candidate: the first stays, with low confidence.
	if !slices.ContainsFunc(rs, alive) {
		for _, r := range rs {
			if r.code == first {
				r.why, r.out = "Kept, though "+r.out+".", ""
			}
		}
	}
	// Side effects: a candidate downstream of another live one, unless it rose first.
	for _, r := range rs {
		if r.out != "" {
			continue
		}
		for _, u := range rs {
			if u == r || u.out != "" || (u.role == "side-effect" && u.of == r.code) {
				continue
			}
			why := depOf(u.code, r.code)
			if why == "" {
				continue
			}
			tu, oku := d.timing[u.code]
			tr, okr := d.timing[r.code]
			if oku && okr && tu.Rose && tr.Rose && tr.AtMin <= tu.AtMin-3 {
				r.timing = fmt.Sprintf("rose %s before %s, so not only its side effect", minText(tu.AtMin-tr.AtMin), u.title)
				continue
			}
			r.role, r.of = "side-effect", u.code
			r.why = fmt.Sprintf("A result of %q: %s.", u.title, why)
			if oku && okr && tu.Rose && tr.Rose {
				r.timing = fmt.Sprintf("rose %s after it", minText(tr.AtMin-tu.AtMin))
				if tr.AtMin-tu.AtMin < 1 {
					r.timing = "rose with it"
				}
			}
			break
		}
	}
	// The top: the largest share; within 80% of it, rule order decides.
	var live []*rankedCand
	for _, r := range rs {
		if alive(r) {
			live = append(live, r)
		}
	}
	if len(live) == 0 { // every live one is a side effect of another (a loop): rule order
		for _, r := range rs {
			if r.out == "" {
				r.role, r.of = "", ""
				live = append(live, r)
				break
			}
		}
	}
	maxShare := 0.0
	for _, r := range live {
		maxShare = math.Max(maxShare, r.share)
	}
	var top *rankedCand
	for _, r := range live { // rule order; a catch-all only when nothing precise ties
		if r.share >= 0.8*maxShare && (top == nil || catchAll[top.code] != "" && catchAll[r.code] == "") {
			top = r
		}
	}
	if top == nil {
		top = live[0]
	}
	// The gap before the array (VM minus array) is measured, but not WHY it is
	// there: with the array measured slow and no host or fabric number of its
	// own (CPU ready, KAVG/QAVG, one slow HBA, a small LUN queue, a path or
	// port fault), the usual reason is the ESXi queue filling because the array
	// answers slowly. Then the array finding leads and the gap is a contributor
	// at low confidence, never the headline on a guess.
	var gap *rankedCand
	if top.code == "host-over-group" && !hostEvidence(live) {
		var arr *rankedCand
		for _, r := range live {
			if r != top && r.strength == "bad" && isArrayWhere(r.where) && (arr == nil || r.share > arr.share) {
				arr = r
			}
		}
		if arr != nil {
			gap, top = top, arr
		}
	}
	// Order: the top, then the rest by share (rule order on ties), side effects last.
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if (a == top) != (b == top) {
			return a == top
		}
		if (a.out == "") != (b.out == "") {
			return a.out == ""
		}
		if (a.role == "side-effect") != (b.role == "side-effect") {
			return b.role == "side-effect"
		}
		if math.Abs(a.share-b.share) > 0.05 {
			return a.share > b.share
		}
		return a.order < b.order
	})
	for _, r := range rs {
		if r.out != "" || r.role == "side-effect" {
			continue
		}
		switch {
		case r == top:
			r.role = "cause"
		case (r.pct >= 15 || r.share >= 1) && (r.strength == "bad" || r.strength == "warn" && (r.where == whereWorkload || r.pct >= 25)):
			r.role = "contributor"
		case r.code == "host-cpu" && r.strength == "bad":
			// CPU ready delays the guest before it issues an I/O and after it
			// completes: the disk latency Aria measures does not hold it.
			r.role, r.share, r.pct = "contributor", 0, 0
			r.why = "CPU ready slows the guest around each I/O; the disk latency Aria measures does not include that wait, so its share is not measured."
		default:
			r.out = fmt.Sprintf("off, but carries little of the VM's latency (%s; %s)", msText(&r.share), map[string]string{"bad": "past its limit", "warn": "only at warning level", "": "no check past its limit"}[r.strength])
		}
	}
	// Timing text against the VM's own rise.
	for _, r := range rs {
		if r.timing != "" {
			continue
		}
		t, ok := d.timing[r.code]
		switch {
		case !ok || !vmKnown:
			r.timing = "no timing data"
		case t.Rose && vmT.Rose:
			switch lead := vmT.AtMin - t.AtMin; {
			case lead >= 3:
				r.timing = fmt.Sprintf("rose %s before the VM's latency", minText(lead))
			case lead <= -3:
				r.timing = fmt.Sprintf("rose %s after the VM's latency", minText(-lead))
			default:
				r.timing = "rose with the VM's latency"
			}
		case t.Rose:
			r.timing = "rose in the last 2 hours; the VM was slow all that time"
		case t.Flat:
			r.timing = "steady over the last 2 hours"
		default:
			r.timing = "no timing data"
		}
	}
	rankConfidence(rs, d.timing, vmT, vmKnown)
	effectShares(rs)
	if gap != nil && gap.out == "" {
		gap.role, gap.conf = "contributor", "low"
		gap.why = fmt.Sprintf("About %s is added before the array, but no host or fabric number explains it (CPU ready, ESXi queues, HBAs and switch ports are within limits or not read). When the array answers slowly, ESXi's queues fill and the VM waits longer than the array's own time: most likely part of the same problem.", msText(&gap.share))
	}
	d.ranked = nil
	for _, r := range rs {
		d.ranked = append(d.ranked, *r)
	}
	if top.code == first {
		return
	}
	// The top is not the first rule that fired: say why.
	var f *rankedCand
	for _, r := range rs {
		if r.code == first {
			f = r
		}
	}
	reason := ""
	switch {
	case f == nil:
	case f.role == "side-effect" && f.of == top.code:
		reason = fmt.Sprintf("%s, but that follows from this", strings.TrimSuffix(f.title, "."))
		if f.timing != "" && f.timing != "no timing data" {
			reason += " (it " + f.timing + ")"
		}
		reason += ". "
	case f.code == "fi-server-link" && top.code == "host-hba-one" && strings.HasPrefix(f.out, "counted with"):
		// one finding: the HBA verdict says the blade-side errors itself (refineHBAOne)
	case f.out != "":
		reason = fmt.Sprintf("%s, but %s. ", strings.TrimSuffix(f.title, "."), f.out)
	case math.Abs(f.share-top.share) < 0.05*math.Max(*vmNow, 0.1):
		// the same place, so the latency cannot tell them apart
		reason = fmt.Sprintf("%s too, in the same place (both carry about %s of the VM's %s); this one is named first. ", strings.TrimSuffix(f.title, "."), msText(&top.share), msText(vmNow))
	default:
		reason = fmt.Sprintf("%s too, but that explains about %s of the VM's %s; this explains about %s. ", strings.TrimSuffix(f.title, "."), msText(&f.share), msText(vmNow), msText(&top.share))
	}
	v.Layer, v.Case, v.Title, v.Next = top.key, top.code, top.title, top.next
	v.Detail = reason + top.detail
}

// rankConfidence: high = bad evidence, half the latency or more, and timing
// that agrees (or no rival); low = a catch-all, or a rival of similar share;
// medium otherwise.
func rankConfidence(rs []*rankedCand, tm map[string]candTiming, vmT candTiming, vmKnown bool) {
	for _, r := range rs {
		if r.out != "" {
			continue
		}
		if r.role == "side-effect" {
			r.conf = "medium"
			if strings.Contains(r.timing, "after it") || r.timing == "rose with it" {
				r.conf = "high"
			}
			continue
		}
		rival := false
		for _, o := range rs {
			if o != r && o.out == "" && o.role != "side-effect" && o.share > 0 && r.share > 0 && o.share >= 0.8*r.share && o.share <= 1.25*r.share {
				rival = true
			}
		}
		t, ok := tm[r.code]
		agrees := ok && vmKnown && t.Rose && (!vmT.Rose || t.AtMin <= vmT.AtMin+3)
		disagrees := ok && vmKnown && vmT.Rose && (t.Flat || t.Rose && t.AtMin > vmT.AtMin+3)
		switch {
		case catchAll[r.code] != "" || r.stale:
			r.conf = "low"
			if catchAll[r.code] != "" {
				r.why = strings.TrimSpace(r.why + " Nothing more precise fired: it says where, not why.")
			}
		case rival && r.role == "cause":
			r.conf = "low"
			r.why = strings.TrimSpace(r.why + " Another finding carries a similar share.")
		case r.strength == "bad" && r.pct >= 50 && (agrees || !rival && !disagrees):
			r.conf = "high"
		case r.strength == "":
			r.conf = "low"
		default:
			r.conf = "medium"
		}
		if disagrees {
			r.why = strings.TrimSpace(r.why + " Its number " + r.timing + ".")
			if r.conf == "high" {
				r.conf = "medium"
			}
		}
	}
}

func minText(m float64) string {
	if m < 1.5 {
		return "1 min"
	}
	return fmt.Sprintf("%.0f min", m)
}

// finishRigor fills Confidence, Hypotheses, RuledOut and Missing once the
// verdict and its hops are final.
func finishRigor(d *Diagnosis, v *Verdict) {
	if !d.VM.Slow {
		return
	}
	for _, r := range d.ranked {
		if r.out != "" {
			v.RuledOut = append(v.RuledOut, fmt.Sprintf("%s: %s.", strings.TrimSuffix(r.title, "."), r.out))
			continue
		}
		h := Hypothesis{Case: r.code, Where: r.where, Title: r.title, Role: r.role, Of: r.of, ShareMs: round2(r.share), SharePct: math.Round(r.pct),
			Timing: r.timing, Confidence: r.conf, Evidence: r.evidence, Why: r.why}
		v.Hypotheses = append(v.Hypotheses, h)
	}
	if len(v.Hypotheses) > 0 && v.State == "cause" {
		v.Confidence = v.Hypotheses[0].Confidence
	}
	// Ruled out: every step with data where nothing is off, with its numbers.
	for _, h := range d.Hops {
		if h.Status != "ok" || h.Key == "vm" {
			continue
		}
		if line := okLine(h); line != "" {
			if v.Case == "host-queue-full" && (h.Key == "fe" || h.Key == "tport") {
				// not "the front end is fine": a port's command queue fills in
				// bursts of seconds that its busy % never shows
				line = strings.TrimSuffix(line, ".") + "; busy % does not show a command queue that fills in bursts (QUEUE FULL)."
			}
			v.RuledOut = append(v.RuledOut, line)
		}
	}
	// Missing: what would decide.
	add := func(s string) {
		if s != "" && !slices.Contains(v.Missing, s) {
			v.Missing = append(v.Missing, s)
		}
	}
	for _, h := range v.Hypotheses {
		if m := catchAll[h.Case]; m != "" {
			add(m)
		}
	}
	for _, h := range d.Hops {
		if h.Status == "nodata" {
			add(h.Layer + ": no samples, so it is neither blamed nor cleared.")
		}
	}
	for _, n := range d.NotCollected {
		add(firstSentence(n))
	}
	if len(v.Hypotheses) > 1 && v.Hypotheses[0].Timing == "no timing data" {
		add("Which rose first: no history for " + v.Hypotheses[0].Case + ", so cause and side effect rest on the dependency table alone.")
	}
}

// okLine: "Fabric (MDS ports, host side): 4 checked; utilisation at most 18% (limit 80%), TxWait at most 0.1% (limit 5%)".
func okLine(h DiagHop) string {
	type worstOf struct {
		label string
		c     Check
	}
	var ws []worstOf
	idx := map[string]int{}
	for _, it := range h.Items {
		for _, c := range it.Checks {
			if c.Now == nil || c.State != "ok" {
				continue
			}
			l := shortLabel(c.Label)
			if l == "" {
				continue
			}
			i, ok := idx[l]
			if !ok {
				idx[l] = len(ws)
				ws = append(ws, worstOf{l, c})
				continue
			}
			if *c.Now > *ws[i].c.Now {
				ws[i].c = c
			}
		}
	}
	if len(ws) == 0 {
		return ""
	}
	var parts []string
	for _, w := range ws[:min(3, len(ws))] {
		s := lowerFirst(w.label) + " " + valText(w.c.Now, unitWord(w.c.Unit))
		if len(h.Items) > 1 {
			s = lowerFirst(w.label) + " at most " + valText(w.c.Now, unitWord(w.c.Unit))
		}
		if w.c.Bad > 0 && w.c.Unit != "x" {
			s += " (limit " + valText(&w.c.Bad, unitWord(w.c.Unit)) + ")"
		} else if w.c.Normal != nil {
			s += " (normally " + valText(w.c.Normal, unitWord(w.c.Unit)) + ")"
		}
		parts = append(parts, s)
	}
	n := ""
	if len(h.Items) > 1 {
		n = fmt.Sprintf("%d checked; ", len(h.Items))
	}
	return h.Layer + ": " + n + strings.Join(parts, ", ") + "."
}

// timingQ: the series that tells when a candidate rose, by code: the selector
// family (Diagnosis.tsel) and the expression. Codes not listed get "no timing data".
var timingQ = map[string][2]string{
	"pmax-fe-director":      {"fedir", "sanset_powermax_fe_director_percent_busy%s"},
	"pmax-fe-queue":         {"fedir", "sanset_powermax_fe_director_queue_depth_utilization%s"},
	"pmax-fe-port":          {"feport", "sanset_powermax_fe_port_percent_busy%s"},
	"pmax-be-director":      {"array", "sanset_powermax_be_director_percent_busy%s"},
	"pmax-compression":      {"array", "sanset_powermax_be_director_percent_busy%s"},
	"pmax-drives":           {"array", "sanset_powermax_disk_group_response_time%s"},
	"pmax-pool":             {"array", "sanset_powermax_srp_response_time%s"},
	"pmax-write-pending":    {"array", "sanset_powermax_array_percent_cache_wp%s"},
	"pmax-wp-limit":         {"array", "sanset_powermax_array_system_wp_events%s"},
	"pmax-rdf-director":     {"array", "sanset_powermax_rdf_director_percent_busy%s"},
	"pmax-xcopy":            {"group", "sanset_powermax_storage_group_xcopy_mb%s"},
	"pmax-group-load":       {"group", "sanset_powermax_storage_group_host_ios%s"},
	"pmax-srdfa-pacing":     {"group", "sanset_powermax_storage_group_write_paced_delay%s"},
	"pmax-sg-write-pending": {"group", "sanset_powermax_storage_group_wp_count%s"},
	"pmax-io-limit":         {"group", "sanset_powermax_storage_group_host_io_limit_percent_time_exceeded%s"},
	"pmax-group":            {"group", "sanset_powermax_storage_group_write_response_time%s"},
	"pmax-hot-device":       {"group", "sanset_powermax_storage_group_write_response_time%s"},
	"host-queue":            {"vm", "sanset_vm_outstanding_io%s"},
	"host-cpu":              {"vm", "sanset_vm_cpu_ready_pct%s"},
	"host-vm-swap":          {"vm", "sanset_vm_mem_swapin_mbps%s"},
	"fab-slow-drain-host":   {"port", "rate(sanset_mds_port_txwait_total%s[5m])"},
	"fab-slow-drain-array":  {"port", "rate(sanset_mds_port_txwait_total%s[5m])"},
	"fab-credit-loss":       {"port", "rate(sanset_mds_port_credit_loss_total%s[5m])"},
	"fab-overload":          {"port", "sanset_mds_port_utilization_ratio%s"},
}

const (
	timingWindow = 2 * time.Hour
	timingStep   = time.Minute
	timingMax    = 3 // candidate range queries per diagnosis (plus the VM's own latency)
)

// diagTiming reads when the top candidates rose, against the VM's latency:
// one range query for the VM and one per candidate, at most timingMax, only
// when there is more than one candidate to weigh. It reports whether it
// learned anything (the verdict is then weighed again).
func (s *Server) diagTiming(ctx context.Context, d *Diagnosis) bool {
	if s.Metrics == nil || len(d.ranked) < 2 || d.tsel == nil {
		return false
	}
	var codes []string
	for _, r := range d.ranked {
		q, ok := timingQ[r.code]
		if !ok || d.tsel[q[0]] == "" || slices.Contains(codes, r.code) || r.out != "" && !strings.Contains(r.out, "normal") {
			continue
		}
		if len(codes) < timingMax {
			codes = append(codes, r.code)
		}
	}
	if len(codes) == 0 {
		return false
	}
	end := time.Now().Truncate(timingStep)
	g := &grid{s: s, ctx: ctx, start: end.Add(-timingWindow), end: end, step: timingStep, n: int(timingWindow/timingStep) + 1}
	vmM := "sanset_vm_write_latency_ms"
	if d.VM.SlowRead {
		vmM = "sanset_vm_read_latency_ms"
	}
	tm := map[string]candTiming{}
	type job struct {
		key, q string
	}
	jobs := []job{{"vm", "max(avg_over_time(" + vmM + d.tsel["vm"] + "[5m]))"}}
	for _, c := range codes {
		q := timingQ[c]
		e := fmt.Sprintf(q[1], d.tsel[q[0]])
		if !strings.HasPrefix(e, "rate(") {
			e = "avg_over_time(" + e + "[5m])"
		}
		jobs = append(jobs, job{c, "max(" + e + ")"})
	}
	for _, j := range jobs {
		ser := g.run(j.q, one)[""]
		if ser == nil {
			continue
		}
		tm[j.key] = stepOf(ser, timingStep)
	}
	if _, ok := tm["vm"]; !ok || len(tm) < 2 {
		return false
	}
	d.timing = tm
	return true
}

// stepOf: when a series stepped up (a clear rise), or that it stayed flat.
func stepOf(s analysis.Series, step time.Duration) candTiming {
	sh := analysis.ChangePoint(s, 5)
	if sh.At < 0 {
		return candTiming{Flat: true}
	}
	if sh.Score >= 0.5 && sh.After > 1.3*sh.Before+1e-9 && sh.After > 0 {
		// The rise starts where the series first passes the middle of the step, at or before the split.
		at := sh.At
		mid := (sh.Before + sh.After) / 2
		for i := sh.At; i >= 0; i-- {
			if !math.IsNaN(s[i]) && s[i] < mid {
				break
			}
			if !math.IsNaN(s[i]) {
				at = i
			}
		}
		return candTiming{Rose: true, AtMin: float64(at) * step.Minutes()}
	}
	if sh.Score < 0.3 || math.Abs(sh.After-sh.Before) <= 0.15*math.Max(math.Abs(sh.Before), 1e-9) {
		return candTiming{Flat: true}
	}
	return candTiming{} // a fall or an unclear step: not known
}

// hostEvidence: a live candidate that measures the host or fabric on its own.
func hostEvidence(live []*rankedCand) bool {
	for _, r := range live {
		if r.strength == "" || r.code == "host-over-group" || r.code == "host-guest" || r.code == "host-wide" || r.code == "host-queue" {
			continue // the gap, and queues that fill when the array is slow, are not evidence of their own
		}
		if r.where == whereHost || r.where == whereFabric || strings.HasPrefix(r.code, "path-") {
			return true
		}
	}
	return false
}

func isArrayWhere(w string) bool {
	switch w {
	case whereFront, whereCPU, whereCache, whereBack, whereRepl, whereLimit, whereWorkload, whereArray:
		return true
	}
	return false
}

// foldFICRC: "CRC errors at the MDS end" of an FI uplink (fi-port-errors)
// and "CRC errors" on the port-channel it lands on (fab-crc) are the same
// counter read twice: counted once, as the FI finding.
func foldFICRC(d *Diagnosis, rs []*rankedCand) {
	if d.fi == nil {
		return
	}
	var fi, crc *rankedCand
	for _, r := range rs {
		switch {
		case r.out != "":
		case r.code == "fi-port-errors":
			fi = r
		case r.code == "fab-crc":
			crc = r
		}
	}
	if fi == nil || crc == nil {
		return
	}
	for _, ks := range d.fi.land {
		for _, k := range ks {
			for _, e := range crc.evidence {
				if strings.HasPrefix(e, k[0]+" "+k[1]+":") {
					crc.out = fmt.Sprintf("counted with %q, the same errors read at the other end of the link", fi.title)
					if len(fi.evidence) < 4 && !slices.Contains(fi.evidence, e) {
						fi.evidence = append(fi.evidence, e)
					}
					return
				}
			}
		}
	}
}

// effectShares: a side effect's time is its cause's time (aborts that a
// bad link causes sit in the host part, the link's own counter in none):
// the cause carries the larger of the two, and the side effect is listed
// with no share of its own, so an effect never reads bigger than its cause.
func effectShares(rs []*rankedCand) {
	by := map[string]*rankedCand{}
	for _, r := range rs {
		if r.out == "" {
			by[r.code] = r
		}
	}
	for _, r := range rs {
		if r.out != "" || r.role != "side-effect" {
			continue
		}
		if u := by[r.of]; u != nil && r.share > u.share {
			u.share, u.pct = r.share, r.pct
		}
	}
	for _, r := range rs {
		if r.out == "" && r.role == "side-effect" {
			r.share, r.pct = 0, 0
		}
	}
}

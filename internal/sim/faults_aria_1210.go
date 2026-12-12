package sim

import "net/http"

// Site 2026-12-10 Aria shapes.
const (
	// FaultAriaAggregateKeys: the VMs have virtualDisk|vDiskOIO only per
	// disk instance and as "virtualDisk:Aggregate of all instances|vDiskOIO";
	// GET resources/{id}/statkeys lists them.
	FaultAriaAggregateKeys = "aria-aggregate-keys"
	// FaultAriaOrphanVCID: one VM in 100 carries the VCID of a vCenter no
	// adapter names (re-registered vCenter) and one in 300 no VCID at all.
	FaultAriaOrphanVCID = "aria-orphan-vcid"
)

const ariaAggOIO = "virtualDisk:Aggregate of all instances|vDiskOIO"

func init() { FaultModes = append(FaultModes, FaultAriaAggregateKeys, FaultAriaOrphanVCID) }

// ariaAggregateKey says whether key k is answered under this fault: the
// plain vDiskOIO is not, its aggregate form is.
func (e *Estate) ariaAggregateKey(k string) (answer bool) {
	if !e.Fault(FaultAriaAggregateKeys) {
		return k != ariaAggOIO
	}
	return k != ariaUnknownKey
}

// ariaStatKeys serves GET /suite-api/api/resources/{id}/statkeys.
func (e *Estate) ariaStatKeys(w http.ResponseWriter, r *http.Request) {
	if e.ariaHostStatKeys(w, r) { // an ESXi host (faults_aria_hosts.go)
		return
	}
	keys := []string{"virtualDisk|totalReadLatency_average", "virtualDisk|totalWriteLatency_average",
		"virtualDisk|readLatency_peak", "virtualDisk|writeLatency_peak", "virtualDisk|numberReadAveraged_average",
		"virtualDisk|numberWriteAveraged_average", "virtualDisk|read_average", "virtualDisk|write_average", "cpu|readyPct", "cpu|usage_average"}
	if e.Fault(FaultAriaAggregateKeys) {
		keys = append(keys, "virtualDisk:scsi0:0|vDiskOIO", "virtualDisk:scsi0:1|vDiskOIO", ariaAggOIO)
	} else {
		keys = append(keys, ariaUnknownKey)
	}
	keys = e.ariaPeakStatKeys(keys)
	var out []any
	for _, k := range keys {
		out = append(out, map[string]string{"key": k})
	}
	writeJSON(w, map[string]any{"stat-key": out})
}

// ariaVCIDOf is the VMEntityVCID a VM's list item carries.
func (e *Estate) ariaVCIDOf(i int, v *VM) string {
	if e.Fault(FaultAriaOrphanVCID) {
		switch {
		case i%300 == 7:
			return ""
		case i%100 == 3:
			return VCID(v.VC + "-old")
		}
	}
	return VCID(v.VC)
}

package sim

import (
	"net/http"
	"sync/atomic"
)

// Round-2 Aria site faults (docs/simulation.md): a wrong password, an Aria
// that answers but does not collect, and VMs Aria lists but vCenter no
// longer has. Each hits aria-1 only (instance 0), so the other instances
// show that one Aria down does not stop the rest.
const (
	// FaultAriaBadPassword: aria-1 refuses every sign-in (401 "Invalid
	// username or password"), as after an AD password rotation the
	// Secret missed. Sign-in calls are counted (AriaSignIns).
	FaultAriaBadPassword = "aria-bad-password"
	// FaultAriaNotCollecting: aria-1 answers every stats query 200 with
	// empty stat lists, and lists its vCenter adapters as NO_DATA_RECEIVING
	// (a vCenter certificate expired, a cloud proxy down).
	FaultAriaNotCollecting = "aria-not-collecting"
	// FaultAriaGoneVMs: every Aria also lists a copy of each of its first 20
	// VMs as NOT_EXISTING (deleted or moved, kept by Aria's deletion
	// policy), and marks every 10th VM NO_DATA_RECEIVING with no numbers
	// (powered off).
	FaultAriaGoneVMs = "aria-gone-vms"
)

func init() {
	FaultModes = append(FaultModes, FaultAriaBadPassword, FaultAriaNotCollecting, FaultAriaGoneVMs)
}

// ariaSignIns counts sign-in calls aria-bad-password refused.
var ariaSignIns atomic.Int64

// AriaSignIns is how many sign-ins aria-bad-password refused (sansim -meter,
// tests): it must stay at about two an hour, never one per cycle.
func AriaSignIns() int64 { return ariaSignIns.Load() }

// ariaRefuseLogin answers the sign-in aria-bad-password refuses.
func (e *Estate) ariaRefuseLogin(w http.ResponseWriter, idx int) bool {
	if !e.Fault(FaultAriaBadPassword) || idx != 0 {
		return false
	}
	ariaSignIns.Add(1)
	http.Error(w, `{"message":"Invalid username or password","httpStatusCode":401,"apiErrorCode":401}`, http.StatusUnauthorized)
	return true
}

// ariaStatus is the resourceStatusStates entry of a listed resource.
func ariaStatus(status, state, msg string) []any {
	return []any{map[string]any{"adapterInstanceId": "sim", "resourceStatus": status, "resourceState": state, "statusMessage": msg}}
}

// ariaAdapterStatus marks aria-1's adapters as not collecting (aria-not-collecting).
func (e *Estate) ariaAdapterStatus(idx int, item map[string]any) {
	if e.Fault(FaultAriaNotCollecting) && idx == 0 {
		item["resourceStatusStates"] = ariaStatus("NO_DATA_RECEIVING", "STARTED", "Unable to establish a valid connection to the target system: certificate expired")
	}
}

// ariaGoneVMs adds the NOT_EXISTING copies (aria-gone-vms).
func (e *Estate) ariaGoneVMs(vms []*VM, morefs []int) ([]*VM, []int) {
	if !e.Fault(FaultAriaGoneVMs) {
		return vms, morefs
	}
	n := min(20, len(vms))
	for i := range n {
		g := &VM{VC: vms[i].VC, Name: vms[i].Name + "-deleted"}
		vms, morefs = append(vms, g), append(morefs, 900000+i)
	}
	return vms, morefs
}

// ariaGone: a NOT_EXISTING copy (aria-gone-vms).
func ariaGone(v *VM) bool {
	return len(v.Name) > 8 && v.Name[len(v.Name)-8:] == "-deleted"
}

// ariaVMStatus sets a listed VM's status (aria-gone-vms): NOT_EXISTING for
// the copies, NO_DATA_RECEIVING for every 10th VM.
func (e *Estate) ariaVMStatus(i int, v *VM, item map[string]any) {
	if !e.Fault(FaultAriaGoneVMs) {
		return
	}
	switch {
	case ariaGone(v):
		item["resourceStatusStates"] = ariaStatus("NO_DATA_RECEIVING", "NOT_EXISTING", "Object does not exist")
	case i%10 == 9:
		item["resourceStatusStates"] = ariaStatus("NO_DATA_RECEIVING", "STARTED", "")
	default:
		item["resourceStatusStates"] = ariaStatus("DATA_RECEIVING", "STARTED", "")
	}
}

// ariaNoData: whether a resource's stats come back empty (aria-not-collecting
// on aria-1; aria-gone-vms for the copies and the powered-off VMs).
func (e *Estate) ariaNoData(idx int, quiet map[string]bool, id string) bool {
	if e.Fault(FaultAriaNotCollecting) && idx == 0 {
		return true
	}
	return e.Fault(FaultAriaGoneVMs) && quiet[id]
}

// ariaQuiet are the ids aria-gone-vms answers without numbers.
func (e *Estate) ariaQuiet(vms []*VM) map[string]bool {
	if !e.Fault(FaultAriaGoneVMs) {
		return nil
	}
	out := map[string]bool{}
	for i, v := range vms {
		if ariaGone(v) || i%10 == 9 {
			out[AriaID(v)] = true
		}
	}
	return out
}

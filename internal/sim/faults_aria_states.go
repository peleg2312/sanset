package sim

import (
	"fmt"
	"strings"
	"sync"
)

// Aria resource states and stat keys the site has and the tidy fake did not
// (docs/simulation.md).
const (
	// FaultAriaNotExisting: each Aria also lists 3 VMs deleted in vCenter
	// that Aria keeps (resourceState NOT_EXISTING) until its deleted-objects
	// retention ends. The stats query answers nothing for them.
	FaultAriaNotExisting = "aria-not-existing"
	// FaultAriaPoweredOff: one VM in 16 (powered off, a template) is left
	// out of every stats answer.
	FaultAriaPoweredOff = "aria-powered-off"
	// FaultAriaUnknownKey: the stat key virtualDisk|vDiskOIO is not known to
	// this "version": it is left out of every stats answer.
	FaultAriaUnknownKey = "aria-unknown-key"
)

// ariaUnknownKey is the stat key aria-unknown-key leaves out.
const ariaUnknownKey = "virtualDisk|vDiskOIO"

func init() {
	FaultModes = append(FaultModes, FaultAriaNotExisting, FaultAriaPoweredOff, FaultAriaUnknownKey)
}

// ariaGoneIDs caches the NOT_EXISTING VM ids per estate.
var ariaGoneIDs sync.Map // *Estate -> map[string]bool

func ariaGoneName(i int) string { return fmt.Sprintf("not-existing-%d", i) }

func (e *Estate) ariaGone() map[string]bool {
	if v, ok := ariaGoneIDs.Load(e); ok {
		return v.(map[string]bool)
	}
	out := map[string]bool{}
	for v := range e.Scale.VCenters {
		for i := range 3 {
			out[AriaID(&VM{VC: fmt.Sprintf("vc%02d", v+1), Name: ariaGoneName(i)})] = true
		}
	}
	ariaGoneIDs.Store(e, out)
	return out
}

// ariaNotExisting adds the deleted VMs to the list (aria-not-existing).
func (e *Estate) ariaNotExisting(vms []*VM, morefs []int) ([]*VM, []int) {
	if !e.Fault(FaultAriaNotExisting) || len(vms) == 0 {
		return vms, morefs
	}
	for i := range 3 {
		vms = append(vms, &VM{VC: vms[0].VC, Name: ariaGoneName(i)})
		morefs = append(morefs, 999000+i)
	}
	return vms, morefs
}

// ariaStates adds resourceStatusStates to a listed VM (aria-not-existing):
// NOT_EXISTING for the deleted ones, STARTED for the others.
func (e *Estate) ariaStates(item any, v *VM) {
	if !e.Fault(FaultAriaNotExisting) {
		return
	}
	state, status := "STARTED", "DATA_RECEIVING"
	if strings.HasPrefix(v.Name, "not-existing-") {
		state, status = "NOT_EXISTING", "NO_DATA_RECEIVING"
	}
	item.(map[string]any)["resourceStatusStates"] = []any{map[string]any{
		"adapterInstanceId": simUUID("adapter/" + v.VC), "resourceState": state, "resourceStatus": status, "statusMessage": ""}}
}

// ariaNoStats says the stats answer leaves resource id out: a deleted VM
// (aria-not-existing) or a powered-off one (aria-powered-off).
func (e *Estate) ariaNoStats(id string) bool {
	if e.Fault(FaultAriaNotExisting) && e.ariaGone()[id] {
		return true
	}
	return e.Fault(FaultAriaPoweredOff) && strings.HasSuffix(id, "0")
}

// ariaKeyUnknown says the stats answer leaves key out (aria-unknown-key).
func (e *Estate) ariaKeyUnknown(key string) bool {
	return e.Fault(FaultAriaUnknownKey) && key == ariaUnknownKey
}

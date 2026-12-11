// Package spec is the game days lab mode's contract (docs/gamedays.md,
// "Lab mode"): the allow-list of actions and the executor interface, with no
// I/O. The executors that change systems live in internal/gamelab, which only
// cmd/sanset links into the api (api.NewLabExecutor); the collectors never
// import it.
//
// The rules (Gilad, 2026-12-11), enforced here and in internal/api:
//   - Lab mode is off by default (settings game_lab.enabled).
//   - It acts only on systems listed as lab systems (game_lab.systems), with
//     their own lab-only credentials, never a source's.
//   - Only the allow-listed actions below (Kinds), each with a read of the
//     state before, an exact undo, and a check that the state is back.
//   - ESX changes go through vCenter only (never esxcli or the host).
//   - A person confirms each change (typing the system's name); undo is one
//     click, and runs by itself when the game's timer ends.
package spec

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// System types a lab system can be.
const (
	ONTAP   = "ontap"   // ONTAP REST (9.12+)
	MDS     = "mds"     // NX-API (NX-OS 8.x-9.4)
	VCenter = "vcenter" // vSphere API (SOAP)
)

// System is one lab system with its lab-only credentials.
type System struct {
	Name                  string // as SANset names it: the ONTAP cluster, the MDS switch, the vCenter
	Type                  string // ONTAP, MDS or VCenter
	URL                   string // https://host[:port]
	Username              string
	Password              string // read from the lab system's password file or env; never logged
	CAFile, TLSServerName string
	Insecure              bool
}

// Action is one allow-listed change: Kind (a key of Kinds) on System (a lab
// system's name), with the kind's Params (all required ones set).
type Action struct {
	Kind   string            `json:"kind"`
	System string            `json:"system"`
	Params map[string]string `json:"params"`
}

// State is what a Read found: the values the undo puts back. Keys are the
// kind's own ("qos_policy", "speed", "enabled", "members"...).
type State map[string]string

// Preview is what an action will do, exactly: the target in words and the
// calls (CLI lines, REST requests or vSphere methods), for the confirm box.
type Preview struct {
	Target string   `json:"target"`
	Calls  []string `json:"calls"`
	Undo   []string `json:"undo"`
}

// Executor changes one lab system. Every method checks that a's kind
// belongs to the system's type and its params are set.
type Executor interface {
	Preview(a Action) (Preview, error)                                      // no I/O
	Read(ctx context.Context, a Action) (State, error)                      // the state now
	Apply(ctx context.Context, a Action, before State) error                // make the change
	Undo(ctx context.Context, a Action, before State) error                 // put before back
	Same(ctx context.Context, a Action, before State) (bool, string, error) // back to before? (and what differs)
}

// KindSpec describes one allow-listed kind.
type KindSpec struct {
	Type   string   // the system type it runs on
	Title  string   // in words, for the page
	Params []string // required params
}

// Kinds is the allow-list. Nothing else can run.
var Kinds = map[string]KindSpec{
	// ONTAP: a QoS policy group (max IOPS) made for the game and put on one LUN; undo puts the LUN's
	// own policy back (or none) and deletes the game's policy.
	"ontap-lun-qos": {ONTAP, "Put a low QoS limit on a LUN", []string{"svm", "path", "iops", "policy"}},
	// ONTAP: one FC LIF administratively down (or up); undo restores its admin state.
	"ontap-lif-admin": {ONTAP, "Take an FC LIF down", []string{"svm", "lif", "state"}},
	// MDS: an interface's speed (e.g. 4000, or auto); undo restores the speed it had.
	"mds-port-speed": {MDS, "Set a switch port's speed", []string{"port", "speed"}},
	// MDS: shut one interface (e.g. a port-channel member); undo: no shutdown if it was up.
	"mds-port-shut": {MDS, "Shut a switch port", []string{"port"}},
	// MDS: take one member line out of a zone and activate the zoneset (commit when enhanced zoning);
	// undo adds the same line back and activates again.
	"mds-zone-member": {MDS, "Take an HBA out of its zone", []string{"zone", "vsan", "member", "zoneset"}},
	// vCenter: a LUN's path selection policy on one ESXi host (VMW_PSP_MRU...); undo restores it.
	"vc-lun-psp": {VCenter, "Change a LUN's path policy on a host", []string{"host", "naa", "policy"}},
	// vCenter: an IOPS limit on one virtual disk of a VM (-1 = unlimited); undo restores it.
	"vc-disk-iops": {VCenter, "Limit a VM disk's IOPS", []string{"vm", "disk", "iops"}},
	// vCenter: a CPU limit (MHz) on a VM (-1 = unlimited); undo restores it.
	"vc-cpu-limit": {VCenter, "Limit a VM's CPU", []string{"vm", "mhz"}},
}

// Check says whether a is allow-listed for a system of type typ with every
// required param set (non-empty, no newline or ';' that could add a command).
func Check(a Action, typ string) error {
	k, ok := Kinds[a.Kind]
	if !ok {
		return fmt.Errorf("gamelab: %q is not an allowed action", a.Kind)
	}
	if k.Type != typ {
		return fmt.Errorf("gamelab: %s runs on %s, not on a %s system", a.Kind, k.Type, typ)
	}
	for _, p := range k.Params {
		v := a.Params[p]
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("gamelab: %s needs %s", a.Kind, p)
		}
		if strings.ContainsAny(v, "\n\r;|`$") {
			return fmt.Errorf("gamelab: %s: %s has a character that is not allowed", a.Kind, p)
		}
	}
	for p := range a.Params {
		if !Contains(k.Params, p) {
			return fmt.Errorf("gamelab: %s takes no %s", a.Kind, p)
		}
	}
	return nil
}

// Contains says whether l holds s.
func Contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// KindNames lists the allow-list, sorted.
func KindNames() []string {
	out := make([]string, 0, len(Kinds))
	for k := range Kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Tester is an executor that can check its system with reads only: the
// account logs in, and what the system is (name, version, a note when the
// version or the name does not fit).
type Tester interface {
	Test(ctx context.Context) (string, error)
}

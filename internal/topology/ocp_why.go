package topology

import (
	"context"
	"database/sql"
	"encoding/hex"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// ocpArrays are the PowerMax arrays and PowerFlex systems the snapshot read.
type ocpArrays struct {
	pmax  map[string]bool // 12-digit array ids
	pflex map[string]bool // lower-case system ids
}

func (s *Snapshot) ocpArrays(ctx context.Context) *ocpArrays {
	s.ocpMu.Lock()
	defer s.ocpMu.Unlock()
	if s.ocpKnown != nil {
		return s.ocpKnown
	}
	k := &ocpArrays{pmax: map[string]bool{}, pflex: map[string]bool{}}
	_ = s.each(ctx, "SELECT DISTINCT array FROM pmax_volumes", func(rs *sql.Rows) error {
		var a string
		if rs.Scan(&a) == nil {
			k.pmax[a] = true
		}
		return nil
	})
	_ = s.each(ctx, "SELECT DISTINCT lower(system_id) FROM pflex_volumes", func(rs *sql.Rows) error {
		var a string
		if rs.Scan(&a) == nil {
			k.pflex[a] = true
		}
		return nil
	})
	if ctx.Err() == nil {
		s.ocpKnown = k
	}
	return k
}

// pmaxFromNAA reads the array id and device id back from a PowerMax NAA
// (ocp.PowerMaxNAA); ok false for another vendor's NAA.
func pmaxFromNAA(naa string) (array, dev string, ok bool) {
	h := strings.TrimPrefix(naa, "naa.")
	if len(h) != 32 || !strings.HasPrefix(h, "60000970") || h[20:22] != "53" {
		return "", "", false
	}
	b, err := hex.DecodeString(h[22:])
	if err != nil {
		return "", "", false
	}
	return h[8:20], string(b), true
}

// pvWhy says in plain words why a PV's device is not linked: the volume
// handle could not be read, the array or system is not one SANset reads, or
// the array does not list the device. "" for a linked PV or one with no device.
func pvWhy(r PVRow, k *ocpArrays) string {
	if r.Linked || r.Backend == "other" {
		return ""
	}
	switch r.Backend {
	case "powermax":
		if r.NAA == "" {
			if sh := ocp.ShortSerial(r.Handle); sh != "" {
				return "array serial " + sh + " in the handle is short and fits no single array SANset reads: not linked"
			}
			return "volume handle not in a form SANset reads: no device"
		}
		if a, d, ok := pmaxFromNAA(r.NAA); ok {
			if !k.pmax[a] {
				return "array " + a + " is not read by SANset (no Unisphere source lists it)"
			}
			return "device " + d + " is not on array " + a + " (deleted, or the PV is newer than the array inventory)"
		}
		return "no array SANset reads lists device " + r.NAA
	case "powerflex":
		sys, vol, ok := ocp.PowerFlexIDs(r.Handle)
		switch {
		case !ok:
			return "volume handle not in a form SANset reads: no volume"
		case sys != "" && !k.pflex[sys]:
			return "PowerFlex system " + sys + " is not read by SANset (no PowerFlex source for it)"
		case sys != "":
			return "volume " + vol + " is not on PowerFlex system " + sys + " (deleted, or the PV is newer than the inventory)"
		case len(k.pflex) == 0:
			return "no PowerFlex system is read by SANset"
		}
		return "volume " + vol + " is on no PowerFlex system SANset reads (or on two: the handle names no system)"
	case "vast":
		if r.VAST != nil && r.VAST.Why != "" {
			return r.VAST.Why
		}
		return "not found on a VAST cluster SANset reads"
	case "ontap":
		return "Trident gave no FlexVol name (internalName): the LUN cannot be found"
	case "fc":
		if r.NAA == "" {
			return "static FC PV given by target WWNs and LUN number, not WWID: no device"
		}
		return "no host or array SANset reads sees device " + r.NAA
	}
	return ""
}

// podCount is a PV's pod count for ocp_pvs.pods: -1 for a Bound PV of a
// cluster whose pods could not be read (not "no pod mounts it").
func podCount(inv *ocp.Inventory, pv ocp.PV) int {
	if inv.PodsUnread && pv.Phase == "Bound" {
		return -1
	}
	return len(pv.Pods)
}

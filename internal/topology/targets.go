package topology

import (
	"sort"
	"strings"
)

// Several array ports per HBA (a zone often holds 2-4 PowerMax FE ports or 4
// NetApp FC LIFs): one path is one HBA with one target port it is zoned to
// and the array presents the device on. These helpers count them per device
// and per fabric, and say which are working.

// NetApp ALUA path states of a Target (Harvest LUN node against LIF home node).
const (
	ALUAOptimized    = "optimized"     // the LIF is on the node that owns the LUN
	ALUANonOptimized = "non-optimized" // another node's LIF: the I/O crosses the cluster interconnect
	// ALUAUnknown: the LUN's node or the LIF's node is not in Harvest's labels. Not
	// counted as optimised or as non-optimised.
	ALUAUnknown = "not known"
)

// Path policy of the array behind a device (PathCount.Policy).
const (
	PolicyALUA         = "alua"          // NetApp: optimised and non-optimised paths
	PolicyActiveActive = "active-active" // PowerMax: every path active, no preference
)

// Down reports whether the target port is known not to serve I/O: an
// ONTAP LIF that is not up (admin down, or its port is).
func (t Target) Down() bool {
	switch strings.ToLower(strings.TrimSpace(t.LIFState)) {
	case "", "up", "online":
		return false
	}
	return true
}

// CurrentNode is the node the LIF serves from now: its current node when
// Harvest gave it, else its home node.
func (t Target) CurrentNode() string {
	if n := strings.TrimSpace(t.Node); n != "" {
		return n
	}
	return strings.TrimSpace(t.HomeNode)
}

// markALUA sets Target.ALUA on a NetApp row's LIFs when both the LUN's node
// and the LIF's node (current, else home) are known: ONTAP serves a LUN best (ALUA optimised)
// through the LIFs of the node that owns it; the HA partner's LIFs and every
// other node's are non-optimised. ALUAUnknown is set when either node is
// unknown (never a guess that all are optimised or all are not). PowerMax
// (all paths active) and PowerFlex (no FC paths) get nothing.
func markALUA(r *PathRow) {
	if r.Platform != "netapp" {
		return
	}
	lunNode := ""
	if r.NetApp != nil {
		lunNode = strings.TrimSpace(r.NetApp.Node)
	}
	for _, list := range []*[]Target{&r.Targets, &r.Unmasked} {
		ts := *list
		for i := range ts {
			if ts[i].CurrentNode() == "" || lunNode == "" {
				ts[i].ALUA = ALUAUnknown
				continue
			}
			ts[i].ALUA = ALUANonOptimized
			if strings.EqualFold(ts[i].CurrentNode(), lunNode) {
				ts[i].ALUA = ALUAOptimized
			}
		}
	}
}

// FabricPaths is one fabric's share of a device's paths.
type FabricPaths struct {
	Fabric      string // "" for HBAs logged in nowhere
	Total, Live int
}

// PathCount counts the paths (HBA x target port) to one device.
type PathCount struct {
	NAA string
	// Total: every HBA x target pair zoned and presenting the device.
	// Live: of those, the HBA is logged in (or its login is not known), the
	// target is logged in to a polled switch (or logins are not known) and
	// is not a LIF that is down. Fewer Live than Total is "fewer paths",
	// not "no path": No is set only when none is live.
	Total, Live int
	// Optimized: live NetApp paths through the LUN's own node (0 elsewhere).
	Optimized int
	// NonOptimized: live NetApp paths through other nodes' LIFs.
	NonOptimized int
	// Unknown: live NetApp paths whose LUN node or LIF node is not known.
	Unknown int
	// Policy: PolicyALUA (NetApp), PolicyActiveActive (PowerMax), "" otherwise.
	Policy    string
	Fabrics   []FabricPaths // by fabric letter, fabrics with a zoned target only
	No        bool          // no live path at all
	OneFabric bool          // live paths on one fabric only (both fabrics polled is the caller's to judge)
}

// pathLive says whether one HBA x target pair carries I/O.
func pathLive(r *PathRow, t Target) bool {
	if !r.HostSeesLUN || t.Down() {
		return false
	}
	// An HBA logged in nowhere carries nothing, unless its login is only unknown.
	if r.Switch == "" && r.LoginUnknown == "" && r.FabricPolled {
		return false
	}
	// A target logged in nowhere polled is down, unless logins are not all read.
	if t.Switch == "" && r.FabricPolled && r.LoginUnknown == "" {
		return false
	}
	return true
}

// CountPaths counts, for each device of rows, its paths: one per HBA row and
// target kept in Targets (the zoned ports in the device's port groups; the
// Unmasked ones carry none of its I/O). Devices come in NAA order. PowerFlex
// rows (no WWPN) are skipped: they go over IP.
func CountPaths(rows []PathRow) []PathCount {
	by := map[string]*PathCount{}
	fab := map[string]map[string]*FabricPaths{}
	for i := range rows {
		r := &rows[i]
		if r.WWPN == "" {
			continue
		}
		c := by[r.NAA]
		if c == nil {
			c = &PathCount{NAA: r.NAA}
			by[r.NAA], fab[r.NAA] = c, map[string]*FabricPaths{}
			switch r.Platform {
			case "netapp":
				c.Policy = PolicyALUA
			case "powermax":
				c.Policy = PolicyActiveActive
			}
		}
		f := fab[r.NAA][r.Fabric]
		for _, t := range r.Targets {
			if f == nil {
				f = &FabricPaths{Fabric: r.Fabric}
				fab[r.NAA][r.Fabric] = f
			}
			c.Total++
			f.Total++
			if !pathLive(r, t) {
				continue
			}
			c.Live++
			f.Live++
			switch t.ALUA {
			case ALUAOptimized:
				c.Optimized++
			case ALUANonOptimized:
				c.NonOptimized++
			default:
				if c.Policy == PolicyALUA {
					c.Unknown++
				}
			}
		}
	}
	out := make([]PathCount, 0, len(by))
	for naa, c := range by {
		live := 0
		for _, f := range fab[naa] {
			c.Fabrics = append(c.Fabrics, *f)
			if f.Live > 0 && f.Fabric != "" {
				live++
			}
		}
		sort.Slice(c.Fabrics, func(i, j int) bool { return c.Fabrics[i].Fabric < c.Fabrics[j].Fabric })
		c.No = c.Total > 0 && c.Live == 0
		c.OneFabric = c.Live > 0 && live == 1
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NAA < out[j].NAA })
	return out
}

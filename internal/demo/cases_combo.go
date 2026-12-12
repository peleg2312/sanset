package demo

import (
	"fmt"
	"strings"
)

// Combined cases: the ground truth for "several causes at once" and "this
// finding is a side effect, not the cause" (docs/diagnosis.md, "Combined
// causes and side effects"; scored by internal/api/diag_accuracy_test.go).
// One VM each (Scenario.Combo, Key combo-<name>), on an array, group, host or ONTAP node no
// other case touches, picked after every other case so those keep theirs.
//
// Timing is part of the truth: the upstream fault rises with the VM's
// latency (at the incident), its side effects minutes later (comboState.lag),
// and a timing decoy was already busy before (comboState.always: its normal
// is as high as now).

// comboState says when each combined case's series rise, by key
// ("feq/<array>", "be/<array>", "wp/<array>", "oio/<vc>/<vm>",
// "na/<node>/<code>", "na/<node>/cpu").
type comboState struct {
	lag    map[string]float64 // seconds after the incident the rise starts
	always map[string]bool    // busy all along: the normal too
}

// comboNoisyVol is the noisy volume of combo-na-neighbour (no VM on it).
const comboNoisyVol = "vol_etl_03"

// rampOf is ramp for a series a combined case may delay or keep busy all along.
func (m *Metrics) rampOf(key string, t float64) float64 {
	c := &m.E.combo
	if c.always[key] {
		return 1
	}
	return m.ramp(t - c.lag[key])
}

// naHas: the node's deep fault list ("slow-disk+back-to-back-cp") holds code.
func naHas(f, code string) bool {
	for _, c := range strings.Split(f, "+") {
		if c == code {
			return true
		}
	}
	return false
}

// naCPUBusy: one of the node's deep faults loads its CPU (all cpu-* but kahuna).
func naCPUBusy(f string) bool {
	for _, c := range strings.Split(f, "+") {
		if strings.HasPrefix(c, "cpu-") && c != "cpu-kahuna" {
			return true
		}
	}
	return false
}

func (p *picker) comboCases(group func(*VMInfo) *GroupInfo, naCase func(code, story string, l NALun) *VMInfo) {
	e := p.e
	st := e.pmaxDeep()
	c := &e.combo
	c.lag, c.always = map[string]float64{}, map[string]bool{}
	const se = 8 * 60 // a side effect rises 8 minutes after its cause
	last := func() *Scenario { return &e.Scenarios[len(e.Scenarios)-1] }
	truth := func(cause string, also, side, decoys []string) {
		sc := last()
		sc.Cause, sc.Also, sc.SideEffects, sc.Decoys, sc.Combo = cause, also, side, decoys, true
	}
	slow := func(v *VMInfo, readFlat bool) {
		g := group(v)
		g.Hot, g.ReadFlat = 4.8, readFlat
		v.Hot, v.ReadFlat = 5.6, readFlat
	}

	// PowerMax, whole arrays.
	if v := p.pick("combo-xcopy-feq", "Storage vMotion copies (XCOPY) flood the array; its front-end queues fill after", "array", false); v != nil {
		st.xcopy[v.Array+"/"+v.Group], st.feQ[v.Array] = true, true
		c.lag["feq/"+v.Array] = se
		slow(v, false)
		truth("pmax-xcopy", nil, []string{"pmax-fe-queue"}, nil)
	}
	if v := p.pick("combo-drives", "Flash drives slow; back-end directors and write pending fill behind them", "array", false); v != nil {
		st.drives[v.Array], st.be[v.Array] = true, true
		e.WPHot[v.Array] = 82
		c.lag["be/"+v.Array], c.lag["wp/"+v.Array] = 6*60, 10*60
		slow(v, false)
		truth("pmax-drives", nil, []string{"pmax-be-director", "pmax-write-pending"}, nil)
	}
	if v := p.pick("combo-rdf-wp", "SRDF directors busy; writes pile up in cache (write pending) after", "array", false); v != nil {
		st.rdf[v.Array] = true
		e.SRDF = append(e.SRDF, SRDFInfo{Array: v.Array, SG: v.Group, Remote: e.Arrays[len(e.Arrays)-1], Group: 13, Label: "APP_SYNC3", Mode: "Synchronous", State: "Synchronized"})
		e.RDFSHot[v.Array+"/13"] = 3.8
		e.WPHot[v.Array] = 82
		c.lag["wp/"+v.Array] = se
		slow(v, true)
		truth("pmax-rdf-director", nil, []string{"pmax-write-pending"}, nil)
	}
	// Decoy off the path: a front-end port of the same array, on a director
	// the VM's paths do not use, is busy; the VM's own group is the cause.
	if v := p.pick("combo-decoy-offpath", "Storage group slow; another director's port on the same array is busy (not on this VM's path)", "array", false); v != nil {
		used := map[string]bool{}
		port := map[string]string{} // WWPN -> port ID on this array
		for _, inv := range e.Inputs.PowerMax {
			for _, a := range inv.Arrays {
				if a.Array == v.Array {
					for _, pt := range a.Ports {
						port[pt.WWPN] = pt.ID
					}
				}
			}
		}
		for _, w := range p.hbas(v) {
			for _, t := range p.targets[w] {
				for _, f := range e.FE {
					if f.Array == v.Array && port[t] != "" && f.ID == port[t] {
						used[f.Director] = true
					}
				}
			}
		}
		for i := range e.FE {
			if f := &e.FE[i]; f.Array == v.Array && !used[f.Director] {
				f.Hot = 62
				break
			}
		}
		group(v).Hot = 5.3
		v.Hot = 5.8
		truth("pmax-group", nil, nil, []string{"pmax-fe-port", "pmax-fe-director"})
	}
	// Fast VM on an array with a warning: its back-end directors are busy, the VM is not slow.
	if v := p.pick("combo-fast-warning", "Fast VM on an array whose back-end directors are busy: nothing to blame", "array", false); v != nil {
		st.be[v.Array] = true
		truth("clean", nil, nil, []string{"pmax-be-director"})
	}

	// PowerMax, one group (and its host).
	if v := p.pick("combo-array-hostq", "Storage group slow; the VM's outstanding I/O piles up behind it", "group", false); v != nil {
		group(v).Hot = 5.3
		v.Hot, v.OIO = 5.8, 96
		c.lag["oio/"+v.VC+"/"+v.Name] = 4 * 60
		truth("pmax-group", nil, []string{"host-queue"}, nil)
	}
	// Two independent causes: the group's host I/O limit (about 60 %) and
	// slow drain on the host's switch port (about 30 %), from the same moment.
	// The limit's delay (IOLimit/16 ms per I/O, cases_pmax_deep.go) and what
	// the array does not account for (the VM minus the group: host and
	// fabric, where the drain sits) each carry their own noise; at 3 ms each
	// (limit 48 %) they tied and the hour picked the verdict. These keep the
	// drain under 70 % of the limit and over 25 % of the VM's latency at any
	// moment of the week (combo_test.go TestComboIOLimitDrainShares).
	p.fiFault = true // the drain is on the FI's F port-channel: a UCS domain of its own
	if v := p.pick("combo-iolimit-drain", "Host I/O limit (most of it) and slow drain on the switch ports toward the host's FI (some) at once", "group", false); v != nil {
		g := group(v)
		g.Hot, g.IOLimit = 4.4, 76
		if pi, ok := p.portOf[p.hbas(v)[0]]; ok {
			e.onMembers(pi, true, func(m *PortInfo, _ *FIPort) { m.TxWait = 0.08 })
		}
		v.Hot = 6.2
		truth("pmax-io-limit", []string{"fab-slow-drain-host"}, nil, nil)
	}
	p.fiFault = false

	// ONTAP: each on a node and aggregate of its own (ntap-01-21 ..).
	delay := func(top string, share float64) map[string]float64 {
		d := map[string]float64{top: share}
		for k, x := range naNormalDelay {
			if k != top {
				d[k] = x * (1 - share)
			}
		}
		return d
	}
	na := func(code, story string, l NALun) *VMInfo {
		v := naCase(code, story, l)
		if v == nil {
			return nil
		}
		last().Key = code
		p.shared[v.VC+"/"+v.Host] = 3 // no other case on its host (the ONTAP cases take up to 3)
		return v
	}
	if v := na("combo-na-disk-cp", "One slow disk in the aggregate; the node falls into back-to-back CPs after", NALun{Hot: 6, Node: "ntap-01-21", Deep: "slow-disk+back-to-back-cp", Delay: delay("Disk", 0.7)}); v != nil {
		c.lag["na/ntap-01-21/back-to-back-cp"] = se
		truth("na-slow-disk", nil, []string{"na-back-to-back-cp"}, nil)
	}
	if v := na("combo-na-sm-wafl", "SnapMirror transfer from the LUN's volume; node CPU busy in WAFL after", NALun{Hot: 6, Node: "ntap-01-22", Deep: "snapmirror-transfer+cpu-wafl"}); v != nil {
		c.lag["na/ntap-01-22/cpu"], c.lag["na/ntap-01-22/cpu-wafl"] = 6*60, 6*60
		truth("na-snapmirror-transfer", nil, []string{"na-cpu-wafl"}, nil)
	}
	if v := na("combo-na-neighbour", "A neighbour volume jumped 6x; the aggregate's disks are busy after", NALun{Hot: 6, Node: "ntap-01-23", Deep: "neighbour+disks-busy", Delay: delay("Disk", 0.6)}); v != nil {
		c.lag["na/ntap-01-23/disks-busy"] = 5 * 60
		nl := e.NALuns[len(e.NALuns)-1]
		e.NALuns = append(e.NALuns, NALun{Cluster: nl.Cluster, SVM: nl.SVM, Volume: comboNoisyVol, LUN: "etl_03_01", Node: nl.Node, Aggr: nl.Aggr,
			Serial: fmt.Sprintf("%x", fmt.Sprintf("80Kq%08X", h32(comboNoisyVol))), Base: 0.4, IOPS: 1500, Delay: naNormalDelay})
		truth("na-neighbour", nil, []string{"na-disks-busy"}, nil)
	}
	// The aggregate's disks all busy: the aggregate passes its optimal point
	// (the same thing seen by ONTAP's headroom) and, 8 minutes later, the
	// node falls into back-to-back CPs, a side effect of the slow disks.
	if v := na("combo-na-disks-cp-head", "Every disk of the aggregate busy; it passes its optimal point and the node runs back-to-back CPs after", NALun{Hot: 6, Node: "ntap-01-28", Deep: "disks-busy+back-to-back-cp+aggr-head", Delay: delay("Disk", 0.7)}); v != nil {
		c.lag["na/ntap-01-28/back-to-back-cp"] = se
		truth("na-disks-busy", nil, []string{"na-back-to-back-cp"}, nil)
	}
	if v := na("combo-cpu-naqos", "ONTAP QoS throttles the LUN; the VM also waits for CPU (CPU ready)", NALun{Hot: 5.5, Node: "ntap-01-01", Delay: delay("Throttle", 0.75)}); v != nil {
		v.Ready = 14
		truth("na-throttle", []string{"host-cpu"}, nil, nil)
	}
	// Timing decoy: the node's CPU has been busy in WAFL all week (normal
	// as high as now); the VM slowed today from one slow disk.
	if v := na("combo-decoy-timing", "One slow disk; the node's CPU is busy too, but has been all week", NALun{Hot: 6, Node: "ntap-01-24", Deep: "slow-disk+cpu-wafl", Delay: delay("Disk", 0.7)}); v != nil {
		c.always["na/ntap-01-24/cpu"], c.always["na/ntap-01-24/cpu-wafl"] = true, true
		truth("na-slow-disk", nil, nil, []string{"na-cpu-wafl"})
	}
}

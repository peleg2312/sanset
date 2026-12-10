package sim

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"time"
)

// FaultCombo plants combined causes and side effects on three PowerMax arrays
// (docs/simulation.md, "Combined causes"), the sansim twin of the demo's
// internal/demo/cases_combo.go, scored by scripts/diag-accuracy.sh:
//
//   - xcopy: one cluster storage group copies with VAAI XCOPY (600-900 MB/s)
//     and is slow; the array's front-end directors' queues fill
//     (QueueDepthUtilization 88-96 %) behind it. Cause pmax-xcopy, side effect
//     pmax-fe-queue.
//   - drives: one group slow; the array's disk group answers in 6-8 ms and its
//     back-end directors are 86-94 % busy behind the drives. Cause pmax-drives,
//     side effect pmax-be-director.
//   - warning: back-end directors 86-94 % busy, no group slow: its VMs are fast
//     and must stay clean (decoy pmax-be-director).
//
// The arrays: the first three past array 0 (the deep modes' array) that are
// neither busy on a bad day (a%4 == 1) nor on Unisphere 2 (its bad-day outage).
const FaultCombo = "combo"

func init() { FaultModes = append(FaultModes, FaultCombo) }

// comboPlan is what the combo mode hits: array index and storage group.
type comboPlan struct {
	xcopyA, drivesA, warnA int
	xcopySG, drivesSG      string
}

// combo is the plan plantCombo made (nil when the mode is off).
func (e *Estate) combo() *comboPlan {
	if !e.Fault(FaultCombo) {
		return nil
	}
	return e.comboP
}

// makeCombo works out the plan (nil when the estate is too small).
func (e *Estate) makeCombo() *comboPlan {
	pick := func(a int) string { // a cluster group, not hot already, without the large-I/O twist
		for _, sg := range sortedKeys(e.SGs[a]) {
			if strings.HasPrefix(sg, "SG_CL-") && sg != SharedSG && !e.HotSGs[a][sg] && fnvIdx(sg, 3) != 0 {
				return sg
			}
		}
		return ""
	}
	p := &comboPlan{xcopyA: -1, drivesA: -1, warnA: -1}
	for a := 1; a < len(e.SGs); a++ {
		if a%4 == 1 || a%5 == 1 {
			continue
		}
		sg := pick(a)
		switch {
		case p.xcopyA < 0 && sg != "":
			p.xcopyA, p.xcopySG = a, sg
		case p.drivesA < 0 && sg != "":
			p.drivesA, p.drivesSG = a, sg
		case p.warnA < 0 && sg != "": // a group of fast VMs
			p.warnA = a
		}
	}
	if p.xcopyA < 0 || p.drivesA < 0 || p.warnA < 0 {
		return nil
	}
	return p
}

// plantCombo makes the combo groups hot, so Aria shows their VMs slow (SetFaults).
func (e *Estate) plantCombo() {
	e.comboP = nil
	if !e.Fault(FaultCombo) {
		return
	}
	p := e.makeCombo()
	if p == nil {
		return
	}
	e.comboP = p
	for _, x := range []struct {
		a  int
		sg string
	}{{p.xcopyA, p.xcopySG}, {p.drivesA, p.drivesSG}} {
		if x.sg != "" {
			e.HotSGs[x.a][x.sg] = true
		}
	}
}

// comboRow overrides a deep Unisphere row on the combo arrays (faults_pmax_deep.go).
func (e *Estate) comboRow(a int, cat, id string, t time.Time, row map[string]any) map[string]any {
	p := e.combo()
	if p == nil {
		return row
	}
	n := func(k string) float64 { return noise(id+k+"combo", t.Unix()) }
	switch {
	case cat == "StorageGroup" && a == p.xcopyA && id == p.xcopySG:
		row["VAAIXCopyMB"] = 600 + 300*n("xc")
	case cat == "FEDirector" && a == p.xcopyA:
		row["QueueDepthUtilization"] = 88 + 8*n("qd")
		row["PercentBusy"] = 20 + 20*n("busy")
	case cat == "DiskGroup" && a == p.drivesA:
		rt := 6 + 2*n("rt")
		row["ResponseTime"], row["ReadResponseTime"], row["WriteResponseTime"] = rt, rt*0.9, rt*1.2
	case cat == "BEDirector" && (a == p.drivesA || a == p.warnA):
		row["PercentBusy"] = math.Round(86 + 8*n("be"))
	}
	return row
}

// TruthRow is one VM of the combo ground truth (`sansim -truth`), in the
// shape internal/api/diag_accuracy_test.go reads: a planted Cause (with Also,
// SideEffects and Decoys), "clean" for a fast VM beside a planted warning, or
// Healthy for a sample VM nothing slows.
type TruthRow struct {
	VC, VM            string
	Cause             string   `json:",omitempty"`
	Also, SideEffects []string `json:",omitempty"`
	Decoys            []string `json:",omitempty"`
	Healthy           bool     `json:",omitempty"`
	Combo             bool     `json:",omitempty"`
}

// ComboTruth lists up to perCase VMs of each combo case and a seeded sample of
// other VMs (healthy when Aria does not show them slow).
func (e *Estate) ComboTruth(perCase, sample int) []TruthRow {
	p := e.combo()
	facts := e.pathFacts()
	hot := e.hotVMs()
	dev := map[string]*Device{}
	for _, d := range e.Devices {
		dev[d.NAA] = d
	}
	for _, ds := range e.ByArray {
		for _, d := range ds {
			dev[d.NAA] = d
		}
	}
	ds := map[string]dsInfo{}
	for vc, list := range e.DS {
		for _, d := range list {
			ds[vc+"/"+d.Name] = d
		}
	}
	// onlyOn: the VM's only disk is its datastore, on group sg of array a ("": any group).
	onlyOn := func(v *VM, a int, sg string) bool {
		if len(v.RDMs) > 0 || len(v.DataDS) > 0 {
			return false
		}
		d, ok := ds[v.VC+"/"+v.Datastore]
		if !ok {
			return false
		}
		x := dev[d.NAA]
		if x == nil || x.Array != a {
			return false
		}
		return sg == "" || len(x.SGs) > 0 && x.SGs[0] == sg && len(x.SGs) == 1
	}
	var out []TruthRow
	n := map[string]int{}
	used := map[int]bool{}
	if p != nil {
		for i, v := range e.VMs {
			f := facts[i]
			other := f.pfReb || f.naHot || f.drain || f.vastSlow || f.onBusy
			row := TruthRow{VC: v.VC, VM: v.Name, Combo: true}
			switch {
			case other:
				continue
			case onlyOn(v, p.xcopyA, p.xcopySG) && hot[AriaID(v)]:
				row.Cause, row.SideEffects = "pmax-xcopy", []string{"pmax-fe-queue"}
			case onlyOn(v, p.drivesA, p.drivesSG) && hot[AriaID(v)]:
				row.Cause, row.SideEffects = "pmax-drives", []string{"pmax-be-director"}
			case onlyOn(v, p.warnA, "") && !hot[AriaID(v)]:
				row.Cause, row.Decoys = "clean", []string{"pmax-be-director"}
			default:
				continue
			}
			if n[row.Cause] >= perCase {
				continue
			}
			n[row.Cause]++
			used[i] = true
			out = append(out, row)
		}
	}
	r := rand.New(rand.NewPCG(20261210, 2))
	for _, i := range r.Perm(len(e.VMs)) {
		if sample <= 0 {
			break
		}
		if used[i] {
			continue
		}
		v := e.VMs[i]
		sample--
		out = append(out, TruthRow{VC: v.VC, VM: v.Name, Healthy: !hot[AriaID(v)]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Cause > out[j].Cause })
	return out
}

// WriteComboTruth writes ComboTruth as JSON (sansim -truth).
func (e *Estate) WriteComboTruth(path string, perCase, sample int) error {
	rows := e.ComboTruth(perCase, sample)
	b, err := json.MarshalIndent(rows, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return fmt.Errorf("truth: %w", err)
	}
	return nil
}

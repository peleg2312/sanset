package demo

import (
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The change follow-up's story (docs/change-followup.md): seven hours ago a
// ticket moved 12 devices from SG_FIN_01 to SG_FIN_02, but one (1FA3F) was
// left behind, and someone added a zone on fabric A that no ticket names.

const (
	FinFrom, FinTo = "SG_FIN_01", "SG_FIN_02"
	finFirst       = 0x1FA34 // 1FA34..1FA3F; ids above the estate's own
	finDevs        = 12
	finLeft        = 1 // the last device stays in SG_FIN_01
	finZone        = "z_tmp_fin_migration"
	finAgo         = 7 * time.Hour
)

// finArray is the array the FIN storage groups live on.
func (e *Estate) finArray() string {
	if len(e.Arrays) < 4 {
		return ""
	}
	return e.Arrays[3]
}

// finCase adds the FIN devices as they are now: 11 in SG_FIN_02, one in SG_FIN_01,
// and the unplanned zone on fabric A.
func (e *Estate) finCase() {
	a := e.finArray()
	if a == "" {
		return
	}
	for _, inv := range e.Inputs.PowerMax {
		for i := range inv.Arrays {
			if inv.Arrays[i].Array != a {
				continue
			}
			for k := 0; k < finDevs; k++ {
				sg := FinTo
				if k >= finDevs-finLeft {
					sg = FinFrom
				}
				inv.Arrays[i].Volumes = append(inv.Arrays[i].Volumes, unisphere.Volume{ID: fmt.Sprintf("%05X", finFirst+k), Name: "fin_ledger",
					NAA: pmaxNAA(a, fmt.Sprintf("%05X", finFirst+k), fmt.Sprintf("naa.60000970000%s5346%010x", a[len(a)-7:], finFirst+k)), SizeBytes: 256 << 30, SGs: []string{sg}})
			}
		}
	}
	for _, f := range e.Inputs.Fabric {
		if f.Fabric != "A" || len(f.Zones) == 0 {
			continue
		}
		z := f.Zones[0]
		f.Zones = append(f.Zones, mds.Zone{VSAN: z.VSAN, Zoneset: z.Zoneset, Name: finZone, Members: append([]string(nil), z.Members...)})
	}
}

// finUndo is the estate before the FIN ticket: all 12 in SG_FIN_01, no extra zone.
func finUndo(e *Estate) {
	for _, inv := range e.Inputs.PowerMax {
		for i := range inv.Arrays {
			for j, v := range inv.Arrays[i].Volumes {
				if v.Name == "fin_ledger" {
					inv.Arrays[i].Volumes[j].SGs = []string{FinFrom}
				}
			}
		}
	}
	for _, f := range e.Inputs.Fabric {
		f.Zones = dropZones(f.Zones, finZone)
	}
}

// SamplePlan is a saved change plan of the demo (api.SavedPlan without the parse).
type SamplePlan struct {
	ID, Ticket, Text, By string
	From, To             time.Time
}

// SamplePlans are the demo's saved change plans: the FIN move (ended, partly
// done, with an unplanned zone), and two plans for later this week, one with
// gaps (fabric A then B with no wait, no rollback, two SDSs of one domain,
// firmware on a switch that carries the only path of a host) that overlaps
// the other on that switch (faultHost's fabric A switch, mds-a-01 at site
// scale: the switch its domain's FI lands on). built is when the topology was built (the FIN
// change is seven hours before it); now places the plans to come.
func (e *Estate) SamplePlans(built, now time.Time) []SamplePlan {
	a := e.finArray()
	swA := "mds-a-03"
	for _, x := range e.Exports {
		if h, ok := x.ESX[faultHost]; ok && len(h.PWWNs) > 0 && e.swOf[h.PWWNs[0]] != "" {
			swA = e.swOf[h.PWWNs[0]]
		}
	}
	swB := strings.Replace(swA, "mds-a-", "mds-b-", 1)
	next := now.Add(48 * time.Hour)
	next = time.Date(next.Year(), next.Month(), next.Day(), 22, 0, 0, 0, time.Local)
	return []SamplePlan{
		{ID: "demo-fin", Ticket: "CHG0012377", By: "d.cohen", From: built.Add(-finAgo - time.Hour), To: built.Add(-finAgo + 15*time.Minute),
			Text: strings.Join([]string{
				fmt.Sprintf("1. Move 12 devices %05X-%05X from %s to %s on array %s", finFirst, finFirst+finDevs-1, FinFrom, FinTo, a),
				"2. Replace SFP on mds-a-02 fc1/7",
				"Rollback: move the devices back to " + FinFrom,
			}, "\n")},
		{ID: "demo-nxos", Ticket: "CHG0012420", By: "y.levi", From: next, To: next.Add(4 * time.Hour),
			Text: strings.Join([]string{
				"1. NX-OS upgrade on " + swA,
				"2. NX-OS upgrade on " + swB,
				"3. Reboot sds-02 of pflex-dc1 for BIOS",
				"4. Reboot sds-03 of pflex-dc1 for BIOS",
			}, "\n")},
		{ID: "demo-sfp", Ticket: "CHG0012433", By: "a.mizrahi", From: next.Add(time.Hour), To: next.Add(3 * time.Hour),
			Text: "1. Replace SFP on " + swA + " fc1/5\nVerify the port is up and the HBA logged in again.\nRollback: put the old SFP back."},
	}
}

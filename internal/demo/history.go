package demo

import (
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Change history for the demo: the estate as it was before each of these
// changes, so the Changes page and the VM pages have a story to show. Each
// change is undone on the estate built for any time before it happened; the
// demo builds topology.db once per change, oldest first (see Past).
type pastChange struct {
	Ago  time.Duration
	Undo func(e *Estate)
}

// blip is a state that held only between Until and Ago ago (a path lost
// Until ago and restored Ago ago): its undo applies to builds in that window.
type blip struct {
	Ago, Until time.Duration
	Undo       func(e *Estate)
}

var history = []pastChange{
	// The WEB-PROD migration's waves (migration.go): before each, its VMs were on the old array.
	{4 * 24 * time.Hour, func(e *Estate) { migUndo(e, 1) }},
	{2 * 24 * time.Hour, func(e *Estate) { migUndo(e, 2) }},
	// ora-prod-db71's datastore was grown a week ago.
	{6 * 24 * time.Hour, func(e *Estate) {
		vc, x, vm := e.vm("ora-prod-db71")
		if x == nil {
			return
		}
		if ds, ok := x.DS[vm.Datastore]; ok {
			ds.Size /= 2
			x.DS[vm.Datastore] = ds
		}
		_ = vc
	}},
	// A host was zoned to its array four days ago (one zone per HBA, both fabrics).
	{4 * 24 * time.Hour, func(e *Estate) {
		for _, f := range e.Inputs.Fabric {
			f.Zones = dropZones(f.Zones, "z_esx-r40-01_")
		}
	}},
	// Six devices joined SG_ORA_RAC two days ago: the RMAN backup that now
	// saturates the array front end (ora-prod-db71's case) reads them.
	{2 * 24 * time.Hour, func(e *Estate) {
		n := 0
		for _, inv := range e.Inputs.PowerMax {
			for a := range inv.Arrays {
				vols := inv.Arrays[a].Volumes
				for i := len(vols) - 1; i >= 0 && n < 6; i-- {
					if has(vols[i].SGs, "SG_ORA_RAC") {
						vols[i].SGs = without(vols[i].SGs, "SG_ORA_RAC")
						n++
					}
				}
			}
		}
	}},
	// DRS moved a few VMs yesterday.
	{26 * time.Hour, func(e *Estate) {
		for _, name := range []string{"app-0421", "app-0422", "web-018"} {
			_, x, vm := e.vm(name)
			if x == nil {
				continue
			}
			if other := sibling(x, vm.Hostname); other != "" {
				vm.Hostname = other
				x.VMs[name] = vm
			}
		}
	}},
	// An RDM was added to sql-prd-01 this morning.
	{20 * time.Hour, func(e *Estate) {
		for _, x := range e.Exports {
			for _, name := range sortedNames(x.VMs) {
				vm := x.VMs[name]
				if strings.HasPrefix(name, "sql-prd-") && len(vm.NAAs) > 0 {
					vm.NAAs = vm.NAAs[:len(vm.NAAs)-1]
					x.VMs[name] = vm
					return
				}
			}
		}
	}},
	// Time machine story (docs/time-machine.md): ten hours ago one of sql-prd-03's
	// devices moved into SG_SQL_PRD from SG_SQL_STAGE.
	{10 * time.Hour, func(e *Estate) {
		_, x, vm := e.vm(tmVM)
		if x == nil {
			return
		}
		naa := x.DS[vm.Datastore].NAA
		for _, inv := range e.Inputs.PowerMax {
			for a := range inv.Arrays {
				vols := inv.Arrays[a].Volumes
				for i := range vols {
					if strings.EqualFold(vols[i].NAA, naa) && has(vols[i].SGs, "SG_SQL_PRD") {
						vols[i].SGs = append(without(vols[i].SGs, "SG_SQL_PRD"), "SG_SQL_STAGE")
					}
				}
			}
		}
	}},
	// Seven hours ago CHG0012377 moved 11 of its 12 FIN devices, and a zone
	// no ticket names appeared on fabric A (followup.go).
	{finAgo, finUndo},
	// esx-r07-15's fabric B HBA logged out five hours ago: its VMs are down to one fabric.
	{5 * time.Hour, func(e *Estate) {
		for _, x := range e.Exports {
			h, ok := x.ESX[faultHost]
			if !ok {
				continue
			}
			var aSwitch string
			for _, w := range h.PWWNs {
				if sw := e.swOf[w]; strings.Contains(sw, "-a-") {
					aSwitch = sw
				}
			}
			for _, w := range h.PWWNs {
				if _, in := e.swOf[w]; in || aSwitch == "" {
					continue
				}
				sw := strings.Replace(aSwitch, "-a-", "-b-", 1)
				for _, f := range e.Inputs.Fabric {
					if f.Switch == sw {
						port := "fc1/48"
						f.Ports = append(f.Ports, mds.Port{Name: port, VSAN: 20, State: "up", Mode: "F", Speed: "32G"})
						f.Logins = append(f.Logins, mds.Login{Port: port, VSAN: 20, FCID: "0x9a0f00", WWPN: w})
					}
				}
			}
		}
	}},
	// Two hosts stopped seeing an old unused device three hours ago (masking cleanup).
	{3 * time.Hour, func(e *Estate) {
		x := e.Exports[0]
		names := sortedNames(x.ESX)
		for _, hn := range names[:2] {
			h := x.ESX[hn]
			h.LUNs = append(append([]string(nil), h.LUNs...), "naa.60000970000197900111533030304646")
			x.ESX[hn] = h
		}
	}},
}

var blips = []blip{
	// Time machine story (docs/time-machine.md): sql-prd-03's host lost its
	// fabric A path 30 hours ago and got it back two hours later.
	{Ago: tmRestoredAgo, Until: tmLostAgo, Undo: func(e *Estate) {
		_, x, vm := e.vm(tmVM)
		if x == nil {
			return
		}
		for _, w := range x.ESX[vm.Hostname].PWWNs {
			sw := e.swOf[w]
			if !strings.Contains(sw, "-a-") {
				continue
			}
			for _, f := range e.Inputs.Fabric {
				if f.Switch != sw {
					continue
				}
				out := f.Logins[:0:0]
				for _, l := range f.Logins {
					if l.WWPN != w {
						out = append(out, l)
					}
				}
				f.Logins = out
			}
		}
	}},
}

// The time machine's demo VM and when its path was lost and restored.
const (
	tmVM          = "sql-prd-03"
	tmLostAgo     = 30 * time.Hour
	tmRestoredAgo = 28 * time.Hour
)

// Past returns, oldest first, the build times of the demo's history and, for
// each, a function that turns a freshly built estate into the estate as it
// was then.
func Past(now time.Time) []struct {
	At    time.Time
	Shape func(e *Estate)
} {
	var out []struct {
		At    time.Time
		Shape func(e *Estate)
	}
	// One build before every change, then one after each change but the
	// newest (the current estate is built by the caller). Changes at the
	// same time share a build.
	agos := map[time.Duration]bool{}
	oldest, newest := time.Duration(0), time.Duration(1<<62)
	for _, c := range history {
		agos[c.Ago] = true
		oldest, newest = max(oldest, c.Ago), min(newest, c.Ago)
	}
	for _, b := range blips {
		agos[b.Ago], agos[b.Until] = true, true
	}
	for _, w := range nxosWaves {
		agos[w.Ago] = true
	}
	for _, a := range esxWaves {
		agos[a] = true
	}
	delete(agos, newest)
	agos[oldest+24*time.Hour] = true
	var times []time.Duration
	for a := range agos {
		times = append(times, a)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] > times[j] })
	for _, ago := range times {
		ago := ago
		out = append(out, struct {
			At    time.Time
			Shape func(e *Estate)
		}{now.Add(-ago), func(e *Estate) {
			for _, c := range history {
				if c.Ago < ago { // happened after this build
					c.Undo(e)
				}
			}
			for _, b := range blips {
				if b.Ago < ago && ago <= b.Until {
					b.Undo(e)
				}
			}
			e.undoVersions(ago)
		}})
	}
	return out
}

// vm finds a VM's export.
func (e *Estate) vm(name string) (string, *kuparashit.Export, kuparashit.VM) {
	for _, x := range e.Exports {
		if v, ok := x.VMs[name]; ok {
			return x.VC, x, v
		}
	}
	return "", nil, kuparashit.VM{}
}

// sibling is another host of the same cluster.
func sibling(x *kuparashit.Export, host string) string {
	c := x.ESX[host].Cluster
	for _, hn := range sortedNames(x.ESX) {
		if hn != host && x.ESX[hn].Cluster == c && hn != faultHost {
			return hn
		}
	}
	return ""
}

func dropZones(zs []mds.Zone, prefix string) []mds.Zone {
	out := zs[:0]
	for _, z := range zs {
		if !strings.HasPrefix(z.Name, prefix) {
			out = append(out, z)
		}
	}
	return out
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func without(xs []string, x string) []string {
	var out []string
	for _, v := range xs {
		if v != x {
			out = append(out, v)
		}
	}
	return out
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

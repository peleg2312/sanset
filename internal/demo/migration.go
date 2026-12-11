package demo

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The migration tracker's and the decommission check's case
// (docs/migration.md, docs/decommission.md): the first WEB-PROD cluster is
// moving from an old PowerMax (MigOldArray, retiring) to the array it uses
// today. A third of its VMs moved four days ago, a third two days ago, the
// rest are still on the old array; one VM has its home on the new array and
// an RDM still on the old one (split); one VM moved two days ago runs slower
// since (its new storage group is slower: layer at fault array). The old
// array is half empty: the moved waves' datastores are still mounted and
// masked with no VM and no I/O since their wave, one spare group is masked
// nowhere and idle, the live group still has SRDF and SnapVX snapshots, and
// zones from the cluster's HBAs to its ports.

// MigOldArray is the demo's retiring PowerMax.
const MigOldArray = "000197901300"

// Ages of the demo migration's events.
const (
	MigCreatedAgo = 5 * 24 * time.Hour
	migWave1Ago   = 4 * 24 * time.Hour
	migWave2Ago   = 2 * 24 * time.Hour
	migSlowMs     = 3.0 // extra latency of the slow VM's new group after its move
)

// migState is the demo migration's plan, kept on the Estate so the history
// undo (history.go) and the fake metrics (metrics.go) find it.
type migState struct {
	vc, cluster, newArray string
	wave1, wave2, stay    []string
	split, slow           string
	dsOld                 map[string]string // VM -> its datastore on the old array before its wave
	idleSince             map[string]time.Duration
	slowGroup             string
}

// SampleMigration is the demo's saved migration ("" names when the estate has no case).
type SampleMigration struct {
	Name     string
	Old, New string // PowerMax serials
	Created  time.Time
	Cluster  string // vc/cluster
	Slow     string // vc/vm slower after the move
	Split    string
}

// SampleMigration is the saved migration of the demo case, created at now - MigCreatedAgo.
func (e *Estate) SampleMigration(now time.Time) (SampleMigration, bool) {
	m := e.mig
	if m.newArray == "" {
		return SampleMigration{}, false
	}
	return SampleMigration{Name: "WEB-PROD off " + MigOldArray, Old: MigOldArray, New: m.newArray, Created: now.Add(-MigCreatedAgo),
		Cluster: m.vc + "/" + m.cluster, Slow: m.vc + "/" + m.slow, Split: m.vc + "/" + m.split}, true
}

func (e *Estate) migrationCase() {
	if len(e.Inputs.PowerMax) == 0 || e.fab == nil {
		return
	}
	// The first WEB-PROD cluster, and its plain VMs.
	var x *kuparashit.Export
	var hosts []string
	for _, ex := range e.Exports {
		for n, h := range ex.ESX {
			if h.Cluster == "WEB-PROD" {
				x = ex
				hosts = append(hosts, n)
			}
		}
		if x != nil {
			break
		}
	}
	if x == nil || len(hosts) < 2 {
		return
	}
	sort.Strings(hosts)
	special := map[string]bool{}
	for _, s := range e.Scenarios {
		special[s.VM] = true
	}
	var vms []string
	newArray := ""
	for i := range e.VMs {
		v := &e.VMs[i]
		if v.VC != x.VC || v.Cluster != "WEB-PROD" {
			continue
		}
		if newArray == "" {
			newArray = v.Array
		}
		if special[v.Name] || v.Hot > 0 || v.RDMs > 0 {
			continue
		}
		vms = append(vms, v.Name)
	}
	sort.Strings(vms)
	if len(vms) < 12 || newArray == "" {
		return
	}
	m := &e.mig
	m.vc, m.cluster, m.newArray = x.VC, "WEB-PROD", newArray
	m.dsOld, m.idleSince = map[string]string{}, map[string]time.Duration{}
	n := len(vms)
	m.stay = vms[:n*35/100]
	m.wave1 = vms[n*35/100 : n*65/100]
	m.wave2 = vms[n*65/100 : n*95/100]
	// The rest (5%) were on the new array before: "on the new arrays, never on the old".
	m.split, m.slow = m.wave1[0], m.wave2[0]

	// The old array, with two FE ports per fabric at the cluster's switches.
	old := unisphere.ArrayInventory{Array: MigOldArray, Ucode: "5978.711.711"}
	fabSw := map[string]string{} // fabric -> switch
	for _, hn := range hosts {
		for _, w := range x.ESX[hn].PWWNs {
			if sw := e.swOf[w]; sw != "" {
				if _, ok := fabSw[e.fab[sw].Fabric]; !ok {
					fabSw[e.fab[sw].Fabric] = sw
				}
			}
		}
	}
	portsOf := map[string][]string{} // fabric -> old port WWPNs
	var pgPorts []string
	for f, fl := range []string{"A", "B"} {
		sw := fabSw[fl]
		if sw == "" {
			continue
		}
		inv := e.fab[sw]
		dom := "0x01"
		if len(inv.Logins) > 0 && len(inv.Logins[0].FCID) >= 4 {
			dom = inv.Logins[0].FCID[:4]
		}
		n9 := 0
		for _, p := range inv.Ports {
			if strings.HasPrefix(p.Name, "fc9/") {
				n9++
			}
		}
		for k := 0; k < 2; k++ {
			w := fmt.Sprintf("50:00:09:73:30:%02x:%02x:%02x", f, k, 4+f)
			pn := fmt.Sprintf("fc9/%d", n9+k+1)
			vsan := 10 + 10*f
			inv.Ports = append(inv.Ports, mds.Port{Name: pn, VSAN: vsan, State: "up", Mode: "F", Speed: "16G"})
			inv.Logins = append(inv.Logins, mds.Login{Port: pn, VSAN: vsan, FCID: fmt.Sprintf("%sff%02x", dom, k+1), WWPN: w})
			e.Ports = append(e.Ports, PortInfo{Switch: sw, Fabric: fl, Port: pn})
			id := fmt.Sprintf("FA-%dD:%d", k+1, 4+f)
			old.Ports = append(old.Ports, unisphere.Port{ID: id, WWPN: w})
			e.FE = append(e.FE, FEInfo{Array: MigOldArray, ID: id, Director: fmt.Sprintf("FA-%dD", k+1), Busy: 8})
			portsOf[fl] = append(portsOf[fl], w)
			pgPorts = append(pgPorts, id)
		}
	}
	// Zones: every HBA of the cluster to the old array's ports of its fabric.
	var igWWPNs []string
	for _, hn := range hosts {
		for k, w := range x.ESX[hn].PWWNs {
			sw := e.swOf[w]
			if sw == "" {
				continue
			}
			inv := e.fab[sw]
			if len(portsOf[inv.Fabric]) == 0 {
				continue
			}
			igWWPNs = append(igWWPNs, w)
			vsan := 10
			if inv.Fabric == "B" {
				vsan = 20
			}
			inv.Zones = append(inv.Zones, mds.Zone{VSAN: vsan, Zoneset: "zs_" + strings.ToLower(inv.Fabric),
				Name: fmt.Sprintf("z_%s_hba%d_1300", hn, k), Members: append([]string{w}, portsOf[inv.Fabric]...)})
		}
	}
	seq := 0
	dev := func(sg string, size int64, name string) string {
		seq++
		id := fmt.Sprintf("%05X", 0xF0000+seq)
		naa := fmt.Sprintf("naa.60000970000%s5330%s", MigOldArray[len(MigOldArray)-7:], strings.ToLower(fmt.Sprintf("%010X", 0xF0000+seq)))
		old.Volumes = append(old.Volumes, unisphere.Volume{ID: id, Name: name, NAA: naa, SizeBytes: size, SGs: []string{sg}})
		return naa
	}
	seeAll := func(naas ...string) {
		for _, hn := range hosts {
			h := x.ESX[hn]
			h.LUNs = append(h.LUNs, naas...)
			x.ESX[hn] = h
		}
	}
	// Datastores on the old array: one per 6 VMs of each part.
	place := func(part []string, sg, prefix string) {
		var ds string
		for i, v := range part {
			if i%6 == 0 {
				ds = fmt.Sprintf("%s%02d", prefix, i/6+1)
				size := int64(4) << 40
				naa := dev(sg, size, ds)
				x.DS[ds] = datastore(naa, size)
				seeAll(naa)
			}
			m.dsOld[v] = ds
		}
	}
	place(m.stay, "SG_WEB_OLD", "DS_WEB_OLD_")
	place(m.wave1, "SG_WEB_OLD_W1", "DS_WEB_OLD_W1_")
	place(m.wave2, "SG_WEB_OLD_W2", "DS_WEB_OLD_W2_")
	m.idleSince[MigOldArray+"/SG_WEB_OLD_W1"] = migWave1Ago
	m.idleSince[MigOldArray+"/SG_WEB_OLD_W2"] = migWave2Ago
	// The VMs still on the old array live there now.
	for _, v := range m.stay {
		vm := x.VMs[v]
		vm.Datastore = m.dsOld[v]
		x.VMs[v] = vm
	}
	// The split VM: an RDM still on the old array.
	rdm := dev("SG_WEB_OLD", 1<<40, "")
	seeAll(rdm)
	sv := x.VMs[m.split]
	sv.NAAs = append(sv.NAAs, rdm)
	x.VMs[m.split] = sv
	// A spare group masked nowhere, idle for months.
	dev("SG_WEB_OLD_SPARE", 500<<30, "")
	dev("SG_WEB_OLD_SPARE", 500<<30, "")
	// The slow VM's new home: its own datastore in a slower group on the new array.
	var newInv *unisphere.ArrayInventory
	for _, inv := range e.Inputs.PowerMax {
		for i := range inv.Arrays {
			if inv.Arrays[i].Array == newArray {
				newInv = &inv.Arrays[i]
			}
		}
	}
	if newInv != nil {
		m.slowGroup = "SG_WEB_PRD_T2"
		naa := fmt.Sprintf("naa.60000970000%s5330%s", newArray[len(newArray)-7:], strings.ToLower(fmt.Sprintf("%010X", 0xF0100)))
		newInv.Volumes = append(newInv.Volumes, unisphere.Volume{ID: "F0100", Name: "DS_WEB_T2_01", NAA: naa, SizeBytes: 4 << 40, SGs: []string{m.slowGroup}})
		x.DS["DS_WEB_T2_01"] = datastore(naa, 4<<40)
		seeAll(naa)
		vm := x.VMs[m.slow]
		vm.Datastore = "DS_WEB_T2_01"
		x.VMs[m.slow] = vm
		e.Groups = append(e.Groups, GroupInfo{Array: newArray, Name: m.slowGroup, Base: 0.7, IOPS: 900})
	}
	for i := range e.VMs {
		v := &e.VMs[i]
		if v.VC != x.VC {
			continue
		}
		switch {
		case v.Name == m.slow && m.slowGroup != "":
			v.Group = m.slowGroup
		case m.dsOld[v.Name] != "" && contains(m.stay, v.Name):
			v.Array, v.Group = MigOldArray, "SG_WEB_OLD"
		}
	}
	// Masking: the cluster's initiator group sees the three groups.
	old.Masking = &unisphere.Masking{
		PortGroups: []unisphere.PortGroup{{ID: "PG_WEB_OLD", Ports: pgPorts}},
		Initiators: []unisphere.InitiatorGroup{{ID: "IG_WEB_PROD", WWPNs: igWWPNs}},
		Views: []unisphere.MaskingView{
			{ID: "MV_WEB_OLD", SG: "SG_WEB_OLD", PG: "PG_WEB_OLD", IG: "IG_WEB_PROD"},
			{ID: "MV_WEB_OLD_W1", SG: "SG_WEB_OLD_W1", PG: "PG_WEB_OLD", IG: "IG_WEB_PROD"},
			{ID: "MV_WEB_OLD_W2", SG: "SG_WEB_OLD_W2", PG: "PG_WEB_OLD", IG: "IG_WEB_PROD"},
		},
	}
	e.Inputs.PowerMax[0].Arrays = append(e.Inputs.PowerMax[0].Arrays, old)
	e.Groups = append(e.Groups,
		GroupInfo{Array: MigOldArray, Name: "SG_WEB_OLD", Base: 0.9, IOPS: 2400},
		GroupInfo{Array: MigOldArray, Name: "SG_WEB_OLD_W1", Base: 0.9, IOPS: 1800},
		GroupInfo{Array: MigOldArray, Name: "SG_WEB_OLD_W2", Base: 0.9, IOPS: 1800},
		GroupInfo{Array: MigOldArray, Name: "SG_WEB_OLD_SPARE", Base: 0.3})
	e.SRDF = append(e.SRDF, SRDFInfo{Array: MigOldArray, SG: "SG_WEB_OLD", Remote: e.Arrays[len(e.Arrays)-1], Group: 44, Label: "WEB_OLD_DR", Mode: "Synchronous", State: "Synchronized"})
	e.PMaxSnaps = append(e.PMaxSnaps, PMaxSnap{Array: MigOldArray, SG: "SG_WEB_OLD", Count: 14})
	e.SRPs = append(e.SRPs, SRPInfo{Array: MigOldArray, Name: "SRP_1", Total: 300 << 40, Used: 120 << 40, Subscribed: 160 << 40, PerDay: 0})
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// migUndo puts a wave's VMs back on their old datastores (history.go).
func migUndo(e *Estate, wave int) {
	m := &e.mig
	part := m.wave1
	if wave == 2 {
		part = m.wave2
	}
	for _, x := range e.Exports {
		if x.VC != m.vc {
			continue
		}
		for _, v := range part {
			if vm, ok := x.VMs[v]; ok && m.dsOld[v] != "" {
				vm.Datastore = m.dsOld[v]
				x.VMs[v] = vm
			}
		}
	}
}

// migMetric bends the fake metrics for the case: the moved waves' groups
// and devices did no I/O since their wave, and the slow VM and its new group
// run migSlowMs slower since it moved. ok false: not the case's series.
func (m *Metrics) migMetric(name, array, group, vm string, t float64) (scale, add float64, ok bool) {
	st := &m.E.mig
	if st.newArray == "" {
		return 1, 0, false
	}
	now := m.now()
	// Idle from half a day after the wave: the fake's daily points are single samples, not a day's peak,
	// so "no I/O for 4 days" reads 4 and not 5 on a group whose wave was 4 days ago.
	if d, idle := st.idleSince[array+"/"+group]; idle && t >= now-d.Seconds()+12*3600 {
		switch {
		case strings.HasSuffix(name, "_host_ios"), strings.HasSuffix(name, "_host_mbs"), strings.HasSuffix(name, "_host_reads"),
			strings.HasSuffix(name, "_host_writes"), strings.HasSuffix(name, "_io_rate"):
			return 0, 0, true
		}
	}
	if name == "sanset_powermax_storage_group_allocated_capacity" && array == MigOldArray && group == "SG_WEB_OLD_SPARE" {
		return 0, 0, true // spare devices nobody ever wrote to: nothing to reclaim
	}
	moved := t >= now-migWave2Ago.Seconds()
	if moved && vm != "" && vm == st.slow && name == "sanset_vm_write_latency_ms" {
		return 1, migSlowMs, true
	}
	if moved && vm == "" && group == st.slowGroup && array == st.newArray && strings.HasSuffix(name, "write_response_time") {
		return 1, migSlowMs, true
	}
	return 1, 0, false
}

// migVM wraps a VM's series function with the case (metrics.go).
func (m *Metrics) migVM(name string, v VMInfo, f func(VMInfo, float64) float64) func(VMInfo, float64) float64 {
	if m.E.mig.slow == "" || v.Name != m.E.mig.slow || v.VC != m.E.mig.vc {
		return f
	}
	return func(v VMInfo, t float64) float64 {
		x := f(v, t)
		if s, a, ok := m.migMetric(name, "", "", v.Name, t); ok {
			return x*s + a
		}
		return x
	}
}

// migGroupVal bends a group or device value of the case (metrics.go).
func (m *Metrics) migGroupVal(name, array, group string, t, v float64) float64 {
	if s, a, ok := m.migMetric(name, array, group, "", t); ok {
		return v*s + a
	}
	return v
}

// migWrap bends the case's group (devs nil, label id) or device (devs:
// array/device -> group) series; others pass through. A max_over_time over
// more than two days (the 30-day idle read) is the peak over its window, so
// a group idle for 4 days is not idle for 30.
func (m *Metrics) migWrap(name, q string, out []gen, devs map[string]string) []gen {
	st := &m.E.mig
	if st.newArray == "" {
		return out
	}
	for i := range out {
		arr := out[i].labels["array"]
		if arr != MigOldArray && arr != st.newArray {
			continue
		}
		grp := out[i].labels["id"]
		if devs != nil {
			grp = devs[arr+"/"+out[i].labels["device"]]
		}
		if grp == "" {
			continue
		}
		f := out[i].f
		val := func(t float64) float64 { return m.migGroupVal(name, arr, grp, t, f(t)) }
		out[i].f = val
		if w := windowOf(q); w > 2*86400 && strings.Contains(q, "max_over_time(") {
			out[i].f = func(t float64) float64 {
				top := val(t)
				for k := 1; k <= 48; k++ {
					top = math.Max(top, val(t-w*float64(k)/48))
				}
				return top
			}
		}
	}
	return out
}

// migDevGroups maps the case arrays' devices to their first group.
func (m *Metrics) migDevGroups() map[string]string {
	st := &m.E.mig
	out := map[string]string{}
	if st.newArray == "" {
		return out
	}
	for _, inv := range m.E.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			if a.Array != MigOldArray && a.Array != st.newArray {
				continue
			}
			for _, v := range a.Volumes {
				if len(v.SGs) > 0 {
					out[a.Array+"/"+v.ID] = v.SGs[0]
				}
			}
		}
	}
	return out
}

package api

// Peer outliers (docs/outliers.md): within a group of objects that should
// behave alike, the one that does not. Hosts that use the same storage
// group (or PowerFlex pool, or ONTAP aggregate) should see about the same
// latency from it; one host at 5x the others points at that host, its HBAs
// or its paths, not the array. The same for the front-end ports of one
// array, the SDSs of one PowerFlex pool, and the HBAs of one host.
//
// Robust statistics (median and MAD, each member left out of its own
// peers): one bad member cannot hide itself by moving the average.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/analysis"
	"github.com/peleg2312/sanset/internal/topology"
)

// PeerOutlier is one object that stands out from its peers.
type PeerOutlier struct {
	Kind  string // host-storage | fe-port | sds | hba-crc | hba-util | pc-member
	What  string // the plain finding
	Group string // what the peers share (storage group, array, pool, host)
	// Member is the odd one (vc/host, array port, SDS, switch port).
	Member     string
	Value      float64
	PeerMedian float64
	Unit       string // ms | % | count
	Peers      int
	Ratio      float64 // Value / PeerMedian; 0 when the peers are at 0
	Z          float64 `json:",omitempty"`
	N          int     `json:",omitempty"` // VMs behind a host's number
	Also       int     `json:",omitempty"` // more groups where the same host stands out
	Link       string  `json:",omitempty"`
	Next       string  // what to check
}

// outliersResp is GET /api/outliers.
type outliersResp struct {
	Outliers []PeerOutlier
	// Checked: groups compared per kind; a kind with 0 had no data.
	Checked map[string]int
	Errors  []string `json:",omitempty"`
	// NotCovered: peer groups SANset cannot compare yet.
	NotCovered []string
	At         time.Time
}

// Rules per kind. Latency: 3x the peers and over the slow mark; busy: 2x
// and over the warning level; HBA errors and traffic: small groups (2 to 4
// HBAs) use the "one has it, the others do not" rule.
func hostRule() analysis.Rule {
	return analysis.Rule{Z: 3.5, Ratio: 3, Floor: lim().SlowMs, MinScale: 0.3, MinPeers: 3}
}

var (
	sdsRule     = analysis.Rule{Z: 3.5, Ratio: 3, Floor: diskWarn, MinScale: 0.3, MinPeers: 3}
	hbaCRCRule  = analysis.Rule{Z: 3.5, Floor: 10, MinScale: 5, MinPeers: 3, SmallRatio: 10}
	hbaUtilRule = analysis.Rule{Z: 3.5, Ratio: 3, Floor: 0.2, MinScale: 0.05, MinPeers: 3, SmallRatio: 3}
)

func feRule() analysis.Rule {
	return analysis.Rule{Z: 3.5, Ratio: 2, Floor: lim().FEBusyWarn, MinScale: 3, MinPeers: 3}
}

// storageKinds are the attributes that make hosts peers: they read the same storage.
var storageKinds = map[string]bool{topology.AttrSG: true, topology.AttrPFPool: true, topology.AttrONTAPAggr: true}

// hostPeerGroups: per storage (SG, PowerFlex pool, ONTAP aggregate), the
// hosts that use it and the median write latency of their VMs on it. A host
// needs 2 VMs with a number on that storage, so one slow guest is not a slow
// host. only, when set, limits the storages compared (the VM page).
func hostPeerGroups(ix *analysis.AttrIndex, lat map[string]float64, only map[string]bool) []analysis.Group {
	type hk struct{ storage, host int32 }
	vals := map[hk][]float64{}
	hostKind := int32(-1)
	for k, name := range ix.Kinds {
		if name == topology.AttrHost {
			hostKind = int32(k)
		}
	}
	for it, attrs := range ix.Attrs {
		v, ok := lat[ix.Items[it]]
		if !ok {
			continue
		}
		host := int32(-1)
		for _, a := range attrs {
			if ix.KindOf[a] == hostKind {
				host = a
				break
			}
		}
		if host < 0 {
			continue
		}
		for _, a := range attrs {
			kind := ix.Kinds[ix.KindOf[a]]
			if !storageKinds[kind] || only != nil && !only[kind+"|"+ix.Values[a]] {
				continue
			}
			k := hk{a, host}
			vals[k] = append(vals[k], v)
		}
	}
	groups := map[int32]*analysis.Group{}
	for k, vs := range vals {
		if len(vs) < 2 {
			continue
		}
		g := groups[k.storage]
		if g == nil {
			g = &analysis.Group{Kind: ix.Kinds[ix.KindOf[k.storage]], Key: ix.Values[k.storage]}
			groups[k.storage] = g
		}
		// The lower median: with an even count the lower middle value, so one
		// slow VM of two never makes its host stand out (most of the host's
		// VMs on that storage must be slow; one slow VM alone is its own case).
		slices.Sort(vs)
		g.Members = append(g.Members, analysis.Member{Name: ix.Values[k.host], Value: vs[(len(vs)-1)/2], N: len(vs)})
	}
	out := make([]analysis.Group, 0, len(groups))
	for _, g := range groups {
		sort.Slice(g.Members, func(i, j int) bool { return g.Members[i].Name < g.Members[j].Name })
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind+out[i].Key < out[j].Kind+out[j].Key })
	return out
}

// storageText names a storage key for people: "SG_ORA on PowerMax 000120000123".
func storageText(kind, key string) string {
	switch kind {
	case topology.AttrSG:
		arr, sg, _ := strings.Cut(key, "/")
		return "storage group " + sg + " on " + arrayName(arr)
	case topology.AttrPFPool:
		return "PowerFlex pool " + key
	case topology.AttrONTAPAggr:
		return "ONTAP aggregate " + key
	}
	return key
}

func storageLink(kind, key string) string {
	if kind == topology.AttrSG {
		if arr, sg, ok := strings.Cut(key, "/"); ok {
			return objHref("pmax-sg", "array", arr, "sg", sg)
		}
		return "/luns?group=" + key
	}
	return ""
}

// hostOutliers turns host-on-storage outliers into rows, one per host (its
// worst storage; Also counts the others).
func hostOutliers(os []analysis.Outlier) []PeerOutlier {
	byHost := map[string]int{}
	var out []PeerOutlier
	for _, o := range os { // sorted worst first
		if i, ok := byHost[o.Member]; ok {
			out[i].Also++
			continue
		}
		byHost[o.Member] = len(out)
		vc, host := splitVMKey(o.Member)
		st := storageText(o.Kind, o.Group)
		out = append(out, PeerOutlier{Kind: "host-storage", Group: st, Member: o.Member, Value: o.Value, PeerMedian: o.PeerMedian,
			Unit: "ms", Peers: o.Peers, Ratio: o.Ratio, Z: o.Z, N: o.N, Link: "/hosts/" + vc + "/" + host,
			What: fmt.Sprintf("%s: its VMs on %s see %s against %s on the %d other hosts (%s)", host, st, msF(o.Value), msF(o.PeerMedian), o.Peers, timesText(o.Ratio)),
			Next: "The array serves the other hosts normally: check this host's HBAs, driver and firmware, its switch ports and its zoning to that array."})
	}
	return out
}

func msF(v float64) string { return msText(&v) }

// timesText is a ratio for people: "×5.2", or "the others at 0".
func timesText(r float64) string {
	if r == 0 {
		return "the others at 0"
	}
	return ratioText(r)
}

func (s *Server) outliers(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	out, err := s.outliersFor(ref.Snap, ref.SHA)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, out)
}

func (s *Server) outliersFor(t *topology.Snapshot, sha string) (*outliersResp, error) {
	return s.outCache.get("outliers|"+sha+"|"+s.freshSig(), held(s.Snaps, t, func() (*outliersResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadOutliers(ctx, t)
	}))
}

func (s *Server) loadOutliers(ctx context.Context, t *topology.Snapshot) (*outliersResp, error) {
	out := &outliersResp{Checked: map[string]int{}, At: time.Now(), Outliers: []PeerOutlier{},
		NotCovered: []string{
			"ESXi build: not in the vCenter exports. HBA driver and firmware are not peer groups here: Setup checks compares them per cluster (Mixed HBA driver or firmware).",
		}}
	var ix *analysis.AttrIndex
	var lat, feBusy, sds, crc, util map[string]float64
	var logins []topology.HostLogin
	var pcs *topology.PortChannels
	var errs [8]error
	two := func(a, b string) func(map[string]string) string {
		return func(l map[string]string) string { return l[a] + "/" + l[b] }
	}
	parallel(
		func() { ix, errs[0] = t.PathAttrs(ctx) },
		func() { lat, errs[1] = s.vmMetric("lat") },
		func() {
			feBusy, errs[2] = s.instant(ctx, `max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy[15m]))`, two("array", "id"))
		},
		func() {
			sds, errs[3] = s.instant(ctx, `max by (system, pool, sds) (avg_over_time(sanset_powerflex_sds_disk_write_latency_ms[15m]))`,
				func(l map[string]string) string { return l["system"] + "/" + l["pool"] + "|" + l["sds"] })
		},
		func() {
			crc, errs[4] = s.instant(ctx, "max by (instance, port) ("+counterInc("sanset_mds_port_crc_errors_total", "", "24h")+")", two("instance", "port"))
		},
		func() {
			util, errs[5] = s.instant(ctx, `max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio[15m]))`, two("instance", "port"))
		},
		func() { logins, errs[6] = t.HostLogins(ctx) },
		func() { pcs, errs[7] = t.PortChannels(ctx) },
	)
	for i, e := range errs {
		if e != nil {
			out.Errors = append(out.Errors, []string{"topology", "VM latency", "FE ports", "PowerFlex SDS", "switch CRC", "switch utilisation", "HBA logins", "port-channel members"}[i]+": "+e.Error())
		}
	}
	if errs[0] != nil && errs[1] != nil && errs[2] != nil {
		return nil, errors.Join(errs[:]...)
	}
	// Hosts on the same storage.
	if ix != nil && lat != nil {
		lat = s.vmNameIndex(t).canon(lat)
		gs := hostPeerGroups(ix, lat, nil)
		out.Checked["host-storage"] = len(gs)
		out.Outliers = append(out.Outliers, hostOutliers(analysis.FindOutliers(gs, hostRule()))...)
	}
	// Front-end ports of one array.
	if len(feBusy) > 0 {
		byArr := map[string]*analysis.Group{}
		for k, v := range feBusy {
			arr, port, _ := strings.Cut(k, "/")
			g := byArr[arr]
			if g == nil {
				g = &analysis.Group{Kind: "fe-port", Key: arr}
				byArr[arr] = g
			}
			g.Members = append(g.Members, analysis.Member{Name: port, Value: v})
		}
		out.Checked["fe-port"] = len(byArr)
		for _, o := range analysis.FindOutliers(groupList(byArr), feRule()) {
			out.Outliers = append(out.Outliers, PeerOutlier{Kind: "fe-port", Group: "array " + o.Group, Member: o.Group + " " + o.Member,
				Value: o.Value, PeerMedian: o.PeerMedian, Unit: "%", Peers: o.Peers, Ratio: o.Ratio, Z: o.Z,
				What: fmt.Sprintf("Front-end port %s on …%s is %.0f%% busy against %.0f%% on the array's %d other ports (%s)", o.Member, tail(o.Group, 4), o.Value, o.PeerMedian, o.Peers, timesText(o.Ratio)),
				Next: "Its hosts are not spread over the array's ports: check the ESXi path policy (round robin) and the zoning and masking (port groups) of the busiest groups."})
		}
	}
	// SDSs of one PowerFlex pool.
	if len(sds) > 0 {
		byPool := map[string]*analysis.Group{}
		for k, v := range sds {
			pool, sd, _ := strings.Cut(k, "|")
			g := byPool[pool]
			if g == nil {
				g = &analysis.Group{Kind: "sds", Key: pool}
				byPool[pool] = g
			}
			g.Members = append(g.Members, analysis.Member{Name: sd, Value: v})
		}
		out.Checked["sds"] = len(byPool)
		for _, o := range analysis.FindOutliers(groupList(byPool), sdsRule) {
			out.Outliers = append(out.Outliers, PeerOutlier{Kind: "sds", Group: "PowerFlex pool " + o.Group, Member: o.Member,
				Value: o.Value, PeerMedian: o.PeerMedian, Unit: "ms", Peers: o.Peers, Ratio: o.Ratio, Z: o.Z,
				What: fmt.Sprintf("SDS %s: its slowest disk writes in %s against %s on the pool's %d other SDSs (%s)", o.Member, msF(o.Value), msF(o.PeerMedian), o.Peers, timesText(o.Ratio)),
				Next: "One server of the protection domain is slow: check its disks (SMART, a failing drive), its RAID controller cache and its CPU."})
		}
	}
	// HBAs of one host: CRC errors and traffic.
	if len(logins) > 0 && (len(crc) > 0 || len(util) > 0) {
		hbaGroups := func(m map[string]float64) []analysis.Group {
			by := map[string]*analysis.Group{}
			for _, l := range logins {
				v, ok := m[l.Switch+"/"+l.Port]
				if !ok {
					continue
				}
				k := l.VC + "/" + l.Host
				g := by[k]
				if g == nil {
					g = &analysis.Group{Key: k}
					by[k] = g
				}
				g.Members = append(g.Members, analysis.Member{Name: l.Fabric + " " + l.Switch + " " + l.Port, Value: v})
			}
			return groupList(by)
		}
		if len(crc) > 0 {
			gs := hbaGroups(crc)
			out.Checked["hba-crc"] = len(gs)
			for _, o := range analysis.FindOutliers(gs, hbaCRCRule) {
				vc, host := splitVMKey(o.Group)
				fab, port, _ := strings.Cut(o.Member, " ")
				out.Outliers = append(out.Outliers, PeerOutlier{Kind: "hba-crc", Group: o.Group, Member: o.Member, Value: o.Value,
					PeerMedian: o.PeerMedian, Unit: "count", Peers: o.Peers, Ratio: o.Ratio, Z: o.Z, Link: "/hosts/" + vc + "/" + host,
					What: fmt.Sprintf("%s: the HBA on fabric %s (%s) has %.0f CRC errors in 24 h, its other %s %.0f", host, fab, port, o.Value, plural1(o.Peers, "HBA has", "HBAs have"), o.PeerMedian),
					Next: "One fabric's link to this host is bad: reseat or replace the optic and cable on that port and on the FI or HBA end."})
			}
		}
		if len(util) > 0 {
			gs := hbaGroups(util)
			out.Checked["hba-util"] = len(gs)
			for _, o := range analysis.FindOutliers(gs, hbaUtilRule) {
				vc, host := splitVMKey(o.Group)
				fab, port, _ := strings.Cut(o.Member, " ")
				out.Outliers = append(out.Outliers, PeerOutlier{Kind: "hba-util", Group: o.Group, Member: o.Member, Value: 100 * o.Value,
					PeerMedian: 100 * o.PeerMedian, Unit: "%", Peers: o.Peers, Ratio: o.Ratio, Z: o.Z, Link: "/hosts/" + vc + "/" + host,
					What: fmt.Sprintf("%s: the HBA on fabric %s (%s) carries %.0f%% of line rate, its other %s %.0f%%", host, fab, port, 100*o.Value, plural1(o.Peers, "HBA", "HBAs"), 100*o.PeerMedian),
					Next: "The host does not spread I/O over its paths: check the path selection policy (round robin, IOPS=1) and dead or standby paths."})
			}
		}
	}
	// Members of one port-channel: uneven traffic (docs/portchannel.md).
	if pcs == nil || !pcs.Known {
		out.NotCovered = append(out.NotCovered, "Port-channel members on MDS: this snapshot does not list which ports make up a port-channel (built before SANset read them, or the switches refused show port-channel database).")
	} else if len(util) > 0 {
		gs := pcMemberGroups(pcs, util)
		out.Checked["pc-member"] = len(gs)
		for _, o := range analysis.FindOutliers(gs, analysis.PCMemberRule) {
			sw, pc, _ := strings.Cut(o.Group, " ")
			out.Outliers = append(out.Outliers, PeerOutlier{Kind: "pc-member", Group: o.Group, Member: sw + " " + o.Member, Value: 100 * o.Value,
				PeerMedian: 100 * o.PeerMedian, Unit: "%", Peers: o.Peers, Ratio: o.Ratio, Z: o.Z, Link: "/fabric/" + sw + "?port=" + o.Member,
				What: fmt.Sprintf("%s %s: member %s carries %.0f%% of line rate, its other %s %.0f%%", sw, pc, o.Member, 100*o.Value, plural1(o.Peers, "member", "members"), 100*o.PeerMedian),
				Next: "The port-channel does not spread its load: check the member's speed and state against the others, a member that flapped or was added late, and the load-balancing hash (src-dst-ox-id)."})
		}
	}
	sort.SliceStable(out.Outliers, func(i, j int) bool { return kindRank[out.Outliers[i].Kind] < kindRank[out.Outliers[j].Kind] })
	if len(out.Outliers) > 200 {
		out.Outliers = out.Outliers[:200]
	}
	return out, nil
}

// pc-member before hba-util: a fabric has a few dozen port-channels and thousands of HBAs, and the list is cut at 200.
var kindRank = map[string]int{"host-storage": 0, "fe-port": 1, "sds": 2, "hba-crc": 3, "pc-member": 4, "hba-util": 5}

// pcMemberGroups: per port-channel ("switch port-channelN"), its members'
// utilisation. Members without a number are left out; a channel needs two.
func pcMemberGroups(pcs *topology.PortChannels, util map[string]float64) []analysis.Group {
	var out []analysis.Group
	for _, pc := range pcs.List {
		g := analysis.Group{Kind: "pc-member", Key: pc.Switch + " " + pc.Name}
		for _, m := range pc.Members {
			if v, ok := util[pc.Switch+"/"+m.Port]; ok {
				g.Members = append(g.Members, analysis.Member{Name: m.Port, Value: v})
			}
		}
		if len(g.Members) >= 2 {
			out = append(out, g)
		}
	}
	return out
}

func plural1(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprint(n, " ", many)
}

func groupList(m map[string]*analysis.Group) []analysis.Group {
	out := make([]analysis.Group, 0, len(m))
	for _, g := range m {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// hostPeerCheck compares the VM's host with the other hosts on the VM's own
// storage (the VM page's "why is it slow"): bad when the host stands out.
func (s *Server) hostPeerCheck(ctx context.Context, t *topology.Snapshot, vc, host, vm string) Check {
	c := Check{Label: "This host against other hosts on the same storage", Unit: "ms", State: "nodata"}
	if t == nil || host == "" {
		return c
	}
	ix, err := t.PathAttrs(ctx)
	if err != nil {
		return c
	}
	id := ix.ItemID(vmKey(vc, vm))
	if id < 0 {
		return c
	}
	only := map[string]bool{}
	for _, a := range ix.Attrs[id] {
		if k := ix.Kinds[ix.KindOf[a]]; storageKinds[k] {
			only[k+"|"+ix.Values[a]] = true
		}
	}
	if len(only) == 0 {
		return c
	}
	lat, err := s.vmMetric("lat")
	if err != nil {
		return c
	}
	me := vc + "/" + host
	var best *analysis.Outlier
	var mine *analysis.Member
	var mineGroup analysis.Group
	for _, g := range s.peerGroupsFor(t, ix, lat) {
		if !only[g.Kind+"|"+g.Key] {
			continue
		}
		for i := range g.Members {
			if g.Members[i].Name == me && (mine == nil || g.Members[i].Value > mine.Value) {
				mine, mineGroup = &g.Members[i], g
			}
		}
		for _, o := range analysis.Outliers(g, hostRule()) {
			if o.Member == me && (best == nil || o.Ratio > best.Ratio) {
				o := o
				best = &o
			}
		}
	}
	if mine == nil {
		c.Note = "fewer than 2 VMs of this host on its storage have a number"
		return c
	}
	if best == nil {
		peers := make([]float64, 0, len(mineGroup.Members))
		for _, m := range mineGroup.Members {
			if m.Name != me {
				peers = append(peers, m.Value)
			}
		}
		if len(peers) == 0 {
			c.Note = "no other host uses its storage"
			return c
		}
		v, med := mine.Value, analysis.Median(peers)
		c.Now, c.Normal, c.State = &v, &med, "ok"
		c.Note = fmt.Sprintf("%s here, %s on the %d other hosts of %s", msF(v), msF(med), len(peers), storageText(mineGroup.Kind, mineGroup.Key))
		return c
	}
	v, med := best.Value, best.PeerMedian
	c.Now, c.Normal, c.State = &v, &med, "bad"
	c.Note = fmt.Sprintf("this host's VMs on %s see %s against %s on the %d other hosts (%s)", storageText(best.Kind, best.Group), msF(v), msF(med), best.Peers, timesText(best.Ratio))
	return c
}

// peerMemo holds the host peer groups of every VM for one snapshot's path
// index and one VM latency answer. Every VM page's diagnosis asks for its
// host against its peers; grouping all 36k VMs again for each one cost
// ~10-15 ms of CPU a page and most of the diagnosis tail under load.
type peerMemo struct {
	mu  sync.Mutex
	ix  *analysis.AttrIndex
	lat uintptr
	gs  []analysis.Group
}

// peerGroupsFor is hostPeerGroups(ix, canon(lat), nil), remembered while the
// index and the latency answer (a cached map, replaced on reload) are the same.
// A VM's groups are the ones keyed by its storage: filtering this list gives
// exactly hostPeerGroups(ix, lat, only).
func (s *Server) peerGroupsFor(t *topology.Snapshot, ix *analysis.AttrIndex, lat map[string]float64) []analysis.Group {
	id := reflect.ValueOf(lat).Pointer()
	m := &s.peers
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ix == ix && m.lat == id && m.gs != nil {
		return m.gs
	}
	gs := hostPeerGroups(ix, s.vmNameIndex(t).canon(lat), nil)
	m.ix, m.lat, m.gs = ix, id, gs
	return gs
}

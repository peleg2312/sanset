package api

// Inactive storage (Reclaim page, "No I/O for 30 days"): PowerMax storage
// groups, PowerFlex volumes and NetApp LUNs and volumes that still hold space
// but whose I/O stayed under idleFloor IOPS at every sample for idleDays.
// docs/inactive.md.
//
// Idle needs two things from the metrics store:
//   - peak: max_over_time of the IOPS series over the window is under the floor;
//   - age: the series has samples from a month ago (count_over_time over the
//     day before the window starts). A series that starts later is "too new":
//     a fortnight of silence on a volume made a fortnight ago says nothing.
// Objects with no IOPS series at all are counted, never listed.

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	idleDays  = 30
	idleFloor = 1.0 // IOPS: under this at every sample counts as no I/O
	idleTTL   = time.Hour
)

// IdleItem is one object that held space and did no I/O for idleDays.
type IdleItem struct {
	Platform  string   // powermax | powerflex | netapp
	Kind      string   // group | volume | lun
	Array     string   // PowerMax serial, PowerFlex system, ONTAP cluster
	Name      string   // storage group, volume or LUN
	Where     string   // PowerFlex pool; NetApp SVM (and volume, for a LUN)
	Ref       string   // the device's NAA when the object is one device SANset knows
	Devices   int      // PowerMax devices in the group
	SizeBytes int64    // provisioned
	UsedBytes *float64 // written, when the source says (PowerMax allocated, ONTAP size_used)
	PeakIOPS  float64  // highest sample in the window
	Hosts     int
	VMs       int
	PVs       int
	Users     []string // who uses it, short: clusters, VMs, datastores, PVs
	Owner     string
	OwnerBy   string // name | use | none
	Note      string // what to check before reclaiming
}

// IdleTotal sums the listed objects of one platform.
type IdleTotal struct {
	Count int
	Bytes int64
}

type idleSet struct {
	Rows   []IdleItem
	Totals map[string]IdleTotal
	Young  map[string]int // idle so far, but numbers start less than idleDays ago
	NoData map[string]int // no IOPS series
	Errors []string
	At     time.Time
}

type idleResp struct {
	Totals        map[string]IdleTotal
	Young, NoData map[string]int
	Days          int
	FloorIOPS     float64
	Rows          []IdleItem
	Total         int
	Errors        []string
	At            time.Time
}

// idleInactive answers /api/reclaim/idle?platform=&q=&sort=&offset=&limit=.
func (s *Server) idleInactive(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	site, err := siteParam(w, r, t) // sets the site header: the generic site filter then leaves the page alone
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sha, _ := s.Snaps.Info()
	all, err := s.idleCache.getTTL(sha, idleTTL, func() (*idleSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return s.loadIdle(ctx, t)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if site != "" {
		// Before totals and paging (as /api/reclaim): the generic site filter cuts a page after paging, so
		// Total and the page counts stayed estate-wide and later pages came back short.
		all = idleAtSite(all, site, nameSitesOf(r, t))
	}
	writeJSON(w, idlePage(all, r))
}

// idleAtSite keeps the idle objects at site (its array, system or cluster names a site; one that names
// nothing known stays) and counts the totals again from them. Young and NoData have no per-object list
// to cut: they stay the estate's.
func idleAtSite(all *idleSet, site string, names map[string]string) *idleSet {
	out := *all
	out.Rows, out.Totals = []IdleItem{}, map[string]IdleTotal{}
	for _, it := range all.Rows {
		if at := siteOfName(it.Array, names); at != "" && at != site {
			continue
		}
		out.Rows = append(out.Rows, it)
		tt := out.Totals[it.Platform]
		tt.Count++
		tt.Bytes += it.SizeBytes
		out.Totals[it.Platform] = tt
	}
	return &out
}

func idlePage(all *idleSet, r *http.Request) *idleResp {
	q := r.URL.Query()
	plat, text := q.Get("platform"), strings.ToLower(strings.TrimSpace(q.Get("q")))
	p := page(r)
	out := &idleResp{Totals: all.Totals, Young: all.Young, NoData: all.NoData, Days: idleDays, FloorIOPS: idleFloor,
		Rows: []IdleItem{}, Errors: all.Errors, At: all.At}
	var rows []IdleItem
	for _, it := range all.Rows {
		if plat != "" && it.Platform != plat {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(strings.Join(append([]string{it.Array, it.Name, it.Where, it.Owner, it.Ref}, it.Users...), " ")), text) {
			continue
		}
		rows = append(rows, it)
	}
	sortIdle(rows, p.Sort)
	out.Total = len(rows)
	if p.Offset < len(rows) {
		out.Rows = rows[p.Offset:min(len(rows), p.Offset+p.Limit)]
	}
	return out
}

// sortIdle orders by size (default, biggest first), used, name, array, owner, vms or hosts.
func sortIdle(rows []IdleItem, sort string) {
	desc := sort == "" || strings.HasPrefix(sort, "-")
	key := strings.TrimLeft(sort, "+-")
	slices.SortStableFunc(rows, func(a, b IdleItem) int {
		var c int
		switch key {
		case "name":
			c = cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		case "array":
			c = cmp.Compare(a.Array, b.Array)
		case "owner":
			c = cmp.Compare(strings.ToLower(a.Owner), strings.ToLower(b.Owner))
		case "platform":
			c = cmp.Compare(a.Platform, b.Platform)
		case "vms":
			c = cmp.Compare(a.VMs, b.VMs)
		case "hosts":
			c = cmp.Compare(a.Hosts, b.Hosts)
		case "used":
			return cmp.Or(fcmp(a.UsedBytes, b.UsedBytes, desc), cmp.Compare(a.Array+a.Name, b.Array+b.Name))
		default: // size
			c = cmp.Compare(a.SizeBytes, b.SizeBytes)
		}
		if desc {
			c = -c
		}
		return cmp.Or(c, cmp.Compare(a.Array, b.Array), cmp.Compare(a.Where, b.Where), cmp.Compare(a.Name, b.Name))
	})
}

// idleVerdict tells one object's state from its IOPS peak over the window
// and whether its series reaches back to the window's start.
func idleVerdict(peak float64, hasPeak, old bool) string {
	switch {
	case !hasPeak:
		return "nodata"
	case peak >= idleFloor || math.IsNaN(peak):
		return "busy"
	case !old:
		return "young"
	}
	return "idle"
}

// idleQueries are the PromQL texts, by name. The window is idleDays; age is
// checked on the day before the window's start (offset idleDays-1).
func idleQueries() map[string]string {
	w := fmt.Sprintf("[%dd]", idleDays)
	old := fmt.Sprintf("[1d] offset %dd", idleDays-1)
	peak := func(by, m string) string { return "max by (" + by + ") (max_over_time(" + m + w + "))" }
	age := func(by, m string) string { return "max by (" + by + ") (count_over_time(" + m + old + "))" }
	last := func(by, m string) string { return "max by (" + by + ") (last_over_time(" + m + "[2h]))" }
	// lun: every label that may name a LUN (ontaplabels.go); keyed by the inventory's names.
	const sg, pf, lun, vol = "array, id", "system, volume", naLUNBy, "cluster, svm, vserver, volume"
	const pmIO, pfR, pfW = "sanset_powermax_storage_group_host_ios", "sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops"
	return map[string]string{
		"pm.peak": peak(sg, pmIO), "pm.old": age(sg, pmIO), "pm.used": last(sg, allocMetric),
		"pf.peakr": peak(pf, pfR), "pf.peakw": peak(pf, pfW), "pf.old": age(pf, pfR),
		// lun_total_ops only from Harvest 25.11: else read + write (naOps).
		"na.peak": "max by (" + lun + ") " + naOps(func(m string) string { return "max_over_time(" + m + w + ")" }),
		"na.old":  "max by (" + lun + ") " + naOps(func(m string) string { return "count_over_time(" + m + old + ")" }),
		"na.size": last(lun, "lun_size"), "na.used": last(lun, "lun_size_used"),
		"nv.peak": peak(vol, "volume_total_ops"), "nv.old": age(vol, "volume_total_ops"),
		"nv.size": last(vol, "volume_size"), "nv.used": last(vol, "volume_size_used"),
		// Clusters Harvest still measures: a cluster whose RestPerf stopped
		// (poller down, Lun or Volume perf object off) is "no data", not idle.
		"cl.na": "count by (cluster) (last_over_time(lun_total_ops[2h]) or last_over_time(lun_read_ops[2h]) or last_over_time(lun_write_ops[2h]))", "cl.nv": "count by (cluster) (last_over_time(volume_total_ops[2h]))",
		// The same for PowerMax and PowerFlex: an array or system whose performance reads stopped (Unisphere or
		// gateway down for days) has no I/O in its last days, which is not "idle for 30 days".
		"cl.pm": "count by (array) (last_over_time(" + pmIO + "[2h]))", "cl.pf": "count by (system) (last_over_time(" + pfR + "[2h]))",
	}
}

// naRootVol: SVM root and node root volumes hold no data to reclaim.
var naRootVol = regexp.MustCompile(`(?i)(^vol0$|_root$|^root_)`)

// loadIdle runs the instant queries (one per metric and window, ~16) and
// asks the topology about the idle objects only.
func (s *Server) loadIdle(ctx context.Context, t *topology.Snapshot) (*idleSet, error) {
	// PowerMax and PowerFlex keys match the topology's (array/group,
	// system/volume); NetApp names may hold "/", so their parts are split by NUL.
	key := func(sep string, names ...string) func(map[string]string) string {
		return func(l map[string]string) string {
			parts := make([]string, len(names))
			for i, n := range names {
				parts[i] = l[n]
			}
			return strings.Join(parts, sep)
		}
	}
	keys := map[string]func(map[string]string) string{
		"pm": key("/", "array", "id"), "pf": key("/", "system", "volume"),
		"na": func(l map[string]string) string {
			return key("\x00", "cluster", "svm", "volume", "lun")(ontap.LUNLabels(l))
		},
		"nv": func(l map[string]string) string { return key("\x00", "cluster", "svm", "volume")(ontap.LUNLabels(l)) },
		"cl": func(l map[string]string) string { return cmp.Or(l["cluster"], l["array"], l["system"]) },
	}
	qs := idleQueries()
	res := map[string]map[string]float64{}
	var (
		mu   sync.Mutex
		errs []string
		fns  []func()
	)
	for name, q := range qs {
		fns = append(fns, func() {
			m, err := s.instantMax(ctx, q, keys[name[:2]]) // NetApp keys fold label variants: keep the max
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, name[:2]+": "+err.Error())
			}
			res[name] = m
		})
	}
	var naLabels, nvLabels []Series
	var lblErr [2]error
	fns = append(fns, func() {
		now := time.Now()
		naLabels, lblErr[0] = s.Metrics.QueryRange(ctx, "max by ("+naLUNBy+", serial_hex, serial) (last_over_time(lun_labels[2h]))", now, now, time.Minute)
	}, func() {
		now := time.Now()
		nvLabels, lblErr[1] = s.Metrics.QueryRange(ctx, "max by (cluster, svm, vserver, volume, type) (last_over_time(volume_labels[2h]))", now, now, time.Minute)
	})
	parallel(fns...)
	for i, err := range lblErr {
		if err != nil {
			errs = append(errs, []string{"lun_labels", "volume_labels"}[i]+": "+err.Error())
		}
	}
	if len(errs) == len(fns) {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	sort.Strings(errs)

	groups, err := t.PmaxGroups(ctx)
	if err != nil {
		return nil, err
	}
	vols, err := t.PflexVols(ctx)
	if err != nil {
		return nil, err
	}
	out := &idleSet{Totals: map[string]IdleTotal{}, Young: map[string]int{}, NoData: map[string]int{}, Errors: errs, At: time.Now().UTC()}
	type cand struct {
		IdleItem
		refs     topology.UseRefs
		hold     topology.Holding // for the owner rules
		children []string         // cascaded child groups folded into this one
	}
	var cands []cand
	tally := func(platform, verdict string) bool {
		switch verdict {
		case "young":
			out.Young[platform]++
		case "nodata":
			out.NoData[platform]++
		}
		return verdict == "idle"
	}
	pick := func(prefix, k string) (float64, bool, bool) {
		pk, ok := res[prefix+".peak"][k]
		_, old := res[prefix+".old"][k]
		return pk, ok, old
	}

	// PowerMax storage groups. A child group whose devices all sit in a
	// bigger idle group (cascaded SGs) is folded into that one.
	gkeys := make([]string, 0, len(groups))
	for k := range groups {
		gkeys = append(gkeys, k)
	}
	sort.Slice(gkeys, func(i, j int) bool {
		a, b := groups[gkeys[i]], groups[gkeys[j]]
		return len(a.Vols) > len(b.Vols) || len(a.Vols) == len(b.Vols) && gkeys[i] < gkeys[j]
	})
	covered := map[int64]int{} // device -> index in cands
	for _, k := range gkeys {
		g := groups[k]
		pk, ok, old := pick("pm", k)
		ok = ok && naMeasured(res["cl.pm"], g.Array)
		if g.Bytes <= 0 || !tally("powermax", idleVerdict(pk, ok, old)) {
			continue
		}
		var used *float64
		if gb, ok := res["pm.used"][k]; ok {
			v := gb * (1 << 30)
			if v <= 0 {
				continue // holds no written space
			}
			used = &v
		}
		if i, ok := covered[g.Vols[0]]; ok && everyOf(g.Vols, func(v int64) bool { j, in := covered[v]; return in && j == i }) {
			cands[i].children = append(cands[i].children, g.Name)
			continue
		}
		c := cand{IdleItem: IdleItem{Platform: "powermax", Kind: "group", Array: g.Array, Name: g.Name, Ref: g.NAA, Devices: len(g.Vols),
			SizeBytes: g.Bytes, UsedBytes: used, PeakIOPS: pk,
			Note: "Group has no host I/O. An SRDF R2 or snapshot target gets none by design: check replication first."},
			refs: topology.UseRefs{PmaxVols: g.Vols}, hold: topology.Holding{Platform: "powermax", Array: g.Array, Groups: []string{g.Name}}}
		if g.DevID != "" {
			c.Where = "device " + g.DevID
		}
		cands = append(cands, c)
		for _, v := range g.Vols {
			if _, ok := covered[v]; !ok {
				covered[v] = len(cands) - 1
			}
		}
	}

	// PowerFlex volumes (snapshots too: they hold space).
	for k, v := range vols {
		pr, okR := res["pf.peakr"][k]
		pw, okW := res["pf.peakw"][k]
		_, old := res["pf.old"][k]
		okR = okR && naMeasured(res["cl.pf"], v.System)
		okW = okW && naMeasured(res["cl.pf"], v.System)
		if v.Bytes <= 0 || !tally("powerflex", idleVerdict(pr+pw, okR || okW, old)) {
			continue
		}
		c := cand{IdleItem: IdleItem{Platform: "powerflex", Kind: "volume", Array: v.System, Name: v.Name, Where: v.Pool, Ref: v.NAA,
			SizeBytes: v.Bytes, PeakIOPS: pr + pw},
			refs: topology.UseRefs{PflexVols: []int64{v.ID}}, hold: topology.Holding{Platform: "powerflex", Array: v.System, Groups: []string{v.Pool}}}
		switch {
		case v.Snapshot:
			c.Note = "Snapshot. Check the snapshot policy before removing it."
		case v.SDCs == 0:
			c.Note = "Mapped to no SDC."
		default:
			c.Note = fmt.Sprintf("Mapped to %s with no I/O.", count(v.SDCs, "SDC"))
		}
		cands = append(cands, c)
	}

	// NetApp: volume types (SnapMirror destinations get no client I/O) and LUN serials.
	volType := map[string]string{}
	for _, x := range nvLabels {
		volType[keys["nv"](x.Labels)] = x.Labels["type"]
	}
	serial := map[string]string{}
	for _, x := range naLabels {
		sh := strings.ToLower(x.Labels["serial_hex"])
		if sh == "" && len(x.Labels["serial"]) == 12 { // templates that give only the raw serial
			sh = hex.EncodeToString([]byte(x.Labels["serial"]))
		}
		if sh != "" {
			serial[keys["na"](x.Labels)] = sh
		}
	}
	lunVols := map[string]bool{}
	for k, size := range res["na.size"] {
		parts := strings.Split(k, "\x00")
		vk := strings.Join(parts[:3], "\x00")
		lunVols[vk] = true
		if volType[vk] == "dp" || size <= 0 {
			continue
		}
		pk, ok, old := pick("na", k)
		ok = ok && naMeasured(res["cl.na"], parts[0])
		if !tally("netapp", idleVerdict(pk, ok, old)) {
			continue
		}
		var used *float64
		if u, ok := res["na.used"][k]; ok {
			if u <= 0 {
				continue
			}
			used = &u
		}
		c := cand{IdleItem: IdleItem{Platform: "netapp", Kind: "lun", Array: parts[0], Name: parts[3], Where: parts[1] + " / " + parts[2],
			SizeBytes: int64(size), UsedBytes: used, PeakIOPS: pk,
			Note: "LUN has no I/O. Unmap it from its igroups after the owner agrees."},
			refs: topology.UseRefs{ONTAPVolumes: []string{parts[2]}}, hold: topology.Holding{Platform: "netapp", Array: parts[0]}}
		if sh := serial[k]; sh != "" {
			c.Ref = "naa.600a0980" + sh
			c.refs.NAAs = []string{c.Ref}
		}
		cands = append(cands, c)
	}
	// NetApp volumes with no LUNs (NAS, Trident NFS). Volumes with LUNs are judged by their LUNs.
	for k, size := range res["nv.size"] {
		parts := strings.Split(k, "\x00")
		if lunVols[k] || volType[k] == "dp" || size <= 0 || len(parts) < 3 || naRootVol.MatchString(parts[2]) {
			continue
		}
		pk, ok, old := pick("nv", k)
		ok = ok && naMeasured(res["cl.nv"], parts[0])
		if !tally("netapp", idleVerdict(pk, ok, old)) {
			continue
		}
		var used *float64
		if u, ok := res["nv.used"][k]; ok {
			if u <= 0 {
				continue
			}
			used = &u
		}
		cands = append(cands, cand{IdleItem: IdleItem{Platform: "netapp", Kind: "volume", Array: parts[0], Name: parts[2], Where: parts[1],
			SizeBytes: int64(size), UsedBytes: used, PeakIOPS: pk,
			Note: "Volume has no client I/O. Check exports, shares and SnapMirror before taking it offline."},
			refs: topology.UseRefs{ONTAPVolumes: []string{parts[2]}}, hold: topology.Holding{Platform: "netapp", Array: parts[0]}})
	}

	// Who uses each one, and its owner.
	rules := compileOwners(s.owners())
	for _, c := range cands {
		u, err := t.UseOf(ctx, c.refs)
		if err != nil {
			return nil, err
		}
		it := c.IdleItem
		if len(c.children) > 0 {
			it.Note = "Includes child group " + strings.Join(c.children, ", ") + ". " + it.Note
		}
		it.Hosts, it.VMs, it.PVs = u.Hosts, u.VMs, u.PVCount
		it.Users = idleUsers(u)
		h := c.hold
		if len(u.Clusters) > 0 {
			h.Cluster = u.Clusters[0]
		}
		h.OCP, h.Namespace = u.OCP, u.Namespace
		h.OtherHost = u.OtherSDCs > 0
		if h.Platform == "netapp" { // no group name to match: who uses it
			h.Platform = ""
		}
		it.Owner, it.OwnerBy = ownerOf(rules, &h)
		if it.VMs > 0 {
			it.Note = fmt.Sprintf("%s still %s it with no I/O: ask the owner. ", count(it.VMs, "VM"), map[bool]string{true: "has", false: "have"}[it.VMs == 1]) + it.Note
		} else if it.Hosts > 0 {
			it.Note = fmt.Sprintf("Unmask from %s first. ", count(it.Hosts, "host")) + it.Note
		}
		out.Rows = append(out.Rows, it)
		tt := out.Totals[it.Platform]
		tt.Count++
		tt.Bytes += it.SizeBytes
		out.Totals[it.Platform] = tt
	}
	sortIdle(out.Rows, "")
	return out, nil
}

// idleUsers says who uses it, in a few short words.
func idleUsers(u topology.Use) []string {
	var out []string
	for _, c := range u.Clusters {
		out = append(out, "cluster "+c)
	}
	if len(out) > 3 {
		out = append(out[:3], fmt.Sprintf("+%d clusters", len(u.Clusters)-3))
	}
	for _, v := range u.VMNames {
		_, n, _ := strings.Cut(v, "/")
		out = append(out, "VM "+n)
	}
	if u.VMs > len(u.VMNames) {
		out = append(out, fmt.Sprintf("+%d VMs", u.VMs-len(u.VMNames)))
	}
	for _, d := range u.Datastores {
		out = append(out, "datastore "+d)
	}
	for _, p := range u.PVs {
		out = append(out, "PV "+p)
	}
	if u.PVCount > len(u.PVs) {
		out = append(out, fmt.Sprintf("+%d PVs", u.PVCount-len(u.PVs)))
	}
	if u.OtherSDCs > 0 {
		out = append(out, count(u.OtherSDCs, "non-ESXi SDC"))
	}
	return out
}

func everyOf[T any](xs []T, f func(T) bool) bool {
	for _, x := range xs {
		if !f(x) {
			return false
		}
	}
	return true
}

// count is "1 host" or "3 hosts".
func count(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// naMeasured says whether Harvest sent numbers for cluster in the last 2 h
// (live: the cl.na or cl.nv answer). Its 30-day peak alone is not enough: a
// cluster whose perf stopped yesterday would read as idle for a month.
func naMeasured(live map[string]float64, cluster string) bool {
	_, ok := live[cluster]
	return ok
}

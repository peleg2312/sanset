package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// Per-path latency from SAN Analytics ITL rows (docs/path-latency.md).
//
// The MDS collector sums every ITL's difference per path (host HBA x array
// port) into sanset_mds_path_* counters, and keeps the slowest ITLs as
// sanset_mds_itl_*. Here a path's numbers over the window are rate ratios:
// ECT = rate(ect_us) / rate(timed_ios), and so on. Without ITL series (an
// older collector, mds.itl.enabled false) the IT flow series stand in, with
// latency only.

// PathQuery names what to show the paths of: one VM (VC and VM), one host
// (VC and Host) or one device (NAA). Empty: the slowest and imbalanced
// paths of the whole estate. Window: 30m (default), 1h, 6h or 24h.
type PathQuery struct {
	VC, VM, Host, NAA string
	Window            time.Duration
}

// PathLat is one path's numbers over the window. Nil: no data.
type PathLat struct {
	Fabric, Switch, Side, Proto string
	VSAN                        int
	Initiator, Target           FlowEnd
	IOPS                        float64
	ECTMs, ReadMs, WriteMs      *float64 // exchange completion time: command to status, as the switch sees it
	DALMs                       *float64 // data access latency: command to first data / transfer-ready (the array's part)
	PathMs                      *float64 // ECT - DAL: data transfer, fabric and host side
	MBps, IOKB                  *float64
	Outstanding                 *float64 // I/Os in flight, average over the window
	ErrorsPerMin                *float64 // aborts and failures
	WriteHostDelayMs            *float64 `json:",omitempty"` // NX-OS 9.2(2)+: host's time to send write data
	WriteArrayDelayMs           *float64 `json:",omitempty"` // NX-OS 9.2(2)+: array's time to ask for write data
	SiblingMs                   *float64 // median ECT of the host's other paths to the same array
	Imbalanced                  bool     // much slower than its siblings: a path problem, not the array
	Verdict                     string   // path | array | normal | idle
	Source                      string   // itl (ITL rows) | it (IT flow totals: latency only)
}

// PathLUN is one slow ITL kept by the collector (top N per switch).
type PathLUN struct {
	Switch, Fabric    string
	VSAN              int
	Initiator, Target string // FCIDs
	InitiatorWWPN     string
	TargetWWPN        string
	Host, Array       string
	LUN               string // as the host numbers it (NVMe: ns<id>)
	IOPS              float64
	ECTMs, DALMs      *float64
}

// PathLatencyResult answers PathLatency.
type PathLatencyResult struct {
	Window string
	Paths  []PathLat
	Total  int       // paths in the answer before paging
	LUNs   []PathLUN `json:",omitempty"`
	// I/O-weighted over the paths: the split of the switch-side time.
	ECTMs, DALMs, PathMs *float64
	// Owner: "path" when one path is much slower than its siblings or the
	// time is outside the array, "array" when DAL is most of a slow ECT,
	// "none" when not slow, "" when no data.
	Owner      string
	Imbalanced int
	Wanted     int    // paths of the object (VM, host, device) the topology knows
	Covered    int    // of those, paths with analytics numbers
	Measured   int    // every path with numbers in the window (the estate list: 0 means none measured, not none slow)
	Note       string `json:",omitempty"`
	Errors     []string
	// Disks: for a VM or a device, each LUN and how much of it the numbers
	// cover. The paths of an HBA and an array port carry all the host's LUNs
	// on that port, so a slow LUN on a path with no SAN Analytics (or one
	// diluted by quiet LUNs) can sit behind a "normal" path average.
	Disks []PathDisk `json:",omitempty"`
}

// PathDisk is one LUN of a VM in a per-path answer.
type PathDisk struct {
	NAA             string
	Array, Vendor   string   // from its target ports ("" when not known)
	Wanted, Covered int      // its host-to-array-port paths, and those with numbers
	ECTMs           *float64 `json:",omitempty"` // I/O-weighted over its covered paths
}

// pathSet is every path's numbers over one window (cached a minute).
type pathSet struct {
	paths  []PathLat
	byInit map[string][]int // initiator WWPN -> paths
	luns   []PathLUN
	source string
	errs   []string
}

var pathWindows = map[string]time.Duration{"30m": 30 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour}

func windowName(d time.Duration) string {
	for k, v := range pathWindows {
		if v == d {
			return k
		}
	}
	return "30m"
}

// PathLatency answers per-path latency for a VM, a host, a device or the
// whole estate (docs/path-latency.md). t may be nil (the live snapshot).
// Other features (the per-VM latency budget) call it for the path vs array split.
func (s *Server) PathLatency(ctx context.Context, t *topology.Snapshot, q PathQuery) (*PathLatencyResult, error) {
	if t == nil {
		ref, err := s.Snaps.Acquire()
		if err != nil {
			return nil, err
		}
		defer ref.Release()
		t = ref.Snap
	}
	w := windowName(q.Window)
	res := &PathLatencyResult{Window: w}
	if s.Metrics == nil {
		res.Errors = append(res.Errors, "metrics store not configured")
		return res, nil
	}
	set, err := s.pathCache.get(fmt.Sprintf("%p|%s", t, w), held(s.Snaps, t, func() (*pathSet, error) {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadPaths(c, t, w)
	}))
	if err != nil {
		return nil, err
	}
	res.Errors = append(res.Errors, set.errs...)
	res.Measured = len(set.paths)
	var idx []int
	var wantInit map[string]bool
	switch {
	case q.NAA != "" || q.VM != "":
		var rows []topology.PathRow
		if q.VM != "" {
			rows, err = t.VMPath(ctx, q.VC, q.VM)
		} else {
			rows, _, err = t.HostLUNPaths(ctx, q.NAA, nil, 500)
		}
		if err != nil {
			return nil, err
		}
		pairs := map[[2]string]bool{}
		byDisk := map[string]map[[2]string]bool{}
		var disks []string
		diskArr := map[string][2]string{}
		for _, r := range rows {
			if q.NAA != "" && r.NAA != "" && !strings.EqualFold(r.NAA, q.NAA) {
				continue
			}
			naa := strings.ToLower(r.NAA)
			if naa != "" && byDisk[naa] == nil {
				byDisk[naa] = map[[2]string]bool{}
				disks = append(disks, naa)
			}
			for _, tg := range r.Targets {
				if r.WWPN != "" && tg.WWPN != "" {
					k := [2]string{normWWPN(r.WWPN), normWWPN(tg.WWPN)}
					pairs[k] = true
					if naa != "" {
						byDisk[naa][k] = true
						if a := diskArr[naa]; a[0] == "" && (tg.Array != "" || tg.Vendor != "") {
							diskArr[naa] = [2]string{tg.Array, tg.Vendor}
						}
					}
				}
			}
		}
		pathAt := map[[2]string]int{}
		for i, p := range set.paths {
			k := [2]string{normWWPN(p.Initiator.WWPN), normWWPN(p.Target.WWPN)}
			if _, ok := pathAt[k]; !ok {
				pathAt[k] = i
			}
		}
		for _, naa := range disks {
			d := PathDisk{NAA: naa, Array: diskArr[naa][0], Vendor: diskArr[naa][1], Wanted: len(byDisk[naa])}
			var e, n float64
			for k := range byDisk[naa] {
				i, ok := pathAt[k]
				if !ok {
					continue
				}
				d.Covered++
				if p := set.paths[i]; p.ECTMs != nil && p.IOPS > 0 {
					e += *p.ECTMs * p.IOPS
					n += p.IOPS
				}
			}
			if n > 0 {
				v := e / n
				d.ECTMs = &v
			}
			res.Disks = append(res.Disks, d)
		}
		res.Wanted = len(pairs)
		wantInit = map[string]bool{}
		for p := range pairs {
			wantInit[p[0]] = true
			for _, i := range set.byInit[p[0]] {
				if pairs[[2]string{p[0], normWWPN(set.paths[i].Target.WWPN)}] {
					idx = append(idx, i)
				}
			}
		}
	case q.Host != "":
		h, err := t.Host(ctx, q.VC, q.Host)
		if err != nil {
			return nil, err
		}
		wantInit = map[string]bool{}
		for _, w := range h.WWPNs {
			wantInit[normWWPN(w)] = true
			idx = append(idx, set.byInit[normWWPN(w)]...)
		}
		res.Wanted = len(idx)
	default:
		for i, p := range set.paths {
			if p.Imbalanced || p.Verdict == "path" || p.Verdict == "array" {
				idx = append(idx, i)
			}
		}
	}
	sort.Ints(idx)
	idx = dedupInts(idx)
	res.Covered = len(idx)
	var ect, dal, n float64
	for _, i := range idx {
		p := set.paths[i]
		res.Paths = append(res.Paths, p)
		if p.Imbalanced {
			res.Imbalanced++
		}
		if p.ECTMs != nil && p.IOPS > 0 {
			ect += *p.ECTMs * p.IOPS
			n += p.IOPS
			if p.DALMs != nil {
				dal += *p.DALMs * p.IOPS
			}
		}
	}
	sortPaths(res.Paths)
	res.Total = len(res.Paths)
	if n > 0 {
		e, d := ect/n, dal/n
		res.ECTMs, res.DALMs = &e, &d
		pm := math.Max(0, e-d)
		res.PathMs = &pm
		res.Owner = pathOwner(e, d, res.Imbalanced)
	}
	for _, l := range set.luns {
		if wantInit == nil || wantInit[normWWPN(l.InitiatorWWPN)] {
			res.LUNs = append(res.LUNs, l)
		}
	}
	if wantInit == nil && len(res.LUNs) > 200 {
		res.LUNs = res.LUNs[:200]
	}
	switch {
	case len(set.paths) == 0:
		res.Note = "No per-path numbers yet: SAN Analytics is not on these switches, or the collector has not read ITL rows twice."
	case q.VM != "" || q.Host != "" || q.NAA != "":
		if res.Wanted > 0 && res.Covered == 0 {
			res.Note = "None of these paths runs through a switch port with SAN Analytics."
		} else if res.Covered < res.Wanted {
			res.Note = fmt.Sprintf("%d of %d paths have SAN Analytics numbers; the others cross switches or ports without it.", res.Covered, res.Wanted)
		}
	}
	if set.source == "it" {
		res.Note = strings.TrimSpace(res.Note + " Latency only: read from the IT flow totals (no ITL read on these switches).")
	}
	return res, nil
}

// pathOwner names who holds most of the time: a path much slower than its
// siblings is a path problem whatever the array does.
func pathOwner(ect, dal float64, imbalanced int) string {
	switch {
	case imbalanced > 0:
		return "path"
	case ect < lim().SlowMs:
		return "none"
	case dal >= 0.6*ect:
		return "array"
	}
	return "path"
}

func sortPaths(ps []PathLat) {
	rank := map[string]int{"path": 0, "array": 1, "normal": 2, "idle": 3}
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.Imbalanced != b.Imbalanced {
			return a.Imbalanced
		}
		if rank[a.Verdict] != rank[b.Verdict] {
			return rank[a.Verdict] < rank[b.Verdict]
		}
		if x, y := val(a.ECTMs), val(b.ECTMs); x != y {
			return x > y
		}
		return a.Fabric+a.Initiator.WWPN+a.Target.WWPN < b.Fabric+b.Initiator.WWPN+b.Target.WWPN
	})
}

func dedupInts(v []int) []int {
	out := v[:0]
	for i, x := range v {
		if i == 0 || x != v[i-1] {
			out = append(out, x)
		}
	}
	return out
}

func normWWPN(w string) string { return strings.ToLower(strings.TrimSpace(w)) }

const pathLabels = "instance,fabric,proto,side,vsan,initiator,target"

func pathKeyOf(l map[string]string) string {
	return l["instance"] + "|" + l["fabric"] + "|" + l["proto"] + "|" + l["side"] + "|" + l["vsan"] + "|" + l["initiator"] + "|" + l["target"] + "|" + l["op"] + "|" + l["lun"]
}

// loadPaths reads every path's rates over the window, maps the FCIDs to
// hosts and array ports, dedups paths seen on two switches (initiator side
// first) and marks the imbalanced ones.
func (s *Server) loadPaths(ctx context.Context, t *topology.Snapshot, w string) (*pathSet, error) {
	set := &pathSet{byInit: map[string][]int{}, source: "itl"}
	type m struct {
		name, fn, by string
	}
	ms := []m{
		{"ios_total", "rate", pathLabels}, {"timed_ios_total", "rate", pathLabels + ",op"}, {"ect_us_total", "rate", pathLabels + ",op"},
		{"dal_us_total", "rate", pathLabels}, {"bytes_total", "rate", pathLabels}, {"errors_total", "rate", pathLabels},
		{"active_ios", "avg_over_time", pathLabels}, {"write_host_delay_us_total", "rate", pathLabels},
		{"write_array_delay_us_total", "rate", pathLabels}, {"write_seqs_total", "rate", pathLabels},
	}
	get := func(prefix string, x m) (map[string]float64, error) {
		return s.instant(ctx, fmt.Sprintf("sum by (%s) (%s(%s%s[%s]))", x.by, x.fn, prefix, x.name, w), pathKeyOf)
	}
	vals := make([]map[string]float64, len(ms))
	errs := make([]error, len(ms))
	fns := make([]func(), 0, len(ms)+3)
	for i, x := range ms {
		fns = append(fns, func() { vals[i], errs[i] = get("sanset_mds_path_", x) })
	}
	itl := make([]map[string]float64, 4)
	itlErr := make([]error, 4)
	for i, x := range []m{{"ios_total", "rate", pathLabels + ",lun"}, {"timed_ios_total", "rate", pathLabels + ",lun"},
		{"ect_us_total", "rate", pathLabels + ",lun"}, {"dal_us_total", "rate", pathLabels + ",lun"}} {
		fns = append(fns, func() { itl[i], itlErr[i] = get("sanset_mds_itl_", x) })
	}
	parallel(fns...)
	for _, e := range append(errs[:4:4], itlErr...) {
		if e != nil {
			return nil, e
		}
	}
	for i, e := range errs[4:] {
		if e != nil {
			set.errs = append(set.errs, ms[i+4].name+": "+e.Error())
		}
	}
	type agg struct {
		labels                          []string
		ios, timedR, timedW, ectR, ectW float64
		dal, bytes, errs, act           float64
		hd, ad, seqs                    float64
		has                             map[string]bool
	}
	paths := map[string]*agg{}
	at := func(k string) *agg {
		p := strings.Split(k, "|")
		id := strings.Join(p[:7], "|")
		a := paths[id]
		if a == nil {
			a = &agg{labels: p[:7], has: map[string]bool{}}
			paths[id] = a
		}
		return a
	}
	for i, x := range ms {
		for k, v := range vals[i] {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			a := at(k)
			a.has[x.name] = true
			op := strings.Split(k, "|")[7]
			switch x.name {
			case "ios_total":
				a.ios += v
			case "timed_ios_total":
				if op == "write" {
					a.timedW += v
				} else {
					a.timedR += v
				}
			case "ect_us_total":
				if op == "write" {
					a.ectW += v
				} else {
					a.ectR += v
				}
			case "dal_us_total":
				a.dal += v
			case "bytes_total":
				a.bytes += v
			case "errors_total":
				a.errs += v
			case "active_ios":
				a.act += v
			case "write_host_delay_us_total":
				a.hd += v
			case "write_array_delay_us_total":
				a.ad += v
			case "write_seqs_total":
				a.seqs += v
			}
		}
	}
	if len(paths) == 0 {
		// No ITL series: the IT flow totals give latency per path.
		set.source = "it"
		fl := make([]map[string]float64, 6)
		ferr := make([]error, 6)
		names := []string{"read_time_us_total", "write_time_us_total", "read_ios_total", "write_ios_total", "read_dal_us_total", "write_dal_us_total"}
		fns := make([]func(), 0, 6)
		for i, n := range names {
			fns = append(fns, func() {
				fl[i], ferr[i] = s.instant(ctx, fmt.Sprintf("sum by (%s) (rate(sanset_mds_flow_%s[%s]))", flowLabels, n, w), func(l map[string]string) string {
					return l["instance"] + "|" + l["fabric"] + "|scsi|" + l["side"] + "|" + l["vsan"] + "|" + l["initiator"] + "|" + l["target"] + "||"
				})
			})
		}
		parallel(fns...)
		for i := range names {
			if ferr[i] != nil {
				return nil, ferr[i]
			}
			for k, v := range fl[i] {
				if math.IsNaN(v) || math.IsInf(v, 0) {
					continue
				}
				a := at(k)
				switch names[i] {
				case "read_time_us_total":
					a.ectR += v
				case "write_time_us_total":
					a.ectW += v
				case "read_ios_total":
					a.timedR += v
					a.ios += v
				case "write_ios_total":
					a.timedW += v
					a.ios += v
				default:
					a.dal += v
				}
			}
		}
	}
	ends := map[string]map[string]topology.Endpoint{}
	endpoint := func(sw, fabric string, vsan int, fcid string) FlowEnd {
		ek := fabric + "|" + sw
		if ends[ek] == nil {
			m, err := t.EndpointsAt(ctx, fabric, sw)
			if err != nil {
				set.errs = append(set.errs, err.Error())
			}
			ends[ek] = m
		}
		e := ends[ek][topology.EndpointKey(vsan, fcid)]
		return FlowEnd{FCID: fcid, WWPN: e.WWPN, Switch: e.Switch, Port: e.Port, VC: e.VC, Host: e.Host, Cluster: e.Cluster, VMs: e.VMs, Array: e.Array, FEPort: e.FEPort}
	}
	ratio := func(a, b, scale float64) *float64 {
		if b <= 0 || math.IsNaN(a) || math.IsInf(a, 0) {
			return nil
		}
		v := a / b * scale
		return &v
	}
	fabOf := t.VSANFabricOf(ctx) // a switch that carries both fabrics: the VSAN's
	ids := make([]string, 0, len(paths))
	for id := range paths {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	seen := map[string]int{}
	for _, id := range ids {
		a := paths[id]
		l := a.labels // instance fabric proto side vsan initiator target
		vsan, _ := strconv.Atoi(l[4])
		timed := a.timedR + a.timedW
		p := PathLat{Switch: l[0], Fabric: fabOf(l[0], vsan, l[1]), Proto: l[2], Side: l[3], VSAN: vsan, IOPS: a.ios, Source: set.source,
			ECTMs: ratio(a.ectR+a.ectW, timed, 1e-3), ReadMs: ratio(a.ectR, a.timedR, 1e-3), WriteMs: ratio(a.ectW, a.timedW, 1e-3),
			DALMs: ratio(a.dal, timed, 1e-3)}
		if p.ECTMs != nil && p.DALMs != nil {
			v := math.Max(0, *p.ECTMs-*p.DALMs)
			p.PathMs = &v
		}
		if a.has["bytes_total"] {
			mb := a.bytes / 1e6
			p.MBps = &mb
			p.IOKB = ratio(a.bytes, a.ios, 1.0/1024)
		}
		if a.has["active_ios"] {
			v := a.act
			p.Outstanding = &v
		}
		if a.has["errors_total"] {
			v := a.errs * 60
			p.ErrorsPerMin = &v
		}
		if a.has["write_seqs_total"] {
			p.WriteHostDelayMs = ratio(a.hd, a.seqs, 1e-3)
			p.WriteArrayDelayMs = ratio(a.ad, a.seqs, 1e-3)
		}
		p.Initiator, p.Target = endpoint(p.Switch, p.Fabric, vsan, l[5]), endpoint(p.Switch, p.Fabric, vsan, l[6])
		if p.Initiator.WWPN == "" {
			p.Initiator.WWPN = "fcid " + l[5]
		}
		if p.Target.WWPN == "" {
			p.Target.WWPN = "fcid " + l[6]
		}
		dk := p.Fabric + "|" + p.Proto + "|" + l[4] + "|" + l[5] + "|" + l[6]
		if i, dup := seen[dk]; dup {
			if set.paths[i].Side == "target" && p.Side == "initiator" {
				set.paths[i] = p
			}
			continue
		}
		seen[dk] = len(set.paths)
		set.paths = append(set.paths, p)
	}
	markImbalance(set.paths)
	for i := range set.paths {
		p := &set.paths[i]
		p.Verdict = pathVerdict(*p)
		w := normWWPN(p.Initiator.WWPN)
		set.byInit[w] = append(set.byInit[w], i)
	}
	// Slow ITLs kept by the collector.
	itlAt := map[string][]float64{}
	for i := range itl {
		for k, v := range itl[i] {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			p := strings.Split(k, "|")
			id := strings.Join(append(p[:7:7], p[8]), "|")
			if itlAt[id] == nil {
				itlAt[id] = make([]float64, 4)
			}
			itlAt[id][i] += v
		}
	}
	for id, v := range itlAt {
		p := strings.Split(id, "|")
		vsan, _ := strconv.Atoi(p[4])
		p[1] = fabOf(p[0], vsan, p[1])
		ie, te := endpoint(p[0], p[1], vsan, p[5]), endpoint(p[0], p[1], vsan, p[6])
		host := ie.Host
		if ie.VC != "" {
			host = ie.VC + "/" + ie.Host
		}
		set.luns = append(set.luns, PathLUN{Switch: p[0], Fabric: p[1], VSAN: vsan, Initiator: p[5], Target: p[6], InitiatorWWPN: ie.WWPN, TargetWWPN: te.WWPN,
			Host: host, Array: te.Array, LUN: p[7], IOPS: v[0], ECTMs: ratio(v[2], v[1], 1e-3), DALMs: ratio(v[3], v[1], 1e-3)})
	}
	sort.Slice(set.luns, func(i, j int) bool {
		a, b := set.luns[i], set.luns[j]
		if x, y := val(a.ECTMs), val(b.ECTMs); x != y {
			return x > y
		}
		return a.Switch+a.Initiator+a.Target+a.LUN < b.Switch+b.Initiator+b.Target+b.LUN
	})
	return set, nil
}

// markImbalance compares each busy path with its siblings: the same host's
// other paths to the same array (both fabrics). One much slower than the
// median of the others is a path problem: the array answers the siblings
// in time.
func markImbalance(ps []PathLat) {
	groups := map[string][]int{}
	for i, p := range ps {
		if p.ECTMs == nil || p.IOPS < 1 || p.Initiator.Host == "" {
			continue
		}
		arr := p.Target.Array
		if arr == "" {
			arr = "?" + p.Target.Switch // unknown array: siblings on the same target switch side
		}
		k := p.Initiator.VC + "/" + p.Initiator.Host + "|" + arr
		groups[k] = append(groups[k], i)
	}
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		for _, i := range g {
			var others []float64
			for _, j := range g {
				if j != i {
					others = append(others, *ps[j].ECTMs)
				}
			}
			med := pathMedian(others)
			ps[i].SiblingMs = &med
			ps[i].Imbalanced = mds.Imbalanced(*ps[i].ECTMs, med)
		}
	}
}

func pathMedian(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// pathVerdict: idle without I/O; "path" when imbalanced or slow with the
// time outside the array; "array" when slow with DAL most of ECT.
func pathVerdict(p PathLat) string {
	switch {
	case p.ECTMs == nil || p.IOPS < 0.1:
		return "idle"
	case p.Imbalanced:
		return "path"
	case *p.ECTMs < lim().SlowMs:
		return "normal"
	case p.DALMs != nil && *p.DALMs >= 0.6**p.ECTMs:
		return "array"
	}
	return "path"
}

// pathLatency answers GET /api/paths/latency?vm=vc/name | host=vc/name |
// lun=naa [&window=30m|1h|6h|24h] [&offset&limit].
func (s *Server) pathLatency(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	pq := PathQuery{Window: pathWindows[q.Get("window")], NAA: strings.TrimSpace(q.Get("lun"))}
	if v := q.Get("vm"); v != "" {
		if strings.Contains(v, "/") {
			pq.VC, pq.VM = splitVMKey(v)
		} else {
			pq.VM, pq.VC = v, s.vmNameIndex(t)[v] // a name in one vCenter only
		}
	}
	if v := q.Get("host"); v != "" {
		pq.VC, pq.Host = splitVMKey(v)
	}
	if (pq.VM != "" || pq.Host != "") && pq.VC == "" {
		return nil, httpErr{http.StatusBadRequest, errors.New("vm and host take vcenter/name")}
	}
	if s.gameSim {
		// A simulated game lays its problem over the VM, array and port numbers, not over SAN Analytics: the real
		// per-path times would read "normal" next to a made-up slow VM and point the player away from the cause.
		return &PathLatencyResult{Note: "SAN Analytics is not simulated in a game day"}, nil
	}
	res, err := s.PathLatency(r.Context(), t, pq)
	if err != nil {
		return nil, err
	}
	off, lim := intParam(r, "offset", 0, 1<<30), intParam(r, "limit", 100, 500)
	if off >= len(res.Paths) {
		res.Paths = nil
	} else {
		res.Paths = res.Paths[off:min(len(res.Paths), off+lim)]
	}
	if len(res.LUNs) > 200 {
		res.LUNs = res.LUNs[:200]
	}
	return res, nil
}

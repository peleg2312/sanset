package api

// NetApp volumes that hold LUNs (or NVMe namespaces) and will fill
// (docs/capacity.md, "LUN volumes that fill"). A full FlexVol takes its LUNs
// offline, whatever room the aggregate has: the volume, not the aggregate, is
// what runs out first on most sites. Read from Harvest's Volume and Aggregate
// templates (or SANset's direct ONTAP reader), estate-wide, every 15 minutes:
// instant queries to VictoriaMetrics, no call to any array.
//
// The same read gives the Capacity page's ONTAP subscribed space: the sum of
// every volume's size per aggregate (capacity_netapp.go).

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	naVolTTL      = 15 * time.Minute
	naVolCritPct  = 90.0 // used, % of the volume's data space: critical when autosize cannot help
	naVolWarnPct  = 85.0
	naVolCritDays = 7.0 // full within this many days (autosize and aggregate room counted): critical
	naVolWarnDays = 30.0
	naVolGrowth   = "7d" // growth window
)

// NAVolRisk is one LUN volume with its space and what can still give it room.
type NAVolRisk struct {
	Cluster, SVM, Volume, Aggr, Node string
	LUNs                             int
	Size                             float64  // volume size (snapshot reserve included)
	Data                             float64  // space for data: size less the snapshot reserve
	Used                             float64  // used in the data space
	Pct                              float64  // Used / Data, %
	Autosize                         string   // off, grow, grow_shrink; "" not read
	AutosizeMax                      *float64 // nil: not read or off
	AggrFree                         *float64 // nil: not read
	AutosizeRoom                     *bool    // the aggregate can hold the growth to AutosizeMax (nil: autosize off or not known)
	SnapReserve                      *float64 // bytes
	SnapUsed                         *float64
	Spill                            float64  // snapshots past their reserve, in the data space
	GrowthPerDay                     *float64 // bytes a day over naVolGrowth
	DaysLeft                         *float64 // to full at this size
	DaysLeftAuto                     *float64 // to full with autosize to its max (as far as the aggregate allows)
	Guarantee                        string   `json:",omitempty"` // volume, none ("" not read)
	Tone                             string   // crit, warn, ""
	Why                              string
}

// naAggrSpace is one aggregate's provisioning from its volumes.
type naAggrSpace struct {
	Subscribed float64 // every volume's size on it
	Guaranteed float64 // space-guaranteed (thick) volumes' size
	Thick      int
	Volumes    int
	GuarRead   bool // a guarantee was read for its volumes
}

type naVolFill struct {
	Checked int                     // LUN volumes with a size and used space
	Rows    []NAVolRisk             // at risk, worst first
	Aggrs   map[string]*naAggrSpace // cluster\x00aggr
	Errors  []string
	read    map[string]bool // clusters with volume numbers
	// Reduction: logical / physical used per aggregate (cluster\x00aggr), without snapshots.
	Reduction map[string]float64
	// VAST: provisioned volume bytes and data reduction ratio per cluster; quotas near their hard limit.
	VastSub, VastDRR map[string]float64
	Quotas           []vastQuota
}

func (s *Server) naVolFillFor(t *topology.Snapshot) *naVolFill {
	if s.Metrics == nil || t == nil {
		return nil
	}
	sha, _ := s.Snaps.Info()
	v, err := s.naVolCache.getTTL(sha, naVolTTL, held(s.Snaps, t, func() (*naVolFill, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadNAVolFill(ctx, t)
	}))
	if err != nil {
		return nil
	}
	return v
}

// naLUNVolumes counts the LUNs (and namespaces) of every volume, from the topology.
func naLUNVolumes(ctx context.Context, t *topology.Snapshot) (map[string]int, error) {
	rows, err := t.Rows(ctx, `SELECT cluster, svm, volume, count(*) AS n FROM ontap_luns GROUP BY cluster, svm, volume`)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, r := range rows {
		out[rowStr(r, "cluster")+"\x00"+rowStr(r, "svm")+"\x00"+rowStr(r, "volume")] = int(rowFloat(r, "n"))
	}
	return out, nil
}

func (s *Server) loadNAVolFill(ctx context.Context, t *topology.Snapshot) (*naVolFill, error) {
	luns, err := naLUNVolumes(ctx, t)
	if err != nil {
		return nil, err
	}
	byVol := "max by (cluster, svm, vserver, volume) (last_over_time(%s[2h]))"
	volKey := func(l map[string]string) string {
		l = ontap.LUNLabels(l)
		return l["cluster"] + "\x00" + l["svm"] + "\x00" + l["volume"]
	}
	aggrKey := func(l map[string]string) string { return l["cluster"] + "\x00" + l["aggr"] }
	type res struct {
		q   string
		key func(map[string]string) string
		out map[string]float64
	}
	rs := map[string]*res{
		"size":    {q: fmt.Sprintf(byVol, "volume_size"), key: volKey},
		"total":   {q: fmt.Sprintf(byVol, "volume_size_total"), key: volKey},
		"used":    {q: fmt.Sprintf(byVol, "volume_size_used"), key: volKey},
		"reserve": {q: fmt.Sprintf(byVol, "volume_snapshot_reserve_percent"), key: volKey},
		"snap":    {q: fmt.Sprintf(byVol, "volume_snapshots_size_used"), key: volKey},
		"automax": {q: fmt.Sprintf(byVol, "volume_autosize_maximum_size"), key: volKey},
		"guarfp":  {q: fmt.Sprintf(byVol, "volume_guarantee_footprint"), key: volKey},
		"growth":  {q: "max by (cluster, svm, vserver, volume) (deriv(volume_size_used[" + naVolGrowth + "])) * 86400", key: volKey},
		"atotal":  {q: "max by (cluster, aggr) (last_over_time(aggr_space_total[2h]))", key: aggrKey},
		"aused":   {q: "max by (cluster, aggr) (last_over_time(aggr_space_used[2h]))", key: aggrKey},
		// Data reduction per aggregate (Rest Aggregate template; absent on ZAPI-only pollers: not read).
		"alog":  {q: "max by (cluster, aggr) (last_over_time(aggr_logical_used_wo_snapshots[2h]))", key: aggrKey},
		"aphys": {q: "max by (cluster, aggr) (last_over_time(aggr_physical_used_wo_snapshots[2h]))", key: aggrKey},
		// VAST (the VAST collector's own series): provisioned volumes and data reduction per cluster.
		"vsub":  {q: "sum by (cluster) (last_over_time(sanset_vast_volume_size_bytes[2h]))", key: func(l map[string]string) string { return l["cluster"] }},
		"vdrr":  {q: "max by (cluster) (last_over_time(sanset_vast_data_reduction_ratio[2h]))", key: func(l map[string]string) string { return l["cluster"] }},
		"qused": {q: "max by (cluster, path, tenant) (last_over_time(sanset_vast_quota_used_bytes[2h]))", key: vastQuotaKey},
		"qhard": {q: "max by (cluster, path, tenant) (last_over_time(sanset_vast_quota_hard_bytes[2h]))", key: vastQuotaKey},
	}
	var (
		mu     sync.Mutex
		errs   []string
		labels []Series
	)
	var fns []func()
	for name, r := range rs {
		fns = append(fns, func() {
			m, err := s.instant(ctx, r.q, r.key)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, name+": "+err.Error())
				m = map[string]float64{}
			}
			r.out = m
		})
	}
	fns = append(fns, func() {
		now := time.Now()
		x, err := s.Metrics.QueryRange(ctx, "max by (cluster, svm, vserver, volume, aggr, node, type, style, autosize_mode, space_guarantee) (last_over_time(volume_labels[2h]))", now, now, time.Minute)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, "volume_labels: "+err.Error())
		}
		labels = x
	})
	parallel(fns...)
	in := naVolInput{LUNs: luns, Labels: map[string]map[string]string{}}
	for _, x := range labels {
		in.Labels[volKey(x.Labels)] = x.Labels
	}
	in.Size, in.Total, in.Used, in.Reserve, in.Snap = rs["size"].out, rs["total"].out, rs["used"].out, rs["reserve"].out, rs["snap"].out
	in.AutoMax, in.GuarFP, in.Growth, in.ATotal, in.AUsed = rs["automax"].out, rs["guarfp"].out, rs["growth"].out, rs["atotal"].out, rs["aused"].out
	out := naVolFillFrom(in)
	out.Reduction = naReduction(rs["alog"].out, rs["aphys"].out)
	out.VastSub, out.VastDRR = rs["vsub"].out, rs["vdrr"].out
	out.Quotas = vastQuotas(rs["qused"].out, rs["qhard"].out)
	sort.Strings(errs)
	out.Errors = errs
	return out, nil
}

// naVolInput are the answers, keyed cluster\x00svm\x00volume (aggregates cluster\x00aggr).
type naVolInput struct {
	LUNs                                              map[string]int
	Labels                                            map[string]map[string]string
	Size, Total, Used, Reserve, Snap, AutoMax, GuarFP map[string]float64
	Growth, ATotal, AUsed                             map[string]float64
}

// naVolFillFrom applies the rules. Pure, for tests.
func naVolFillFrom(in naVolInput) *naVolFill {
	out := &naVolFill{Aggrs: map[string]*naAggrSpace{}, Rows: []NAVolRisk{}, read: map[string]bool{}}
	aggrFree := func(c, a string) *float64 {
		t, ok1 := in.ATotal[c+"\x00"+a]
		u, ok2 := in.AUsed[c+"\x00"+a]
		if !ok1 || !ok2 || t <= 0 {
			return nil
		}
		return fp(math.Max(t-u, 0))
	}
	// Subscribed: every volume (LUNs or not) on its aggregate.
	for k, size := range in.Size {
		l := in.Labels[k]
		if l == nil || size <= 0 {
			continue
		}
		a := l["aggr"]
		if a == "" || strings.Contains(a, ",") || l["style"] == "flexgroup_constituent" {
			continue // a FlexGroup spans aggregates: its size is not one aggregate's
		}
		parts := strings.SplitN(k, "\x00", 3)
		ak := parts[0] + "\x00" + a
		x := out.Aggrs[ak]
		if x == nil {
			x = &naAggrSpace{}
			out.Aggrs[ak] = x
		}
		x.Subscribed += size
		x.Volumes++
		g := strings.ToLower(l["space_guarantee"])
		fpb, hasFP := in.GuarFP[k]
		switch {
		case g == "volume" || g == "none" || g == "file":
			x.GuarRead = true
			if g == "volume" {
				x.Guaranteed += size
				x.Thick++
			}
		case hasFP:
			x.GuarRead = true
			if fpb > 0 {
				x.Guaranteed += size
				x.Thick++
			}
		}
	}
	for k, n := range in.LUNs {
		size, ok := in.Size[k]
		used, uok := in.Used[k]
		if !ok || !uok || size <= 0 {
			continue
		}
		l := in.Labels[k]
		if l == nil {
			l = map[string]string{}
		}
		if l["type"] == "dp" || l["type"] == "ls" {
			continue // a SnapMirror destination follows its source
		}
		parts := strings.SplitN(k, "\x00", 3)
		out.read[parts[0]] = true
		out.Checked++
		v := NAVolRisk{Cluster: parts[0], SVM: parts[1], Volume: parts[2], Aggr: l["aggr"], Node: l["node"], LUNs: n, Size: size, Used: used,
			Autosize: l["autosize_mode"], Guarantee: strings.ToLower(l["space_guarantee"])}
		res, hasRes := in.Reserve[k]
		data := size
		if t, ok := in.Total[k]; ok && t > 0 {
			data = t
		} else if hasRes {
			data = size * (1 - res/100)
		}
		v.Data = data
		if hasRes {
			v.SnapReserve = fp(size * res / 100)
		}
		if sn, ok := in.Snap[k]; ok {
			v.SnapUsed = fp(sn)
			rb := 0.0
			if v.SnapReserve != nil {
				rb = *v.SnapReserve
			}
			v.Spill = math.Max(sn-rb, 0)
		}
		if data > 0 {
			v.Pct = used / data * 100
		}
		if v.Aggr != "" && !strings.Contains(v.Aggr, ",") {
			v.AggrFree = aggrFree(v.Cluster, v.Aggr)
		}
		autoOn := strings.HasPrefix(strings.ToLower(v.Autosize), "grow")
		grow := 0.0 // bytes autosize can still add to the data space
		if m, ok := in.AutoMax[k]; ok && autoOn && m > size {
			v.AutosizeMax = fp(m)
			need := m - size
			can := need
			if v.AggrFree != nil {
				v.AutosizeRoom = boolp(*v.AggrFree >= need)
				can = math.Min(need, *v.AggrFree)
			}
			grow = can * data / size
		}
		free := math.Max(data-used, 0)
		if g, ok := in.Growth[k]; ok && !math.IsNaN(g) {
			v.GrowthPerDay = fp(g)
			if g > 0 {
				v.DaysLeft = fp(free / g)
				if grow > 0 {
					v.DaysLeftAuto = fp((free + grow) / g)
				}
			}
		}
		days := v.DaysLeft
		if v.DaysLeftAuto != nil {
			days = v.DaysLeftAuto
		}
		effPct := v.Pct
		if grow > 0 && data+grow > 0 {
			effPct = used / (data + grow) * 100
		}
		var why []string
		switch {
		case effPct >= naVolCritPct:
			v.Tone = "crit"
		case v.Pct >= naVolCritPct && v.AutosizeRoom != nil && !*v.AutosizeRoom:
			v.Tone = "crit" // autosize cannot reach its max: the aggregate is the limit
		case days != nil && *days < naVolCritDays:
			v.Tone = "crit"
		case v.Pct >= naVolWarnPct && grow == 0, effPct >= naVolWarnPct, days != nil && *days < naVolWarnDays:
			v.Tone = "warn"
		case v.Spill > 0 && v.SnapReserve != nil && *v.SnapReserve > 0 && v.Pct >= 80:
			v.Tone = "warn"
		}
		why = append(why, fmt.Sprintf("%.0f%% used", v.Pct))
		switch {
		case !autoOn && v.Autosize != "":
			why = append(why, "autosize off")
		case v.Autosize == "":
			why = append(why, "autosize not read")
		case v.AutosizeMax == nil:
			why = append(why, "autosize at its max")
		case v.AutosizeRoom != nil && !*v.AutosizeRoom:
			why = append(why, fmt.Sprintf("autosize to %s, but aggregate %s has only %s free", objBytes(*v.AutosizeMax), v.Aggr, objBytes(*v.AggrFree)))
		default:
			why = append(why, "autosize to "+objBytes(*v.AutosizeMax))
		}
		if v.Spill > 0 && v.SnapReserve != nil && *v.SnapReserve > 0 { // a 0% reserve (the SAN default) keeps snapshots in the data space by design
			why = append(why, "snapshots spill "+objBytes(v.Spill)+" past their reserve")
		}
		if days != nil {
			why = append(why, fmt.Sprintf("full in %.0f days at %s a day", *days, objBytes(*v.GrowthPerDay)))
		}
		v.Why = strings.Join(why, "; ")
		if v.Tone != "" {
			out.Rows = append(out.Rows, v)
		}
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if toneRank(a.Tone) != toneRank(b.Tone) {
			return toneRank(a.Tone) < toneRank(b.Tone)
		}
		da, db := naDays(a), naDays(b)
		if da != db {
			return da < db
		}
		if a.Pct != b.Pct {
			return a.Pct > b.Pct
		}
		return a.Cluster+a.SVM+a.Volume < b.Cluster+b.SVM+b.Volume
	})
	return out
}

func boolp(b bool) *bool { return &b }

// naDays is a row's runway for sorting (no growth: last).
func naDays(v NAVolRisk) float64 {
	switch {
	case v.DaysLeftAuto != nil:
		return *v.DaysLeftAuto
	case v.DaysLeft != nil:
		return *v.DaysLeft
	}
	return math.MaxFloat64
}

// naVolCapRows are the Capacity search's "volume" rows: the LUN volumes at risk.
func naVolCapRows(f *naVolFill) []CapRow {
	if f == nil {
		return nil
	}
	out := make([]CapRow, 0, len(f.Rows))
	for _, v := range f.Rows {
		r := CapRow{Kind: "volume", Platform: "ontap", Name: v.Volume, Array: v.Cluster, Parent: v.SVM, Size: int64(v.Data), Used: fp(v.Used),
			Free: fp(math.Max(v.Data-v.Used, 0)), Pct: fp(v.Used / math.Max(v.Data, 1)), Count: v.LUNs, UsedBy: "volume", Note: v.Why, Tone: v.Tone}
		if v.GrowthPerDay != nil {
			r.Growth = fp(*v.GrowthPerDay * 30)
		}
		switch {
		case v.DaysLeftAuto != nil:
			r.DaysLeft = fp(*v.DaysLeftAuto)
		case v.DaysLeft != nil:
			r.DaysLeft = fp(*v.DaysLeft)
		}
		out = append(out, r)
	}
	return out
}

// naVolProblems are one cluster's volume lines for its array page (at most n).
func naVolProblems(f *naVolFill, cluster string, n int) []NABoxLine {
	if f == nil {
		return nil
	}
	var out []NABoxLine
	for _, v := range f.Rows {
		if v.Cluster != cluster {
			continue
		}
		out = append(out, NABoxLine{Tone: v.Tone, Kind: "volume", Aggr: v.Aggr, Node: v.Node,
			Text: fmt.Sprintf("Volume %s (%d LUNs) will fill: %s", v.Volume, v.LUNs, v.Why), Href: naVolHref(v.Cluster, v.SVM, v.Volume)})
		if len(out) >= n {
			break
		}
	}
	return out
}

// naVolDeductions charges LUN volumes at risk to the NetApp health scores (capacity).
func naVolDeductions(f *naVolFill, add func(kind, name string, d HealthDeduction)) {
	if f == nil {
		return
	}
	type agg struct {
		n     int
		first NAVolRisk
	}
	by := map[string]*agg{}
	var order []string
	for _, v := range f.Rows {
		k := v.Cluster + "\x00" + v.Tone
		if by[k] == nil {
			by[k] = &agg{first: v}
			order = append(order, k)
		}
		by[k].n++
	}
	for _, k := range order {
		x := by[k]
		add(hkNetApp, x.first.Cluster, HealthDeduction{Category: catCap, Severity: x.first.Tone, Rule: "ontap_volume_fill",
			Title: nWord(x.n, "LUN volume") + " filling", Detail: x.first.Volume + ": " + x.first.Why,
			Link: "/capacity?" + url.Values{"kind": {"volume"}, "array": {x.first.Cluster}}.Encode()})
	}
}

// The Setup checks row "LUN volume nearly full, no room to grow" (API side:
// it reads metrics, so it is not a topology check).
const naVolCheckID = "ontap_lun_volume_full"

var naVolCheck = topology.Check{ID: naVolCheckID, Area: "storage", Severity: "crit",
	Title: "NetApp LUN volume nearly full, no room to grow",
	Why: "A FlexVol that fills takes every LUN in it offline (or read-only), whatever room the aggregate still has. " +
		"Over 90% used with autosize off, at its maximum, or with too little free space in the aggregate for autosize to reach it, the next burst of writes or snapshots fills it.",
	Fix: "Grow the volume, turn on autosize with a maximum the aggregate can hold, or free snapshot space (delete old snapshots, review the snapshot policy and reserve)."}

func naVolFinding(v NAVolRisk) topology.Finding {
	return topology.Finding{Check: naVolCheckID, Object: v.Cluster + "/" + v.SVM + "/" + v.Volume,
		Detail: fmt.Sprintf("%d LUNs: %s", v.LUNs, v.Why), Refs: []string{"ontap:" + v.Cluster}}
}

// naVolCheckRows: the findings (critical volumes only).
func naVolCheckRows(f *naVolFill) []topology.Finding {
	if f == nil {
		return nil
	}
	var out []topology.Finding
	for _, v := range f.Rows {
		if v.Tone == "crit" && v.Pct >= naVolCritPct {
			out = append(out, naVolFinding(v))
		}
	}
	return out
}

// withNAVolCheck adds the row to the checks answer (a copy).
func (s *Server) withNAVolCheck(t *topology.Snapshot, in *checksResp, now time.Time) *checksResp {
	if s.Metrics == nil || in == nil {
		return in
	}
	f := s.naVolFillFor(t)
	out := *in
	out.Checks = append([]checkRow(nil), in.Checks...)
	row := checkRow{CheckResult: topology.CheckResult{Check: naVolCheck, Ran: f != nil && len(f.read) > 0}}
	if !row.Ran {
		row.Note = "needs Harvest's volume numbers (volume_size_used) for volumes that hold LUNs"
	}
	rules := s.checkIgnores()
	x, _ := s.triageNow()
	for _, fd := range naVolCheckRows(f) {
		row.Findings++
		switch st := x.state(findingKey(fd.Check, fd.Object), findingObjects(fd), now); {
		case ignoredBy(rules, fd) != nil:
			row.Ignored++
		case st.Muted():
			row.Muted++
		default:
			row.Open++
			if st.Acked() {
				row.Acked++
			}
		}
	}
	out.Checks = append(out.Checks, row)
	out.Open += row.Open
	out.Ignored += row.Ignored
	out.Muted += row.Muted
	out.Acked += row.Acked
	switch {
	case !row.Ran:
		out.NotRun++
	case row.Open > 0:
		out.Failing++
	default:
		out.Passing++
	}
	return &out
}

func (s *Server) naVolFindings(r *http.Request, t *topology.Snapshot) (any, error) {
	rows := s.filterFindings(r, naVolCheckRows(s.naVolFillFor(t)))
	p := page(r)
	total := len(rows)
	lo := min(p.Offset, total)
	hi := min(lo+p.Limit, total)
	return list(rows[lo:hi], total), nil
}

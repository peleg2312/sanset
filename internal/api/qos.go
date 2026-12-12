package api

// QoS page (docs/qos.md): every I/O limit set anywhere on the SAN, in one
// list, with how close each runs to it and which VMs sit behind it, per
// vCenter and per storage system. Read only: limits come from what the
// collectors already read.
//
//   - NetApp: fixed and adaptive QoS policy groups (Harvest qos_workload_labels,
//     qos_policy_fixed_*, qos_policy_adaptive_labels); use = the volumes'
//     IOPS and MB/s; held back = ONTAP's throttle delay center.
//   - PowerMax: storage group host I/O limits (Unisphere) and the % of time
//     over them; service levels as a side table.
//   - PowerFlex: per-SDC volume limits (mappedSdcInfo limitIops / limitBwInMbps).
//   - VAST: the QoS policy on a view.
//   - VMware: virtual disk IOPS limits (vCenter storageIOAllocation.limit).
//
// The demo's fake metrics answer raw series and ignore aggregation, so every
// query asks for one metric and the sums and maxima are done here.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// QoSRow is one limit.
type QoSRow struct {
	ID          string            // stable key: platform|system|object
	Platform    string            // ontap | powermax | powerflex | vast | vmware
	System      string            // NetApp cluster, PowerMax array, PowerFlex system, VAST cluster, vCenter
	Site        string            `json:",omitempty"`
	Kind        string            // what the limit sits on, in words: "QoS policy", "Storage group", "Volume for one host", "View", "VM disk"
	Object      string            // the name of what it sits on
	Href        string            `json:",omitempty"` // the object's page
	Policy      string            `json:",omitempty"` // policy group, QoS policy, service level
	Members     []QoSMember       `json:",omitempty"` // volumes under a NetApp policy, the host of a PowerFlex limit
	MoreMembers int               `json:",omitempty"`
	Shared      bool              `json:",omitempty"` // one limit for all members together (NetApp shared policy)
	Adaptive    string            `json:",omitempty"` // NetApp adaptive: "6,144 IOPS/TB of used space"
	PerTB       bool              `json:",omitempty"` // the limit is per TB and SANset could not size it
	MaxIOPS     float64           `json:",omitempty"`
	MaxMBs      float64           `json:",omitempty"`
	MinIOPS     float64           `json:",omitempty"` // a floor (NetApp min, adaptive absolute min)
	IOPS        float64           // now, 15-minute average (-1 not read)
	MBs         float64           // now (-1 not read)
	PeakIOPS    float64           // highest in 24 h (-1 not read)
	Use         float64           // now / limit on the tighter axis (-1 not known)
	PeakUse     float64           // 24 h peak / limit (-1 not known)
	Held        float64           // PowerMax: % of time over the limit; NetApp: throttle delay ms; -1 not read
	HeldUnit    string            `json:",omitempty"` // "%" | "ms"
	State       string            // held | near | room | idle | unread
	Why         string            // one line on the state
	VMs         int               // VMs behind it
	VCs         []string          // vCenters of those VMs
	TopVMs      []QoSVM           `json:",omitempty"` // up to 5, for the row
	Note        string            `json:",omitempty"`
	vmKeys      map[string]bool   // vc/vm, for the per-vCenter roll-up and the double-limit check
	keys        map[string]string // labels to look the numbers up
}

// QoSMember is one thing under a limit (a NetApp volume, a PowerFlex host).
type QoSMember struct {
	Name string
	Href string `json:",omitempty"`
}

// QoSVM is a VM behind a limit.
type QoSVM struct{ VC, Name string }

// QoSVC is one vCenter's view of the limits its VMs sit behind.
type QoSVC struct {
	VC, Site       string
	VMs            int            // VMs in the vCenter
	Behind         int            // VMs behind at least one limit
	DiskLimits     int            // VM disks with an IOPS limit in this vCenter
	Held, Near     int            // limits holding this vCenter's VMs back now, or close to it
	HeldVMs        int            // VMs behind a limit that is holding back now
	Twice          int            // VMs limited both in vCenter and on the array
	Limits         int            // limits that touch the vCenter
	ByPlatform     map[string]int // limits by platform
	DiskLimitsRead bool           // a direct vCenter source reported (a 0 is a real 0)
}

// QoSSystem is one storage system's limits.
type QoSSystem struct {
	Platform, System, Site string
	Limits, Held, Near     int
	VMs                    int
	Read                   bool // limits are read on this system
}

// QoSLevel is how many PowerMax storage groups run on a service level.
type QoSLevel struct {
	Array, Level string
	Site         string `json:",omitempty"` // the array's site (filters by ?site=)
	Groups       int
	Limited      int // of them, with a host I/O limit too
}

// QoSCheck is one finding, worst first.
type QoSCheck struct {
	Tone   string // crit | warn | info | ok
	Title  string
	Detail string
	Filter map[string]string `json:",omitempty"` // the list filter that shows the rows
	Count  int
}

// QoSGap is something this page cannot see.
type QoSGap struct{ Platform, What, Detail string }

// QoSCounts are the headline numbers (after filters).
type QoSCounts struct {
	Limits, Held, Near, Room, Idle, Unread int
	VMsBehind, VMsHeld, Twice              int
}

// QoSResp is GET /api/qos.
type QoSResp struct {
	Rows      []QoSRow
	Total     int // rows matching, before the page cut
	Counts    QoSCounts
	VCenters  []QoSVC
	Systems   []QoSSystem
	Levels    []QoSLevel
	Checks    []QoSCheck
	Gaps      []QoSGap
	Platforms []string            // platforms with at least one limit or source
	Facets    map[string][]string // values for the filters: vc, system, platform
	Errors    []string
}

// qosAll is the whole computed set, cached for 5 minutes per snapshot.
type qosAll struct {
	rows     []QoSRow
	vcs      []QoSVC
	systems  []QoSSystem
	levels   []QoSLevel
	gaps     []QoSGap
	twice    map[string]bool // vc/vm limited in vCenter and on the array
	errs     []string
	vcSite   map[string]string
	platform map[string]bool
}

func (s *Server) qosRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/qos", s.snap(s.qos))
}

// qos answers the list, filtered: vc, system, platform, state, q (name contains), site, limit.
func (s *Server) qos(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
	}
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	all, err := s.qosLimits()
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	return all.answer(site, q.Get("vc"), q.Get("system"), q.Get("platform"), q.Get("state"), strings.ToLower(strings.TrimSpace(q.Get("q"))), atoiDef(q.Get("limit"), 300)), nil
}

// qosLimits is every limit in place, loaded on its own snapshot so the answer
// outlives the request (and the snapshot) that asked first: refreshed in the
// background every 5 minutes, never waited on once loaded.
func (s *Server) qosLimits() (*qosAll, error) {
	return s.qosC.getTTL("all", 5*time.Minute, func() (*qosAll, error) {
		ref, err := s.Snaps.Acquire()
		if err != nil {
			return nil, err
		}
		defer ref.Release()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return s.loadQoS(ctx, ref.Snap), nil
	})
}

func atoiDef(s string, d int) int {
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil || n <= 0 {
		return d
	}
	return n
}

// answer filters the set and rolls the counts up for what is left.
func (a *qosAll) answer(site, vc, system, platform, state, text string, limit int) *QoSResp {
	out := &QoSResp{Rows: []QoSRow{}, VCenters: []QoSVC{}, Systems: []QoSSystem{}, Levels: []QoSLevel{}, Checks: []QoSCheck{}, Gaps: a.gaps, Errors: a.errs,
		Facets: map[string][]string{}}
	if out.Gaps == nil {
		out.Gaps = []QoSGap{}
	}
	if out.Errors == nil {
		out.Errors = []string{}
	}
	inSite := func(r *QoSRow) bool {
		if site == "" || r.Site == site {
			return true
		}
		for _, v := range r.VCs {
			if a.vcSite[v] == site {
				return true
			}
		}
		return false
	}
	facet := map[string]map[string]bool{"vc": {}, "system": {}, "platform": {}}
	var keep []QoSRow
	for i := range a.rows {
		r := &a.rows[i]
		if !inSite(r) {
			continue
		}
		okVC := vc == "" || slices.Contains(r.VCs, vc)
		okSys := system == "" || r.System == system
		okPl := platform == "" || r.Platform == platform
		// Each filter's options come from the rows the other filters keep (cascading).
		if okSys && okPl {
			for _, v := range r.VCs {
				facet["vc"][v] = true
			}
		}
		if okVC && okPl {
			facet["system"][r.Platform+"|"+r.System] = true
		}
		if okVC && okSys {
			facet["platform"][r.Platform] = true
		}
		if !okVC || !okSys || !okPl {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(r.Object+" "+r.Policy+" "+r.System+" "+memberText(r)+" "+vmText(r)), text) {
			continue
		}
		keep = append(keep, *r)
	}
	for k, m := range facet {
		l := make([]string, 0, len(m))
		for v := range m {
			l = append(l, v)
		}
		sort.Strings(l)
		out.Facets[k] = l
	}
	// Counts over the filtered rows, before the state filter (the state chips show them).
	behind, held := map[string]bool{}, map[string]bool{}
	for _, r := range keep {
		out.Counts.Limits++
		switch r.State {
		case "held":
			out.Counts.Held++
		case "near":
			out.Counts.Near++
		case "room":
			out.Counts.Room++
		case "idle":
			out.Counts.Idle++
		case "unread":
			out.Counts.Unread++
		}
		for k := range r.vmKeys {
			if vc != "" && !strings.HasPrefix(k, vc+"/") {
				continue
			}
			behind[k] = true
			if r.State == "held" {
				held[k] = true
			}
		}
	}
	out.Counts.VMsBehind, out.Counts.VMsHeld = len(behind), len(held)
	for k := range a.twice {
		if behind[k] {
			out.Counts.Twice++
		}
	}
	for _, r := range keep {
		if state == "" || r.State == state || state == "busy" && (r.State == "held" || r.State == "near") ||
			state == "shared" && r.Shared && len(r.Members)+r.MoreMembers > 1 || state == "twice" && r.twice(a.twice) || state == "unused" && r.unused() {
			out.Rows = append(out.Rows, r)
		}
	}
	out.Total = len(out.Rows)
	if len(out.Rows) > limit {
		out.Rows = out.Rows[:limit]
	}
	for _, v := range a.vcs {
		if (site == "" || v.Site == site) && (vc == "" || v.VC == vc) {
			out.VCenters = append(out.VCenters, v)
		}
	}
	for _, x := range a.systems {
		if (site == "" || x.Site == site) && (system == "" || x.System == system) && (platform == "" || x.Platform == platform) {
			out.Systems = append(out.Systems, x)
		}
	}
	for _, l := range a.levels {
		if (site == "" || l.Site == site) && (system == "" || l.Array == system) {
			out.Levels = append(out.Levels, l)
		}
	}
	for p := range a.platform {
		out.Platforms = append(out.Platforms, p)
	}
	sort.Strings(out.Platforms)
	out.Checks = qosChecks(keep, a.twice)
	return out
}

func memberText(r *QoSRow) string {
	var b strings.Builder
	for _, m := range r.Members {
		b.WriteString(m.Name + " ")
	}
	return b.String()
}

func vmText(r *QoSRow) string {
	var b strings.Builder
	for _, v := range r.TopVMs {
		b.WriteString(v.Name + " ")
	}
	return b.String()
}

func (r *QoSRow) twice(t map[string]bool) bool {
	for k := range r.vmKeys {
		if t[k] {
			return true
		}
	}
	return false
}

// unused: a limit whose day peak stays under a tenth of it (it protects nothing today).
func (r *QoSRow) unused() bool { return r.PeakUse >= 0 && r.PeakUse < 0.1 && r.State != "unread" }

// qosChecks are the findings over the rows, worst first.
func qosChecks(rows []QoSRow, twice map[string]bool) []QoSCheck {
	var heldN, heldVMDisk, near, shared, unused, unread, twiceN int
	heldVMs := map[string]bool{}
	for i := range rows {
		r := &rows[i]
		switch r.State {
		case "held":
			heldN++
			if r.Platform == "vmware" {
				heldVMDisk++
			}
			for k := range r.vmKeys {
				heldVMs[k] = true
			}
		case "near":
			near++
		case "unread":
			unread++
		}
		if r.Shared && len(r.Members)+r.MoreMembers > 1 {
			shared++
		}
		if r.unused() {
			unused++
		}
		if r.twice(twice) {
			twiceN++
		}
	}
	var out []QoSCheck
	pl := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	if heldN > 0 {
		out = append(out, QoSCheck{Tone: "crit", Count: heldN, Filter: map[string]string{"state": "held"},
			Title:  fmt.Sprintf("%d %s holding I/O back now", heldN, pl(heldN, "limit is", "limits are")),
			Detail: fmt.Sprintf("%d VMs wait on purpose: the array or ESXi delays their I/O to keep them under the limit. Raise the limit if the load is expected, or find what drives it.", len(heldVMs))})
	}
	if heldVMDisk > 0 {
		out = append(out, QoSCheck{Tone: "warn", Count: heldVMDisk, Filter: map[string]string{"platform": "vmware", "state": "held"},
			Title:  fmt.Sprintf("%d VM %s at their vCenter IOPS limit", heldVMDisk, pl(heldVMDisk, "disk runs", "disks run")),
			Detail: "ESXi holds these back before the I/O reaches the SAN, so the array looks fine while the VM is slow. The limit is in the VM's disk settings (Edit settings > Hard disk > Limit - IOPs)."})
	}
	if twiceN > 0 {
		out = append(out, QoSCheck{Tone: "warn", Count: twiceN, Filter: map[string]string{"state": "twice"},
			Title:  fmt.Sprintf("%d %s VMs limited twice", twiceN, pl(twiceN, "limit has", "limits have")),
			Detail: "These VMs have an IOPS limit on their disk in vCenter and another on the array. The lower one wins and the other only confuses: keep one."})
	}
	if near > 0 {
		out = append(out, QoSCheck{Tone: "warn", Count: near, Filter: map[string]string{"state": "near"},
			Title:  fmt.Sprintf("%d %s close to the limit", near, pl(near, "limit runs", "limits run")),
			Detail: "Above 80% of the limit now: a little more load and the array starts holding I/O back."})
	}
	if shared > 0 {
		out = append(out, QoSCheck{Tone: "info", Count: shared, Filter: map[string]string{"state": "shared"},
			Title:  fmt.Sprintf("%d shared NetApp %s split one limit across several volumes", shared, pl(shared, "policy", "policies")),
			Detail: "A shared policy group's max is for all its volumes together: one busy volume uses up the others' room. A non-shared policy (is-shared false) or an adaptive policy gives each its own."})
	}
	if unread > 0 {
		out = append(out, QoSCheck{Tone: "info", Count: unread, Filter: map[string]string{"state": "unread"},
			Title:  fmt.Sprintf("%d %s over a limit SANset cannot read", unread, pl(unread, "group is", "groups are")),
			Detail: "Unisphere reports time over the host I/O limit but not its value. Unisphere > Storage Groups shows it."})
	}
	if unused > 0 {
		out = append(out, QoSCheck{Tone: "info", Count: unused, Filter: map[string]string{"state": "unused"},
			Title:  fmt.Sprintf("%d %s never reached a tenth of the limit in 24 h", unused, pl(unused, "limit", "limits")),
			Detail: "They protect nothing today. Fine for a guard rail; check them if they were meant to cap a noisy workload."})
	}
	if len(out) == 0 && len(rows) > 0 {
		out = append(out, QoSCheck{Tone: "ok", Title: "No limit is holding I/O back", Detail: "Every limit has room now."})
	}
	return out
}

// ---- loading ----

// qvec is one instant query as rows of labels and value.
type qvecRow struct {
	L map[string]string
	V float64
}

func (s *Server) qvec(ctx context.Context, q string) []qvecRow {
	now := evalAt(ctx)
	ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
	if err != nil {
		return nil
	}
	out := make([]qvecRow, 0, len(ser))
	for _, x := range ser {
		if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) && !math.IsInf(x.Points[n-1][1], 0) {
			out = append(out, qvecRow{x.Labels, x.Points[n-1][1]})
		}
	}
	return out
}

// sumBy adds the rows up per key ("" keys dropped).
func sumBy(rows []qvecRow, key func(map[string]string) string) map[string]float64 {
	out := map[string]float64{}
	for _, r := range rows {
		if k := key(r.L); k != "" {
			out[k] += r.V
		}
	}
	return out
}

// maxBy keeps the highest per key.
func maxBy(rows []qvecRow, key func(map[string]string) string) map[string]float64 {
	out := map[string]float64{}
	for _, r := range rows {
		if k := key(r.L); k != "" {
			if v, ok := out[k]; !ok || r.V > v {
				out[k] = r.V
			}
		}
	}
	return out
}

func qlk(names ...string) func(map[string]string) string {
	return func(l map[string]string) string {
		parts := make([]string, len(names))
		for i, n := range names {
			v := l[n]
			if n == "svm" && v == "" {
				v = l["vserver"]
			}
			if v == "" && n != "svm" {
				return ""
			}
			parts[i] = v
		}
		return strings.Join(parts, "|")
	}
}

func (s *Server) loadQoS(ctx context.Context, t *topology.Snapshot) *qosAll {
	a := &qosAll{platform: map[string]bool{}, twice: map[string]bool{}}
	th := lim()
	var mu sync.Mutex
	add := func(rows []QoSRow, gaps []QoSGap) {
		mu.Lock()
		defer mu.Unlock()
		a.rows = append(a.rows, rows...)
		a.gaps = append(a.gaps, gaps...)
	}
	var levels []QoSLevel
	parallel(
		func() { add(s.qosNetApp(ctx, t)) },
		func() {
			r, g, l := s.qosPowerMax(ctx, t, th.IOLimitWarn)
			add(r, g)
			mu.Lock()
			levels = l
			mu.Unlock()
		},
		func() { add(s.qosPowerFlex(ctx, t)) },
		func() { add(s.qosVAST(ctx, t)) },
		func() { add(s.qosVMware(ctx, t)) },
	)
	a.levels = levels
	// Sites, states, VM roll-ups.
	sites := map[string]string{}
	for _, k := range []string{topology.SiteONTAP, topology.SiteArray, topology.SitePFlex} {
		for n, st := range t.SiteMap(ctx, k) {
			sites[n] = st
		}
	}
	a.vcSite = t.SiteMap(ctx, topology.SiteVCenter)
	for i := range a.levels {
		a.levels[i].Site = sites[a.levels[i].Array]
	}
	vmDisk, arrayVM := map[string]bool{}, map[string]bool{}
	for i := range a.rows {
		r := &a.rows[i]
		a.platform[r.Platform] = true
		if r.Platform == "vmware" {
			r.Site = a.vcSite[r.System]
		} else {
			r.Site = sites[r.System]
		}
		qosState(r, th.IOLimitWarn)
		r.VMs = len(r.vmKeys)
		vcs := map[string]bool{}
		var top []string
		for k := range r.vmKeys {
			vc, _, _ := strings.Cut(k, "/")
			vcs[vc] = true
			top = append(top, k)
			if r.Platform == "vmware" {
				vmDisk[k] = true
			} else {
				arrayVM[k] = true
			}
		}
		r.VCs = qosSet(vcs)
		sort.Strings(top)
		for _, k := range top[:min(5, len(top))] {
			vc, vm, _ := strings.Cut(k, "/")
			r.TopVMs = append(r.TopVMs, QoSVM{VC: vc, Name: vm})
		}
		r.ID = r.Platform + "|" + r.System + "|" + r.Kind + "|" + r.Object + "|" + r.Policy
		if r.Platform == "powerflex" && len(r.Members) == 1 {
			r.ID += "|" + r.Members[0].Name // one row per volume and host: the same volume has a limit per host
		}
	}
	for k := range vmDisk {
		if arrayVM[k] {
			a.twice[k] = true
		}
	}
	// Worst first: held (by how hard), near, then by use.
	rank := map[string]int{"held": 0, "near": 1, "unread": 2, "room": 3, "idle": 4}
	sort.SliceStable(a.rows, func(i, j int) bool {
		x, y := &a.rows[i], &a.rows[j]
		if rank[x.State] != rank[y.State] {
			return rank[x.State] < rank[y.State]
		}
		if x.Use != y.Use {
			return x.Use > y.Use
		}
		if x.VMs != y.VMs {
			return x.VMs > y.VMs
		}
		return x.ID < y.ID
	})
	a.vcs = s.qosVCenters(ctx, t, a)
	a.systems = qosSystems(a, sites)
	return a
}

func qosSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// qosState sets State and Why from use and the held-back numbers.
func qosState(r *QoSRow, limWarn float64) {
	use := -1.0
	for _, p := range [][2]float64{{r.IOPS, r.MaxIOPS}, {r.MBs, r.MaxMBs}} {
		if p[0] >= 0 && p[1] > 0 {
			use = math.Max(use, p[0]/p[1])
		}
	}
	peak := -1.0
	if r.PeakIOPS >= 0 && r.MaxIOPS > 0 {
		peak = r.PeakIOPS / r.MaxIOPS
	}
	r.Use, r.PeakUse = use, peak
	heldHard := r.HeldUnit == "%" && r.Held >= limWarn || r.HeldUnit == "ms" && r.Held >= 0.5
	switch {
	case heldHard:
		r.State = "held"
		if r.HeldUnit == "%" {
			r.Why = fmt.Sprintf("Over its limit %.0f%% of the time: the array delays its I/O on purpose.", r.Held)
		} else {
			r.Why = fmt.Sprintf("Each I/O waits %.1f ms in QoS: ONTAP holds it back to keep it under the max.", r.Held)
		}
	case r.MaxIOPS <= 0 && r.MaxMBs <= 0 && !r.PerTB && r.Adaptive == "":
		r.State = "unread"
		r.Why = "The limit's value is not read."
		if r.Held > 0 && r.HeldUnit == "%" {
			r.Why = fmt.Sprintf("Over a limit %.0f%% of the time; the limit's value is not read.", r.Held)
		}
	case use >= 0.95:
		r.State = "held"
		r.Why = fmt.Sprintf("At %s of its limit: anything more is held back.", pctTxt(use))
	case use >= 0.8:
		r.State = "near"
		r.Why = fmt.Sprintf("At %s of its limit.", pctTxt(use))
	case r.IOPS >= 0 && r.IOPS < 1 && (r.PeakIOPS < 1):
		r.State = "idle"
		r.Why = "No I/O in 24 h."
	case use < 0:
		r.State = "room"
		r.Why = "Use against the limit is not known."
		if r.PerTB {
			r.Why = "The limit is per TB of space; SANset does not size it."
		}
	default:
		r.State = "room"
		r.Why = fmt.Sprintf("At %s of its limit", pctTxt(use))
		if peak >= 0 {
			r.Why += fmt.Sprintf(", %s at the day's peak", pctTxt(peak))
		}
		r.Why += "."
	}
}

func pctTxt(x float64) string {
	if x < 0.01 && x > 0 {
		return "under 1%"
	}
	return fmt.Sprintf("%.0f%%", 100*x)
}

// lunVMs gives the VMs (vc/vm) on each LUN id, for the LUN ids the query returns
// in column lun_id with the object key in column k.
func lunVMsBy(ctx context.Context, t *topology.Snapshot, objQ string, args ...any) map[string]map[string]bool {
	rows, err := t.Rows(ctx, `
WITH o AS (`+objQ+`),
 lv AS (
  SELECT o.k AS k, vd.vm_id AS vm FROM o JOIN luns l ON l.id = o.lun_id JOIN ds_devices dd ON dd.naa = l.naa JOIN vm_datastores vd ON vd.ds_id = dd.ds_id
  UNION
  SELECT o.k, r.vm_id FROM o JOIN vm_rdms r ON r.lun_id = o.lun_id)
SELECT lv.k AS k, c.name AS vc, v.name AS vm FROM lv JOIN vms v ON v.id = lv.vm JOIN vcenters c ON c.id = v.vc_id`, args...)
	out := map[string]map[string]bool{}
	if err != nil {
		return out
	}
	for _, r := range rows {
		k := rowStr(r, "k")
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		out[k][rowStr(r, "vc")+"/"+rowStr(r, "vm")] = true
	}
	return out
}

// ---- NetApp ----

type naPolicyLim struct {
	maxIOPS, maxMBs, minIOPS float64
	shared                   bool
	adaptive                 string  // text for adaptive policies
	peakPerTB                float64 // adaptive peak IOPS per TB
	allocUsed                bool    // adaptive on used space (else allocated)
}

func (s *Server) qosNetApp(ctx context.Context, t *topology.Snapshot) ([]QoSRow, []QoSGap) {
	wl := s.qvec(ctx, "last_over_time(qos_workload_labels[2h])")
	vols := s.qvec(ctx, "last_over_time(volume_labels[3h])")
	if len(wl) == 0 {
		if len(vols) > 0 {
			return nil, []QoSGap{{Platform: "ontap", What: "NetApp QoS policies", Detail: "Harvest sends volumes but no QoS workloads (qos_workload_labels). Turn on Harvest's Workload and QosPolicyFixed templates to see policies here."}}
		}
		return nil, nil
	}
	// Policies: limits by cluster|policy.
	pols := map[string]*naPolicyLim{}
	pol := func(l map[string]string) *naPolicyLim {
		k := l["cluster"] + "|" + l["policy_group"]
		p := pols[k]
		if p == nil {
			p = &naPolicyLim{shared: true} // ONTAP's default for a fixed policy is shared
			pols[k] = p
		}
		return p
	}
	for _, r := range s.qvec(ctx, "last_over_time(qos_policy_fixed_labels[2h])") {
		if r.L["policy_group"] == "" {
			continue
		}
		p := pol(r.L)
		p.maxIOPS, p.maxMBs = parseThroughput(r.L["max_throughput"])
		p.minIOPS, _ = parseThroughput(r.L["min_throughput"])
		for _, k := range []string{"capacity_shared", "is_shared"} {
			if v := strings.ToLower(r.L[k]); v != "" {
				p.shared = v == "true"
			}
		}
	}
	for metric, set := range map[string]func(*naPolicyLim, float64){
		"qos_policy_fixed_max_throughput_iops": func(p *naPolicyLim, v float64) { p.maxIOPS = v },
		"qos_policy_fixed_max_throughput_mbps": func(p *naPolicyLim, v float64) { p.maxMBs = v },
		"qos_policy_fixed_min_throughput_iops": func(p *naPolicyLim, v float64) { p.minIOPS = v },
	} {
		for _, r := range s.qvec(ctx, "last_over_time("+metric+"[2h])") {
			if r.L["policy_group"] != "" && r.V > 0 {
				set(pol(r.L), r.V)
			}
		}
	}
	for _, r := range s.qvec(ctx, "last_over_time(qos_policy_adaptive_labels[2h])") {
		if r.L["policy_group"] == "" {
			continue
		}
		p := pol(r.L)
		p.shared = false // adaptive policies are per workload
		peak, _ := parseThroughput(strings.ReplaceAll(r.L["peak_iops"], "/TB", ""))
		exp, _ := parseThroughput(strings.ReplaceAll(r.L["expected_iops"], "/TB", ""))
		p.minIOPS, _ = parseThroughput(r.L["absolute_min_iops"])
		p.peakPerTB = peak
		p.allocUsed = strings.Contains(strings.ToLower(r.L["peak_iops_allocation"]), "used")
		space := "allocated space"
		if p.allocUsed {
			space = "used space"
		}
		p.adaptive = fmt.Sprintf("adaptive: peak %s IOPS/TB, expected %s IOPS/TB of %s", humanNum(peak), humanNum(exp), space)
	}
	// Workloads: which volumes (and LUNs) each policy covers.
	type member struct{ cluster, svm, volume string }
	byPol := map[string][]member{}
	onLUN := map[string]bool{}
	seenM := map[string]bool{}
	for _, r := range wl {
		pg := r.L["policy_group"]
		if pg == "" || pg == "-" || pg == "none" || strings.HasPrefix(pg, "_") || strings.HasPrefix(pg, "User-Best-Effort") {
			continue
		}
		svm := orStr(r.L["svm"], r.L["vserver"])
		k := r.L["cluster"] + "|" + pg
		if r.L["lun"] != "" {
			onLUN[k] = true
		}
		mk := k + "|" + svm + "|" + r.L["volume"]
		if r.L["volume"] == "" || seenM[mk] {
			continue
		}
		seenM[mk] = true
		byPol[k] = append(byPol[k], member{r.L["cluster"], svm, r.L["volume"]})
	}
	// Numbers per volume.
	vk := qlk("cluster", "svm", "volume")
	iops := sumBy(s.qvec(ctx, "avg_over_time(volume_total_ops[15m])"), vk)
	peak := sumBy(s.qvec(ctx, "max_over_time(volume_total_ops[24h])"), vk)
	rd := sumBy(s.qvec(ctx, "avg_over_time(volume_read_data[15m])"), vk)
	wr := sumBy(s.qvec(ctx, "avg_over_time(volume_write_data[15m])"), vk)
	thr := maxBy(s.qvec(ctx, `avg_over_time(qos_detail_volume_resource_latency{resource=~"(?i)throttle"}[15m]) / 1000`), vk)
	if len(thr) == 0 {
		thr = maxBy(s.qvec(ctx, `avg_over_time(qos_detail_resource_latency{resource=~"(?i)throttle"}[15m]) / 1000`), vk)
	}
	// Volume sizes for adaptive policies.
	size := map[string]float64{}
	if rows, err := t.Rows(ctx, `SELECT cluster, svm, name, COALESCE(size_bytes,0) AS size FROM ontap_volumes`); err == nil {
		for _, r := range rows {
			size[rowStr(r, "cluster")+"|"+rowStr(r, "svm")+"|"+rowStr(r, "name")] = rowFloat(r, "size")
		}
	}
	vmsOf := lunVMsBy(ctx, t, `SELECT cluster || '|' || svm || '|' || volume AS k, lun_id FROM ontap_luns WHERE lun_id IS NOT NULL`)
	var out []QoSRow
	for k, ms := range byPol {
		cluster, pg, _ := strings.Cut(k, "|")
		p := pols[k]
		if p == nil {
			p = &naPolicyLim{shared: true}
		}
		r := QoSRow{Platform: "ontap", System: cluster, Kind: "QoS policy", Policy: pg, Shared: p.shared && p.adaptive == "",
			MaxIOPS: p.maxIOPS, MaxMBs: p.maxMBs, MinIOPS: p.minIOPS, Adaptive: p.adaptive, HeldUnit: "ms", Held: -1, vmKeys: map[string]bool{}}
		if onLUN[k] {
			r.Note = "Set on LUNs inside these volumes; the numbers are the volumes'."
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i].volume < ms[j].volume })
		var sumOps, sumMBs, sumPeak, maxUse float64
		have := false
		maxUse = -1
		for _, m := range ms {
			key := m.cluster + "|" + m.svm + "|" + m.volume
			o, ok := iops[key]
			if ok {
				have = true
			}
			mb := (rd[key] + wr[key]) / 1048576
			sumOps += o
			sumMBs += mb
			sumPeak += peak[key]
			if v, ok := thr[key]; ok {
				r.Held = math.Max(r.Held, v)
			}
			// Adaptive or non-shared: each volume has its own limit; the row shows the tightest.
			lim := p.maxIOPS
			if p.peakPerTB > 0 {
				lim = math.Max(p.peakPerTB*size[key]/1e12, p.minIOPS)
			}
			if !r.Shared && lim > 0 && ok {
				maxUse = math.Max(maxUse, o/lim)
			}
			for v := range vmsOf[key] {
				r.vmKeys[v] = true
			}
			if len(r.Members) < 8 {
				r.Members = append(r.Members, QoSMember{Name: m.svm + "/" + m.volume, Href: objHref("netapp-volume", "cluster", m.cluster, "svm", m.svm, "volume", m.volume)})
			} else {
				r.MoreMembers++
			}
		}
		if len(ms) == 1 {
			r.Object = ms[0].volume
			r.Href = r.Members[0].Href
		} else {
			r.Object = fmt.Sprintf("%d volumes", len(ms))
		}
		r.IOPS, r.MBs, r.PeakIOPS = -1, -1, -1
		if have {
			r.IOPS, r.MBs, r.PeakIOPS = sumOps, sumMBs, sumPeak
		}
		if p.peakPerTB > 0 && len(ms) == 1 {
			key := ms[0].cluster + "|" + ms[0].svm + "|" + ms[0].volume
			if sz := size[key]; sz > 0 {
				r.MaxIOPS = math.Max(p.peakPerTB*sz/1e12, p.minIOPS)
			} else {
				r.PerTB = true
			}
		} else if p.peakPerTB > 0 {
			r.PerTB = true // one limit per volume: the row's use is the tightest volume
		}
		if !r.Shared && len(ms) > 1 && maxUse >= 0 {
			// Each volume has its own copy of the limit: compare the busiest with it.
			r.Note = strings.TrimSpace(r.Note + " Not shared: each volume gets the full limit; use is the busiest volume's.")
			if r.MaxIOPS > 0 {
				r.IOPS = maxUse * r.MaxIOPS
			}
		}
		out = append(out, r)
	}
	var gaps []QoSGap
	if len(pols) == 0 && len(out) > 0 {
		gaps = append(gaps, QoSGap{Platform: "ontap", What: "NetApp QoS limits", Detail: "Harvest names each volume's policy group but sends no limits: add the QosPolicyFixed (and QosPolicyAdaptive) templates."})
	}
	return out, gaps
}

// ---- PowerMax ----

func (s *Server) qosPowerMax(ctx context.Context, t *topology.Snapshot, limWarn float64) ([]QoSRow, []QoSGap, []QoSLevel) {
	limI := maxBy(s.qvec(ctx, "last_over_time(sanset_powermax_sg_host_io_limit_iops[3h])"), qlk("array", "sg"))
	limM := maxBy(s.qvec(ctx, "last_over_time(sanset_powermax_sg_host_io_limit_mbs[3h])"), qlk("array", "sg"))
	gk := qlk("array", "id")
	over := maxBy(s.qvec(ctx, "avg_over_time(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded[15m])"), gk)
	slo := s.qvec(ctx, "last_over_time(sanset_powermax_storage_group_slo_info[3h])")
	if len(limI)+len(limM)+len(over)+len(slo) == 0 {
		return nil, nil, nil
	}
	ios := maxBy(s.qvec(ctx, "avg_over_time(sanset_powermax_storage_group_host_ios[15m])"), gk)
	mbs := maxBy(s.qvec(ctx, "avg_over_time(sanset_powermax_storage_group_host_mbs[15m])"), gk)
	peak := maxBy(s.qvec(ctx, "max_over_time(sanset_powermax_storage_group_host_ios[24h])"), gk)
	level := map[string]string{}
	for _, r := range slo {
		if k := gk(r.L); k != "" {
			level[k] = orStr(r.L["slo"], r.L["service_level"])
		}
	}
	groups := map[string]bool{}
	for k := range limI {
		groups[k] = true
	}
	for k := range limM {
		groups[k] = true
	}
	for k, v := range over {
		if v > 0 {
			groups[k] = true
		}
	}
	vmsOf := lunVMsBy(ctx, t, `SELECT v.array || '|' || s.sg AS k, v.lun_id FROM pmax_vol_sgs s JOIN pmax_volumes v ON v.id = s.volume WHERE v.lun_id IS NOT NULL`)
	var out []QoSRow
	for k := range groups {
		arr, sg, _ := strings.Cut(k, "|")
		r := QoSRow{Platform: "powermax", System: arr, Kind: "Storage group", Object: sg, Policy: level[k],
			Href: objHref("pmax-sg", "array", arr, "sg", sg), MaxIOPS: limI[k], MaxMBs: limM[k], HeldUnit: "%", Held: -1,
			IOPS: -1, MBs: -1, PeakIOPS: -1, vmKeys: vmsOf[k]}
		if r.vmKeys == nil {
			r.vmKeys = map[string]bool{}
		}
		if v, ok := over[k]; ok {
			r.Held = v
		}
		if v, ok := ios[k]; ok {
			r.IOPS = v
		}
		if v, ok := mbs[k]; ok {
			r.MBs = v
		}
		if v, ok := peak[k]; ok {
			r.PeakIOPS = v
		}
		if r.Policy != "" {
			r.Note = "Service level " + r.Policy
		}
		out = append(out, r)
	}
	// Service levels per array.
	lv := map[string]*QoSLevel{}
	for k, l := range level {
		if l == "" {
			continue
		}
		arr, _, _ := strings.Cut(k, "|")
		x := lv[arr+"|"+l]
		if x == nil {
			x = &QoSLevel{Array: arr, Level: l}
			lv[arr+"|"+l] = x
		}
		x.Groups++
		if limI[k] > 0 || limM[k] > 0 {
			x.Limited++
		}
	}
	levels := make([]QoSLevel, 0, len(lv))
	for _, x := range lv {
		levels = append(levels, *x)
	}
	sort.Slice(levels, func(i, j int) bool {
		if levels[i].Array != levels[j].Array {
			return levels[i].Array < levels[j].Array
		}
		return levels[i].Groups > levels[j].Groups
	})
	var gaps []QoSGap
	if len(limI)+len(limM) == 0 && len(over) > 0 {
		gaps = append(gaps, QoSGap{Platform: "powermax", What: "PowerMax host I/O limit values", Detail: "Unisphere gives the time over each limit but not the limit itself on this release; groups over a limit show without its value."})
	}
	return out, gaps, levels
}

// ---- PowerFlex ----

func (s *Server) qosPowerFlex(ctx context.Context, t *topology.Snapshot) ([]QoSRow, []QoSGap) {
	key := qlk("system", "volume", "sdc")
	limI := maxBy(s.qvec(ctx, "last_over_time(sanset_powerflex_volume_sdc_limit_iops[3h])"), key)
	limM := maxBy(s.qvec(ctx, "last_over_time(sanset_powerflex_volume_sdc_limit_mbs[3h])"), key)
	counted := s.qvec(ctx, "last_over_time(sanset_powerflex_sdc_limits[3h])")
	if len(limI)+len(limM) == 0 {
		if len(counted) == 0 && t.HasTable(ctx, "pflex_volumes") {
			if rows, _ := t.Rows(ctx, `SELECT 1 FROM pflex_volumes LIMIT 1`); len(rows) > 0 {
				return nil, []QoSGap{{Platform: "powerflex", What: "PowerFlex volume limits", Detail: "Not reported yet: the PowerFlex collector sends them from this release on, after its next inventory."}}
			}
		}
		return nil, nil
	}
	vk := qlk("system", "volume")
	ri := sumBy(s.qvec(ctx, "avg_over_time(sanset_powerflex_volume_read_iops[15m])"), vk)
	wi := sumBy(s.qvec(ctx, "avg_over_time(sanset_powerflex_volume_write_iops[15m])"), vk)
	rb := sumBy(s.qvec(ctx, "avg_over_time(sanset_powerflex_volume_read_bytes_per_second[15m])"), vk)
	wb := sumBy(s.qvec(ctx, "avg_over_time(sanset_powerflex_volume_write_bytes_per_second[15m])"), vk)
	pr := sumBy(s.qvec(ctx, "max_over_time(sanset_powerflex_volume_read_iops[24h])"), vk)
	pw := sumBy(s.qvec(ctx, "max_over_time(sanset_powerflex_volume_write_iops[24h])"), vk)
	// The host behind each SDC, the SDC count per volume, and the VMs on the volume from that host.
	sdcHost := map[string][2]string{} // system|sdc name or id -> vc, host
	if rows, err := t.Rows(ctx, `SELECT x.system, x.name, x.sdc_id, COALESCE(h.name,'') AS host, COALESCE(c.name,'') AS vc FROM pflex_sdcs x
 LEFT JOIN hosts h ON h.id = x.host_id LEFT JOIN vcenters c ON c.id = h.vc_id`); err == nil {
		for _, r := range rows {
			v := [2]string{rowStr(r, "vc"), rowStr(r, "host")}
			sdcHost[rowStr(r, "system")+"|"+rowStr(r, "name")] = v
			sdcHost[rowStr(r, "system")+"|"+rowStr(r, "sdc_id")] = v
		}
	}
	nSDC := map[string]int64{}
	if rows, err := t.Rows(ctx, `SELECT system, name, sdc_count FROM pflex_volumes`); err == nil {
		for _, r := range rows {
			nSDC[rowStr(r, "system")+"|"+rowStr(r, "name")] = rowInt(r, "sdc_count")
		}
	}
	vmHost := map[string]map[string]string{} // system|volume -> vc/vm -> host
	if rows, err := t.Rows(ctx, `
WITH o AS (SELECT system || '|' || name AS k, lun_id FROM pflex_volumes WHERE lun_id IS NOT NULL),
 lv AS (
  SELECT o.k AS k, vd.vm_id AS vm FROM o JOIN luns l ON l.id = o.lun_id JOIN ds_devices dd ON dd.naa = l.naa JOIN vm_datastores vd ON vd.ds_id = dd.ds_id
  UNION
  SELECT o.k, r.vm_id FROM o JOIN vm_rdms r ON r.lun_id = o.lun_id)
SELECT lv.k AS k, c.name AS vc, v.name AS vm, v.host_name AS host FROM lv JOIN vms v ON v.id = lv.vm JOIN vcenters c ON c.id = v.vc_id`); err == nil {
		for _, r := range rows {
			k := rowStr(r, "k")
			if vmHost[k] == nil {
				vmHost[k] = map[string]string{}
			}
			vmHost[k][rowStr(r, "vc")+"/"+rowStr(r, "vm")] = rowStr(r, "host")
		}
	}
	keys := map[string]bool{}
	for k := range limI {
		keys[k] = true
	}
	for k := range limM {
		keys[k] = true
	}
	var out []QoSRow
	for k := range keys {
		parts := strings.SplitN(k, "|", 3)
		sys, vol, sdc := parts[0], parts[1], parts[2]
		vkey := sys + "|" + vol
		r := QoSRow{Platform: "powerflex", System: sys, Kind: "Volume for one host", Object: vol, Href: objHref("pflex-volume", "system", sys, "volume", vol),
			MaxIOPS: limI[k], MaxMBs: limM[k], Held: -1, IOPS: -1, MBs: -1, PeakIOPS: -1, vmKeys: map[string]bool{}}
		host := sdcHost[sys+"|"+sdc]
		name := sdc
		if host[1] != "" && host[1] != sdc {
			name = sdc + " (" + host[1] + ")"
		}
		r.Members = []QoSMember{{Name: name, Href: objHref("pflex-sdc", "system", sys, "sdc", sdc)}}
		if _, ok := ri[vkey]; ok {
			r.IOPS = ri[vkey] + wi[vkey]
			r.MBs = (rb[vkey] + wb[vkey]) / 1048576
			r.PeakIOPS = pr[vkey] + pw[vkey]
		}
		if n := nSDC[vkey]; n > 1 {
			r.Note = fmt.Sprintf("The limit is for this host; the numbers are the volume's from all %d hosts.", n)
		}
		for v, h := range vmHost[vkey] {
			if host[1] == "" || h == host[1] {
				r.vmKeys[v] = true
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// ---- VAST ----

func (s *Server) qosVAST(ctx context.Context, t *topology.Snapshot) ([]QoSRow, []QoSGap) {
	info := s.qvec(ctx, "last_over_time(sanset_vast_view_qos_info[3h])")
	if len(info) == 0 {
		if len(s.qvec(ctx, "last_over_time(sanset_vast_qos_policies[3h])")) == 0 && t.HasTable(ctx, "vast_views") {
			if rows, _ := t.Rows(ctx, `SELECT 1 FROM vast_views LIMIT 1`); len(rows) > 0 {
				return nil, []QoSGap{{Platform: "vast", What: "VAST QoS policies", Detail: "Not read yet: the VAST collector reads them with its next hourly inventory."}}
			}
		}
		return nil, nil
	}
	pk := qlk("cluster", "view", "dir")
	maxI := maxBy(s.qvec(ctx, "last_over_time(sanset_vast_view_qos_max_iops[3h])"), pk)
	maxM := maxBy(s.qvec(ctx, "last_over_time(sanset_vast_view_qos_max_mbs[3h])"), pk)
	vk := qlk("cluster", "view")
	ri := sumBy(s.qvec(ctx, "avg_over_time(sanset_vast_volume_read_iops[15m])"), vk)
	wi := sumBy(s.qvec(ctx, "avg_over_time(sanset_vast_volume_write_iops[15m])"), vk)
	rb := sumBy(s.qvec(ctx, "avg_over_time(sanset_vast_volume_read_bytes_per_second[15m])"), vk)
	wb := sumBy(s.qvec(ctx, "avg_over_time(sanset_vast_volume_write_bytes_per_second[15m])"), vk)
	pr := sumBy(s.qvec(ctx, "max_over_time(sanset_vast_volume_read_iops[24h])"), vk)
	pw := sumBy(s.qvec(ctx, "max_over_time(sanset_vast_volume_write_iops[24h])"), vk)
	var vmsOf map[string]map[string]bool
	if t.HasTable(ctx, "vast_volumes") {
		vmsOf = lunVMsBy(ctx, t, `SELECT cluster || '|' || COALESCE(view,'') AS k, lun_id FROM vast_volumes WHERE lun_id IS NOT NULL`)
	}
	lim := func(m map[string]float64, base string) float64 {
		if v := m[base+"|total"]; v > 0 {
			return v
		}
		return m[base+"|read"] + m[base+"|write"]
	}
	seen := map[string]bool{}
	var out []QoSRow
	for _, x := range info {
		c, v := x.L["cluster"], x.L["view"]
		base := c + "|" + v
		if c == "" || v == "" || seen[base] {
			continue
		}
		seen[base] = true
		r := QoSRow{Platform: "vast", System: c, Kind: "View", Object: v, Policy: x.L["policy"], Href: objHref("vast-view", "cluster", c, "view", v),
			MaxIOPS: lim(maxI, base), MaxMBs: lim(maxM, base), Held: -1, IOPS: -1, MBs: -1, PeakIOPS: -1, vmKeys: vmsOf[base]}
		if r.vmKeys == nil {
			r.vmKeys = map[string]bool{}
		}
		if strings.Contains(strings.ToLower(x.L["mode"]), "capacity") {
			r.PerTB = true
			r.Note = "Limits are per TB of " + strings.ReplaceAll(strings.ToLower(x.L["mode"]), "_", " ") + "."
			r.MaxIOPS, r.MaxMBs = 0, 0
		}
		if _, ok := ri[base]; ok {
			r.IOPS = ri[base] + wi[base]
			r.MBs = (rb[base] + wb[base]) / 1048576
			r.PeakIOPS = pr[base] + pw[base]
		}
		out = append(out, r)
	}
	return out, nil
}

// ---- VMware ----

func (s *Server) qosVMware(ctx context.Context, t *topology.Snapshot) ([]QoSRow, []QoSGap) {
	lims := s.qvec(ctx, "last_over_time(sanset_vm_disk_iops_limit[3h])")
	counted := s.qvec(ctx, "last_over_time(sanset_vm_disk_iops_limits[3h])")
	var gaps []QoSGap
	if len(counted) == 0 && len(lims) == 0 {
		gaps = append(gaps, QoSGap{Platform: "vmware", What: "VM disk IOPS limits", Detail: "Read only from a direct vCenter source (Settings > Sources). Aria and kuparashit do not give them."})
		return nil, gaps
	}
	dk := qlk("vc", "vm", "disk")
	vmk := qlk("vc", "vm")
	dr := sumBy(s.qvec(ctx, "avg_over_time(sanset_vm_disk_read_iops[15m])"), dk)
	dw := sumBy(s.qvec(ctx, "avg_over_time(sanset_vm_disk_write_iops[15m])"), dk)
	// A VM with one disk has no per-disk series: its VM numbers are the disk's.
	vr := maxBy(s.qvec(ctx, "avg_over_time(sanset_vm_read_iops[15m])"), vmk)
	vw := maxBy(s.qvec(ctx, "avg_over_time(sanset_vm_write_iops[15m])"), vmk)
	pr := maxBy(s.qvec(ctx, "max_over_time(sanset_vm_read_iops[24h])"), vmk)
	pw := maxBy(s.qvec(ctx, "max_over_time(sanset_vm_write_iops[24h])"), vmk)
	disks := map[string]int{}
	for _, x := range lims {
		disks[vmk(x.L)]++
	}
	seen := map[string]bool{}
	var out []QoSRow
	for _, x := range lims {
		vc, vm, disk := x.L["vc"], x.L["vm"], orStr(x.L["disk"], "disk")
		k := vc + "|" + vm + "|" + disk
		if vc == "" || vm == "" || seen[k] || x.V <= 0 {
			continue
		}
		seen[k] = true
		r := QoSRow{Platform: "vmware", System: vc, Kind: "VM disk", Object: vm + " " + disk, Href: objLinkVM(vc, vm), MaxIOPS: x.V,
			Held: -1, IOPS: -1, MBs: -1, PeakIOPS: -1, vmKeys: map[string]bool{vc + "/" + vm: true}}
		if ds := x.L["datastore"]; ds != "" {
			r.Members = []QoSMember{{Name: ds, Href: objHref("datastore", "vc", vc, "name", ds)}}
		} else if naa := x.L["naa"]; naa != "" {
			r.Members = []QoSMember{{Name: "RDM " + naa, Href: "/luns/" + naa}}
		}
		if v, ok := dr[k]; ok {
			r.IOPS = v + dw[k]
		} else if v, ok := vr[vc+"|"+vm]; ok {
			// One disk, or no per-disk numbers: the VM's are the disk's (an upper bound).
			r.IOPS = v + vw[vc+"|"+vm]
			if v, ok := pr[vc+"|"+vm]; ok {
				r.PeakIOPS = v + pw[vc+"|"+vm]
			}
			if disks[vc+"|"+vm] > 1 {
				r.Note = "The VM's IOPS (no per-disk numbers): this disk's share may be lower."
			}
		}
		out = append(out, r)
	}
	return out, gaps
}

func objLinkVM(vc, vm string) string {
	return "/vms/" + url.PathEscape(vc) + "/" + url.PathEscape(vm)
}

// ---- roll-ups ----

func (s *Server) qosVCenters(ctx context.Context, t *topology.Snapshot, a *qosAll) []QoSVC {
	out := []QoSVC{}
	rows, err := t.Rows(ctx, `SELECT c.name AS vc, COUNT(v.id) AS n FROM vcenters c LEFT JOIN vms v ON v.vc_id = c.id GROUP BY c.name ORDER BY c.name`)
	if err != nil {
		return out
	}
	read := map[string]bool{}
	for _, x := range s.qvec(ctx, "last_over_time(sanset_vm_disk_iops_limits[3h])") {
		read[x.L["vc"]] = true
	}
	by := map[string]*QoSVC{}
	for _, r := range rows {
		vc := rowStr(r, "vc")
		x := &QoSVC{VC: vc, Site: a.vcSite[vc], VMs: int(rowInt(r, "n")), ByPlatform: map[string]int{}, DiskLimitsRead: read[vc]}
		by[vc] = x
	}
	behind := map[string]map[string]bool{}
	heldVM := map[string]map[string]bool{}
	for i := range a.rows {
		r := &a.rows[i]
		for _, vc := range r.VCs {
			x := by[vc]
			if x == nil {
				continue
			}
			x.Limits++
			x.ByPlatform[r.Platform]++
			switch r.State {
			case "held":
				x.Held++
			case "near":
				x.Near++
			}
			if r.Platform == "vmware" {
				x.DiskLimits++
			}
		}
		for k := range r.vmKeys {
			vc, _, _ := strings.Cut(k, "/")
			if behind[vc] == nil {
				behind[vc], heldVM[vc] = map[string]bool{}, map[string]bool{}
			}
			behind[vc][k] = true
			if r.State == "held" {
				heldVM[vc][k] = true
			}
		}
	}
	for k := range a.twice {
		vc, _, _ := strings.Cut(k, "/")
		if x := by[vc]; x != nil {
			x.Twice++
		}
	}
	for vc, x := range by {
		x.Behind, x.HeldVMs = len(behind[vc]), len(heldVM[vc])
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HeldVMs != out[j].HeldVMs {
			return out[i].HeldVMs > out[j].HeldVMs
		}
		if out[i].Behind != out[j].Behind {
			return out[i].Behind > out[j].Behind
		}
		return out[i].VC < out[j].VC
	})
	return out
}

func qosSystems(a *qosAll, sites map[string]string) []QoSSystem {
	by := map[string]*QoSSystem{}
	vms := map[string]map[string]bool{}
	for i := range a.rows {
		r := &a.rows[i]
		if r.Platform == "vmware" {
			continue
		}
		k := r.Platform + "|" + r.System
		x := by[k]
		if x == nil {
			x = &QoSSystem{Platform: r.Platform, System: r.System, Site: sites[r.System], Read: true}
			by[k] = x
			vms[k] = map[string]bool{}
		}
		x.Limits++
		switch r.State {
		case "held":
			x.Held++
		case "near":
			x.Near++
		}
		for v := range r.vmKeys {
			vms[k][v] = true
		}
	}
	out := []QoSSystem{}
	for k, x := range by {
		x.VMs = len(vms[k])
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Held != out[j].Held {
			return out[i].Held > out[j].Held
		}
		if out[i].Limits != out[j].Limits {
			return out[i].Limits > out[j].Limits
		}
		return out[i].System < out[j].System
	})
	return out
}

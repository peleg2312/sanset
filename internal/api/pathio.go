package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter"
	"github.com/peleg2312/sanset/internal/topology"
)

// Per-path I/O of one ESXi host: ESXi's storagePath counters (read and
// write IOPS and latency of each HBA-to-array-port path of a device), from
// a vcenter source only (Aria and kuparashit have none). Two ways:
//   - GET /api/hosts/{vc}/{name}/paths/live?naa=: read now, the last 5
//     minutes, through the collector's live-read queue (one QueryPerf call,
//     30 reads a minute per vCenter, coalesced and cached 30 s).
//   - GET /api/hosts/{vc}/{name}/paths/io?naa=&range=: what the 5-minute
//     cycle stored (sanset_esx_path_*, only with vcenter.path_luns set),
//     plus whether a live read is possible.
// Each path is laid over the topology (zoning, masking, LUN maps) to name
// its switch port, array port or LIF and ALUA state, and checked: a path
// with no I/O while its siblings carry it (round robin), a path much
// slower than its siblings, most I/O on non-optimized paths, dead paths.

// PathIOAnswer is one host's per-path I/O.
type PathIOAnswer struct {
	VC, Host string
	Covered  bool   // a vcenter source reads this host: a live read works
	Source   string // that source
	Live     bool   // numbers read just now (else stored history, if any)
	At       time.Time
	Stored   bool   // the cycle stores per-path numbers for this host
	Range    string // window of the numbers: 5m live, else the asked range
	Note     string `json:",omitempty"`
	Capped   bool   `json:",omitempty"` // more paths than one read takes: the most used devices first
	NotFC    int    `json:",omitempty"`
	Problems []PathProblem
	Paths    []PathIO
}

// PathProblem is one finding about a device's paths, in plain words.
type PathProblem struct {
	Tone, Text, NAA string
}

// PathIO is one path: HBA -> fabric -> array port of a device.
type PathIO struct {
	NAA, Name           string
	HBA, HBAWWPN        string
	Fabric              string
	Switch, SwitchPort  string // where the HBA logs in
	TargetWWPN          string
	T                   *int   `json:",omitempty"` // ESXi's target number of the array port on the HBA: HBA:C:T names this exact port
	Zone                string `json:",omitempty"` // the zone that allows HBA and array port
	Target, TargetHref  string // "FA-1D:4" / "lif_fc_01 (node-02)", its object page
	TSwitch, TSwitchPrt string // where the array port logs in
	Platform            string
	State               string // active, standby, dead, off ("" not known)
	ALUA                string // optimized, non-optimized, active/active, ""
	Working             *bool  `json:",omitempty"` // ESXi sends I/O down it now (live only)
	Policy              string
	ReadIOPS, WriteIOPS *float64
	ReadMs, WriteMs     *float64
	PeakMs              *float64
	Share               *float64                // part of the device's I/O on this path (0..1)
	Flag, Tone          string                  `json:",omitempty"`
	Points              []vcenter.LivePathPoint `json:",omitempty"`
}

// pathIOMaxDevices bounds the topology lookup of a whole host (no naa).
const pathIOMaxDevices = 40

func pathKey(naa, hba, tgt string) string {
	n := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, ":", "")) }
	return strings.ToLower(naa) + "|" + n(hba) + "|" + n(tgt)
}

// hostPathsTopo is the host's canonical names, its HBA fabric hops and its
// topology paths by key.
type hostPathsTopo struct {
	vc, host string
	hop      map[string]topology.HBAHop // hba wwpn (no colons) -> hop
	targets  map[string]topoTarget      // pathKey -> target
	order    []string                   // keys in topology order
	policy   map[string]string          // naa -> path selection policy
}

type topoTarget struct {
	row topology.PathRow
	t   topology.Target
}

func (s *Server) hostPathsTopo(ctx context.Context, t *topology.Snapshot, vc, host string, naas []string) *hostPathsTopo {
	out := &hostPathsTopo{vc: vc, host: host, hop: map[string]topology.HBAHop{}, targets: map[string]topoTarget{}, policy: map[string]string{}}
	if t == nil {
		return out
	}
	if d, err := t.Host(ctx, vc, host); err == nil && d != nil {
		out.vc, out.host = d.VC, d.Name
		for _, h := range d.Fabric {
			out.hop[strings.ToLower(strings.ReplaceAll(h.WWPN, ":", ""))] = h
		}
	}
	rows, err := t.HostDevicePaths(ctx, out.vc, out.host, naas, pathIOMaxDevices)
	if err == nil {
		for _, r := range rows {
			for _, tg := range r.Targets {
				k := pathKey(r.NAA, r.WWPN, tg.WWPN)
				if _, ok := out.targets[k]; !ok {
					out.order = append(out.order, k)
				}
				out.targets[k] = topoTarget{row: r, t: tg}
			}
		}
	}
	if mp, err := t.HostPaths(ctx, out.vc, out.host, naas); err == nil {
		for n, m := range mp {
			out.policy[strings.ToLower(n)] = m.PSP
		}
	}
	return out
}

// fill names the path's fabric hop, array port and ALUA from the topology.
func (ht *hostPathsTopo) fill(p *PathIO) {
	if h, ok := ht.hop[strings.ToLower(strings.ReplaceAll(p.HBAWWPN, ":", ""))]; ok {
		p.Fabric, p.Switch, p.SwitchPort = h.Fabric, h.Switch, h.Port
		if p.Fabric == "" {
			p.Fabric = h.FISide
		}
	}
	if p.Policy == "" {
		p.Policy = ht.policy[strings.ToLower(p.NAA)]
	}
	tt, ok := ht.targets[pathKey(p.NAA, p.HBAWWPN, p.TargetWWPN)]
	if !ok {
		return
	}
	tg := tt.t
	p.Platform = tt.row.Platform
	if p.T == nil {
		p.T = tg.ESXT
	}
	if p.HBA == "" {
		p.HBA = tg.ESXHBA
	}
	p.Zone = tg.Zone
	if p.Fabric == "" {
		p.Fabric = tt.row.Fabric
	}
	if p.Switch == "" {
		p.Switch, p.SwitchPort = tt.row.Switch, tt.row.SwitchPort
	}
	p.TSwitch, p.TSwitchPrt = tg.Switch, tg.SwitchPort
	switch {
	case tg.FEPort != "":
		p.Target, p.TargetHref = tg.FEPort, objHref("pmax-port", "array", tg.Array, "port", tg.FEPort)
		p.ALUA = "active/active"
	case tg.LIF != "":
		node := tg.Node
		if node == "" {
			node = tg.HomeNode
		}
		p.Target = tg.LIF
		if node != "" {
			p.Target += " (" + node + ")"
		}
		p.TargetHref = objHref("netapp-lif", "cluster", tg.Cluster, "svm", tg.SVM, "lif", tg.LIF)
		if tg.ALUA == topology.ALUAOptimized || tg.ALUA == topology.ALUANonOptimized {
			p.ALUA = tg.ALUA
		}
	}
	if p.State == "" {
		p.State = tg.PathState
	}
}

// hostPathsLive is GET /api/hosts/{vc}/{name}/paths/live?naa=. Not under
// snap: a live read may take longer than snap's 10 s, and a busy answer is
// a 429 with Retry-After.
func (s *Server) hostPathsLive(w http.ResponseWriter, r *http.Request) {
	var t *topology.Snapshot
	if ref, err := s.Snaps.Acquire(); err == nil {
		defer ref.Release()
		t = ref.Snap
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out, err := s.livePaths(ctx, r, t)
	if err != nil {
		writeLiveErr(w, err)
		return
	}
	writeJSON(w, out)
}

func (s *Server) livePaths(ctx context.Context, r *http.Request, t *topology.Snapshot) (*PathIOAnswer, error) {
	naa := strings.ToLower(r.URL.Query().Get("naa"))
	var naas []string
	if naa != "" {
		naas = []string{naa}
	}
	ht := s.hostPathsTopo(ctx, t, r.PathValue("vc"), r.PathValue("name"), naas)
	out := &PathIOAnswer{VC: ht.vc, Host: ht.host, Live: true, Range: "5m", At: time.Now().UTC()}
	if !s.pathsCovered(ctx, out) {
		out.Note = "Per-path I/O needs the vCenter source: Aria and the kuparashit export have no per-path numbers."
		return out, nil
	}
	// hint: the paths the topology knows, for the demo's made-up collector
	// (a real collector reads the host's own multipath table and ignores it).
	var hint []string
	for _, k := range ht.order {
		if len(hint) >= vcenter.LivePathCap {
			break
		}
		tt := ht.targets[k]
		hint = append(hint, tt.row.NAA+","+tt.row.WWPN+","+tt.t.WWPN+","+tt.t.ALUA+","+tt.t.PathState)
	}
	var lp vcenter.LivePaths
	q := url.Values{"vc": {ht.vc}, "host": {ht.host}, "naa": {naa}, "hint": {strings.Join(hint, ";")}}
	if err := s.collectorGet(ctx, "/ondemand/vcenter/paths", q, &lp); err != nil {
		var b *liveReadBusy
		if errors.As(err, &b) {
			return nil, err
		}
		return nil, fmt.Errorf("live path read: %w", err)
	}
	out.Source, out.Capped, out.NotFC = lp.Source, lp.Capped, lp.NotFC
	for _, p := range lp.Paths {
		wk := p.Working
		x := PathIO{NAA: p.NAA, Name: p.Name, HBA: p.HBA, HBAWWPN: p.HBAWWPN, TargetWWPN: p.TargetWWPN, T: p.T, State: p.State, Working: &wk,
			Policy: p.Policy, ReadIOPS: p.ReadIOPS, WriteIOPS: p.WriteIOPS, ReadMs: p.ReadMs, WriteMs: p.WriteMs, PeakMs: p.PeakMs, Share: p.Share, Points: p.Points}
		ht.fill(&x)
		if x.Target == "" {
			x.Target = x.TargetWWPN
		}
		out.Paths = append(out.Paths, x)
	}
	if len(out.Paths) == 0 {
		out.Note = "vCenter lists no Fibre Channel path for this device on this host."
		if naa == "" {
			out.Note = "vCenter lists no Fibre Channel path on this host."
		}
	}
	out.Problems = pathFindings(out.Paths)
	return out, nil
}

// pathsCovered asks the collector whether a vcenter source reads the host
// (no call to vCenter).
func (s *Server) pathsCovered(ctx context.Context, out *PathIOAnswer) bool {
	var cov struct {
		Covered bool
		Source  string
	}
	if err := s.collectorGet(ctx, "/ondemand/vcenter/paths", url.Values{"vc": {out.VC}, "host": {out.Host}, "check": {"1"}}, &cov); err != nil {
		return false
	}
	out.Covered, out.Source = cov.Covered, cov.Source
	return cov.Covered
}

// hostPathsIO is GET /api/hosts/{vc}/{name}/paths/io?naa=&range=: the
// stored per-path numbers (when the cycle keeps them) on the topology's
// paths, and whether a live read works.
func (s *Server) hostPathsIO(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	naa := strings.ToLower(q.Get("naa"))
	var naas []string
	if naa != "" {
		naas = []string{naa}
	}
	rng := rangeParam(q.Get("range"))
	if q.Get("range") == "" {
		rng = time.Hour
	}
	ht := s.hostPathsTopo(ctx, t, r.PathValue("vc"), r.PathValue("name"), naas)
	out := &PathIOAnswer{VC: ht.vc, Host: ht.host, Range: fmtRange(rng), At: time.Now().UTC()}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	s.pathsCovered(cctx, out)
	cancel()
	nums := map[string]map[string]float64{}
	if s.Metrics != nil {
		sel := `vc=` + promQ(ht.vc) + `,host=` + promQ(ht.host)
		if naa != "" {
			sel += `,naa=` + promQ(naa)
		}
		key := func(l map[string]string) string { return pathKey(l["naa"], l["wwpn"], l["target_wwpn"]) }
		for _, m := range []string{"read_iops", "write_iops", "read_latency_ms", "write_latency_ms"} {
			fn := "avg_over_time"
			v, err := s.instantMax(ctx, fmt.Sprintf("max by (naa, wwpn, target_wwpn) (%s(sanset_esx_path_%s{%s}[%s]))", fn, m, sel, promDur(rng)), key)
			if err != nil {
				continue
			}
			for k, x := range v {
				if nums[k] == nil {
					nums[k] = map[string]float64{}
				}
				nums[k][m] = x
			}
			if m == "read_latency_ms" || m == "write_latency_ms" {
				pk, err := s.instantMax(ctx, fmt.Sprintf("max by (naa, wwpn, target_wwpn) (max_over_time(sanset_esx_path_%s{%s}[%s]))", m, sel, promDur(rng)), key)
				if err == nil {
					for k, x := range pk {
						if nums[k] == nil {
							nums[k] = map[string]float64{}
						}
						nums[k]["peak"] = math.Max(nums[k]["peak"], x)
					}
				}
			}
		}
	}
	out.Stored = len(nums) > 0
	for _, k := range ht.order {
		tt := ht.targets[k]
		x := PathIO{NAA: tt.row.NAA, HBAWWPN: tt.row.WWPN, TargetWWPN: tt.t.WWPN}
		ht.fill(&x)
		if x.Target == "" {
			x.Target = x.TargetWWPN
		}
		if n, ok := nums[k]; ok {
			x.ReadIOPS, x.WriteIOPS = numPtr(n, "read_iops"), numPtr(n, "write_iops")
			x.ReadMs, x.WriteMs, x.PeakMs = numPtr(n, "read_latency_ms"), numPtr(n, "write_latency_ms"), numPtr(n, "peak")
		}
		out.Paths = append(out.Paths, x)
	}
	if out.Stored {
		shares(out.Paths)
		out.Problems = pathFindings(out.Paths)
	}
	switch {
	case !out.Covered && !out.Stored:
		out.Note = "Per-path I/O needs the vCenter source: Aria and the kuparashit export have no per-path numbers."
	case !out.Stored:
		out.Note = "Per-path numbers are not stored for this host (vcenter.path_luns is off). Read them now from vCenter."
	}
	return out, nil
}

func numPtr(m map[string]float64, k string) *float64 {
	v, ok := m[k]
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	r := math.Round(v*100) / 100
	return &r
}

// promDur writes d as a PromQL duration.
func promDur(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", max(d/time.Minute, 1))
}

func fmtRange(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	return promDur(d)
}

func pv(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// shares sets each path's part of its device's I/O.
func shares(ps []PathIO) {
	tot := map[string]float64{}
	for _, p := range ps {
		tot[strings.ToLower(p.NAA)] += pv(p.ReadIOPS) + pv(p.WriteIOPS)
	}
	for i := range ps {
		p := &ps[i]
		if p.ReadIOPS == nil && p.WriteIOPS == nil {
			continue
		}
		if t := tot[strings.ToLower(p.NAA)]; t > 0 {
			v := math.Round((pv(p.ReadIOPS)+pv(p.WriteIOPS))/t*1000) / 1000
			p.Share = &v
		}
	}
}

// pathLat is a path's latency, read and write weighted by their IOPS.
func pathLat(p PathIO) (float64, bool) {
	r, w := pv(p.ReadIOPS), pv(p.WriteIOPS)
	switch {
	case p.ReadMs == nil && p.WriteMs == nil:
		return 0, false
	case r+w > 0:
		return (pv(p.ReadMs)*r + pv(p.WriteMs)*w) / (r + w), true
	}
	return math.Max(pv(p.ReadMs), pv(p.WriteMs)), true
}

// Thresholds of the path checks.
const (
	pathIdleShare  = 0.02 // a path with less than this of the device's I/O is idle
	pathBusyShare  = 0.15 // ...while a sibling carries at least this
	pathMinIOPS    = 5    // devices quieter than this are not judged
	pathSlowFactor = 2.0  // a path this many times its siblings' median...
	pathSlowMs     = 3.0  // ...and at least this many ms above it is slow
)

func pathName(p PathIO) string {
	h := p.HBA
	if h == "" {
		h = p.HBAWWPN
	}
	return h + " to " + p.Target
}

// pathFinding is one check that failed on one device's path, before the
// same failure on many devices of the host is folded into one line.
type pathFinding struct {
	kind, tone, path, naa string
	ms, med, pct          float64
}

// pathFindings flags each device's odd paths (Flag, Tone) and says what
// is wrong, worst first. The same failure of one HBA-to-port path on many
// devices is one line ("on 8 devices"): it is the path that is bad.
func pathFindings(ps []PathIO) []PathProblem {
	by := map[string][]int{}
	var naas []string
	for i, p := range ps {
		k := strings.ToLower(p.NAA)
		if _, ok := by[k]; !ok {
			naas = append(naas, k)
		}
		by[k] = append(by[k], i)
	}
	var raw []pathFinding
	flag := func(i int, tone, text string) {
		if ps[i].Tone == "crit" && tone != "crit" {
			return
		}
		ps[i].Flag, ps[i].Tone = text, tone
	}
	for _, naa := range naas {
		idx := by[naa]
		// Dead paths first: no numbers needed.
		for _, i := range idx {
			if s := ps[i].State; s == "dead" || s == "off" {
				flag(i, "crit", "Path "+s)
				raw = append(raw, pathFinding{kind: s, tone: "crit", path: pathName(ps[i]), naa: ps[i].NAA})
			}
		}
		var total float64
		measured := 0
		for _, i := range idx {
			if ps[i].ReadIOPS != nil || ps[i].WriteIOPS != nil {
				measured++
				total += pv(ps[i].ReadIOPS) + pv(ps[i].WriteIOPS)
			}
		}
		if measured < 2 || total < pathMinIOPS {
			continue
		}
		rr := strings.Contains(strings.ToUpper(ps[idx[0]].Policy), "RR")
		// carries: a path that should carry I/O (live, and optimized or active/active).
		carries := func(p PathIO) bool {
			if p.State != "" && p.State != "active" {
				return false
			}
			if p.ALUA == topology.ALUANonOptimized {
				return false
			}
			return p.Working == nil || *p.Working
		}
		// Idle path among busy siblings (round robin spreads I/O over every optimized path).
		if rr {
			busy := 0
			for _, i := range idx {
				if carries(ps[i]) && pv(ps[i].Share) >= pathBusyShare {
					busy++
				}
			}
			for _, i := range idx {
				if busy >= 1 && carries(ps[i]) && ps[i].Share != nil && *ps[i].Share < pathIdleShare {
					flag(i, "warn", "No I/O while the other paths carry it")
					raw = append(raw, pathFinding{kind: "idle", tone: "warn", path: pathName(ps[i]), naa: ps[i].NAA})
				}
			}
		}
		// A path much slower than its siblings.
		var lats []float64
		for _, i := range idx {
			if l, ok := pathLat(ps[i]); ok && pv(ps[i].ReadIOPS)+pv(ps[i].WriteIOPS) >= 1 {
				lats = append(lats, l)
			}
		}
		if len(lats) >= 2 {
			for _, i := range idx {
				l, ok := pathLat(ps[i])
				if !ok || pv(ps[i].ReadIOPS)+pv(ps[i].WriteIOPS) < 1 {
					continue
				}
				var others []float64
				skipped := false
				for _, x := range lats {
					if !skipped && x == l {
						skipped = true
						continue
					}
					others = append(others, x)
				}
				med := median(others)
				if l >= med*pathSlowFactor && l-med >= pathSlowMs {
					tone := "warn"
					if l >= 20 {
						tone = "crit"
					}
					flag(i, tone, fmt.Sprintf("Much slower than the other paths (%.1f ms, they run %.1f ms)", l, med))
					raw = append(raw, pathFinding{kind: "slow", tone: tone, path: pathName(ps[i]), naa: ps[i].NAA, ms: l, med: med})
				}
			}
		}
		// Most I/O on non-optimized paths while optimized paths exist.
		var nonOpt float64
		hasOpt := false
		for _, i := range idx {
			io := pv(ps[i].ReadIOPS) + pv(ps[i].WriteIOPS)
			switch ps[i].ALUA {
			case topology.ALUANonOptimized:
				nonOpt += io
			case topology.ALUAOptimized:
				hasOpt = true
			}
		}
		if hasOpt && nonOpt > 0.5*total {
			for _, i := range idx {
				if ps[i].ALUA == topology.ALUANonOptimized && pv(ps[i].Share) >= pathIdleShare {
					flag(i, "crit", "I/O on a non-optimized path")
				}
			}
			raw = append(raw, pathFinding{kind: "nonopt", tone: "crit", naa: ps[idx[0]].NAA, pct: 100 * nonOpt / total})
		}
	}
	return foldFindings(raw)
}

// foldFindings writes the findings, one line per kind and path (per kind
// for non-optimized I/O, which is about the device, not one path).
func foldFindings(raw []pathFinding) []PathProblem {
	type group struct {
		f            pathFinding
		devs         []string
		ms, med, pct float64
		crit         bool
	}
	var order []string
	gs := map[string]*group{}
	for _, f := range raw {
		k := f.kind + "|" + f.path
		g := gs[k]
		if g == nil {
			g = &group{f: f}
			gs[k] = g
			order = append(order, k)
		}
		g.devs = append(g.devs, f.naa)
		g.ms, g.med, g.pct = g.ms+f.ms, g.med+f.med, g.pct+f.pct
		g.crit = g.crit || f.tone == "crit"
	}
	var out []PathProblem
	for _, k := range order {
		g := gs[k]
		n := float64(len(g.devs))
		on := "device " + shortNAA(g.devs[0])
		if len(g.devs) > 1 {
			on = fmt.Sprintf("%d devices", len(g.devs))
		}
		tone := "warn"
		if g.crit {
			tone = "crit"
		}
		var text string
		switch g.f.kind {
		case "dead", "off":
			text = fmt.Sprintf("The path %s is %s for %s. Check the HBA, the switch port and the array port.", g.f.path, g.f.kind, on)
		case "idle":
			text = fmt.Sprintf("The path %s carries no I/O for %s while the other paths do. Round robin should use it: check the path in vCenter and the switch port.", g.f.path, on)
		case "slow":
			text = fmt.Sprintf("The path %s runs %.1f ms for %s while the other paths run %.1f ms. One path slower than the rest points at that path: check the cable, the optic (SFP) and the switch port for errors.", g.f.path, g.ms/n, on, g.med/n)
		case "nonopt":
			text = fmt.Sprintf("On %s, %.0f%% of the I/O goes over non-optimized paths (LIFs on another node), so it crosses the cluster interconnect. The LUN may have moved to another node, or its optimized paths are down.", on, g.pct/n)
		}
		out = append(out, PathProblem{Tone: tone, Text: text, NAA: g.devs[0]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tone == "crit" && out[j].Tone != "crit" })
	return out
}

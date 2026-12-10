package api

// "What if": workload simulation and placement. The user picks storage
// groups, PowerFlex volumes, ONTAP volumes, VMs or an OpenShift namespace and
// an action (scale the load, clone or move to another array or pool, or add a
// new workload), and SANset projects the load with a linear model it can
// explain line by line:
//
//   - Load is each group's hour-of-week p95 over 4 weeks (168 values from one
//     bounded query_range: 28 days at a 1-hour step), so peaks that meet at
//     the same hour add up and peaks at different hours do not.
//   - Front-end busy grows in proportion to IOPS: k = the array's summed
//     director (or port) busy over 4 weeks / its total IOPS, so busy per IOPS
//     is the array's own. The new I/O spreads evenly over the front-end ports
//     the hosts are zoned to on that array. Busy has no fixed share, so the
//     model errs high.
//   - ISLs: each host-to-array lane whose two ends log in on different
//     switches crosses that host switch's ISLs (SANset reads no FSPF routes);
//     its share of MB/s spreads over them, against their line rate.
//   - Capacity: what the objects hold in their pool moves (or is copied) to
//     the target pool; runway is the Capacity page's growth fit.
//
// No source is called: topology from the snapshot, history from the metrics
// store, answers cached 5 minutes. Thresholds come from Settings.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// WhatIfReq is one scenario.
type WhatIfReq struct {
	// Objects: "SG_ORA_RAC", "array/SG_NAME", or kind:name with kind sg,
	// pfvol, navol, vm, namespace ("namespace:cluster/ns" or "namespace:ns").
	Objects []string `json:",omitempty"`
	Action  string   // scale | move | clone | new
	Factor  float64  `json:",omitempty"` // scale (0.5-3; default 1.5), clone (load of the copy; default 1)
	// Target: a PowerMax array (serial or last digits), "system/pool" for
	// PowerFlex or "cluster/aggr" for ONTAP. Empty with action new: rank the candidates.
	Target string `json:",omitempty"`
	// New workload.
	IOPS    float64 `json:",omitempty"`
	MBs     float64 `json:",omitempty"`
	SizeGB  float64 `json:",omitempty"`
	Cluster string  `json:",omitempty"` // compute cluster whose hosts will use it
	// Site: with no cluster, place only on storage at this data center
	// (docs/sites.md); the page's site picker sends it as site=.
	Site string `json:",omitempty"`
}

// WIRow is one resource before and after.
type WIRow struct {
	Kind          string // pool | fedir | feport | wp | isl | srdf
	Side          string // source | target | same
	System        string
	ID            string
	Fabric        string `json:",omitempty"`
	Label         string
	Unit          string
	Before, After *float64
	PeakAt        string   `json:",omitempty"` // hour of week of the after peak
	Warn, Bad     float64  `json:",omitempty"`
	State         string   // ok | warn | bad | nodata | info
	DaysBefore    *float64 `json:",omitempty"` // pool runway at its growth
	DaysAfter     *float64 `json:",omitempty"`
	Note          string   `json:",omitempty"`
}

// WIObjectLoad is one object the scenario acts on, with its load.
type WIObjectLoad struct {
	topology.WIObject
	PeakIOPS, PeakMBs *float64 `json:",omitempty"` // hour-of-week p95 at its busiest hour
	WriteShare        float64  `json:",omitempty"`
	Hosts             int      `json:",omitempty"`
}

// WIArray is one array or pool in the per-array view: the worst of each kind.
type WIArray struct {
	Platform, System, Pool string
	Role                   string // source | target | candidate
	CapBefore, CapAfter    *float64
	DirBefore, DirAfter    *float64
	PortBefore, PortAfter  *float64
	State                  string
}

// WICandidate is one placement choice, best first.
type WICandidate struct {
	WIArray
	Rank     int
	Headroom float64 // smallest headroom left, % of its bad limit (100 = idle, <0 = over)
	Fit      string  // both | one | none | n/a
	FitNote  string
	Why      string
}

// WhatIfResp is the answer.
type WhatIfResp struct {
	Action      string
	Verdict     string // fits | tight | over | unknown
	VerdictText string
	Objects     []WIObjectLoad `json:",omitempty"`
	Resolved    []string       `json:",omitempty"` // how VMs and namespaces were turned into groups
	Rows        []WIRow
	Arrays      []WIArray     `json:",omitempty"`
	Placement   []WICandidate `json:",omitempty"`
	// Scope: what placement was limited to; DSClusters: the datastore
	// clusters the cluster's hosts mount, best first (whatif_sites.go).
	Scope      *WIScope     `json:",omitempty"`
	DSClusters []WIDSChoice `json:",omitempty"`
	NotCounted []string     `json:",omitempty"`
	Model      []string
	// Limits are the warning and bad limits in use (Settings), by row kind, for the per-array bars.
	Limits map[string][2]float64
	Errors []string `json:",omitempty"`
	Ms     int64
}

// WhatIfExample is a ready scenario for the page (the demo's presets).
type WhatIfExample struct {
	Title string
	Req   WhatIfReq
}

const (
	wiMaxObjects = 20
	wiHours      = 168
	wiWindow     = 28 * 24 * time.Hour
	wiCacheTTL   = 5 * time.Minute
	wiMaxArrays  = 64
)

type howProf [wiHours]float64

func nanProf() *howProf {
	var p howProf
	for i := range p {
		p[i] = math.NaN()
	}
	return &p
}

func flatProf(v float64) *howProf {
	var p howProf
	for i := range p {
		p[i] = v
	}
	return &p
}

// peak is the highest hour and which hour of the week it is; ok false when empty.
func (p *howProf) peak() (float64, int, bool) {
	best, at := math.Inf(-1), -1
	for h, v := range p {
		if !math.IsNaN(v) && v > best {
			best, at = v, h
		}
	}
	return best, at, at >= 0
}

// filled has the empty hours set to the busiest one (load counts high, not zero).
func (p *howProf) filled() *howProf {
	m, _, ok := p.peak()
	if !ok {
		m = 0
	}
	q := *p
	for i := range q {
		if math.IsNaN(q[i]) {
			q[i] = m
		}
	}
	return &q
}

func (p *howProf) add(q *howProf, k float64) {
	for i := range p {
		p[i] += k * q[i]
	}
}

var weekday = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

func hourLabel(h int) string {
	if h < 0 {
		return ""
	}
	return fmt.Sprintf("%s %02d:00", weekday[h/24], h%24)
}

func hourOfWeek(t float64) int {
	tt := time.Unix(int64(t), 0)
	return int(tt.Weekday())*24 + tt.Hour()
}

// p95 by nearest rank.
func p95(v []float64) float64 {
	sort.Float64s(v)
	i := int(math.Ceil(0.95*float64(len(v)))) - 1
	return v[max(i, 0)]
}

// howQuery runs q over the last 4 weeks at a 1-hour step and folds each
// series into its hour-of-week p95.
func (s *Server) howQuery(ctx context.Context, q string, now time.Time, key func(map[string]string) string) (map[string]*howProf, error) {
	end := now.Truncate(time.Hour)
	ser, err := s.Metrics.QueryRange(ctx, q, end.Add(-wiWindow), end, time.Hour)
	if err != nil {
		return nil, err
	}
	buckets := map[string]*[wiHours][]float64{}
	for _, x := range ser {
		k := key(x.Labels)
		if k == "" {
			continue
		}
		b := buckets[k]
		if b == nil {
			b = &[wiHours][]float64{}
			buckets[k] = b
		}
		for _, pt := range x.Points {
			if !math.IsNaN(pt[1]) {
				h := hourOfWeek(pt[0])
				b[h] = append(b[h], pt[1])
			}
		}
	}
	out := map[string]*howProf{}
	for k, b := range buckets {
		p := nanProf()
		for h, v := range b {
			if len(v) > 0 {
				p[h] = p95(v)
			}
		}
		out[k] = p
	}
	return out, nil
}

// instantSum runs q at now and adds up the series per key (an aggregation
// done here as well, so a store that returns the series unaggregated still answers).
func (s *Server) instantSum(ctx context.Context, q string, key func(map[string]string) string) (map[string]float64, error) {
	now := time.Now()
	ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, x := range ser {
		if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) {
			out[key(x.Labels)] += x.Points[n-1][1]
		}
	}
	return out, nil
}

func (s *Server) whatIfRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/whatif", func(w http.ResponseWriter, r *http.Request) {
		var in WhatIfReq
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("send a JSON scenario: Objects, Action, Factor, Target, IOPS, MBs, SizeGB, Cluster"))
			return
		}
		if in.Site == "" {
			in.Site = strings.TrimSpace(r.URL.Query().Get("site"))
		}
		out, err := s.WhatIf(r.Context(), in)
		if err != nil {
			var te toolErr
			if errors.As(err, &te) {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/whatif/options", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return t.WIOptions(r.Context(), r.URL.Query().Get("q"), intParam(r, "limit", 8, 50))
	}))
	mux.HandleFunc("GET /api/whatif/examples", func(w http.ResponseWriter, r *http.Request) {
		ex := s.WhatIfExamples
		if len(ex) == 0 {
			ex = s.wiStarterExamples()
		}
		if ex == nil {
			ex = []WhatIfExample{}
		}
		if pickedSite(r) != "" && s.Snaps != nil {
			if ref, err := s.Snaps.Acquire(); err == nil {
				site, err := siteParam(w, r, ref.Snap)
				if err != nil {
					ref.Release()
					writeErr(w, http.StatusBadRequest, err)
					return
				}
				ex = examplesAt(ex, site, nameSitesOf(r, ref.Snap))
				ref.Release()
			}
		}
		writeJSON(w, ex)
	})
}

// wiStarterExamples: with no examples configured, two from the topology
// (once per snapshot): the biggest storage group at twice its load, and a
// new 3,000 IOPS workload for the biggest compute cluster.
func (s *Server) wiStarterExamples() []WhatIfExample {
	if s.Snaps == nil {
		return nil
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil
	}
	defer ref.Release()
	v, err := s.pageCache.get(ref.Snap, "whatif-starters", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, err := ref.Snap.WIStarters(ctx)
		if err != nil {
			return nil, err
		}
		var ex []WhatIfExample
		if st.SG != "" {
			ex = append(ex, WhatIfExample{Title: st.SG + " at twice its load",
				Req: WhatIfReq{Objects: []string{st.SGArray + "/" + st.SG}, Action: "scale", Factor: 2}})
		}
		if st.Cluster != "" {
			ex = append(ex, WhatIfExample{Title: "Where to put a new 3,000 IOPS workload for " + st.Cluster,
				Req: WhatIfReq{Action: "new", IOPS: 3000, MBs: 100, SizeGB: 10240, Cluster: st.Cluster}})
		}
		return ex, nil
	})
	if err != nil {
		return nil
	}
	ex, _ := v.([]WhatIfExample)
	return ex
}

// normalize checks and fills in defaults.
func (in *WhatIfReq) normalize() error {
	in.Action = strings.ToLower(strings.TrimSpace(in.Action))
	in.Target = strings.TrimSpace(in.Target)
	in.Cluster = strings.TrimSpace(in.Cluster)
	var objs []string
	for _, o := range in.Objects {
		for _, x := range strings.Split(o, ",") {
			if x = strings.TrimSpace(x); x != "" {
				objs = append(objs, x)
			}
		}
	}
	in.Objects = objs
	if len(in.Objects) > 200 {
		return toolErr{"at most 200 objects"}
	}
	switch in.Action {
	case "scale":
		if in.Factor == 0 {
			in.Factor = 1.5
		}
		if in.Factor < 0.5 || in.Factor > 3 {
			return toolErr{"scale factor must be between 0.5 and 3"}
		}
	case "clone":
		if in.Factor == 0 {
			in.Factor = 1
		}
		if in.Factor < 0 || in.Factor > 3 {
			return toolErr{"clone load factor must be between 0 and 3"}
		}
	case "move":
		in.Factor = 1
	case "new":
		if in.IOPS < 0 || in.MBs < 0 || in.SizeGB < 0 || in.IOPS > 5e6 || in.MBs > 1e6 || in.SizeGB > 1e7 {
			return toolErr{"new workload: IOPS, MB/s and size must be positive and sane"}
		}
		if in.IOPS == 0 && in.SizeGB == 0 {
			return toolErr{"new workload: give IOPS and/or size (GB)"}
		}
		in.Objects = nil
		return nil
	default:
		return toolErr{"action must be scale, move, clone or new"}
	}
	if len(in.Objects) == 0 {
		return toolErr{"pick at least one storage group, volume, VM or namespace"}
	}
	if (in.Action == "move" || in.Action == "clone") && in.Target == "" {
		return toolErr{in.Action + " needs a target array or pool"}
	}
	return nil
}

// WhatIf answers one scenario (cached 5 minutes per scenario and snapshot).
func (s *Server) WhatIf(ctx context.Context, in WhatIfReq) (*WhatIfResp, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	if s.Metrics == nil {
		return nil, errors.New("metrics store not configured: the simulation needs the 4-week history")
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	sha, _ := s.Snaps.Info()
	b, _ := json.Marshal(in)
	h := sha256.Sum256(append(b, sha...))
	key := hex.EncodeToString(h[:12])
	return s.wiCache.getTTL(key, wiCacheTTL, held(s.Snaps, ref.Snap, func() (*WhatIfResp, error) {
		c, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		return s.whatIf(c, ref.Snap, in, time.Now())
	}))
}

// wiFlow is load landing on (or leaving) one array through some of its ports.
type wiFlow struct {
	array      string
	ports      []string // FE ports it spreads over
	lanes      []topology.WILane
	iops, mbs  *howProf
	writeShare float64
	sign       float64 // +1 arrives, -1 leaves
	what       string
}

// wiArrayData is what the model knows of one PowerMax array.
type wiArrayData struct {
	ports, dirs     map[string]*howProf // hour-of-week p95 busy %
	portMBs         map[string]*howProf // hour-of-week p95 MB/s per FE port
	wp              *howProf
	iops            float64 // 4-week average total IOPS
	sumPort, sumDir float64 // 4-week average busy, summed over ports / directors
	wpAvg           float64
	allPorts        []topology.WIPort
	kp, kd          float64 // busy % per IOPS (summed over ports / directors); NaN = unknown
	borrowed        bool    // kp and kd are the other arrays' median: this one has no I/O history
}

func (a *wiArrayData) kPort() float64 {
	if a == nil {
		return math.NaN()
	}
	return a.kp
}

func (a *wiArrayData) kDir() float64 {
	if a == nil {
		return math.NaN()
	}
	return a.kd
}

// setCoefficients works out busy per IOPS for each array; an array with no
// I/O history (new, or empty) borrows the median of the others.
func setCoefficients(ad map[string]*wiArrayData) {
	var kps, kds []float64
	for _, a := range ad {
		a.kp, a.kd = math.NaN(), math.NaN()
		if a.iops > 0 && a.sumPort > 0 {
			a.kp = a.sumPort / a.iops
			kps = append(kps, a.kp)
		}
		if a.iops > 0 && a.sumDir > 0 {
			a.kd = a.sumDir / a.iops
			kds = append(kds, a.kd)
		}
	}
	med := func(v []float64) float64 {
		if len(v) == 0 {
			return math.NaN()
		}
		sort.Float64s(v)
		return v[len(v)/2]
	}
	mp, md := med(kps), med(kds)
	for _, a := range ad {
		if math.IsNaN(a.kp) && !math.IsNaN(mp) || math.IsNaN(a.kd) && !math.IsNaN(md) {
			a.borrowed = true
			if math.IsNaN(a.kp) {
				a.kp = mp
			}
			if math.IsNaN(a.kd) {
				a.kd = md
			}
		}
	}
}

func director(port string) string {
	d, _, _ := strings.Cut(port, ":")
	return d
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

var reObjKind = regexp.MustCompile(`^(sg|pfvol|navol|vm|namespace|ns):(.+)$`)

// resolve turns the request's objects into groups and volumes.
func (s *Server) wiResolve(ctx context.Context, t *topology.Snapshot, in WhatIfReq, out *WhatIfResp) ([]topology.WIObject, error) {
	var objs []topology.WIObject
	seen := map[string]bool{}
	addObj := func(o topology.WIObject) {
		k := o.Kind + "\x00" + o.System + "\x00" + o.SVM + "\x00" + o.Name
		if !seen[k] {
			seen[k] = true
			objs = append(objs, o)
		}
	}
	var missing []string
	backing := func(m map[string]bool) error {
		var sgs, pfs, nas []string
		want := map[string]bool{}
		for k := range m {
			want[k] = true
			p := strings.SplitN(k, "\x00", 3)
			switch p[0] {
			case "sg":
				sgs = append(sgs, p[2])
			case "pfvol":
				pfs = append(pfs, p[2])
			case "navol":
				nas = append(nas, p[2])
			}
		}
		for _, f := range []func() ([]topology.WIObject, error){
			func() ([]topology.WIObject, error) { return t.WIGroups(ctx, uniq(sgs), "") },
			func() ([]topology.WIObject, error) { return t.WIPFVolumes(ctx, uniq(pfs), "") },
			func() ([]topology.WIObject, error) { return t.WINAVolumes(ctx, uniq(nas), "", "") },
		} {
			got, err := f()
			if err != nil {
				return err
			}
			for _, o := range got {
				if want[o.Kind+"\x00"+o.System+"\x00"+o.Name] {
					addObj(o)
				}
			}
		}
		return nil
	}
	var vms []string
	for _, raw := range in.Objects {
		kind, name := "", raw
		if m := reObjKind.FindStringSubmatch(raw); m != nil {
			kind, name = m[1], strings.TrimSpace(m[2])
		}
		switch kind {
		case "vm":
			vms = append(vms, name)
			continue
		case "namespace", "ns":
			cl, ns, ok := strings.Cut(name, "/")
			if !ok {
				cl, ns = "", name
			}
			m, pvs, err := t.WINamespaceBacking(ctx, cl, ns)
			if err != nil {
				return nil, err
			}
			if len(pvs) == 0 {
				missing = append(missing, raw)
				continue
			}
			out.Resolved = append(out.Resolved, fmt.Sprintf("Namespace %s: %s on %s; each whole group is simulated.", name, nWord(len(pvs), "PV"), pl(len(m), "group or volume", "groups or volumes")))
			if err := backing(m); err != nil {
				return nil, err
			}
			continue
		}
		found := false
		if kind == "" || kind == "sg" {
			arr, sg, ok := strings.Cut(name, "/")
			if !ok {
				arr, sg = "", name
			}
			got, err := t.WIGroups(ctx, []string{sg}, arr)
			if err != nil {
				return nil, err
			}
			for _, o := range got {
				addObj(o)
				found = true
			}
		}
		if !found && (kind == "" || kind == "pfvol") {
			// "system/volume" names one system's volume (names repeat across systems)
			sys, vol, ok := strings.Cut(name, "/")
			if !ok {
				sys, vol = "", name
			}
			got, err := t.WIPFVolumes(ctx, []string{vol}, sys)
			if err != nil {
				return nil, err
			}
			for _, o := range got {
				addObj(o)
				found = true
			}
		}
		if !found && (kind == "" || kind == "navol") {
			// "cluster/svm/volume" or "cluster/volume" (names repeat across clusters and SVMs)
			cl, svm, vol := "", "", name
			if p := strings.Split(name, "/"); len(p) == 3 {
				cl, svm, vol = p[0], p[1], p[2]
			} else if len(p) == 2 {
				cl, vol = p[0], p[1]
			}
			got, err := t.WINAVolumes(ctx, []string{vol}, cl, svm)
			if err != nil {
				return nil, err
			}
			for _, o := range got {
				addObj(o)
				found = true
			}
		}
		if !found && kind == "" {
			vms = append(vms, name)
			continue
		}
		if !found {
			missing = append(missing, raw)
		}
	}
	if len(vms) > 0 {
		m, got, in, err := t.WIVMBacking(ctx, vms)
		if err != nil {
			return nil, err
		}
		if len(got) < len(uniq(append([]string(nil), vms...))) {
			have := map[string]bool{}
			for _, v := range got {
				have[v] = true
			}
			for _, v := range vms {
				if !have[v] {
					missing = append(missing, v)
				}
			}
		}
		if len(got) > 0 {
			out.Resolved = append(out.Resolved, wiVMResolved(got, in, len(m)))
			if err := backing(m); err != nil {
				return nil, err
			}
		}
	}
	if len(missing) > 0 {
		return nil, toolErr{"not found: " + strings.Join(uniq(missing), ", ")}
	}
	if len(objs) > wiMaxObjects {
		return nil, toolErr{fmt.Sprintf("%d groups and volumes: at most %d in one scenario", len(objs), wiMaxObjects)}
	}
	return objs, nil
}

// wiTarget is where move, clone or new lands.
type wiTarget struct {
	platform, system, pool string
}

func (s *Server) wiParseTarget(ctx context.Context, t *topology.Snapshot, target string, pools []Pool) (wiTarget, error) {
	if target == "" {
		return wiTarget{}, nil
	}
	sys, pool, hasPool := strings.Cut(target, "/")
	arrays, err := t.WIArrays(ctx)
	if err != nil {
		return wiTarget{}, err
	}
	if !hasPool {
		var hit []string
		for _, a := range arrays {
			if strings.EqualFold(a, sys) || isDigits(strings.TrimPrefix(sys, "…")) && strings.HasSuffix(a, strings.TrimPrefix(sys, "…")) {
				hit = append(hit, a)
			}
		}
		switch len(hit) {
		case 1:
			return wiTarget{platform: "powermax", system: hit[0]}, nil
		case 0:
			return wiTarget{}, toolErr{"unknown target array " + strconv.Quote(target) + " (PowerFlex: system/pool, ONTAP: cluster/aggregate)"}
		}
		return wiTarget{}, toolErr{"target " + strconv.Quote(target) + " matches several arrays: " + strings.Join(hit, ", ")}
	}
	for _, p := range pools {
		if strings.EqualFold(p.Array, sys) && strings.EqualFold(p.Name, pool) {
			return wiTarget{platform: p.Platform, system: p.Array, pool: p.Name}, nil
		}
	}
	for _, a := range arrays {
		if strings.EqualFold(a, sys) {
			return wiTarget{platform: "powermax", system: a, pool: pool}, nil
		}
	}
	return wiTarget{}, toolErr{"unknown target pool " + strconv.Quote(target)}
}

// wiPools is the Capacity page's pools (same cache).
func (s *Server) wiPools() ([]Pool, error) {
	v, err := s.capCache.get("90d", func() (*capacityResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		resp := s.loadCapacity(ctx, "90d", 90, time.Now())
		if len(resp.Errors) == len(capacitySources) {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err != nil {
		return nil, err
	}
	return v.Pools, nil
}

func (s *Server) whatIf(ctx context.Context, t *topology.Snapshot, in WhatIfReq, now time.Time) (*WhatIfResp, error) {
	t0 := time.Now()
	out := &WhatIfResp{Action: in.Action, Rows: []WIRow{}, Limits: map[string][2]float64{
		"pool": {poolFullWarn * 100, poolFullCrit * 100}, "fedir": {lim().DirBusyWarn, lim().DirBusyBad},
		"feport": {lim().FEBusyWarn, lim().FEBusyBad}, "isl": {lim().PortWarn, lim().PortBad}, "wp": {wpWarn, wpBad}}}
	pools, perr := s.wiPools()
	if perr != nil {
		out.Errors = append(out.Errors, "capacity: "+perr.Error())
	}
	objs, err := s.wiResolve(ctx, t, in, out)
	if err != nil {
		return nil, err
	}
	tg, err := s.wiParseTarget(ctx, t, in.Target, pools)
	if err != nil {
		return nil, err
	}
	for _, o := range objs {
		if in.Action == "move" && tg.platform != "" && platformOfKind(o.Kind) != tg.platform {
			return nil, toolErr{fmt.Sprintf("%s is on %s; the target %s is %s: SANset simulates moves within one platform", o.Name, platformLabel[platformOfKind(o.Kind)], in.Target, platformLabel[tg.platform])}
		}
		if in.Action == "move" && o.Kind == "sg" && o.System == tg.system {
			return nil, toolErr{o.Name + " is already on " + o.System}
		}
	}
	out.Model = wiModel(in)
	if in.Action == "new" && tg.system == "" {
		return s.wiPlace(ctx, t, in, pools, out, t0)
	}

	// Load of each object: hour-of-week p95 IOPS and MB/s.
	loads := make([]WIObjectLoad, len(objs))
	var sgArr, sgIDs []string
	for i, o := range objs {
		loads[i] = WIObjectLoad{WIObject: o}
		if o.Kind == "sg" {
			sgArr, sgIDs = append(sgArr, o.System), append(sgIDs, o.Name)
		}
	}
	gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	var gIOPS, gMBs map[string]*howProf
	var gW, gAll, srdf map[string]float64
	var pfIOPS, naIOPS map[string]*howProf
	var errs []string
	note := func(what string, err error) {
		if err != nil {
			errs = append(errs, what+": "+err.Error())
		}
	}
	var fns []func()
	if len(sgIDs) > 0 {
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(sgArr)), metricRE(uniq(sgIDs)))
		fns = append(fns,
			func() {
				var e error
				gIOPS, e = s.howQuery(ctx, "max by (array, id) (quantile_over_time(0.95, sanset_powermax_storage_group_host_ios"+sel+"[1h]))", now, gkey)
				note("group IOPS", e)
			},
			func() {
				var e error
				gMBs, e = s.howQuery(ctx, "max by (array, id) (quantile_over_time(0.95, sanset_powermax_storage_group_host_mbs"+sel+"[1h]))", now, gkey)
				note("group MB/s", e)
			},
			func() {
				var e error
				gW, e = s.instantSum(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_writes"+sel+"[28d]))", gkey)
				note("group writes", e)
			},
			func() {
				var e error
				gAll, e = s.instantSum(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[28d]))", gkey)
				note("group IOPS average", e)
			},
			func() {
				ss := fmt.Sprintf("{array=~%s,sg=~%s}", metricRE(uniq(sgArr)), metricRE(uniq(sgIDs)))
				var e error
				srdf, e = s.instant(ctx, "max by (array, sg, rdf_group, mode) (last_over_time(sanset_powermax_srdf_state"+ss+"[2h]))", func(l map[string]string) string {
					return l["array"] + "/" + l["sg"] + "\x00" + l["rdf_group"] + "\x00" + l["mode"]
				})
				note("SRDF", e)
			})
	}
	var pfSys, pfVol, naCl, naVol []string
	for _, o := range objs {
		switch o.Kind {
		case "pfvol":
			pfSys, pfVol = append(pfSys, o.System), append(pfVol, o.Name)
		case "navol":
			naCl, naVol = append(naCl, o.System), append(naVol, o.Name)
		}
	}
	if len(pfVol) > 0 {
		fns = append(fns, func() {
			var e error
			pfIOPS, e = s.howQuery(ctx, fmt.Sprintf(`sum by (system, volume) (quantile_over_time(0.95, {__name__=~"sanset_powerflex_volume_(read|write)_iops",system=~%s,volume=~%s}[1h]))`,
				metricRE(uniq(pfSys)), metricRE(uniq(pfVol))), now, func(l map[string]string) string { return l["system"] + "/" + l["volume"] })
			note("PowerFlex IOPS", e)
		})
	}
	if len(naVol) > 0 {
		fns = append(fns, func() {
			var e error
			// By SVM too: volume names repeat across SVMs of one cluster, and
			// a sum without svm added both volumes' IOPS. max by first: two
			// Harvest pollers for one cluster export each volume twice.
			naIOPS, e = s.howQuery(ctx, fmt.Sprintf(`max by (cluster, svm, vserver, volume) (quantile_over_time(0.95, volume_total_ops{cluster=~%s,volume=~%s}[1h]))`,
				metricRE(uniq(naCl)), metricRE(uniq(naVol))), now, func(l map[string]string) string { return naVolKey(withSVMLabel(l)) })
			note("ONTAP IOPS", e)
		})
	}
	parallel(fns...)

	// Flows: load leaving and arriving per array.
	var flows []wiFlow
	involved := map[string]string{} // array -> role
	factor := in.Factor
	for i := range loads {
		l := &loads[i]
		k := l.System + "/" + l.Name
		var iops, mbs *howProf
		switch l.Kind {
		case "sg":
			iops, mbs = gIOPS[k], gMBs[k]
			l.WriteShare = 0.4
			if gAll[k] > 0 {
				l.WriteShare = math.Min(1, gW[k]/gAll[k])
			}
		case "pfvol":
			iops = pfIOPS[k]
		case "navol":
			iops = naIOPS[naVolKey(map[string]string{"cluster": l.System, "svm": l.SVM, "volume": l.Name})]
		}
		if iops != nil {
			if v, _, ok := iops.peak(); ok {
				l.PeakIOPS = &v
			}
		}
		if mbs != nil {
			if v, _, ok := mbs.peak(); ok {
				l.PeakMBs = &v
			}
		}
		if l.Kind != "sg" {
			continue
		}
		if iops == nil {
			out.NotCounted = append(out.NotCounted, fmt.Sprintf("Load of %s: no IOPS history in the last 4 weeks.", l.Name))
			iops = flatProf(0)
		}
		if mbs == nil {
			mbs = flatProf(0)
		}
		iops, mbs = iops.filled(), mbs.filled()
		hosts, err := t.WIGroupHosts(ctx, l.System, l.Name)
		if err != nil {
			return nil, err
		}
		l.Hosts = len(hosts)
		srcLanes, err := t.WILanes(ctx, hosts, l.System)
		if err != nil {
			return nil, err
		}
		src := wiFlow{array: l.System, lanes: srcLanes, iops: iops, mbs: mbs, writeShare: l.WriteShare, what: l.Name}
		src.ports = lanePorts(srcLanes)
		switch in.Action {
		case "scale":
			src.sign = factor - 1
			flows = append(flows, src)
			involved[l.System] = "same"
		case "move", "clone":
			if in.Action == "move" {
				src.sign = -1
				flows = append(flows, src)
				involved[l.System] = "source"
			}
			dstLanes, err := t.WILanes(ctx, hosts, tg.system)
			if err != nil {
				return nil, err
			}
			dst := wiFlow{array: tg.system, lanes: dstLanes, iops: iops, mbs: mbs, writeShare: l.WriteShare, sign: factor, what: l.Name}
			dst.ports = lanePorts(dstLanes)
			flows = append(flows, dst)
			involved[tg.system] = "target"
		}
	}
	if in.Action == "new" {
		lanes, err := s.wiNewLanes(ctx, t, in.Cluster, tg.system, out)
		if err != nil {
			return nil, err
		}
		mbs := in.MBs
		if mbs == 0 && in.IOPS > 0 {
			mbs = in.IOPS * 16 / 1024
			out.Model = append(out.Model, "No MB/s given: 16 KB per I/O assumed for the ISLs.")
		}
		f := wiFlow{array: tg.system, lanes: lanes, ports: lanePorts(lanes), iops: flatProf(in.IOPS), mbs: flatProf(mbs), writeShare: 0.4, sign: 1, what: "the new workload"}
		if tg.platform == "powermax" {
			flows = append(flows, f)
			involved[tg.system] = "target"
		}
	}
	out.Objects = loads

	// Arrays: busy history and coefficients.
	var arrs []string
	for a := range involved {
		arrs = append(arrs, a)
	}
	sort.Strings(arrs)
	ad, aerrs := s.wiArrays(ctx, t, arrs, now, true)
	errs = append(errs, aerrs...)
	var unzoned []string // targets the hosts are not zoned to: the verdict says so, not only a caveat
	for i := range flows {
		f := &flows[i]
		if len(f.ports) == 0 && f.sign > 0 {
			for _, p := range ad[f.array].allPorts {
				f.ports = append(f.ports, p.Port)
			}
			if len(f.ports) > 0 {
				out.NotCounted = append(out.NotCounted, fmt.Sprintf("Hosts of %s are not zoned to %s yet: its load is spread over all %s front-end ports there. Zone them on both fabrics first.",
					f.what, arrayName(f.array), commas(float64(len(f.ports)))))
				if !slices.Contains(unzoned, arrayName(f.array)) {
					unzoned = append(unzoned, arrayName(f.array))
				}
			}
		}
	}
	for _, a := range arrs {
		if ad[a].borrowed {
			out.NotCounted = append(out.NotCounted, "No I/O history on "+arrayName(a)+": its busy per IOPS is the median of the other arrays.")
		}
	}
	rows := wiFERows(flows, ad, involved)
	rows = append(rows, wiWPRows(flows, ad, involved)...)
	mbRows, mbNC := wiFEMBRows(flows, ad, involved)
	rows = append(rows, mbRows...)
	out.NotCounted = append(out.NotCounted, mbNC...)
	isl, nc, ierr := s.wiISLRows(ctx, t, flows, now)
	if ierr != nil {
		errs = append(errs, "ISL: "+ierr.Error())
	}
	rows = append(rows, isl...)
	out.NotCounted = append(out.NotCounted, nc...)
	srdfRows := wiSRDFRows(in, loads, gMBs, srdf)
	rows = append(rows, srdfRows...)
	var repl *replSet
	if len(srdfRows) > 0 || wiHasKind(objs, "navol") {
		repl, _ = s.replCache.get("", func() (*replSet, error) {
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return s.loadReplication(c)
		})
	}
	if n := wiReplNote(loads, srdfRows, repl); n != "" {
		out.NotCounted = append(out.NotCounted, n)
	}
	caps := wiCapRows(in, loads, tg, pools)
	rows = append(caps, rows...)
	if perr == nil {
		for _, o := range loads {
			if o.Kind == "sg" && poolFor(pools, "powermax", o.System, "") == nil {
				out.NotCounted = append(out.NotCounted, "Capacity of "+arrayName(o.System)+": no SRP numbers from Unisphere.")
			}
		}
	}
	if in.Action != "new" && tg.platform != "" && tg.platform != "powermax" || wiHasKind(objs, "pfvol", "navol") {
		out.NotCounted = append(out.NotCounted, "Load on PowerFlex and NetApp is not modelled (no front-end busy to scale): capacity only. Their IOPS are shown.")
	}
	out.Rows = rows
	out.Arrays = wiArrayView(rows, involved, tg)
	out.Errors = append(out.Errors, uniq(errs)...)
	out.Verdict, out.VerdictText = wiVerdict(rows)
	// "Fits" is about load; the steps the move still needs read with it.
	if len(unzoned) > 0 {
		out.VerdictText += " First zone the hosts to " + strings.Join(unzoned, ", ") + " on both fabrics."
	}
	for _, r := range rows {
		if r.Kind == "srdf" && strings.HasPrefix(r.Note, "replication does not move") {
			out.VerdictText += " SRDF does not move with it: plan replication from the target."
			break
		}
	}
	out.NotCounted = uniq(out.NotCounted)
	out.Ms = time.Since(t0).Milliseconds()
	return out, nil
}

func wiHasKind(objs []topology.WIObject, kinds ...string) bool {
	for _, o := range objs {
		for _, k := range kinds {
			if o.Kind == k {
				return true
			}
		}
	}
	return false
}

func platformOfKind(k string) string {
	return map[string]string{"sg": "powermax", "pfvol": "powerflex", "navol": "ontap"}[k]
}

func lanePorts(lanes []topology.WILane) []string {
	var p []string
	for _, l := range lanes {
		p = append(p, l.Port)
	}
	return uniq(p)
}

// wiNewLanes is the new workload's hosts' lanes to the target.
func (s *Server) wiNewLanes(ctx context.Context, t *topology.Snapshot, cluster, array string, out *WhatIfResp) ([]topology.WILane, error) {
	if cluster == "" {
		out.NotCounted = append(out.NotCounted, "No host cluster given: path fit and ISLs are not counted.")
		return nil, nil
	}
	hosts, err := t.WIClusterHosts(ctx, cluster)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return nil, toolErr{"unknown cluster " + strconv.Quote(cluster)}
	}
	return t.WILanes(ctx, hosts, array)
}

// wiArrays reads each array's busy history (hour of week when profiles is
// set, else the 4-week p95 as a flat line) and the 4-week averages the
// coefficients come from. Every query is bounded to the named arrays.
func (s *Server) wiArrays(ctx context.Context, t *topology.Snapshot, arrs []string, now time.Time, profiles bool) (map[string]*wiArrayData, []string) {
	out := map[string]*wiArrayData{}
	if len(arrs) == 0 {
		return out, nil
	}
	for _, a := range arrs {
		out[a] = &wiArrayData{}
		ports, err := t.WIArrayPorts(ctx, a)
		if err == nil {
			out[a].allPorts = ports
		}
	}
	sel := fmt.Sprintf("{array=~%s}", metricRE(arrs))
	key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	akey := func(l map[string]string) string { return l["array"] }
	var ports, dirs, wp, pmb map[string]*howProf
	var iops, sp, sd, wpa map[string]float64
	var errs []string
	note := func(what string, err error) {
		if err != nil {
			errs = append(errs, what+": "+err.Error())
		}
	}
	prof := func(m string, k func(map[string]string) string, into *map[string]*howProf) func() {
		return func() {
			var e error
			if profiles {
				*into, e = s.howQuery(ctx, "max by (array, id) (quantile_over_time(0.95, "+m+sel+"[1h]))", now, k)
			} else {
				var v map[string]float64
				// The busiest hour of 4 weeks: the same number the hour-of-week profile peaks at.
				v, e = s.instant(ctx, "max by (array, id) (max_over_time(quantile_over_time(0.95, "+m+sel+"[1h])[28d:1h]))", k)
				*into = map[string]*howProf{}
				for kk, x := range v {
					(*into)[kk] = flatProf(x)
				}
			}
			note(m, e)
		}
	}
	sum := func(q string, into *map[string]float64) func() {
		return func() {
			var e error
			*into, e = s.instantSum(ctx, q, akey)
			note("4-week average", e)
		}
	}
	parallel(
		prof("sanset_powermax_fe_port_percent_busy", key, &ports),
		prof("sanset_powermax_fe_director_percent_busy", key, &dirs),
		prof("sanset_powermax_fe_port_host_mbs", key, &pmb),
		prof("sanset_powermax_array_percent_cache_wp", akey, &wp),
		sum("sum by (array) (max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[28d])))", &iops),
		sum("sum by (array) (avg_over_time(sanset_powermax_fe_port_percent_busy"+sel+"[28d]))", &sp),
		sum("sum by (array) (avg_over_time(sanset_powermax_fe_director_percent_busy"+sel+"[28d]))", &sd),
		sum("max by (array) (avg_over_time(sanset_powermax_array_percent_cache_wp"+sel+"[28d]))", &wpa),
	)
	for k, p := range ports {
		a, id, _ := strings.Cut(k, "/")
		if d := out[a]; d != nil {
			if d.ports == nil {
				d.ports = map[string]*howProf{}
			}
			d.ports[id] = p
		}
	}
	for k, p := range pmb {
		a, id, _ := strings.Cut(k, "/")
		if d := out[a]; d != nil {
			if d.portMBs == nil {
				d.portMBs = map[string]*howProf{}
			}
			d.portMBs[id] = p
		}
	}
	for k, p := range dirs {
		a, id, _ := strings.Cut(k, "/")
		if d := out[a]; d != nil {
			if d.dirs == nil {
				d.dirs = map[string]*howProf{}
			}
			d.dirs[id] = p
		}
	}
	for a, d := range out {
		d.wp = wp[a]
		d.iops, d.sumPort, d.sumDir = iops[a], sp[a], sd[a]
		d.wpAvg = wpa[a]
	}
	setCoefficients(out)
	return out, errs
}

func wiPtr(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	r := round2(v)
	return &r
}

func pctState(v *float64, warn, bad float64) string {
	switch {
	case v == nil:
		return "nodata"
	case *v >= bad:
		return "bad"
	case *v >= warn:
		return "warn"
	}
	return "ok"
}

// wiFERows: front-end directors and ports the flows touch, before and after.
func wiFERows(flows []wiFlow, ad map[string]*wiArrayData, involved map[string]string) []WIRow {
	type key struct{ array, id string }
	dPort, dDir := map[key]*howProf{}, map[key]*howProf{}
	noCoef := map[string]bool{}
	for _, f := range flows {
		if len(f.ports) == 0 || f.sign == 0 {
			continue
		}
		a := ad[f.array]
		kp, kd := a.kPort(), a.kDir()
		if math.IsNaN(kp) || math.IsNaN(kd) {
			noCoef[f.array] = true
		}
		per := 1 / float64(len(f.ports))
		for _, p := range f.ports {
			pk, dk := key{f.array, p}, key{f.array, director(p)}
			if dPort[pk] == nil {
				dPort[pk] = flatProf(0)
			}
			if dDir[dk] == nil {
				dDir[dk] = flatProf(0)
			}
			if !math.IsNaN(kp) {
				dPort[pk].add(f.iops, f.sign*kp*per)
			}
			if !math.IsNaN(kd) {
				dDir[dk].add(f.iops, f.sign*kd*per)
			}
		}
	}
	var rows []WIRow
	mk := func(kind string, k key, delta *howProf, base map[string]*howProf, warn, bad float64) WIRow {
		label := "FE port " + k.id
		if kind == "fedir" {
			label = "FE director " + k.id
		}
		r := WIRow{Kind: kind, Side: involved[k.array], System: k.array, ID: k.id, Label: label, Unit: "%", Warn: warn, Bad: bad}
		b := base[k.id]
		if b == nil {
			r.State, r.Note = "nodata", "no busy history (Unisphere FEPort/FEDirector)"
			return r
		}
		bv, _, ok := b.peak()
		if !ok {
			r.State = "nodata"
			return r
		}
		r.Before = wiPtr(bv)
		if noCoef[k.array] {
			r.State, r.Note = "nodata", "no IOPS history on this array to scale busy by"
			return r
		}
		after := *b
		after.add(delta, 1)
		for i := range after {
			after[i] = math.Max(0, after[i]) // over 100: the load needs more than the port has
		}
		av, at, _ := after.peak()
		r.After, r.PeakAt = wiPtr(av), hourLabel(at)
		r.State = pctState(r.After, warn, bad)
		return r
	}
	for k, d := range dDir {
		rows = append(rows, mk("fedir", k, d, ad[k.array].dirs, lim().DirBusyWarn, lim().DirBusyBad))
	}
	for k, d := range dPort {
		rows = append(rows, mk("feport", k, d, ad[k.array].ports, lim().FEBusyWarn, lim().FEBusyBad))
	}
	sortRows(rows)
	return rows
}

// wiFEMBRows: throughput (MB/s) on the front-end ports the flows touch, as a share of the port's speed. The busy
// rows above scale with IOPS only, so a few large-block streams (backup, analytics) can fill a port they never
// show. Port speed is the logged-in MDS port's (the array's own is not read): unknown speed gives no number, and
// the note says so. MB/s is read plus write against one direction of the link: it errs high.
func wiFEMBRows(flows []wiFlow, ad map[string]*wiArrayData, involved map[string]string) ([]WIRow, []string) {
	type key struct{ array, id string }
	delta := map[key]*howProf{}
	for _, f := range flows {
		if len(f.ports) == 0 || f.sign == 0 || f.mbs == nil {
			continue
		}
		per := 1 / float64(len(f.ports))
		for _, p := range f.ports {
			k := key{f.array, p}
			if delta[k] == nil {
				delta[k] = flatProf(0)
			}
			delta[k].add(f.mbs, f.sign*per)
		}
	}
	var rows []WIRow
	var nc []string
	noSpeed, noMBs := map[string]bool{}, map[string]bool{}
	for k, d := range delta {
		a := ad[k.array]
		if a == nil {
			continue
		}
		speed := 0.0
		for _, p := range a.allPorts {
			if p.Port == k.id {
				speed = max(speed, fcSpeed(p.Speed))
			}
		}
		if speed == 0 {
			noSpeed[k.array] = true
			continue
		}
		b := a.portMBs[k.id]
		if b == nil {
			noMBs[k.array] = true
			continue
		}
		bv, _, ok := b.peak()
		if !ok {
			noMBs[k.array] = true
			continue
		}
		after := *b
		after.add(d, 1)
		for i := range after {
			after[i] = math.Max(0, after[i])
		}
		av, at, _ := after.peak()
		r := WIRow{Kind: "feport", Side: involved[k.array], System: k.array, ID: k.id, Label: "FE port " + k.id + " throughput", Unit: "%",
			Warn: lim().FEBusyWarn, Bad: lim().FEBusyBad, Before: wiPtr(bv / speed * 100), After: wiPtr(av / speed * 100), PeakAt: hourLabel(at)}
		r.State = pctState(r.After, r.Warn, r.Bad)
		r.Note = fmt.Sprintf("%.0f MB/s of %.0f MB/s", av, speed)
		if r.Before != nil && r.After != nil && math.Abs(*r.After-*r.Before) < 0.5 {
			continue // the change does not move it: not listed (as ISLs)
		}
		rows = append(rows, r)
	}
	for _, a := range slices.Sorted(maps.Keys(noSpeed)) {
		nc = append(nc, "Throughput of "+arrayName(a)+" front-end ports not checked: port speed unknown (no MDS port speed for them).")
	}
	for _, a := range slices.Sorted(maps.Keys(noMBs)) {
		if !noSpeed[a] {
			nc = append(nc, "Throughput of "+arrayName(a)+" front-end ports not checked: no MB/s history per port.")
		}
	}
	return rows, nc
}

// sortRows: worst after first, within kind.
func sortRows(rows []WIRow) {
	order := map[string]int{"pool": 0, "fedir": 1, "feport": 2, "wp": 3, "isl": 4, "srdf": 5}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if order[a.Kind] != order[b.Kind] {
			return order[a.Kind] < order[b.Kind]
		}
		side := map[string]int{"target": 0, "same": 0, "source": 1}
		if side[a.Side] != side[b.Side] {
			return side[a.Side] < side[b.Side]
		}
		if va, vb := val(a.After), val(b.After); va != vb {
			return va > vb
		}
		return a.System+a.ID < b.System+b.ID
	})
}

// wiWPRows: cache write pending, in proportion to the array's I/O.
func wiWPRows(flows []wiFlow, ad map[string]*wiArrayData, involved map[string]string) []WIRow {
	delta := map[string]*howProf{}
	for _, f := range flows {
		if f.sign == 0 {
			continue
		}
		a := ad[f.array]
		if delta[f.array] == nil {
			delta[f.array] = flatProf(0)
		}
		if a != nil && a.iops > 0 && a.wpAvg > 0 {
			delta[f.array].add(f.iops, f.sign*a.wpAvg/a.iops)
		}
	}
	var rows []WIRow
	for arr, d := range delta {
		a := ad[arr]
		if a == nil || a.wp == nil {
			continue // not reported: no row (Unisphere Array category)
		}
		r := WIRow{Kind: "wp", Side: involved[arr], System: arr, ID: arr, Label: "Cache write pending", Unit: "%", Warn: wpWarn, Bad: wpBad}
		bv, _, ok := a.wp.peak()
		if !ok {
			continue
		}
		r.Before = wiPtr(bv)
		after := *a.wp
		after.add(d, 1)
		av, at, _ := after.peak()
		r.After, r.PeakAt = wiPtr(math.Max(0, av)), hourLabel(at)
		r.State = pctState(r.After, wpWarn, wpBad)
		r.Note = "write pending grows with the array's I/O"
		rows = append(rows, r)
	}
	sortRows(rows)
	return rows
}

// fcSpeed is a port's line rate in MB/s ("32G" -> 3200), 0 when unknown.
func fcSpeed(s string) float64 {
	s = strings.TrimSpace(strings.ToUpper(s))
	for _, suf := range []string{"GFC", "GBIT/S", "GBPS", "G"} { // "32GFC", "32 Gbit/s", "32 Gbps", "32G"
		if t, ok := strings.CutSuffix(s, suf); ok {
			s = t
			break
		}
	}
	g, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || g <= 0 {
		return 0
	}
	return g * 100
}

// wiISLRows: ISL load on both fabrics for the lanes whose ends are on different switches.
func (s *Server) wiISLRows(ctx context.Context, t *topology.Snapshot, flows []wiFlow, now time.Time) ([]WIRow, []string, error) {
	var nc []string
	type share struct {
		sw   string
		frac float64
		f    *wiFlow
	}
	var shares []share
	switches := map[string]bool{}
	for i := range flows {
		f := &flows[i]
		if f.sign == 0 {
			continue
		}
		if len(f.lanes) == 0 {
			nc = append(nc, fmt.Sprintf("ISLs for %s on %s: not counted (no zoned host paths known).", f.what, arrayName(f.array)))
			continue
		}
		n := float64(len(f.lanes))
		cross := map[string]float64{}
		for _, l := range f.lanes {
			if l.HostSwitch == "" || l.TargetSwitch == "" {
				continue
			}
			if l.HostSwitch != l.TargetSwitch {
				cross[l.HostSwitch] += 1 / n
			}
		}
		for sw, fr := range cross {
			shares = append(shares, share{sw, fr, f})
			switches[sw] = true
		}
	}
	if len(shares) == 0 {
		return nil, nc, nil
	}
	var sws []string
	for sw := range switches {
		sws = append(sws, sw)
	}
	sort.Strings(sws)
	isls, err := t.WIISLs(ctx, sws)
	if err != nil {
		return nil, nc, err
	}
	bySw := map[string][]topology.WIISL{}
	var ports []string
	for _, p := range isls {
		bySw[p.Switch] = append(bySw[p.Switch], p)
		ports = append(ports, p.Port)
	}
	delta := map[string]*howProf{}
	for _, sh := range shares {
		ps := bySw[sh.sw]
		if len(ps) == 0 {
			nc = append(nc, "ISLs of "+sh.sw+": not counted (the topology knows no E or TE ports on it).")
			continue
		}
		for _, p := range ps {
			sp := fcSpeed(p.Speed)
			if sp == 0 {
				nc = append(nc, fmt.Sprintf("ISL %s %s: not counted (speed unknown).", p.Switch, p.Port))
				continue
			}
			k := p.Switch + "\x00" + p.Port
			if delta[k] == nil {
				delta[k] = flatProf(0)
			}
			delta[k].add(sh.f.mbs, sh.f.sign*sh.frac/float64(len(ps))/sp*100)
		}
	}
	if len(delta) == 0 {
		return nil, nc, nil
	}
	base, err := s.howQuery(ctx, fmt.Sprintf("max by (instance, port) (quantile_over_time(0.95, sanset_mds_port_utilization_ratio{instance=~%s,port=~%s}[1h]))",
		metricRE(sws), metricRE(uniq(ports))), now, func(l map[string]string) string { return l["instance"] + "\x00" + l["port"] })
	if err != nil {
		return nil, nc, err
	}
	fab := map[string]string{}
	for _, p := range isls {
		fab[p.Switch+"\x00"+p.Port] = p.Fabric
	}
	var rows []WIRow
	small := 0
	for k, d := range delta {
		sw, port, _ := strings.Cut(k, "\x00")
		r := WIRow{Kind: "isl", Side: "path", System: sw, ID: port, Fabric: fab[k], Label: "ISL " + sw + " " + port, Unit: "%", Warn: lim().PortWarn, Bad: lim().PortBad}
		b := base[k]
		if b == nil {
			r.State, r.Note = "nodata", "no utilisation history"
			rows = append(rows, r)
			continue
		}
		bv, _, ok := b.peak()
		if !ok {
			continue
		}
		// The metric is a 0-1 ratio by definition; scaling here (not in the query,
		// not by guessing from its size) keeps an idle ISL at 0.8% from reading 80%.
		const scale = 100.0
		bb := *b
		for i := range bb {
			bb[i] *= scale
		}
		bv *= scale
		r.Before = wiPtr(bv)
		bb.add(d, 1)
		av, at, _ := bb.peak()
		r.After, r.PeakAt = wiPtr(math.Max(0, av)), hourLabel(at)
		r.State = pctState(r.After, lim().PortWarn, lim().PortBad)
		if math.Abs(av-bv) < 0.5 {
			small++
			continue
		}
		rows = append(rows, r)
	}
	if small > 0 {
		nc = append(nc, fmt.Sprintf("%s on the paths change by less than 0.5%% at their busiest hour: not listed.", nWord(small, "ISL")))
	}
	sortRows(rows)
	return rows, nc, nil
}

// wiReplNote: one line when the scenario touches replicated storage (an SRDF group, or an ONTAP volume that is a
// SnapMirror source or destination): the replication links' bandwidth is not collected (no RDF port or intercluster
// LIF speed), so whether the link carries the change is not checked. "" when nothing replicated is touched.
func wiReplNote(loads []WIObjectLoad, srdfRows []WIRow, repl *replSet) string {
	kinds := map[string]bool{}
	if len(srdfRows) > 0 {
		kinds["SRDF"] = true
	}
	if repl != nil {
		for _, l := range loads {
			if l.Kind != "navol" {
				continue
			}
			v := l.SVM + ":" + l.Name
			for _, it := range repl.Items {
				if it.Kind == "snapmirror" && (it.Object == v || it.Source == v || it.Source == l.SVM+":") {
					kinds["SnapMirror"] = true
				}
			}
		}
	}
	if len(kinds) == 0 {
		return ""
	}
	return "Replication link not checked (" + strings.Join(slices.Sorted(maps.Keys(kinds)), " and ") + "): link speed is not read, so compare the change's MB/s with the link."
}

// wiSRDFRows: the replicated groups' write MB/s on their RDF links.
func wiSRDFRows(in WhatIfReq, loads []WIObjectLoad, gMBs map[string]*howProf, srdf map[string]float64) []WIRow {
	var rows []WIRow
	keys := make([]string, 0, len(srdf))
	for k := range srdf {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := strings.SplitN(k, "\x00", 3)
		gk, rdfg, mode := p[0], p[1], p[2]
		var ws float64 = 0.4
		for _, l := range loads {
			if l.System+"/"+l.Name == gk {
				ws = l.WriteShare
			}
		}
		arr, sg, _ := strings.Cut(gk, "/")
		r := WIRow{Kind: "srdf", Side: "source", System: arr, ID: rdfg, Label: fmt.Sprintf("SRDF group %s (%s): writes of %s", rdfg, mode, sg), Unit: "MB/s", State: "info"}
		m := gMBs[gk]
		if m == nil {
			r.State, r.Note = "nodata", "no MB/s history"
			rows = append(rows, r)
			continue
		}
		bv, _, _ := m.peak()
		before := bv * ws
		r.Before = wiPtr(before)
		switch in.Action {
		case "scale":
			r.After = wiPtr(before * in.Factor)
			r.Note = "link capacity is not read: compare with the RDF links' rated speed"
		case "move":
			r.After = wiPtr(0)
			r.Note = "replication does not move with the group: plan SRDF from the target array"
		default:
			r.After = r.Before
			r.Note = "the copy is not replicated"
		}
		rows = append(rows, r)
	}
	return rows
}

func poolFor(pools []Pool, platform, system, name string) *Pool {
	var best *Pool
	for i := range pools {
		p := &pools[i]
		if p.Platform != platform || !strings.EqualFold(p.Array, system) || name != "" && !strings.EqualFold(p.Name, name) {
			continue
		}
		if best == nil || p.Total-p.Used > best.Total-best.Used {
			best = p
		}
	}
	return best
}

// wiCapRows: pool used % and runway before and after.
func wiCapRows(in WhatIfReq, loads []WIObjectLoad, tg wiTarget, pools []Pool) []WIRow {
	type pk struct{ platform, system, pool string }
	delta := map[pk]float64{}
	role := map[pk]string{}
	if in.Action == "new" && tg.system != "" {
		k := pk{tg.platform, tg.system, tg.pool}
		delta[k] += in.SizeGB * (1 << 30)
		role[k] = "target"
	}
	for _, l := range loads {
		plat := platformOfKind(l.Kind)
		src := pk{plat, l.System, l.Pool}
		if plat == "powermax" {
			src.pool = ""
		}
		b := float64(l.Alloc)
		switch in.Action {
		case "move":
			delta[src] -= b
			role[src] = "source"
			fallthrough
		case "clone":
			k := pk{tg.platform, tg.system, tg.pool}
			delta[k] += b
			role[k] = "target"
		case "scale":
			if _, ok := delta[src]; !ok {
				delta[src] = 0
				role[src] = "same"
			}
		}
	}
	var rows []WIRow
	for k, d := range delta {
		p := poolFor(pools, k.platform, k.system, k.pool)
		name := k.pool
		if p != nil {
			name = p.Name
		}
		r := WIRow{Kind: "pool", Side: role[k], System: k.system, ID: name, Label: "Pool " + name + " used", Unit: "%", Warn: poolFullWarn * 100, Bad: poolFullCrit * 100}
		if p == nil || p.Total <= 0 {
			r.State, r.Note = "nodata", "no capacity numbers for this pool"
			rows = append(rows, r)
			continue
		}
		used := math.Max(0, p.Used+d) // a move cannot take out more than the pool holds
		r.Before, r.After = wiPtr(p.Used/p.Total*100), wiPtr(used/p.Total*100)
		if p.GrowthPerDay > 0 {
			r.DaysBefore = wiPtr(math.Max(0, (p.Total-p.Used)/p.GrowthPerDay))
			r.DaysAfter = wiPtr(math.Max(0, (p.Total-used)/p.GrowthPerDay))
		}
		r.State = pctState(r.After, r.Warn, r.Bad)
		switch {
		case r.DaysAfter != nil && *r.DaysAfter <= runwayCrit:
			r.State = "bad"
		case r.DaysAfter != nil && *r.DaysAfter <= runwayWarn && r.State == "ok":
			r.State = "warn"
		}
		r.Note = fmt.Sprintf("%s %s", map[bool]string{true: "+", false: "−"}[d >= 0], wiBytes(math.Abs(d)))
		if in.Action == "clone" && r.Side == "target" {
			r.Note += " (a full copy; a SnapVX or thin clone takes less)"
		}
		if in.Action == "scale" {
			r.Note = "scaling the load does not change capacity"
		}
		if p.Stale {
			r.Note += "; pool numbers are old (source not answering)"
		}
		rows = append(rows, r)
	}
	sortRows(rows)
	return rows
}

func wiBytes(b float64) string {
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", b/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.0f GB", b/(1<<30))
	}
	return fmt.Sprintf("%.0f MiB", b/(1<<20))
}

// wiArrayView is the per-array summary: the worst row of each kind.
func wiArrayView(rows []WIRow, involved map[string]string, tg wiTarget) []WIArray {
	by := map[string]*WIArray{}
	var order []string
	get := func(sys, role string) *WIArray {
		if a, ok := by[sys]; ok {
			return a
		}
		plat := "powermax"
		if tg.system == sys && tg.platform != "" {
			plat = tg.platform
		}
		a := &WIArray{Platform: plat, System: sys, Role: role, State: "ok"}
		by[sys] = a
		order = append(order, sys)
		return a
	}
	worse := func(cur **float64, v *float64) {
		if v != nil && (*cur == nil || *v > **cur) {
			*cur = v
		}
	}
	for _, r := range rows {
		if r.Kind == "isl" || r.Kind == "srdf" {
			continue
		}
		a := get(r.System, r.Side)
		switch r.Kind {
		case "pool":
			a.Pool = r.ID
			worse(&a.CapBefore, r.Before)
			worse(&a.CapAfter, r.After)
		case "fedir":
			worse(&a.DirBefore, r.Before)
			worse(&a.DirAfter, r.After)
		case "feport":
			worse(&a.PortBefore, r.Before)
			worse(&a.PortAfter, r.After)
		}
		if stateRank(r.State) > stateRank(a.State) {
			a.State = r.State
		}
	}
	out := make([]WIArray, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		ro := map[string]int{"source": 0, "same": 0, "target": 1}
		return ro[out[i].Role] < ro[out[j].Role]
	})
	return out
}

func stateRank(s string) int {
	return map[string]int{"ok": 1, "warn": 2, "bad": 3}[s]
}

// wiVerdict: over when any resource ends over its bad limit and got worse,
// tight on a warning, fits otherwise.
func wiVerdict(rows []WIRow) (string, string) {
	var bad, warn []WIRow
	known, loadRows, loadKnown := 0, 0, 0
	// Per array or switch: its load rows that could gain load and none has a
	// number. Unchecked, so not "fits" (a lighter source must not cover for it).
	seen, got := map[string]bool{}, map[string]bool{}
	var blind []string
	for _, r := range rows {
		isLoad := r.Kind == "fedir" || r.Kind == "feport" || r.Kind == "wp" || r.Kind == "isl"
		if isLoad {
			loadRows++
		}
		if isLoad && r.Side != "source" {
			k := r.Kind[:1] + r.System // wp and fe rows of one array count together
			if r.Kind == "fedir" || r.Kind == "feport" || r.Kind == "wp" {
				k = "a" + r.System
			}
			if r.After != nil {
				got[k] = true
			} else if !seen[k] {
				seen[k] = true
				blind = append(blind, k)
			}
		}
		if r.After == nil {
			continue
		}
		if isLoad {
			loadKnown++
		}
		known++
		if r.Before != nil && *r.After <= *r.Before && r.Kind != "pool" {
			continue // not made worse by the change
		}
		switch r.State {
		case "bad":
			bad = append(bad, r)
		case "warn":
			warn = append(warn, r)
		}
	}
	var unchecked []string
	for _, k := range blind {
		if !got[k] && len(unchecked) < 3 {
			unchecked = append(unchecked, arrayName(k[1:]))
		}
	}
	desc := func(r WIRow) string {
		s := fmt.Sprintf("%s on %s reaches %s%s", r.Label, arrayName(r.System), fmtVal(*r.After, r.Unit), atHour(r.PeakAt))
		if r.Kind == "pool" && r.DaysAfter != nil && (r.State == "bad" || r.State == "warn") && *r.After < r.Warn {
			s = fmt.Sprintf("%s on %s is full in %.0f days", r.Label, arrayName(r.System), *r.DaysAfter)
		}
		lim := r.Bad
		if r.State == "warn" {
			lim = r.Warn
		}
		if lim > 0 {
			s += fmt.Sprintf(" (limit %s)", fmtVal(lim, r.Unit))
		}
		return s
	}
	more := func(n int, what string) string {
		if n > 1 {
			return fmt.Sprintf("; %s more %s", commas(float64(n-1)), what)
		}
		return ""
	}
	switch {
	case len(bad) > 0:
		return "over", "Does not fit: " + desc(bad[0]) + more(len(bad), "over the limit") + "."
	case len(warn) > 0:
		return "tight", "Fits, but tight: " + desc(warn[0]) + more(len(warn), "past the warning") + "."
	case known == 0:
		return "unknown", "Not enough data to project: no busy or capacity numbers for these arrays."
	case len(unchecked) > 0:
		// One target array with no busy numbers must not hide behind the source
		// getting lighter: a move to it is not "Fits".
		return "unknown", "Not enough data to say if the load fits: no busy numbers for " + strings.Join(unchecked, ", ") + "; the rest stays under its limits."
	case loadRows > 0 && loadKnown == 0:
		// Capacity alone must not read as "Fits": the load rows have no history.
		return "unknown", "Not enough data to say if the load fits: no IOPS history for the directors and ports involved, so only capacity could be checked."
	}
	return "fits", "Fits: every resource stays under its warning limit at its busiest hour."
}

func atHour(h string) string {
	if h == "" {
		return ""
	}
	return " at " + h
}

func fmtVal(v float64, unit string) string {
	if unit == "%" {
		return fmt.Sprintf("%.0f%%", v)
	}
	return fmt.Sprintf("%.0f %s", v, unit)
}

func wiModel(in WhatIfReq) []string {
	m := []string{
		"Load: each group's IOPS and MB/s at every hour of the week (p95 of the last 4 weeks), so peaks add up only when they meet.",
		"Front-end busy grows with IOPS at the array's own rate (its 4-week busy ÷ its 4-week IOPS), spread evenly over the ports the hosts are zoned to. No fixed share, so it errs high.",
		"ISLs: lanes whose host and array port are on different switches cross that host switch's ISLs (no FSPF routes read).",
		"Capacity: what the objects hold in the pool; runway at the pool's 90-day growth.",
		fmt.Sprintf("Limits from Settings: director %.0f/%.0f%%, port %.0f/%.0f%%, ISL %.0f/%.0f%%; pool %.0f/%.0f%% or %.0f/%.0f days.",
			lim().DirBusyWarn, lim().DirBusyBad, lim().FEBusyWarn, lim().FEBusyBad, lim().PortWarn, lim().PortBad, poolFullWarn*100, poolFullCrit*100, runwayWarn, runwayCrit),
	}
	switch in.Action {
	case "scale":
		m = append(m, fmt.Sprintf("Scale: the groups' load x%.2g on the ports and directors they use now.", in.Factor))
	case "clone":
		m = append(m, fmt.Sprintf("Clone: a full copy on the target, running x%.2g of the source's load through the same hosts.", in.Factor))
	case "move":
		m = append(m, "Move: the load leaves the source ports and lands on the target's ports zoned to the same hosts.")
	case "new":
		m = append(m, "New workload: a flat load (the same every hour) added at the busiest hour of each resource.")
	}
	return m
}

// wiPlace ranks every PowerMax array (and the PowerFlex and ONTAP pools on
// capacity alone) for a new workload: headroom left after placing it and
// whether the cluster's hosts are zoned to the array on both fabrics.
func (s *Server) wiPlace(ctx context.Context, t *topology.Snapshot, in WhatIfReq, pools []Pool, out *WhatIfResp, t0 time.Time) (*WhatIfResp, error) {
	arrs, err := t.WIArrays(ctx)
	if err != nil {
		return nil, err
	}
	if len(arrs) > wiMaxArrays {
		arrs = arrs[:wiMaxArrays]
	}
	var hosts []int64
	fit := map[string]int{}
	var lanes []topology.WILane
	if in.Cluster != "" {
		hosts, err = t.WIClusterHosts(ctx, in.Cluster)
		if err != nil {
			return nil, err
		}
		if len(hosts) == 0 {
			return nil, toolErr{"unknown cluster " + strconv.Quote(in.Cluster)}
		}
		if fit, err = t.WIHostArrays(ctx, hosts); err != nil {
			return nil, err
		}
		if lanes, err = t.WILanes(ctx, hosts, ""); err != nil {
			return nil, err
		}
	} else {
		out.NotCounted = append(out.NotCounted, "No host cluster given: path fit is not checked.")
	}
	site := ""
	if in.Site != "" {
		n, ok := t.HasSite(ctx, in.Site)
		if !ok {
			return nil, toolErr{"unknown site " + strconv.Quote(in.Site)}
		}
		site = n
	}
	// Only storage the cluster's vCenter reaches at its site (whatif_sites.go).
	sc, err := placeScope(ctx, t, hosts, fit, site, arrs)
	if err != nil {
		return nil, err
	}
	if sc.on {
		n := len(arrs)
		arrs = slices.DeleteFunc(arrs, func(a string) bool { return !sc.ok("powermax", a) })
		left := n - len(arrs)
		for _, p := range pools {
			if p.Platform != "powermax" && p.Total > 0 && !sc.ok(p.Platform, p.Array) {
				left++
			}
		}
		out.Scope = &WIScope{VCenters: sc.vcs, Site: sc.site, Left: left}
		where := "site " + sc.site
		if len(sc.vcs) > 0 {
			where = strings.Join(sc.vcs, ", ") + " (storage its hosts see or are zoned to"
			if sc.site != "" {
				where += ", at site " + sc.site
			}
			where += ")"
		}
		out.Model = append(out.Model, "Placement stays in "+where+": other storage is not offered.")
	}
	if sc.note != "" {
		out.NotCounted = append(out.NotCounted, sc.note)
	}
	zoned := map[string][]string{}
	for _, l := range lanes {
		zoned[l.Array] = append(zoned[l.Array], l.Port)
	}
	ad, errs := s.wiArrays(ctx, t, arrs, time.Now(), false)
	out.Errors = append(out.Errors, errs...)
	var cands []WICandidate
	for _, a := range arrs {
		d := ad[a]
		c := WICandidate{WIArray: WIArray{Platform: "powermax", System: a, Role: "candidate", State: "ok"}}
		ports := uniq(zoned[a])
		switch {
		case len(hosts) == 0:
			c.Fit = "n/a"
		case fit[a+"\x00A"] == len(hosts) && fit[a+"\x00B"] == len(hosts):
			c.Fit, c.FitNote = "both", fmt.Sprintf("all %s hosts zoned on fabric A and B", commas(float64(len(hosts))))
		case fit[a+"\x00A"]+fit[a+"\x00B"] > 0:
			c.Fit, c.FitNote = "one", fmt.Sprintf("zoned: %s hosts on A, %s on B of %s", commas(float64(fit[a+"\x00A"])), commas(float64(fit[a+"\x00B"])), commas(float64(len(hosts))))
		default:
			c.Fit, c.FitNote = "none", "not zoned to this cluster: zoning and masking needed"
		}
		if len(ports) == 0 {
			for _, p := range d.allPorts {
				ports = append(ports, p.Port)
			}
		}
		head := math.Inf(1)
		var why []string
		consider := func(after *float64, warn, bad float64, label string) {
			if after == nil {
				return
			}
			if *after >= warn && c.State == "ok" {
				c.State = "warn"
			}
			h := (bad - *after) / bad * 100
			if h < head {
				head = h
				why = []string{fmt.Sprintf("%s %s after", label, fmtVal(*after, "%"))}
			}
			if *after >= bad {
				c.State = "bad"
			}
		}
		if p := poolFor(pools, "powermax", a, ""); p != nil && p.Total > 0 {
			c.Pool = p.Name
			c.CapBefore = wiPtr(p.Used / p.Total * 100)
			c.CapAfter = wiPtr((p.Used + in.SizeGB*(1<<30)) / p.Total * 100)
			consider(c.CapAfter, poolFullWarn*100, poolFullCrit*100, "pool")
		}
		if len(ports) > 0 && in.IOPS > 0 {
			kp, kd := d.kPort(), d.kDir()
			per := in.IOPS / float64(len(ports))
			dirN := map[string]int{}
			for _, p := range ports {
				dirN[director(p)]++
				if b := d.ports[p]; b != nil && !math.IsNaN(kp) {
					bv, _, _ := b.peak()
					worseF(&c.PortBefore, bv)
					worseF(&c.PortAfter, bv+kp*per)
				}
			}
			for dir, n := range dirN {
				if b := d.dirs[dir]; b != nil && !math.IsNaN(kd) {
					bv, _, _ := b.peak()
					worseF(&c.DirBefore, bv)
					worseF(&c.DirAfter, bv+kd*per*float64(n))
				}
			}
			consider(c.DirAfter, lim().DirBusyWarn, lim().DirBusyBad, "director")
			consider(c.PortAfter, lim().FEBusyWarn, lim().FEBusyBad, "port")
		}
		if d.borrowed && in.IOPS > 0 {
			c.FitNote = strings.TrimPrefix(c.FitNote+"; no I/O history here: busy per IOPS borrowed from the other arrays", "; ")
		}
		if math.IsInf(head, 1) {
			c.Headroom, c.State, c.Why = 0, "nodata", "no capacity or busy numbers"
		} else {
			c.Headroom = round2(head)
			c.Why = "tightest: " + strings.Join(why, ", ")
		}
		wiBlindLoad(&c, in.IOPS)
		cands = append(cands, c)
	}
	for _, p := range pools {
		if p.Platform == "powermax" || p.Total <= 0 || !sc.ok(p.Platform, p.Array) {
			continue
		}
		c := WICandidate{WIArray: WIArray{Platform: p.Platform, System: p.Array, Pool: p.Name, Role: "candidate", State: "ok"}, Fit: "n/a",
			FitNote: "load and paths not modelled: capacity only"}
		c.CapBefore = wiPtr(p.Used / p.Total * 100)
		c.CapAfter = wiPtr((p.Used + in.SizeGB*(1<<30)) / p.Total * 100)
		c.Headroom = round2((poolFullCrit*100 - *c.CapAfter) / (poolFullCrit * 100) * 100)
		c.Why = fmt.Sprintf("tightest: pool %s after", fmtVal(*c.CapAfter, "%"))
		c.State = pctState(c.CapAfter, poolFullWarn*100, poolFullCrit*100)
		cands = append(cands, c)
	}
	fitRank := map[string]int{"both": 3, "n/a": 2, "one": 1, "none": 0}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if (a.Platform == "powermax") != (b.Platform == "powermax") {
			return a.Platform == "powermax"
		}
		if ra, rb := placeRank(a.State), placeRank(b.State); ra != rb {
			return ra < rb
		}
		if fitRank[a.Fit] != fitRank[b.Fit] {
			return fitRank[a.Fit] > fitRank[b.Fit]
		}
		return a.Headroom > b.Headroom
	})
	for i := range cands {
		cands[i].Rank = i + 1
	}
	if len(cands) > 30 {
		cands = cands[:30]
	}
	out.Placement = cands
	if out.DSClusters, err = placeDS(ctx, t, sc, cands); err != nil {
		return nil, err
	}
	out.Verdict, out.VerdictText = "unknown", "No candidate with numbers."
	for _, c := range cands {
		if c.State == "nodata" {
			continue
		}
		where := arrayName(c.System)
		if c.Platform != "powermax" {
			where = c.System + "/" + c.Pool
		}
		switch {
		case c.State == "bad":
			out.Verdict, out.VerdictText = "over", "No candidate fits: the best, "+where+", goes over a limit ("+c.Why+")."
		case c.Fit == "none" || c.Fit == "one":
			out.Verdict, out.VerdictText = "tight", fmt.Sprintf("Best headroom on %s (%s), but %s.", where, c.Why, c.FitNote)
		case c.State == "warn":
			out.Verdict, out.VerdictText = "tight", fmt.Sprintf("Best place is %s, but tight: %.0f%% headroom left at the busiest hour (%s).", where, c.Headroom, c.Why)
		default:
			out.Verdict, out.VerdictText = "fits", fmt.Sprintf("Place it on %s: %.0f%% headroom left at the busiest hour (%s).", where, c.Headroom, c.Why)
		}
		break
	}
	for _, d := range out.DSClusters {
		if d.Rank > 0 && !d.Lone && d.Mounted == d.Datastores && out.Verdict != "unknown" {
			out.VerdictText += fmt.Sprintf(" Best datastore cluster in %s: %s.", d.VC, d.Name)
			break
		}
	}
	out.Model = append(out.Model, "Placement: each array's busiest hour of the last 4 weeks (hourly p95) plus the new load, spread over the ports the cluster is zoned to there (all ports if none). Ranked by path fit, then by the smallest headroom left.")
	out.Ms = time.Since(t0).Milliseconds()
	return out, nil
}

// wiBlindLoad: an array with capacity numbers but no director or port busy
// numbers cannot say the IOPS fit, so it is "nodata" (ranked last, never
// "Fits"), not "ok" on capacity alone.
func wiBlindLoad(c *WICandidate, iops float64) {
	if iops > 0 && c.DirAfter == nil && c.PortAfter == nil && c.State != "nodata" {
		c.State = "nodata"
		c.Why = "capacity only (no director or port busy history here to place the IOPS on); " + c.Why
	}
}

// placeRank: candidates that stay under every limit first, then over one, then no numbers.
func placeRank(state string) int {
	return map[string]int{"ok": 0, "warn": 0, "bad": 1, "nodata": 2}[state]
}

func worseF(cur **float64, v float64) {
	if math.IsNaN(v) {
		return
	}
	if *cur == nil || v > **cur {
		*cur = wiPtr(v)
	}
}

// wiVMResolved says how many VMs were simulated. VM names repeat across
// vCenters: a bare name takes every one, so count VMs, not names, and say
// which vCenters ("1 VM" was shown for vm:vm00002 in vc01 and vc02).
func wiVMResolved(got []string, in map[string][]string, backing int) string {
	n := 0
	var many []string
	for _, k := range got {
		n += max(1, len(in[k]))
		if len(in[k]) > 1 {
			many = append(many, fmt.Sprintf("%s is in %s: all are simulated (write vcenter/name for one)", k, strings.Join(in[k], ", ")))
		}
	}
	s := fmt.Sprintf("%s on %s; each whole group is simulated, not only the VM's share.", nWord(n, "VM"), pl(backing, "group or volume", "groups or volumes"))
	if len(many) > 0 {
		s += " " + strings.Join(many, "; ") + "."
	}
	return s
}

// examplesAt drops the examples that name an object or target at another
// site (an example naming nothing known stays).
func examplesAt(ex []WhatIfExample, site string, names map[string]string) []WhatIfExample {
	out := []WhatIfExample{}
	for _, e := range ex {
		vals := append(slices.Clone(e.Req.Objects), e.Req.Target)
		other := false
		for _, v := range vals {
			if at := siteOfName(v, names); at != "" && at != site {
				other = true
			}
		}
		if !other {
			out = append(out, e)
		}
	}
	return out
}

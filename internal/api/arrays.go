package api

// Array pages (docs/arrays.md): one row per PowerMax array, PowerFlex system
// and NetApp cluster on /api/arrays, and everything about one on
// /api/arrays/{name}. Built from what other pages already read: the
// topology's storage tables, the cached capacity, replication, estate and
// health answers, plus one instant query per storage family for latency and
// IOPS now (the same queries Home and Noisy neighbours run). The whole set is
// built once a minute and both endpoints filter it.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/topology"
	"github.com/peleg2312/sanset/internal/weakmap"
)

// ArrayRow is one array on the list (and the head of its page).
type ArrayRow struct {
	topology.ArrayInv
	Label string // "PowerMax 000197900412", "PowerFlex pf-01", "NetApp na-01"
	// NotRead: a source lists this array or cluster but SANset could not read
	// it (docs/unread-arrays.md). Every size and count of the row is then
	// unknown, not zero: the JSON has them null.
	NotRead *topology.ArrayUnread `json:",omitempty"`
	Site    string                `json:",omitempty"` // its data center (docs/sites.md)
	Model   string                `json:",omitempty"` // PowerMax model ("PowerMax 8000"), from sanset_powermax_array_info
	Code    string                `json:",omitempty"` // PowerMax code level (ucode)
	// Capacity: the sum of its pools (SRPs, storage pools, aggregates); Total 0 = not known.
	Used, Total float64
	Pools       int
	DaysLeft    *float64 // the soonest pool to fill
	SoonestPool string   `json:",omitempty"`
	// NoTrend: pools with under 7 days of history (or stale), so no date:
	// "no trend yet", not "not growing", as the Capacity page says.
	NoTrend int `json:",omitempty"`
	// Latency now (15 min) of its storage groups or volumes against THE normal (normal.go).
	IOPS *float64
	// Units: its storage groups (PowerMax), volumes (NetApp, PowerFlex, not
	// snapshots) or views: the list's "Slow now ... of N" and the array
	// page's unit count, one function for both (arrayUnits; the page counts
	// its own list, which a test holds equal).
	UnitCount   int
	Measured    int // groups or volumes with a latency now
	Slow        int // of those, slow (the slow rule of Home)
	Worst       string
	WorstNow    *float64
	WorstNormal *float64
	WorstRatio  float64 `json:",omitempty"`
	// PowerMax front end: the busiest FE director (% busy) and the highest queue use (%).
	Busy  *float64 `json:",omitempty"`
	Queue *float64 `json:",omitempty"`
	Cause string   `json:",omitempty"` // Home's root cause on this array: director | writepend | srdf | array
	// Health score (healthscore.go), when it is computed.
	Score     *int   `json:",omitempty"`
	Color     string `json:",omitempty"`
	Top       string `json:",omitempty"`
	Issues    int    `json:",omitempty"`
	Uncertain bool   `json:",omitempty"`
	// Replication rows on it (SRDF and SnapMirror) and how many are in trouble.
	Repl, ReplCrit, ReplWarn int

	worstSlow bool    // Worst is slow
	worstCmp  float64 // Worst's ratio for ordering (1 without a normal)
}

// ArrayUnitRow is one storage group or volume with its numbers now.
type ArrayUnitRow struct {
	topology.ArrayUnit
	Now, Normal, IOPS *float64
	Ratio             float64 `json:",omitempty"`
	Slow              bool    `json:",omitempty"`
}

// ArrayDirector is one PowerMax FE director.
type ArrayDirector struct {
	ID          string
	Busy, Queue *float64
	Ports       int
}

// ArrayPortRow is one front-end port with its busy % (PowerMax).
type ArrayPortRow struct {
	topology.ArrayFEPort
	Busy *float64 `json:",omitempty"`
}

// ArrayCluster is one compute cluster that uses the array.
type ArrayCluster struct {
	VC, Cluster string // cluster names repeat across vCenters
	Hosts, LUNs int
}

// ArrayPage is /api/arrays/{name}.
type ArrayPage struct {
	ArrayRow
	Units      []ArrayUnitRow // slow first, then worst ratio; at most arrayUnitsMax
	UnitsTotal int
	PoolList   []Pool // History left out
	Directors  []ArrayDirector
	FEPorts    []ArrayPortRow
	Repl       []ReplItem
	Clusters   []ArrayCluster // most hosts first
	Hosts      []topology.ArrayHost
	HostsTotal int
	// SDCs: a PowerFlex system's SDCs, each with the ESXi host it was matched to.
	SDCs   []topology.ArraySDC `json:",omitempty"`
	Health *HealthScore        `json:",omitempty"`

	// MaskingViews: a PowerMax array's masking views (storage group, port
	// group, initiator group), so the Hosts tab links its IG and MV pages.
	MaskingViews []ArrayMaskingView `json:",omitempty"`

	// ReplSince: for each replicated group in trouble (SRDF suspended, failed
	// or partitioned), the first sample in that state in the last 7 days
	// (unix seconds), keyed by storage group.
	ReplSince map[string]float64 `json:",omitempty"`
	// NotRead pages: what is known from the other side (devices ESXi and
	// OpenShift see that point at the array, and the hosts using them).
	UnreadLUNs      []topology.UnreadLUN `json:",omitempty"`
	UnreadLUNsTotal int                  `json:",omitempty"`
	Errors          []string
	At              time.Time
	// Same: every array that carries this name (a NetApp cluster and a
	// PowerFlex system both "dc1-01", the same name at two sites), this one included.
	// Empty when the name is unique.
	Same []ArrayRef `json:",omitempty"`
	// NetApp: disks, aggregate and RAID state, HA pairs and LUN volumes that fill (netapp_ha.go).
	NetApp *NAArrayHealth `json:",omitempty"`
}

// ArrayRef names one array unambiguously: platform, name and site.
type ArrayRef struct{ Platform, Name, Site string }

type arraysResp struct {
	Arrays []ArrayRow
	Total  int // before the platform filter
	Counts map[string]int
	Errors []string
	At     time.Time
}

const (
	arrayUnitsMax = 500
	arrayHostsMax = 200
)

// arrayHealthKind maps the platform to the health score's kind.
var arrayHealthKind = map[string]string{topology.PlatPowerMax: hkPowerMax, topology.PlatPowerFlex: hkPowerFlex, topology.PlatONTAP: hkNetApp}

var arrayPlatLabel = map[string]string{topology.PlatPowerMax: "PowerMax", topology.PlatPowerFlex: "PowerFlex", topology.PlatONTAP: "NetApp", topology.PlatVAST: "VAST"}

// unitStat is one group or volume's numbers now.
type unitStat struct {
	now, normal, iops *float64
}

// arraySet is everything both endpoints filter, built once a minute.
type arraySet struct {
	rows   []ArrayRow
	units  map[string]map[string]unitStat // platform\x00array -> unit id -> numbers
	dirs   map[string]map[string]*ArrayDirector
	ports  map[string]float64 // array\x00port -> % busy
	pools  map[string][]Pool
	repl   map[string][]ReplItem
	health map[string]*HealthScore // platform\x00array (with deductions)
	since  map[string]float64      // array\x00sg -> SRDF trouble since (unix seconds)
	errors []string
	at     time.Time
}

var arrayCaches weakmap.Map[Server, *cache[*arraySet]] // not kept past its server

func (s *Server) arrayCache() *cache[*arraySet] {
	return arrayCaches.LoadOrStore(s, &cache[*arraySet]{})
}

// arrayInv is the topology's array list, kept per snapshot.
func (s *Server) arrayInv(t *topology.Snapshot) ([]topology.ArrayInv, error) {
	v, err := s.pageCache.get(t, "arrays-inv", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return t.ArrayInventory(ctx)
	})
	if err != nil {
		return nil, err
	}
	return v.([]topology.ArrayInv), nil
}

func (s *Server) arraysFor(t *topology.Snapshot) (*arraySet, error) {
	sha, _ := s.Snaps.Info()
	return s.arrayCache().get("arrays|"+sha, held(s.Snaps, t, func() (*arraySet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadArrays(ctx, t)
	}))
}

// arrayData is what buildArrays reads: pure inputs, for tests.
type arrayData struct {
	inv                 []topology.ArrayInv
	now, iops           [4]map[string]float64 // by family (sg, pflex, ontap, vast), keyed system\x00id
	normal              func(kind, system, id string) (float64, bool)
	dirBusy, dirQ, port map[string]float64 // array\x00id
	capr                *capacityResp
	repl                *replSet
	est                 *Estate
	health              *healthSet
	site                map[string]string // platform\x00name -> site
	model               map[string]string // PowerMax array -> model\x00ucode
	versions            map[string]string // platform\x00name -> software version (advEstate, the shared resolver)
	since               map[string]float64
	unread              []topology.ArrayUnread // listed by a source, not read
}

func (s *Server) loadArrays(ctx context.Context, t *topology.Snapshot) (*arraySet, error) {
	inv, err := s.arrayInv(t)
	if err != nil {
		return nil, err
	}
	d := arrayData{inv: inv, normal: func(string, string, string) (float64, bool) { return 0, false }, site: map[string]string{}}
	for plat, kind := range map[string]string{topology.PlatPowerMax: topology.SiteArray, topology.PlatPowerFlex: topology.SitePFlex, topology.PlatONTAP: topology.SiteONTAP} {
		for n, st := range t.SiteMap(ctx, kind) {
			d.site[plat+"\x00"+n] = st
		}
	}
	d.unread, _ = t.UnreadArrays(ctx)
	var errs []string
	var mu sync.Mutex
	note := func(what string, err error) {
		if err != nil {
			mu.Lock()
			errs = append(errs, what+": "+err.Error())
			mu.Unlock()
		}
	}
	if s.Metrics == nil {
		errs = append(errs, "metrics store not configured: inventory only")
	} else {
		two := func(a, b string) func(map[string]string) string {
			return func(l map[string]string) string { return l[a] + "\x00" + l[b] }
		}
		// Read and write asked apart and added in Go (instantAdd): the same
		// numbers the PowerFlex system, pool and volume pages add up.
		iopsQ := [][]string{
			{"max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[15m]))"},
			{"max by (system, volume) (avg_over_time(sanset_powerflex_volume_read_iops[15m]))", "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_iops[15m]))"},
			// NetApp: volume total ops, each volume once (two pollers do not double it): the one
			// IOPS definition of the SVM, aggregate and volume pages (obj_netapp.go), so the
			// array is never below its SVM or aggregate (UX audit F58).
			{"max by (cluster, svm, volume) (avg_over_time(volume_total_ops[15m]))"},
			{"max by (cluster, volume) (avg_over_time(sanset_vast_volume_read_iops[15m]))", "max by (cluster, volume) (avg_over_time(sanset_vast_volume_write_iops[15m]))"},
		}
		var norms *latNorms
		loads := []func(){
			func() {
				// THE normal (normal.go): the same one the health score,
				// Insights and the object pages say "× its normal" against.
				norms = s.latNormsOf(ctx)
				note("normals", norms.err)
			},
			func() {
				var err error
				d.dirBusy, err = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_director_percent_busy[15m]))", two("array", "id"))
				note("FE directors", err)
			},
			func() {
				m, err := s.instant(ctx, "max by (array, model, ucode) (last_over_time(sanset_powermax_array_info[3h]))",
					func(l map[string]string) string { return l["array"] + "\x00" + l["model"] + "\x00" + l["ucode"] })
				note("array models", err)
				d.model = map[string]string{}
				for k := range m {
					arr, rest, _ := strings.Cut(k, "\x00")
					d.model[arr] = rest
				}
			},
			func() {
				// Software versions from the one resolver (advisory_estate.go): the
				// PowerMax code, PowerFlex system version and ONTAP release in the
				// array header are the ones Advisories and Interop match (WP8 F48).
				est, err := s.advEstate(ctx)
				note("versions", err)
				if est != nil {
					d.versions = arrayVersions(est.objects)
				}
			},
			func() {
				// When each SRDF group in trouble got there: its first sample in a bad state.
				var err error
				d.since, err = s.instant(ctx, `min by (array, sg) (tfirst_over_time(sanset_powermax_srdf_state{state=~"(?i)(suspended|failed|partitioned|split|invalid).*"}[7d]))`, two("array", "sg"))
				note("SRDF since", err)
			},
			func() {
				var err error
				d.dirQ, err = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_director_queue_depth_utilization[15m]))", two("array", "id"))
				note("FE director queues", err)
			},
			func() {
				var err error
				d.port, err = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy[15m]))", two("array", "id"))
				note("FE ports", err)
			},
			func() {
				var err error
				d.capr, err = s.capCache.getFresh("90d", func() (*capacityResp, error) {
					c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					return s.loadCapacity(c, "90d", 90, time.Now()), nil
				})
				note("capacity", err)
			},
			func() {
				var err error
				d.repl, err = s.replCache.getFresh("", func() (*replSet, error) {
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					return s.loadReplication(c)
				})
				note("replication", err)
			},
		}
		for i, f := range baseFamilies {
			loads = append(loads, func() {
				var err error
				d.now[i], err = s.instant(ctx, f.nowQuery(), f.key)
				note(f.Label+" latency", err)
			}, func() {
				// IOPS keys match the family's: system\x00id.
				d.iops[i], _ = s.instantAdd(ctx, f.key, iopsQ[i]...)
				if i == 2 {
					// A NetApp cluster with no volume_* numbers (Harvest without the
					// volume object) falls back to its LUNs' sum, each LUN once; a
					// cluster never mixes the two definitions.
					lun, _ := s.instant(ctx, "sum by (cluster, svm, volume) ("+naLUNOnce("avg_over_time", "lun_total_ops", "", "15m")+")", f.key)
					if d.iops[i] == nil {
						d.iops[i] = map[string]float64{}
					}
					have := map[string]bool{}
					for k := range d.iops[i] {
						have[strings.SplitN(k, "\x00", 2)[0]] = true
					}
					for k, v := range lun {
						if _, ok := d.iops[i][k]; !ok && !have[strings.SplitN(k, "\x00", 2)[0]] {
							d.iops[i][k] = v
						}
					}
				}
			})
		}
		parallel(loads...)
		d.normal = norms.get
		// Health and Home's causes: only when already computed (both take
		// seconds cold); otherwise start them and show the rest now.
		sha, _ := s.Snaps.Info()
		if s.healthCache.peek(sha) {
			d.health, _ = s.health(t)
		} else {
			go s.health(t)
		}
		if k := "estate|" + s.freshSig(); s.estateCache.peek(k) {
			d.est, _ = s.estateFor(t, false)
		}
	}
	set := buildArrays(d)
	set.errors = append(set.errors, errs...)
	if d.capr != nil {
		set.errors = append(set.errors, d.capr.Errors...)
	}
	return set, nil
}

// buildArrays joins the inventory with the numbers. Pure, for tests.
func buildArrays(d arrayData) *arraySet {
	set := &arraySet{units: map[string]map[string]unitStat{}, dirs: map[string]map[string]*ArrayDirector{}, ports: d.port,
		pools: map[string][]Pool{}, repl: map[string][]ReplItem{}, health: map[string]*HealthScore{}, since: d.since, at: time.Now().UTC()}
	if set.ports == nil {
		set.ports = map[string]float64{}
	}
	family := map[string]int{topology.PlatPowerMax: 0, topology.PlatPowerFlex: 1, topology.PlatONTAP: 2, topology.PlatVAST: 3}
	byKey := map[string]*ArrayRow{}
	inv := slices.Clone(d.inv)
	// Systems the metrics know and the topology does not (NetApp clusters
	// when Harvest's labels were not read into it): a row of their own.
	known := map[string]bool{}
	for _, a := range inv {
		known[a.Platform+"\x00"+a.Name] = true
	}
	extra := func(plat, sys string) {
		if sys != "" && !known[plat+"\x00"+sys] {
			known[plat+"\x00"+sys] = true
			inv = append(inv, topology.ArrayInv{Platform: plat, Name: sys})
		}
	}
	for plat, fi := range family {
		for k := range d.now[fi] {
			sys, _, _ := strings.Cut(k, "\x00")
			extra(plat, sys)
		}
	}
	if d.capr != nil {
		for _, p := range d.capr.Pools {
			extra(p.Platform, p.Array)
		}
	}
	unread := map[string]*topology.ArrayUnread{}
	for i := range d.unread {
		u := &d.unread[i]
		unread[u.Platform+"\x00"+u.Array] = u
		if !known[u.Platform+"\x00"+u.Array] {
			known[u.Platform+"\x00"+u.Array] = true
			inv = append(inv, topology.ArrayInv{Platform: u.Platform, Name: u.Array, Source: u.Source})
		}
	}
	for _, a := range inv {
		r := ArrayRow{ArrayInv: a, Label: arrayPlatLabel[a.Platform] + " " + a.Name, Site: d.site[a.Platform+"\x00"+a.Name], NotRead: unread[a.Platform+"\x00"+a.Name],
			UnitCount: arrayUnits(a)}
		if m, ok := d.model[a.Name]; ok && a.Platform == topology.PlatPowerMax {
			model, code, _ := strings.Cut(m, "\x00")
			r.Model, r.Code = strings.ReplaceAll(model, "_", " "), code
		}
		if v := d.versions[a.Platform+"\x00"+a.Name]; v != "" {
			r.Code = v
		}
		set.rows = append(set.rows, r)
	}
	for i := range set.rows {
		r := &set.rows[i]
		byKey[r.Platform+"\x00"+r.Name] = r
	}
	// Latency and IOPS by group or volume.
	for plat, fi := range family {
		f := baseFamilies[fi]
		for k, now := range d.now[fi] {
			sys, id, _ := strings.Cut(k, "\x00")
			r := byKey[plat+"\x00"+sys]
			if r == nil {
				continue
			}
			u := unitStat{now: fp(now)}
			if io, ok := d.iops[fi][k]; ok {
				u.iops = fp(io)
			}
			nrm, known := d.normal(f.Kind, sys, id)
			if known {
				u.normal = fp(nrm)
			}
			key := plat + "\x00" + sys
			if set.units[key] == nil {
				set.units[key] = map[string]unitStat{}
			}
			set.units[key][id] = u
			r.Measured++
			if r.Volumes == 0 && r.Groups < r.Measured {
				r.Groups = r.Measured // known from the metrics only
			}
			slow := slowRule(now, nrm, known)
			if slow {
				r.Slow++
			}
			ratio := 1.0
			if known && now >= 1 {
				ratio = normRatio(now, nrm)
			}
			if worseUnit(slow, ratio, now, r) {
				r.Worst, r.WorstNow, r.WorstNormal, r.worstSlow, r.worstCmp = id, fp(now), u.normal, slow, ratio
				r.WorstRatio = 0
				if known {
					r.WorstRatio = ratio
				}
			}
		}
		for k, io := range d.iops[fi] {
			sys, _, _ := strings.Cut(k, "\x00")
			if r := byKey[plat+"\x00"+sys]; r != nil {
				r.IOPS = fp(io + deref(r.IOPS))
			}
		}
	}
	// PowerMax front end.
	for k, v := range d.dirBusy {
		arr, id, _ := strings.Cut(k, "\x00")
		dirOf(set, arr, id).Busy = fp(round2(v))
		if r := byKey[topology.PlatPowerMax+"\x00"+arr]; r != nil && (r.Busy == nil || v > *r.Busy) {
			r.Busy = fp(round2(v))
		}
	}
	for k, v := range d.dirQ {
		arr, id, _ := strings.Cut(k, "\x00")
		dirOf(set, arr, id).Queue = fp(round2(v))
		if r := byKey[topology.PlatPowerMax+"\x00"+arr]; r != nil && (r.Queue == nil || v > *r.Queue) {
			r.Queue = fp(round2(v))
		}
	}
	if d.est != nil {
		for _, a := range d.est.Arrays {
			if r := byKey[topology.PlatPowerMax+"\x00"+a.Array]; r != nil {
				r.Cause = a.Cause
			}
		}
	}
	// Capacity.
	if d.capr != nil {
		for _, p := range d.capr.Pools {
			key := p.Platform + "\x00" + p.Array
			r := byKey[key]
			if r == nil {
				continue
			}
			p.History = nil
			set.pools[key] = append(set.pools[key], p)
			r.Pools++
			r.Used += p.Used
			r.Total += p.Total
			if p.New || p.Stale {
				r.NoTrend++
			}
			if p.DaysLeft != nil && (r.DaysLeft == nil || *p.DaysLeft < *r.DaysLeft) {
				r.DaysLeft, r.SoonestPool = p.DaysLeft, p.Name
			}
		}
	}
	// Replication: rows where the array is the system (or the SRDF remote).
	if d.repl != nil {
		for _, it := range d.repl.Items {
			if it.Kind == "snapshots" {
				continue
			}
			plat := topology.PlatPowerMax
			if it.Kind == "snapmirror" {
				plat = topology.PlatONTAP
			}
			for _, sys := range uniq([]string{it.System, it.Remote, it.SourceCluster}) {
				key := plat + "\x00" + sys
				r := byKey[key]
				if r == nil || sys == "" {
					continue
				}
				set.repl[key] = append(set.repl[key], it)
				r.Repl++
				switch it.Severity {
				case "crit":
					r.ReplCrit++
				case "warn":
					r.ReplWarn++
				}
			}
		}
	}
	// Health scores.
	if d.health != nil {
		for i := range set.rows {
			r := &set.rows[i]
			o := d.health.by[hkey(arrayHealthKind[r.Platform], r.Name)]
			if o == nil {
				continue
			}
			set.health[r.Platform+"\x00"+r.Name] = o
			sc := o.Score
			r.Score, r.Color, r.Top, r.Issues, r.Uncertain = &sc, o.Color, o.Top, o.Issues, o.Uncertain
		}
	}
	for i := range set.rows {
		if r := &set.rows[i]; pmaxNoPerf(*r) {
			r.Uncertain = true // its score has no latency or busy to judge: never a clean green
		}
	}
	slices.SortStableFunc(set.rows, arrayOrder)
	return set
}

// worseUnit: slow beats not slow, then the higher ratio, then the higher
// latency (as worseGroup on Home).
func worseUnit(slow bool, ratio, now float64, r *ArrayRow) bool {
	if r.WorstNow == nil {
		return true
	}
	if slow != r.worstSlow {
		return slow
	}
	if ratio != r.worstCmp {
		return ratio > r.worstCmp
	}
	return now > *r.WorstNow
}

func dirOf(set *arraySet, arr, id string) *ArrayDirector {
	m := set.dirs[arr]
	if m == nil {
		m = map[string]*ArrayDirector{}
		set.dirs[arr] = m
	}
	if m[id] == nil {
		m[id] = &ArrayDirector{ID: id}
	}
	return m[id]
}

// arrayOrder: worst first. The health score when known, then slow groups,
// the worst ratio, the soonest pool to fill, then platform and name.
func arrayOrder(a, b ArrayRow) int {
	sc := func(r ArrayRow) int {
		if r.Score == nil {
			return 101
		}
		return *r.Score
	}
	days := func(r ArrayRow) float64 {
		if r.DaysLeft == nil {
			return 1e9
		}
		return *r.DaysLeft
	}
	// Poor health first, then arrays not read (a gap to close), then the rest.
	rank := func(r ArrayRow) int {
		switch {
		case r.Color == "poor":
			return 0
		case r.NotRead != nil:
			return 1
		}
		return 2
	}
	return cmp.Or(
		cmp.Compare(rank(a), rank(b)),
		cmp.Compare(sc(a), sc(b)),
		cmp.Compare(b.Slow, a.Slow),
		cmp.Compare(b.ReplCrit, a.ReplCrit),
		cmp.Compare(b.WorstRatio, a.WorstRatio),
		cmp.Compare(days(a), days(b)),
		cmp.Compare(a.Platform, b.Platform),
		cmp.Compare(a.Name, b.Name),
	)
}

// arrays answers /api/arrays?platform=&q=.
func (s *Server) arrays(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	set, err := s.arraysFor(ref.Snap)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	site, err := siteParam(w, r, ref.Snap)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, nullNotRead(filterArrays(set, r.URL.Query().Get("platform"), r.URL.Query().Get("q"), site), listNullFields, "Arrays"))
}

// filterArrays keeps the rows on platform plat matching q; with a site, only
// that site's arrays (Total and Counts too).
func filterArrays(set *arraySet, plat, q, site string) *arraysResp {
	q = strings.ToLower(strings.TrimSpace(q))
	out := &arraysResp{Arrays: []ArrayRow{}, Counts: map[string]int{}, Errors: set.errors, At: set.at}
	if out.Errors == nil {
		out.Errors = []string{}
	}
	for _, r := range set.rows {
		if site != "" && r.Site != site {
			continue
		}
		out.Total++
		out.Counts[r.Platform]++
		if plat != "" && r.Platform != plat || q != "" && !strings.Contains(strings.ToLower(r.Name+" "+r.Label+" "+r.Site+" "+r.Model+" "+notReadText(r)), q) {
			continue
		}
		out.Arrays = append(out.Arrays, r)
	}
	return out
}

// array answers /api/arrays/{name}?platform= (platform only when two platforms share a name).
func (s *Server) array(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	set, err := s.arraysFor(t)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	name, plat, site := r.PathValue("name"), normPlatform(r.URL.Query().Get("platform")), r.URL.Query().Get("site")
	var row *ArrayRow
	var same []ArrayRef
	// A system name held at two sites is "name@site" in every key (topology/
	// samesys.go, metrics/netappsites.go); the bare name an old link carries
	// opens the first of them (or the one at ?site=), and every page of
	// them lists the others.
	baseOf := func(n string) string {
		if i := strings.LastIndex(n, "@"); i > 0 {
			return n[:i]
		}
		return n
	}
	for i := range set.rows {
		x := &set.rows[i]
		if x.Name != name && baseOf(x.Name) != baseOf(name) {
			continue
		}
		same = append(same, ArrayRef{x.Platform, x.Name, x.Site})
		if row == nil && (x.Name == name || baseOf(name) == name) && (plat == "" || x.Platform == plat) && (site == "" || x.Site == site) {
			row = x
		}
	}
	if len(same) < 2 {
		same = nil
	}
	if row == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no array, PowerFlex system or NetApp cluster named %s", name))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if row.NotRead != nil {
		ud, err := t.UnreadArrayDetail(ctx, row.Platform, row.Name, arrayUnitsMax)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("query failed: "+err.Error()))
			return
		}
		pg := arrayPage(set, *row, &topology.ArrayDetail{ArrayInv: row.ArrayInv, Units: []topology.ArrayUnit{}, Ports: []topology.ArrayFEPort{}, Hosts: ud.Hosts})
		pg.UnreadLUNs, pg.UnreadLUNsTotal = ud.LUNs, ud.LUNsTotal
		writeJSON(w, nullNotRead(pg, pageNullFields, ""))
		return
	}
	det, err := t.ArrayPage(ctx, row.ArrayInv)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("query failed: "+err.Error()))
		return
	}
	pg := arrayPage(set, *row, det)
	pg.Same = same
	if row.Platform == topology.PlatPowerFlex {
		if sdcs, err := t.ArraySDCs(ctx, row.Name); err != nil {
			pg.Errors = append(pg.Errors, "SDC list: "+err.Error())
		} else {
			pg.SDCs = sdcs
		}
	}
	if row.Platform == topology.PlatPowerMax {
		pg.MaskingViews = arrayMaskingViews(ctx, t, row.Name)
	}
	if row.Platform == topology.PlatONTAP {
		pg.NetApp = s.naArrayHealth(ctx, row.Name)
	}
	writeJSON(w, pg)
}

// normPlatform accepts the spellings people and links use for a platform.
func normPlatform(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	switch p {
	case "netapp", "ontap":
		return topology.PlatONTAP
	case "scaleio", "vxflex":
		return topology.PlatPowerFlex
	case "pmax", "vmax":
		return topology.PlatPowerMax
	}
	return p
}

// arrayPage joins one array's inventory with the set's numbers. Pure, for tests.
func arrayPage(set *arraySet, row ArrayRow, det *topology.ArrayDetail) *ArrayPage {
	key := row.Platform + "\x00" + row.Name
	p := &ArrayPage{ArrayRow: row, Units: []ArrayUnitRow{}, PoolList: set.pools[key], Directors: []ArrayDirector{}, FEPorts: []ArrayPortRow{},
		Repl: set.repl[key], Clusters: []ArrayCluster{}, Hosts: []topology.ArrayHost{}, Health: set.health[key], Errors: set.errors, At: set.at}
	if p.PoolList == nil {
		p.PoolList = []Pool{}
	}
	if p.Repl == nil {
		p.Repl = []ReplItem{}
	}
	if p.Errors == nil {
		p.Errors = []string{}
	}
	for _, it := range p.Repl {
		if v, ok := set.since[it.System+"\x00"+it.Object]; ok && it.Kind == "srdf" && it.Severity != "ok" {
			if p.ReplSince == nil {
				p.ReplSince = map[string]float64{}
			}
			p.ReplSince[it.Object] = v
		}
	}
	stats := set.units[key]
	for _, u := range det.Units {
		x := ArrayUnitRow{ArrayUnit: u}
		if st, ok := stats[u.ID]; ok {
			x.Now, x.Normal, x.IOPS = st.now, st.normal, st.iops
			x.Slow = slowRule(*st.now, deref(st.normal), st.normal != nil)
			if st.normal != nil && *st.now >= 1 {
				x.Ratio = normRatio(*st.now, *st.normal)
			}
		}
		p.Units = append(p.Units, x)
	}
	// Groups or volumes with numbers the topology does not list.
	have := map[string]bool{}
	for _, u := range det.Units {
		have[u.ID] = true
	}
	for id, st := range stats {
		if have[id] {
			continue
		}
		x := ArrayUnitRow{ArrayUnit: topology.ArrayUnit{ID: id}, Now: st.now, Normal: st.normal, IOPS: st.iops}
		x.Slow = slowRule(*st.now, deref(st.normal), st.normal != nil)
		if st.normal != nil && *st.now >= 1 {
			x.Ratio = normRatio(*st.now, *st.normal)
		}
		p.Units = append(p.Units, x)
	}
	slices.SortStableFunc(p.Units, func(a, b ArrayUnitRow) int {
		bv := func(v bool) int {
			if v {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(bv(a.Slow), bv(b.Slow)), cmp.Compare(b.Ratio, a.Ratio), cmp.Compare(deref(b.Now), deref(a.Now)),
			cmp.Compare(deref(b.IOPS), deref(a.IOPS)), cmp.Compare(a.ID, b.ID))
	})
	p.UnitsTotal = len(p.Units)
	p.UnitCount = p.UnitsTotal // the page's own list (topology units plus any with numbers only)
	if len(p.Units) > arrayUnitsMax {
		p.Units = p.Units[:arrayUnitsMax]
	}
	// Front end: ports (one row per login) with their busy %, directors with their port count.
	dirs := set.dirs[row.Name]
	nPorts := map[string]map[string]bool{}
	for _, fe := range det.Ports {
		x := ArrayPortRow{ArrayFEPort: fe}
		if row.Platform == topology.PlatPowerMax {
			if v, ok := set.ports[row.Name+"\x00"+fe.Port]; ok {
				x.Busy = fp(round2(v))
			}
			if nPorts[fe.Director] == nil {
				nPorts[fe.Director] = map[string]bool{}
			}
			nPorts[fe.Director][fe.Port] = true
		}
		p.FEPorts = append(p.FEPorts, x)
	}
	if pmaxNoPerf(row) {
		p.Errors = append(slices.Clone(p.Errors), "No performance numbers for array "+row.Name+" in the last 15 minutes: Unisphere refused them "+
			"(array not registered for performance, or no role on it) or the pull is behind (see Settings > Sources). Latency, IOPS and busy are unknown, not zero.")
	}
	if row.Platform == topology.PlatPowerMax && len(det.Ports) == 0 && row.Volumes > 0 {
		// The port list was not read: the ports with numbers still show
		// (no WWPN or switch), and the page says why (docs/vendor/powermax-e2e.md).
		p.Errors = append(slices.Clone(p.Errors), topology.NotePortsUnread(row.Name)+": front-end ports below come from the performance numbers only, with no WWPN or switch port.")
		for k, v := range set.ports {
			if a, port, _ := strings.Cut(k, "\x00"); a == row.Name {
				dir, _, _ := strings.Cut(port, ":")
				p.FEPorts = append(p.FEPorts, ArrayPortRow{ArrayFEPort: topology.ArrayFEPort{Port: port, Director: dir}, Busy: fp(round2(v))})
				if nPorts[dir] == nil {
					nPorts[dir] = map[string]bool{}
				}
				nPorts[dir][port] = true
			}
		}
		slices.SortFunc(p.FEPorts, func(a, b ArrayPortRow) int { return cmp.Compare(a.Port, b.Port) })
	}
	if row.Platform == topology.PlatPowerMax {
		seen := map[string]bool{}
		for id, dr := range dirs {
			x := *dr
			x.Ports = len(nPorts[id])
			p.Directors = append(p.Directors, x)
			seen[id] = true
		}
		for id, ps := range nPorts {
			if !seen[id] {
				p.Directors = append(p.Directors, ArrayDirector{ID: id, Ports: len(ps)})
			}
		}
		slices.SortFunc(p.Directors, func(a, b ArrayDirector) int {
			return cmp.Or(cmp.Compare(deref(b.Busy), deref(a.Busy)), cmp.Compare(a.ID, b.ID))
		})
		// Busiest ports first; ports with no number keep their order after them.
		slices.SortStableFunc(p.FEPorts, func(a, b ArrayPortRow) int {
			return cmp.Compare(deref(b.Busy), deref(a.Busy))
		})
	}
	// Hosts and clusters.
	cl := map[[2]string]*ArrayCluster{}
	for _, h := range det.Hosts {
		k := [2]string{h.VC, h.Cluster}
		c := cl[k]
		if c == nil {
			c = &ArrayCluster{VC: h.VC, Cluster: h.Cluster}
			cl[k] = c
		}
		c.Hosts++
		c.LUNs = max(c.LUNs, h.LUNs)
	}
	for _, c := range cl {
		p.Clusters = append(p.Clusters, *c)
	}
	slices.SortFunc(p.Clusters, func(a, b ArrayCluster) int {
		return cmp.Or(cmp.Compare(b.Hosts, a.Hosts), cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.VC, b.VC))
	})
	p.HostsTotal = len(det.Hosts)
	p.Hosts = det.Hosts
	if len(p.Hosts) > arrayHostsMax {
		p.Hosts = p.Hosts[:arrayHostsMax]
	}
	return p
}

// pmaxNoPerf: a PowerMax array with devices but no number at all now (no
// group or device latency, no IOPS, no director busy): its performance was
// refused or not pulled, so its quiet page must not read as healthy.
func pmaxNoPerf(r ArrayRow) bool {
	return r.Platform == topology.PlatPowerMax && r.Volumes > 0 && r.Measured == 0 && r.IOPS == nil && r.Busy == nil && r.Queue == nil
}

// notReadText: the row's not-read words, so a search for the reason finds it.
func notReadText(r ArrayRow) string {
	if r.NotRead == nil {
		return ""
	}
	return "not read " + r.NotRead.State + " " + r.NotRead.Reason
}

// Fields of a not-read array that are unknown, not zero: null in the JSON
// (the page's Clusters, Hosts and Repl are lists of what is known, kept).
var (
	listNullFields = []string{"Groups", "Volumes", "LUNs", "Snapshots", "Bytes", "Hosts", "Clusters", "NoNAA", "Ports", "Used", "Total", "Pools",
		"Measured", "Slow", "Repl", "ReplCrit", "ReplWarn"}
	pageNullFields = []string{"Groups", "Volumes", "LUNs", "Snapshots", "Bytes", "Ports", "Used", "Total", "Pools", "Measured", "Slow", "ReplCrit", "ReplWarn"}
)

// nullNotRead turns v into its JSON form with the unknown fields of every
// not-read row null: v itself (a page), or its list under key (arraysResp).
func nullNotRead(v any, fields []string, key string) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return v
	}
	null := func(o map[string]any) {
		if o["NotRead"] == nil {
			return
		}
		for _, f := range fields {
			if _, ok := o[f]; ok {
				o[f] = nil
			}
		}
	}
	if key == "" {
		null(m)
		return m
	}
	rows, _ := m[key].([]any)
	for _, r := range rows {
		if o, ok := r.(map[string]any); ok {
			null(o)
		}
	}
	return m
}

// arrayUnits is an array's unit count on the arrays list and the array page:
// storage groups (PowerMax), volumes (NetApp; PowerFlex without snapshots,
// which the page counts apart), VAST block volumes and views.
func arrayUnits(a topology.ArrayInv) int {
	switch a.Platform {
	case topology.PlatPowerFlex:
		return a.Volumes
	case topology.PlatVAST:
		return a.Volumes + a.Groups
	}
	return a.Groups
}

// arrayVersions: platform\x00name -> version from the resolver's objects
// (ONTAP: the cluster's node releases, "9.15.1P2" or "9.14.1P3, 9.15.1P2").
func arrayVersions(objs []advisory.Object) map[string]string {
	out := map[string]string{}
	ontap := map[string][]string{}
	for _, o := range objs {
		if o.Version == "" {
			continue
		}
		switch o.Product {
		case "powermax":
			out[topology.PlatPowerMax+"\x00"+o.Name] = o.Version
		case "powerflex":
			out[topology.PlatPowerFlex+"\x00"+o.Name] = o.Version
		case "ontap":
			if !slices.Contains(ontap[o.Where], o.Version) {
				ontap[o.Where] = append(ontap[o.Where], o.Version)
			}
		}
	}
	for c, vs := range ontap {
		slices.Sort(vs)
		out[topology.PlatONTAP+"\x00"+c] = strings.Join(vs, ", ")
	}
	return out
}

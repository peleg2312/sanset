package api

// Noisy neighbours: shared resources under stress, who is taking them over
// (greedy) and who is hurt (victims), like DII's "Shared Resources Under
// Stress". Resources: PowerMax arrays (the SRP), front-end directors and
// ports (from zoning: each storage group's hosts and the array ports they are
// zoned to), and PowerFlex storage pools.
//
// Rules (Settings > Thresholds):
//   - greedy: IOPS at least iops_jump x its 7-day median and 1,000 above it;
//   - victim: write latency over slow_ms and slow_ratio x its normal (the
//     stored 4-week baseline), and not greedy itself;
//   - a director or port is under stress at its "warning" % busy; an array
//     when its pool response time is 2x normal and over 3 ms; a PowerFlex pool
//     while it rebuilds. An array or pool also counts when it has both a
//     greedy member and a victim.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Consumer is a storage group or PowerFlex volume on a shared resource.
type Consumer struct {
	Kind       string  // sg | pflex | navol (ONTAP volume) | host (ESXi host behind an ISL)
	System     string  // PowerMax array, PowerFlex system, ONTAP cluster or vCenter
	ID         string  // storage group, volume, "svm/volume" or host
	Unit       string  // of IOPS and IOPSNormal: "" = IOPS, "%" = the host's switch port utilisation
	IOPS       float64 // last 15 minutes
	IOPSNormal float64 // 7-day median
	Share      float64 // of the resource's IOPS now, 0-1
	LatMs      float64 // write latency, last 15 minutes (a host: the mean of its VMs)
	LatNormal  float64 // 4-week normal; 0 = not known
	VMs        int     // VMs on it (greedy and victims only)
}

// Stress is what makes a resource busy.
type Stress struct {
	Label       string // "Director % busy", "Pool response time", "Rebuild"
	Unit        string // % | ms | B/s
	Now, Normal float64
	Warn, Bad   bool
	Note        string
}

// Resource is one shared resource with its greedy members and victims.
type Resource struct {
	Kind         string // array | director | port | pool | aggr | isl
	Platform     string // powermax | powerflex | ontap | mds
	System       string // array, PowerFlex system, ONTAP cluster or switch
	Fabric       string `json:",omitempty"` // an ISL's fabric
	ID           string // director "FA-1D", port "FA-1D:4", pool or aggregate name, ISL port; "" for an array
	Stress       *Stress
	Members      int     // groups or volumes sharing it
	IOPS         float64 // their total now
	Greedy       []Consumer
	Top          []Consumer // biggest users now (when nobody grew)
	Victims      []Consumer // worst first, at most 10
	VictimsTotal int
	Verdict      string
	score        float64
}

type neighboursResp struct {
	Resources             []Resource
	Arrays, Pools, Groups int // how much was looked at
	Aggrs, ISLs           int // ONTAP aggregates and ISL ports looked at
	Unmapped              int // storage groups whose front-end ports are unknown (not zoned to ESXi hosts)
	SlowMs, SlowRatio     float64
	IOPSJump              float64
	Errors                []string
	At                    time.Time
}

func (s *Server) neighbours(w http.ResponseWriter, r *http.Request) {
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
	t := ref.Snap
	v, err := s.neighCache.get("all", held(s.Snaps, t, func() (*neighboursResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		return s.loadNeighbours(ctx, t)
	}))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, v)
}

// neighbourData is everything the rules read, keyed "system\x00id".
type neighbourData struct {
	sgLat, sgNorm, sgIO, sgIONorm map[string]float64
	pfLat, pfNorm, pfIO, pfIONorm map[string]float64
	pfPool                        map[string]string  // system\x00volume -> pool
	feBusy, dirBusy               map[string]float64 // array\x00port / array\x00director
	srp, srpNorm                  map[string]float64 // array
	rebuild                       map[string]float64 // system\x00pool, bytes/s
	ports                         map[topology.GroupKey][]string

	// ONTAP, keyed cluster\x00svm/volume (names repeat across clusters).
	naIO, naIONorm, naLat, naNorm map[string]float64
	naAggr                        map[string][]string // volume -> aggregates (a FlexGroup has several)
	aggrHead                      map[string]float64  // cluster\x00aggr: headroom used, % of the optimal point
	// Fabric, keyed switch\x00port.
	islPorts          map[string]string  // ISL ports -> fabric
	portUtil          map[string]float64 // %, last 15 minutes
	portUtilNorm      map[string]float64 // %, 7-day median
	islTxWait         map[string]float64 // % of time at zero Tx credits
	crossing          []topology.ISLHost
	hostLat, hostNorm map[string]float64 // vc\x00host: mean write latency of its VMs, and of their normals
}

func (s *Server) loadNeighbours(ctx context.Context, t *topology.Snapshot) (*neighboursResp, error) {
	d := neighbourData{pfPool: map[string]string{}}
	var errs []error
	add := func(err error, what string) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
		}
	}
	two := func(a, b string) func(map[string]string) string {
		return func(l map[string]string) string { return l[a] + "\x00" + l[b] }
	}
	one := func(a string) func(map[string]string) string {
		return func(l map[string]string) string { return l[a] }
	}
	var base map[string]float64
	var e [16]error
	parallel(
		func() {
			d.ports, e[0] = t.GroupPorts(ctx)
		},
		func() {
			d.sgLat, e[1] = s.instant(ctx, `max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))`, two("array", "id"))
		},
		func() {
			d.sgIO, e[2] = s.instant(ctx, `max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[15m]))`, two("array", "id"))
		},
		func() {
			d.sgIONorm, e[3] = s.instant(ctx, `max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_ios[7d]))`, two("array", "id"))
		},
		func() {
			// The cached stored set (shared with Home and Insights): reading the
			// whole baseline metric again here cost a second multi-megabyte query.
			base, e[4] = s.storedNormals(ctx)
		},
		func() {
			d.feBusy, e[5] = s.instant(ctx, `max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy[15m]))`, two("array", "id"))
		},
		func() {
			d.dirBusy, e[6] = s.instant(ctx, `max by (array, id) (avg_over_time(sanset_powermax_fe_director_percent_busy[15m]))`, two("array", "id"))
		},
		func() {
			d.srp, e[7] = s.instant(ctx, `max by (array) (avg_over_time(sanset_powermax_srp_response_time[15m]))`, one("array"))
		},
		func() {
			d.srpNorm, e[8] = s.instant(ctx, `max by (array) (quantile_over_time(0.5, sanset_powermax_srp_response_time[7d]))`, one("array"))
		},
		func() {
			// The pool label comes along so volumes can be grouped by pool.
			d.pfLat, e[9] = s.instant(ctx, `max by (system, pool, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m]))`, func(l map[string]string) string {
				return l["system"] + "\x00" + l["volume"] + "\x00" + l["pool"]
			})
		},
		func() {
			d.pfIO, e[10] = s.instant(ctx, `max by (system, volume) (avg_over_time(sanset_powerflex_volume_read_iops[15m]) + avg_over_time(sanset_powerflex_volume_write_iops[15m]))`, two("system", "volume"))
		},
		func() {
			d.pfIONorm, e[11] = s.instant(ctx, `max by (system, volume) (quantile_over_time(0.5, sanset_powerflex_volume_read_iops[7d]) + quantile_over_time(0.5, sanset_powerflex_volume_write_iops[7d]))`, two("system", "volume"))
		},
		func() {
			d.rebuild, e[12] = s.instant(ctx, `max by (system, pool) (avg_over_time(sanset_powerflex_pool_rebuild_bytes_per_second[15m]))`, two("system", "pool"))
		},
	)
	names := []string{"storage group map", "storage group latency", "storage group IOPS", "storage group normal IOPS", "baselines",
		"FE ports", "FE directors", "pool response time", "pool normal response time", "PowerFlex latency", "PowerFlex IOPS", "PowerFlex normal IOPS", "PowerFlex rebuild"}
	for i, n := range names {
		add(e[i], n)
	}
	if e[0] != nil {
		return nil, e[0]
	}
	// The pool rides on the latency key; split it off.
	lat := map[string]float64{}
	for k, v := range d.pfLat {
		parts := strings.SplitN(k, "\x00", 3)
		if len(parts) == 3 {
			key := parts[0] + "\x00" + parts[1]
			lat[key] = v
			d.pfPool[key] = parts[2]
		}
	}
	d.pfLat = lat
	d.sgNorm, d.pfNorm = map[string]float64{}, map[string]float64{}
	for k, v := range base {
		kind, rest, _ := strings.Cut(k, "\x00")
		switch kind {
		case "sg":
			d.sgNorm[rest] = v
		case "pflex":
			d.pfNorm[rest] = v
		}
	}
	s.loadMoreNeighbours(ctx, t, &d, add)
	if len(base) == 0 {
		// No stored baselines yet: a 7-day median stands in.
		parallel(func() {
			d.sgNorm, e[13] = s.instant(ctx, `max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time[7d]))`, two("array", "id"))
		}, func() {
			d.pfNorm, e[14] = s.instant(ctx, `max by (system, volume) (quantile_over_time(0.5, sanset_powerflex_volume_write_latency_ms[7d]))`, two("system", "volume"))
		})
		add(e[13], "storage group normal latency")
		add(e[14], "PowerFlex normal latency")
	}
	out := findNeighbours(d, lim().SlowMs, lim().SlowRatio, lim().IOPSJump, lim().DirBusyWarn, lim().DirBusyBad, lim().FEBusyWarn, lim().FEBusyBad)
	for _, err := range errs {
		out.Errors = append(out.Errors, err.Error())
	}
	// VM counts for the groups and volumes shown.
	var groups []topology.GroupKey
	var vols, navols [][2]string
	seen := map[string]bool{}
	for _, r := range out.Resources {
		for _, list := range [][]Consumer{r.Greedy, r.Top, r.Victims} {
			for _, c := range list {
				k := c.Kind + c.System + "\x00" + c.ID
				if seen[k] {
					continue
				}
				seen[k] = true
				switch c.Kind {
				case "sg":
					groups = append(groups, topology.GroupKey{Array: c.System, Group: c.ID})
				case "pflex":
					vols = append(vols, [2]string{c.System, c.ID})
				case "navol":
					navols = append(navols, [2]string{c.System, c.ID})
				}
			}
		}
	}
	var hostVMs map[string][]string
	if x, err := t.CrossingHosts(ctx); err == nil {
		hostVMs = x.VMs
	}
	gv, err := t.GroupVMs(ctx, groups)
	add(err, "VMs per storage group")
	pv, err := t.PoolVolumeVMs(ctx, vols)
	add(err, "VMs per volume")
	nv, err := t.ONTAPVolumeVMs(ctx, navols)
	add(err, "VMs per ONTAP volume")
	for i := range out.Resources {
		r := &out.Resources[i]
		for _, list := range [][]Consumer{r.Greedy, r.Top, r.Victims} {
			for j := range list {
				c := &list[j]
				switch c.Kind {
				case "sg":
					c.VMs = gv[topology.GroupKey{Array: c.System, Group: c.ID}]
				case "pflex":
					c.VMs = pv[[2]string{c.System, c.ID}]
				case "navol":
					c.VMs = nv[[2]string{c.System, c.ID}]
				case "host":
					c.VMs = len(hostVMs[c.System+"/"+c.ID])
				}
			}
		}
	}
	return out, nil
}

// findNeighbours applies the rules. Pure, for tests.
func findNeighbours(d neighbourData, slowMs, slowRatio, jump, dirWarn, dirBad, portWarn, portBad float64) *neighboursResp {
	out := &neighboursResp{Resources: []Resource{}, SlowMs: slowMs, SlowRatio: slowRatio, IOPSJump: jump, At: time.Now().UTC()}
	const minExtra = 1000  // IOPS above normal before a member counts as greedy
	const minExtraPct = 20 // utilisation points above normal before a host port counts as greedy
	member := func(kind, key string, lat, norm, io, ioNorm map[string]float64) Consumer {
		sys, id, _ := strings.Cut(key, "\x00")
		return Consumer{Kind: kind, System: sys, ID: id, IOPS: round2(io[key]), IOPSNormal: round2(ioNorm[key]),
			LatMs: round2(lat[key]), LatNormal: round2(norm[key])}
	}
	greedy := func(c Consumer) bool {
		extra := float64(minExtra)
		if c.Unit == "%" {
			extra = minExtraPct
		}
		return c.IOPSNormal > 0 && c.IOPS >= jump*c.IOPSNormal && c.IOPS-c.IOPSNormal >= extra
	}
	victim := func(c Consumer) bool {
		return c.LatNormal > 0 && c.LatMs >= slowMs && c.LatMs >= slowRatio*c.LatNormal && !greedy(c)
	}
	// build fills a resource from its members; keep says whether to list it.
	build := func(r Resource, members []Consumer) (Resource, bool) {
		r.Members = len(members)
		for _, c := range members {
			r.IOPS += c.IOPS
		}
		r.IOPS = round2(r.IOPS)
		for _, c := range members {
			if r.IOPS > 0 {
				c.Share = math.Round(c.IOPS/r.IOPS*1000) / 1000
			}
			switch {
			case greedy(c):
				r.Greedy = append(r.Greedy, c)
			case victim(c):
				r.Victims = append(r.Victims, c)
			}
		}
		sort.Slice(r.Greedy, func(i, j int) bool {
			return r.Greedy[i].IOPS-r.Greedy[i].IOPSNormal > r.Greedy[j].IOPS-r.Greedy[j].IOPSNormal
		})
		sort.Slice(r.Victims, func(i, j int) bool {
			a, b := r.Victims[i], r.Victims[j]
			return a.LatMs/a.LatNormal > b.LatMs/b.LatNormal
		})
		r.VictimsTotal = len(r.Victims)
		busy := r.Stress != nil && (r.Stress.Warn || r.Stress.Bad)
		if !busy && (len(r.Greedy) == 0 || len(r.Victims) == 0) {
			return r, false
		}
		if busy && r.Kind != "array" && r.Kind != "pool" && len(r.Victims) == 0 && len(r.Greedy) == 0 && !r.Stress.Bad {
			return r, false // a port, director, aggregate or ISL at its warning level, nobody hurt and nobody grew
		}
		if len(r.Greedy) > 5 {
			r.Greedy = r.Greedy[:5]
		}
		if len(r.Victims) > 10 {
			r.Victims = r.Victims[:10]
		}
		if len(r.Greedy) == 0 {
			top := append([]Consumer(nil), members...)
			sort.Slice(top, func(i, j int) bool { return top[i].IOPS > top[j].IOPS })
			for _, c := range top {
				if len(r.Top) == 3 || c.IOPS <= 0 {
					break
				}
				c.Share = math.Round(c.IOPS/math.Max(r.IOPS, 1)*1000) / 1000
				r.Top = append(r.Top, c)
			}
		}
		r.Greedy, r.Victims, r.Top = nonNil(r.Greedy), nonNil(r.Victims), nonNil(r.Top)
		r.score = float64(r.VictimsTotal)*10 + float64(len(r.Greedy))*3
		if busy {
			r.score += 5
		}
		if r.Stress != nil && r.Stress.Bad {
			r.score += 5
		}
		r.Verdict = neighbourVerdict(r)
		return r, true
	}

	// PowerMax: members per array, director and port.
	byArray := map[string][]Consumer{}
	byDir := map[string][]Consumer{}
	byPort := map[string][]Consumer{}
	for k := range d.sgIO {
		c := member("sg", k, d.sgLat, d.sgNorm, d.sgIO, d.sgIONorm)
		byArray[c.System] = append(byArray[c.System], c)
		ports, ok := d.ports[topology.GroupKey{Array: c.System, Group: c.ID}]
		if !ok {
			out.Unmapped++
		}
		dirs := map[string]bool{}
		for _, p := range ports {
			byPort[c.System+"\x00"+p] = append(byPort[c.System+"\x00"+p], c)
			dirs[topology.Director(p)] = true
		}
		for dir := range dirs {
			byDir[c.System+"\x00"+dir] = append(byDir[c.System+"\x00"+dir], c)
		}
	}
	out.Groups = len(d.sgIO)
	out.Arrays = len(byArray)
	listedDir := map[string]bool{}
	for k, members := range byDir {
		busy, ok := d.dirBusy[k]
		if !ok {
			continue
		}
		a, dir, _ := strings.Cut(k, "\x00")
		st := &Stress{Label: "Director busy", Unit: "%", Now: round2(busy), Warn: busy >= dirWarn, Bad: busy >= dirBad}
		if r, keep := build(Resource{Kind: "director", Platform: "powermax", System: a, ID: dir, Stress: st}, members); keep && (st.Warn || st.Bad) {
			out.Resources = append(out.Resources, r)
			listedDir[k] = true
		}
	}
	for k, members := range byPort {
		busy, ok := d.feBusy[k]
		if !ok {
			continue
		}
		a, port, _ := strings.Cut(k, "\x00")
		if listedDir[a+"\x00"+topology.Director(port)] {
			continue // its director is listed already, with the same groups
		}
		st := &Stress{Label: "Port busy", Unit: "%", Now: round2(busy), Warn: busy >= portWarn, Bad: busy >= portBad}
		if r, keep := build(Resource{Kind: "port", Platform: "powermax", System: a, ID: port, Stress: st}, members); keep && (st.Warn || st.Bad) {
			out.Resources = append(out.Resources, r)
		}
	}
	for a, members := range byArray {
		var st *Stress
		if now, ok := d.srp[a]; ok {
			norm := d.srpNorm[a]
			st = &Stress{Label: "Pool response time", Unit: "ms", Now: round2(now), Normal: round2(norm)}
			st.Bad = norm > 0 && now >= 2*norm && now >= 3
		}
		if r, keep := build(Resource{Kind: "array", Platform: "powermax", System: a, Stress: st}, members); keep {
			out.Resources = append(out.Resources, r)
		}
	}

	// PowerFlex pools.
	byPool := map[string][]Consumer{}
	for k := range d.pfIO {
		pool, ok := d.pfPool[k]
		if !ok {
			continue
		}
		c := member("pflex", k, d.pfLat, d.pfNorm, d.pfIO, d.pfIONorm)
		byPool[c.System+"\x00"+pool] = append(byPool[c.System+"\x00"+pool], c)
	}
	out.Pools = len(byPool)
	for k, members := range byPool {
		sys, pool, _ := strings.Cut(k, "\x00")
		var st *Stress
		// One rebuild threshold with the VM diagnosis (rebuildMBs): at it, bad.
		if b := d.rebuild[k]; b >= rebuildMBs*(1<<20) {
			st = &Stress{Label: "Rebuild", Unit: "B/s", Now: round2(b), Bad: true}
		}
		r, keep := build(Resource{Kind: "pool", Platform: "powerflex", System: sys, ID: pool, Stress: st}, members)
		if keep && st != nil && len(r.Victims) == 0 && len(r.Greedy) == 0 {
			keep = false // a rebuild nobody feels
		}
		if keep {
			out.Resources = append(out.Resources, r)
		}
	}
	out.Resources = append(out.Resources, aggrNeighbours(d, out, build, member)...)
	out.Resources = append(out.Resources, islNeighbours(d, out, build)...)
	out.Resources = mergeSame(out.Resources)
	sortNeighbours(out.Resources)
	if len(out.Resources) > 40 {
		out.Resources = out.Resources[:40]
	}
	return out
}

// sortNeighbours: worst first: most slowed members, then the most stressed (bad, warn,
// then how far over its normal), then the score (greedy members, busy).
func sortNeighbours(rs []Resource) {
	sort.Slice(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if a.VictimsTotal != b.VictimsTotal {
			return a.VictimsTotal > b.VictimsTotal
		}
		if la, lb := stressLevel(a.Stress), stressLevel(b.Stress); la != lb {
			return la > lb
		}
		if ra, rb := stressRatio(a.Stress), stressRatio(b.Stress); ra != rb {
			return ra > rb
		}
		if a.score != b.score {
			return a.score > b.score
		}
		return a.System+a.ID < b.System+b.ID
	})
}

// stressLevel: 2 bad, 1 warn, 0 calm or not measured.
func stressLevel(st *Stress) int {
	switch {
	case st == nil:
		return 0
	case st.Bad:
		return 2
	case st.Warn:
		return 1
	}
	return 0
}

// stressRatio: now over normal, as the page's "Most stressed" sorts; 0 with no normal.
func stressRatio(st *Stress) float64 {
	if st == nil || st.Normal <= 0 {
		return 0
	}
	return st.Now / st.Normal
}

func nonNil(c []Consumer) []Consumer {
	if c == nil {
		return []Consumer{}
	}
	return c
}

func resourceName(r Resource) string {
	switch r.Kind {
	case "director", "port":
		ids := strings.Split(r.ID, ", ")
		switch {
		case len(ids) > 3:
			return fmt.Sprintf("%d %ss (%s … %s)", len(ids), r.Kind, ids[0], ids[len(ids)-1])
		case len(ids) > 1:
			return r.Kind + "s " + r.ID
		}
		return r.Kind + " " + r.ID
	case "pool":
		return "pool " + r.ID
	case "aggr":
		return "aggregate " + r.ID
	case "isl":
		ids := strings.Split(r.ID, ", ")
		if len(ids) > 1 {
			return "ISLs " + r.ID + " of " + r.System
		}
		return "ISL " + r.ID + " of " + r.System
	}
	return "the array"
}

func neighbourVerdict(r Resource) string {
	where := resourceName(r)
	hurt := ""
	switch n := r.VictimsTotal; {
	case n == 1:
		hurt = fmt.Sprintf("%s is slower than normal", r.Victims[0].ID)
	case n > 1:
		hurt = fmt.Sprintf("%d %s are slower than normal", n, map[string]string{"sg": "storage groups", "pflex": "volumes", "navol": "volumes", "host": "hosts' VMs"}[r.Victims[0].Kind])
	}
	if len(r.Greedy) > 0 {
		g := r.Greedy[0]
		s := fmt.Sprintf("%s runs %s its normal IOPS (+%s) on %s", g.ID, ratioText(g.IOPS/g.IOPSNormal), kNum(g.IOPS-g.IOPSNormal), where)
		if g.Unit == "%" {
			s = fmt.Sprintf("%s's switch port runs at %.0f%% (normal %.0f%%), %s, and its traffic crosses %s", g.ID, g.IOPS, g.IOPSNormal, ratioText(g.IOPS/g.IOPSNormal), where)
		}
		if st := r.Stress; st != nil && st.Unit == "%" {
			if r.Kind == "aggr" {
				s += fmt.Sprintf(" (%.0f%% of its optimal point)", st.Now)
			} else {
				s += fmt.Sprintf(" (%.0f%% busy)", st.Now)
			}
		}
		if len(r.Greedy) > 1 {
			s += fmt.Sprintf(", with %d more that grew", len(r.Greedy)-1)
		}
		if hurt != "" {
			s += "; " + hurt + " there"
		}
		return s + "."
	}
	if st := r.Stress; st != nil && st.Label == "Rebuild" {
		s := fmt.Sprintf("Pool %s is rebuilding at %.0f MB/s, and the rebuild competes with the volumes for disks and network", r.ID, st.Now/(1<<20))
		if hurt != "" {
			s += "; " + hurt
		}
		return s + "."
	}
	busy := ""
	if st := r.Stress; st != nil {
		switch st.Unit {
		case "%":
			verb := "is"
			if strings.Contains(r.ID, ",") {
				verb = "are up to"
			}
			busy = fmt.Sprintf("%s %s %.0f%% busy", capFirst(where), verb, st.Now)
			if r.Kind == "aggr" {
				busy = fmt.Sprintf("%s is at %.0f%% of its optimal point", capFirst(where), st.Now)
			}
		case "ms":
			busy = fmt.Sprintf("The array's pool answers in %.1f ms (normal %.1f)", st.Now, st.Normal)
		default:
			busy = capFirst(where) + " is rebuilding"
		}
	}
	if busy == "" {
		busy = capFirst(where) + " is under stress"
	}
	who := "group or volume"
	if r.Kind == "isl" {
		who = "host"
	}
	s := busy + " with no single " + who + " growing: the load is the sum of its users"
	if hurt != "" {
		s += "; " + hurt
	}
	return s + "."
}

func capFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// mergeSame folds resources that tell the same story: directors (or ports)
// on one array with the same greedy members and victims become one entry
// ("FA-1D, FA-2D"), and an array whose story a director or port already
// tells is dropped unless its pool itself is slow.
func mergeSame(rs []Resource) []Resource {
	story := func(r Resource) string {
		var b strings.Builder
		b.WriteString(r.Kind + "\x00" + r.System + "\x00")
		for _, c := range r.Greedy {
			b.WriteString(c.ID + ",")
		}
		b.WriteString("|")
		for _, c := range r.Victims {
			b.WriteString(c.ID + ",")
		}
		return b.String()
	}
	// Who is told about where, per array.
	told := map[string]bool{}
	byStory := map[string]int{}
	out := []Resource{}
	for _, r := range rs {
		if r.Kind != "director" && r.Kind != "port" && r.Kind != "isl" {
			continue
		}
		for _, c := range append(append([]Consumer{}, r.Greedy...), r.Victims...) {
			told[r.System+"\x00"+c.ID] = true
		}
		if len(r.Greedy)+len(r.Victims) == 0 {
			out = append(out, r)
			continue
		}
		k := story(r)
		if i, ok := byStory[k]; ok {
			m := &out[i]
			m.ID += ", " + r.ID
			if r.Stress != nil && (m.Stress == nil || r.Stress.Now > m.Stress.Now) {
				st := *r.Stress
				st.Warn, st.Bad = st.Warn || m.Stress.Warn, st.Bad || m.Stress.Bad
				m.Stress = &st
			}
			m.Members = max(m.Members, r.Members)
			m.IOPS = max(m.IOPS, r.IOPS)
			m.score = max(m.score, r.score)
			m.Verdict = neighbourVerdict(*m)
			continue
		}
		byStory[k] = len(out)
		out = append(out, r)
	}
	for i := range out {
		if ids := strings.Split(out[i].ID, ", "); len(ids) > 1 {
			sort.Strings(ids)
			out[i].ID = strings.Join(ids, ", ")
			out[i].Verdict = neighbourVerdict(out[i])
		}
	}
	for _, r := range rs {
		if r.Kind == "director" || r.Kind == "port" || r.Kind == "isl" {
			continue
		}
		if r.Kind == "array" && (r.Stress == nil || !r.Stress.Bad) {
			all := true
			for _, c := range append(append([]Consumer{}, r.Greedy...), r.Victims...) {
				all = all && told[r.System+"\x00"+c.ID]
			}
			if all {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

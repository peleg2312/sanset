package api

// Data age per source (docs/freshness.md). Pages and MCP answers mark numbers
// that come from a source whose newest data is older than its limit. Built
// from the Sources page answer (no extra VictoriaMetrics query) and two small
// topology maps (which Unisphere reports which array).

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// DefaultStaleAfter is how old a source's newest numbers may be before they
// are marked stale, per source type. Unisphere closes a 5-minute interval and
// is read a minute later, so 10 minutes is two intervals; Aria, MDS and
// PowerFlex get three 5-minute cycles. Inventory-only sources get more.
// Override with api.stale_after.
var DefaultStaleAfter = map[string]time.Duration{
	config.TypeUnisphere: 10 * time.Minute,
	config.TypeAria:      15 * time.Minute,
	config.TypeVCenter:   15 * time.Minute,
	config.TypeMDS:       15 * time.Minute,
	config.TypePowerFlex: 15 * time.Minute,
	config.TypeOCP:       3 * time.Hour,
	config.TypeUCS:       50 * time.Hour,
	config.TypeONTAPRest: 15 * time.Minute,
	"kuparashit":         26 * time.Hour,
}

var staleAfter atomic.Pointer[map[string]time.Duration]

// SetStaleAfter applies api.stale_after over the defaults.
func SetStaleAfter(over map[string]config.Duration) {
	m := map[string]time.Duration{}
	for k, v := range DefaultStaleAfter {
		m[k] = v
	}
	for k, v := range over {
		if v.Duration > 0 {
			m[k] = v.Duration
		}
	}
	staleAfter.Store(&m)
}

// staleLimit is the limit for a source type; unknown types get 3 intervals.
func staleLimit(typ string, interval time.Duration) time.Duration {
	m := DefaultStaleAfter
	if p := staleAfter.Load(); p != nil {
		m = *p
	}
	if d, ok := m[typ]; ok {
		return d
	}
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	return 3 * interval
}

// SourceAge is how old one source's newest numbers are.
type SourceAge struct {
	Type, Name  string
	Label       string // "Unisphere", "Aria", ...
	LastSuccess *int64 // unix seconds of the last successful pull
	// AgeSeconds: now minus the newest source timestamp (time since the last
	// success plus that pull's own lag). nil: never succeeded.
	AgeSeconds   *float64
	LimitSeconds float64
	Stale        bool
	Covers       []string // what its numbers are about: arrays, systems, the switch
	Note         string   // one line for pages and AI answers, when stale
	// Reason: why the source is not answering, from its last cycle error
	// (Sources page Error), so a stale mark says why, not only how old.
	Reason string `json:",omitempty"`
	// Failing: the source is failing now (Sources page status) although its
	// numbers are not yet past the stale limit (OpenShift's limit is 3 h):
	// pages still say that its data is not being refreshed, and why.
	Failing bool `json:",omitempty"`
	// LateVCs (Aria, not stale itself): vCenters whose newest numbers are
	// older than the limit, with their age in seconds. Aria answers, but one
	// of its vCenter adapters stopped collecting (password, certificate,
	// remote collector down).
	LateVCs map[string]float64 `json:",omitempty"`
	// ByVCenter (Aria): vCenters this Aria reports whose VM numbers come
	// from a vcenter source now (it delivered within vcFeedTTL, so the
	// collector drops Aria's samples of their VMs: collector/vcenter.go
	// vcCover). They are not in Covers: a late Aria says nothing about them.
	ByVCenter []string `json:",omitempty"`
	// StaleVCs (kuparashit, not stale itself): vCenters whose export file
	// stopped changing while others did (kuparashit stopped reading them).
	StaleVCs []string `json:",omitempty"`
}

type freshnessResp struct {
	Now        int64
	StaleCount int
	Sources    []SourceAge // stale first, then by type and name
	// Arrays: PowerMax array -> Unisphere source; PowerFlex: system -> source.
	Arrays    map[string]string
	PowerFlex map[string]string
	// Aria: vCenter -> the Aria source that reports its VMs (from
	// sanset_aria_vcenter_vms); empty when not known (older collector).
	Aria map[string]string
	// VCenter: vCenter -> the vcenter source that feeds its VM numbers now
	// (delivered within vcFeedTTL). Such a vCenter is not in Aria: Aria's
	// samples of its VMs are not stored while vCenter delivers.
	VCenter map[string]string `json:",omitempty"`
	// Streams: PowerMax arrays whose performance numbers come from their own
	// telemetry stream, fresh (array -> seconds since its last push). Each
	// array is judged by its own newest sample: an array that streams is
	// never stale because its Unisphere is late (it is left out of that
	// source's Covers and note; inventory and capacity still come from
	// Unisphere).
	Streams map[string]float64 `json:",omitempty"`
	Error   string             // metrics store unreachable: ages unknown
}

var sourceLabel = map[string]string{
	config.TypeAria: "Aria", config.TypeUnisphere: "Unisphere", config.TypeMDS: "MDS", config.TypePowerFlex: "PowerFlex gateway",
	config.TypeOCP: "OpenShift", config.TypeUCS: "UCS Central", "kuparashit": "vCenter exports",
	config.TypeONTAPRest: "NetApp ONTAP",
	config.TypeVCenter:   "vCenter",
}

func (s *Server) freshness(w http.ResponseWriter, r *http.Request) {
	f, err := s.loadFreshness()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if site := pickedSite(r); site != "" {
		if ref, err := s.Snaps.Acquire(); err == nil {
			site, _ = ref.Snap.HasSite(r.Context(), site)
			f = f.atSite(site, nameSitesOf(r, ref.Snap))
			ref.Release()
		}
	}
	writeJSON(w, f)
}

// atSite is a copy with only what the picked site holds: the maps (array, system and vCenter to
// source) lose the other sites' names, a source loses the objects of other sites it covers and
// drops out when nothing of its is left. A source that covers nothing known (never answered) stays.
func (f *freshnessResp) atSite(site string, names map[string]string) *freshnessResp {
	if site == "" {
		return f
	}
	here := func(n string) bool { o := names[n]; return o == "" || o == site }
	cut := func(m map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			if here(k) {
				out[k] = v
			}
		}
		return out
	}
	out := *f
	out.Arrays, out.PowerFlex, out.Aria = cut(f.Arrays), cut(f.PowerFlex), cut(f.Aria)
	if f.VCenter != nil {
		out.VCenter = cut(f.VCenter)
	}
	out.Sources, out.StaleCount = nil, 0
	for _, a := range f.Sources {
		if len(a.Covers) == 0 && !here(a.Name) {
			continue // a source with nothing listed (MDS, OpenShift, UCS) named like its switch or cluster at another site
		}
		if len(a.Covers) > 0 {
			var keep []string
			for _, c := range a.Covers {
				if here(c) {
					keep = append(keep, c)
				}
			}
			if len(keep) == 0 {
				continue
			}
			a.Covers = keep
			if a.LateVCs != nil {
				late := map[string]float64{}
				for vc, age := range a.LateVCs {
					if here(vc) {
						late[vc] = age
					}
				}
				a.LateVCs = late
			}
		}
		if a.StaleVCs != nil { // other sites' vCenters are not this site's to warn about
			var keep []string
			for _, vc := range a.StaleVCs {
				if here(vc) {
					keep = append(keep, vc)
				}
			}
			a.StaleVCs = keep
		}
		if a.Stale {
			out.StaleCount++
		}
		out.Sources = append(out.Sources, a)
	}
	return &out
}

// loadFreshness is cached a minute (the Sources answer under it is too).
func (s *Server) loadFreshness() (*freshnessResp, error) {
	return s.freshCache.get("all", func() (*freshnessResp, error) {
		src, err := s.srcCache.getFresh("all", func() (*sourcesResp, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return s.loadSources(ctx, time.Now()), nil
		})
		if err != nil {
			return nil, err
		}
		objs := &topology.SourceObjects{}
		if t, err := s.Snaps.Get(); err == nil {
			v, err := s.pageCache.get(t, "sourceobjs", func() (any, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				return t.SourceObjects(ctx)
			})
			if err == nil {
				objs = v.(*topology.SourceObjects)
			}
		}
		f := buildFreshness(src, objs, s.sourceInterval, time.Now())
		f.setStreams(s.streamAges())
		f.setVCenter(s.vcenterVCenters(), time.Now())
		by, newest := s.ariaVCenters()
		f.setAria(by, newest, time.Now())
		f.setKupStale(s.kupStaleVCs())
		return f, nil
	})
}

// ariaVCenters is which vCenters each Aria source reports (Aria source ->
// vCenters), from the state series the Aria collector writes each cycle,
// and the newest sample time of each (source "\x00" vCenter -> unix
// seconds; nil from an older collector). nil when unknown.
func (s *Server) ariaVCenters() (map[string][]string, map[string]float64) {
	if s.Metrics == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	key := func(l map[string]string) string { return l["instance"] + "\x00" + l["vc"] }
	var m, newest map[string]float64
	var err error
	parallel(
		func() {
			m, err = s.instant(ctx, "max by (instance, vc) (last_over_time(sanset_aria_vcenter_vms[2d]))", key)
		},
		func() {
			newest, _ = s.instant(ctx, "max by (instance, vc) (last_over_time(sanset_aria_vcenter_newest_timestamp_seconds[1d]))", key)
		},
	)
	if err != nil || len(m) == 0 {
		return nil, nil
	}
	out := map[string][]string{}
	for k := range m {
		src, vc, _ := strings.Cut(k, "\x00")
		if vc != "" {
			out[src] = append(out[src], vc)
		}
	}
	return out, newest
}

// vcFeedTTL is how recently a vcenter source must have delivered for its
// VMs' numbers to be its own and not Aria's: the collector's vcCoverTTL
// (internal/collector/vcenter.go). After that Aria's samples are stored again.
const vcFeedTTL = 15 * time.Minute

// vcenterVCenters is which vCenter (topology name) each vcenter source
// reads (vcenter source -> vCenters), from sanset_vcenter_vms. nil when
// unknown: setVCenter then takes the source's own name.
func (s *Server) vcenterVCenters() map[string][]string {
	if s.Metrics == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	key := func(l map[string]string) string { return l["instance"] + "\x00" + l["vc"] }
	m, err := s.instant(ctx, "max by (instance, vc) (last_over_time(sanset_vcenter_vms[1d]))", key)
	if err != nil || len(m) == 0 {
		return nil
	}
	out := map[string][]string{}
	for k := range m {
		src, vc, _ := strings.Cut(k, "\x00")
		if vc != "" {
			out[src] = append(out[src], vc)
		}
	}
	return out
}

// vcShort is a vCenter name as the collector's vcCover matches it: lower
// case, without the domain (Aria and vCenter may differ there).
func vcShort(vc string) string {
	return metrics.VCKey(vc)
}

// setVCenter fills VCenter: the vCenters whose VM numbers a vcenter source
// delivered within vcFeedTTL (by: vcenter source -> its vCenters; a source
// missing from by reads the vCenter named like it). Call before setAria.
func (f *freshnessResp) setVCenter(by map[string][]string, now time.Time) {
	f.VCenter = nil
	for _, a := range f.Sources {
		if a.Type != config.TypeVCenter || a.LastSuccess == nil {
			continue
		}
		last := time.Unix(*a.LastSuccess, 0)
		if a.AgeSeconds != nil { // a partial cycle stored most VMs: its numbers are that new
			last = now.Add(-time.Duration(*a.AgeSeconds * float64(time.Second)))
			if t := time.Unix(*a.LastSuccess, 0); t.After(last) {
				last = t
			}
		}
		if now.Sub(last) > vcFeedTTL {
			continue // Aria's numbers are stored again
		}
		vcs := by[a.Name]
		if len(vcs) == 0 {
			vcs = []string{a.Name}
		}
		for _, vc := range vcs {
			if f.VCenter == nil {
				f.VCenter = map[string]string{}
			}
			f.VCenter[vc] = a.Name
		}
	}
}

// fedByVCenter reports whether vc's VM numbers come from a vcenter source now.
func (f *freshnessResp) fedByVCenter(vc string) bool {
	if len(f.VCenter) == 0 {
		return false
	}
	if _, ok := f.VCenter[vc]; ok {
		return true
	}
	sh := vcShort(vc)
	for k := range f.VCenter {
		if vcShort(k) == sh {
			return true
		}
	}
	return false
}

// kupStaleVCs: kuparashit source -> vCenters whose export stopped changing
// (sanset_kuparashit_vcenter_stale, re-emitted every cycle). nil when unknown.
func (s *Server) kupStaleVCs() map[string][]string {
	if s.Metrics == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	key := func(l map[string]string) string { return l["instance"] + "\x00" + l["vc"] }
	m, err := s.instant(ctx, "max by (instance, vc) (last_over_time(sanset_kuparashit_vcenter_stale[30m])) == 1", key)
	if err != nil || len(m) == 0 {
		return nil
	}
	out := map[string][]string{}
	for k := range m {
		src, vc, _ := strings.Cut(k, "\x00")
		out[src] = append(out[src], vc)
	}
	return out
}

// setKupStale marks the vCenters whose export stopped changing on their
// kuparashit source (StaleVCs), sorted.
func (f *freshnessResp) setKupStale(by map[string][]string) {
	for i := range f.Sources {
		a := &f.Sources[i]
		if a.Type != "kuparashit" {
			continue
		}
		a.StaleVCs = slices.Clone(by[a.Name])
		sort.Strings(a.StaleVCs)
	}
}

// setAria sets each Aria source's vCenters (Covers) and the vCenter -> Aria
// map. A vCenter two Arias report belongs to a fresh one when there is one,
// else to the one with its newer numbers. newest (source "\x00" vCenter ->
// unix seconds of its newest sample) marks the vCenters of a fresh Aria
// whose own numbers are old (LateVCs).
func (f *freshnessResp) setAria(by map[string][]string, newest map[string]float64, now time.Time) {
	f.Aria = map[string]string{}
	stale := map[string]bool{}
	for _, a := range f.Sources {
		if a.Type == config.TypeAria {
			stale[a.Name] = a.Stale
		}
	}
	srcs := make([]string, 0, len(by))
	for src := range by {
		srcs = append(srcs, src)
	}
	sort.Strings(srcs)
	for _, src := range srcs {
		if _, ok := stale[src]; !ok {
			continue // not a configured source (any more)
		}
		for _, vc := range by[src] {
			if f.fedByVCenter(vc) {
				continue // vCenter's own numbers, not Aria's (collector vcCover)
			}
			have, ok := f.Aria[vc]
			if !ok || stale[have] && !stale[src] ||
				stale[have] == stale[src] && newest[src+"\x00"+vc] > newest[have+"\x00"+vc] {
				f.Aria[vc] = src
			}
		}
	}
	for i := range f.Sources {
		a := &f.Sources[i]
		if a.Type != config.TypeAria {
			continue
		}
		a.Covers, a.ByVCenter = nil, nil
		for vc, src := range f.Aria {
			if src == a.Name {
				a.Covers = append(a.Covers, vc)
			}
		}
		sort.Strings(a.Covers)
		for _, vc := range by[a.Name] {
			if f.fedByVCenter(vc) {
				a.ByVCenter = append(a.ByVCenter, vc)
			}
		}
		sort.Strings(a.ByVCenter)
		a.ByVCenter = slices.Compact(a.ByVCenter)
		if a.Stale && a.AgeSeconds != nil {
			a.Note = staleLine(*a, a.Covers)
		}
		a.LateVCs = nil
		if a.Stale || a.LastSuccess == nil {
			continue // the whole source is marked
		}
		for _, vc := range a.Covers {
			t, ok := newest[a.Name+"\x00"+vc]
			if !ok || t <= 0 {
				continue
			}
			if age := now.Sub(time.Unix(int64(t), 0)).Seconds(); age > a.LimitSeconds && a.LimitSeconds > 0 {
				if a.LateVCs == nil {
					a.LateVCs = map[string]float64{}
				}
				a.LateVCs[vc] = age
			}
		}
	}
}

// streamAges is the PowerMax arrays whose last cycle took their numbers from
// the array's own stream, with the age of its last push (instance "/" array
// -> seconds), from the telemetry rows (same cache as the Sources page).
func (s *Server) streamAges() map[string]float64 {
	if s.Metrics == nil {
		return nil
	}
	resp, err := s.telCache.getTTL("all", time.Minute, func() (telemetryResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.loadTelemetry(ctx), nil
	})
	if err != nil {
		return nil
	}
	out := map[string]float64{}
	for _, r := range resp.Rows {
		if r.Via == "telemetry" && r.Age != nil {
			out[r.Instance+"/"+r.Array] = *r.Age
		}
	}
	return out
}

// setStreams judges PowerMax arrays one by one (docs/freshness.md): an array
// whose stream pushed within its Unisphere's limit has fresh numbers, even
// when that Unisphere is late. It leaves the stale source's Covers (and note)
// and is listed in Streams. A Unisphere whose every array streams stays
// stale for its inventory and capacity, with a note that says so.
// ages: instance "/" array -> seconds since the array's last push.
func (f *freshnessResp) setStreams(ages map[string]float64) {
	if len(ages) == 0 {
		return
	}
	for i := range f.Sources {
		a := &f.Sources[i]
		if a.Type != config.TypeUnisphere {
			continue
		}
		var keep []string
		for _, arr := range a.Covers {
			age, ok := ages[a.Name+"/"+arr]
			if ok && age <= a.LimitSeconds {
				if f.Streams == nil {
					f.Streams = map[string]float64{}
				}
				f.Streams[arr] = age
				continue
			}
			keep = append(keep, arr)
		}
		if len(keep) == len(a.Covers) {
			continue
		}
		a.Covers = keep
		if a.Stale && a.AgeSeconds != nil {
			a.Note = staleLine(*a, a.Covers)
		}
	}
}

// buildFreshness turns the Sources answer into data ages.
func buildFreshness(src *sourcesResp, objs *topology.SourceObjects, interval func(string) time.Duration, now time.Time) *freshnessResp {
	out := &freshnessResp{Now: now.Unix(), Sources: []SourceAge{}, Arrays: objs.Arrays, PowerFlex: objs.PowerFlex, Error: src.Error}
	if out.Arrays == nil {
		out.Arrays = map[string]string{}
	}
	if out.PowerFlex == nil {
		out.PowerFlex = map[string]string{}
	}
	covers := map[string][]string{} // type/name -> objects
	for a, n := range out.Arrays {
		covers[config.TypeUnisphere+"/"+n] = append(covers[config.TypeUnisphere+"/"+n], a)
	}
	for sys, n := range out.PowerFlex {
		covers[config.TypePowerFlex+"/"+n] = append(covers[config.TypePowerFlex+"/"+n], sys)
	}
	for _, st := range src.Sources {
		if st.Status == "paused" { // not polled on purpose: no age to warn about
			continue
		}
		a := SourceAge{Type: st.Type, Name: st.Name, Label: sourceLabel[st.Type], LastSuccess: st.LastSuccess, Reason: st.Error, Failing: st.Status == "failing"}
		if a.Label == "" {
			a.Label = st.Type
		}
		iv := interval(st.Name)
		// The row's own interval wins: a job that is not a configured source
		// (Harvest's NetApp clusters, read hourly; the Harvest exporter)
		// got the 5-minute default from interval() and was marked stale
		// after 15 minutes although its data was fresh.
		if d, err := time.ParseDuration(st.Interval); err == nil && d > 0 {
			iv = d
		}
		if st.Interval == "on change" {
			iv = 0
		}
		a.LimitSeconds = staleLimit(st.Type, iv).Seconds()
		a.Covers = covers[st.Type+"/"+st.Name]
		sort.Strings(a.Covers)
		if st.Type == config.TypeMDS {
			a.Covers = []string{st.Name}
		}
		last := st.LastSuccess
		if st.ErrorKind == "partial" && st.ErrorAt != nil && (last == nil || *st.ErrorAt > *last) {
			// A partial cycle stored most objects (one array or batch
			// failed): its numbers are that new. Counting only complete
			// cycles marked every array of a Unisphere stale for one array.
			last = st.ErrorAt
		}
		if last != nil {
			age := now.Sub(time.Unix(*last, 0)).Seconds()
			if st.LagSeconds != nil && *st.LagSeconds > 0 {
				age += *st.LagSeconds
			}
			age = max(age, 0)
			a.AgeSeconds = &age
			a.Stale = age > a.LimitSeconds
		}
		if st.LastSuccess == nil && st.Status == "failing" {
			// Never answered and failing (wrong password, no route): its
			// objects have no numbers at all, which is staler than old ones.
			a.Stale = true
			a.Note = fmt.Sprintf("%s %s has never answered (%s)", a.Label, a.Name, cmp.Or(st.Why, "failing"))
			out.StaleCount++
		} else if a.Stale {
			a.Note = staleLine(a, a.Covers)
			out.StaleCount++
		}
		out.Sources = append(out.Sources, a)
	}
	sort.SliceStable(out.Sources, func(i, j int) bool {
		x, y := out.Sources[i], out.Sources[j]
		if x.Stale != y.Stale {
			return x.Stale
		}
		if x.Type != y.Type {
			return x.Type < y.Type
		}
		return x.Name < y.Name
	})
	return out
}

// staleLine: "PowerMax 000197900412 numbers are 25 min old (Unisphere unis01 last answered 21:10)".
func staleLine(a SourceAge, objs []string) string {
	var subj string
	list := strings.Join(objs, ", ")
	if len(objs) > 4 {
		list = strings.Join(objs[:4], ", ") + fmt.Sprintf(" and %d more", len(objs)-4)
	}
	switch a.Type {
	case config.TypeUnisphere:
		subj = strings.TrimSpace("PowerMax " + list)
		if len(objs) == 0 { // every array streams its performance numbers (setStreams)
			subj = "PowerMax inventory and capacity (performance comes from the arrays' own streams)"
		}
	case config.TypePowerFlex:
		subj = strings.TrimSpace("PowerFlex " + list)
	case config.TypeMDS:
		subj = "Switch " + a.Name
	case config.TypeAria:
		subj = "VM latency and IOPS"
		if list != "" {
			subj += " in " + list
		} else if len(a.ByVCenter) > 0 { // every vCenter it reports is fed by a vcenter source
			return fmt.Sprintf("Aria %s numbers are %s old; no VM numbers depend on it now: vCenter feeds %s", a.Name,
				ageText(*a.AgeSeconds), strings.Join(a.ByVCenter, ", "))
		}
	case config.TypeOCP:
		subj = "OpenShift " + a.Name
	case config.TypeVCenter:
		subj = "VM numbers of vCenter " + a.Name
	default:
		subj = a.Label + " " + a.Name
	}
	line := fmt.Sprintf("%s numbers are %s old", subj, ageText(*a.AgeSeconds))
	if a.LastSuccess != nil {
		line += fmt.Sprintf(" (%s %s last answered %s)", a.Label, a.Name, time.Unix(*a.LastSuccess, 0).Local().Format("15:04 MST"))
	}
	if a.Reason != "" {
		line += ": " + a.Reason
	}
	return line
}

func ageText(sec float64) string {
	switch m := sec / 60; {
	case m < 90:
		return fmt.Sprintf("%.0f min", m)
	case m < 48*60:
		return fmt.Sprintf("%.0f h", m/60)
	default:
		return fmt.Sprintf("%.0f days", m/1440)
	}
}

// staleNote is the stale line for every stale source of the given types,
// for AI answers; "" when all are fresh (or freshness is unknown).
func (s *Server) staleNote(ctx context.Context, types []string) string {
	if len(types) == 0 || s.Metrics == nil {
		return ""
	}
	f, err := s.loadFreshness()
	if err != nil || f == nil || f.Error != "" {
		// Silence here read as "all fresh" while the metrics store was down.
		return "SANset could not read how old its source data is (metrics store not answering)"
	}
	if site, _ := ctx.Value(askSiteKey{}).(string); site != "" && s.Snaps != nil { // an Ask run at a picked site: that site's notes only
		if ref, err := s.Snaps.Acquire(); err == nil {
			if n, ok := ref.Snap.HasSite(ctx, site); ok {
				f = f.atSite(n, nameSitesCtx(ctx, ref.Snap))
			}
			ref.Release()
		}
	}
	return f.note(types)
}

func (f *freshnessResp) note(types []string) string {
	var lines []string
	for _, a := range f.Sources {
		if !a.Stale {
			continue
		}
		for _, t := range types {
			if a.Type == t {
				lines = append(lines, a.Note)
				break
			}
		}
	}
	return strings.Join(lines, "; ")
}

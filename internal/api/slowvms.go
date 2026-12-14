package api

// Slow VMs: write latency now over the limit and over SlowRatio x its
// stored 4-week normal. Home (/api/estate) and the slow-VM list share one
// cached set; /api/estate/slow answers the list without the root causes, so the
// page does not wait on the whole estate.
//
// Aria down: per Aria instance. VMs of the vCenters a stale Aria covers keep
// their last known numbers ("as of" its last answer) or are unknown; the
// other vCenters stay live. When SANset cannot tell which vCenters a stale
// Aria covers, every VM is treated so.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// slowSet is the slow VMs now, shared by estate and the slow list.
type slowSet struct {
	vNow, vNorm map[string]float64 // VM key -> write latency now, normal
	slow        []string           // slow VM keys, slowest first
	capped      bool               // more VMs were over the limit than were checked against normal
	asOf        *time.Time
	unknown     bool
	staleVCs    []string // vCenters whose Aria is down; nil: none, or every vCenter
	at          time.Time
	// outside: slow in Aria but not in the topology (a vCenter whose export
	// is unread, a VM named otherwise in the exports). Not in slow: the
	// lists cannot show them, so they are counted apart.
	outside int
}

// ariaStale is which VMs a stale Aria leaves without live numbers: all of
// them, or those of vcs (vCenter -> that Aria's last answer, zero if never).
type ariaStale struct {
	all bool
	// orphans: a stale Aria whose vCenters are not known while others are:
	// it covers the vCenters no Aria is known to report.
	orphans bool
	known   map[string]string // vCenter -> Aria, when known
	since   time.Time         // the oldest last answer among the stale Arias (zero: never or unknown)
	vcs     map[string]time.Time
	// fed: vCenters whose VM numbers a vcenter source delivers now (short
	// names, vcShort): never stale because an Aria is down.
	fed map[string]bool
}

func (a ariaStale) down() bool { return a.all || a.orphans || len(a.vcs) > 0 }

// covers reports whether vc's VM numbers are stale.
func (a ariaStale) covers(vc string) bool {
	if a.fed[vcShort(vc)] {
		return false // vCenter's own numbers (collector vcCover), not Aria's
	}
	if a.all {
		return true
	}
	if _, ok := a.vcs[vc]; ok {
		return true
	}
	_, mapped := a.known[vc]
	return a.orphans && !mapped
}

// ariaStaleNow reads which Arias are stale and the vCenters they cover.
func (s *Server) ariaStaleNow() ariaStale {
	f, err := s.loadFreshness()
	if err != nil {
		return ariaStale{}
	}
	return f.ariaStale()
}

func (f *freshnessResp) ariaStale() ariaStale {
	out := ariaStale{known: f.Aria}
	for vc := range f.VCenter {
		if out.fed == nil {
			out.fed = map[string]bool{}
		}
		out.fed[vcShort(vc)] = true
	}
	for _, a := range f.Sources {
		if a.Type != "aria" {
			continue
		}
		// One vCenter of a fresh Aria without new numbers: only its VMs,
		// as of its newest sample.
		for vc, age := range a.LateVCs {
			if out.vcs == nil {
				out.vcs = map[string]time.Time{}
			}
			at := time.Unix(f.Now, 0).Add(-time.Duration(age * float64(time.Second)))
			out.vcs[vc] = at
			if out.since.IsZero() || at.Before(out.since) {
				out.since = at
			}
		}
		if !a.Stale {
			continue
		}
		var at time.Time
		if a.LastSuccess != nil {
			at = time.Unix(*a.LastSuccess, 0)
			if out.since.IsZero() || at.Before(out.since) {
				out.since = at
			}
		}
		if len(a.Covers) == 0 && len(a.ByVCenter) > 0 {
			continue // every vCenter it reports is fed by a vcenter source now
		}
		if len(a.Covers) == 0 { // which vCenters it covers is not known
			if len(f.Aria) > 0 || len(f.VCenter) > 0 {
				out.orphans = true
			} else {
				out.all = true
			}
			continue
		}
		if out.vcs == nil {
			out.vcs = map[string]time.Time{}
		}
		for _, vc := range a.Covers {
			out.vcs[vc] = at
		}
	}
	if out.all {
		out.vcs, out.orphans = nil, false
	}
	return out
}

// slowFor is the cached slow VM set. Keyed by snapshot and stale sources,
// like the estate. fresh: called from another cached answer's load (the
// estate), which must not be rebuilt from a stale set (see getFresh).
func (s *Server) slowFor(t *topology.Snapshot, fresh bool) (*slowSet, error) {
	sha, _ := s.Snaps.Info()
	get := s.slowCache.get
	if fresh {
		get = s.slowCache.getFresh
	}
	return get("slow|"+sha+"|"+s.freshSig(), held(s.Snaps, t, func() (*slowSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadSlow(ctx, t)
	}))
}

func (s *Server) loadSlow(ctx context.Context, t *topology.Snapshot) (*slowSet, error) {
	out := &slowSet{at: time.Now()}
	var vNow map[string]float64
	var st *storedSet
	var vErr, stErr error
	parallel(
		// Every VM's write latency now: the same cached query the VM list sorts by.
		func() { vNow, vErr = s.vmMetric("lat") },
		func() { st, stErr = s.stored() },
	)
	if vErr != nil {
		return nil, vErr
	}
	vi := s.vmNameIndex(t)
	vNow = vi.canon(vNow) // keys vc/name from here on
	as := s.ariaStaleNow()
	if len(vNow) == 0 && len(vi) > 0 {
		as.all, as.vcs = true, nil // no VM number at all: Aria is down, whatever the ages say
	}
	last := s.lastSlow.Load()
	if as.down() {
		if last != nil {
			for k, v := range last.now {
				vc, _ := splitVMKey(k)
				if _, ok := vNow[k]; !ok && as.covers(vc) {
					vNow[k] = v
				}
			}
		}
		if !as.all {
			seen := map[string]bool{}
			for vc := range as.vcs {
				seen[vc] = true
			}
			for _, vc := range vi { // the vCenters an Aria of unknown reach may cover
				if vc != "" && !seen[vc] && as.covers(vc) {
					seen[vc] = true
				}
			}
			all := map[string]bool{}
			for _, vc := range vi {
				if vc != "" {
					all[vc] = true
				}
			}
			for vc := range seen {
				out.staleVCs = append(out.staleVCs, vc)
				delete(all, vc)
			}
			sort.Strings(out.staleVCs)
			if len(all) == 0 { // every vCenter: say so as for one Aria
				out.staleVCs = nil
			}
		}
		// Some numbers of the stale part still in the 15-minute window.
		some := false
		for k := range vNow {
			if vc, _ := splitVMKey(k); as.covers(vc) {
				some = true
				break
			}
		}
		at := as.since
		switch {
		case last != nil:
			if at.IsZero() {
				at = last.at
			}
			out.asOf = &at
		case !some:
			out.unknown = true
		case !at.IsZero():
			out.asOf = &at
		}
	}
	var cand []string
	for vm, v := range vNow {
		if v >= lim().SlowMs {
			cand = append(cand, vm)
		}
	}
	sort.Slice(cand, func(i, j int) bool {
		return vNow[cand[i]] > vNow[cand[j]] || vNow[cand[i]] == vNow[cand[j]] && cand[i] < cand[j]
	})
	// Each VM's normal: the collector's stored 4-week medians (one cached
	// read for every VM), else live for the 500 worst only.
	var vNorm map[string]float64
	if stErr == nil && st.kinds["vm"] {
		vNorm = vi.canon(st.vmW)
		cand = slices.DeleteFunc(cand, func(vm string) bool { // a VM without a stored normal is new: judged by the limit alone
			b, ok := vNorm[vm]
			return ok && vNow[vm] < lim().SlowRatio*b
		})
	} else {
		if len(cand) > 500 {
			cand = cand[:500]
			out.capped = true
		}
		vNorm = map[string]float64{}
		if len(cand) > 0 {
			var err error
			vNorm, err = s.instant(ctx, norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms"+vi.sel(cand)+"[28d]))"), vmKeyOf)
			if err != nil {
				return nil, err
			}
			vNorm = vi.canon(vNorm)
		}
	}
	known := s.vmKeySet(t)
	for _, vm := range cand {
		if b, ok := vNorm[vm]; !ok || vNow[vm] >= lim().SlowRatio*b {
			if known != nil && !known[vm] {
				out.outside++
				continue
			}
			out.slow = append(out.slow, vm)
		}
	}
	out.vNow, out.vNorm = vNow, vNorm
	if !as.all {
		// Remember the live numbers; a stale vCenter keeps the ones it had.
		keep := &lastSlowVMs{at: out.at, now: make(map[string]float64, len(out.slow))}
		if as.down() && last != nil {
			keep.at = last.at
			for k, v := range last.now {
				if vc, _ := splitVMKey(k); as.covers(vc) {
					keep.now[k] = v
				}
			}
		}
		for _, k := range out.slow {
			if vc, _ := splitVMKey(k); !as.covers(vc) {
				keep.now[k] = vNow[k]
			}
		}
		s.lastSlow.Store(keep)
	}
	return out, nil
}

// slowResp is /api/estate/slow: the slow VM list without root causes.
type slowResp struct {
	SlowMs, SlowRatio float64
	Slow              []SlowVM // slowest first, at most 200; Cause is empty (see /api/estate)
	SlowTotal         int
	SlowCapped        bool `json:",omitempty"` // only the worst were checked against a normal: SlowTotal is a floor
	// Listed is how many of the slowest are listed without filters (at most
	// 200). With filters, Matched is how many slow VMs match them and Slow
	// holds the slowest 200 of those.
	Listed  int
	Matched int `json:",omitempty"`
	// Offset is where Slow starts in the full (filtered, sorted) list:
	// ?offset=&limit= pages through every slow VM (limit at most 1000), and
	// ?all=1 answers all of them (the CSV export), not only the slowest 200.
	Offset      int        `json:",omitempty"`
	SlowOutside int        `json:",omitempty"` // slow in Aria, not in the vCenter exports (not listed)
	VMsAsOf     *time.Time `json:",omitempty"`
	VMsUnknown  bool       `json:",omitempty"`
	StaleVCs    []string   `json:",omitempty"`
	At          time.Time
}

// slowList is GET /api/estate/slow.
func (s *Server) slowList(w http.ResponseWriter, r *http.Request) {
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
	ss, err := s.slowFor(t, false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	// One site (docs/sites.md): the count and the list are that site's slow
	// VMs. The generic site filter cut only the list, so a site with no
	// vCenter showed "205 VMs slow now" over an empty list.
	site, err := siteParam(w, r, t)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	slowKeys := ss.slow
	if site != "" {
		vcSite := t.SiteMap(r.Context(), topology.SiteVCenter)
		slowKeys = onSite(ss.slow, site, func(k string) string { v, _ := splitVMKey(k); return vcSite[v] })
	}
	out := slowResp{SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio, SlowTotal: len(slowKeys), SlowCapped: ss.capped, SlowOutside: ss.outside, VMsAsOf: ss.asOf, VMsUnknown: ss.unknown, StaleVCs: ss.staleVCs, At: ss.at, Slow: []SlowVM{}}
	if site != "" {
		out.SlowOutside = 0 // not in the vCenter exports: at no known site
	}
	f, filtered := slowQueryOf(r)
	// Filtered (one cause, one vCenter, a name): the slowest 200 of those that
	// match, not the matches among the slowest 200 (a cause of 80 slow VMs
	// showed 6). A cluster is only known from the topology rows: then every
	// candidate is read and the list is cut after the filters.
	off, lim := slowPage(r)
	cand := slowKeys
	if !filtered {
		cand = s.game.first(cand) // a practice view: the game's VMs head the list
	}
	var causeOf map[string]string
	if filtered {
		if f.cause != "" {
			e, err := s.estateFor(t, false)
			if err != nil {
				writeErr(w, http.StatusBadGateway, err)
				return
			}
			causeOf = e.vmCause
		}
		cand = slowKeysMatching(slowKeys, f, causeOf)
	}
	top := cand
	if f.cluster == "" && (!filtered || f.sort == "" || f.sort == "now" && f.desc) {
		// Slowest first already: read only the page asked for.
		top = cand[min(off, len(cand)):min(off+lim, len(cand))]
	}
	var names []string
	want := map[string]bool{}
	for _, k := range top {
		_, n := splitVMKey(k)
		names = append(names, n)
		want[k] = true
	}
	if len(names) > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		var rows []topology.VMRow
		for off := 0; ; off += 500 { // names repeat across vCenters: page through all
			page, total, err := t.ListVMs(ctx, topology.VMFilter{Names: uniq(names)}, topology.Page{Offset: off, Limit: 500})
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			rows = append(rows, page...)
			if off+500 >= total {
				break
			}
		}
		for _, v := range rows {
			k := vmKey(v.VC, v.Name)
			if !want[k] {
				continue
			}
			sv := SlowVM{VC: v.VC, Name: v.Name, Cluster: v.Cluster, Host: v.Host, Datastore: v.Datastore, Fabrics: v.Fabrics,
				Measure: Measure{ptr(ss.vNow, k), ptr(ss.vNorm, k)}}
			out.Slow = append(out.Slow, sv)
		}
	}
	sort.Slice(out.Slow, func(i, j int) bool {
		a, b := out.Slow[i], out.Slow[j]
		if ra, rb := s.game.rank(vmKey(a.VC, a.Name)), s.game.rank(vmKey(b.VC, b.Name)); !filtered && ra != rb {
			return ra < rb
		}
		return *a.Now > *b.Now || *a.Now == *b.Now && a.VC+"/"+a.Name < b.VC+"/"+b.Name
	})
	out.Listed = min(lim, max(0, len(slowKeys)-off))
	out.Offset = off
	if filtered {
		// out.Slow is slowest first: match, sort as asked, then cut the page.
		read := len(top) < len(cand)
		out.Slow = matchSlow(out.Slow, f, causeOf)
		out.Matched = len(out.Slow)
		if read {
			// Only one page of candidates was read from the topology: the
			// count is every slow VM that matches, not the page listed.
			out.Matched = max(out.Matched, len(cand))
		} else {
			sortSlow(out.Slow, f.sort, f.desc)
			out.Slow = out.Slow[min(off, len(out.Slow)):min(off+lim, len(out.Slow))]
		}
		sortSlow(out.Slow, f.sort, f.desc)
	}
	writeJSON(w, out)
}

// slowPage is the slow list's page: ?offset= and ?limit= (200 by default, at
// most 1000), or every slow VM with ?all=1 (the CSV export).
func slowPage(r *http.Request) (off, lim int) {
	v := r.URL.Query()
	off, _ = strconv.Atoi(v.Get("offset"))
	off = max(off, 0)
	lim = 200
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		lim = min(n, 1000)
	}
	if v.Get("all") == "1" {
		off, lim = 0, 1<<30
	}
	return off, lim
}

// staleVCText: "vc-a, vc-b" (at most 3 named).
func staleVCText(vcs []string) string {
	if len(vcs) > 3 {
		return strings.Join(vcs[:3], ", ") + " and more"
	}
	return strings.Join(vcs, ", ")
}

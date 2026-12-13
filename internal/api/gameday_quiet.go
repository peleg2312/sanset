package api

import (
	"context"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

// The quiet index makes the Game Day VM pick near instant (Gilad
// 2026-12-13: "make choosing the VM a lot faster"). Most of a plan's time is
// the VM's diagnosis (pathTrouble: is anything off on its path already?),
// and that answer does not depend on the case. So every VM SANset diagnoses
// for a game is remembered for quietTTL: quiet or busy, its site and vCenter,
// and what its path reaches (fc, ucs, netapp, pmax, pflex). Opening Game
// days starts a warm-up that diagnoses a few dozen VMs per vCenter in the
// background (once per quietEvery, never two at once), so by the time a
// case is picked the pick tries known-quiet VMs of the right platform first
// and their plans need no diagnosis. Only SANset's own metrics database is
// read: no source is called.

const (
	quietTTL      = 15 * time.Minute
	quietEvery    = 10 * time.Minute
	quietPerVC    = 12 // quiet VMs wanted per vCenter
	quietFirst    = 4  // quiet VMs per platform found before the vCenters
	quietTriesVC  = 40 // VMs diagnosed per vCenter at most, per warm-up
	quietWorkers  = 4
	quietWarmTime = 90 * time.Second
)

type quietEntry struct {
	VC, Name, Site, Cluster string
	Busy                    bool
	Off                     []string
	Has                     map[string]bool // fc, ucs, netapp, pmax, pflex
	At                      time.Time
}

type quietIndex struct {
	mu      sync.Mutex
	m       map[string]*quietEntry // vc/name
	warming atomic.Bool
	last    time.Time
	sites   map[string]string // vCenter -> site
	sitesOf *topology.Snapshot
}

// siteOf: the vCenter's site, read once per snapshot.
func (q *quietIndex) siteOf(t *topology.Snapshot, vc string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.sitesOf != t {
		q.sites, q.sitesOf = map[string]string{}, t
		if vcs, err := t.VCenterSites(context.Background()); err == nil {
			for _, x := range vcs {
				q.sites[x.Name] = x.Site
			}
		}
	}
	return q.sites[vc]
}

var quietIdx sync.Map // *Server -> *quietIndex

func (s *Server) quiet() *quietIndex {
	if v, ok := quietIdx.Load(s); ok {
		return v.(*quietIndex)
	}
	v, _ := quietIdx.LoadOrStore(s, &quietIndex{m: map[string]*quietEntry{}})
	return v.(*quietIndex)
}

// known: the remembered answer for a VM, while fresh.
func (q *quietIndex) known(vc, name string) (*quietEntry, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, ok := q.m[vc+"/"+name]
	if !ok || time.Since(e.At) > quietTTL {
		return nil, false
	}
	return e, true
}

func (q *quietIndex) put(e *quietEntry) {
	q.mu.Lock()
	q.m[e.VC+"/"+e.Name] = e
	if len(q.m) > 20000 { // drop stale ones
		for k, x := range q.m {
			if time.Since(x.At) > quietTTL {
				delete(q.m, k)
			}
		}
	}
	q.mu.Unlock()
}

// quietFor: fresh quiet VMs in where whose path has every platform in need,
// shuffled.
func (q *quietIndex) quietFor(where pickWhere, need []string) []quietEntry {
	return q.listFor(where, need, false)
}

// busyFor: fresh busy VMs in where with every platform in need, least
// trouble first (the last resort of a simulated pick).
func (q *quietIndex) busyFor(where pickWhere, need []string) []quietEntry {
	out := q.listFor(where, need, true)
	slices.SortStableFunc(out, func(a, b quietEntry) int { return len(a.Off) - len(b.Off) })
	return out
}

func (q *quietIndex) listFor(where pickWhere, need []string, busy bool) []quietEntry {
	q.mu.Lock()
	var out []quietEntry
	for _, e := range q.m {
		if e.Busy != busy || time.Since(e.At) > quietTTL || where.VC != "" && e.VC != where.VC || where.Site != "" && e.Site != where.Site {
			continue
		}
		if slices.ContainsFunc(need, func(p string) bool { return !e.Has[p] }) {
			continue
		}
		out = append(out, *e)
	}
	q.mu.Unlock()
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// pathHas: what the VM's path reaches, by the platform names of the catalogue.
func pathHas(d *topology.VMDetail) map[string]bool {
	h := map[string]bool{}
	for _, p := range d.Paths {
		if p.Switch != "" {
			h["fc"] = true
			if p.UCSDomain != "" && (p.FIPortChannel != "" || len(p.FIUplinks) > 0) || len(p.SwitchPCMembers) > 0 || len(p.FIUplinkMDS) > 0 {
				h["ucs"] = true
			}
		}
		if p.NetApp != nil {
			h["netapp"] = true
		}
		if len(p.StorageGroups) > 0 {
			h["pmax"] = true
		}
		if p.PFVolume != "" {
			h["pflex"] = true
		}
	}
	return h
}

// warmQuiet starts the background warm-up (at most one at a time, once per
// quietEvery). where goes first: the site or vCenter the player narrowed to.
func (s *Server) warmQuiet(where pickWhere) {
	if s.Metrics == nil || s.Snaps == nil {
		return
	}
	q := s.quiet()
	q.mu.Lock()
	recent := time.Since(q.last) < quietEvery
	q.mu.Unlock()
	if recent || !q.warming.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer q.warming.Store(false)
		defer logx.Recover("gameday quiet warm-up")
		ref, err := s.Snaps.Acquire()
		if err != nil {
			return
		}
		defer ref.Release()
		ctx, cancel := context.WithTimeout(context.Background(), quietWarmTime)
		defer cancel()
		s.warmQuietIn(ctx, ref.Snap, where)
		q.mu.Lock()
		q.last = time.Now()
		q.mu.Unlock()
	}()
}

func (s *Server) warmQuietIn(ctx context.Context, t *topology.Snapshot, where pickWhere) {
	vcs, err := t.VCenterSites(ctx)
	if err != nil {
		return
	}
	slices.SortStableFunc(vcs, func(a, b topology.VCenterSite) int {
		in := func(x topology.VCenterSite) int {
			if x.Name == where.VC || where.VC == "" && where.Site != "" && x.Site == where.Site {
				return 0
			}
			return 1
		}
		return in(a) - in(b)
	})
	q := s.quiet()
	// Each storage platform: its cases pick only among its VMs. A few per
	// platform first (the first pick of a NetApp or PowerMax case must not
	// wait for every vCenter), the rest after the vCenters.
	platforms := func(enough int) {
		want := map[string]string{"ontap": "netapp", "powermax": "pmax", "powerflex": "pflex"}
		inv, err := t.ArrayInventory(ctx)
		if err != nil {
			return
		}
		rand.Shuffle(len(inv), func(i, j int) { inv[i], inv[j] = inv[j], inv[i] })
		for _, a := range inv {
			pl := want[a.Platform]
			if pl == "" || a.LUNs == 0 || ctx.Err() != nil {
				continue
			}
			if len(q.quietFor(where, []string{pl})) >= enough {
				continue
			}
			s.warmList(ctx, t, topology.VMFilter{Array: a.Name, Site: where.Site, VC: where.VC}, func() bool {
				return len(q.quietFor(where, []string{pl})) >= enough
			})
		}
	}
	platforms(quietFirst)
	defer platforms(3 * quietPerVC)
	for _, vc := range vcs {
		if ctx.Err() != nil {
			return
		}
		if len(q.quietFor(pickWhere{VC: vc.Name}, nil)) >= quietPerVC {
			continue
		}
		s.warmList(ctx, t, topology.VMFilter{VC: vc.Name}, func() bool {
			return len(q.quietFor(pickWhere{VC: vc.Name}, nil)) >= quietPerVC
		})
	}
}

// warmList diagnoses up to quietTriesVC VMs of the list (four random
// windows: neighbours share trouble) until enough says so.
func (s *Server) warmList(ctx context.Context, t *topology.Snapshot, f topology.VMFilter, enough func() bool) {
	q := s.quiet()
	_, total, err := t.ListVMs(ctx, f, topology.Page{Limit: 1})
	if err != nil || total == 0 {
		return
	}
	var rows []topology.VMRow
	for range 4 {
		r, _, _ := t.ListVMs(ctx, f, topology.Page{Offset: rand.IntN(max(total-10, 0) + 1), Limit: quietTriesVC / 4})
		rows = append(rows, r...)
	}
	var wg sync.WaitGroup
	jobs := make(chan topology.VMRow)
	for range quietWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range jobs {
				if ctx.Err() != nil {
					continue
				}
				if _, ok := q.known(r.VC, r.Name); ok {
					continue
				}
				if d, err := s.vmDetail(t, r.VC, r.Name); err == nil {
					s.pathTrouble(t, d)
				}
			}
		}()
	}
	for _, r := range rows {
		if ctx.Err() != nil || enough() {
			break
		}
		jobs <- r
	}
	close(jobs)
	wg.Wait()
}

// allowBusy: a plan for the last-resort pick takes a VM with trouble of its
// own, with a warning, instead of refusing it.
type allowBusyKey struct{}

func withAllowBusy(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowBusyKey{}, true)
}

func allowsBusy(ctx context.Context) bool {
	v, _ := ctx.Value(allowBusyKey{}).(bool)
	return v
}

// RunGameDayWarm fills the quiet index once a minute after the API starts,
// so the first Game Day pick after a restart or an upgrade reads it instead
// of diagnosing VMs while the player waits. It is the same bounded warm-up
// the Game Day page starts (quietWarmTime, quietWorkers), done once.
func (s *Server) RunGameDayWarm(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	s.warmQuiet(pickWhere{})
}

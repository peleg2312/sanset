package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// SANset picks the test VM itself (Gilad 2026-12-13: "select the best
// matching VM, don't let me select"). For a case it looks where the case's
// platform lives (a NetApp case among VMs on a NetApp cluster, PowerFlex on
// a PowerFlex system, PowerMax on a PowerMax array), tries VMs at random
// and keeps the first one the plan says fits: its path has what the case
// needs, enough neighbours for the root, and SANset sees nothing off on it
// already (pathTrouble), so the game's numbers are the only trouble. A lab
// game takes only VMs that look like test gear (gameday.TestNames on the VM
// or its host) or sit in a lab vCenter: SANset never picks a production VM
// for commands that change real systems.

// pickBudget: how long one pick may look, and how many VMs it may try.
const pickTries = 400

// pickWhere narrows the pick: a site, a vCenter (both optional).
type pickWhere struct{ Site, VC string }

// pickBudget: under the API's 10 s answer limit (a var: tests under -race run slower).
var pickBudget = 8 * time.Second

var errNoPick = errors.New("no VM fits this case right now")

// gamePicks: the VM picked for a (scenario, mode, player) stays the same for
// a while, so the plan shown and the game started are about the same VM.
var gamePicks sync.Map // key -> gamePick

type gamePick struct {
	vm  string
	exp time.Time
}

func pickKey(s *Server, sc, mode, who string) string {
	return fmt.Sprintf("%p|%s|%s|%s", s, sc, mode, who)
}

// pickGameVM returns the best matching VM for sc in mode, with its plan.
// naa, fabric and typed are passed to the plan as the page sends them.
func (s *Server) pickGameVM(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, mode, who string, typed map[string]string, budget time.Duration, where pickWhere) (*topology.VMDetail, *gamePlan, error) {
	key := pickKey(s, sc.ID, mode, who+"|"+where.Site+"|"+where.VC)
	if v, ok := gamePicks.Load(key); ok {
		pk := v.(gamePick)
		if time.Now().Before(pk.exp) {
			if vc, name, ok := vmArg(pk.vm); ok {
				if d, err := s.vmDetail(t, vc, name); err == nil {
					if p := s.buildPlan(withAllowBusy(ctx), t, sc, d, "", "", typed, mode); p.Fits {
						return d, p, nil // the VM kept for this player (a busy last resort stays the same VM)
					}
				}
			}
		}
		gamePicks.Delete(key)
	}
	if pl := platformNamed(sc); pl != "" && mode != "lab" && !s.anyOnPlatform(ctx, t, sc, where) {
		if where.Site != "" || where.VC != "" {
			return nil, nil, errors.New("no VM " + inWhere(where) + " has a disk on " + pl + ": try another site or vCenter, or any")
		}
		return nil, nil, errors.New("no VM has a disk on " + pl)
	}
	s.warmQuiet(where)
	deadline := time.Now().Add(budget)
	tried := map[string]bool{}
	var st pickStats
	for round := 0; round < 12 && time.Now().Before(deadline) && ctx.Err() == nil; round++ {
		// A case only a few VMs fit (one FI domain, one array type) may
		// miss in one random draw: draw again while time is left.
		if d, p := s.tryPick(ctx, t, sc, mode, typed, tried, deadline, where, &st, round == 0 && mode != "lab"); d != nil {
			gamePicks.Store(key, gamePick{vm: d.VC + "/" + d.Name, exp: time.Now().Add(15 * time.Minute)})
			return d, p, nil
		}
		if mode == "lab" {
			break // the lab list is every test-looking VM already
		}
	}
	// Last resort for a simulated game: the VM with the least trouble of
	// its own that fits the case otherwise, with a warning on the plan.
	if mode == "sim" {
		for _, e := range s.quiet().busyFor(where, sc.Platforms) {
			if ctx.Err() != nil {
				break
			}
			d, err := s.vmDetail(t, e.VC, e.Name)
			if err != nil {
				continue
			}
			if p := s.buildPlan(withAllowBusy(ctx), t, sc, d, "", "", typed, mode); p.Fits {
				gamePicks.Store(key, gamePick{vm: d.VC + "/" + d.Name, exp: time.Now().Add(15 * time.Minute)})
				return d, p, nil
			}
		}
	}
	if mode == "lab" {
		return nil, nil, errors.New("no test VM fits this case: SANset looks for VMs or hosts named test, lab, dev, poc or sandbox, or in a lab vCenter (Settings > Game lab)")
	}
	if st.planned > 0 && st.busy*10 >= st.planned*8 {
		// Most VMs here already show trouble of their own: say so, not just "none".
		w := ""
		if where.Site != "" || where.VC != "" {
			w = " " + inWhere(where)
		}
		return nil, nil, fmt.Errorf("SANset already sees trouble on the paths of the VMs it tried%s (%d of %d), and a game must not mix with real trouble: try another site or vCenter, or any", w, st.busy, st.planned)
	}
	if where.Site != "" || where.VC != "" {
		return nil, nil, errors.New("no VM fits this case " + inWhere(where) + " right now: try another site or vCenter, or any")
	}
	return nil, nil, errNoPick
}

func inWhere(w pickWhere) string {
	switch {
	case w.VC != "":
		return "in vCenter " + w.VC
	default:
		return "at site " + w.Site
	}
}

// tryPick: one draw of candidates, the first that fits. Plans run
// pickWorkers at a time: most of a plan is waiting on metric reads, and a
// narrowed pick (one site or vCenter) needs many tries in a busy estate.
func (s *Server) tryPick(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, mode string, typed map[string]string, tried map[string]bool, deadline time.Time, where pickWhere, st *pickStats, quietOnly bool) (*topology.VMDetail, *gamePlan) {
	wctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var (
		mu    sync.Mutex
		gotD  *topology.VMDetail
		gotP  *gamePlan
		wg    sync.WaitGroup
		queue = make(chan topology.VMRow)
	)
	// busyCluster: trouble SANset already sees sits on what a cluster shares
	// (its FI domain, port-channel, array group): after three such VMs in
	// one cluster, its other VMs are not worth a plan.
	busyCluster := func(c topology.VMRow) bool {
		return c.Cluster != "" && tried["cluster:"+c.VC+"/"+c.Cluster+"#3"]
	}
	for range pickWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range queue {
				if wctx.Err() != nil {
					continue
				}
				d, err := s.vmDetail(t, c.VC, c.Name)
				if err != nil {
					continue
				}
				p := s.buildPlan(wctx, t, sc, d, "", "", typed, mode)
				mu.Lock()
				switch {
				case wctx.Err() != nil && gotD == nil:
					// out of time: a plan cut short says nothing
				case p.Fits && gotD == nil:
					gotD, gotP = d, p
					cancel()
				case !strings.HasPrefix(p.Why, whyBusy):
					st.planned++
				case c.Cluster == "":
					st.planned++
					st.busy++
				default:
					st.planned++
					st.busy++
					ck := "cluster:" + c.VC + "/" + c.Cluster
					for i := 1; i <= 3; i++ {
						if k := fmt.Sprintf("%s#%d", ck, i); !tried[k] {
							tried[k] = true
							break
						}
					}
				}
				mu.Unlock()
			}
		}()
	}
	n := 0
	cands := s.quietCandidates(sc, where)
	if !quietOnly {
		cands = s.pickCandidates(ctx, t, sc, mode, where)
	}
	for _, c := range cands {
		mu.Lock()
		k := c.VC + "/" + c.Name
		skip := tried[k] || busyCluster(c)
		tried[k] = true
		done := gotD != nil
		mu.Unlock()
		if done || wctx.Err() != nil {
			break
		}
		if skip {
			continue
		}
		if n++; n > pickTries {
			break
		}
		select {
		case queue <- c:
		case <-wctx.Done():
		}
	}
	close(queue)
	wg.Wait()
	if gotD != nil {
		return gotD, gotP
	}
	return nil, nil
}

// pickStats: what one pick saw, for its answer when nothing fits.
type pickStats struct{ planned, busy int }

// pickWorkers: plans at a time in one pick.
const pickWorkers = 6

// pickCandidates: VMs to try for sc, most likely to fit first, shuffled
// within each group so two players get different VMs.
func (s *Server) pickCandidates(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, mode string, where pickWhere) []topology.VMRow {
	var out []topology.VMRow
	seen := map[string]bool{}
	add := func(rows []topology.VMRow) {
		rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		for _, r := range rows {
			if k := r.VC + "/" + r.Name; !seen[k] {
				seen[k] = true
				out = append(out, r)
			}
		}
	}
	list := func(f topology.VMFilter, n int) []topology.VMRow {
		f.Site, f.VC = cmp.Or(where.Site, f.Site), cmp.Or(where.VC, f.VC)
		if where.VC != "" && f.VC != where.VC {
			return nil // a lab vCenter outside the one asked for
		}
		_, total, err := t.ListVMs(ctx, f, topology.Page{Limit: 1})
		if err != nil || total == 0 {
			return nil
		}
		if total <= n {
			rows, _, _ := t.ListVMs(ctx, f, topology.Page{Limit: n})
			return rows
		}
		// Three small windows spread over the list: one window of
		// neighbours shares a cluster, a host or a busy group, and fails
		// together. Each read of a big list costs (tens of ms), so few.
		var rows []topology.VMRow
		w := max(n/3, 5)
		for range 3 {
			r, _, _ := t.ListVMs(ctx, f, topology.Page{Offset: rand.IntN(total - w + 1), Limit: w})
			rows = append(rows, r...)
		}
		return rows
	}
	if mode == "lab" {
		var rows []topology.VMRow
		for _, w := range []string{"test", "tst", "lab", "dev", "poc", "sandbox", "gameday", "practice", "train"} {
			rows = append(rows, list(topology.VMFilter{Q: w}, 200)...)
		}
		for _, l := range s.gameLabSystems() {
			if l.Type == "vcenter" {
				rows = append(rows, list(topology.VMFilter{VC: l.Name}, 200)...)
			}
		}
		add(rows)
		return out
	}
	arrays := platformArrays(ctx, t, sc)
	rand.Shuffle(len(arrays), func(i, j int) { arrays[i], arrays[j] = arrays[j], arrays[i] })
	if len(arrays) > 4 {
		arrays = arrays[:4] // a few arrays a draw: each list read costs, and the next draw takes others
	}
	if len(arrays) > 0 {
		// A platform case: only VMs on that platform's arrays can fit
		// (buildPlan refuses a VM with no disk there).
		var rows []topology.VMRow
		per := max(400/len(arrays), 40)
		for _, a := range arrays {
			rows = append(rows, list(topology.VMFilter{Array: a}, per)...)
		}
		add(rows)
		return out
	}
	add(list(topology.VMFilter{}, 400))
	return out
}

// platformArrays: the arrays of the case's storage platform (none for a
// case with no array platform).
func platformArrays(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario) []string {
	want := map[string]string{"netapp": "ontap", "pmax": "powermax", "pflex": "powerflex"}
	var arrays []string
	if inv, err := t.ArrayInventory(ctx); err == nil {
		for _, pl := range sc.Platforms {
			for _, a := range inv {
				if want[pl] != "" && a.Platform == want[pl] && a.LUNs > 0 {
					arrays = append(arrays, a.Name)
				}
			}
		}
	}
	return arrays
}

// anyOnPlatform: some VM (in where) has a disk on the case's platform.
func (s *Server) anyOnPlatform(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, where pickWhere) bool {
	for _, a := range platformArrays(ctx, t, sc) {
		if _, n, err := t.ListVMs(ctx, topology.VMFilter{Array: a, Site: where.Site, VC: where.VC}, topology.Page{Limit: 1}); err != nil || n > 0 {
			return true // a failed read never blocks the pick
		}
	}
	return false
}

// gameLabSystems: the lab systems of game_lab (config or the Settings screen).
func (s *Server) gameLabSystems() []labSystemRef {
	var out []labSystemRef
	for _, l := range s.labCfg().Systems {
		out = append(out, labSystemRef{Name: l.Name, Type: cmp.Or(l.Type, "")})
	}
	return out
}

type labSystemRef struct{ Name, Type string }

// pickRandomGame: "Surprise me" with no VM: a random case of the level that
// some VM fits, and that VM.
func (s *Server) pickRandomGame(ctx context.Context, t *topology.Snapshot, level, mode, who string, typed map[string]string, where pickWhere) (gameday.Scenario, *topology.VMDetail, *gamePlan, error) {
	var scs []gameday.Scenario
	for _, x := range gameday.All() {
		if (level == "" || x.Level == level) && (mode != "sim" || x.HasSim) && (mode != "lab" || x.Lab != nil) {
			scs = append(scs, x)
		}
	}
	rand.Shuffle(len(scs), func(i, j int) { scs[i], scs[j] = scs[j], scs[i] })
	deadline := time.Now().Add(25 * time.Second)
	for _, sc := range scs {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		if d, p, err := s.pickGameVM(ctx, t, sc, mode, who, typed, min(left, 6*time.Second), where); err == nil {
			return sc, d, p, nil
		}
	}
	return gameday.Scenario{}, nil, nil, errors.New("no case fits a VM right now: try again in a minute")
}

// quietCandidates: the known-quiet VMs of the case's platform in where
// (gameday_quiet.go): the first draw of a pick, with no list to read and no
// diagnosis to run.
func (s *Server) quietCandidates(sc gameday.Scenario, where pickWhere) []topology.VMRow {
	var out []topology.VMRow
	for _, e := range s.quiet().quietFor(where, sc.Platforms) {
		out = append(out, topology.VMRow{VC: e.VC, Name: e.Name, Cluster: e.Cluster})
	}
	return out
}

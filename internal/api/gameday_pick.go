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
func (s *Server) pickGameVM(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, mode, who string, typed map[string]string, budget time.Duration) (*topology.VMDetail, *gamePlan, error) {
	key := pickKey(s, sc.ID, mode, who)
	if v, ok := gamePicks.Load(key); ok {
		pk := v.(gamePick)
		if time.Now().Before(pk.exp) {
			if vc, name, ok := vmArg(pk.vm); ok {
				if d, err := s.vmDetail(t, vc, name); err == nil {
					if p := s.buildPlan(ctx, t, sc, d, "", "", typed, mode); p.Fits {
						return d, p, nil
					}
				}
			}
		}
		gamePicks.Delete(key)
	}
	deadline := time.Now().Add(budget)
	tried := map[string]bool{}
	for round := 0; round < 12 && time.Now().Before(deadline) && ctx.Err() == nil; round++ {
		// A case only a few VMs fit (one FI domain, one array type) may
		// miss in one random draw: draw again while time is left.
		if d, p := s.tryPick(ctx, t, sc, mode, typed, tried, deadline); d != nil {
			gamePicks.Store(key, gamePick{vm: d.VC + "/" + d.Name, exp: time.Now().Add(15 * time.Minute)})
			return d, p, nil
		}
		if mode == "lab" {
			break // the lab list is every test-looking VM already
		}
	}
	if mode == "lab" {
		return nil, nil, errors.New("no test VM fits this case: SANset looks for VMs or hosts named test, lab, dev, poc or sandbox, or in a lab vCenter (Settings > Game lab)")
	}
	return nil, nil, errNoPick
}

// tryPick: one draw of candidates, the first that fits.
func (s *Server) tryPick(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, mode string, typed map[string]string, tried map[string]bool, deadline time.Time) (*topology.VMDetail, *gamePlan) {
	n := 0
	for _, c := range s.pickCandidates(ctx, t, sc, mode) {
		if k := c.VC + "/" + c.Name; tried[k] {
			continue
		} else {
			tried[k] = true
		}
		// Trouble SANset already sees sits on what a cluster shares (its FI
		// domain, port-channel, array group): after three such VMs in one
		// cluster, its other VMs are not worth a plan.
		if ck := "cluster:" + c.VC + "/" + c.Cluster; c.Cluster != "" && tried[ck+"#3"] {
			continue
		}
		n++
		if n > pickTries || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		d, err := s.vmDetail(t, c.VC, c.Name)
		if err != nil {
			continue
		}
		p := s.buildPlan(ctx, t, sc, d, "", "", typed, mode)
		if p.Fits {
			return d, p
		}
		if strings.HasPrefix(p.Why, whyBusy) && c.Cluster != "" {
			ck := "cluster:" + c.VC + "/" + c.Cluster
			for i := 1; i <= 3; i++ {
				if k := fmt.Sprintf("%s#%d", ck, i); !tried[k] {
					tried[k] = true
					break
				}
			}
		}
	}
	return nil, nil
}

// pickCandidates: VMs to try for sc, most likely to fit first, shuffled
// within each group so two players get different VMs.
func (s *Server) pickCandidates(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, mode string) []topology.VMRow {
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
		_, total, err := t.ListVMs(ctx, f, topology.Page{Limit: 1})
		if err != nil || total == 0 {
			return nil
		}
		if total <= n {
			rows, _, _ := t.ListVMs(ctx, f, topology.Page{Limit: n})
			return rows
		}
		// Ten small windows spread over the list: one window of neighbours
		// shares a cluster, a host or a busy group, and fails together.
		var rows []topology.VMRow
		w := max(n/10, 5)
		for range 10 {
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
	want := map[string]string{"netapp": "ontap", "pmax": "powermax", "pflex": "powerflex"}
	var arrays []string
	if inv, err := t.ArrayInventory(ctx); err == nil {
		for _, pl := range sc.Platforms {
			for _, a := range inv {
				if a.Platform == want[pl] && a.LUNs > 0 {
					arrays = append(arrays, a.Name)
				}
			}
		}
	}
	if len(arrays) > 0 {
		var rows []topology.VMRow
		per := max(400/len(arrays), 40)
		for _, a := range arrays {
			rows = append(rows, list(topology.VMFilter{Array: a}, per)...)
		}
		add(rows)
	}
	add(list(topology.VMFilter{}, 400))
	return out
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
func (s *Server) pickRandomGame(ctx context.Context, t *topology.Snapshot, level, mode, who string, typed map[string]string) (gameday.Scenario, *topology.VMDetail, *gamePlan, error) {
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
		if d, p, err := s.pickGameVM(ctx, t, sc, mode, who, typed, min(left, 6*time.Second)); err == nil {
			return sc, d, p, nil
		}
	}
	return gameday.Scenario{}, nil, nil, errors.New("no case fits a VM right now: try again in a minute")
}

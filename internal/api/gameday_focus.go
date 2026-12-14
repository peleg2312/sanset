package api

import (
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/gameday"
)

// gameFocus: what a simulated game is about, for the estate-wide pages of
// its practice view (Home's slow VMs and causes, the brief). Those pages
// rank the whole estate and cut (the worst 200 VMs): on a site with many
// slow VMs a 7 ms game VM sits below the cut, so Home never showed the
// game. The practice view puts the game's VMs first, and (not in a
// detective game, where it would name the answer) one cause row for the
// game's problem, built from the case and the game's own objects.
type gameFocus struct {
	vms   []string // vc/name: the game VM first, then the VMs the game spreads to
	cause *Cause   // nil in a detective game
}

// newGameFocus builds the focus from the game's vars and its laid rules.
func newGameFocus(g GameRun, sc gameday.Scenario, rules []gameday.Rule) *gameFocus {
	f := &gameFocus{}
	seen := map[string]bool{}
	add := func(vc, name string) {
		if vc == "" || name == "" || strings.Contains(vc+name, "{{") {
			return
		}
		if k := vmKey(vc, name); !seen[k] {
			seen[k] = true
			f.vms = append(f.vms, k)
		}
	}
	v := g.Vars
	add(v["vc"], v["vm"])
	for _, r := range rules {
		if strings.HasPrefix(r.Metric, "sanset_vm_") && strings.Contains(r.Metric, "latency") && !r.Plus && r.Factor == 0 && r.Value > 0 {
			add(r.Labels["vc"], r.Labels["vm"])
		}
	}
	if !g.Blind {
		f.cause = gameCause(sc, v)
	}
	return f
}

// gameCause is the Home cause row of a game's problem ("" kind fields when
// the game names none of the objects): the same kinds rootcause.go makes.
func gameCause(sc gameday.Scenario, v map[string]string) *Cause {
	code := sc.Cause
	c := &Cause{Key: "game:" + sc.ID}
	switch {
	case strings.HasPrefix(code, "fi-") && v["fi"] != "":
		dom, side, _ := strings.Cut(v["fi"], " ")
		c.Kind, c.Platform, c.Array, c.Group, c.Items = "fi", "fabric", dom, side, []string{gameday.CauseName(code)}
	case strings.HasPrefix(code, "fab-") && (v["switch"] != "" || v["array_switch"] != ""):
		c.Kind, c.Platform, c.Group = "fabric", "fabric", "over-utilization"
		if strings.Contains(code, "drain") || strings.Contains(code, "credit") || strings.Contains(code, "crc") || strings.Contains(code, "rxwait") {
			c.Group = "slow-drain"
		}
		sw, p := v["switch"], v["port"]
		if sc.Where == "array-port" && v["array_switch"] != "" || sw == "" {
			sw, p = v["array_switch"], v["array_port"]
		}
		c.Members, c.Objects = []string{sw + " " + p}, 1
	case strings.HasPrefix(code, "na-") && v["na_cluster"] != "":
		c.Kind, c.Platform, c.Array, c.Group = "aggr", "netapp", v["na_cluster"], v["na_aggr"]
		if v["na_svm"] != "" && v["na_volume"] != "" {
			c.Members, c.Objects = []string{v["na_svm"] + "/" + v["na_volume"]}, 1
		}
	case strings.HasPrefix(code, "pmax-") && v["pmax_sg"] != "":
		c.Kind, c.Platform, c.Array, c.Group = "group", "powermax", v["pmax_array"], v["pmax_sg"]
		c.Members, c.Objects = []string{v["pmax_sg"]}, 1
	case strings.HasPrefix(code, "pf-") && v["pf_pool"] != "":
		c.Kind, c.Platform, c.Array, c.Group = "pool", "powerflex", v["pf_system"], v["pf_pool"]
		if v["pf_volume"] != "" {
			c.Members, c.Objects = []string{v["pf_volume"]}, 1
		}
	case v["host"] != "":
		c.Kind, c.Host = "host", v["host"]
	default:
		return nil
	}
	return c
}

// focusSlow puts the game's slow VMs at the head of the estate's slow list
// (before the cut), each under the game's cause, and the game's cause first
// among the causes. byKey finds a VM row for a key not yet listed.
func (f *gameFocus) focusSlow(e *Estate, slow []string, byKey func(string) (SlowVM, bool)) {
	if f == nil {
		return
	}
	isSlow := map[string]bool{}
	for _, k := range slow {
		isSlow[k] = true
	}
	rank := map[string]int{}
	var mine []string
	for _, k := range f.vms {
		if isSlow[k] {
			rank[k] = len(mine)
			mine = append(mine, k)
		}
	}
	if len(mine) == 0 && f.cause == nil {
		return
	}
	at := map[string]int{}
	for i, r := range e.Slow {
		at[vmKey(r.VC, r.Name)] = i
	}
	for _, k := range mine {
		if _, ok := at[k]; ok {
			continue
		}
		if r, ok := byKey(k); ok {
			at[k] = len(e.Slow)
			e.Slow = append(e.Slow, r)
		}
	}
	if f.cause != nil && len(mine) > 0 {
		c := *f.cause
		c.Count = len(mine)
		c.VMs = slices.Clone(mine[:min(len(mine), 12)])
		c.VMsOn = len(mine)
		for _, k := range mine {
			if i, ok := at[k]; ok {
				e.Slow[i].Cause = c.Key
				if e.vmCause != nil {
					e.vmCause[k] = c.Key
				}
				if c.Measure.Now == nil {
					c.Measure = e.Slow[i].Measure
				}
			}
		}
		e.Causes = append([]Cause{c}, slices.DeleteFunc(e.Causes, func(x Cause) bool { return x.Key == c.Key })...)
	}
	slices.SortStableFunc(e.Slow, func(a, b SlowVM) int {
		ra, oka := rank[vmKey(a.VC, a.Name)]
		rb, okb := rank[vmKey(b.VC, b.Name)]
		switch {
		case oka && okb:
			return ra - rb
		case oka:
			return -1
		case okb:
			return 1
		}
		return 0
	})
}

// first puts the game's VMs that are among keys at the front, the rest in
// their order (nil-safe: no game, keys as they are).
func (f *gameFocus) first(keys []string) []string {
	if f == nil || len(f.vms) == 0 {
		return keys
	}
	in := map[string]bool{}
	for _, k := range keys {
		in[k] = true
	}
	out := make([]string, 0, len(keys))
	pinned := map[string]bool{}
	for _, k := range f.vms {
		if in[k] && !pinned[k] {
			pinned[k] = true
			out = append(out, k)
		}
	}
	for _, k := range keys {
		if !pinned[k] {
			out = append(out, k)
		}
	}
	return out
}

// rank: the game VM 0, the VMs it spreads to 1, the rest 2.
func (f *gameFocus) rank(k string) int {
	switch i := slices.Index(f.vmsOrNil(), k); {
	case i == 0:
		return 0
	case i > 0:
		return 1
	}
	return 2
}

func (f *gameFocus) vmsOrNil() []string {
	if f == nil {
		return nil
	}
	return f.vms
}

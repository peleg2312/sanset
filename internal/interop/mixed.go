package interop

import (
	"sort"
)

// Mixed versions inside one ESXi cluster or one UCS domain. This needs no
// pack: hosts that should be alike (same cluster, same HBA model) but run
// different drivers, firmware or ESXi builds behave differently under load
// and on failover, and the odd ones are often the hosts a rollout missed.

// MixedValue is one value seen in a group and the hosts on it.
type MixedValue struct {
	Value  string   `json:"value"`
	Hosts  int      `json:"hosts"`
	Sample []string `json:"sample"` // up to 5 host keys (vc/host)
}

// MixedGroup is one cluster or UCS domain where one thing has more than one value.
type MixedGroup struct {
	Scope   string       `json:"scope"` // cluster | ucs
	Name    string       `json:"name"`  // vc/cluster, or the UCS domain
	VC      string       `json:"vc,omitempty"`
	Site    string       `json:"site,omitempty"`
	What    string       `json:"what"`            // HBA driver | HBA firmware | ESXi build
	Model   string       `json:"model,omitempty"` // the HBA model compared (driver and firmware)
	Hosts   int          `json:"hosts"`           // hosts with a known value
	Unknown int          `json:"unknown"`         // hosts of the group with no value
	Values  []MixedValue `json:"values"`          // most hosts first
	// Odd: the hosts not on the most common value (up to 20), OddCount all of them.
	Odd      []string `json:"odd"`
	OddCount int      `json:"odd_count"`
}

const (
	WhatDriver   = "HBA driver"
	WhatFirmware = "HBA firmware"
	WhatESXi     = "ESXi build"
)

// Mixed finds the clusters and UCS domains whose hosts run more than one
// HBA driver or firmware for the same HBA model, and the clusters with more
// than one ESXi build. Unknown values are counted, never guessed: a host with
// no driver known does not make a group mixed.
func Mixed(hosts []Host) []MixedGroup {
	type gk struct{ scope, name, what, model string }
	type gv struct {
		vc, site string
		vals     map[string][]string
		unknown  map[string]bool
	}
	groups := map[gk]*gv{}
	add := func(k gk, vc, site, host, val string) {
		g := groups[k]
		if g == nil {
			g = &gv{vc: vc, site: site, vals: map[string][]string{}, unknown: map[string]bool{}}
			groups[k] = g
		}
		if val == "" {
			g.unknown[host] = true
			return
		}
		for _, h := range g.vals[val] {
			if h == host {
				return
			}
		}
		g.vals[val] = append(g.vals[val], host)
	}
	for _, h := range hosts {
		key := h.Key()
		if h.Cluster != "" {
			add(gk{"cluster", h.VC + "/" + h.Cluster, WhatESXi, ""}, h.VC, h.Site, key, h.ESXi)
		}
		for _, c := range cards(h) {
			if c.Model == "" && c.Driver == "" && c.Firmware == "" {
				continue // no HBA details at all: nothing to compare
			}
			for _, sc := range []struct{ scope, name, vc string }{{"cluster", h.VC + "/" + h.Cluster, h.VC}, {"ucs", h.UCSDomain, ""}} {
				if sc.name == "" || sc.scope == "cluster" && h.Cluster == "" {
					continue
				}
				add(gk{sc.scope, sc.name, WhatDriver, c.Model}, sc.vc, h.Site, key, c.Driver)
				add(gk{sc.scope, sc.name, WhatFirmware, c.Model}, sc.vc, h.Site, key, c.Firmware)
			}
		}
	}
	var out []MixedGroup
	for k, g := range groups {
		if len(g.vals) < 2 {
			continue
		}
		mg := MixedGroup{Scope: k.scope, Name: k.name, VC: g.vc, Site: g.site, What: k.what, Model: k.model, Odd: []string{}}
		for v, hs := range g.vals {
			sort.Strings(hs)
			mg.Values = append(mg.Values, MixedValue{Value: v, Hosts: len(hs), Sample: hs[:min(5, len(hs))]})
			mg.Hosts += len(hs)
		}
		// A host with two values (two cards of one model on different
		// firmware) counts once per value; Unknown only hosts with no value.
		for h := range g.unknown {
			known := false
			for _, hs := range g.vals {
				known = known || contains(hs, h)
			}
			if !known {
				mg.Unknown++
			}
		}
		sort.Slice(mg.Values, func(i, j int) bool {
			if mg.Values[i].Hosts != mg.Values[j].Hosts {
				return mg.Values[i].Hosts > mg.Values[j].Hosts
			}
			return mg.Values[i].Value < mg.Values[j].Value
		})
		top := mg.Values[0].Value
		var odd []string
		for v, hs := range g.vals {
			if v != top {
				odd = append(odd, hs...)
			}
		}
		sort.Strings(odd)
		mg.OddCount = len(odd)
		mg.Odd = odd[:min(20, len(odd))]
		out = append(out, mg)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Scope != b.Scope {
			return a.Scope < b.Scope // cluster before ucs
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.What != b.What {
			return a.What < b.What
		}
		return a.Model < b.Model
	})
	return out
}

package topology

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// InventoryMaxAge: a PowerMax or PowerFlex inventory older than this at build
// time is reported (kind inventory_stale). Its objects stay in the topology,
// as last known; the collector saves each hourly.
const InventoryMaxAge = 3 * time.Hour

// freshestArrays makes each array come from the server that read it last
// when another copy is older than InventoryMaxAge. An array two servers report (embedded and
// standalone Unisphere, or a server being replaced) used to be merged with
// the first server by name winning, so a server whose collector had been
// down for days still decided the device list: devices deleted since came
// back and the masking was the old one. Copies read around the same time still
// merge. The input is not changed.
func freshestArrays(invs []*unisphere.Inventory) []*unisphere.Inventory {
	newest := map[string]time.Time{}
	count := map[string]int{}
	for _, inv := range invs {
		for _, a := range inv.Arrays {
			count[a.Array]++
			if inv.Collected.After(newest[a.Array]) {
				newest[a.Array] = inv.Collected
			}
		}
	}
	// A copy is dropped only when another copy was read more than
	// InventoryMaxAge after it: servers read within the same hour (or with no
	// read time) still merge, each adding the storage groups it sees.
	drop := func(inv *unisphere.Inventory, array string) bool {
		return count[array] > 1 && !inv.Collected.IsZero() && newest[array].Sub(inv.Collected) > InventoryMaxAge
	}
	changed := false
	for _, inv := range invs {
		for _, a := range inv.Arrays {
			changed = changed || drop(inv, a.Array)
		}
	}
	if !changed {
		return invs
	}
	out := make([]*unisphere.Inventory, 0, len(invs))
	for _, inv := range invs {
		c := *inv
		c.Arrays = nil
		for _, a := range inv.Arrays {
			if !drop(inv, a.Array) {
				c.Arrays = append(c.Arrays, a)
			}
		}
		out = append(out, &c)
	}
	return out
}

// markStaleInventories records an issue for each PowerMax and PowerFlex
// inventory last read more than InventoryMaxAge before at: a file left by a
// collector that stopped (or a source removed from the config but not from
// the disk) was shown as current.
func markStaleInventories(w *writer, in Inputs, at time.Time) {
	for _, p := range in.PowerMax {
		if !p.Collected.IsZero() && at.Sub(p.Collected) > InventoryMaxAge {
			w.issue("inventory_stale", "", "powermax/"+p.Source, fmt.Sprintf("last read %s: its devices are as of then", p.Collected.Local().Format("2006-01-02 15:04 MST")))
		}
	}
	for _, p := range in.PowerFlex {
		if !p.Collected.IsZero() && at.Sub(p.Collected) > InventoryMaxAge {
			w.issue("inventory_stale", "", "powerflex/"+p.Name, fmt.Sprintf("last read %s: its volumes are as of then", p.Collected.Local().Format("2006-01-02 15:04 MST")))
		}
	}
}

// MetaUnreadInventories is the meta key listing the configured PowerMax and
// PowerFlex sources with no readable inventory, as "powermax/<source>" and
// "powerflex/<source>" joined by commas (empty when all were read). Their
// arrays, devices and volumes are missing from this snapshot: unknown, not
// absent. A page or removal check that says "no array holds this", "mapped
// nowhere" or "safe" must treat a listed source as unknown.
const MetaUnreadInventories = "inventories_unread"

// inventoriesUnread lists the configured PowerMax and PowerFlex sources that
// have no inventory in in, sorted ("powermax/x", "powerflex/y").
func (in Inputs) inventoriesUnread() []string {
	var out []string
	for _, n := range in.PowerMaxExpected {
		if !slices.ContainsFunc(in.PowerMax, func(p *unisphere.Inventory) bool { return p.Source == n }) {
			out = append(out, "powermax/"+n)
		}
	}
	for _, n := range in.PowerFlexExpected {
		if !slices.ContainsFunc(in.PowerFlex, func(p *powerflex.Inventory) bool { return p.Name == n }) {
			out = append(out, "powerflex/"+n)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// markUnreadInventories records an issue (inventory_unread) and the meta key
// for each configured PowerMax or PowerFlex source with no inventory.
func markUnreadInventories(w *writer, in Inputs) {
	un := in.inventoriesUnread()
	for _, o := range un {
		w.issue("inventory_unread", "", o, "no readable inventory: its devices are not in this snapshot (unknown, not absent)")
	}
	w.exec("INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)", MetaUnreadInventories, strings.Join(un, ","))
}

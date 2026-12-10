package topology

import (
	"fmt"
	"time"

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

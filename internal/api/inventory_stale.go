package api

// Removal answers on an old inventory. The topology snapshot is rebuilt from
// the last saved inventory of every source, so a source that stopped
// answering (circuit breaker, password, kuparashit export not running) leaves
// its objects frozen while the page still said "safe to unmask": a datastore,
// mapping or PV made since is missing. Delete checks and Reclaim now say
// "check first" while a source that decides the answer is stale.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// invStaleAfter: arrays and PowerFlex systems save their inventory about
// hourly and their numbers are marked stale after 10-15 minutes. A removal
// answer waits for three hours, so a slow cycle does not flap every row.
const invStaleAfter = 3 * time.Hour

// invAge says which inventories are too old for a removal answer. Items
// are short ("OpenShift ocp-3, 5 h old"): the reasons are on Settings >
// Sources, and a removal panel listing every source's error ran to 40 lines.
type invAge struct {
	all    []invItem          // vCenter exports, OpenShift: any device may be used there
	object map[string]invItem // PowerMax array or PowerFlex system -> its item
	unsure string             // the age of the sources could not be read
}

// invItem is one stale source: its kind ("OpenShift") and "name, age".
type invItem struct{ kind, what string }

// inventoryAge reads source ages (nil when no metrics store is configured:
// nothing to say then, as for every other metrics-backed hold).
func (s *Server) inventoryAge() *invAge {
	if s.Metrics == nil {
		return nil
	}
	f, err := s.loadFreshness()
	if err != nil || f == nil || f.Error != "" {
		return &invAge{unsure: "SANset could not read how old its source data is (metrics store not answering)."}
	}
	out := f.inventoryAge()
	out.addPaused(s.sourceList())
	return out
}

// addPaused: a paused vcenter source's VMs leave the topology (its direct
// inventory file is pruned), so a LUN only they used would look unused:
// removal answers say "check first" while one is paused.
func (a *invAge) addPaused(srcs []config.Source) {
	for _, src := range srcs {
		if src.Disabled && src.Type == config.TypeVCenter {
			a.all = append(a.all, invItem{"vCenter", src.Name + ", paused"})
		}
	}
}

func ageOf(a SourceAge) string {
	if a.AgeSeconds == nil {
		return "never read"
	}
	return ageText(*a.AgeSeconds) + " old"
}

func (f *freshnessResp) inventoryAge() *invAge {
	out := &invAge{object: map[string]invItem{}}
	for _, a := range f.Sources {
		if a.AgeSeconds == nil && !a.Stale && len(a.StaleVCs) == 0 {
			continue
		}
		switch a.Type {
		case "kuparashit":
			if a.Stale {
				out.all = append(out.all, invItem{"vCenter export", a.Name + ", " + ageOf(a)})
			} else if len(a.StaleVCs) > 0 {
				// One vCenter's export stopped changing while the others did:
				// its datastores, RDMs and VMs are as of the day it froze.
				for _, vc := range a.StaleVCs {
					out.all = append(out.all, invItem{"vCenter export", vc + ", unchanged for over a day"})
				}
			}
		case config.TypeOCP:
			// A cluster never read is the topology's own "OpenShift PVCs on X
			// (not read)" hold already; here only one read before and now old.
			if a.Stale && a.AgeSeconds != nil {
				out.all = append(out.all, invItem{"OpenShift", a.Name + ", " + ageOf(a)})
			}
		case config.TypeUnisphere, config.TypePowerFlex:
			if a.AgeSeconds != nil && *a.AgeSeconds > invStaleAfter.Seconds() {
				kind := "PowerMax"
				if a.Type == config.TypePowerFlex {
					kind = "PowerFlex"
				}
				objs := a.Covers
				if a.Type == config.TypeUnisphere {
					// Every array of the source: an array that streams its
					// performance numbers (Streams, not in Covers) still has
					// its inventory from this Unisphere.
					objs = slices.Clone(a.Covers)
					for arr, src := range f.Arrays {
						if src == a.Name {
							objs = append(objs, arr)
						}
					}
				}
				for _, c := range objs {
					out.object[c] = invItem{kind, c + ", " + ageOf(a)}
				}
			}
		}
	}
	return out
}

// items are the stale sources (none: the inventories are current) for a
// device on objects (array or system, "" for none).
func (a *invAge) items(objects ...string) []invItem {
	if a == nil {
		return nil
	}
	out := slices.Clone(a.all)
	for _, o := range objects {
		if it, ok := a.object[o]; ok && o != "" {
			out = append(out, it)
		}
	}
	return out
}

// text is the hold for a device page or a Reclaim row ("" when current):
// one short sentence, at most 3 names per kind.
func (a *invAge) text(objects ...string) string {
	if a == nil {
		return ""
	}
	its := a.items(objects...)
	if len(its) == 0 {
		if a.unsure != "" {
			return a.unsure + " Check first."
		}
		return ""
	}
	var kinds []string
	by := map[string][]string{}
	for _, it := range its {
		if _, ok := by[it.kind]; !ok {
			kinds = append(kinds, it.kind)
		}
		by[it.kind] = append(by[it.kind], it.what)
	}
	var parts []string
	for _, k := range kinds {
		w := by[k]
		more := ""
		if len(w) > 3 {
			more = fmt.Sprintf(" and %d more", len(w)-3)
			w = w[:3]
		}
		parts = append(parts, k+" "+strings.Join(w, "; ")+more)
	}
	return "Not current: " + strings.Join(parts, "; ") + ". A mapping made since is missing (Settings > Sources says why). Check first."
}

package api

// Removal answers on an old inventory. The topology snapshot is rebuilt from
// the last saved inventory of every source, so a source that stopped
// answering (circuit breaker, password, kuparashit export not running) leaves
// its objects frozen while the page still said "safe to unmask": a datastore,
// mapping or PV made since is missing. Delete checks and Reclaim now say
// "check first" while a source that decides the answer is stale.

import (
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// invStaleAfter: arrays and PowerFlex systems save their inventory about
// hourly and their numbers are marked stale after 10-15 minutes. A removal
// answer waits for three hours, so a slow cycle does not flap every row.
const invStaleAfter = 3 * time.Hour

// invAge says which inventories are too old for a removal answer.
type invAge struct {
	all    []string          // vCenter exports, OpenShift: any device may be used there
	object map[string]string // PowerMax array or PowerFlex system -> why
	unsure string            // the age of the sources could not be read
}

// inventoryAge reads source ages (nil when no metrics store is configured:
// nothing to say then, as for every other metrics-backed hold).
func (s *Server) inventoryAge() *invAge {
	if s.Metrics == nil {
		return nil
	}
	f, err := s.loadFreshness()
	if err != nil || f == nil || f.Error != "" {
		return &invAge{unsure: "SANset could not read how old its source data is (metrics store not answering), so the inventory may be out of date."}
	}
	return f.inventoryAge()
}

func (f *freshnessResp) inventoryAge() *invAge {
	out := &invAge{object: map[string]string{}}
	for _, a := range f.Sources {
		if a.AgeSeconds == nil && !a.Stale && len(a.StaleVCs) == 0 {
			continue
		}
		switch a.Type {
		case "kuparashit", config.TypeOCP:
			if a.Stale {
				out.all = append(out.all, a.Note)
			} else if len(a.StaleVCs) > 0 {
				// One vCenter's export stopped changing while the others did:
				// its datastores, RDMs and VMs are as of the day it froze.
				out.all = append(out.all, fmt.Sprintf("the export of vCenter %s has not changed for over a day while others did (kuparashit may have stopped reading it)", strings.Join(a.StaleVCs, ", ")))
			}
		case config.TypeUnisphere, config.TypePowerFlex:
			if a.AgeSeconds != nil && *a.AgeSeconds > invStaleAfter.Seconds() {
				line := staleLine(a, a.Covers)
				for _, c := range a.Covers {
					out.object[c] = line
				}
			}
		}
	}
	return out
}

// lines are the reasons (none: the inventories are current) for a device on
// object (array or system, "" for none).
func (a *invAge) lines(objects ...string) []string {
	if a == nil {
		return nil
	}
	var out []string
	if a.unsure != "" {
		out = append(out, a.unsure)
	}
	out = append(out, a.all...)
	for _, o := range objects {
		if l := a.object[o]; l != "" && o != "" {
			out = append(out, l)
		}
	}
	return out
}

// text is the hold for a device page or a Reclaim row ("" when current).
func (a *invAge) text(objects ...string) string {
	l := a.lines(objects...)
	if len(l) == 0 {
		return ""
	}
	return fmt.Sprintf("Its sources are not current (%s): a datastore, mapping or volume made since is missing. Check first.", strings.Join(l, "; "))
}

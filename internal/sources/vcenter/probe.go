package vcenter

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
)

// Probe runs one read-only cycle: version, inventory (with every host's
// storage detail), the counter list and one 5-minute numbers read, and says
// what a site must confirm (docs/vendor/vcenter.md, "Probe").
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeVCenter, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	defer c.Logout(ctx)
	var sc *ServiceContent
	err := rec.Step("service content", func() (int, error) {
		var err error
		sc, err = c.Content(ctx)
		return 1, err
	})
	if err != nil {
		return rec.Finish(err)
	}
	a := sc.About
	rec.R.Version = a.Version + " build " + a.Build
	rec.R.Note("vcenter", fmt.Sprintf("%s, API %s, %s", a.FullName, a.APIVersion, a.APIType))
	switch major := majorOf(a.APIVersion); {
	case a.APIType != "" && a.APIType != "VirtualCenter":
		rec.R.Check(probe.Warn, "vcenter type", "this is "+a.APIType+" (an ESXi host?), not a vCenter: point the source at the vCenter")
	case major > 0 && major < 6 || a.APIVersion == "6.0" || strings.HasPrefix(a.APIVersion, "6.0.") || strings.HasPrefix(a.APIVersion, "6.5"):
		rec.R.Check(probe.Warn, "vcenter version", "API "+a.APIVersion+" is older than 6.7: SANset is tested with 6.7, 7.0 and 8.0; reads may miss counters")
	default:
		rec.R.Check(probe.OK, "vcenter version", "API "+a.APIVersion+" (6.7, 7.0, 8.0 supported)")
	}
	err = rec.Step("login", func() (int, error) { return 1, c.login(ctx) })
	if err != nil {
		return rec.Finish(err)
	}
	var inv *Inventory
	err = rec.Step("inventory: hosts (paths), datastores, VMs, host storage detail", func() (int, error) {
		var err error
		inv, err = c.ReadInventory(ctx, c.src.VCName(), c.src.VCenter.PageSize, nil, now, time.Now().Add(2*time.Minute))
		if inv == nil {
			return 0, err
		}
		return len(inv.Hosts) + len(inv.VMs) + len(inv.DS), err
	})
	if err != nil {
		return rec.Finish(err)
	}
	rec.R.Objects = len(inv.Hosts) + len(inv.VMs) + len(inv.DS)
	on, rdm, paths, dead, withHBA := 0, 0, 0, 0, 0
	for _, v := range inv.VMs {
		if v.Power == "poweredOn" {
			on++
		}
		for _, d := range v.Disks {
			if d.RDM != "" {
				rdm++
			}
		}
	}
	for _, h := range inv.Hosts {
		if len(h.HBAs) > 0 {
			withHBA++
		}
		for _, ps := range h.Paths {
			paths += len(ps)
			for _, p := range ps {
				if p.State == "dead" {
					dead++
				}
			}
		}
	}
	rec.R.Note("objects", fmt.Sprintf("%d hosts (%d with FC HBA WWPNs), %d VMs (%d powered on, %d RDMs), %d datastores", len(inv.Hosts), withHBA, len(inv.VMs), on, rdm, len(inv.DS)))
	rec.R.Note("paths", fmt.Sprintf("%d paths, %d dead (per-path state and array port WWPN from config.multipathState)", paths, dead))
	if paths == 0 && len(inv.Hosts) > 0 {
		rec.R.Check(probe.Warn, "host paths", "no host listed a path (config.multipathState empty): the user may lack Host.Config read, or every host is disconnected")
	} else {
		rec.R.Check(probe.OK, "host paths", "per-path state read")
	}
	if withHBA == 0 && len(inv.Hosts) > 0 {
		rec.R.Check(probe.Warn, "host HBAs", "no host listed an FC HBA WWPN (config.storageDevice.hostBusAdapter): SAN paths cannot be joined to the switches")
	}
	if inv.DupVMs > 0 {
		rec.R.Check(probe.Warn, "duplicate VM names", fmt.Sprintf("%d VMs share a name with another VM of this vCenter: only one of each is in the topology", inv.DupVMs))
	}
	for _, p := range inv.Problems {
		rec.R.Check(probe.Warn, "inventory", p)
	}
	var counters map[string]Counter
	err = rec.Step("performance counter list", func() (int, error) {
		var err error
		counters, err = c.ReadCounters(ctx)
		return len(counters), err
	})
	if err != nil {
		return rec.Finish(err)
	}
	var miss []string
	lvl := map[int]int{}
	for _, n := range append(append(append(append([]string{}, vmDiskCounters...), hbaCounters[:6]...), lunCounters...), "cpu.ready.summation") {
		if x, ok := counters[n]; !ok {
			miss = append(miss, n)
		} else {
			lvl[x.Level]++
		}
	}
	if len(miss) > 0 {
		rec.R.Check(probe.Warn, "counters", "missing: "+strings.Join(miss, ", ")+" (those numbers stay empty)")
	} else {
		rec.R.Check(probe.OK, "counters", fmt.Sprintf("all %d counters SANset reads exist (20-second samples need no stats level)", len(vmDiskCounters)+6+len(lunCounters)+1))
	}
	rec.R.Note("stats level", "real-time numbers need no level; refill older than 1 hour reads the 5-minute history, which holds per-disk numbers only at statistics level 3 or more (vCenter > Configure > Statistics)")
	col := NewCollector(c, "")
	col.counters, col.countersAt = counters, now
	col.byKey = map[int]string{}
	for n, x := range counters {
		col.byKey[x.Key] = n
	}
	var samples int
	err = rec.Step("numbers: VMs and hosts, last 10 minutes", func() (int, error) {
		s, newest, done, total, err := col.perf(ctx, inv, now.Truncate(step).Add(-2*step), now, 20)
		samples = len(s)
		if !newest.IsZero() {
			rec.R.Note("newest sample", newest.UTC().Format(time.RFC3339)+" ("+now.Sub(newest).Round(time.Second).String()+" old)")
		}
		rec.R.Note("perf batches", strconv.Itoa(done)+" of "+strconv.Itoa(total))
		return len(s), err
	})
	if err == nil {
		if samples == 0 && on > 0 {
			rec.R.Check(probe.Warn, "numbers", "no VM or host numbers in the last 10 minutes: the user may lack the read-only role's Performance view, or real-time stats are off")
		} else if len(col.missing) > 0 {
			rec.R.Check(probe.Warn, "numbers", fmt.Sprintf("%d powered-on VMs sent no numbers: %s", len(col.missing), preview(col.missing)))
		} else {
			rec.R.Check(probe.OK, "numbers", strconv.Itoa(samples)+" samples")
		}
	}
	return rec.Finish(err)
}

func majorOf(v string) int {
	m, _, _ := strings.Cut(v, ".")
	n, _ := strconv.Atoi(m)
	return n
}

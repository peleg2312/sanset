package vcenter

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources"
)

// Probe runs one read-only cycle (sanset probe): session, the paged
// inventory, the performance setup, one QueryPerf batch on its own (its
// timing), then the whole 5-minute cycle, and logs out.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeVCenter, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	defer c.Close(context.WithoutCancel(ctx)) // runs after Finish: the logout is not in the counts
	if err := rec.Step("login (one session)", func() (int, error) { _, _, err := c.session(ctx); return 0, err }); err != nil {
		return rec.Finish(explained(err))
	}
	a := c.About()
	rec.R.Version = strings.TrimSpace(a.Version + " build " + a.Build)
	rec.R.Note("product", a.FullName)
	rec.R.Note("api version", a.ApiVersion)
	rec.R.Check(versionCheck(a.ApiVersion))

	col := NewCollector(c)
	var inv *Inventory
	err := rec.Step("inventory (container view, paged)", func() (int, error) {
		var err error
		inv, _, err = col.iv.Sync(ctx, now)
		if inv == nil && err == nil {
			err = errors.New("inventory not complete")
		}
		if inv == nil {
			return 0, err
		}
		return len(inv.VMs) + len(inv.Hosts) + len(inv.DS), err
	})
	if err != nil {
		return rec.Finish(explained(err))
	}
	rec.R.Objects = len(inv.VMs) + len(inv.Hosts) + len(inv.DS)
	on, conn, hbas, paths, dead := 0, 0, 0, 0, 0
	for _, v := range inv.VMs {
		if v.Power == "poweredOn" && !v.Template {
			on++
		}
	}
	for _, h := range inv.Hosts {
		if h.Conn == "" || h.Conn == "connected" {
			conn++
		}
		hbas += len(h.HBAs)
		for _, m := range h.MP {
			for _, p := range m.Paths {
				paths++
				if p.State == "dead" {
					dead++
				}
			}
		}
	}
	rec.R.Note("vms", fmt.Sprintf("%d, %d powered on", len(inv.VMs), on))
	rec.R.Note("hosts", fmt.Sprintf("%d, %d connected, %d FC HBAs", len(inv.Hosts), conn, hbas))
	rec.R.Note("datastores", strconv.Itoa(len(inv.DS)))
	rec.R.Note("paths", fmt.Sprintf("%d, %d dead", paths, dead))
	if hbas == 0 && len(inv.Hosts) > 0 {
		rec.R.Check(probe.Warn, "vcenter hba wwns", "no FC HBA on any host: the read-only role may lack Host > Configuration read, or the hosts use iSCSI/NFS only")
	}

	var ps *perfSetup
	err = rec.Step("performance counters and query limit", func() (int, error) {
		var err error
		ps, err = col.setup(ctx)
		if ps == nil {
			return 0, err
		}
		return len(ps.ids), err
	})
	if err != nil {
		return rec.Finish(explained(err))
	}
	rec.R.Note("metric ids per query", fmt.Sprintf("%d (vpxd.stats.maxQueryMetrics: %s, used only if vCenter refuses a real-time batch for its size)", ps.maxMetrics, ps.limitRaw))
	found := len(AllCounters) - len(ps.missing)
	if len(ps.missing) > 0 {
		rec.R.Check(probe.Warn, "vcenter counters", fmt.Sprintf("%d of %d found; missing %s", found, len(AllCounters), strings.Join(ps.missing, ", ")))
	} else {
		rec.R.Check(probe.OK, "vcenter counters", fmt.Sprintf("all %d found", found))
	}

	vmSpecs, hostSpecs, _, _ := col.specs(inv, ps)
	limit := ps.maxMetrics
	_, maxEnt := col.queryShape()
	bs := batches(append(append([]querySpec{}, vmSpecs...), hostSpecs...), limit, maxEnt)
	rec.R.Note("calls per 5-minute cycle", fmt.Sprintf("about %d (%d QueryPerf batches + 2 inventory change reads)", len(bs)+2, len(bs)))
	if len(bs) > 0 {
		ids := 0
		for _, s := range bs[0] {
			ids += len(s.ids)
		}
		_ = rec.Step(fmt.Sprintf("one QueryPerf batch (%d entities, %d metric ids)", len(bs[0]), ids), func() (int, error) {
			lim := limit
			d, _, err := runBatches(ctx, c, bs[:1], now.Add(-Step), 1, &lim, ps.vpxdLimit, nil)
			return len(d), err
		})
	}
	err = rec.Step("full cycle (inventory changes and every batch)", func() (int, error) {
		r, err := col.Cycle(ctx, now)
		if r.Pull.Warn != "" {
			rec.R.Note("cycle warnings", r.Pull.Warn)
		}
		rec.R.Note("vc name", col.VC())
		return len(r.Samples), err
	})
	return rec.Finish(explained(err))
}

// versionCheck: SANset reads vCenter 6.7 (API 6.7) and later.
func versionCheck(api string) (level, name, detail string) {
	maj, rest, _ := strings.Cut(api, ".")
	minor, _, _ := strings.Cut(rest, ".")
	m, err1 := strconv.Atoi(maj)
	n, _ := strconv.Atoi(minor)
	switch {
	case err1 != nil:
		return probe.Info, "vcenter version", "API version " + strconv.Quote(api) + " not understood"
	case m < 6 || m == 6 && n < 7:
		return probe.Warn, "vcenter version", "API " + api + ": SANset is tested with 6.7, 7.0, 8.0 and 9.0"
	}
	return probe.OK, "vcenter version", "API " + api
}

func explained(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(sources.Explain(err))
}

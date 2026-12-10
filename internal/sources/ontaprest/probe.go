package ontaprest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/probe"
)

// Probe runs one read: the inventory, then one read of every performance
// table (counter manager or statistics), and says which way each one went.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(Source, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	var inv *Inventory
	err := rec.Step("cluster, nodes, aggregates, volumes, luns, lun-maps, igroups, fc interfaces, fc ports, namespaces, snapmirror, qos workloads", func() (int, error) {
		var err error
		inv, err = c.ReadInventory(ctx, now)
		if err != nil {
			return 0, err
		}
		return len(inv.Volumes) + len(inv.LUNs) + len(inv.Namespaces) + len(inv.LIFs), nil
	})
	if inv == nil {
		return rec.Finish(err)
	}
	r := rec.R
	r.Version = inv.Version
	if !inv.AtLeast(9, 6, 0) {
		r.Check(probe.Warn, "ontap version", inv.Version+": ONTAP before 9.6 has no REST API; read this cluster with Harvest (ZAPI)")
	}
	r.Note("cluster", inv.Cluster)
	r.Note("inventory", fmt.Sprintf("%d nodes, %d aggregates, %d volumes, %d LUNs (%d with a serial), %d LUN maps, %d igroups, %d FC LIFs (%d with a WWPN), %d NVMe namespaces, %d SnapMirror",
		len(inv.Nodes), len(inv.Aggrs), len(inv.Volumes), len(inv.LUNs), withSerial(inv), len(inv.LunMaps), len(inv.Igroups), len(inv.LIFs), withWWPN(inv), len(inv.Namespaces), len(inv.Mirrors)))
	if n := withReporting(inv); len(inv.LunMaps) > 0 && n == 0 {
		r.Check(probe.Warn, "ontap selective LUN map", "no LUN map has reporting_nodes (ONTAP before 9.10?): every zoned LIF counts as a path")
	}
	for _, n := range inv.Notes {
		r.Check(probe.Warn, "ontap inventory", n)
	}
	col := NewCollector(c)
	col.inv = inv
	var paths []string
	err = rec.Step("performance tables (counter manager, else object statistics)", func() (int, error) {
		n := 0
		var errs []error
		for _, t := range append(append([]tableRead{}, perfTables...), qosVolume, qosDetail) {
			s, _, err := col.readTable(ctx, t)
			if err != nil && !errors.Is(err, errNotHere) {
				errs = append(errs, fmt.Errorf("%s: %w", t.Table, err))
			}
			rows := 0
			if s != nil {
				rows = len(s.Rows)
			}
			n += rows
			paths = append(paths, fmt.Sprintf("%s %s (%d rows)", t.Table, cmpOr(col.PerfPath[t.Table], "none"), rows))
		}
		return n, errors.Join(errs...)
	})
	r.Note("perf path", strings.Join(paths, "; "))
	if col.PerfPath["lun"] == "stats" {
		r.Check(probe.Info, "ontap perf", "no counter manager over REST on this release (9.11+): LUN, volume and FC numbers come from the objects' statistics; no delay centers, no headroom")
	}
	if col.PerfPath["lun"] == "none" {
		r.Check(probe.Warn, "ontap perf", "neither the counter tables nor the LUN statistics answered: no NetApp performance from this source")
	}
	if ref := c.Refused(); len(ref) > 0 {
		r.Check(probe.Info, "ontap fields refused", strings.Join(ref, ", ")+" (older release: read without them)")
	}
	if c.src.ONTAP.EMSOn() {
		var st emsState
		if e := c.readEMS(ctx, &st, now); e != nil {
			r.Check(probe.Warn, "ontap ems", "EMS events not read: "+e.Error())
		} else {
			r.Note("ems", fmt.Sprintf("%d storage events in the last hour", len(st.active)))
		}
	}
	r.Objects = len(inv.Volumes) + len(inv.LUNs) + len(inv.Namespaces) + len(inv.LIFs)
	return rec.Finish(err)
}

func withSerial(inv *Inventory) int {
	n := 0
	for _, l := range inv.LUNs {
		if l.Serial != "" {
			n++
		}
	}
	return n
}

func withWWPN(inv *Inventory) int {
	n := 0
	for _, l := range inv.LIFs {
		if l.WWPN != "" {
			n++
		}
	}
	return n
}

func withReporting(inv *Inventory) int {
	n := 0
	for _, m := range inv.LunMaps {
		if len(m.ReportingNodes) > 0 {
			n++
		}
	}
	return n
}

package vast

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
)

// Probe runs one read-only cycle and says what was found on its own: the API
// root, the sign-in, the version, which collections this version has, how
// mappings and analytics were read, and the units found.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeVAST, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	if err := rec.Step("find API and sign in", func() (int, error) { return 0, c.discover(ctx) }); err != nil {
		return rec.Finish(err)
	}
	rec.R.Note("api root", c.Base())
	rec.R.Note("sign-in", map[string]string{modeAPIToken: "API token (Api-Token header)", modeBearer: "JWT from /token/ (Bearer)", modeBasic: "basic auth"}[c.Mode()])
	var inv *Inventory
	if err := rec.Step("inventory (cluster, nodes, views, quotas, volumes, hosts)", func() (n int, err error) {
		inv, err = c.ReadInventory(ctx, now)
		if inv != nil {
			n = len(inv.Volumes) + len(inv.Views) + len(inv.Hosts) + len(inv.CNodes) + len(inv.DNodes)
		}
		return n, err
	}); err != nil {
		return rec.Finish(err)
	}
	rec.R.Version = inv.Version
	for _, p := range inv.Problems {
		rec.R.Check(probe.Warn, "unreadable data", p)
	}
	rec.R.Note("cluster", fmt.Sprintf("%s (guid %s, psnt %s, state %s)", inv.Cluster, cmp.Or(inv.GUID, "?"), cmp.Or(inv.PSNT, "?"), cmp.Or(inv.State, "?")))
	rec.R.Note("objects", fmt.Sprintf("%d cnodes, %d dnodes, %d tenants, %d views, %d quotas, %d volumes, %d block hosts",
		len(inv.CNodes), len(inv.DNodes), len(inv.Tenants), len(inv.Views), len(inv.Quotas), len(inv.Volumes), len(inv.Hosts)))
	if len(inv.Absent) > 0 {
		rec.R.Note("not on this version", strings.Join(inv.Absent, ", "))
	}
	rec.R.Note("volume mappings", cmp.Or(inv.Mapping, "none read"))
	cp := inv.Capacity
	rec.R.Note("capacity", fmt.Sprintf("physical %d used %d, logical %d used %d bytes, data reduction %.2f:1", cp.PhysicalBytes, cp.PhysicalUsedBytes, cp.LogicalBytes, cp.LogicalUsedBytes, cp.DRR))
	if cp.PhysicalBytes == 0 {
		rec.R.Check(probe.Warn, "cluster capacity", "the cluster object has none of usable_capacity, physical_space (bytes or _tb): capacity is not shown")
	}
	noID := 0
	for _, v := range inv.Volumes {
		if len(v.DeviceIDs()) == 0 {
			noID++
		}
	}
	if noID > 0 {
		rec.R.Check(probe.Warn, "volume NGUID", fmt.Sprintf("%d of %d volumes have no nguid or uuid: they cannot be linked to the hosts' eui.* devices", noID, len(inv.Volumes)))
	}
	states := map[string]int{}
	for _, n := range append(slices.Clone(inv.CNodes), inv.DNodes...) {
		states[cmp.Or(n.State, "(empty)")]++
	}
	var sl []string
	for _, k := range slices.Sorted(maps.Keys(states)) {
		sl = append(sl, fmt.Sprintf("%s %d", k, states[k]))
	}
	rec.R.Note("node states", strings.Join(sl, ", "))
	col := NewCollector(c, "")
	col.inv, col.invAt = inv, now
	var res Result
	err := rec.Step("analytics", func() (int, error) {
		var err error
		res, err = col.Cycle(ctx, now)
		return res.Pull.Objects, err
	})
	rec.R.Objects = res.Pull.Objects
	rec.R.Note("samples", strconv.Itoa(len(res.Samples)))
	for _, t := range []string{ObjCluster, ObjCNode, ObjView, ObjVolume} {
		how := cmp.Or(col.How[t], "not asked")
		if p := col.props[t]; len(p) > 0 {
			how += " (metric names from the catalogue: " + strings.Join(p, " | ") + ")"
		}
		if g, ok := col.unitsSeen[t]; ok {
			how += fmt.Sprintf("; latency read as %s, bandwidth as %s", map[bool]string{true: "ms", false: "µs"}[g.LatencyScale == 1], map[bool]string{true: "MB/s", false: "bytes/s"}[g.BWScale != 1])
		}
		rec.R.Note(t+" analytics", how)
	}
	return rec.Finish(err)
}

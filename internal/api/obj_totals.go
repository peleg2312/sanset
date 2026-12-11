package api

// Totals for objects that have a page of their own outside /o/ (an array, an
// ESXi host): the same ObjPage answer with only its Totals row filled, so the
// array page and the host page draw it with the one component the object
// pages use (web/src/components/ObjTotals.tsx). Read from VictoriaMetrics
// only, one range query per line (sums and rate-weighted latency computed by
// the store), never from the sources.

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("array", objArrayTotals)
	regObj("esx-host", objESXHost)
}

// objArrayTotals answers /api/obj/array?platform=powermax|ontap|powerflex&name=...
func objArrayTotals(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	plat, name := q.Get("platform"), q.Get("name")
	if name == "" {
		return nil, objBad("name is needed")
	}
	var specs []metricSpec
	p := &ObjPage{Kind: "array", KindLabel: "Array", Name: name}
	switch plat {
	case pmaxPlat:
		sel := "{array=" + promQ(name) + "}"
		specs = append(pmaxGroupTotals(sel, true),
			metricSpec{Key: "t_wp", Label: "Cache write pending", Unit: "%", Group: "Cache", Total: true, Warn: 60, Bad: 80,
				Q:    "max(sanset_powermax_array_percent_cache_wp" + sel + ")",
				Note: "writes wait for cache once it nears its limit"})
		p.KindLabel, p.Name = "PowerMax", arrayName(name)
	case "ontap", "netapp":
		specs = naTotalSpecs("{cluster=" + strconv.Quote(name) + "}")
		p.KindLabel = "NetApp"
	case pflexPlat:
		sel := "{system=" + promQ(name) + "}"
		specs = append([]metricSpec{
			{Key: "rio", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(sanset_powerflex_pool_read_iops" + sel + ")"},
			{Key: "wio", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(sanset_powerflex_pool_write_iops" + sel + ")"},
		}, pfTotalSpecs(sel)...)
		p.KindLabel = "PowerFlex"
	default:
		return nil, objBad("platform is powermax, ontap or powerflex")
	}
	p.Up = []ObjLink{{Kind: p.KindLabel, Name: name, Href: arrHref(plat, name)}}
	p.Metrics = s.objMetrics(ctx, specs, rng)
	return p, nil
}

// objESXHost answers /api/obj/esx-host?vc=...&host=...: the host's own load,
// summed over its HBAs (Aria or vCenter), latency weighted by each HBA's I/O.
func objESXHost(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	vc, host := q.Get("vc"), q.Get("host")
	if vc == "" || host == "" {
		return nil, objBad("vc and host are needed")
	}
	rows, err := t.Rows(ctx, `SELECT h.name, COALESCE(h.cluster,'') AS cluster FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?`, vc, host)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	sel := "{vc=" + promQ(vc) + ",host=" + promQ(host) + "}"
	by := func(m string) string { return "max by (vc, host, hba) (sanset_esx_hba_" + m + sel + ")" }
	th := lim()
	specs := []metricSpec{
		{Key: "t_riops", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(" + by("read_iops") + ")"},
		{Key: "t_wiops", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(" + by("write_iops") + ")"},
		{Key: "t_rmbps", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("read_kbps") + ")", Scale: 1.0 / 1024},
		{Key: "t_wmbps", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("write_kbps") + ")", Scale: 1.0 / 1024},
		{Key: "t_rlat", Label: "HBA read latency", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("read_latency_ms"), by("read_iops"))},
		{Key: "t_wlat", Label: "HBA write latency", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("write_latency_ms"), by("write_iops"))},
	}
	p := &ObjPage{Kind: "esx-host", KindLabel: "ESXi host", Name: host, Sub: "Its HBAs together (Aria or vCenter)",
		Up: []ObjLink{{Kind: "vCenter", Name: vc, Href: objHref("vcenter", "name", vc)}}}
	if cl := rowStr(rows[0], "cluster"); cl != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Cluster", Name: cl, Href: objHref("vm-cluster", "vc", vc, "cluster", cl)})
	}
	p.Actions = []ObjLink{{Name: "Host page", Href: hostHref(vc, host)}}
	p.Metrics = s.objMetrics(ctx, specs, rng)
	return p, nil
}

package api

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// NetApp LUN reads as a site's Harvest names them. Harvest's templates do
// not all name a LUN the same way: svm may be vserver (ZAPI or hand-written
// templates), lun may hold the full path (/vol/<volume>/[<qtree>/]<lun>),
// or there may be only path. The inventory and the topology key a LUN by
// ontap.LUNLabels (cluster, svm, volume, short lun name); every lun_* read
// groups by all the labels that may name a LUN and keys by the same.
//
// Two Harvest pollers for one cluster (a ZAPI to Rest move, or the same
// poller in two Harvest instances) export every series twice, with a
// different datacenter, poller or instance label. A max by naLUNBy reads
// one LUN once; a sum must take that max first (naLUNOnce), or it doubles.

// naLUNBy groups lun_* series by every label that may name a LUN.
const naLUNBy = "cluster, svm, vserver, volume, qtree, lun, path"

// naLUNKey is the cluster/svm/volume/lun key of a lun_* series, whatever
// the template called its labels.
func naLUNKey(l map[string]string) string {
	n := ontap.LUNLabels(l)
	return naKeyStr(n["cluster"], n["svm"], n["volume"], n["lun"])
}

// naLUNRE is a lun label regex for these short LUN names that also matches
// a lun label holding the full path that ends in one of them.
func naLUNRE(luns []string) string {
	q := make([]string, 0, len(luns))
	for _, l := range uniq(append([]string(nil), luns...)) {
		q = append(q, regexp.QuoteMeta(l))
	}
	return strconv.Quote("(?:.*/)?(?:" + strings.Join(q, "|") + ")")
}

// naLUNSel selects lun_* series of these LUNs by cluster, volume and name.
// No SVM: some templates call it vserver; the key (naLUNKey) checks it.
func naLUNSel(clusters, vols, luns []string) string {
	return fmt.Sprintf("{cluster=~%s,volume=~%s,lun=~%s}", metricRE(uniq(append([]string(nil), clusters...))),
		metricRE(uniq(append([]string(nil), vols...))), naLUNRE(luns))
}

// naLUNOnce is fn(metric sel [window]) taken once per LUN: the inner read
// of a sum over LUNs, so two pollers exporting one LUN do not count twice.
func naLUNOnce(fn, metric, sel, window string) string {
	if metric == "lun_total_ops" {
		return "max by (" + naLUNBy + ") (" + naOps(func(m string) string { return fn + "(" + m + sel + "[" + window + "])" }) + ")"
	}
	return "max by (" + naLUNBy + ") (" + fn + "(" + metric + sel + "[" + window + "]))"
}

// naOps is a NetApp LUN IOPS read that works with every Harvest release:
// Harvest's lun perf templates (RestPerf, ZapiPerf lun.yaml) compute
// lun_total_ops (MetricAgent total_ops ADD read_ops write_ops) only from
// Harvest 25.11; before, only lun_read_ops and lun_write_ops exist
// (docs/vendor/harvest.md). f wraps one metric name (selector, range and
// function); the answer is f(lun_total_ops) where Harvest has it, else
// f(lun_read_ops) + f(lun_write_ops). For a max or median over time the
// sum of the parts is an upper bound: safe for "is this LUN idle".
func naOps(f func(metric string) string) string {
	return "(" + f("lun_total_ops") + " or (" + f("lun_read_ops") + " + " + f("lun_write_ops") + "))"
}

// latAlt is f(metric) for a NetApp LUN latency metric that works with every
// Harvest release: RestPerf in Harvest 22.02-22.08 names them
// lun_average_read_latency and lun_average_write_latency, later releases
// lun_avg_*. Other metrics pass through unchanged.
func latAlt(metric string, f func(m string) string) string {
	if !strings.HasPrefix(metric, "lun_avg_") {
		return f(metric)
	}
	return "(" + f(metric) + " or " + f(strings.Replace(metric, "lun_avg_", "lun_average_", 1)) + ")"
}

// instantMax is Server.instant keeping the highest value when two series
// share a key (two LUNs one key: a qtree twin, or two pollers): a read under
// "max by" stays a max after the keys are folded.
func (s *Server) instantMax(ctx context.Context, q string, key func(map[string]string) string) (map[string]float64, error) {
	now := evalAt(ctx) // the time asked for (an object page's at=, game day replay), else now; as s.instant
	ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	return maxByKey(ser, key), nil
}

// maxByKey: each series' last value by key, the highest when keys repeat. Pure, for tests.
func maxByKey(ser []Series, key func(map[string]string) string) map[string]float64 {
	out := map[string]float64{}
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 || math.IsNaN(x.Points[n-1][1]) {
			continue
		}
		k, v := key(x.Labels), x.Points[n-1][1]
		if old, ok := out[k]; !ok || v > old {
			out[k] = v
		}
	}
	return out
}

// naExactSel selects lun_*/volume_* series of one cluster/svm/volume[/lun]:
// the svm label may be vserver, MetricsQL's "or" between filter sets
// (docs.victoriametrics.com/victoriametrics/metricsql, "Filters": `{a="1",b="2" or c="3"}`)
// matches either. rest are label matchers after svm, like `volume="v"`.
func naExactSel(cluster, svm string, rest ...string) string {
	tail := ""
	if len(rest) > 0 {
		tail = "," + strings.Join(rest, ",")
	}
	c := "cluster=" + strconv.Quote(cluster)
	return "{" + c + ",svm=" + strconv.Quote(svm) + tail + " or " + c + ",vserver=" + strconv.Quote(svm) + tail + "}"
}

// naVolKey is the cluster/svm/volume key of a volume_* series.
func naVolKey(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], l["volume"]) }

// withSVMLabel fills svm from vserver (old or hand-written ZAPI templates).
func withSVMLabel(l map[string]string) map[string]string { return ontap.LUNLabels(l) }

// naNSSel selects namespace_* series (Harvest's NVMe Namespace object: path
// "/vol/<volume>/<namespace>", labels svm, volume, namespace) of these LUN
// rows (ontap_luns holds a namespace like a LUN). The path carries volume and
// name, so a template without the volume or namespace label still matches.
func naNSSel(clusters, vols, names []string) string {
	q := func(in []string) string {
		o := make([]string, 0, len(in))
		for _, v := range uniq(append([]string(nil), in...)) {
			o = append(o, regexp.QuoteMeta(v))
		}
		return strings.Join(o, "|")
	}
	return fmt.Sprintf("{cluster=~%s,path=~%s}", metricRE(uniq(append([]string(nil), clusters...))),
		strconv.Quote("/vol/(?:"+q(vols)+")/(?:[^/]+/)?(?:"+q(names)+")"))
}

// nsNames are the namespace_* spellings of a lun_* metric: RestPerf
// (conf/restperf/9.12.0/namespace.yaml) exports avg_read_latency,
// avg_write_latency, read_ops, write_ops, other_ops, read_data, write_data;
// a ZapiPerf or hand-written template may use average_* or avg_latency.
func nsNames(metric string) []string {
	base := strings.TrimPrefix(strings.Replace(metric, "lun_average_", "lun_avg_", 1), "lun_")
	if strings.HasPrefix(base, "avg_") {
		return []string{"namespace_" + base, "namespace_average_" + strings.TrimPrefix(base, "avg_")}
	}
	return []string{"namespace_" + base}
}

// naBoth is the NetApp read of one lun_* metric over LUNs and NVMe
// namespaces: g builds the expression for a metric name, ns says which
// selector it gets (the LUN one or naNSSel). Latency works with every
// spelling (latAlt, nsNames); lun_total_ops is naOps (read + write where the
// release has no total), and the same for namespace_total_ops, which stock
// Harvest does not export. A namespace series has no lun label: group the
// result by naLUNBy and key it by naLUNKey, which reads the path.
func naBoth(metric string, g func(m string, ns bool) string) string {
	lun := latAlt(metric, func(m string) string { return g(m, false) })
	if metric == "lun_total_ops" {
		lun = naOps(func(m string) string { return g(m, false) })
		ns := "(" + g("namespace_total_ops", true) + " or (" + g("namespace_read_ops", true) + " + " + g("namespace_write_ops", true) + "))"
		return "(" + lun + " or " + ns + ")"
	}
	var ns []string
	for _, m := range nsNames(metric) {
		ns = append(ns, g(m, true))
	}
	return "(" + lun + " or " + strings.Join(ns, " or ") + ")"
}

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
	return "max by (" + naLUNBy + ") (" + fn + "(" + metric + sel + "[" + window + "]))"
}

// instantMax is Server.instant keeping the highest value when two series
// share a key (two LUNs one key: a qtree twin, or two pollers): a read under
// "max by" stays a max after the keys are folded.
func (s *Server) instantMax(ctx context.Context, q string, key func(map[string]string) string) (map[string]float64, error) {
	now := time.Now()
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

// naVolKey is the cluster/svm/volume key of a volume_* series.
func naVolKey(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], l["volume"]) }

// withSVMLabel fills svm from vserver (old or hand-written ZAPI templates).
func withSVMLabel(l map[string]string) map[string]string { return ontap.LUNLabels(l) }

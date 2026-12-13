package ontap

import (
	"context"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// directQuerier reads only the direct NetApp readers' series (type
// ontap-rest, Unified Manager): metrics.VMClient.QueryNetAppDirect.
type directQuerier interface {
	QueryNetAppDirect(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]metrics.Series, error)
}

// crossFill takes from the direct readers only what Harvest lacks (Gilad
// 2026-12-13: Harvest is the main NetApp source): the serial of a LUN Harvest
// lists without one (ZAPI and Harvest before 26.02 have none, so no NAA and
// no VM path), and the LUN maps and FC LIFs of a cluster Harvest has none
// for. What Harvest has is never replaced. Nothing read directly: no change.
func crossFill(ctx context.Context, q Querier, inv *Inventory, now time.Time) {
	dq, ok := q.(directQuerier)
	if !ok || inv == nil {
		return
	}
	read := func(expr string) []metrics.Series {
		ss, err := dq.QueryNetAppDirect(ctx, expr, now, now, time.Minute)
		if err != nil {
			return nil
		}
		return ss
	}
	noSerial := 0
	for _, l := range inv.LUNs {
		if l.SerialHex == "" {
			noSerial++
		}
	}
	if noSerial > 0 {
		inv.Read.NoSerial = max(inv.Read.NoSerial-fillSerials(inv, read(qLUNLabels)), 0)
	}
	mapped, lifs := map[string]bool{}, map[string]bool{}
	for _, m := range inv.LunMaps {
		mapped[strings.ToLower(m.Cluster)] = true
	}
	for _, l := range inv.LIFs {
		lifs[strings.ToLower(l.Cluster)] = true
	}
	clusters := map[string]bool{}
	for _, l := range inv.LUNs {
		clusters[strings.ToLower(l.Cluster)] = true
	}
	needMaps, needLIFs := false, false
	for c := range clusters {
		needMaps = needMaps || !mapped[c]
		needLIFs = needLIFs || !lifs[c]
	}
	if needMaps {
		for _, m := range lunMapsFrom(read(qLunMapLabels)) {
			if !mapped[strings.ToLower(m.Cluster)] {
				inv.LunMaps = append(inv.LunMaps, m)
			}
		}
	}
	if needLIFs {
		for _, l := range lifsFrom(read(qLIFLabels)) {
			if !lifs[strings.ToLower(l.Cluster)] {
				inv.LIFs = append(inv.LIFs, l)
			}
		}
	}
}

// fillSerials sets the serial of LUNs without one from the direct readers'
// lun_labels of the same LUN (cluster, SVM, volume, LUN name; the qtree when
// both name it). It returns how many it filled.
func fillSerials(inv *Inventory, direct []metrics.Series) int {
	if len(direct) == 0 {
		return 0
	}
	key := func(cluster, svm, vol, lun string) string {
		return strings.ToLower(cluster) + "\x00" + svm + "\x00" + vol + "\x00" + lun
	}
	by := map[string]string{}
	for _, s := range direct {
		l := lunPathLabels(s.Labels)
		sh := serialHex(l["serial_hex"], l["serial"], l["serial_number"], l["serial_number_hex"])
		if sh == "" || l["lun"] == "" {
			continue
		}
		k := key(l["cluster"], l["svm"], l["volume"], l["lun"])
		if old, ok := by[k]; ok && old != sh {
			by[k] = "" // two LUNs of that name (qtrees): not filled by name alone
			continue
		}
		by[k] = sh
		if q := l["qtree"]; q != "" {
			by[k+"\x00"+q] = sh
		}
	}
	n := 0
	for i := range inv.LUNs {
		l := &inv.LUNs[i]
		if l.SerialHex != "" {
			continue
		}
		k := key(l.Cluster, l.SVM, l.Volume, l.Name)
		if sh := by[k+"\x00"+l.Qtree]; l.Qtree != "" && sh != "" {
			l.SerialHex = sh
		} else if sh := by[k]; sh != "" {
			l.SerialHex = sh
		}
		if l.SerialHex != "" {
			n++
		}
	}
	return n
}

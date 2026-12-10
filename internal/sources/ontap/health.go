package ontap

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Harvest is no SANset source, so nothing on Settings > Sources said when
// Harvest stopped exporting a cluster, or exported its labels but no
// performance: the LUN list then showed the cluster's LUNs with blank or old
// numbers and Reclaim could read "no I/O" as idle. The per-cluster health
// below is read with the inventory (one small extra query an hour) and the
// collector publishes it as a "harvest" row per cluster.

// qPerfByCluster counts, per cluster, the LUNs Harvest's RestPerf Lun
// object reported in the last 15 minutes (it polls every minute). Harvest
// before 25.11 has no lun_total_ops but sends lun_read_ops: that is
// performance too (SANset adds read + write), not "no LUN performance".
const qPerfByCluster = `count by (cluster) (last_over_time(lun_total_ops[15m]) or last_over_time(lun_read_ops[15m]))`

// PerfWindow is how far back qPerfByCluster looks.
const PerfWindow = 15 * time.Minute

// labelClusters notes which clusters a label read saw in its 6 h answer and
// which in its 2 h answer (nil rec: the short read failed or was skipped).
func (r *ReadNotes) labelClusters(all, rec []metrics.Series, recOK bool) {
	if r.seen6h == nil {
		r.seen6h, r.seen2h = map[string]bool{}, map[string]bool{}
	}
	for _, s := range all {
		if c := s.Labels["cluster"]; c != "" {
			r.seen6h[c] = true
		}
	}
	if !recOK {
		r.recFailed = true
		return
	}
	for _, s := range rec {
		if c := s.Labels["cluster"]; c != "" {
			r.seen2h[c] = true
		}
	}
}

// finishHealth sets Late and NoPerf once every read is in. perf is the
// qPerfByCluster answer (perfErr: it failed).
func (r *ReadNotes) finishHealth(inv *Inventory, perf []metrics.Series, perfErr error) {
	r.Late = nil
	if !r.recFailed {
		for c := range r.seen6h {
			if !r.seen2h[c] {
				r.Late = append(r.Late, c)
			}
		}
		sort.Strings(r.Late)
	}
	if perfErr != nil {
		r.PerfErr = perfErr.Error()
		return
	}
	got := map[string]bool{}
	for _, s := range perf {
		if v, ok := last(s); ok && v > 0 {
			got[s.Labels["cluster"]] = true
		}
	}
	luns := map[string]int{}
	for _, l := range inv.LUNs {
		luns[l.Cluster]++
	}
	r.NoPerf = nil
	for c, n := range luns {
		if n > 0 && !got[c] && !r.isLate(c) {
			r.NoPerf = append(r.NoPerf, c)
		}
	}
	sort.Strings(r.NoPerf)
}

func (r ReadNotes) isLate(c string) bool {
	for _, x := range r.Late {
		if x == c {
			return true
		}
	}
	return false
}

// healthLines are the per-cluster lines of Lines.
func (r ReadNotes) healthLines() []string {
	var out []string
	for _, c := range r.Late {
		out = append(out, lateLine(c))
	}
	for _, c := range r.NoPerf {
		out = append(out, noPerfLine(c))
	}
	if r.PerfErr != "" {
		out = append(out, "NetApp LUN performance (lun_total_ops) not read, so SANset cannot tell which clusters Harvest still measures: "+r.PerfErr)
	}
	return out
}

func lateLine(c string) string {
	return "Harvest has sent nothing new for NetApp cluster " + c + " for over 2 hours (its poller is down, or the cluster stopped answering it): its LUNs, sizes and numbers are the last ones read"
}

func noPerfLine(c string) string {
	return "Harvest sends NetApp cluster " + c + "'s LUN list but no LUN performance (no lun_total_ops in 15 min): its RestPerf Lun object is off or failing, so its LUNs show no numbers and are not judged idle"
}

// ClusterStatus is one NetApp cluster as Settings > Sources shows it: a
// "harvest" row per cluster. Down: Harvest stopped reporting it (late, or
// kept from an older read); Note: why it is not fully working, "" when it is.
type ClusterStatus struct {
	Cluster string
	Objects int // LUNs and volumes
	Down    bool
	Note    string
	// NoSerial: LUNs read without a serial (SANset cannot match them to a
	// host); NoPerf: Harvest exports the cluster's inventory but no
	// performance series. Both zero means everything planned was read.
	NoSerial int
	NoPerf   bool
}

// Status is the health of every cluster in inv, and of each cluster in prev
// that inv no longer has (Harvest reports nothing for it in 6 h: its last
// good LUNs are kept, Merge). Run after Fill, before Save.
func (inv *Inventory) Status(prev *Inventory, now time.Time) []ClusterStatus {
	objs := map[string]int{}
	noSerial := map[string]int{}
	for _, v := range inv.Volumes {
		objs[v.Cluster]++
	}
	for _, l := range inv.LUNs {
		objs[l.Cluster]++
		if l.NAA() == "" {
			noSerial[l.Cluster]++
		}
	}
	noPerf := map[string]bool{}
	for _, c := range inv.Read.NoPerf {
		noPerf[c] = true
	}
	var out []ClusterStatus
	for _, c := range inv.Clusters() {
		st := ClusterStatus{Cluster: c, Objects: objs[c], NoSerial: noSerial[c], NoPerf: noPerf[c]}
		var notes []string
		switch {
		case inv.Read.isLate(c):
			st.Down = true
			notes = append(notes, lateLine(c))
		case noPerf[c]:
			notes = append(notes, noPerfLine(c))
		}
		if n := noSerial[c]; n > 0 {
			notes = append(notes, fmt.Sprintf("%d LUNs without a serial (Harvest's lun template has no serial_hex: the ZAPI Lun object has none): SANset cannot tell which hosts use them", n))
		}
		st.Note = strings.Join(notes, "; ")
		out = append(out, st)
	}
	if prev != nil {
		have := map[string]bool{}
		for _, c := range inv.Clusters() {
			have[c] = true
		}
		for _, c := range prev.Clusters() {
			if have[c] {
				continue
			}
			since := prev.Collected
			if s, ok := prev.Stale[c]; ok {
				since = s.Collected
			}
			n := 0
			for _, v := range prev.Volumes {
				if v.Cluster == c {
					n++
				}
			}
			for _, l := range prev.LUNs {
				if l.Cluster == c {
					n++
				}
			}
			note := "Harvest reports nothing for NetApp cluster " + c + " (no LUN or volume series in 6 h)"
			if !since.IsZero() {
				note += "; last read " + since.Local().Format("2006-01-02 15:04 MST")
			}
			note += ": its LUNs are kept as last read, up to 7 days. Check its Harvest poller"
			out = append(out, ClusterStatus{Cluster: c, Objects: n, Down: true, Note: note})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Cluster < out[j].Cluster })
	return out
}

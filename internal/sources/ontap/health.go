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

// perfMetrics are the LUN performance names Harvest's ZapiPerf and RestPerf
// Lun objects export (object prefix lun_ + counter, display names after
// "=>" in conf/zapiperf/cdot/*/lun.yaml and conf/restperf/*/lun.yaml):
// lun_read_ops, lun_write_ops, lun_read_data, lun_write_data and
// lun_avg_read_latency / lun_avg_write_latency on every release (KeyPerf
// 9.15.0 lun.yaml the same, plus lun_total_ops; RestPerf
// 22.02 to 22.08: lun_average_*); lun_total_ops only from 25.11, lun_other_ops
// and lun_avg_latency where a site's own template adds them. Any one of them
// is performance: SANset adds read + write (naOps) where there is no total.
var perfMetrics = []string{"lun_total_ops", "lun_read_ops", "lun_write_ops", "lun_other_ops",
	"lun_read_data", "lun_write_data", "lun_avg_read_latency", "lun_avg_write_latency", "lun_avg_latency",
	"lun_average_read_latency", "lun_average_write_latency", "lun_average_latency"}

// qPerfByCluster counts, per cluster, the LUNs any perfMetrics name reported
// in the last 15 minutes (the Lun object polls every minute).
var qPerfByCluster = perfQuery()

func perfQuery() string {
	parts := make([]string, len(perfMetrics))
	for i, m := range perfMetrics {
		parts[i] = "last_over_time(" + m + "[15m])"
	}
	return "count by (cluster) (" + strings.Join(parts, " or ") + ")"
}

// qPerfCollectors says which perf collectors run, per poller and object:
// Harvest's own metadata series (labels collector, poller, datacenter,
// object). Read only when a cluster has no LUN performance, to name the
// collector in the line. Harvest gives an object to the FIRST perf collector
// of a poller's list (cmd/poller nonOverlappingCollectors: ZapiPerf, RestPerf,
// KeyPerf, StatPerf exclude each other), so with "RestPerf, KeyPerf" the Lun
// object is RestPerf's and KeyPerf never takes it over.
const qPerfCollectors = `count by (collector, poller, datacenter, object) (last_over_time(metadata_collector_instances{collector=~".*Perf"}[1h]))`

// perfCollectorsFor names the perf collector of cluster c from the
// qPerfCollectors answer: the one polling the Lun object, else any perf
// collector, of a poller or datacenter named c, else of every poller; ""
// when it cannot tell. Several are joined with " or ".
func perfCollectorsFor(c string, md []metrics.Series) string {
	pick := func(lunOnly, mineOnly bool) string {
		set := map[string]bool{}
		for _, s := range md {
			col := s.Labels["collector"]
			if col == "" || lunOnly && !strings.EqualFold(s.Labels["object"], "lun") {
				continue
			}
			if mineOnly && s.Labels["poller"] != c && s.Labels["datacenter"] != c {
				continue
			}
			set[col] = true
		}
		l := make([]string, 0, len(set))
		for k := range set {
			l = append(l, k)
		}
		sort.Strings(l)
		return strings.Join(l, " or ")
	}
	for _, x := range [][2]bool{{true, true}, {false, true}, {true, false}, {false, false}} {
		if n := pick(x[0], x[1]); n != "" && (x[0] || !strings.Contains(n, " or ")) {
			return n
		}
	}
	return ""
}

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
		out = append(out, noPerfLine(c, r.PerfCollector[c]))
	}
	if r.PerfErr != "" {
		out = append(out, "NetApp LUN performance not read, so SANset cannot tell which clusters Harvest still measures: "+r.PerfErr)
	}
	return out
}

func lateLine(c string) string {
	return "Harvest has sent nothing new for NetApp cluster " + c + " for over 2 hours (its poller is down, or the cluster stopped answering it): its LUNs, sizes and numbers are the last ones read"
}

// noPerfLine: coll is the perf collector in use ("ZapiPerf", "RestPerf",
// "KeyPerf") or "". RestPerf's Lun template is for ONTAP 9.12 and later and
// KeyPerf's for 9.15 and later (Harvest conf/restperf/9.12.0, conf/keyperf/9.15.0).
func noPerfLine(c, coll string) string {
	if coll == "" {
		coll = "ZapiPerf, RestPerf or KeyPerf"
	}
	return "Harvest sends NetApp cluster " + c + "'s LUN list but no LUN performance (no lun_*_ops, latency or data series in 15 min): its " + coll + " Lun object is off or failing, so its LUNs show no numbers and are not judged idle (docs/harvest-fc-lif.md: LUN performance)"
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
			notes = append(notes, noPerfLine(c, inv.Read.PerfCollector[c]))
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

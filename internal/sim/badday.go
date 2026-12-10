package sim

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// A bad day (sansim -day bad): the worst plausible morning at the site, to
// prove the backend stays fast when most of what it shows is a problem.
//
//   - About one VM in six is slow: one cluster storage group in seven and one
//     RDM storage group in five are hot (latency in
//     Aria, Unisphere, the device POST and SAN Analytics).
//   - One array in four has saturated front-end directors (85-99% busy,
//     deep queues), busy FE ports and a slow storage resource pool.
//   - About 2% of the host ports on every switch are slow drain (TxWait,
//     credit loss, timeout discards, Tx credit zero) and array ports on the
//     busy arrays run near line rate.
//   - About 1% of host HBAs flap: logged in one 5-minute window, gone the next,
//     so every topology build sees changes.
//   - One PowerFlex system in four is rebuilding: rebuild traffic and slow
//     volumes and SDS disks.
//   - One ONTAP cluster in three has a hot aggregate: slow LUNs, a busy disk
//     delay center, FC target ports near full.
//   - Source outages that leave gaps to refill: aria-1 is down minutes 20-34
//     of each hour (long enough to go stale: only its vCenters' VMs are "as
//     of"), the other Arias minutes 50-54, Unisphere 2 minutes 40-59 (its
//     arrays' rows stay on Home, "as of").
type BadDay struct {
	On bool
}

// MakeBadDay turns the estate into a bad day. Deterministic.
func (e *Estate) MakeBadDay() {
	e.Bad.On = true
	// The hot set is chosen afresh: one cluster storage group in seven and
	// one RDM storage group in five (about one VM in six).
	for a := range e.SGs {
		e.HotSGs[a] = map[string]bool{}
		for sg := range e.SGs[a] {
			if strings.HasSuffix(sg, "_RDM") && fnvIdx("bad"+sg, 5) == 0 || !strings.HasSuffix(sg, "_RDM") && fnvIdx("bad"+sg, 7) == 0 {
				e.HotSGs[a][sg] = true
			}
		}
	}
	e.sharedSGHot()
}

// busyArray: one array in four has saturated front-end directors.
func (e *Estate) busyArray(a int) bool { return e.Bad.On && a%4 == 1 }

// hotFEPort: on a busy array, one front-end port (the one whose name hashes
// lowest) is saturated and slow; the array's other ports stay fine.
func (e *Estate) hotFEPort(a int, id string) bool {
	if !e.busyArray(a) {
		return false
	}
	best, bestV := "", -1
	for p := range e.FEPorts[a] {
		n := fmt.Sprintf("FA-%dD:%d", p/2+1, p%2+4)
		if v := fnvIdx(fmt.Sprint(a, n), 100000); bestV < 0 || v < bestV {
			best, bestV = n, v
		}
	}
	return id == best
}

// slowDrain is a host port that withholds credits (about 2%).
func (e *Estate) slowDrain(sw, port string) bool {
	return e.Bad.On && fnvIdx("drain"+sw+port, 50) == 0
}

// flapping is a host HBA that logs in and out every other 5-minute window (about 1%).
func (e *Estate) flapping(wwpn string, now int64) bool {
	return e.Bad.On && fnvIdx("flap"+wwpn, 100) == 0 && (now/300+int64(fnvIdx(wwpn, 7)))%2 == 0 || e.rolloutFlap(wwpn, now)
}

// rebuilding: one PowerFlex system in four.
func (e *Estate) rebuilding(idx int) bool { return e.Bad.On && idx%4 == 2 }

// hotAggr: the first node's aggregate on one ONTAP cluster in three.
func (e *Estate) hotAggr(cluster, aggr string) bool {
	return e.Bad.On && fnvIdx(cluster, 3) == 0 && strings.HasSuffix(aggr, "_01")
}

// busyISL is the ISL a bad day fills: port-channel2 of the second switch.
func (e *Estate) busyISL(sw, pc int) bool { return e.Bad.On && sw == 1 && pc == 2 }

// down reports whether a source is in its outage window now.
func (e *Estate) down(source string) bool {
	if !e.Bad.On {
		return false
	}
	m := time.Now().Minute()
	switch {
	case source == "aria-1":
		return m >= 20 && m < 35
	case strings.HasPrefix(source, "aria"):
		return m >= 50 && m < 55
	case source == "unisphere-2":
		return m >= 40 && m < 60
	}
	return false
}

// Outage wraps a source handler so it answers 503 in its outage window and,
// with the throttle fault, 429 above ThrottleRate calls a second.
func (e *Estate) Outage(source string, h http.Handler) http.Handler {
	var mu sync.Mutex
	tokens, at := float64(ThrottleRate), time.Now()
	netNextMu.Lock()
	netNext[source] = h // the real answers for the drip and truncate transport faults
	netNextMu.Unlock()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.netHTTP(source, w, r) { // faults_net.go
			return
		}
		if e.down(source) {
			http.Error(w, "service unavailable (sansim bad day)", http.StatusServiceUnavailable)
			return
		}
		if e.Fault(FaultThrottle) {
			mu.Lock()
			now := time.Now()
			tokens = min(ThrottleRate, tokens+now.Sub(at).Seconds()*ThrottleRate)
			at = now
			ok := tokens >= 1
			if ok {
				tokens--
			}
			mu.Unlock()
			if !ok {
				w.Header().Set("Retry-After", "1")
				http.Error(w, "too many requests (sansim throttle)", http.StatusTooManyRequests)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// ThrottleRate is the calls a second each fake source allows with the throttle fault.
const ThrottleRate = 2

// harvestPerf is the RestPerf part of a Harvest exporter for one cluster:
// LUN latency and ops, workload delay centers, FC target ports and aggregate
// headroom. Values move every 5 minutes; hot aggregates are slow on a bad day.
func (e *Estate) harvestPerf(vols []SimVol, now int64, line func(string, map[string]string, float64)) {
	t := now / 300
	if len(vols) == 0 {
		return
	}
	cl := vols[0].Cluster
	e.namespacePerf(vols, t, line)
	nodes := map[string]bool{}
	aggrs := map[string]string{}
	greedy := map[string]string{} // aggregate -> its first volume: grows 8x on a hot aggregate (noisy neighbours)
	for _, v := range vols {
		if g, ok := greedy[v.Aggr]; !ok || v.Name < g {
			greedy[v.Aggr] = v.Name
		}
	}
	for _, v := range vols {
		nodes[v.Node] = true
		aggrs[v.Aggr] = v.Node
		hot := e.hotAggr(v.Cluster, v.Aggr)
		vk := v.Cluster + "/" + v.SVM + "/" + v.Name // names repeat across clusters; the numbers do not
		disk := 80 + 200*noise(vk+"disk", t)
		if hot {
			disk = 6000 + 9000*noise(vk+"disk", t)
		}
		for _, res := range []string{"disk", "network", "cpu_dblade", "cpu_nblade"} {
			x := 20 + 60*noise(vk+res, t)
			if res == "disk" {
				x = disk
			}
			line("qos_detail_volume_resource_latency", map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name, "resource": res}, x)
		}
		for _, l := range v.LUNs {
			lb := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name, "lun": l.Name, "node": v.Node}
			k := vk + l.Name
			w := 250 + 700*noise(k+"w", t) // µs
			if hot {
				w = 7000 + 14000*noise(k+"w", t)
			}
			line("lun_avg_write_latency", lb, w)
			line("lun_avg_read_latency", lb, w*0.7)
			ops := 50 + 900*noise(k+"ops", t)
			if hot && greedy[v.Aggr] == v.Name {
				ops *= 8
			}
			line("lun_total_ops", lb, ops)
			// Read/write split and bytes (RestPerf lun): 8-32 KB I/O; the first LUN of
			// vol_san_0002 moves 512 KB I/Os (a backup target), the large-I/O case.
			kb := 8 + 24*noise(k+"kb", t)
			if v.Name == "vol_san_0002" && strings.HasSuffix(l.Name, "_0") {
				kb = 512
			}
			rd := ops * (0.3 + 0.5*noise(k+"rd", t))
			line("lun_read_ops", lb, rd)
			line("lun_write_ops", lb, ops-rd)
			line("lun_read_data", lb, rd*kb*1024)
			line("lun_write_data", lb, (ops-rd)*kb*1024)
			line("lun_remote_ops", lb, 0)
			qf := 0.0
			if hot && noise(k+"qf", t) > 0.7 {
				qf = 5
			}
			line("lun_queue_full", lb, qf)
			line("lun_write_partial_blocks", lb, 2*noise(k+"pb", t))
		}
	}
	// FC LIFs (Harvest's FcpLif object, µs and B/s) and the node ports they sit on
	// (home ports 0e/0f, as fc_lif_labels). On a bad day one LIF of one cluster in
	// three, lif_fc_b2, is slow and its node port saturated: the others are fine.
	for f := 0; f < 2; f++ {
		for k := 0; k < 2; k++ {
			name := fmt.Sprintf("lif_fc_%c%d", 'a'+f, k+1)
			node, port := fmt.Sprintf("%s-%02d", cl, k+1), []string{"0e", "0f"}[f]
			hot := e.Bad.On && fnvIdx(cl, 3) == 1 && name == "lif_fc_b2"
			ll := map[string]string{"datacenter": "sim", "cluster": cl, "svm": "svm_san1", "lif": name, "node": node, "port": port}
			lat := 300 + 400*noise(cl+name+"lat", t)
			util := 15 + 30*noise(cl+name+"util", t)
			if hot {
				lat, util = 9000+5000*noise(cl+name+"lat", t), 90+8*noise(cl+name+"util", t)
			}
			line("fcp_lif_avg_latency", ll, lat)
			line("fcp_lif_avg_read_latency", ll, lat*0.7)
			line("fcp_lif_avg_write_latency", ll, lat*1.2)
			rd, wr := 20e6*noise(cl+name+"rd", t), 10e6*noise(cl+name+"wr", t)
			line("fcp_lif_read_data", ll, rd)
			line("fcp_lif_write_data", ll, wr)
			line("fcp_lif_total_ops", ll, 200+2000*noise(cl+name+"ops", t))
			line("fcp_util_percent", map[string]string{"datacenter": "sim", "cluster": cl, "node": node, "port": port}, util)
		}
	}
	for n := range nodes {
		busy := 20 + 40*noise(n+"fcp", t)
		for a, an := range aggrs {
			if an == n && e.hotAggr(cl, a) {
				busy = 88 + 10*noise(n+"fcp", t)
			}
		}
		for p := 0; p < 2; p++ {
			pl := map[string]string{"datacenter": "sim", "cluster": cl, "node": n, "port": fmt.Sprintf("0%c", 'c'+p)}
			line("fcp_util_percent", pl, busy)
			full := 0.0
			if busy > 85 {
				full = 3
			}
			line("fcp_threshold_full", pl, full)
		}
	}
	for a, n := range aggrs {
		cur := 30 + 30*noise(a+cl, t)
		if e.hotAggr(cl, a) {
			cur = 95 + 20*noise(a+cl, t)
		}
		al := map[string]string{"datacenter": "sim", "cluster": cl, "node": n, "aggr": a}
		line("headroom_aggr_current_utilization", al, cur)
		line("headroom_aggr_optimal_point_utilization", al, 80)
	}
}

package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Diagnosis answers "why is this VM slow": every hop of its SAN path with the
// numbers that would show a problem there, now and at the worst point of the
// last 24 hours, each hop marked as the likely cause, a suspect, ruled out or
// without data, and one plain verdict.
//
// What each hop reads (docs/diagnosis.md has the thresholds and why):
//   - VM (Aria): write latency now, 4-week normal, 24 h peak; the gap to the array.
//   - MDS ports, host side and array side: utilisation, TxWait (time at zero
//     transmit credits), B2B credit transitions to zero, credit loss, timeout
//     discards, CRC errors.
//   - PowerMax front end: FEPort and FEDirector % busy, director queue depth.
//   - Storage group: write response time, IOPS against normal, host I/O limit.
//   - Storage resource pool: response time against normal.
//   - Other storage groups on the same array whose IOPS jumped (noisy neighbours).
type Diagnosis struct {
	VC, Name string
	VM       DiagVM
	Verdict  Verdict
	Hops     []DiagHop
	// Neighbours are other storage groups on the VM's arrays whose IOPS now
	// is far above their normal: the usual reason a shared front end is busy.
	Neighbours []Neighbour
	// NotCollected names the hops SANset cannot see, so "ruled out" is never overstated.
	NotCollected []string
	// PathsDown counts HBA paths not logged in or not zoned: no I/O, no redundancy.
	PathsDown int
	Errors    []string
	SlowMs    float64
	SlowRatio float64
}

// DiagVM is the VM's own latency.
type DiagVM struct {
	WriteNow, WriteNormal, WritePeak, ReadNow, IOPSNow *float64
	Slow                                               bool
}

// Verdict is the one-line answer and the hop it points at.
type Verdict struct {
	State  string // cause | clean | nodata
	Layer  string // the hop Key it points at, empty when clean
	Title  string
	Detail string
	Next   []string // what to check next, in order
	Also   []string // other hops off normal that are not the main cause
}

// DiagHop is one layer of the path.
type DiagHop struct {
	Key    string // vm | host-port | isl | array-port | fe | group | pool
	Layer  string
	Status string // cause | suspect | confirms | ok | nodata
	Why    string
	Items  []DiagItem
}

// DiagItem is one object in a hop (a switch port, an FE port, a group) with its checks.
type DiagItem struct {
	Name, Sub, Fabric, Link string
	Status                  string // bad | warn | ok | nodata
	Checks                  []Check
}

// Check is one number with its limit. Now and Peak are in Unit.
type Check struct {
	Label  string
	Unit   string // ms | % | x | count | iops
	Now    *float64
	Peak   *float64 // worst 15 minutes of the last 24 hours (or the 24 h total for counts)
	Normal *float64
	Warn   float64 // warn at or above (0 = no limit)
	Bad    float64
	State  string // bad | warn | ok | nodata
	Note   string
}

// Neighbour is a storage group whose IOPS jumped, on the same array.
type Neighbour struct {
	Array, Group string
	IOPS, Normal float64
}

// Limits. Switch port limits follow Cisco's congestion guidance (TxWait is
// time with zero transmit credits; any credit loss or timeout discard means
// frames waited past the 500 ms hold time). Array limits are Dell's usual
// planning figures for front-end utilisation.
const (
	utilWarn, utilBad       = 70.0, 90.0 // MDS port, % of line rate
	txwaitWarn, txwaitBad   = 1.0, 10.0  // % of time at zero Tx credits
	feBusyWarn, feBusyBad   = 50.0, 70.0 // FEPort % busy
	dirBusyWarn, dirBusyBad = 60.0, 80.0 // FEDirector % busy
	queueWarn, queueBad     = 50.0, 80.0 // FEDirector queue depth utilisation, %
	ioLimitWarn, ioLimitBad = 5.0, 25.0  // % of time the host I/O limit was exceeded
	iopsJump                = 1.8        // IOPS at least this many times normal = workload grew
	txwaitTick              = 2.5e-6     // seconds per TxWait tick
	window                  = 15 * 60.0  // seconds in the "now" window
)

func (s *Server) diagnose(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	vc, name := r.PathValue("vc"), r.PathValue("name")
	sha, _ := s.Snaps.Info()
	d, err := s.diagCache.get(sha+"|"+vc+"/"+name, func() (*Diagnosis, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		vm, err := t.VM(ctx, vc, name)
		if err != nil {
			return nil, errNotFound
		}
		return s.loadDiagnosisIn(ctx, t, vm), nil
	})
	if errors.Is(err, errNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, d)
}

var errNotFound = errors.New("not found")

// queries runs PromQL instant queries in parallel (at most 8 at a time).
type queries struct {
	s    *Server
	ctx  context.Context
	mu   sync.Mutex
	wg   sync.WaitGroup
	sem  chan struct{}
	errs []string
}

func (q *queries) run(query string, key func(map[string]string) string, into *map[string]float64) {
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		q.sem <- struct{}{}
		defer func() { <-q.sem }()
		v, err := q.s.instant(q.ctx, query, key)
		q.mu.Lock()
		defer q.mu.Unlock()
		if err != nil {
			q.errs = append(q.errs, err.Error())
		}
		*into = v
	}()
}

type portKey struct{ sw, port, fabric string }
type feKey struct{ array, port string }

func (s *Server) loadDiagnosis(ctx context.Context, d *topology.VMDetail) *Diagnosis {
	return s.loadDiagnosisIn(ctx, nil, d)
}

// vmFlows is the SAN Analytics flows whose initiator is one of the VM's HBAs
// (same rows and cache as the flows page).
func (s *Server) vmFlows(t *topology.Snapshot, hbas map[string]bool) ([]FlowRow, error) {
	if t == nil {
		return nil, nil
	}
	sha, _ := s.Snaps.Info()
	set, err := s.flowCache.get(sha, func() (*flowSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadFlows(ctx, t)
	})
	if err != nil {
		return nil, err
	}
	var out []FlowRow
	for _, r := range set.rows {
		if hbas[r.Initiator.WWPN] {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Server) loadDiagnosisIn(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail) *Diagnosis {
	out := &Diagnosis{VC: d.VC, Name: d.Name, SlowMs: slowMs, SlowRatio: slowRatio}
	q := &queries{s: s, ctx: ctx, sem: make(chan struct{}, 8)}
	one := func(map[string]string) string { return "" }

	// What the path touches.
	hostPorts, arrayPorts := map[portKey]bool{}, map[portKey]bool{}
	fes := map[feKey]bool{}
	groups := map[[2]string]bool{}
	arrays := map[string]bool{}
	loggedOut, unzoned := 0, 0
	hbas := map[string]bool{}
	feName := map[string]string{} // target WWPN -> FE port id
	for _, p := range d.Paths {
		hbas[p.WWPN] = true
		for _, t := range p.Targets {
			if t.FEPort != "" {
				feName[t.WWPN] = t.FEPort
			}
		}
		if p.Switch != "" {
			hostPorts[portKey{p.Switch, p.SwitchPort, p.Fabric}] = true
		} else {
			loggedOut++
		}
		if p.Switch != "" && len(p.Targets) == 0 && p.ZonesRead {
			unzoned++
		}
		for _, t := range p.Targets {
			if t.Switch != "" {
				arrayPorts[portKey{t.Switch, t.SwitchPort, p.Fabric}] = true
			}
			if t.FEPort != "" {
				fes[feKey{t.Array, t.FEPort}] = true
			}
		}
		if p.Array != "" {
			arrays[p.Array] = true
			for _, g := range p.StorageGroups {
				groups[[2]string{p.Array, g}] = true
			}
		}
	}

	// VM.
	vmSel := fmt.Sprintf("{vm=%q}", d.Name)
	var vNow, vNorm, vPeak, vRead, vW, vR map[string]float64
	q.run("max(avg_over_time(sanset_vm_write_latency_ms"+vmSel+"[15m]))", one, &vNow)
	q.run("max(quantile_over_time(0.5, sanset_vm_write_latency_ms"+vmSel+"[28d]))", one, &vNorm)
	q.run("max(max_over_time(sanset_vm_write_latency_ms"+vmSel+"[24h]))", one, &vPeak)
	q.run("max(avg_over_time(sanset_vm_read_latency_ms"+vmSel+"[15m]))", one, &vRead)
	q.run("sum(avg_over_time(sanset_vm_write_iops"+vmSel+"[15m]))", one, &vW)
	q.run("sum(avg_over_time(sanset_vm_read_iops"+vmSel+"[15m]))", one, &vR)

	// Switch ports.
	allPorts := map[portKey]bool{}
	for k := range hostPorts {
		allPorts[k] = true
	}
	for k := range arrayPorts {
		allPorts[k] = true
	}
	var pUtil, pUtilPk, pTW, pTWPk, pZero, pLoss, pDisc, pCRC map[string]float64
	if len(allPorts) > 0 {
		var sws, pts []string
		for k := range allPorts {
			sws, pts = append(sws, k.sw), append(pts, k.port)
		}
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		by := "max by (instance, port) "
		q.run(by+"(avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key, &pUtil)
		q.run(by+"(max_over_time(sanset_mds_port_utilization_ratio"+sel+"[24h]))", key, &pUtilPk)
		q.run(by+"(increase(sanset_mds_port_txwait_total"+sel+"[15m]))", key, &pTW)
		q.run(by+"(max_over_time(increase(sanset_mds_port_txwait_total"+sel+"[15m])[24h:15m]))", key, &pTWPk)
		q.run(by+"(increase(sanset_mds_port_tx_credit_zero_total"+sel+"[15m]))", key, &pZero)
		q.run(by+"(increase(sanset_mds_port_credit_loss_total"+sel+"[24h]))", key, &pLoss)
		q.run(by+"(increase(sanset_mds_port_timeout_discards_total"+sel+"[24h]))", key, &pDisc)
		q.run(by+"(increase(sanset_mds_port_crc_errors_total"+sel+"[24h]))", key, &pCRC)
	}

	// Array front end.
	var feBusy, feBusyPk, dirBusy, dirBusyPk, dirQ map[string]float64
	dirs := map[feKey]bool{}
	if len(fes) > 0 {
		var arr, ids, dids []string
		for k := range fes {
			arr, ids = append(arr, k.array), append(ids, k.port)
			dir, _, _ := strings.Cut(k.port, ":")
			dids = append(dids, dir)
			dirs[feKey{k.array, dir}] = true
		}
		key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		by := "max by (array, id) "
		ps := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arr)), metricRE(uniq(ids)))
		ds := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arr)), metricRE(uniq(dids)))
		q.run(by+"(avg_over_time(sanset_powermax_fe_port_percent_busy"+ps+"[15m]))", key, &feBusy)
		q.run(by+"(max_over_time(sanset_powermax_fe_port_percent_busy"+ps+"[24h]))", key, &feBusyPk)
		q.run(by+"(avg_over_time(sanset_powermax_fe_director_percent_busy"+ds+"[15m]))", key, &dirBusy)
		q.run(by+"(max_over_time(sanset_powermax_fe_director_percent_busy"+ds+"[24h]))", key, &dirBusyPk)
		q.run(by+"(avg_over_time(sanset_powermax_fe_director_queue_depth_utilization"+ds+"[15m]))", key, &dirQ)
	}

	// Storage groups, pools and the rest of each array.
	var gNow, gNorm, gPeak, gIO, gIONorm, gLim, srpNow, srpNorm, srpPeak, arrIO, arrIONorm map[string]float64
	if len(groups) > 0 {
		var arr, ids []string
		for k := range groups {
			arr, ids = append(arr, k[0]), append(ids, k[1])
		}
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arr)), metricRE(uniq(ids)))
		key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		by := "max by (array, id) "
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", key, &gNow)
		q.run(by+"(quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time"+sel+"[28d]))", key, &gNorm)
		q.run(by+"(max_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[24h]))", key, &gPeak)
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", key, &gIO)
		q.run(by+"(quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+sel+"[28d]))", key, &gIONorm)
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded"+sel+"[15m]))", key, &gLim)
	}
	if len(arrays) > 0 {
		var arr []string
		for a := range arrays {
			arr = append(arr, a)
		}
		as := fmt.Sprintf("{array=~%s}", metricRE(uniq(arr)))
		akey := func(l map[string]string) string { return l["array"] }
		q.run("max by (array) (avg_over_time(sanset_powermax_srp_response_time"+as+"[15m]))", akey, &srpNow)
		q.run("max by (array) (quantile_over_time(0.5, sanset_powermax_srp_response_time"+as+"[28d]))", akey, &srpNorm)
		q.run("max by (array) (max_over_time(sanset_powermax_srp_response_time"+as+"[24h]))", akey, &srpPeak)
		gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		q.run("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+as+"[15m]))", gkey, &arrIO)
		q.run("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+as+"[28d]))", gkey, &arrIONorm)
	}
	var flows []FlowRow
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		f, err := s.vmFlows(t, hbas)
		q.mu.Lock()
		defer q.mu.Unlock()
		if err != nil {
			q.errs = append(q.errs, "flows: "+err.Error())
		}
		flows = f
	}()
	q.wg.Wait()
	out.Errors = uniq(q.errs)

	// VM.
	out.VM = DiagVM{WriteNow: ptr(vNow, ""), WriteNormal: ptr(vNorm, ""), WritePeak: ptr(vPeak, ""), ReadNow: ptr(vRead, "")}
	if len(vW)+len(vR) > 0 {
		v := vW[""] + vR[""]
		out.VM.IOPSNow = &v
	}
	out.VM.Slow = isSlow(out.VM.WriteNow, out.VM.WriteNormal)

	// Hops, built from the path inward.
	var arrayWorst *float64
	groupItems := []DiagItem{}
	for _, k := range sortedPairs(groups) {
		id := k[0] + "/" + k[1]
		now, norm := ptr(gNow, id), ptr(gNorm, id)
		if now != nil && (arrayWorst == nil || *now > *arrayWorst) {
			arrayWorst = now
		}
		rt := Check{Label: "Write response time", Unit: "ms", Now: now, Peak: ptr(gPeak, id), Normal: norm}
		rt.State = latCheck(now, norm)
		if rt.State != "nodata" && rt.State != "ok" {
			rt.Note = fmt.Sprintf("%.1f× its 4-week normal", *now / *norm)
		}
		io := Check{Label: "IOPS", Unit: "iops", Now: ptr(gIO, id), Normal: ptr(gIONorm, id), State: "nodata"}
		if io.Now != nil {
			io.State = "ok"
			if io.Normal != nil && *io.Normal > 0 && *io.Now / *io.Normal >= iopsJump {
				io.State, io.Note = "warn", fmt.Sprintf("%.1f× its normal: the workload grew", *io.Now / *io.Normal)
			}
		}
		lim := limitCheck("Time over its host I/O limit", "%", ptr(gLim, id), nil, ioLimitWarn, ioLimitBad)
		if lim.State == "nodata" {
			lim.Note = "no host I/O limit set, or not reported"
		}
		groupItems = append(groupItems, DiagItem{Name: k[1], Sub: "PMAX …" + tail(k[0], 4), Link: "/luns?group=" + k[0] + "/" + k[1], Checks: []Check{rt, io, lim}})
	}
	gap := Check{Label: "VM minus array (guest, ESXi queue, fabric)", Unit: "ms", State: "nodata"}
	if out.VM.WriteNow != nil && arrayWorst != nil {
		g := math.Max(0, *out.VM.WriteNow-*arrayWorst)
		gap.Now, gap.State = &g, "ok"
		if out.VM.Slow && g >= 2 && g >= 0.5**out.VM.WriteNow {
			gap.State, gap.Note = "bad", "most of the VM's latency is added before the array"
		}
	}
	vmItem := DiagItem{Name: d.Name, Sub: "on " + d.Host, Checks: []Check{
		{Label: "Write latency", Unit: "ms", Now: out.VM.WriteNow, Peak: out.VM.WritePeak, Normal: out.VM.WriteNormal, State: latCheck(out.VM.WriteNow, out.VM.WriteNormal)},
		{Label: "Read latency", Unit: "ms", Now: out.VM.ReadNow, State: stateOf(out.VM.ReadNow)},
		{Label: "IOPS", Unit: "iops", Now: out.VM.IOPSNow, State: stateOf(out.VM.IOPSNow)},
		gap,
	}}

	portItem := func(k portKey, side string) DiagItem {
		id := k.sw + "/" + k.port
		pct := func(m map[string]float64) *float64 {
			if v, ok := m[id]; ok {
				v *= 100
				return &v
			}
			return nil
		}
		tw := func(m map[string]float64) *float64 {
			if v, ok := m[id]; ok {
				v = v * txwaitTick / window * 100
				return &v
			}
			return nil
		}
		util := limitCheck("Utilisation", "%", pct(pUtil), pct(pUtilPk), utilWarn, utilBad)
		txw := limitCheck("TxWait (time at zero B2B credits)", "%", tw(pTW), tw(pTWPk), txwaitWarn, txwaitBad)
		zero := Check{Label: "B2B credits hit zero, last 15 min", Unit: "count", Now: ptr(pZero, id), State: stateOf(ptr(pZero, id))}
		if zero.State == "nodata" {
			zero.Note = "counter not reported by this NX-OS release; TxWait covers it"
		}
		loss := limitCheck("Credit loss recoveries, 24 h", "count", ptr(pLoss, id), nil, 1, 1)
		disc := limitCheck("Timeout discards, 24 h", "count", ptr(pDisc, id), nil, 1, 1)
		crc := limitCheck("CRC errors, 24 h", "count", ptr(pCRC, id), nil, 1, 100)
		if txw.State == "bad" || txw.State == "warn" {
			if side == "host" {
				txw.Note = "the host side (FI uplink or HBA) is slow to return credits: slow drain"
			} else {
				txw.Note = "the array port is slow to return credits"
			}
			if util.State == "bad" {
				txw.Note = "the link is near line rate, so frames queue for credits: over-utilisation"
			}
		}
		if crc.State != "ok" && crc.State != "nodata" {
			crc.Note = "bad optic or cable: frames are resent"
		}
		return DiagItem{Name: k.sw + " " + k.port, Sub: map[string]string{"host": "to the host (FI uplink)", "array": "to the array port"}[side], Fabric: k.fabric,
			Link: "/fabric/" + k.sw, Checks: []Check{util, txw, zero, loss, disc, crc}}
	}
	var hostItems, arrItems []DiagItem
	for _, k := range sortedPorts(hostPorts) {
		hostItems = append(hostItems, portItem(k, "host"))
	}
	for _, k := range sortedPorts(arrayPorts) {
		arrItems = append(arrItems, portItem(k, "array"))
	}

	var feItems []DiagItem
	for _, k := range sortedFE(dirs) {
		id := k.array + "/" + k.port
		busy := limitCheck("Busy", "%", ptr(dirBusy, id), ptr(dirBusyPk, id), dirBusyWarn, dirBusyBad)
		busy.Note = fmt.Sprintf("director limit: warn %.0f%%, bad %.0f%%", dirBusyWarn, dirBusyBad)
		qd := limitCheck("Queue depth used", "%", ptr(dirQ, id), nil, queueWarn, queueBad)
		feItems = append(feItems, DiagItem{Name: k.port, Sub: "director, PMAX …" + tail(k.array, 4), Checks: []Check{busy, qd}})
	}
	for _, k := range sortedFE(fes) {
		id := k.array + "/" + k.port
		busy := limitCheck("Busy", "%", ptr(feBusy, id), ptr(feBusyPk, id), feBusyWarn, feBusyBad)
		busy.Note = fmt.Sprintf("port limit: warn %.0f%%, bad %.0f%%", feBusyWarn, feBusyBad)
		qd := Check{Label: "Queue depth used", Unit: "%", State: "nodata", Note: "reported per director"}
		feItems = append(feItems, DiagItem{Name: k.port, Sub: "front-end port, PMAX …" + tail(k.array, 4), Checks: []Check{busy, qd}})
	}

	var poolItems []DiagItem
	for _, a := range sortedSet(arrays) {
		c := Check{Label: "Pool response time", Unit: "ms", Now: ptr(srpNow, a), Peak: ptr(srpPeak, a), Normal: ptr(srpNorm, a)}
		c.State = ratioCheck(c.Now, c.Normal, 3)
		poolItems = append(poolItems, DiagItem{Name: "SRP", Sub: "PMAX …" + tail(a, 4), Checks: []Check{c}})
	}

	// Noisy neighbours: other groups on the same arrays whose IOPS jumped.
	for k, now := range arrIO {
		norm := arrIONorm[k]
		a, g, _ := strings.Cut(k, "/")
		if groups[[2]string{a, g}] || norm <= 0 || now/norm < 2 || now-norm < 2000 {
			continue
		}
		out.Neighbours = append(out.Neighbours, Neighbour{Array: a, Group: g, IOPS: now, Normal: norm})
	}
	sort.Slice(out.Neighbours, func(i, j int) bool {
		a, b := out.Neighbours[i], out.Neighbours[j]
		return a.IOPS-a.Normal > b.IOPS-b.Normal
	})
	if len(out.Neighbours) > 5 {
		out.Neighbours = out.Neighbours[:5]
	}

	// SAN Analytics: per HBA-to-array-port flow, the exchange completion time
	// the switch measures and how much of it the array spent (DAL).
	var flowItems []DiagItem
	for _, f := range flows {
		ect := Check{Label: "Completion time (ECT)", Unit: "ms", Now: f.ECTMs, Normal: f.NormalMs, State: "nodata"}
		dal := Check{Label: "Of which in the array (DAL)", Unit: "ms", Now: f.DALMs, State: stateOf(f.DALMs)}
		gap := Check{Label: "Between host and array", Unit: "ms", State: "nodata"}
		if f.ECTMs != nil && f.DALMs != nil {
			g := math.Max(0, *f.ECTMs-*f.DALMs)
			gap.Now, gap.State = &g, "ok"
		}
		io := Check{Label: "IOPS", Unit: "iops", Now: &f.IOPS, State: "ok"}
		switch f.Verdict {
		case "array":
			ect.State, dal.State, dal.Note = "bad", "bad", "most of the time is spent in the array"
		case "fabric":
			ect.State, gap.State, gap.Note = "bad", "bad", "time is lost between the host and the array"
		case "normal":
			ect.State = "ok"
		}
		tgt := feName[f.Target.WWPN]
		if tgt == "" && f.Target.WWPN != "" {
			tgt = "…" + tail(f.Target.WWPN, 5)
		} else if tgt == "" {
			tgt = f.Target.FCID
		}
		flowItems = append(flowItems, DiagItem{Name: "HBA …" + tail(f.Initiator.WWPN, 5) + " to " + tgt, Sub: "seen on " + f.Switch + " " + f.Port,
			Fabric: f.Fabric, Link: "/flows", Checks: []Check{ect, dal, gap, io}})
	}
	sort.Slice(flowItems, func(i, j int) bool {
		return flowItems[i].Fabric+flowItems[i].Name < flowItems[j].Fabric+flowItems[j].Name
	})

	for _, it := range [][]DiagItem{hostItems, arrItems, feItems, groupItems, poolItems, flowItems} {
		for i := range it {
			it[i].Status = worst(it[i].Checks)
		}
	}
	// The VM's own latency is the symptom; the VM hop is only off when the
	// latency is added before the array (the gap check).
	vmItem.Status = gap.State
	if gap.State == "nodata" && out.VM.WriteNow != nil {
		vmItem.Status = "ok"
	}
	out.Hops = []DiagHop{
		{Key: "vm", Layer: "VM and ESXi host", Items: []DiagItem{vmItem}},
		{Key: "host-port", Layer: "Switch ports facing the host", Items: hostItems},
		{Key: "array-port", Layer: "Switch ports facing the array", Items: arrItems},
		{Key: "fe", Layer: "Array front end", Items: feItems},
		{Key: "group", Layer: "Storage group", Items: groupItems},
		{Key: "pool", Layer: "Storage pool (back end)", Items: poolItems},
	}
	if len(flowItems) > 0 {
		// Flows sit between the switch ports and the array: they measure the whole exchange.
		out.Hops = append(out.Hops[:3], append([]DiagHop{{Key: "flows", Layer: "SAN Analytics flows", Items: flowItems}}, out.Hops[3:]...)...)
	} else {
		out.NotCollected = append(out.NotCollected, "SAN Analytics flow times (ECT, DAL): none of the switches on this VM's paths reports flows for its HBAs.")
	}
	out.PathsDown = loggedOut + unzoned
	if loggedOut > 0 || unzoned > 0 {
		out.NotCollected = append(out.NotCollected, fmt.Sprintf("%d of the VM's HBA paths are not logged in or not zoned; they carry no I/O and are not in the switch rows.", loggedOut+unzoned))
	}
	out.NotCollected = append(out.NotCollected,
		"ESXi device and kernel latency (DAVG, KAVG) and HBA counters: no ESXi source, so the host is judged by the gap between the VM and the array.",
		"Per-device latency on the array: the storage group stands in for its devices.")
	if len(fes) == 0 && len(arrayPorts) > 0 {
		out.NotCollected = append(out.NotCollected, "Which PowerMax front-end port each target WWPN is: Unisphere did not list the ports, so the front-end rows are missing.")
	}
	out.Verdict = diagVerdict(out)
	return out
}

// diagVerdict picks the hop that explains the latency, in the order an engineer
// would rule things out: a hard limit (host I/O limit), then fabric credit
// starvation, the shared front end, the pool, the group's own load, and
// finally the host when nothing on the SAN is off.
func diagVerdict(d *Diagnosis) Verdict {
	hop := func(k string) *DiagHop {
		for i := range d.Hops {
			if d.Hops[i].Key == k {
				return &d.Hops[i]
			}
		}
		return nil
	}
	val := func(p *float64) float64 {
		if p == nil {
			return math.Inf(-1)
		}
		return *p
	}
	// find returns the item and check with the highest value among those in states.
	find := func(k, label string, states ...string) (bi *DiagItem, bc *Check) {
		h := hop(k)
		if h == nil {
			return nil, nil
		}
		for i := range h.Items {
			for j := range h.Items[i].Checks {
				c := &h.Items[i].Checks[j]
				if strings.HasPrefix(c.Label, label) && in(c.State, states...) && (bc == nil || val(c.Now) > val(bc.Now)) {
					bi, bc = &h.Items[i], c
				}
			}
		}
		return bi, bc
	}
	// findSub is find limited to items whose Sub starts with sub.
	findSub := func(k, label, sub string, states ...string) (bi *DiagItem, bc *Check) {
		h := hop(k)
		if h == nil {
			return nil, nil
		}
		for i := range h.Items {
			if !strings.HasPrefix(h.Items[i].Sub, sub) {
				continue
			}
			for j := range h.Items[i].Checks {
				c := &h.Items[i].Checks[j]
				if strings.HasPrefix(c.Label, label) && in(c.State, states...) && (bc == nil || val(c.Now) > val(bc.Now)) {
					bi, bc = &h.Items[i], c
				}
			}
		}
		return bi, bc
	}
	v := Verdict{}
	set := func(key, title, detail string, next ...string) {
		if v.Layer != "" {
			return
		}
		v.State, v.Layer, v.Title, v.Detail, v.Next = "cause", key, title, detail, next
	}
	vmNow := d.VM.WriteNow
	if vmNow == nil {
		v.State, v.Title = "nodata", "No latency samples for this VM from Aria yet"
		v.Detail = "Without the VM's own latency SANset cannot say whether it is slow. The hops below still show what the path looks like."
	}

	// 1. Host I/O limit: the array delays I/O on purpose.
	if it, c := find("group", "Time over its host I/O limit", "bad", "warn"); it != nil && d.VM.Slow {
		set("group", fmt.Sprintf("Storage group %s is held back by its host I/O limit", it.Name),
			fmt.Sprintf("The group was over its host I/O limit %s of the time in the last 15 minutes, so PowerMax queues its I/O on purpose: the latency is a setting, not a fault.", pctText(c.Now)),
			"Check the limit on the group in Unisphere against what the application needs now.",
			"See which VMs in the group drive the IOPS (device page, VMs writing to it).")
	}
	// Array response time is measured inside the array, so a slow group puts
	// the cause in the array; fabric delay shows as VM latency the array does
	// not see.
	// A group only explains the VM when it is slow itself, or carries at
	// least half of the VM's latency.
	_, arraySlow := find("group", "Write response", "bad", "warn")
	if arraySlow != nil && arraySlow.State == "warn" && (vmNow == nil || *arraySlow.Now < 0.5**vmNow) {
		arraySlow = nil
	}
	if arraySlow != nil {
		// 3. Shared front end busy.
		if it, c := findSub("fe", "Busy", "director", "bad"); it != nil && d.VM.Slow {
			detail := fmt.Sprintf("Director %s is %s busy (its limit is %.0f%%), so every group on its ports waits for it.", it.Name, pctText(c.Now), dirBusyBad)
			if len(d.Neighbours) > 0 {
				n := d.Neighbours[0]
				detail += fmt.Sprintf(" On the same array, %s is doing %s IOPS against a normal of %s: the likely load behind it.", n.Group, kNum(n.IOPS), kNum(n.Normal))
			}
			set("fe", fmt.Sprintf("The array's front end is saturated: director %s at %s", it.Name, pctText(c.Now)), detail,
				"Find what changed in the busy group (backup, batch job, a new workload).",
				"Spread the busy group over more front-end ports, or move it off this director.")
		}
		if it, c := findSub("fe", "Busy", "front-end port", "bad"); it != nil && d.VM.Slow {
			set("fe", fmt.Sprintf("Front-end port %s is %s busy", it.Name, pctText(c.Now)),
				"The array port this VM's paths use is past its utilisation limit, so I/O queues there.",
				"Check the multipathing policy (round robin) spreads I/O over every path.",
				"Spread the busy groups over more front-end ports.")
		}
		// 4. Pool.
		if it, c := find("pool", "Pool response", "bad"); it != nil && d.VM.Slow {
			set("pool", fmt.Sprintf("The array's back end is slow: pool response time %s", msText(c.Now)),
				fmt.Sprintf("The whole storage resource pool on %s is slower than its normal (%s), so every group on it suffers.", it.Sub, msText(c.Normal)),
				"Check the array's back end in Unisphere: drive or engine faults, rebuilds, compression or replication load.")
		}
		// 5. The group itself.
		if it, c := find("group", "Write response", "bad", "warn"); it != nil && d.VM.Slow && c == arraySlow {
			if io := it.Checks[1]; io.State == "warn" {
				set("group", fmt.Sprintf("Storage group %s is slow because its own workload grew", it.Name),
					fmt.Sprintf("Write response time is %s against a normal of %s, and the group's IOPS is %s. The front end, pool and fabric are within limits, so the array is serving more than usual for this group.", msText(c.Now), msText(c.Normal), io.Note),
					"Find which VMs drive the extra IOPS (device page, VMs writing to it).",
					"Check whether the jump is a scheduled job (the heatmap shows if it repeats).")
			} else {
				set("group", fmt.Sprintf("Storage group %s is slow, and nothing else on the path is", it.Name),
					fmt.Sprintf("Write response time is %s against a normal of %s with normal IOPS, while the front end, pool and fabric are within limits.", msText(c.Now), msText(c.Normal)),
					"Check the group in Unisphere: write-pending limits, SRDF or snapshot activity, compression.",
					"Open the heatmap for when it started.")
			}
		}
	}
	// Fabric credit starvation or loss.
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "Credit loss", "bad"); it != nil && d.VM.Slow {
			set(side, fmt.Sprintf("Buffer credits are being lost on %s", it.Name),
				fmt.Sprintf("%s credit-loss recoveries in 24 hours on the port %s: the link stalls for at least a second each time.", num(c.Now), it.Sub),
				"Check the port's optic and cable (CRC, link failures) and the attached device's firmware.",
				"Look for slow drain on the same port: TxWait and credits at zero.")
		}
		if it, c := find(side, "TxWait", "bad", "warn"); it != nil && d.VM.Slow {
			who := "the host side (the FI uplink and the HBAs behind it)"
			if side == "array-port" {
				who = "the array port"
			}
			title := fmt.Sprintf("Slow drain on %s: frames wait for buffer credits %s of the time", it.Name, pctText(c.Now))
			detail := fmt.Sprintf("The switch port %s has data to send but %s is not returning B2B credits fast enough, so every frame on this link waits. The array answers within its normal, so the time is lost on the way.", it.Sub, who)
			if _, u := find(side, "Utilisation", "bad"); u != nil {
				title = fmt.Sprintf("%s is near line rate (%s) and frames queue for credits", it.Name, pctText(u.Now))
				detail = "The link is close to full, so frames wait for credits. This is over-utilisation rather than a slow device."
			}
			next := []string{
				"Open the switch page and compare TxWait on the other FI uplinks: one port alone points at that link or its FI port, all of them at the hosts behind the FI.",
				"Check the FI uplink port's errors and the HBA driver and firmware on the hosts behind it; a host reading or writing far more than its link can take causes slow drain too.",
				"Until it is fixed, the VMs keep working over the other fabric only if the path policy can steer away from it.",
			}
			if side == "array-port" {
				next = []string{
					"Open the switch page and compare TxWait on the array's other ports.",
					"Check the array port's busy % (front-end row below) and its optic.",
				}
			}
			set(side, title, detail, next...)
		}
	}
	// Flows: the switch measured the time lost between host and array.
	if it, c := find("flows", "Between host and array", "bad"); it != nil && d.VM.Slow {
		set("flows", fmt.Sprintf("SAN Analytics shows %s lost between the host and the array", msText(c.Now)),
			fmt.Sprintf("On flow %s (%s) the switch measures the exchange taking much longer than the array's share of it. No port counter on the path explains it yet, so look at the links and ISLs in between.", it.Name, it.Sub),
			"Open the SAN flows page for this host and compare its other flows.",
			"Check the ISLs and port-channels between the host's switch and the array's switch.")
	}
	// Flows: the array is slow for this VM's devices though the group average is not.
	if arraySlow == nil {
		if it, c := find("flows", "Of which in the array", "bad"); it != nil && d.VM.Slow {
			set("flows", "The array is slow for this VM's devices, though its storage group average is normal",
				fmt.Sprintf("SAN Analytics on %s measures %s in the array (DAL) for this VM's flow, while the group as a whole looks normal: one or a few devices are slow.", it.Sub, msText(c.Now)),
				"Open the device page for the VM's busiest devices and read the per-device latency.",
				"Check those devices in Unisphere: a hot device, a replication or snapshot on it.")
		}
	}
	// 6. Over-utilised switch port without credit trouble.
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "Utilisation", "bad"); it != nil && d.VM.Slow {
			set(side, fmt.Sprintf("%s is near line rate (%s)", it.Name, pctText(c.Now)),
				"The link is close to full; frames queue behind other traffic.",
				"Spread the load or add a link.")
		}
	}
	// 7. Host or guest: the VM is slow but the SAN is not.
	if d.VM.Slow {
		if _, c := find("vm", "VM minus array", "bad"); c != nil || v.Layer == "" {
			set("vm", "The delay is in the host or the guest, not on the SAN",
				fmt.Sprintf("The VM writes at %s, but the array answers in %s and every switch and array port on its paths is within limits.", msText(d.VM.WriteNow), msText(arrayRT(d))),
				"Look at the ESXi host: device queue depth and DAVG/KAVG in esxtop for this VM's devices.",
				"Look inside the guest: its own queue, a single busy disk, or CPU ready.",
				"Compare with other VMs on the same host: if they are fine too, it is this VM.")
		}
	}
	if v.Layer == "" && v.State == "" {
		v.State, v.Title = "clean", "Not slow now"
		v.Detail = fmt.Sprintf("Write latency is %s against a normal of %s.", msText(d.VM.WriteNow), msText(d.VM.WriteNormal))
		if d.VM.WritePeak != nil && d.VM.WriteNormal != nil && *d.VM.WritePeak >= slowMs && *d.VM.WritePeak >= slowRatio**d.VM.WriteNormal {
			v.Detail += fmt.Sprintf(" It peaked at %s in the last 24 hours: the peak columns below show which hop was off then.", msText(d.VM.WritePeak))
		}
	}
	if d.PathsDown > 0 {
		v.Also = append(v.Also, fmt.Sprintf("%d of its HBA paths carry no I/O (not logged in or not zoned): no redundancy until fixed, see the SAN path below", d.PathsDown))
	}
	// Mark hops.
	for i := range d.Hops {
		h := &d.Hops[i]
		st := "ok"
		has := false
		for _, it := range h.Items {
			if it.Status != "nodata" {
				has = true
			}
			if it.Status == "bad" || it.Status == "warn" {
				st = "suspect"
			}
		}
		if !has {
			st = "nodata"
		}
		if h.Key == v.Layer {
			st = "cause"
		}
		h.Status = st
		h.Why = hopWhy(h)
		// Flows that point the same way as the verdict back it up rather than add a second problem.
		if h.Key == "flows" && st == "suspect" && v.Layer != "" {
			fabricSide := v.Layer == "host-port" || v.Layer == "array-port"
			arraySide := v.Layer == "fe" || v.Layer == "group" || v.Layer == "pool"
			if _, c := find("flows", "Between host and array", "bad"); c != nil && fabricSide {
				h.Status = "confirms"
			}
			if _, c := find("flows", "Of which in the array", "bad"); c != nil && arraySide {
				h.Status = "confirms"
			}
			if h.Status == "confirms" {
				continue
			}
		}
		if st == "suspect" && !(h.Key == "vm" && v.Layer != "") { // the gap is the symptom of any cause outside the array
			v.Also = append(v.Also, h.Layer+": "+h.Why)
		}
	}
	return v
}

func hopWhy(h *DiagHop) string {
	if h.Key == "flows" && len(h.Items) > 0 {
		var arr, fab, ok []string
		for _, it := range h.Items {
			switch {
			case it.Checks[2].State == "bad":
				fab = append(fab, it.Fabric)
			case it.Checks[1].State == "bad":
				arr = append(arr, it.Fabric)
			default:
				ok = append(ok, it.Fabric)
			}
		}
		var parts []string
		if len(fab) > 0 {
			parts = append(parts, fmt.Sprintf("%d of %d flows lose time between host and array (fabric %s)", len(fab), len(h.Items), strings.Join(uniq(fab), ", ")))
		}
		if len(arr) > 0 {
			parts = append(parts, fmt.Sprintf("%d of %d flows spend it in the array (fabric %s)", len(arr), len(h.Items), strings.Join(uniq(arr), ", ")))
		}
		if len(parts) == 0 {
			return fmt.Sprintf("ruled out: %d flows, completion times normal", len(h.Items))
		}
		if len(ok) > 0 {
			parts = append(parts, fmt.Sprintf("%d normal", len(ok)))
		}
		return strings.Join(parts, "; ")
	}
	if h.Status == "nodata" {
		if len(h.Items) == 0 {
			return "not on this VM's paths or not collected"
		}
		return "no samples yet"
	}
	var off, warnOff []string
	for _, it := range h.Items {
		for _, c := range it.Checks {
			if h.Key == "vm" && !strings.HasPrefix(c.Label, "VM minus") {
				continue
			}
			if c.State == "bad" || c.State == "warn" {
				s := it.Name + ": " + c.Label + " " + valText(c.Now, c.Unit)
				if c.State == "bad" {
					off = append(off, s)
				} else {
					warnOff = append(warnOff, s)
				}
			}
		}
	}
	off = append(off, warnOff...)
	if len(off) == 0 && h.Key == "vm" && len(h.Items) == 1 {
		cs := h.Items[0].Checks
		if cs[0].Now != nil && cs[3].Now != nil {
			return fmt.Sprintf("ruled out: VM %s, of which %s is added before the array", msText(cs[0].Now), msText(cs[3].Now))
		}
	}
	if len(off) == 0 {
		return fmt.Sprintf("ruled out: %d checked, all within limits now", len(h.Items))
	}
	if len(off) > 3 {
		off = append(off[:3], fmt.Sprintf("%d more", len(off)-3))
	}
	return strings.Join(off, "; ")
}

func isSlow(now, norm *float64) bool {
	return now != nil && *now >= slowMs && (norm == nil || *now >= slowRatio**norm)
}

func latCheck(now, norm *float64) string {
	switch {
	case now == nil:
		return "nodata"
	case isSlow(now, norm):
		return "bad"
	case norm != nil && *norm > 0 && *now >= slowRatio**norm && *now >= 1:
		return "warn"
	}
	return "ok"
}

func ratioCheck(now, norm *float64, floor float64) string {
	switch {
	case now == nil:
		return "nodata"
	case norm != nil && *norm > 0 && *now >= slowRatio**norm && *now >= floor:
		return "bad"
	}
	return "ok"
}

func limitCheck(label, unit string, now, peak *float64, warn, bad float64) Check {
	c := Check{Label: label, Unit: unit, Now: now, Peak: peak, Warn: warn, Bad: bad, State: "nodata"}
	if now != nil {
		switch {
		case *now >= bad:
			c.State = "bad"
		case *now >= warn:
			c.State = "warn"
		default:
			c.State = "ok"
		}
	}
	return c
}

func stateOf(v *float64) string {
	if v == nil {
		return "nodata"
	}
	return "ok"
}

func worst(cs []Check) string {
	rank := map[string]int{"bad": 3, "warn": 2, "ok": 1, "nodata": 0}
	w := "nodata"
	for _, c := range cs {
		if rank[c.State] > rank[w] {
			w = c.State
		}
	}
	return w
}

func arrayRT(d *Diagnosis) *float64 {
	var w *float64
	for _, h := range d.Hops {
		if h.Key != "group" {
			continue
		}
		for _, it := range h.Items {
			if c := it.Checks[0]; c.Now != nil && (w == nil || *c.Now > *w) {
				w = c.Now
			}
		}
	}
	return w
}

func in(s string, set ...string) bool {
	for _, x := range set {
		if s == x {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func msText(v *float64) string {
	if v == nil {
		return "unknown"
	}
	if *v < 10 {
		return fmt.Sprintf("%.1f ms", *v)
	}
	return fmt.Sprintf("%.0f ms", *v)
}

func pctText(v *float64) string {
	if v == nil {
		return "unknown"
	}
	if *v < 10 {
		return fmt.Sprintf("%.1f%%", *v)
	}
	return fmt.Sprintf("%.0f%%", *v)
}

func num(v *float64) string {
	if v == nil {
		return "unknown"
	}
	return fmt.Sprintf("%.0f", *v)
}

func kNum(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%.1fk", v/1000)
	}
	return fmt.Sprintf("%.0f", v)
}

func valText(v *float64, unit string) string {
	switch unit {
	case "ms":
		return msText(v)
	case "%":
		return pctText(v)
	case "iops":
		if v == nil {
			return "unknown"
		}
		return kNum(*v) + " IOPS"
	}
	return num(v)
}

func sortedSet(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedPairs(m map[[2]string]bool) [][2]string {
	var out [][2]string
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0]+"/"+out[i][1] < out[j][0]+"/"+out[j][1] })
	return out
}

func sortedPorts(m map[portKey]bool) []portKey {
	var out []portKey
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.fabric != b.fabric {
			return a.fabric < b.fabric
		}
		if a.sw != b.sw {
			return a.sw < b.sw
		}
		return portLess(a.port, b.port)
	})
	return out
}

func sortedFE(m map[feKey]bool) []feKey {
	var out []feKey
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].array+out[i].port < out[j].array+out[j].port })
	return out
}

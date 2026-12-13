package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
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
	// Flapping notes ports on the VM's paths (or where a logged-out HBA was
	// last seen) that go up and down: "HBA …01:18 on mds-a1 fc5/8 is flapping: down 5 of last 12 polls".
	Flapping []string `json:",omitempty"`
	// Contention: for an array-side cause, whether the slow group, volume or
	// LUN did it to itself or a neighbour did (contention.go).
	Contention *contentionResp `json:",omitempty"`
	Errors     []string
	SlowMs     float64
	SlowRatio  float64
	// ArrayUnread: the VM has SAN devices and the site has arrays, but no
	// array step has a latency reading yet (the first minutes after a start:
	// the first array pull or the array inventory has not landed). The
	// storage side is "not measured yet", never fast; the answer is kept
	// briefly (cache.thin) so it updates as soon as the numbers arrive.
	ArrayUnread bool `json:",omitempty"`
	// ArrayWhy: why the array has no numbers when it is no "first pull" (NetApp LUNs that match no Harvest
	// LUN: no serial from Harvest, or not listed). Then "measured within minutes" would never come true.
	ArrayWhy string `json:",omitempty"`
	// Layers: the VM's latency split into host, path, array and unexplained,
	// and the layer at fault (latency_budget.go, docs/latency-budget.md).
	Layers *LayerSplit `json:",omitempty"`
	// Stale: one line per array or system of the VM whose numbers are past
	// their source's stale limit (docs/freshness.md). Their steps carry
	// DiagHop.Stale; a VM that is not slow then has no "fine" verdict, only
	// "not known now" (review F27). Set per answer, never cached.
	Stale []string `json:",omitempty"`

	systems       []string           // the VM's arrays and PowerFlex systems (for Stale)
	vmSeen        bool               // Aria sent latency for this VM in the last day
	culpritRises  chan *VMRises      // What changed, read while the rest runs (diagnose_culprit.go)
	noAria        bool               // no Aria source is configured: VM latency never comes
	ariaQuiet     time.Duration      // Aria stale: how long since it last answered (0 = fresh or unknown)
	vmQueryFailed bool               // the metrics database did not answer the VM's latency query
	fi            *fiDiag            // the FI step's reads (diagnose_fi.go)
	tports        []TargetPortHealth // the path's array target ports (portperf.go)
	hf            *hostFabDiag       // host and fabric depth (diagnose_hostfab.go)
	cands         []cand             // every rule that fired, in rule order (diagnose_rank.go)
	timing        map[string]candTiming
	tsel          map[string]string // selectors for the timing range queries
	ranked        []rankedCand      // the last ranking, for finishRigor
	ipOnly        bool              // every disk goes over IP (PowerFlex SDC): no HBA, FI or SAN switch
	dell          *dellDiag         // PowerMax and PowerFlex culprits: device, VM, writer, volume (diagnose_dell_culprit.go)

	// naPorts: cluster/node/port -> queue full and link errors (diagnose_platforms.go), for the tport step.
	naPorts map[string]naPortNums
	// naLIFState: cluster/lif -> the LIF's live oper state (fc_lif_labels), for the tport step.
	naLIFState map[string]string
	// naCul, naDeep: the NetApp culprit reads and the inside-the-node reads, for the verdict (diagnose_ontap_culprit.go).
	naCul  *naCul
	naDeep *naDeep
}

// DiagVM is the VM's own latency.
type DiagVM struct {
	WriteNow, WriteNormal, WritePeak, ReadNow, IOPSNow *float64
	ReadNormal                                         *float64
	ReadPeak                                           *float64 // worst 5-min read latency in 24 h
	Slow                                               bool     // slow on writes or on reads
	SlowRead                                           bool     // slow on reads while writes are not
}

// Verdict is the one-line answer and the hop it points at.
type Verdict struct {
	State string // cause | clean | nodata
	Layer string // the hop Key it points at, empty when clean
	// Case names the root cause in a stable code (docs/diagnosis.md lists
	// them all), for tests and the demo; empty when clean.
	Case   string
	Title  string
	Detail string
	Next   []string // what to check next, in order
	Also   []string // other hops off normal that are not the main cause
	// Where the time is lost, the numbers that say so, and the VM's latency
	// split into host, fabric and array parts (diagnose_where.go).
	Where     string      `json:",omitempty"`
	WhereText string      `json:",omitempty"`
	Evidence  []string    `json:",omitempty"`
	Budget    []TimeSlice `json:",omitempty"`
	// Rigor: how sure, every candidate ranked with its role, what was ruled
	// out and why, what data is missing to decide (diagnose_hypo.go).
	Confidence string       `json:",omitempty"` // high | medium | low
	Hypotheses []Hypothesis `json:",omitempty"`
	RuledOut   []string     `json:",omitempty"`
	Missing    []string     `json:",omitempty"`
	// Culprit: the object (and the VM behind it) whose own number explains
	// the cause, with that number against its normal and when it rose
	// (diagnose_culprit.go). Began: when the VM's latency rose (unix). When:
	// one line, when it began and when the cause row of What changed did.
	Culprit *Culprit `json:",omitempty"`
	Began   int64    `json:",omitempty"`
	When    string   `json:",omitempty"`
}

// DiagHop is one layer of the path.
type DiagHop struct {
	Key    string // vm | host-port | isl | array-port | fe | group | pool
	Layer  string
	Status string // cause | suspect | confirms | ok | nodata
	Why    string
	Items  []DiagItem
	// Stale: its numbers come from a source past its stale limit ("PowerMax
	// 000197900523, numbers 25 min old (Unisphere unis04)"): the page greys
	// the step and never ticks it.
	Stale string `json:",omitempty"`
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
	txwaitTick = 2.5e-6    // seconds per TxWait tick
	window     = 15 * 60.0 // seconds in the "now" window
)

func (s *Server) diagnose(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	d, err := s.cachedDiagnosis(ref.Snap, ref.SHA, r.PathValue("vc"), r.PathValue("name"))
	if errors.Is(err, errNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	d = s.diagStale(d)
	if s.gameBlind {
		d = blinded(d) // a detective game day: the evidence, not the verdict (gameday_routes.go)
	}
	writeJSON(w, d)
}

var errNotFound = errors.New("not found")

// cachedDiagnosis is one VM's diagnosis from the cache (the page, Ask and the
// incident's layer at fault share it); errNotFound for an unknown VM.
func (s *Server) cachedDiagnosis(t *topology.Snapshot, sha, vc, name string) (*Diagnosis, error) {
	return s.cachedDiagnosisOpt(t, sha, vc, name, false)
}

// cachedDiagnosisOpt with stepsOnly leaves out who drives the cause and when
// it began (the What changed read, about 1 s for a slow VM with many RDMs):
// the Game Day pick reads only the steps. Keep such a diagnosis under its
// own sha key, never where the VM page reads.
func (s *Server) cachedDiagnosisOpt(t *topology.Snapshot, sha, vc, name string, stepsOnly bool) (*Diagnosis, error) {
	return s.diagCache.get(sha+"|"+vc+"/"+name, held(s.Snaps, t, func() (*Diagnosis, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if stepsOnly {
			ctx = context.WithValue(ctx, stepsOnlyKey{}, true)
		}
		vm, err := s.vmDetail(t, vc, name)
		if err != nil {
			return nil, errNotFound
		}
		return s.loadDiagnosisIn(ctx, t, vm), nil
	}))
}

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
	q.runFlag(query, key, into, nil)
}

// runFlag is run that also sets *failed when the query got no answer.
func (q *queries) runFlag(query string, key func(map[string]string) string, into *map[string]float64, failed *bool) {
	q.wg.Add(1)
	go func() {
		defer logx.Recover("diagnose:186")
		defer q.wg.Done()
		q.sem <- struct{}{}
		defer func() { <-q.sem }()
		v, err := q.s.instant(q.ctx, query, key)
		q.mu.Lock()
		defer q.mu.Unlock()
		if err != nil {
			q.errs = append(q.errs, err.Error())
			if failed != nil {
				*failed = true
			}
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
	set, err := s.flowCache.get(sha, held(s.Snaps, t, func() (*flowSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadFlows(ctx, t)
	}))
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
	out := &Diagnosis{VC: d.VC, Name: d.Name, SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio}
	ctx = withESXMemo(ctx) // the host's Aria numbers, read once for the ESXi and HBA steps (diagnose_hostfab.go)
	q := &queries{s: s, ctx: ctx, sem: make(chan struct{}, 8)}
	one := func(map[string]string) string { return "" }

	// What the path touches.
	hostPorts, arrayPorts := map[portKey]bool{}, map[portKey]bool{}
	fes := map[feKey]bool{}
	groups := map[[2]string]bool{}
	arrays := map[string]bool{}
	loggedOut, unzoned := 0, 0
	flapWhat := map[portKey]string{} // ports to check for flapping, and what is on them
	var outHBAs []string             // logged out now: checked where they were last seen
	hbas := map[string]bool{}
	feName := map[string]string{} // target WWPN -> FE port id
	for _, p := range d.Paths {
		if p.WWPN == "" {
			continue // PowerFlex over IP: no fabric hop
		}
		hbas[p.WWPN] = true
		for _, t := range p.Targets {
			if t.FEPort != "" {
				feName[t.WWPN] = t.FEPort
			}
		}
		if p.Switch != "" {
			hostPorts[portKey{p.Switch, p.SwitchPort, p.Fabric}] = true
			flapWhat[portKey{p.Switch, p.SwitchPort, p.Fabric}] = "HBA …" + tail(p.WWPN, 5)
			// NPV: the FI's F port-channel stays up when one of its links
			// flaps; the member port does.
			for _, m := range p.SwitchPCMembers {
				flapWhat[portKey{p.Switch, m, p.Fabric}] = "The FI uplink of HBA …" + tail(p.WWPN, 5)
			}
		} else if p.FabricPolled {
			loggedOut++
			outHBAs = append(outHBAs, p.WWPN)
		}
		if p.Switch != "" && len(p.Targets) == 0 && (p.ZonesRead || len(p.Unmasked) > 0) {
			unzoned++ // also zoned only to ports outside the device's port group: no path
		}
		for _, t := range p.Targets {
			if t.Switch != "" {
				arrayPorts[portKey{t.Switch, t.SwitchPort, p.Fabric}] = true
				what := "array port"
				if t.FEPort != "" {
					what = "array port " + t.FEPort
				}
				flapWhat[portKey{t.Switch, t.SwitchPort, p.Fabric}] = what
			}
			if t.FEPort != "" {
				fes[feKey{t.Array, t.FEPort}] = true
			}
		}
		if p.Array != "" {
			if !arrays[p.Array] {
				out.systems = append(out.systems, p.Array)
			}
			arrays[p.Array] = true
			for _, g := range p.StorageGroups {
				groups[[2]string{p.Array, g}] = true
			}
		}
	}

	// VM.
	vi := s.vmNameIndex(t)
	vmSel := vi.sel1(d.VC, d.Name)
	out.tsel = map[string]string{"vm": vmSel}
	var vNow, vNorm, vPeak, vReadPeak, vRead, vReadNorm, vW, vR map[string]float64
	var vNowFailed, vSeenFailed bool
	q.runFlag("max(avg_over_time(sanset_vm_write_latency_ms"+vmSel+"[15m]))", one, &vNow, &vNowFailed)
	var vSeen map[string]float64
	q.runFlag("max(last_over_time(sanset_vm_write_latency_ms"+vmSel+"[1d]))", one, &vSeen, &vSeenFailed)
	q.run(norm28("max(quantile_over_time(0.5, sanset_vm_write_latency_ms"+vmSel+"[28d]))"), one, &vNorm)
	q.run("max(max_over_time(sanset_vm_write_latency_ms"+vmSel+"[24h]))", one, &vPeak)
	q.run("max(max_over_time(sanset_vm_read_latency_ms"+vmSel+"[24h]))", one, &vReadPeak) // a VM slow on reads only
	q.run("max(avg_over_time(sanset_vm_read_latency_ms"+vmSel+"[15m]))", one, &vRead)
	q.run(norm28("max(quantile_over_time(0.5, sanset_vm_read_latency_ms"+vmSel+"[28d]))"), one, &vReadNorm)
	q.run("max(avg_over_time(sanset_vm_write_iops"+vmSel+"[15m]))", one, &vW)
	q.run("max(avg_over_time(sanset_vm_read_iops"+vmSel+"[15m]))", one, &vR)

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
		out.tsel["port"] = sel
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		by := "max by (instance, port) "
		q.run(by+"(avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key, &pUtil)
		q.run(by+"(max_over_time(sanset_mds_port_utilization_ratio"+sel+"[24h]))", key, &pUtilPk)
		q.run(by+"("+counterInc("sanset_mds_port_txwait_total", sel, "15m")+")", key, &pTW)
		q.run(by+"("+counterPeak("sanset_mds_port_txwait_total", sel)+")", key, &pTWPk)
		q.run(by+"("+counterInc("sanset_mds_port_tx_credit_zero_total", sel, "15m")+")", key, &pZero)
		q.run(by+"("+counterInc("sanset_mds_port_credit_loss_total", sel, "24h")+")", key, &pLoss)
		q.run(by+"("+counterInc("sanset_mds_port_timeout_discards_total", sel, "24h")+")", key, &pDisc)
		q.run(by+"("+counterInc("sanset_mds_port_crc_errors_total", sel, "24h")+")", key, &pCRC)
	}

	// Flapping: the path's ports, and where logged-out HBAs were last seen.
	if t != nil && len(outHBAs) > 0 {
		if last, err := t.LastPorts(ctx, outHBAs); err == nil {
			for w, lp := range last {
				flapWhat[portKey{lp[0], lp[1], lp[2]}] = "HBA …" + tail(w, 5) + " (logged out now)"
			}
		}
	}
	var pFlaps, pDowns map[string]float64
	if len(flapWhat) > 0 {
		var sws, pts []string
		for k := range flapWhat {
			sws, pts = append(sws, k.sw), append(pts, k.port)
		}
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		q.run(fmt.Sprintf(flapChangesQ, sel), key, &pFlaps)
		q.run(fmt.Sprintf(flapDownQ, sel, sel), key, &pDowns)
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
		out.tsel["fedir"], out.tsel["feport"] = ds, ps
		q.run(by+"(avg_over_time(sanset_powermax_fe_port_percent_busy"+ps+"[15m]))", key, &feBusy)
		q.run(by+"(max_over_time(sanset_powermax_fe_port_percent_busy"+ps+"[24h]))", key, &feBusyPk)
		q.run(by+"(avg_over_time(sanset_powermax_fe_director_percent_busy"+ds+"[15m]))", key, &dirBusy)
		q.run(by+"(max_over_time(sanset_powermax_fe_director_percent_busy"+ds+"[24h]))", key, &dirBusyPk)
		q.run(by+"(avg_over_time(sanset_powermax_fe_director_queue_depth_utilization"+ds+"[15m]))", key, &dirQ)
	}

	// Storage groups, pools and the rest of each array.
	var gRead, gReadNorm map[string]float64
	var gMix [4]map[string]float64 // I/O size and read share (iomix.go)
	var gNow, gNorm, gPeak, gIO, gIONorm, gLim, srpNow, srpNorm, srpPeak, arrIO, arrIONorm map[string]float64
	var wpNow, wpPeak, gSync, rdfsNow, rdfsNorm, rdfsPeak map[string]float64 // write pending, SRDF/S (writepend.go)
	if len(groups) > 0 {
		var arr, ids []string
		for k := range groups {
			arr, ids = append(arr, k[0]), append(ids, k[1])
		}
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arr)), metricRE(uniq(ids)))
		out.tsel["group"] = sel
		key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		by := "max by (array, id) "
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", key, &gNow)
		q.run(norm28(by+"(quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time"+sel+"[28d]))"), key, &gNorm)
		q.run(by+"(max_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[24h]))", key, &gPeak)
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", key, &gIO)
		q.run(norm28(by+"(quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+sel+"[28d]))"), key, &gIONorm)
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded"+sel+"[15m]))", key, &gLim)
		q.run(by+"(avg_over_time(sanset_powermax_storage_group_read_response_time"+sel+"[15m]))", key, &gRead)
		q.run(norm28(by+"(quantile_over_time(0.5, sanset_powermax_storage_group_read_response_time"+sel+"[28d]))"), key, &gReadNorm)
		pmaxWriteQueries(q, groups, &wpNow, &wpPeak, &gSync, &rdfsNow, &rdfsNorm, &rdfsPeak)
		for i, mq := range pmaxMix.queries("array, id", sel) {
			q.run(mq, key, &gMix[i])
		}
	}
	if len(arrays) > 0 {
		var arr []string
		for a := range arrays {
			arr = append(arr, a)
		}
		as := fmt.Sprintf("{array=~%s}", metricRE(uniq(arr)))
		out.tsel["array"] = as
		akey := func(l map[string]string) string { return l["array"] }
		q.run("max by (array) (avg_over_time(sanset_powermax_srp_response_time"+as+"[15m]))", akey, &srpNow)
		q.run(norm28("max by (array) (quantile_over_time(0.5, sanset_powermax_srp_response_time"+as+"[28d]))"), akey, &srpNorm)
		q.run("max by (array) (max_over_time(sanset_powermax_srp_response_time"+as+"[24h]))", akey, &srpPeak)
		gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		q.run("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+as+"[15m]))", gkey, &arrIO)
		q.run(norm28("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+as+"[28d]))"), gkey, &arrIONorm)
	}
	pd := s.platformQueries(q, t, d)
	fd := s.fiQueries(q, t, d) // UCS fabric interconnects (diagnose_fi.go)
	// Inside the PowerMax: read hits, back end, drives, SRDF directors (diagnose_pmax_deep.go).
	pdeep := s.pmaxDeepQueries(q, t, d, groups, arrays, fes)
	vmc := s.vmConfQueries(q, t, d) // snapshots, disk IOPS limits, swapping, datastore space (diagnose_vmconf.go)
	// Each target port's own latency, busy % and MB/s (portperf.go).
	tports := targetPortsOf(d.Paths)
	if len(tports) > 0 {
		q.wg.Add(1)
		go func() {
			defer logx.Recover("diagnose:tports")
			defer q.wg.Done()
			readTargetPorts(func(qs string, key func(map[string]string) string) map[string]float64 {
				q.sem <- struct{}{}
				m, err := s.instant(ctx, qs, key)
				<-q.sem
				if err != nil {
					q.mu.Lock()
					q.errs = append(q.errs, err.Error())
					q.mu.Unlock()
				}
				return m
			}, tports)
		}()
	}
	var flows []FlowRow
	q.wg.Add(1)
	go func() {
		defer logx.Recover("diagnose:418")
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
	if len(tports) > 0 {
		twPct := map[string]float64{}
		for k, v := range pTW {
			twPct[k] = min(v*txwaitTick/window*100, 100)
		}
		attachMDS(tports, pUtil, twPct)
		judgePorts(tports)
		out.tports = tports
	}

	// VM.
	out.vmSeen = len(vSeen) > 0
	out.vmQueryFailed = vNowFailed || vSeenFailed
	if down, since := s.ariaDown(out.VC); down && !since.IsZero() {
		out.ariaQuiet = time.Since(since)
	}
	out.VM = DiagVM{WriteNow: ptr(vNow, ""), WriteNormal: ptr(vNorm, ""), WritePeak: ptr(vPeak, ""), ReadNow: ptr(vRead, ""), ReadNormal: ptr(vReadNorm, ""), ReadPeak: ptr(vReadPeak, "")}
	if len(vW)+len(vR) > 0 {
		v := vW[""] + vR[""]
		out.VM.IOPSNow = &v
	}
	// Reads count too: writes land in array cache, so a slow back end (disks,
	// pool, cloud tier) often shows in reads first.
	out.VM.Slow = isSlow(out.VM.WriteNow, out.VM.WriteNormal)
	if !out.VM.Slow && isSlow(out.VM.ReadNow, out.VM.ReadNormal) {
		out.VM.Slow, out.VM.SlowRead = true, true
	}
	s.startCulpritRises(ctx, t, out, d) // What changed for the culprit, read while the rest runs (diagnose_culprit.go)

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
		rt.State = storageLatCheck(now, norm)
		if rt.State != "nodata" && rt.State != "ok" {
			rt.Note = normNote(now, norm)
		}
		io := Check{Label: "IOPS", Unit: "iops", Now: ptr(gIO, id), Normal: ptr(gIONorm, id), State: "nodata"}
		if io.Now != nil {
			io.State = "ok"
			if io.Normal != nil && *io.Normal > 0 && *io.Now / *io.Normal >= lim().IOPSJump {
				io.State, io.Note = "warn", ratioText(*io.Now / *io.Normal)+" its normal: the workload grew"
			}
		}
		ioLim := limitCheck("Time over its host I/O limit", "%", ptr(gLim, id), nil, lim().IOLimitWarn, lim().IOLimitBad)
		if ioLim.State == "nodata" {
			ioLim.Note = "no host I/O limit set, or not reported"
		}
		rd := Check{Label: "Read response time", Unit: "ms", Now: ptr(gRead, id), Normal: ptr(gReadNorm, id)}
		rd.State = storageLatCheck(rd.Now, rd.Normal)
		size := ioSizeCheck(pmaxMix.mix(gMix, id), rt.State)
		checks := []Check{rt, io, ioLim, rd, size}
		if c, ok := srdfSyncCheck(k[0], k[1], gSync, rdfsNow, rdfsNorm, rdfsPeak, now); ok {
			checks = append(checks, c)
		}
		groupItems = append(groupItems, DiagItem{Name: k[1], Sub: arrayName(k[0]), Link: objHref("pmax-sg", "array", k[0], "sg", k[1]), Checks: checks})
	}
	if w := pd.arrayWorst(); w != nil && (arrayWorst == nil || *w > *arrayWorst) {
		arrayWorst = w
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
		{Label: "Read latency", Unit: "ms", Now: out.VM.ReadNow, Normal: out.VM.ReadNormal, State: latCheck(out.VM.ReadNow, out.VM.ReadNormal)},
		{Label: "IOPS", Unit: "iops", Now: out.VM.IOPSNow, State: stateOf(out.VM.IOPSNow)},
		gap,
	}}
	vmItem.Checks = append(vmItem.Checks, pd.hostChecks()...)
	// The host against the other hosts on the same storage (outliers.go).
	vmItem.Checks = append(vmItem.Checks, s.hostPeerCheck(ctx, t, d.VC, d.Host, d.Name))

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
				v = min(v*txwaitTick/window*100, 100)
				return &v
			}
			return nil
		}
		util := limitCheck("Utilisation", "%", pct(pUtil), pct(pUtilPk), lim().PortWarn, lim().PortBad)
		txw := limitCheck("TxWait (time at zero B2B credits)", "%", tw(pTW), tw(pTWPk), lim().TxWaitWarn, lim().TxWaitBad)
		zero := b2bZeroCheck(ptr(pZero, id), txw.State)
		loss := limitCheck("Credit loss recoveries, 24 h", "count", ptr(pLoss, id), nil, 1, 1)
		disc := limitCheck("Timeout discards, 24 h", "count", ptr(pDisc, id), nil, 1, 1)
		crc := limitCheck("CRC errors, 24 h", "count", ptr(pCRC, id), nil, 1, 100)
		if (txw.State == "bad" || txw.State == "warn") && busyLink(util) {
			txw.Note = "the link is over the busy threshold: frames wait because the link is full (busy link), not a slow device"
		} else if txw.State == "bad" || txw.State == "warn" {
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
			Link: "/fabric/" + url.PathEscape(k.sw) + "?port=" + url.QueryEscape(k.port), Checks: []Check{util, txw, zero, loss, disc, crc}}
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
		busy := limitCheck("Busy", "%", ptr(dirBusy, id), ptr(dirBusyPk, id), lim().DirBusyWarn, lim().DirBusyBad)
		busy.Note = fmt.Sprintf("director limit: warn %.0f%%, bad %.0f%%", lim().DirBusyWarn, lim().DirBusyBad)
		qd := limitCheck("Queue depth used", "%", ptr(dirQ, id), nil, lim().QueueWarn, lim().QueueBad)
		feItems = append(feItems, DiagItem{Name: k.port, Sub: "director, " + arrayName(k.array), Link: objHref("pmax-director", "array", k.array, "director", k.port), Checks: []Check{busy, qd}})
	}
	for _, k := range sortedFE(fes) {
		id := k.array + "/" + k.port
		busy := limitCheck("Busy", "%", ptr(feBusy, id), ptr(feBusyPk, id), lim().FEBusyWarn, lim().FEBusyBad)
		busy.Note = fmt.Sprintf("port limit: warn %.0f%%, bad %.0f%%", lim().FEBusyWarn, lim().FEBusyBad)
		qd := Check{Label: "Queue depth used", Unit: "%", State: "nodata", Note: "reported per director"}
		feItems = append(feItems, DiagItem{Name: k.port, Sub: "front-end port, " + arrayName(k.array), Link: objHref("pmax-port", "array", k.array, "port", k.port), Checks: []Check{busy, qd}})
	}

	var poolItems []DiagItem
	for _, a := range sortedSet(arrays) {
		c := Check{Label: "Pool response time", Unit: "ms", Now: ptr(srpNow, a), Peak: ptr(srpPeak, a), Normal: ptr(srpNorm, a)}
		c.State = ratioCheck(c.Now, c.Normal, 3)
		poolItems = append(poolItems, DiagItem{Name: "SRP", Sub: arrayName(a), Link: objHref("pmax-srp", "array", a), Checks: []Check{c, writePendingCheck(ptr(wpNow, a), ptr(wpPeak, a))}})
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
		case "unsplit": // slow, but the switch gives no DAL: say slow, blame neither side
			ect.State, ect.Note = "warn", "slow, and the switch gives no DAL to say where"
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
			Fabric: f.Fabric, Link: flowLink(f.Switch, f.Initiator.WWPN), Checks: []Check{ect, dal, gap, io}})
	}
	sort.Slice(flowItems, func(i, j int) bool {
		return flowItems[i].Fabric+flowItems[i].Name < flowItems[j].Fabric+flowItems[j].Name
	})

	fiItems := fd.items()
	tpItems := tportItems(out.tports)
	out.fi = fd
	for _, it := range [][]DiagItem{fiItems, hostItems, arrItems, feItems, groupItems, poolItems, flowItems, tpItems} {
		for i := range it {
			it[i].Status = worst(it[i].Checks)
		}
	}
	// The VM's own latency is the symptom; the VM hop is only off when the
	// latency is added before the array (the gap) or the host checks are off.
	vmItem.Status = worst(vmItem.Checks[3:])
	if vmItem.Status == "nodata" && out.VM.WriteNow != nil {
		vmItem.Status = "ok"
	}
	// From the VM inward. Flows sit between the switch ports and the array:
	// they measure the whole exchange. Hops the VM's paths do not touch
	// (no PowerFlex device, no analytics) are left out.
	all := []DiagHop{
		{Key: "vm", Layer: "VM and ESXi host", Items: []DiagItem{vmItem}},
		{Key: "fi", Layer: "UCS fabric interconnect", Items: fiItems},
		{Key: "host-port", Layer: "Switch ports, host side", Items: hostItems},
		{Key: "array-port", Layer: "Switch ports, array side", Items: arrItems},
		{Key: "flows", Layer: "SAN Analytics flows", Items: flowItems},
		{Key: "fe", Layer: "PowerMax front end", Items: feItems},
		{Key: "tport", Layer: "Array target ports, per path", Items: tpItems},
		{Key: "group", Layer: "PowerMax storage group", Items: groupItems},
		{Key: "pool", Layer: "PowerMax pool (back end)", Items: poolItems},
	}
	all = pdeep.apply(out, all) // PowerMax: read hits, back end, drives, SRDF directors (diagnose_pmax_deep.go)
	if lh, ok := s.logHop(d, evalAt(ctx)); ok {
		all = append(all[:1], append([]DiagHop{lh}, all[1:]...)...)
	}
	pd.at = evalAt(ctx)
	all = append(all, pd.platformHops(out)...)
	esxRead := false // Aria per-LUN DAVG/KAVG (diagnose_esx.go)
	if eh := s.esxHop(ctx, d); eh != nil {
		all, esxRead = append(all, *eh), true
	}
	if h := s.mpHop(ctx, t, d); h != nil {
		all = append(all, *h)
	} else {
		out.NotCollected = append(out.NotCollected, "ESXi multipathing for the VM's LUNs (path policy, IOPS limit, SATP, path states, queue depth): not in the kuparashit export for this host.")
	}
	s.hostFabHops(ctx, t, d, out, &all) // per-HBA and per-LUN host numbers, RxWait, port-channel members, neighbour hosts (diagnose_hostfab.go)
	// VM configuration from vCenter: snapshots, disk IOPS limits, swapping, datastore space (diagnose_vmconf.go).
	all = append(all, vmc.hops(out, d.Name)...)
	for _, h := range all {
		if len(h.Items) > 0 {
			out.Hops = append(out.Hops, h)
		}
	}
	if len(flowItems) == 0 && len(hostItems)+len(arrItems) > 0 {
		out.NotCollected = append(out.NotCollected, "SAN Analytics flow times (ECT, DAL): none of the switches on this VM's paths reports flows for its HBAs.")
	}
	out.PathsDown = loggedOut + unzoned
	out.Flapping = flapNotes(flapWhat, pFlaps, pDowns)
	if loggedOut > 0 || unzoned > 0 {
		out.NotCollected = append(out.NotCollected, fmt.Sprintf("%d of the VM's HBA paths are not logged in, not zoned, or zoned to no port of the device's port group; they carry no I/O and are not in the switch rows.", loggedOut+unzoned))
	}
	out.NotCollected = append(out.NotCollected, fd.notCollected()...)
	if !esxRead {
		out.NotCollected = append(out.NotCollected,
			"ESXi device and kernel latency (DAVG, KAVG): Aria has none for this host's LUNs (host disk instance metrics are off in its policy), so the host is judged by the gap between the VM and the array, its queued I/O and the other VMs on the host.")
	}
	if len(groupItems) > 0 {
		out.NotCollected = append(out.NotCollected,
			"PowerMax per-LUN latency: the storage group stands in for its LUNs (the LUN page reads one LUN on demand). Write pending is per array, SRDF/S write time per RDF group.")
	}
	if len(fes) == 0 && len(arrayPorts) > 0 {
		out.NotCollected = append(out.NotCollected, "Which PowerMax front-end port each target WWPN is: Unisphere did not list the ports, so the front-end rows are missing.")
	}
	out.noAria = !s.present(t).Aria
	// Not read yet: its array steps are listed without numbers, or (topology
	// still coming in) its SAN devices are on no array step at all while the
	// site has arrays.
	sanDevs := d.DatastoreNAA != "" || len(d.RDMs) > 0
	out.ArrayUnread = arrayUnread(out) || sanDevs && !hopsRead(out, arrayHops...) && s.present(t).Storage()
	out.ArrayWhy = netappUnmatchedWhy(d, out)
	out.Verdict = diagVerdict(out)
	if s.diagTiming(ctx, out) { // which rose first: weigh again with it (diagnose_rank.go)
		out.Verdict = diagVerdict(out)
	}
	s.diagContention(ctx, t, out, groups, gNow, pd)
	s.diagCulprit(ctx, t, out, d) // who drives a load-driven cause, and when it began (diagnose_culprit.go)
	dellAfterCulprit(out)         // PowerFlex: one SDS line, the SDC's trigger (diagnose_dell_culprit.go)
	return out
}

// diagThin: a diagnosis built before its numbers were in (array not read, or
// no VM latency while Aria is set up) is kept for cacheThinTTL only.
func diagThin(d *Diagnosis) bool { return d.ArrayUnread || d.VM.WriteNow == nil && !d.noAria }

// diagVerdict picks the hop that explains the latency, in the order an engineer
// would rule things out: a limit set on purpose (host I/O limit), the array
// (PowerMax, then PowerFlex and ONTAP), the fabric, and finally the host when
// nothing on the SAN is off. Every cause has a stable code in Verdict.Case;
// docs/diagnosis.md lists them with the research behind each.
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
	// findSub returns the item and check with the highest value among those
	// in states, limited to items whose Sub starts with sub.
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
	find := func(k, label string, states ...string) (*DiagItem, *Check) { return findSub(k, label, "", states...) }
	v := Verdict{}
	var feLead *DiagItem // the director the headline names
	// set records every rule that fires as a candidate (diagnose_rank.go);
	// the first one is the fallback verdict, the order an engineer would rule
	// things out in. A key starting with "?" records only (a rule that used
	// to be skipped once an earlier one fired), so it never becomes the
	// fallback by itself.
	d.cands = d.cands[:0]
	set := func(key, code, title, detail string, next ...string) {
		quiet := strings.HasPrefix(key, "?")
		key = strings.TrimPrefix(key, "?")
		d.cands = append(d.cands, cand{key: key, code: code, title: title, detail: detail, next: next, order: len(d.cands)})
		if v.Layer != "" || quiet {
			return
		}
		v.State, v.Layer, v.Case, v.Title, v.Detail, v.Next = "cause", key, code, title, detail, next
	}
	vmNow := d.VM.WriteNow
	resp := "Write response" // the group check that matches how the VM is slow
	if d.VM.SlowRead {
		vmNow, resp = d.VM.ReadNow, "Read response"
	}
	if vmNow == nil {
		v.State, v.Title = "nodata", "No latency from Aria for this VM yet"
		v.Detail = "Without the VM's own latency SANset cannot say whether it is slow. The steps below still show the path."
		switch {
		case d.noAria:
			v.Title = "No Aria configured, so no latency for this VM"
			v.Detail = "SANset reads VM latency from Aria. Without it, it cannot say whether this VM is slow. The steps below still show the path."
		case d.vmQueryFailed:
			// Not Aria's fault: the stored latency could not be read.
			v.Title = "The metrics database did not answer"
			v.Detail = "SANset could not read this VM's latency in time, so it cannot say whether the VM is slow. Try again in a minute. The path below comes from the topology."
		case d.vmSeen && d.VM.IOPSNow != nil && *d.VM.IOPSNow < idleFloor:
			// Aria still sends the VM's IOPS (0): idle, not silent.
			v.Title = "This VM is idle (no I/O in the last 15 min)"
			v.Detail = "There is no latency to judge while it does no I/O. The path below shows what it would use."
		case d.vmSeen && d.ariaQuiet > 0:
			v.Title = "Aria has sent nothing for " + ageText(d.ariaQuiet.Seconds())
			v.Detail = "This VM had latency before; Aria stopped sending. SANset cannot say if it is slow now. The array and fabric steps below are live."
		case d.vmSeen:
			v.Title = "Aria has sent nothing for this VM for over 15 min"
			v.Detail = "This VM had latency before. SANset cannot say if it is slow now. The array and fabric steps below are live."
		}
	}
	slow := d.VM.Slow

	// 1. Host I/O limit: the array delays I/O on purpose.
	if it, c := find("group", "Time over its host I/O limit", "bad", "warn"); it != nil && slow {
		set("group", "pmax-io-limit", fmt.Sprintf("Storage group %s is held back by its host I/O limit", it.Name),
			fmt.Sprintf("It was over the limit %s of the last 15 minutes, so PowerMax queues its I/O on purpose. A setting, not a fault.", pctText(c.Now)),
			"Check the limit on the group in Unisphere against what the application needs now.",
			"See which VMs in the group drive the IOPS (LUN page).")
	}
	// 2. PowerMax. Response time is measured inside the array, so fabric delay
	// never shows in it: a slow group puts the cause in the array. A group
	// explains the VM when it is slow itself or carries half its latency.
	_, arraySlow := find("group", resp, "bad", "warn")
	if arraySlow != nil && arraySlow.State == "warn" && (vmNow == nil || *arraySlow.Now < 0.5**vmNow) {
		// A small share of the VM's latency, unless a bad array part explains it.
		if it, _ := find("fe", "Busy", "bad"); it == nil {
			if it, _ := find("pool", "Pool response", "bad"); it == nil {
				arraySlow = nil
			}
		}
	}
	if arraySlow != nil && slow {
		if it, c := findSub("fe", "Busy", "director", "bad"); it != nil {
			// Name the VM's own ports on that director: the path view may show
			// another target of the same HBA first.
			var own []string
			if h := hop("fe"); h != nil {
				for i := range h.Items {
					if onDirector(&h.Items[i], it) {
						own = append(own, h.Items[i].Name)
					}
				}
			}
			feLead = it
			via := ""
			if len(own) > 0 {
				via = " (this VM's paths use its port" + plural(len(own)) + " " + strings.Join(own, ", ") + ")"
			}
			detail := fmt.Sprintf("Director %s%s is %s busy (limit %.0f%%), so every group on its ports waits for it.", it.Name, via, pctText(c.Now), lim().DirBusyBad)
			if len(d.Neighbours) > 0 {
				n := d.Neighbours[0]
				detail += fmt.Sprintf(" %s on the same array is doing %s IOPS against %s normally: the likely load behind it.", n.Group, kNum(n.IOPS), kNum(n.Normal))
			}
			set("fe", "pmax-fe-director", fmt.Sprintf("The array's front end is saturated: director %s at %s", it.Name, pctText(c.Now)), detail,
				"Find what changed in the busy group (backup, batch job, a new workload).",
				"Spread the busy group over more directors, or move it off this one.")
		}
		targetPortVerdict(d, "powermax", set)
		if it, c := findSub("fe", "Busy", "front-end port", "bad"); it != nil {
			set("fe", "pmax-fe-port", fmt.Sprintf("Front-end port %s is %s busy", it.Name, pctText(c.Now)),
				"One array port on this VM's paths is past its limit while its director is not, so I/O queues on that port.",
				"Check the ESXi path policy is round robin over every path; one busy port often means paths are not balanced.",
				"Spread the busy groups over more front-end ports.")
		}
		pmaxDeepFront(d, set)                       // director queues full, CPU not busy
		pmaxDeepBack(d, resp, arraySlow, find, set) // back-end directors, compression, drives: before the pool
		// SRP past 95%: writes wait for space (diagnose_arrays.go).
		pmaxSRPFullVerdict(d, resp, arraySlow, find, set)
		if it, c := find("pool", "Pool response", "bad"); it != nil {
			set("pool", "pmax-pool", fmt.Sprintf("The array's back end is slow: pool response time %s", msText(c.Now)),
				poolSlowText(it.Sub, c.Normal),
				"Check the array in Unisphere: drive or engine faults, rebuilds, write pending near its limit, compression or replication load.")
		}
		pmaxDeepWrite(d, resp, arraySlow, find, set) // write-pending limit hits, group write pending, SRDF directors
		pmaxWriteVerdict(d, resp, arraySlow, find, set)
		pmaxDeepGroup(d, resp, arraySlow, vmNow, find, set) // SRDF/A pacing, XCOPY, read misses, hot device
		if it, c := find("group", resp, "bad", "warn"); it != nil && c == arraySlow {
			if io := it.Checks[1]; io.State == "warn" {
				set("group", "pmax-group-load", fmt.Sprintf("Storage group %s is slow because its own workload grew", it.Name),
					fmt.Sprintf("%s %s%s, with IOPS %s. %s", resp, msText(c.Now), againstNorm(c.Normal), io.Note, othersOK(d)),
					"Find which VMs drive the extra IOPS (LUN page).",
					"Check whether it is a scheduled job (the heatmap shows if it repeats).")
			} else if _, g := find("vm", "VM minus array", "bad"); g != nil && g.Now != nil && c.Now != nil && *g.Now > *c.Now && vmNow != nil {
				// The group is slow, but more of the VM's time is added above the
				// array (guest, ESXi queue, fabric): name both, the host side first.
				set("vm", "host-over-group", fmt.Sprintf("Most of the delay is before the array (%s); storage group %s is slow too (%s)", msText(g.Now), it.Name, msText(c.Now)),
					fmt.Sprintf("The VM sees %s and its storage group answers in %s%s, so about %s is added in the guest, the ESXi queue or the fabric. Fixing the group alone would leave most of the delay.", msText(vmNow), msText(c.Now), againstNorm(c.Normal), msText(g.Now)),
					"Check the VM and its ESXi host first: the guest's own queue, CPU ready, the host's HBAs and queues.",
					"Tell the storage team the storage group name too: "+slowerThanNormal(c.Normal)+".")
			} else {
				title := fmt.Sprintf("Storage group %s is slow, and nothing else on the path is", it.Name)
				if fe, _ := hopBad(d, "fe"); fe != nil {
					title = fmt.Sprintf("Storage group %s is slow", it.Name)
				} else if pool, _ := hopBad(d, "pool"); pool != nil {
					title = fmt.Sprintf("Storage group %s is slow", it.Name)
				}
				set("group", "pmax-group", title,
					fmt.Sprintf("%s %s%s, with normal IOPS. %s", resp, msText(c.Now), againstNorm(c.Normal), othersOK(d))+largeIOText(findCheck(it, "I/O size")),
					"Check the group in Unisphere: snapshots (SnapVX), compression, devices added lately.",
					"Open the LUN page for the busiest LUNs: one hot LUN can slow a group.")
			}
		}
	}
	// 3. PowerFlex and ONTAP.
	targetPortVerdict(d, "netapp", set)
	platformVerdict(d, find, set)

	// 4. Fabric: credit loss, then slow drain or over-utilisation, then bit errors.
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "Credit loss", "bad"); it != nil && slow {
			set(side, "fab-credit-loss", fmt.Sprintf("Buffer credits are being lost on %s", it.Name),
				fmt.Sprintf("%s credit-loss recoveries in 24 hours on the port %s: the link stalls for about a second each time, and frames wait in the switch port until it recovers.", num(c.Now), it.Sub),
				"Check the port's optic and cable (CRC, link failures) and the attached device's firmware.",
				"Look for slow drain on the same port: TxWait and credits at zero.")
		}
	}
	// 4a. The UCS fabric interconnect between the HBAs and the switch (diagnose_fi.go).
	fiVerdict(d.fi, slow, find, set)
	for _, side := range []string{"host-port", "array-port"} {
		it, c := find(side, "TxWait", "bad", "warn")
		if it == nil || !slow {
			continue
		}
		if u := findCheck(it, "Utilisation"); u != nil && busyLink(*u) {
			set(side, "fab-overload", fmt.Sprintf("Busy link: %s is %s busy and frames queue for credits", it.Name, pctText(u.Now)),
				fmt.Sprintf("The link %s is close to full, so frames wait in the switch port %s of the time. Over-utilisation, not a slow device.", it.Sub, pctText(c.Now)),
				"Spread the load: more links (FI port-channel members, or ISLs where the path has them) or array ports, or move busy hosts to other ports.",
				"Check a faster link (32G) is negotiated at both ends.")
			continue
		}
		if side == "host-port" {
			set(side, "fab-slow-drain-host", fmt.Sprintf("Slow drain on %s: frames wait for credits %s of the time", it.Name, pctText(c.Now)),
				"Frames wait in the switch port toward the FI: it has data to send, but the FI uplink and the HBAs behind it return credits slowly. The array answers normally; the time is lost between the switch and the host."+fpinEvidence(it),
				"Compare TxWait on the other FI uplinks: one port alone points at that link, all of them at the hosts behind the FI.",
				"Check the HBA driver and firmware on the hosts behind it; a host reading far more than its link can take causes slow drain too.")
		} else {
			set(side, "fab-slow-drain-array", fmt.Sprintf("Slow drain on %s, the port facing the array: frames wait %s of the time", it.Name, pctText(c.Now)),
				"Frames wait in the switch port toward the array: the array port returns credits slowly, so frames to it queue in the switch. The array's own response time does not show this.",
				"Compare TxWait on the array's other ports.",
				"Check the array port's optic and busy %, and the array's FC port errors.")
		}
	}
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "CRC errors", "bad"); it != nil && slow {
			set(side, "fab-crc", fmt.Sprintf("Bit errors on %s: %s CRC errors in 24 hours", it.Name, num(c.Now)),
				"Corrupt frames are dropped on that link and the host retries the I/O after a timeout, so some I/Os take seconds.",
				"Replace or reseat the optic and cable on that port (and on the device end).",
				"Check the port's Rx power level against its limits.")
		}
	}
	// Host and fabric depth: RxWait toward the FI, an uneven FI port-channel, a
	// neighbour host on the array port; before fab-between, which they explain (diagnose_hostfab.go).
	hostFabFabricVerdict(d, slow, find, set)
	fabLinkVerdict(d, slow, find, set) // DIRL, FEC, link resets (diagnose_linkfab.go)
	fabPathVerdict(d, slow, find, set) // timeout discards, aborts per path, write data delay (diagnose_fabpath.go)
	// Flows: time lost between host and array that no port counter explains.
	if it, c := find("flows", "Between host and array", "bad"); it != nil && slow {
		// The wording follows the fabric: ISLs only where the path crosses one (betweenText).
		bt, bn := betweenText(d)
		set("flows", "fab-between", fmt.Sprintf("%s lost between the host and the array", msText(c.Now)),
			fmt.Sprintf("SAN Analytics (%s) measures the exchange taking much longer than the array's share, %s", strings.TrimPrefix(it.Sub, "seen on "), bt),
			bn...)
	}
	// Flows: the array is slow for this VM's devices though the group average
	// is not. PowerMax only: a NetApp or PowerFlex VM's LUNs are measured one
	// by one (na-lun, pf-volume), so "the storage group looks normal" and
	// "check Unisphere" would send the wrong team.
	if arraySlow == nil && hopListed(d, "group") {
		if it, c := find("flows", "Of which in the array", "bad"); it != nil && slow {
			set("flows", "pmax-few-devices", "The array is slow for this VM's LUNs, though its storage group looks normal",
				fmt.Sprintf("SAN Analytics (%s) measures %s in the array for this VM's flow: one or a few LUNs are slow.", strings.TrimPrefix(it.Sub, "seen on "), msText(c.Now)),
				"Open the LUN page for the VM's LUNs and read the per-LUN latency.",
				"Check those LUNs in Unisphere: a hot LUN, replication or a snapshot on it.")
		}
	}
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "Utilisation", "bad"); it != nil && slow {
			set(side, "fab-overload", fmt.Sprintf("%s is near line rate (%s)", it.Name, pctText(c.Now)),
				"The link is close to full; frames queue behind other traffic.",
				"Spread the load or add a link.")
		}
	}
	// 4b. ESXi log (syslog): paths dying, the array answering QUEUE FULL.
	logVerdict(find, slow, set)

	// 5. Host or guest: the VM is slow and the SAN is not.
	if slow {
		// An IOPS limit on one of its virtual disks (vCenter): ESXi holds the
		// I/O over the limit back on purpose, the SAN answers fast.
		if _, c := find("vm", "Virtual disk IOPS limit", "bad"); c != nil {
			set("vm", "vm-iops-limit", "An IOPS limit on the VM's virtual disk holds it back: "+c.Note,
				"vCenter caps one of its virtual disks (Limit - IOPs). ESXi holds every I/O over the limit back in its own scheduler, so the VM waits while the array and the fabric answer fast and sit nearly idle.",
				"In vCenter: VM > Edit Settings > the disk > Limit - IOPs: raise it or set it to Unlimited (or check the storage policy that sets it).",
				"Ask who set it and why (Events: Reconfigure VM).")
		}
		// Queue depth too small, one LUN of several, one HBA of several: before
		// the general KAVG/DAVG causes they make precise (diagnose_hostfab.go).
		hostFabHostVerdict(vmNow, find, set)
		esxVerdict(find, set, vmNow) // ESXi DAVG/KAVG from Aria, where read (diagnose_esx.go)
		// The host sends the VM's I/O down one path (MRU or FIXED) on an
		// array that wants Round Robin (docs/multipath.md).
		if it, c := find("host-mp", "Path policy", "bad"); it != nil {
			set("host-mp", "host-psp-not-rr", fmt.Sprintf("The host uses one path for LUN %s: %s, not Round Robin", tail(it.Name, 10), strings.SplitN(c.Note, ":", 2)[0]),
				fmt.Sprintf("ESXi sends all of this %s's I/O down a single path, so that path, its HBA and its array port queue while the others idle. The array and the fabric answer normally; the VM sees %s.", it.Sub, msText(vmNow)),
				"Set the device to Round Robin: esxcli storage nmp device set -d "+it.Name+" --psp VMW_PSP_RR (PowerMax: also -O iops=1, Dell KB 000207080).",
				"Fix the SATP claim rule so new LUNs get Round Robin, then check every host of the cluster (Health checks, ESXi multipathing).")
		}
		vmConfVerdict(d, vmNow, find, set) // snapshots, disk IOPS limit, swapping, full datastore (diagnose_vmconf.go)
		// Its array not measured yet (cold start, Unisphere late or down): "the SAN is not" would be a
		// guess, and "the host" sends the wrong team. The not-measured verdict below says so instead.
		arrayRead := hopsRead(d, arrayHops...)
		if _, c := find("vm", "Other VMs on this host", "bad"); c != nil && arrayRead {
			title, detail := "Many VMs on this host are slow, and the SAN is not",
				fmt.Sprintf("%s, while the switch ports and the array answer normally. The host itself adds the delay: in its queues, HBA driver or HBAs, before the I/O reaches the SAN.", c.Note)
			if h := badHop(d); h != nil { // never "the SAN is not" while a step is bad
				title = "Many VMs on this host are slow"
				detail = fmt.Sprintf("%s. %s is off too (%s), but carries little of the VM's latency: most of it is added in the host.", c.Note, h.Layer, hopWhy(h, nil))
			}
			if _, pc := find("vm", "This host against other hosts", "bad"); pc != nil {
				detail += " Other hosts on the same storage are fine: " + pc.Note + "."
			}
			set("vm", "host-wide", title, detail,
				"In esxtop on the host, compare KAVG and QAVG (queued in ESXi) with DAVG (device): high KAVG points at the host's queues.",
				"Check the HBA driver and firmware, the HBA queue depth and the host's vmkernel log for path or SCSI errors.")
		}
		// The host stands out from its peers on the same storage, though too
		// few of its VMs are slow to say "many" (docs/outliers.md).
		if _, c := find("vm", "This host against other hosts", "bad"); c != nil {
			set("vm", "host-peer-outlier", "This host is far slower than the other hosts on the same storage",
				strings.ToUpper(c.Note[:1])+c.Note[1:]+", while the array serves the other hosts normally: the host, its HBAs or its paths to that array.",
				"Compare this host's HBAs, driver and firmware with a healthy host of the same cluster.",
				"Check its switch ports (TxWait, errors) and its zoning to the array's ports: one path down or a wrong port group.")
		}
		if _, c := find("vm", "Outstanding I/O", "bad", "warn"); c != nil && arrayRead {
			set("vm", "host-queue", fmt.Sprintf("The VM queues more I/O than its disks can take: %s in flight", num(c.Now)),
				"Its virtual disks' queues are full, so I/O waits in ESXi's virtual-disk queue, before the HBA. The array and fabric answer normally.",
				"Spread the busiest virtual disks over more PVSCSI controllers, or raise the PVSCSI queue depth in the guest.",
				"Check the device queue depth (DQLEN) and Disk.SchedNumReqOutstanding on the host.")
		}
		if _, c := find("vm", "CPU ready", "bad", "warn"); c != nil {
			set("vm", "host-cpu", fmt.Sprintf("The VM waits for CPU: %s ready time", pctText(c.Now)),
				"It waits for a physical CPU before it can issue or finish I/O, so storage looks slow from inside while the SAN is fine: the time is in the host's CPU scheduler, not on the I/O path.",
				"Move it, or other busy VMs, off this host (DRS), or reduce its vCPUs if it has more than it uses.",
				"Check the host's CPU and any CPU limit on the VM or its resource pool.")
		}
		switch {
		case v.Layer != "":
		case !hopsRead(d, arrayHops...):
			// No array reports for its LUNs (not configured, or not polled): "not on the SAN" would be a guess.
			v.State, v.Title = "nodata", "The VM is slow, but SANset reads no array for its LUNs"
			if arrayUnread(d) { // the array is known, its numbers are not in yet
				v.Title = "The VM is slow, but its array's latency is not measured yet"
			}
			v.Detail = fmt.Sprintf("The VM sees %s. Without the array's latency SANset cannot tell the SAN from the host.", msText(vmNow))
			if _, c := find("vm", "Other VMs on this host", "bad"); c != nil && c.Note != "" {
				v.Detail += " " + strings.ToUpper(c.Note[:1]) + c.Note[1:] + ": the host, or the storage they share."
			}
			v.Next = []string{"Read the latency of this VM's LUNs on the array itself.", "In esxtop, read DAVG (device) against KAVG (host) for this VM's LUNs."}
		case !hopsRead(d, "host-port", "array-port"):
			set("vm", "host-guest", "The delay is most likely in the host or the guest",
				fmt.Sprintf("The VM sees %s, but the array answers in %s. Its switch ports are not read (no MDS switch for its paths).", msText(vmNow), msText(arrayRT(d))),
				"In esxtop, read DAVG/KAVG for this VM's LUNs.",
				"Inside the guest: its own disk queue, one busy disk, antivirus or a filter driver.")
		default:
			set("vm", "host-guest", "The delay is in the host or the guest, not on the SAN",
				fmt.Sprintf("The VM sees %s, but the array answers in %s and every port on its paths is within limits.", msText(vmNow), msText(arrayRT(d))),
				"In esxtop, read DAVG/KAVG for this VM's LUNs.",
				"Inside the guest: its own disk queue, one busy disk, antivirus or a filter driver.")
		}
	}
	// Every candidate weighed: share of the latency, cause or side effect,
	// timing, confidence. The top may differ from the first rule that fired.
	rankVerdict(d, &v, vmNow)
	if v.Layer == "" && v.State == "" {
		v.State, v.Title = "clean", "Not slow now"
		v.Detail = fmt.Sprintf("Write %s (%s), read %s (%s).", msText(d.VM.WriteNow), normText(d.VM.WriteNormal), msText(d.VM.ReadNow), normText(d.VM.ReadNormal))
		if d.VM.WritePeak != nil && d.VM.WriteNormal != nil && *d.VM.WritePeak >= lim().SlowMs && *d.VM.WritePeak >= lim().SlowRatio**d.VM.WriteNormal {
			v.Detail += fmt.Sprintf(" It peaked at %s in the last 24 hours: the numbers under each step show the peaks.", msText(d.VM.WritePeak))
		}
	}
	if d.PathsDown > 0 && !pathsDownExplained(v.Case) {
		v.Also = append(v.Also, pathsDownLine(d.PathsDown, v.State == "cause"))
	}
	v.Also = append(v.Also, d.Flapping...)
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
		if !has || st == "ok" && h.Key == "host-mp" && mpNotRead(h.Items) != "" {
			st = "nodata" // a part not read is no pass: no green tick
		}
		if h.Key == v.Layer {
			st = "cause"
		}
		h.Status = st
		var lead *DiagItem
		if h.Key == "fe" && v.Case == "pmax-fe-director" {
			lead = feLead
		}
		h.Why = hopWhy(h, lead)
		// Flows that point the same way as the verdict back it up rather than add a second problem.
		if h.Key == "flows" && st == "suspect" && v.Layer != "" {
			fabricSide := v.Layer == "host-port" || v.Layer == "array-port" || v.Layer == "fi"
			arraySide := v.Layer == "fe" || v.Layer == "group" || v.Layer == "pool" || slices.Contains(arrayHops, v.Layer)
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
	pmaxDeepAfter(d, &v) // the host I/O limit's delay, SRDF/A lag
	explainVerdict(d, &v)
	// The Dell culprit's evidence line, the SDS network's place (diagnose_dell_culprit.go).
	dellAfterExplain(d, &v)
	naAfterExplain(d, &v) // NetApp: effects and below-limit findings marked (diagnose_platforms.go)
	finishRigor(d, &v)    // where each hypothesis sits, what was ruled out, what is missing
	return v
}

// flapNotes names the ports among what that flap (more than flapChanges
// up/down changes in the last hour), sorted.
func flapNotes(what map[portKey]string, flaps, downs map[string]float64) []string {
	var out []string
	for k, w := range what {
		id := k.sw + "/" + k.port
		if flaps[id] > flapChanges {
			out = append(out, fmt.Sprintf("%s on %s %s is flapping: down %d of last %d polls; I/O fails over each time", w, k.sw, k.port, int(downs[id]), flapPolls))
		}
	}
	sort.Strings(out)
	return out
}

// badHop is the first SAN step (not the VM itself) with a bad check.
func badHop(d *Diagnosis) *DiagHop {
	for i := range d.Hops {
		if d.Hops[i].Key == "vm" {
			continue
		}
		for _, it := range d.Hops[i].Items {
			if it.Status == "bad" || worst(it.Checks) == "bad" {
				return &d.Hops[i]
			}
		}
	}
	return nil
}

func findCheck(it *DiagItem, label string) *Check {
	for i := range it.Checks {
		if strings.HasPrefix(it.Checks[i].Label, label) {
			return &it.Checks[i]
		}
	}
	return nil
}

// onDirector says whether item is a front-end port of director dir (same
// array: port names repeat across arrays).
func onDirector(item, dir *DiagItem) bool {
	_, arr, _ := strings.Cut(item.Sub, "PowerMax ")
	_, darr, _ := strings.Cut(dir.Sub, "PowerMax ")
	return strings.HasPrefix(item.Sub, "front-end port") && strings.HasPrefix(item.Name, dir.Name+":") && arr == darr
}

// hopWhy is the one line shown next to a step: what was checked when it is
// fine, the worst finding (and how many more) when it is not. lead, when
// set, is the director the verdict names: its own ports, then itself, come
// first, so the step and the headline name the same place.
func hopWhy(h *DiagHop, lead *DiagItem) string {
	if h.Key == "flows" && len(h.Items) > 0 {
		var arr, fab int
		for _, it := range h.Items {
			switch {
			case it.Checks[2].State == "bad":
				fab++
			case it.Checks[1].State == "bad":
				arr++
			}
		}
		switch {
		case fab > 0:
			return fmt.Sprintf("%d of %d flows lose time between host and array", fab, len(h.Items))
		case arr > 0:
			return fmt.Sprintf("%d of %d flows spend it in the array", arr, len(h.Items))
		}
		return fmt.Sprintf("%d flows, completion times normal", len(h.Items))
	}
	if h.Status == "nodata" && h.Key == "host-mp" {
		return mpNotRead(h.Items)
	}
	if h.Status == "nodata" {
		return "no samples yet"
	}
	type finding struct {
		text string
		bad  bool
		lead int // 0: a port of the lead director, 1: the director, 2: the rest
		ord  int
		v    float64
	}
	var off []finding
	for i := range h.Items {
		it := &h.Items[i]
		rank := 2
		if lead != nil {
			if onDirector(it, lead) {
				rank = 0
			} else if it.Name == lead.Name && it.Sub == lead.Sub {
				rank = 1
			}
		}
		for ci, c := range it.Checks {
			if h.Key == "vm" && (c.Label == "Write latency" || c.Label == "Read latency") {
				continue // the symptom, not a finding
			}
			if c.State == "bad" || c.State == "warn" {
				text := it.Name + ": " + strings.TrimLeft(shortLabel(c.Label)+" "+valText(c.Now, c.Unit), " ")
				if c.Unit == "text" { // a text check's value is its note ("MRU", "2 active, 2 dead"), never "unknown"
					text = it.Name + ": " + shortLabel(c.Label) + " " + textValue(c)
				}
				if h.Key == "vm" {
					text = shortLabel(c.Label) + " " + valText(c.Now, c.Unit)
					if strings.HasPrefix(c.Label, "Other VMs") {
						text = c.Note
					}
				}
				f := finding{text: text, bad: c.State == "bad", lead: rank, ord: ci}
				if c.Now != nil {
					f.v = *c.Now
				}
				off = append(off, f)
			}
		}
	}
	sort.SliceStable(off, func(i, j int) bool {
		if off[i].lead != off[j].lead {
			return off[i].lead < off[j].lead
		}
		if off[i].bad != off[j].bad {
			return off[i].bad
		}
		if off[i].ord != off[j].ord {
			return off[i].ord < off[j].ord
		}
		return off[i].v > off[j].v
	})
	if len(off) == 0 {
		if h.Key == "vm" && len(h.Items) == 1 {
			if cs := h.Items[0].Checks; cs[0].Now != nil && cs[3].Now != nil {
				return fmt.Sprintf("%s added before the array", msText(cs[3].Now))
			}
		}
		n := len(h.Items)
		if h.Key == "host-mp" { // multipathing read from the export: what is missing is said, not passed
			if txt := mpNotRead(h.Items); txt != "" {
				return txt
			}
		}
		if n == 1 {
			return "within limits"
		}
		return fmt.Sprintf("%d checked, all within limits", n)
	}
	s := off[0].text
	if len(off) > 1 {
		s += fmt.Sprintf(" (+%d more)", len(off)-1)
	}
	return s
}

// shortLabel drops the explanation in brackets and the window from a check label.
func shortLabel(l string) string {
	if l == "Time spent here" {
		return ""
	}
	if i := strings.Index(l, " ("); i > 0 {
		l = l[:i]
	}
	return strings.TrimSuffix(strings.TrimSuffix(l, ", 24 h"), ", last 15 min")
}

func isSlow(now, norm *float64) bool {
	return now != nil && slowRule(*now, deref(norm), norm != nil)
}

func deref(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func latCheck(now, norm *float64) string {
	switch {
	case now == nil:
		return "nodata"
	case isSlow(now, norm):
		return "bad"
	case norm != nil && *norm > 0 && *now >= lim().SlowRatio**norm && *now >= 1:
		return "warn"
	}
	return "ok"
}

// noNormalWarnMs: a storage object (group, volume, LUN) with no 4-week normal
// yet (the first weeks after install) is off normal from this latency. Arrays
// answer in about a millisecond; without it a rebuild or a slow group at 3-4
// ms went unnamed until the normals existed, and the VM was blamed on its host.
const noNormalWarnMs = 2

// storageLatCheck is latCheck for an array-side object: with no normal yet,
// from noNormalWarnMs is "warn" (off normal).
func storageLatCheck(now, norm *float64) string {
	st := latCheck(now, norm)
	if st == "ok" && norm == nil && *now >= noNormalWarnMs {
		return "warn"
	}
	return st
}

func ratioCheck(now, norm *float64, floor float64) string {
	switch {
	case now == nil:
		return "nodata"
	case norm != nil && *norm > 0 && *now >= lim().SlowRatio**norm && *now >= floor:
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

// othersOK is the line that clears the rest of a PowerMax path: the fabric only when its switch ports were read.
// A part that is over a limit is named instead of cleared (the pool's cache write pending at 87% with slow
// reads too was "Front end, pool and fabric are within limits").
func othersOK(d *Diagnosis) string {
	var ok, off []string
	for _, p := range []struct{ name, key string }{{"front end", "fe"}, {"pool", "pool"}} {
		if it, c := hopBad(d, p.key); it != nil {
			off = append(off, fmt.Sprintf("%s %s %s", it.Name, lowerFirst(c.Label), valText(c.Now, c.Unit)))
		} else {
			ok = append(ok, p.name)
		}
	}
	fabric := hopsRead(d, "host-port", "array-port")
	if fabric {
		ok = append(ok, "fabric")
	}
	var b strings.Builder
	switch len(ok) {
	case 0:
	case 1:
		b.WriteString(strings.ToUpper(ok[0][:1]) + ok[0][1:] + " is within limits")
	default:
		b.WriteString(strings.ToUpper(ok[0][:1]) + strings.Join(ok[:len(ok)-1], ", ")[1:] + " and " + ok[len(ok)-1] + " are within limits")
	}
	if !fabric {
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		b.WriteString("the switch ports are not read")
	}
	if len(off) > 0 {
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		b.WriteString("also over its limit: " + strings.Join(off, ", "))
	}
	return b.String() + "."
}

// hopBad is the first item of a hop with a check over its limit ("bad"), and that check.
func hopBad(d *Diagnosis, key string) (*DiagItem, *Check) {
	for i := range d.Hops {
		if d.Hops[i].Key != key {
			continue
		}
		for j := range d.Hops[i].Items {
			it := &d.Hops[i].Items[j]
			for k := range it.Checks {
				if it.Checks[k].State == "bad" {
					return it, &it.Checks[k]
				}
			}
		}
	}
	return nil, nil
}

// hopListed says whether the step key lists any item (the VM has that
// platform's objects on its path: "group" only for PowerMax LUNs).
func hopListed(d *Diagnosis, key string) bool {
	for _, h := range d.Hops {
		if h.Key == key && len(h.Items) > 0 {
			return true
		}
	}
	return false
}

// hopsRead says whether any check of the given hops has a number: a hop with
// none was not read (its source is not configured or did not answer).
// arrayHops are the steps that carry the array's latency for the VM's LUNs.
var arrayHops = []string{"group", "pf-volume", "na-lun"}

// netappUnmatchedWhy: the VM's reading-less array disks are NetApp LUNs that match no Harvest LUN.
func netappUnmatchedWhy(d *topology.VMDetail, out *Diagnosis) string {
	if hopsRead(out, arrayHops...) {
		return ""
	}
	n := 0
	for _, p := range d.Paths {
		if p.Platform == "netapp" && p.NetApp == nil {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return "Its NetApp LUN is not matched to a Harvest LUN (Harvest sends no LUN serial, or does not list it), so its latency cannot be measured."
}

// arrayUnread: the VM's LUNs are on known arrays (an array step is listed)
// but no array step has a reading yet.
func arrayUnread(d *Diagnosis) bool {
	listed := false
	for _, h := range d.Hops {
		if slices.Contains(arrayHops, h.Key) && len(h.Items) > 0 {
			listed = true
		}
	}
	return listed && !hopsRead(d, arrayHops...)
}

func hopsRead(d *Diagnosis, keys ...string) bool {
	for _, h := range d.Hops {
		if !slices.Contains(keys, h.Key) {
			continue
		}
		for _, it := range h.Items {
			for _, c := range it.Checks {
				if c.Now != nil {
					return true
				}
			}
		}
	}
	return false
}

func arrayRT(d *Diagnosis) *float64 {
	var w *float64
	for _, h := range d.Hops {
		if !slices.Contains(arrayHops, h.Key) { // PowerMax group, PowerFlex volume, NetApp LUN
			continue
		}
		for _, it := range h.Items {
			if len(it.Checks) == 0 {
				continue
			}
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

// slowerThanNormal is "it is slower than its normal", or "it is slow too"
// when there is no 4-week normal yet: no comparison is claimed then.
func slowerThanNormal(norm *float64) string {
	if norm == nil {
		return "it is slow too"
	}
	return "it is slower than its normal"
}

// poolSlowText is the PowerMax pool verdict's detail, against its normal
// only when it has one.
func poolSlowText(pool string, norm *float64) string {
	if norm == nil {
		return fmt.Sprintf("The whole pool on %s is slow (no 4-week normal yet), so every group on it suffers.", pool)
	}
	return fmt.Sprintf("The whole pool on %s is slower than its normal (%s), so every group on it suffers.", pool, msText(norm))
}

// againstNorm is " against 1.2 ms normally", or " (no 4-week normal yet)":
// in the first weeks after install a group or volume is slow on the
// absolute mark alone, with no normal to compare.
func againstNorm(v *float64) string {
	if v == nil {
		return " (no 4-week normal yet)"
	}
	return " against " + msText(v) + " normally"
}

// normText is "normally 1.2 ms", or "normal not known yet" when the object
// has too little history for a 4-week normal (BaselineMinAge).
func normText(v *float64) string {
	if v == nil {
		return "normal not known yet"
	}
	return "normally " + msText(v)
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

// normNote says how far a slow value is off its 4-week normal. A value is
// slow past the absolute mark alone while it has no normal yet (the first
// weeks after install), so norm may be nil or zero here.
func normNote(now, norm *float64) string {
	if now == nil {
		return ""
	}
	if norm == nil || *norm <= 0 {
		return "no 4-week normal yet"
	}
	return ratioText(*now / *norm) + " its 4-week normal"
}

// ratioText writes a ratio as the UI does: "×3.6" under 10, "×12" from 10.
func ratioText(r float64) string {
	if r < 9.95 {
		return fmt.Sprintf("×%.1f", r)
	}
	return fmt.Sprintf("×%.0f", r)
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
	case "count", "":
		return num(v)
	}
	if v == nil {
		return "unknown"
	}
	return fmt.Sprintf("%.0f %s", *v, unit)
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

// flowLink opens the SAN flows page on this HBA's flows on that switch (every
// verdict), not the whole estate's off-normal flows.
func flowLink(sw, wwpn string) string {
	v := url.Values{"show": {"all"}}
	if sw != "" {
		v.Set("switch", sw)
	}
	if wwpn != "" {
		v.Set("q", wwpn)
	}
	return "/flows?" + v.Encode()
}

// busyLink is the congestion page's rule (txWaitCause): TxWait on a link at
// or over the busy threshold is a busy link, not slow drain. The host page,
// the diagnosis and the port page then say the same thing about one port.
func busyLink(u Check) bool {
	return u.Now != nil && txWaitCause(*u.Now/100, lim().PortWarn/100) == "over-utilization"
}

// b2bZeroCheck is "B2B credits hit zero". On a busy, healthy link the credit
// count touches zero many times a minute and frames still flow, so the count
// alone is no fault: it is shown only when TxWait (time spent at zero) says
// the port is starved, and then carries TxWait's state.
func b2bZeroCheck(n *float64, txwState string) Check {
	c := Check{Label: "B2B credits hit zero, last 15 min", Unit: "count", State: "ok"}
	switch {
	case n == nil:
		c.State, c.Note = "nodata", "counter not reported by this NX-OS release; TxWait covers it"
	case (txwState == "warn" || txwState == "bad") && *n <= 0:
		// none counted in the window (the counter lags or reads per member):
		// TxWait carries the starvation, a 0 here is no second alarm
		c.Now, c.Note = n, "none counted in the window; TxWait shows the wait"
	case txwState == "warn" || txwState == "bad":
		c.Now, c.State, c.Note = n, txwState, "credits ran out and frames waited (TxWait): credit starvation"
	default:
		c.Note = "no credit starvation: TxWait is low"
	}
	return c
}

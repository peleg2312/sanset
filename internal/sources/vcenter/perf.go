package vcenter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/vmware/govmomi/fault"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// Real-time performance (interval 20 s): vCenter keeps about an hour of it
// and reads it from the hosts on request. Only the counters below, only for
// powered-on VMs and connected hosts, in big batches (VMs and hosts
// together, up to 250 entities and 4,000 metric ids a call), one call at a
// time. vpxd.stats.maxQueryMetrics limits queries vCenter answers from its
// database (historical intervals), not real-time ones; it is still read, and
// a batch vCenter refuses for its size drops the batch size to it at once
// (then halves). Every 5 minutes the collector asks from the end of the
// last complete 5-minute bucket to now and keeps, per bucket, the average
// and the worst 20-second sample.

// Counter names: group.name.rollup.
const (
	cDiskRL    = "virtualDisk.totalReadLatency.average"
	cDiskWL    = "virtualDisk.totalWriteLatency.average"
	cDiskRI    = "virtualDisk.numberReadAveraged.average"
	cDiskWI    = "virtualDisk.numberWriteAveraged.average"
	cDiskRK    = "virtualDisk.read.average"
	cDiskWK    = "virtualDisk.write.average"
	cDiskROIO  = "virtualDisk.readOIO.latest"
	cDiskWOIO  = "virtualDisk.writeOIO.latest"
	cCPUReady  = "cpu.ready.summation"
	cCPUUsage  = "cpu.usage.average"
	cMemActive = "mem.active.average"
	cMemCons   = "mem.consumed.average"
	cMemBall   = "mem.vmmemctl.average"
	cMemSwap   = "mem.swapped.average"
	cMemSwapIn = "mem.swapinRate.average" // KBps read back from the VM's swap file (host-vm-swap)
	cMemUsage  = "mem.usage.average"

	cHBARL    = "storageAdapter.totalReadLatency.average"
	cHBAWL    = "storageAdapter.totalWriteLatency.average"
	cHBARI    = "storageAdapter.numberReadAveraged.average"
	cHBAWI    = "storageAdapter.numberWriteAveraged.average"
	cHBARK    = "storageAdapter.read.average"
	cHBAWK    = "storageAdapter.write.average"
	cHBAOIO   = "storageAdapter.outstandingIOs.average"
	cHBAQueue = "storageAdapter.queueLatency.average"

	cLunDev   = "disk.deviceLatency.average"
	cLunKern  = "disk.kernelLatency.average"
	cLunQueue = "disk.queueLatency.average"
	cLunTotal = "disk.totalLatency.average"

	cPathRL = "storagePath.totalReadLatency.average"
	cPathWL = "storagePath.totalWriteLatency.average"
	cPathRI = "storagePath.numberReadAveraged.average"
	cPathWI = "storagePath.numberWriteAveraged.average"
)

var (
	vmDiskCounters = []string{cDiskRL, cDiskWL, cDiskRI, cDiskWI, cDiskRK, cDiskWK, cDiskROIO, cDiskWOIO}
	vmCounters     = []string{cCPUReady, cCPUUsage, cMemActive, cMemCons, cMemBall, cMemSwap, cMemSwapIn}
	// vmCycleCounters: the VM counters the 5-minute cycle stores: CPU ready
	// feeds the slow-VM causes, CPU usage the VM page's CPU chart (both on it).
	// Swapped, balloon and swap-in rate feed host-vm-swap (vmconf.go): three
	// more ids in the same QueryPerf, stored only for VMs that swap or balloon.
	// Active and consumed memory are read only by the live view (vmCounters).
	vmCycleCounters = []string{cCPUReady, cCPUUsage, cMemSwap, cMemBall, cMemSwapIn}
	// hbaCounters: what the API and the slow-VM causes read per vmhba.
	// outstandingIOs is not used anywhere, so it is not asked.
	hbaCounters  = []string{cHBARL, cHBAWL, cHBARI, cHBAWI, cHBARK, cHBAWK, cHBAQueue}
	lunCounters  = []string{cLunDev, cLunKern, cLunQueue, cLunTotal}
	hostCounters = []string{cCPUUsage, cMemUsage}
	pathCounters = []string{cPathRL, cPathWL, cPathRI, cPathWI}
	// AllCounters is every counter SANset may ask for.
	AllCounters = func() []string {
		var out []string
		for _, l := range [][]string{vmDiskCounters, vmCounters, hbaCounters, lunCounters, {cMemUsage}, pathCounters} {
			out = append(out, l...)
		}
		return out
	}()
)

// perfSetup is what is read once per vCenter: counter ids and the query limit.
type perfSetup struct {
	ids        map[string]int32 // counter name -> id
	names      map[int32]string
	missing    []string
	maxMetrics int  // metric ids per real-time query (SANset's own cap, or the config override)
	vpxdLimit  int  // vpxd.stats.maxQueryMetrics: the batch size after vCenter refuses one for its size
	limitRead  bool // read from vCenter (else the default)
	limitRaw   string
	fqdn       string // VirtualCenter.FQDN, "" when not read (only read when the URL is an IP)
}

// DefaultMaxQueryMetrics is used when vCenter's limit cannot be read.
const DefaultMaxQueryMetrics = 256

// unlimitedCap: vpxd.stats.maxQueryMetrics -1 (no limit) still gets SANset's own cap.
const unlimitedCap = 1024

// RealtimeMaxMetrics is SANset's own cap of metric ids per real-time
// QueryPerf (an "*" instance counts once), and RealtimeMaxEntities its cap
// of VMs and hosts per call: about 250 VMs (10 ids each) or 100 hosts a
// call, answers of 1-2 MB before gzip. Gilad 2026-12-12: the least struggle
// for vCenter, not the fewest calls. VMware's own guide for large-scale
// retrieval says neither one entity per call nor one giant call; telegraf's
// vSphere input asks 256 real-time objects a call, one call at a time, and
// notes 256 as vCenter 6.5+'s real-time object limit. So 250, one at a time
// (queryShape): vpxd never builds two answers at once, each stays small,
// and no vCenter refuses it for its size. 500 and 1,000 a call were tried
// the same day and left (fewer calls, bigger answers, above that limit). A vCenter that
// does not like big calls gets smaller ones on its own (runBatches): a call
// slower than SlowQuery halves the batch from the next cycle on; a call
// that fails or takes longer than QueryTimeout is split in two and asked
// again at once, and the batch stays halved for the process. vCenter does not apply
// vpxd.stats.maxQueryMetrics to real-time queries (KB 2107096: a limit on
// database queries; telegraf's vSphere input also leaves real-time queries
// out of it); should one refuse anyway, the batch size drops to that limit.
const (
	RealtimeMaxMetrics  = 4000
	RealtimeMaxEntities = 250
)

// QueryTimeout bounds one real-time QueryPerf of several entities: past it
// the call is dropped and its batch split (runBatches).
const QueryTimeout = 60 * time.Second

// SlowQuery: a real-time QueryPerf that takes longer than this halves the
// metric ids per call from the next cycle on (and again if still slow).
const SlowQuery = 10 * time.Second

// readSetup reads the counter ids and vpxd.stats.maxQueryMetrics (and
// VirtualCenter.FQDN when needFQDN: the source's URL is an IP).
func readSetup(ctx context.Context, v *vim25.Client, needFQDN bool) (*perfSetup, error) {
	sc := v.ServiceContent
	if sc.PerfManager == nil {
		return nil, fmt.Errorf("vCenter has no performance manager")
	}
	var pm mo.PerformanceManager
	if err := retrieveOne(ctx, v, *sc.PerfManager, []string{"perfCounter"}, &pm); err != nil {
		return nil, fmt.Errorf("performance counters: %w", err)
	}
	ps := &perfSetup{ids: map[string]int32{}, names: map[int32]string{}, maxMetrics: RealtimeMaxMetrics, vpxdLimit: DefaultMaxQueryMetrics}
	for _, c := range pm.PerfCounter {
		if c.GroupInfo == nil || c.NameInfo == nil {
			continue
		}
		n := c.GroupInfo.GetElementDescription().Key + "." + c.NameInfo.GetElementDescription().Key + "." + string(c.RollupType)
		ps.ids[n] = c.Key
		ps.names[c.Key] = n
	}
	for _, n := range AllCounters {
		if _, ok := ps.ids[n]; !ok && !contains(ps.missing, n) {
			ps.missing = append(ps.missing, n)
		}
	}
	if sc.Setting != nil {
		res, err := methods.QueryOptions(ctx, v, &types.QueryOptions{This: *sc.Setting, Name: "config.vpxd.stats.maxQueryMetrics"})
		if err == nil {
			for _, o := range res.Returnval {
				ov := o.GetOptionValue()
				if ov == nil {
					continue
				}
				raw := fmt.Sprint(ov.Value)
				ps.limitRaw = raw
				if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
					ps.limitRead = true
					switch {
					case n < 0:
						ps.vpxdLimit = unlimitedCap
					case n > 0:
						ps.vpxdLimit = n
					}
				}
			}
		} else {
			ps.limitRaw = "not set (" + shortFault(err) + ")"
		}
		if !needFQDN {
			return ps, nil
		}
		if res, err := methods.QueryOptions(ctx, v, &types.QueryOptions{This: *sc.Setting, Name: "VirtualCenter.FQDN"}); err == nil {
			for _, o := range res.Returnval {
				if ov := o.GetOptionValue(); ov != nil {
					ps.fqdn = strings.ToLower(strings.TrimSpace(fmt.Sprint(ov.Value)))
				}
			}
		}
	}
	return ps, nil
}

func shortFault(err error) string {
	s := err.Error()
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

// retrieveOne reads properties of one object.
func retrieveOne(ctx context.Context, v *vim25.Client, ref types.ManagedObjectReference, props []string, dst any) error {
	req := types.RetrievePropertiesEx{This: v.ServiceContent.PropertyCollector, SpecSet: []types.PropertyFilterSpec{{
		ObjectSet: []types.ObjectSpec{{Obj: ref}},
		PropSet:   []types.PropertySpec{{Type: ref.Type, PathSet: props}},
	}}}
	res, err := methods.RetrievePropertiesEx(ctx, v, &req)
	if err != nil {
		return err
	}
	if res.Returnval == nil || len(res.Returnval.Objects) == 0 {
		return fmt.Errorf("%s: no answer", ref)
	}
	return mo.LoadObjectContent(res.Returnval.Objects, dst)
}

// series is one counter instance's samples.
type series struct {
	ts []time.Time
	v  []float64 // NaN where vCenter had none
	iv float64   // sample interval vCenter answered, seconds (0: not given, 20 assumed)
}

// entityData is one entity's answer: counter id + instance -> series.
type entityData map[metricKey]*series

type metricKey struct {
	counter  int32
	instance string
}

// querySpec is one entity with its metric ids.
type querySpec struct {
	entity types.ManagedObjectReference
	ids    []types.PerfMetricId
}

func metricIDs(ps *perfSetup, counters []string, instance string) []types.PerfMetricId {
	var out []types.PerfMetricId
	for _, c := range counters {
		if id, ok := ps.ids[c]; ok {
			out = append(out, types.PerfMetricId{CounterId: id, Instance: instance})
		}
	}
	return out
}

// batches cuts specs so that each query holds at most maxMetrics metric
// ids and maxEntities entities.
func batches(specs []querySpec, maxMetrics, maxEntities int) [][]querySpec {
	var out [][]querySpec
	var cur []querySpec
	n := 0
	for _, s := range specs {
		k := len(s.ids)
		if len(cur) > 0 && (n+k > maxMetrics || len(cur) >= maxEntities) {
			out = append(out, cur)
			cur, n = nil, 0
		}
		cur = append(cur, s)
		n += k
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// tooBig: vCenter refused a query for its size (querySpec.size above
// vpxd.stats.maxQueryMetrics).
func tooBig(err error) bool {
	if err == nil {
		return false
	}
	if fault.Is(err, &types.InvalidArgument{}) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "queryspec") || strings.Contains(s, "maxquerymetrics")
}

// splittable: a failed QueryPerf worth asking again in halves. Not when
// vCenter cannot be reached or the session is refused: halves fail the same.
func splittable(err error) bool {
	if IsNotAuthenticated(err) {
		return false
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return false
	}
	return true
}

// queryPerf asks one batch in CSV form (the smallest answer) and parses it.
func queryPerf(ctx context.Context, v *vim25.Client, batch []querySpec, start time.Time, maxSample int32) (map[string]entityData, error) {
	req := types.QueryPerf{This: *v.ServiceContent.PerfManager}
	for _, s := range batch {
		q := types.PerfQuerySpec{Entity: s.entity, MetricId: s.ids, IntervalId: 20, Format: string(types.PerfFormatCsv)}
		if !start.IsZero() {
			st := start
			q.StartTime = &st
		}
		if maxSample > 0 {
			q.MaxSample = maxSample
		}
		req.QuerySpec = append(req.QuerySpec, q)
	}
	res, err := methods.QueryPerf(ctx, v, &req)
	if err != nil {
		return nil, err
	}
	out := make(map[string]entityData, len(batch))
	for _, b := range res.Returnval {
		csv, ok := b.(*types.PerfEntityMetricCSV)
		if !ok {
			continue
		}
		ts := parseSampleInfo(csv.SampleInfoCSV)
		iv := sampleInterval(csv.SampleInfoCSV)
		d := entityData{}
		for _, s := range csv.Value {
			vals := strings.Split(s.Value, ",")
			sr := &series{iv: iv}
			for i, x := range vals {
				if i >= len(ts) {
					break
				}
				f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
				if err != nil || f < 0 {
					f = math.NaN()
				}
				sr.ts = append(sr.ts, ts[i])
				sr.v = append(sr.v, f)
			}
			d[metricKey{s.Id.CounterId, s.Id.Instance}] = sr
		}
		out[csv.Entity.Value] = d
	}
	return out, nil
}

// sampleInterval is the first field of the sample info: the interval in
// seconds vCenter answered (0 when it is not a number).
func sampleInterval(s string) float64 {
	f, _, _ := strings.Cut(s, ",")
	n, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// readyPct is CPU ready (a summation in ms over the sample interval) as a
// percent of the VM's vCPU time; the interval is the one vCenter answered
// (20 s real-time, 300 s on some builds), not an assumed one.
func (s *series) readyPct(t time.Time, cpus float64) float64 {
	iv := 20.0
	if s != nil && s.iv > 0 {
		iv = s.iv
	}
	return s.at(t) / (iv * 1000 * cpus) * 100
}

// parseSampleInfo reads "20,2026-12-10T10:00:20Z,20,2026-12-10T10:00:40Z".
func parseSampleInfo(s string) []time.Time {
	parts := strings.Split(s, ",")
	var out []time.Time
	for i := 1; i < len(parts); i += 2 {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(parts[i]))
		if err != nil {
			out = append(out, time.Time{})
			continue
		}
		out = append(out, t.UTC())
	}
	return out
}

// runBatches runs the batches with conc at once. A batch vCenter refuses
// as too big is split in two and asked again in the next round, and the
// limit is lowered for the rest of the client's life through *limit: to
// fallback (vCenter's own vpxd.stats.maxQueryMetrics) the first time, then
// by half.
func runBatches(ctx context.Context, c *Client, bs [][]querySpec, start time.Time, conc int, limit *int, fallback int, progress func()) (map[string]entityData, int, error) {
	out := map[string]entityData{}
	var mu sync.Mutex
	var firstErr error
	failed := 0
	// A vCenter that fails every call must not get more calls for it: at
	// most maxSplits failed batches a cycle are split and asked again.
	splits := 0
	const maxSplits = 8
	for len(bs) > 0 && ctx.Err() == nil {
		var again [][]querySpec
		sem := make(chan struct{}, max(conc, 1))
		var wg sync.WaitGroup
		for _, b := range bs {
			sem <- struct{}{}
			wg.Add(1)
			go func(b []querySpec) {
				defer func() { <-sem; wg.Done() }()
				var res map[string]entityData
				t0 := time.Now()
				err := c.Call(ctx, func(ctx context.Context, v *vim25.Client, _ int) (err error) {
					defer sched.CatchInto(&err)
					cctx := ctx
					if len(b) > 1 {
						var cancel context.CancelFunc
						cctx, cancel = context.WithTimeout(ctx, QueryTimeout)
						defer cancel()
					}
					res, err = queryPerf(cctx, v, b, start, 0)
					return err
				})
				took := time.Since(t0)
				mu.Lock()
				defer mu.Unlock()
				if err != nil && len(b) > 1 && ctx.Err() == nil && !tooBig(err) && splittable(err) && splits < maxSplits {
					splits++
					// Too slow or refused for another reason (a SOAP fault,
					// a 5xx, a cut answer): ask it again in two halves, and
					// keep the batch halved for the rest of the process.
					n := 0
					for _, s := range b {
						n += len(s.ids)
					}
					if n <= *limit {
						*limit = max(n/2, 1)
					}
					again = append(again, b[:len(b)/2], b[len(b)/2:])
					return
				}
				if err == nil && took > SlowQuery && len(b) > 1 {
					// vCenter answered, but slowly: smaller calls from the next
					// cycle on (this answer is kept).
					n := 0
					for _, s := range b {
						n += len(s.ids)
					}
					if n <= *limit {
						*limit = max(n/2, 1)
					}
				}
				if err != nil && tooBig(err) && len(b) > 1 {
					n := 0
					for _, s := range b {
						n += len(s.ids)
					}
					switch {
					case n > *limit:
						// built before the limit was lowered (batches at once): already handled
					case fallback > 0 && *limit > fallback && n > fallback:
						*limit = fallback
					default:
						*limit = max(n/2, 1)
					}
					again = append(again, b[:len(b)/2], b[len(b)/2:])
					return
				}
				if err != nil {
					failed++
					if firstErr == nil {
						firstErr = err
					}
				}
				for k, v := range res {
					out[k] = v
				}
				if progress != nil {
					progress()
				}
			}(b)
		}
		wg.Wait()
		bs = again
	}
	return out, failed, firstErr
}

// bucketEnd is the end of the 5-minute bucket a 20-s sample belongs to
// (a sample stamped 10:05:00 closes the 10:00-10:05 bucket).
func bucketEnd(t time.Time, step time.Duration) time.Time {
	b := t.Truncate(step)
	if b.Equal(t) {
		return b
	}
	return b.Add(step)
}

// agg is the average and the worst sample of one bucket.
type agg struct {
	sum, peak float64
	n         int
	last      time.Time
}

func (a *agg) add(v float64, t time.Time) {
	if math.IsNaN(v) {
		return
	}
	if a.n == 0 || v > a.peak {
		a.peak = v
	}
	a.sum += v
	a.n++
	if t.After(a.last) {
		a.last = t
	}
}

func (a agg) avg() float64 { return a.sum / float64(a.n) }

// sortedTimes lists the sample times of the series in d.
func sortedTimes(d entityData) []time.Time {
	seen := map[time.Time]bool{}
	var out []time.Time
	for _, s := range d {
		for _, t := range s.ts {
			if !t.IsZero() && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// at is a series' value at time t (NaN when none).
func (s *series) at(t time.Time) float64 {
	if s == nil {
		return math.NaN()
	}
	i := sort.Search(len(s.ts), func(i int) bool { return !s.ts[i].Before(t) })
	if i < len(s.ts) && s.ts[i].Equal(t) {
		return s.v[i]
	}
	return math.NaN()
}

// instances of counter id in d.
func instances(d entityData, id int32) []string {
	var out []string
	for k := range d {
		if k.counter == id && k.instance != "" {
			out = append(out, k.instance)
		}
	}
	sort.Strings(out)
	return out
}

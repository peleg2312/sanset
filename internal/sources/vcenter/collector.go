package vcenter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/atomicfile"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Step is the bucket every number is averaged over (the cycle interval).
const Step = 5 * time.Minute

// Retention is how far back vCenter keeps real-time samples (about an
// hour); a refill never asks further back than this.
const Retention = 55 * time.Minute

// Collector runs the 5-minute vCenter cycle. Not safe for concurrent
// cycles (the scheduler never overlaps them); live reads (live.go) may run
// next to a cycle.
type Collector struct {
	c  *Client
	iv inventory
	// Dir is the kuparashit folder; the export goes to Dir/vcenter/.
	Dir string
	// EventsDir is the inventory folder the topology build reads; the
	// events go to EventsDir/vcevents/ (events.go). "": Dir.
	EventsDir string
	// KupVCs returns kuparashit's own vCenters (not ones a vCenter source
	// wrote) with their host names, to name this vCenter the way the
	// topology already does. nil: the address's host name is the name.
	KupVCs func() map[string][]string
	// Fine: also return each VM's 20 s samples as they are (Result.Fine,
	// the 30-day 20 s store, docs/vcenter.md "20 s for 30 days").
	Fine bool

	setupMu sync.Mutex
	ps      *perfSetup
	limit   int

	mu      sync.Mutex
	inv     *Inventory
	invAt   time.Time // when inv was read (events: values older than an event are its old values)
	vc      string
	lastEnd time.Time
	refill  atomic.Pointer[time.Time]

	// exportSum: SHA-256 of the last export written (not the export
	// itself: 14 vCenters' exports held ~200 MB of heap for a comparison).
	exportSum []byte
	exportAt  time.Time
	exportVC  string
	missedVMs int
}

// NewCollector wraps a client.
func NewCollector(c *Client) *Collector {
	o := c.src.VCenter
	col := &Collector{c: c, iv: inventory{c: c, lightPage: lightPage, heavyPage: heavyPage, fullEvery: fullEvery}}
	if o.FullEvery.Duration > 0 {
		col.iv.fullEvery = o.FullEvery.Duration
	}
	return col
}

// RefillFrom asks the next cycle to pull again from t (gap checker).
func (col *Collector) RefillFrom(t time.Time) { metrics.AskRefill(&col.refill, t) }

// SeedLastEnd sets the newest stored bucket end on a fresh collector.
func (col *Collector) SeedLastEnd(t time.Time) {
	col.mu.Lock()
	defer col.mu.Unlock()
	if col.lastEnd.IsZero() && !t.IsZero() {
		col.lastEnd = t
	}
}

// Close logs out of vCenter.
func (col *Collector) Close(ctx context.Context) { col.c.Close(ctx) }

// Client is the collector's client (live reads share it).
func (col *Collector) Client() *Client { return col.c }

// VC is the vCenter name this source's objects carry ("" before the first inventory).
func (col *Collector) VC() string {
	col.mu.Lock()
	defer col.mu.Unlock()
	return col.vc
}

// Inventory is the last complete inventory (nil before the first).
func (col *Collector) Inventory() *Inventory {
	col.mu.Lock()
	defer col.mu.Unlock()
	return col.inv
}

// Result of one cycle.
type Result struct {
	Samples []metrics.Sample
	State   []metrics.Sample
	Pull    metrics.PullResult
	Commit  func()
	Newest  time.Time
	// ExportWritten: the inventory file changed (the topology rebuilds).
	ExportWritten bool
	// Events: new vCenter events saved this cycle (events.go).
	Events int
	// Fine: the VMs' 20 s samples of the same buckets (FineNames), for the
	// 20 s store only: never re-emitted, never in the main store.
	Fine []metrics.Sample
}

func (col *Collector) opt() config.VCenterOptions { return col.c.src.VCenter }

func (col *Collector) setup(ctx context.Context) (*perfSetup, error) {
	col.setupMu.Lock()
	defer col.setupMu.Unlock()
	if col.ps != nil {
		return col.ps, nil
	}
	var ps *perfSetup
	needFQDN := true
	if u, err := url.Parse(col.c.src.URL); err == nil && u.Hostname() != "" && net.ParseIP(u.Hostname()) == nil {
		needFQDN = false // the address is a name already: VirtualCenter.FQDN is not needed
	}
	err := col.c.Call(ctx, func(ctx context.Context, v *vim25.Client, _ int) error {
		var err error
		ps, err = readSetup(ctx, v, needFQDN)
		return err
	})
	if err != nil {
		return nil, err
	}
	if n := col.opt().MaxQueryMetrics; n > 0 {
		ps.maxMetrics = n
	}
	col.ps, col.limit = ps, ps.maxMetrics
	if len(ps.missing) > 0 {
		sources.Problem(config.TypeVCenter, col.c.src.Name, "counters_missing",
			"vCenter has no counter "+strings.Join(ps.missing, ", ")+": those numbers stay empty")
	}
	slog.Info("vcenter: performance setup", "instance", col.c.src.Name, "counters", len(ps.ids),
		"metrics_per_query", ps.maxMetrics, "vpxd_max_query_metrics", ps.limitRaw, "missing", len(ps.missing))
	return ps, nil
}

// Cycle reads the inventory changes and the last complete 5-minute buckets.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	s0 := col.c.Stats()
	t0 := time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeVCenter, Instance: src.Name}, Commit: func() {}}
	var newEnd time.Time
	var warns []string
	finish := func(err error) (Result, error) {
		s1 := col.c.Stats()
		r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes = time.Since(t0), s1.Calls-s0.Calls, s1.Bytes-s0.Bytes
		r.Pull.OK = err == nil
		col.mu.Lock()
		last := col.lastEnd
		col.mu.Unlock()
		if newEnd.After(last) {
			last = newEnd
		}
		if !last.IsZero() {
			r.Pull.Lag = now.Sub(last)
		}
		r.Pull.Warn = strings.Join(warns, "; ")
		r.Newest = newEnd
		ne := newEnd
		r.Commit = func() {
			col.mu.Lock()
			if ne.After(col.lastEnd) {
				col.lastEnd = ne
			}
			col.mu.Unlock()
		}
		return r, err
	}

	col.mu.Lock()
	prevInv, prevAt := col.inv, col.invAt // before this sync: the old values a reconfiguration replaced
	col.mu.Unlock()
	inv, changed, ierr := col.iv.Sync(ctx, now)
	if inv == nil {
		if ierr == nil {
			ierr = errors.New("inventory not complete yet")
		}
		return finish(fmt.Errorf("inventory: %w", ierr))
	}
	if ierr != nil {
		warns = append(warns, "inventory changes not read ("+ierr.Error()+"); the last inventory is used")
	}
	ps, serr := col.setup(ctx)
	vc := col.resolveVC(inv)
	col.mu.Lock()
	if inv != prevInv || col.invAt.IsZero() {
		col.invAt = now
	}
	col.inv, col.vc = inv, vc
	col.mu.Unlock()
	if changed || col.exportVC != vc || col.exportSum == nil {
		written, err := col.writeExport(inv, vc, now)
		if err != nil {
			warns = append(warns, "inventory file not written: "+err.Error())
		}
		r.ExportWritten = written
	}
	col.nameHosts(inv, vc)
	r.State = append(r.State, col.stateSamples(inv, vc, now)...)
	if col.eventsOn() {
		n, readTo, eerr := col.readEvents(ctx, now, vc, prevInv, prevAt, inv)
		r.Events = n
		if eerr != nil {
			warns = append(warns, "vCenter events not read ("+eerr.Error()+"); the next cycle asks again from the last end")
		}
		if !readTo.IsZero() {
			r.State = append(r.State, metrics.NewSample("sanset_vcenter_events_lag_seconds", now.Sub(readTo).Seconds(), now,
				metrics.L("source", config.TypeVCenter), metrics.L("instance", src.Name)))
		}
	}
	r.State = append(r.State, vmConfSamples(inv, vc, src.Name, now)...) // snapshots, disk IOPS limits, datastore space (vmconf.go)

	if serr != nil {
		return finish(fmt.Errorf("performance counters: %w", serr))
	}
	start := col.window(now)
	vmSpecs, hostSpecs, vmOf, hostOf := col.specs(inv, ps)
	// VMs and hosts in the same batches: one QueryPerf may mix entity kinds.
	all := append(append([]querySpec{}, vmSpecs...), hostSpecs...)
	if len(all) == 0 {
		return finish(nil)
	}
	conc, maxEnt := col.queryShape()
	col.setupMu.Lock()
	limit := col.limit
	col.setupMu.Unlock()
	bs := batches(all, limit, maxEnt)
	total, done := len(bs), 0
	var pmu sync.Mutex
	data, failed, qerr := runBatches(ctx, col.c, bs, start, conc, &limit, ps.vpxdLimit, func() {
		pmu.Lock()
		done++
		pmu.Unlock()
	})
	col.setupMu.Lock()
	col.limit = limit
	col.setupMu.Unlock()
	// Rule 4: objects asked and not answered are asked once more.
	var again []querySpec
	for _, s := range all {
		if _, ok := data[s.entity.Value]; !ok {
			again = append(again, s)
		}
	}
	if len(again) > 0 && ctx.Err() == nil && len(again) < len(all) {
		more, _, _ := runBatches(ctx, col.c, batches(again, limit, maxEnt), start, conc, &limit, ps.vpxdLimit, nil)
		for k, v := range more {
			data[k] = v
		}
	}
	r.Pull.Progress = 1
	if total > 0 {
		r.Pull.Progress = float64(total-failed) / float64(total)
	}
	newest := time.Time{}
	for _, d := range data {
		for _, s := range d {
			if n := len(s.ts); n > 0 && s.ts[n-1].After(newest) {
				newest = s.ts[n-1]
			}
		}
	}
	newEnd = newest.Truncate(Step)
	if !newEnd.After(start) {
		newEnd = time.Time{}
	}
	missing := 0
	for _, s := range vmSpecs {
		if _, ok := data[s.entity.Value]; !ok {
			missing++
		}
	}
	col.missedVMs = missing
	r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects", float64(missing), now,
		metrics.L("source", config.TypeVCenter), metrics.L("instance", src.Name)))
	if !newEnd.IsZero() {
		perDisk := src.VCenter.PerDisk != nil && *src.VCenter.PerDisk // off: the live view shows per disk
		vmNames, _ := inv.exportNames()
		for _, vm := range vmOf {
			vm.label = pick(vmNames, vm.MOID, vm.Name)
		}
		for id, d := range data {
			if vm := vmOf[id]; vm != nil {
				five, fine := vmSamples(d, ps, vm, vc, src.Name, start, newEnd, perDisk, col.Fine)
				r.Samples = append(r.Samples, five...)
				r.Fine = append(r.Fine, fine...)
			} else if h := hostOf[id]; h != nil {
				r.Samples = append(r.Samples, hostSamples(d, ps, h, vc, src.Name, start, newEnd)...)
			}
		}
	}
	r.Pull.Objects = len(data)
	if qerr != nil {
		if len(data) == 0 {
			return finish(qerr)
		}
		warns = append(warns, fmt.Sprintf("%d of %d performance queries failed: %v", failed, total, qerr))
	}
	if missing > 0 {
		warns = append(warns, fmt.Sprintf("%d powered-on VMs had no numbers", missing))
	}
	return finish(nil)
}

// queryShape: QueryPerf calls at once (default 1: never two SANset
// queries in vCenter at the same moment) and entities per call (default
// RealtimeMaxEntities).
func (col *Collector) queryShape() (conc, maxEnt int) {
	conc, maxEnt = col.opt().Concurrency, col.opt().MaxEntities
	if conc <= 0 {
		conc = 1
	}
	if maxEnt <= 0 {
		maxEnt = RealtimeMaxEntities
	}
	return conc, maxEnt
}

// window is where this cycle's query starts: the end of the last stored
// bucket, or a refill asked for, never further back than vCenter keeps.
func (col *Collector) window(now time.Time) time.Time {
	col.mu.Lock()
	start := col.lastEnd
	col.mu.Unlock()
	if start.IsZero() {
		start = now.Truncate(Step).Add(-Step)
	}
	if p := col.refill.Swap(nil); p != nil && p.Before(start) {
		start = p.Truncate(Step)
	}
	if oldest := bucketEnd(now.Add(-Retention), Step); start.Before(oldest) {
		start = oldest
	}
	return start
}

// specs lists the powered-on VMs (not templates) on connected hosts and
// the connected hosts not in maintenance, with their metric ids.
func (col *Collector) specs(inv *Inventory, ps *perfSetup) (vms, hosts []querySpec, vmOf map[string]*VM, hostOf map[string]*Host) {
	vmOf, hostOf = map[string]*VM{}, map[string]*Host{}
	vmIDs := append(metricIDs(ps, vmDiskCounters, "*"), metricIDs(ps, vmCycleCounters, "")...)
	connected := map[string]bool{}
	for id, h := range inv.Hosts {
		connected[id] = h.Conn == "" || h.Conn == string(types.HostSystemConnectionStateConnected)
	}
	ids := make([]string, 0, len(inv.VMs))
	for id := range inv.VMs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		v := inv.VMs[id]
		if v.Power != string(types.VirtualMachinePowerStatePoweredOn) || v.Template || !connected[v.Host] {
			continue
		}
		vmOf[id] = v
		vms = append(vms, querySpec{entity: types.ManagedObjectReference{Type: "VirtualMachine", Value: id}, ids: vmIDs})
	}
	hostLUNs := col.opt().HostLUNs
	if hostLUNs == 0 {
		hostLUNs = 8
	}
	used := usedLUNs(inv)
	hids := make([]string, 0, len(inv.Hosts))
	for id := range inv.Hosts {
		hids = append(hids, id)
	}
	sort.Strings(hids)
	for _, id := range hids {
		h := inv.Hosts[id]
		if !connected[id] || h.Maintenance {
			continue // a host in maintenance runs no VMs: nothing to read
		}
		hostOf[id] = h
		x := metricIDs(ps, hbaCounters, "*") // host CPU/memory: nothing in SANset reads them
		if hostLUNs > 0 {
			l := used[id]
			if len(l) > hostLUNs {
				l = l[:hostLUNs]
			}
			for _, n := range l {
				x = append(x, metricIDs(ps, lunCounters, n)...)
			}
		}
		if n := col.opt().PathLUNs; n > 0 {
			x = append(x, pathIDs(ps, h, used[id], n)...)
		}
		hosts = append(hosts, querySpec{entity: types.ManagedObjectReference{Type: "HostSystem", Value: id}, ids: x})
	}
	return vms, hosts, vmOf, hostOf
}

// pathIDs are the storagePath metric ids of the paths of the first n
// devices of a host (config vcenter.path_luns; off by default).
func pathIDs(ps *perfSetup, h *Host, luns []string, n int) []types.PerfMetricId {
	canon := map[string]string{}
	for _, l := range h.LUNs {
		canon[l.Key] = l.Canonical
	}
	want := map[string]bool{}
	for i, l := range luns {
		if i >= n {
			break
		}
		want[l] = true
	}
	var out []types.PerfMetricId
	for _, m := range h.MP {
		if !want[canon[m.LUNKey]] {
			continue
		}
		for _, p := range m.Paths {
			if n := instanceName(h, m, p, canon[m.LUNKey]); n != "" {
				out = append(out, metricIDs(ps, pathCounters, n)...)
			}
		}
	}
	return out
}

// usedLUNs: per host, the devices its powered-on VMs use (datastore extents
// and RDMs), the most used first.
func usedLUNs(inv *Inventory) map[string][]string {
	count := map[string]map[string]int{}
	for _, v := range inv.VMs {
		if v.Host == "" {
			continue
		}
		m := count[v.Host]
		if m == nil {
			m = map[string]int{}
			count[v.Host] = m
		}
		for _, d := range v.Disks {
			if d.RDM != "" && sanDevice(d.RDM) {
				m[d.RDM]++
			}
			if ds := inv.DS[d.Datastore]; ds != nil {
				for _, e := range ds.Extents {
					m[e]++
				}
			}
		}
	}
	out := map[string][]string{}
	for h, m := range count {
		l := make([]string, 0, len(m))
		for n := range m {
			l = append(l, n)
		}
		sort.Slice(l, func(i, j int) bool {
			if m[l[i]] != m[l[j]] {
				return m[l[i]] > m[l[j]]
			}
			return l[i] < l[j]
		})
		out[h] = l
	}
	return out
}

// resolveVC names this vCenter the way kuparashit (and so the topology,
// Aria's mapping and every page) already does: by the address's host name
// or its first DNS label; else the kuparashit vCenter that has most of this
// vCenter's hosts (at least half); else the address's host name.
func (col *Collector) resolveVC(inv *Inventory) string {
	if n := col.opt().Name; n != "" {
		return n
	}
	host := ""
	if u, err := url.Parse(col.c.src.URL); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	col.setupMu.Lock()
	if col.ps != nil && col.ps.fqdn != "" && (host == "" || net.ParseIP(host) != nil) {
		host = col.ps.fqdn // an address given as IP: vCenter's own name
	}
	col.setupMu.Unlock()
	def := host
	if def == "" {
		def = col.c.src.Name
	}
	if col.KupVCs == nil {
		return def
	}
	kup := col.KupVCs()
	short, _, _ := strings.Cut(host, ".")
	isIP := net.ParseIP(host) != nil
	for vc := range kup {
		l := strings.ToLower(vc)
		if l == host || (!isIP && (l == short || strings.SplitN(l, ".", 2)[0] == short)) {
			return vc
		}
	}
	mine := map[string]bool{}
	for _, h := range inv.Hosts {
		mine[strings.ToLower(h.Name)] = true
		s, _, _ := strings.Cut(strings.ToLower(h.Name), ".")
		mine[s] = true
	}
	best, bestN := "", 0
	for vc, hosts := range kup {
		n := 0
		for _, h := range hosts {
			l := strings.ToLower(h)
			s, _, _ := strings.Cut(l, ".")
			if mine[l] || mine[s] {
				n++
			}
		}
		if n > bestN || n == bestN && vc < best {
			best, bestN = vc, n
		}
	}
	if best != "" && bestN*2 >= len(inv.Hosts) && bestN > 0 {
		return best
	}
	return def
}

// ExportFile is where a vCenter source writes its inventory.
func ExportFile(dir, source string) string {
	return filepath.Join(dir, kuparashit.DirectDir, "direct-"+kuparashit.FileName(source))
}

// exportEvery is the shortest time between two writes of a changed
// inventory (VMs move every minute on a big vCenter; the topology rebuilds
// on each new file).
func (col *Collector) exportEvery() time.Duration {
	if d := col.opt().ExportEvery.Duration; d > 0 {
		return d
	}
	return 15 * time.Minute
}

func (col *Collector) writeExport(inv *Inventory, vc string, now time.Time) (bool, error) {
	if col.Dir == "" {
		return false, nil
	}
	if col.exportSum != nil && col.exportVC == vc && now.Sub(col.exportAt) < col.exportEvery() {
		return false, nil
	}
	about := col.c.About()
	b, err := Export(inv, vc, col.c.src.URL, about.InstanceUuid)
	if err != nil {
		return false, err
	}
	col.exportAt, col.exportVC = now, vc
	h := sha256.Sum256(b)
	sum := h[:]
	if bytes.Equal(sum, col.exportSum) {
		return false, nil
	}
	f := ExportFile(col.Dir, col.c.src.Name)
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return false, err
	}
	if old, err := os.ReadFile(f); err == nil && bytes.Equal(old, b) {
		col.exportSum = sum
		return false, nil
	}
	if err := atomicfile.WriteFile(f, b, 0o644); err != nil {
		return false, err
	}
	col.exportSum = sum
	slog.Info("vcenter: inventory written", "instance", col.c.src.Name, "vc", vc, "vms", len(inv.VMs), "hosts", len(inv.Hosts), "bytes", len(b))
	return true, nil
}

// Prune removes the export files of vCenter sources no longer configured.
func Prune(dir string, configured map[string]bool) {
	files, _ := filepath.Glob(filepath.Join(dir, kuparashit.DirectDir, "direct-*.json"))
	keep := map[string]bool{}
	for n := range configured {
		keep[filepath.Base(ExportFile(dir, n))] = true
	}
	for _, f := range files {
		if !keep[filepath.Base(f)] {
			os.Remove(f)
			slog.Info("vcenter: removed the inventory file of a removed source", "file", f)
		}
	}
}

// stateSamples: counts and each host's paths, at collection time.
func (col *Collector) stateSamples(inv *Inventory, vc string, now time.Time) []metrics.Sample {
	inst := col.c.src.Name
	on, tmpl := 0, 0
	for _, v := range inv.VMs {
		if v.Template {
			tmpl++
		} else if v.Power == string(types.VirtualMachinePowerStatePoweredOn) {
			on++
		}
	}
	conn := 0
	for _, h := range inv.Hosts {
		if h.Conn == string(types.HostSystemConnectionStateConnected) {
			conn++
		}
	}
	il := metrics.L("instance", inst)
	vl := metrics.L("vc", vc)
	out := []metrics.Sample{
		metrics.NewSample("sanset_vcenter_vms", float64(len(inv.VMs)-tmpl), now, il, vl),
		metrics.NewSample("sanset_vcenter_vms_powered_on", float64(on), now, il, vl),
		metrics.NewSample("sanset_vcenter_hosts", float64(len(inv.Hosts)), now, il, vl),
		metrics.NewSample("sanset_vcenter_hosts_connected", float64(conn), now, il, vl),
		metrics.NewSample("sanset_vcenter_datastores", float64(len(inv.DS)), now, il, vl),
		metrics.NewSample("sanset_vcenter_inventory_age_seconds", now.Sub(inv.FullAt).Seconds(), now, il, vl),
	}
	out = append(out, vmLimitSamples(inv, vc, inst, now)...)
	for _, h := range inv.Hosts {
		if !h.storageRead || h.Name == "" {
			continue
		}
		hl := []metrics.Label{metrics.L("vc", vc), metrics.L("host", h.metricName()), il}
		canon := map[string]string{}
		for _, l := range h.LUNs {
			canon[l.Key] = l.Canonical
		}
		hba := map[string]HBA{}
		for _, a := range h.HBAs {
			hba[a.Key] = a
		}
		var paths, active, standby, dead int
		policies := map[string]bool{}
		for _, m := range h.MP {
			naa := canon[m.LUNKey]
			if !sanDevice(naa) {
				continue
			}
			if m.Policy != "" {
				policies[m.Policy] = true
			}
			for _, p := range m.Paths {
				paths++
				switch p.State {
				case "active":
					active++
					continue
				case "standby":
					standby++
				default:
					dead++
				}
				// Only paths that are not active get a series (a site has
				// millions of paths; the topology holds them all).
				a := hba[p.Adapter]
				out = append(out, metrics.NewSample("sanset_esx_path_state", 1, now, append(append([]metrics.Label{}, hl...),
					metrics.L("naa", naa), metrics.L("hba", a.Device), metrics.L("target_wwpn", p.TargetWWPN), metrics.L("state", p.State))...))
			}
		}
		out = append(out,
			metrics.NewSample("sanset_esx_paths", float64(paths), now, hl...),
			metrics.NewSample("sanset_esx_paths_active", float64(active), now, hl...),
			metrics.NewSample("sanset_esx_paths_standby", float64(standby), now, hl...),
			metrics.NewSample("sanset_esx_paths_dead", float64(dead), now, hl...))
		for p := range policies {
			out = append(out, metrics.NewSample("sanset_esx_multipath_policy", 1, now, append(append([]metrics.Label{}, hl...), metrics.L("policy", p))...))
		}
	}
	return out
}

// FinePrefix starts the names of the 20 s series (the 20 s store only).
const FinePrefix = "sanset_vm20s_"

// FineNames are the 20 s series, each the 20 s form of the 5-minute VM
// series with the same suffix (sanset_vm20s_read_latency_ms is
// sanset_vm_read_latency_ms every 20 s): only what the VM chart draws.
var FineNames = []string{"read_latency_ms", "write_latency_ms", "read_iops", "write_iops",
	"read_kbps", "write_kbps", "cpu_usage_pct", "cpu_ready_pct"}

// vmSamples turns one VM's 20-s samples into 5-minute averages and peaks,
// and with fine also returns the 20 s values themselves (FineNames).
func vmSamples(d entityData, ps *perfSetup, vm *VM, vc, inst string, start, end time.Time, perDisk, fine bool) ([]metrics.Sample, []metrics.Sample) {
	id := func(n string) int32 { return ps.ids[n] }
	disks := instances(d, id(cDiskRI))
	for _, x := range instances(d, id(cDiskRL)) {
		if !contains(disks, x) {
			disks = append(disks, x)
		}
	}
	get := func(c, inst string) *series { return d[metricKey{id(c), inst}] }
	type key struct{ name, disk string }
	buckets := map[time.Time]map[key]*agg{}
	add := func(b time.Time, k key, v float64, t time.Time) {
		m := buckets[b]
		if m == nil {
			m = map[key]*agg{}
			buckets[b] = m
		}
		a := m[k]
		if a == nil {
			a = &agg{}
			m[k] = a
		}
		a.add(v, t)
	}
	var fineOut []metrics.Sample
	// One label set for all of this VM's 20 s samples, already in order.
	fl := []metrics.Label{metrics.L("instance", inst), metrics.L("moid", vm.MOID), metrics.L("vc", vc), metrics.L("vm", vm.metricName())}
	put := func(name string, v float64, t time.Time) {
		if fine && !math.IsNaN(v) && !math.IsInf(v, 0) {
			fineOut = append(fineOut, metrics.Sample{Name: FinePrefix + name, Labels: fl, Value: round2(v), Time: t})
		}
	}
	cpus := float64(max(vm.NumCPU, 1))
	memSeen := swapSeen(get(cMemSwap, ""), get(cMemBall, ""), get(cMemSwapIn, ""))
	for _, t := range sortedTimes(d) {
		if !t.After(start) || t.After(end) {
			continue
		}
		b := bucketEnd(t, Step)
		var ri, wi, rk, wk, oio, rlw, wlw, rlSum, wlSum float64
		var nrl, nwl, have int
		for _, dk := range disks {
			r, w := get(cDiskRI, dk).at(t), get(cDiskWI, dk).at(t)
			rl, wl := get(cDiskRL, dk).at(t), get(cDiskWL, dk).at(t)
			if !math.IsNaN(r) || !math.IsNaN(rl) {
				have++
			}
			r, w = nz(r), nz(w)
			ri += r
			wi += w
			rk += nz(get(cDiskRK, dk).at(t))
			wk += nz(get(cDiskWK, dk).at(t))
			oio += nz(get(cDiskROIO, dk).at(t)) + nz(get(cDiskWOIO, dk).at(t))
			if !math.IsNaN(rl) {
				rlw += rl * r
				rlSum += rl
				nrl++
			}
			if !math.IsNaN(wl) {
				wlw += wl * w
				wlSum += wl
				nwl++
			}
			if perDisk && len(disks) > 1 {
				add(b, key{"sanset_vm_disk_read_latency_ms", dk}, rl, t)
				add(b, key{"sanset_vm_disk_write_latency_ms", dk}, wl, t)
				add(b, key{"sanset_vm_disk_read_iops", dk}, get(cDiskRI, dk).at(t), t)
				add(b, key{"sanset_vm_disk_write_iops", dk}, get(cDiskWI, dk).at(t), t)
			}
		}
		if have > 0 {
			rl, wl := math.NaN(), math.NaN()
			switch {
			case ri > 0:
				rl = rlw / ri
			case nrl > 0:
				rl = rlSum / float64(nrl)
			}
			switch {
			case wi > 0:
				wl = wlw / wi
			case nwl > 0:
				wl = wlSum / float64(nwl)
			}
			for _, x := range []struct {
				avg, peak string
				v         float64
			}{
				{"sanset_vm_read_latency_ms", "sanset_vm_read_latency_peak_ms", rl},
				{"sanset_vm_write_latency_ms", "sanset_vm_write_latency_peak_ms", wl},
				{"sanset_vm_read_iops", "sanset_vm_read_iops_peak", ri},
				{"sanset_vm_write_iops", "sanset_vm_write_iops_peak", wi},
				{"sanset_vm_read_kbps", "sanset_vm_read_kbps_peak", rk},
				{"sanset_vm_write_kbps", "sanset_vm_write_kbps_peak", wk},
				{"sanset_vm_outstanding_io", "", oio},
			} {
				add(b, key{x.avg, ""}, x.v, t)
				if x.peak != "" {
					put(strings.TrimPrefix(x.avg, "sanset_vm_"), x.v, t)
				}
				if x.peak != "" {
					add(b, key{x.peak, ""}, x.v, t)
				}
			}
		}
		if v := get(cCPUReady, "").at(t); !math.IsNaN(v) {
			add(b, key{"sanset_vm_cpu_ready_pct", ""}, get(cCPUReady, "").readyPct(t, cpus), t)
			put("cpu_ready_pct", get(cCPUReady, "").readyPct(t, cpus), t)
		}
		if v := get(cCPUUsage, "").at(t); !math.IsNaN(v) {
			add(b, key{"sanset_vm_cpu_usage_pct", ""}, v/100, t)
			put("cpu_usage_pct", v/100, t)
		}
		for _, m := range []struct{ c, name string }{{cMemActive, "sanset_vm_mem_active_mb"}, {cMemCons, "sanset_vm_mem_consumed_mb"},
			{cMemBall, "sanset_vm_mem_balloon_mb"}, {cMemSwap, "sanset_vm_mem_swapped_mb"}, {cMemSwapIn, "sanset_vm_mem_swapin_mbps"}} {
			if swapName(m.name) && !memSeen {
				continue // a VM that neither swaps nor balloons gets no memory series (vmconf.go)
			}
			if v := get(m.c, "").at(t); !math.IsNaN(v) {
				add(b, key{m.name, ""}, v/1024, t)
			}
		}
	}
	var out []metrics.Sample
	for b, m := range buckets {
		for k, a := range m {
			if a.n == 0 {
				continue
			}
			v := a.avg()
			if strings.Contains(k.name, "_peak") {
				v = a.peak
			}
			l := []metrics.Label{metrics.L("vm", vm.metricName()), metrics.L("vc", vc), metrics.L("moid", vm.MOID), metrics.L("instance", inst)}
			if k.disk != "" {
				l = append(l, metrics.L("disk", k.disk))
			}
			out = append(out, metrics.NewSample(k.name, round2(v), b, l...))
		}
	}
	return out, fineOut
}

func nz(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// hostSamples: HBA, per-device and host numbers, 5-minute averages.
func hostSamples(d entityData, ps *perfSetup, h *Host, vc, inst string, start, end time.Time) []metrics.Sample {
	wwpn := map[string]string{}
	for _, a := range h.HBAs {
		wwpn[a.Device] = a.PWWN
	}
	pathOf := map[string][4]string{} // path name -> naa, hba, target, hba wwpn
	canon := map[string]string{}
	for _, l := range h.LUNs {
		canon[l.Key] = l.Canonical
	}
	hbaDev := map[string]HBA{}
	for _, a := range h.HBAs {
		hbaDev[a.Key] = a
	}
	for _, m := range h.MP {
		for _, p := range m.Paths {
			a := hbaDev[p.Adapter]
			n := p.Name
			if n == "" {
				n = fcPathName(a, p, canon[m.LUNKey])
			}
			pathOf[n] = [4]string{canon[m.LUNKey], a.Device, p.TargetWWPN, a.PWWN}
		}
	}
	names := map[string]string{
		cHBARL: "sanset_esx_hba_read_latency_ms", cHBAWL: "sanset_esx_hba_write_latency_ms",
		cHBARI: "sanset_esx_hba_read_iops", cHBAWI: "sanset_esx_hba_write_iops",
		cHBARK: "sanset_esx_hba_read_kbps", cHBAWK: "sanset_esx_hba_write_kbps",
		cHBAOIO: "sanset_esx_hba_outstanding_io", cHBAQueue: "sanset_esx_hba_queue_ms",
		cLunDev: "sanset_esx_lun_device_latency_ms", cLunKern: "sanset_esx_lun_kernel_latency_ms",
		cLunQueue: "sanset_esx_lun_queue_latency_ms", cLunTotal: "sanset_esx_lun_total_latency_ms",
		cPathRL: "sanset_esx_path_read_latency_ms", cPathWL: "sanset_esx_path_write_latency_ms",
		cPathRI: "sanset_esx_path_read_iops", cPathWI: "sanset_esx_path_write_iops",
	}
	var out []metrics.Sample
	for k, s := range d {
		cn := ps.names[k.counter]
		base := []metrics.Label{metrics.L("vc", vc), metrics.L("host", h.metricName()), metrics.L("instance", inst)}
		var name string
		switch {
		case strings.HasPrefix(cn, "storageAdapter."):
			w := wwpn[k.instance]
			if w == "" {
				continue // not an FC HBA (iSCSI, local controller)
			}
			name = names[cn]
			base = append(base, metrics.L("hba", k.instance), metrics.L("wwpn", w))
		case strings.HasPrefix(cn, "disk."):
			if k.instance == "" {
				continue
			}
			name = names[cn]
			base = append(base, metrics.L("naa", k.instance))
		case strings.HasPrefix(cn, "storagePath."):
			p, ok := pathOf[k.instance]
			if !ok {
				continue
			}
			name = names[cn]
			base = append(base, metrics.L("naa", p[0]), metrics.L("hba", p[1]), metrics.L("target_wwpn", p[2]), metrics.L("wwpn", p[3]))
		case cn == cCPUUsage && k.instance == "":
			name = "sanset_esx_cpu_usage_pct"
		case cn == cMemUsage && k.instance == "":
			name = "sanset_esx_mem_usage_pct"
		}
		if name == "" {
			continue
		}
		div := 1.0
		if cn == cCPUUsage || cn == cMemUsage {
			div = 100
		}
		bk := map[time.Time]*agg{}
		for i, t := range s.ts {
			if !t.After(start) || t.After(end) {
				continue
			}
			b := bucketEnd(t, Step)
			a := bk[b]
			if a == nil {
				a = &agg{}
				bk[b] = a
			}
			a.add(s.v[i]/div, t)
		}
		for b, a := range bk {
			if a.n > 0 {
				out = append(out, metrics.NewSample(name, round2(a.avg()), b, base...))
			}
		}
	}
	return out
}

// vmLimitSamples are the settings that cap a VM on purpose, only where set
// (most VMs have none, so a few series): each virtual disk's IOPS limit
// (sanset_vm_disk_iops_limit{disk="scsi0:1"}), the VM's CPU limit and
// reservation in MHz and its vCPU count when it has either. Gauges from the
// inventory, sent every cycle (no-gap rule 1).
func vmLimitSamples(inv *Inventory, vc, inst string, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	vmNames, dsNames := inv.exportNames()
	n := 0 // disks with a limit: sent even when 0, so the QoS page tells none from not read
	for _, v := range inv.VMs {
		if v.Template || v.Name == "" {
			continue
		}
		l := []metrics.Label{metrics.L("vc", vc), metrics.L("vm", pick(vmNames, v.MOID, v.Name)), metrics.L("instance", inst)}
		for _, d := range v.Disks {
			if d.IOPSLimit > 0 {
				disk := d.Instance
				if disk == "" {
					disk = fmt.Sprint(d.Key)
				}
				n++
				ds := ""
				if x := inv.DS[d.Datastore]; x != nil {
					ds = pick(dsNames, x.MOID, x.Name)
				}
				// datastore, naa (RDM) and moid let the QoS page place the limit.
				out = append(out, metrics.NewSample("sanset_vm_disk_iops_limit", float64(d.IOPSLimit), now, append(append([]metrics.Label{}, l...),
					metrics.L("disk", disk), metrics.L("datastore", ds), metrics.L("naa", d.RDM), metrics.L("moid", v.MOID))...))
			}
		}
		if v.CPULimitMHz > 0 || v.CPUReservMHz > 0 {
			if v.CPULimitMHz > 0 {
				out = append(out, metrics.NewSample("sanset_vm_cpu_limit_mhz", float64(v.CPULimitMHz), now, l...))
			}
			if v.CPUReservMHz > 0 {
				out = append(out, metrics.NewSample("sanset_vm_cpu_reservation_mhz", float64(v.CPUReservMHz), now, l...))
			}
			out = append(out, metrics.NewSample("sanset_vm_vcpus", float64(v.NumCPU), now, l...))
		}
	}
	out = append(out, metrics.NewSample("sanset_vm_disk_iops_limits", float64(n), now, metrics.L("vc", vc), metrics.L("instance", inst)))
	return out
}

// SetVC names the vCenter before the first cycle has (tests of callers).
func (col *Collector) SetVC(vc string) {
	col.mu.Lock()
	col.vc = vc
	col.mu.Unlock()
}

// nameHosts gives each host the name the topology uses for it: the kuparashit
// export's spelling of the host (other case, or short name against FQDN; not
// for IP addresses, and not where two hosts share the short name), so the
// host's numbers meet its page.
func (col *Collector) nameHosts(inv *Inventory, vc string) {
	if col.KupVCs == nil {
		return
	}
	var kup []string
	for k, hs := range col.KupVCs() {
		if strings.EqualFold(k, vc) {
			kup = hs
		}
	}
	exact, short := map[string]string{}, map[string]string{}
	for _, k := range kup {
		l := strings.ToLower(strings.TrimSpace(k))
		exact[l] = k
		if net.ParseIP(l) != nil {
			continue
		}
		s, _, _ := strings.Cut(l, ".")
		if _, dup := short[s]; dup {
			short[s] = ""
		} else {
			short[s] = k
		}
	}
	for _, h := range inv.Hosts {
		l := strings.ToLower(strings.TrimSpace(h.Name))
		h.label = ""
		if k := exact[l]; k != "" {
			h.label = k
		} else if net.ParseIP(l) == nil {
			s, _, _ := strings.Cut(l, ".")
			h.label = short[s]
		}
	}
}

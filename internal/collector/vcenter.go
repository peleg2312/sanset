package collector

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// vcenterCycle is the job of a vcenter source (docs/vcenter.md): inventory
// changes, the kuparashit-format inventory file the topology reads, and the
// real-time (20 s) numbers of the last complete 5-minute buckets.
func (c *Collector) vcenterCycle(src config.Source) (sched.Job, func(time.Time), error) {
	cl, err := vcenter.New(src, nil)
	if err != nil {
		return nil, nil, err
	}
	col := vcenter.NewCollector(cl)
	col.Dir = c.kupDir()
	col.EventsDir = c.cfg.Collector.InventoryDir // vCenter events (docs/vcenter.md "Events"); the topology build reads them there
	col.KupVCs = c.kupVCHosts
	col.Fine = c.fine != nil
	c.vcLive.set(src.Name, col)
	seed := c.seeder(src, func(m map[string]time.Time) { col.SeedLastEnd(m[""]) }, "")
	return func(ctx context.Context, now time.Time) error {
		seed(ctx, now)
		r, err := col.Cycle(ctx, now)
		sampleAge(r.Pull, r.Newest)
		c.vcCover.note(r.Samples, time.Now())
		c.fine.Write(r.Fine) // the 20 s store, in the background; never re-emitted
		if r.ExportWritten {
			slog.Info("vcenter: inventory file updated", "instance", src.Name, "vc", col.VC())
		}
		if r.Events > 0 {
			slog.Info("vcenter: events saved", "instance", src.Name, "new", r.Events)
		}
		return c.store(ctx, r.Samples, r.State, r.Pull, err, r.Commit)
	}, col.RefillFrom, nil
}

// kupVCHosts is every vCenter of the last export read with its host names,
// so a vcenter source takes the name the topology already uses.
func (c *Collector) kupVCHosts() map[string][]string {
	names := c.vcenterNames()
	out := map[string][]string{}
	for _, n := range names {
		out[n] = out[n][:0:0]
	}
	for _, h := range c.ariaHosts() {
		out[h.VC] = append(out[h.VC], h.Name)
	}
	return out
}

// vcLive holds the vcenter collectors of this collector for live reads.
// A replaced or dropped one logs out (one session per vCenter).
type vcLive struct {
	mu  sync.RWMutex
	col map[string]*vcenter.Collector
}

func (l *vcLive) set(name string, col *vcenter.Collector) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.col == nil {
		l.col = map[string]*vcenter.Collector{}
	}
	if old := l.col[name]; old != nil && old != col {
		go closeVC(old)
	}
	l.col[name] = col
}

func (l *vcLive) drop(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if old := l.col[name]; old != nil {
		go closeVC(old)
	}
	delete(l.col, name)
}

func closeVC(col *vcenter.Collector) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	col.Close(ctx)
}

// forVM is the vcenter source that has vm (by vc name when given), or "".
func (l *vcLive) forVM(vc, vm string) (string, *vcenter.Collector) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var name string
	var found *vcenter.Collector
	for n, col := range l.col {
		if vc != "" && col.VC() != "" && !equalFoldVC(col.VC(), vc) {
			continue
		}
		if col.FindVM(vm) == nil {
			continue
		}
		if found == nil || n < name { // the same vCenter under two sources: the first by name
			name, found = n, col
		}
	}
	return name, found
}

// equalFoldVC compares vCenter names, also a short name with its FQDN.
func equalFoldVC(a, b string) bool {
	return strings.EqualFold(a, b) || metrics.VCKey(a) == metrics.VCKey(b)
}

// vcenterVM answers GET /ondemand/vcenter/vm?vc=&vm=[&window=1h]: one VM's
// last 5 minutes (or hour) of 20-second samples, through the per-source live-read queue
// (coalesced, cached 30 s, at most 30 reads a minute per vCenter).
// ?check=1 only says whether a vcenter source covers the VM (no call).
func (c *Collector) vcenterVM(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	vm, vc := q.Get("vm"), q.Get("vc")
	if vm == "" {
		odErr(w, http.StatusBadRequest, errors.New("vm is required"))
		return
	}
	name, col := c.vcLive.forVM(vc, vm)
	if q.Get("check") != "" {
		odAnswer(w, map[string]any{"Covered": col != nil, "Source": name}, nil)
		return
	}
	if col == nil {
		odErr(w, http.StatusNotFound, errors.New("no vcenter source on this collector has VM "+strconv.Quote(vm)))
		return
	}
	v := col.FindVM(vm)
	// window=1h: the VM chart's 1 h view at 20 s (vcenter.LiveHour); else
	// the live panel's last 5 minutes.
	window := vcenter.LiveWindow
	if q.Get("window") == "1h" {
		window = vcenter.LiveHour
	}
	key := "vcvm|" + name + "|" + v.MOID + "|" + window.String()
	val, err := c.od.get(key, c.od.guard(name, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), ondemandTimeout)
		defer cancel()
		return col.LiveFor(ctx, v.MOID, time.Now(), window)
	}))
	odAnswer(w, val, err)
}

// forHost is the vcenter source that has ESXi host host (by vc name when given), or "".
func (l *vcLive) forHost(vc, host string) (string, *vcenter.Collector) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var name string
	var found *vcenter.Collector
	for n, col := range l.col {
		if vc != "" && col.VC() != "" && !equalFoldVC(col.VC(), vc) {
			continue
		}
		if col.FindHost(host) == nil {
			continue
		}
		if found == nil || n < name {
			name, found = n, col
		}
	}
	return name, found
}

// vcenterPaths answers GET /ondemand/vcenter/paths?vc=&host=&naa=: one
// host's per-path numbers of the last 5 minutes (one device's paths, or
// with no naa the paths of the devices its VMs use most, capped), through
// the same live-read queue as a VM. ?check=1 only says whether a vcenter
// source covers the host (no call). The api's hint= (demo only) is ignored.
func (c *Collector) vcenterPaths(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host, vc, naa := q.Get("host"), q.Get("vc"), q.Get("naa")
	if host == "" {
		odErr(w, http.StatusBadRequest, errors.New("host is required"))
		return
	}
	name, col := c.vcLive.forHost(vc, host)
	if q.Get("check") != "" {
		odAnswer(w, map[string]any{"Covered": col != nil, "Source": name}, nil)
		return
	}
	if col == nil {
		odErr(w, http.StatusNotFound, errors.New("no vcenter source on this collector has host "+strconv.Quote(host)))
		return
	}
	h := col.FindHost(host)
	key := "vcpaths|" + name + "|" + h.MOID + "|" + strings.ToLower(naa)
	val, err := c.od.get(key, c.od.guard(name, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), ondemandTimeout)
		defer cancel()
		return col.LivePaths(ctx, h.MOID, naa, time.Now())
	}))
	odAnswer(w, val, err)
}

// vcCoverTTL: a VM's vCenter numbers win over Aria's while its vcenter
// source delivered them this recently. After that (source down, VM gone)
// Aria's numbers are stored again, so no VM goes dark.
const vcCoverTTL = 15 * time.Minute

// vcCover is which VMs a vcenter source just delivered numbers for, and
// which metric names. Aria's samples of the same VM and name are then not
// stored: charts and answers show vCenter's real 20-second data where it
// exists and Aria's elsewhere, never both (no max of two sources).
type vcCover struct {
	mu    sync.Mutex
	vms   map[string]time.Time // lower(vc) \x00 lower(vm) -> last delivered
	names map[string]bool
}

func coverKey(vc, vm string) string {
	vc = metrics.VCKey(vc) // Aria and vCenter may differ in the domain part
	return vc + "\x00" + strings.ToLower(vm)
}

func sampleLabel(s metrics.Sample, k string) string {
	for _, l := range s.Labels {
		if l.Name == k {
			return l.Value
		}
	}
	return ""
}

// note records the VMs of a vcenter cycle's samples.
func (v *vcCover) note(ss []metrics.Sample, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vms == nil {
		v.vms, v.names = map[string]time.Time{}, map[string]bool{}
	}
	for _, s := range ss {
		if !strings.HasPrefix(s.Name, "sanset_vm_") {
			continue
		}
		vm, vc := sampleLabel(s, "vm"), sampleLabel(s, "vc")
		if vm == "" || vc == "" {
			continue
		}
		v.vms[coverKey(vc, vm)] = now
		v.names[s.Name] = true
	}
	for k, t := range v.vms {
		if now.Sub(t) > vcCoverTTL {
			delete(v.vms, k)
		}
	}
}

// filter drops the Aria samples a vcenter source covers.
func (v *vcCover) filter(ss []metrics.Sample, now time.Time) []metrics.Sample {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.vms) == 0 {
		return ss
	}
	out := ss[:0:0]
	dropped := 0
	for _, s := range ss {
		if v.names[s.Name] {
			if t, ok := v.vms[coverKey(sampleLabel(s, "vc"), sampleLabel(s, "vm"))]; ok && now.Sub(t) <= vcCoverTTL {
				dropped++
				continue
			}
		}
		out = append(out, s)
	}
	if dropped > 0 {
		metrics.Gauge("sanset_aria_samples_covered_by_vcenter", float64(dropped))
	}
	return out
}

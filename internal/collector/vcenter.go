package collector

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// vCenters read directly (type vcenter) next to Aria and kuparashit:
// docs/vendor/vcenter.md, "Both". Per vCenter one writes its numbers and
// one export feeds the topology, by vcenter.prefer_perf / prefer_inventory;
// the other takes over while the preferred one has nothing.

// coverWindow: a source that wrote a vCenter's numbers within this counts as having them.
const coverWindow = 15 * time.Minute

// staleExport: an export file older than this is not preferred over the other one.
const staleExport = 26 * time.Hour

type vcDedupe struct {
	mu     sync.Mutex
	direct map[string]*vcenter.Collector // source name -> collector
	ariaAt map[string]time.Time          // vCenter (lower case) -> newest Aria sample
	loader kuparashit.Loader             // the vcenter exports folder (its own cache)
}

func vcKey(vc string) string { return strings.ToLower(strings.TrimSpace(vc)) }

// sameVC says whether two vCenter names are one: equal, or one is the
// other's first DNS label (vc01 and vc01.corp.local).
func sameVC(a, b string) bool {
	a, b = vcKey(a), vcKey(b)
	if a == b {
		return a != ""
	}
	la, _, _ := strings.Cut(a, ".")
	lb, _, _ := strings.Cut(b, ".")
	return la == lb && (la == a || lb == b)
}

// vcDir is the folder vcenter sources write their exports to.
func (c *Collector) vcDir() string {
	if d := c.cfg.Collector.InventoryDir; d != "" {
		return filepath.Join(d, "vcenter")
	}
	return ""
}

func (c *Collector) setDirect(name string, col *vcenter.Collector) {
	c.vcd.mu.Lock()
	defer c.vcd.mu.Unlock()
	if c.vcd.direct == nil {
		c.vcd.direct = map[string]*vcenter.Collector{}
	}
	c.vcd.direct[name] = col
}

// noteAria records the newest Aria sample per vCenter of a cycle.
func (c *Collector) noteAria(samples []metrics.Sample) {
	newest := map[string]time.Time{}
	for _, s := range samples {
		for _, l := range s.Labels {
			if l.Name == "vc" && l.Value != "" {
				if k := vcKey(l.Value); s.Time.After(newest[k]) {
					newest[k] = s.Time
				}
				break
			}
		}
	}
	if len(newest) == 0 {
		return
	}
	c.vcd.mu.Lock()
	defer c.vcd.mu.Unlock()
	if c.vcd.ariaAt == nil {
		c.vcd.ariaAt = map[string]time.Time{}
	}
	for k, t := range newest {
		if t.After(c.vcd.ariaAt[k]) {
			c.vcd.ariaAt[k] = t
		}
	}
}

// directSource is the configured vcenter source of a vCenter, if any.
func (c *Collector) directSource(vc string) (config.Source, bool) {
	for _, s := range c.sources() {
		if s.Type == config.TypeVCenter && sameVC(s.VCName(), vc) {
			return s, true
		}
	}
	return config.Source{}, false
}

// ariaSkip says whether Aria leaves a vCenter's VMs and hosts out: a
// vcenter source preferred for its numbers wrote them lately.
func (c *Collector) ariaSkip(vc string) bool {
	s, ok := c.directSource(vc)
	if !ok || s.VCenter.PreferPerf != config.PreferDirect || !s.VCenter.PerfOn() {
		return false
	}
	c.vcd.mu.Lock()
	col := c.vcd.direct[s.Name]
	c.vcd.mu.Unlock()
	return col != nil && col.Covered(time.Now().Add(-coverWindow))
}

// directPerf says whether a vcenter source reads its numbers now: always,
// unless Aria is preferred and has them.
func (c *Collector) directPerf(name string) func(string) bool {
	return func(vc string) bool {
		var src config.Source
		for _, s := range c.sources() {
			if s.Name == name {
				src = s
			}
		}
		if src.VCenter.PreferPerf != config.PreferAria {
			return true
		}
		c.vcd.mu.Lock()
		defer c.vcd.mu.Unlock()
		for k, t := range c.vcd.ariaAt {
			if sameVC(k, vc) && time.Since(t) < coverWindow {
				return false
			}
		}
		return true
	}
}

// loadExports reads the kuparashit exports and those of vCenters read
// directly; a vCenter in both is taken once, by vcenter.prefer_inventory
// (the other while the preferred one is missing or over a day old).
func (c *Collector) loadExports(kupDir string) ([]*kuparashit.Export, error) {
	var kup []*kuparashit.Export
	if kupDir != "" {
		var err error
		if kup, err = kuparashit.LoadDir(kupDir); err != nil {
			return nil, err
		}
	}
	dir := c.vcDir()
	if dir == "" {
		return kup, nil
	}
	if _, err := os.Stat(dir); err != nil {
		return kup, nil // no vcenter source has written yet
	}
	direct, err := c.vcd.loader.Load(dir)
	if err != nil {
		slog.Warn("vcenter: exports folder", "dir", dir, "err", err)
		return kup, nil
	}
	return mergeExports(kup, direct, c.sources(), time.Now()), nil
}

// mergeExports keeps one export per vCenter. Direct exports of vCenters no
// configured vcenter source names any more are left out.
func mergeExports(kup, direct []*kuparashit.Export, srcs []config.Source, now time.Time) []*kuparashit.Export {
	pref := map[string]string{}
	var names []string
	for _, s := range srcs {
		if s.Type == config.TypeVCenter && s.VCenter.InventoryOn() {
			pref[vcKey(s.VCName())] = s.VCenter.PreferInventory
			names = append(names, s.VCName())
		}
	}
	fresh := func(e *kuparashit.Export) bool {
		if e == nil || e.Unread {
			return false
		}
		st, err := os.Stat(e.File)
		return err != nil || now.Sub(st.ModTime()) < staleExport
	}
	out := make([]*kuparashit.Export, 0, len(kup)+len(direct))
	used := map[*kuparashit.Export]bool{}
	for _, d := range direct {
		p, ok := "", false
		for _, n := range names {
			if sameVC(n, d.VC) {
				p, ok = pref[vcKey(n)], true
			}
		}
		if !ok {
			continue // a removed source's file
		}
		var k *kuparashit.Export
		for _, x := range kup {
			if sameVC(x.VC, d.VC) {
				k = x
			}
		}
		pick := d
		if k != nil {
			used[k] = true
			if p == config.PreferKuparashit && fresh(k) || !fresh(d) && fresh(k) {
				pick = k
			}
		}
		out = append(out, pick)
	}
	for _, x := range kup {
		if !used[x] {
			out = append(out, x)
		}
	}
	return out
}

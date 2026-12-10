package aria

import (
	"log/slog"
	"sort"
	"strings"
)

// Peak stat keys. Aria's vCenter adapter collects 15 real-time 20-second
// samples per 5 minutes and keeps, besides their average, the worst of them:
// "Virtual Disk | Peak Latency within collection cycle" (Broadcom KB 444403,
// = peakReadLatency + peakWriteLatency, ms) and "Guest | Peak Disk Queue
// within collection cycle". The exact keys differ per version and policy, and
// the defaults SANset asks (virtualDisk|readLatency_peak, writeLatency_peak)
// may be empty on a site. So once per resource list, on the same statkeys
// answer the alias search uses (keyalias.go, no extra call when both are due),
// every virtualDisk key with "peak" in its stat name is classified and added
// to the stats query (a parameter of the same call). Its samples are stored
// under a stable metric name (docs/sources.md, "Peaks").

// Metric names of the peak stats (the worst 20 s sample of each 5 minutes).
const (
	PeakReadLatency  = "sanset_vm_read_latency_peak_ms"
	PeakWriteLatency = "sanset_vm_write_latency_peak_ms"
	PeakLatency      = "sanset_vm_latency_peak_ms" // read and write together
	PeakReadIOPS     = "sanset_vm_read_iops_peak"
	PeakWriteIOPS    = "sanset_vm_write_iops_peak"
	PeakDiskQueue    = "sanset_vm_disk_queue_peak" // guest OS disk queue
	PeakReadKBps     = "sanset_vm_read_kbps_peak"  // KBps (1024 bytes), as virtualDisk|read_average
	PeakWriteKBps    = "sanset_vm_write_kbps_peak"
)

// peakMetric classifies one key a VM has: the metric its samples go to, or
// "" when it is not a peak SANset reads. Instance is the part after ":" in
// the group ("Aggregate of all instances", "scsi0:0"), "" for the plain key.
func peakMetric(key string) (metric, instance string) {
	gi := strings.Index(key, "|")
	if gi < 0 {
		return "", ""
	}
	group, stat := key[:gi], key[strings.LastIndex(key, "|")+1:]
	base, inst, _ := strings.Cut(group, ":")
	s := strings.ToLower(stat)
	if !strings.Contains(s, "peak") {
		return "", ""
	}
	b := strings.ToLower(base)
	if strings.HasPrefix(b, "guest") {
		if strings.Contains(s, "queue") {
			return PeakDiskQueue, inst
		}
		return "", ""
	}
	if b != "virtualdisk" {
		return "", ""
	}
	read := strings.Contains(s, "read") && !strings.Contains(s, "thread")
	write := strings.Contains(s, "write")
	switch {
	case strings.Contains(s, "latency"):
		switch {
		case read && !write:
			return PeakReadLatency, inst
		case write && !read:
			return PeakWriteLatency, inst
		}
		return PeakLatency, inst
	case strings.Contains(s, "iops") || strings.Contains(s, "command") || strings.Contains(s, "number"):
		switch {
		case read && !write:
			return PeakReadIOPS, inst
		case write && !read:
			return PeakWriteIOPS, inst
		}
	case isThroughput(s):
		switch {
		case read && !write:
			return PeakReadKBps, inst
		case write && !read:
			return PeakWriteKBps, inst
		}
	}
	// Any other peak: the default name of its plain form, so the plain key
	// and its aggregate land on one metric.
	return MetricName(base + "|" + stat), inst
}

// isThroughput says a (lowercased) peak stat name is a data rate: it says
// so (kbps, throughput, rate, bytes) or is just "read"/"write" around the
// peak, as virtualDisk|read_average is the read rate ("read_peak", "peakRead").
func isThroughput(s string) bool {
	for _, w := range []string{"kbps", "throughput", "rate", "bytes"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	bare := strings.NewReplacer("peak", "", "_", "", "average", "", "avg", "", "max", "").Replace(s)
	return bare == "read" || bare == "write"
}

// pickPeaks chooses, per metric, the one key to ask: the plain key first,
// then ":Aggregate of all instances", then a single disk instance when it is
// the VM's only one (several instances would be several disks under one
// name). skip says a metric is already served by a configured key that has
// numbers. Returns key Aria has -> metric.
func pickPeaks(have []string, skip func(metric string) bool) map[string]string {
	type cand struct {
		key  string
		rank int
	}
	best := map[string]cand{}
	instances := map[string]int{} // metric -> instance keys
	for _, k := range have {
		if m, inst := peakMetric(k); m != "" && inst != "" && !strings.Contains(strings.ToLower(inst), "aggregate") {
			instances[m]++
		}
	}
	for _, k := range have {
		m, inst := peakMetric(k)
		if m == "" || skip != nil && skip(m) {
			continue
		}
		rank := 0
		switch {
		case inst == "":
		case strings.Contains(strings.ToLower(inst), "aggregate"):
			rank = 1
		case instances[m] == 1:
			rank = 2
		default:
			continue
		}
		if b, ok := best[m]; !ok || rank < b.rank || rank == b.rank && k < b.key {
			best[m] = cand{k, rank}
		}
	}
	out := make(map[string]string, len(best))
	for m, c := range best {
		out[c.key] = m
	}
	return out
}

// setPeaks replaces the peak keys asked for; keys that are configured or
// already an alias are left out. It says whether the set changed.
func (c *Client) setPeaks(p map[string]string) bool {
	c.aliasMu.Lock()
	defer c.aliasMu.Unlock()
	conf := map[string]bool{}
	for _, k := range c.src.Aria.StatKeys {
		conf[k] = true
	}
	next := map[string]string{}
	for k, m := range p {
		if _, alias := c.aliases.actual[k]; !alias && !conf[k] {
			next[k] = m
		}
	}
	same := len(next) == len(c.aliases.peak)
	for k, m := range next {
		if c.aliases.peak[k] != m {
			same = false
		}
	}
	c.aliases.peak = next
	return !same
}

// Peaks returns metric -> key Aria has, for the probe and logs.
func (c *Client) Peaks() map[string]string {
	c.aliasMu.RLock()
	defer c.aliasMu.RUnlock()
	out := map[string]string{}
	for k, m := range c.aliases.peak {
		out[m] = k
	}
	return out
}

// peakLine is "sanset_vm_read_latency_peak_ms=virtualDisk|peakReadLatency, ..."
// for the probe and the log; "" when there are none.
func peakLine(p map[string]string) string {
	var parts []string
	for m, k := range p {
		parts = append(parts, m+"="+k)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// learnPeaks classifies the keys one VM has and asks the chosen peaks from
// now on; logs once per change of what was learned.
func (c *Client) learnPeaks(have []string, skip func(metric string) bool) {
	// A configured key or an alias is never a peak candidate: an empty
	// configured readLatency_peak must not hide the key that has numbers.
	c.aliasMu.RLock()
	drop := map[string]bool{}
	for _, k := range c.src.Aria.StatKeys {
		drop[k] = true
	}
	for a := range c.aliases.actual {
		drop[a] = true
	}
	c.aliasMu.RUnlock()
	var cand []string
	for _, k := range have {
		if !drop[k] {
			cand = append(cand, k)
		}
	}
	if !c.setPeaks(pickPeaks(cand, skip)) {
		return
	}
	if l := peakLine(c.Peaks()); l != "" {
		slog.Info("aria: peak stats found (worst 20 s of each 5 minutes)", "instance", c.src.Name, "keys", l)
	} else {
		slog.Info("aria: this Aria keeps no peak values the default keys miss; charts show 5-minute averages", "instance", c.src.Name)
	}
}

// servedBy says a metric already comes from a configured key that had
// numbers this cycle (the collector).
func (c *Client) servedBy(has func(key string) bool) func(string) bool {
	return func(metric string) bool {
		for _, k := range c.src.Aria.StatKeys {
			if MetricName(k) == metric && has(k) {
				return true
			}
		}
		return false
	}
}

// configuredPeaks names the configured peak keys this VM lists, for the
// probe line: " (configured: virtualDisk|writeLatency_peak)".
func configuredPeaks(keys []string, listed map[string]bool) string {
	var on []string
	for _, k := range keys {
		if strings.Contains(strings.ToLower(k), "peak") && listed[k] {
			on = append(on, k)
		}
	}
	if len(on) == 0 {
		return ""
	}
	return " (configured and listed: " + strings.Join(on, ", ") + ")"
}

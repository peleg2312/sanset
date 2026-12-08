package api

import (
	"fmt"
	"strings"
)

// Average I/O size and read share (docs/diagnosis.md), from numbers the
// sources already report in calls SANset makes anyway:
//
//	PowerMax storage group  HostMBs / HostIOs, HostReads / HostWrites (Unisphere StorageGroup category)
//	NetApp LUN              Harvest lun_read_data + lun_write_data / lun_read_ops + lun_write_ops
//	PowerFlex volume        read + write bytes per second / read + write IOPS (userDataRead/WriteBwc)

// largeIOKB: an average I/O this big or bigger is "large": each I/O moves
// more data, so it takes longer even when the array is not busy.
const largeIOKB = 64.0

// IOMix is an object's average I/O size and read share, 15-minute averages.
type IOMix struct {
	IOKB    *float64 `json:",omitempty"` // KB per I/O
	ReadPct *float64 `json:",omitempty"` // reads, % of I/Os
}

// mixSrc names the metrics one platform's mix comes from. A "|" sums names.
type mixSrc struct {
	ops, bytes, reads, writes string
	bytesPer                  float64 // what one unit of the bytes metric is, in bytes
}

var (
	pmaxMix = mixSrc{"sanset_powermax_storage_group_host_ios", "sanset_powermax_storage_group_host_mbs",
		"sanset_powermax_storage_group_host_reads", "sanset_powermax_storage_group_host_writes", 1 << 20}
	naMix = mixSrc{"lun_read_ops|lun_write_ops", "lun_read_data|lun_write_data", "lun_read_ops", "lun_write_ops", 1}
	pfMix = mixSrc{"sanset_powerflex_volume_read_iops|sanset_powerflex_volume_write_iops",
		"sanset_powerflex_volume_read_bytes_per_second|sanset_powerflex_volume_write_bytes_per_second",
		"sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops", 1}
)

// queries are the four reads (ops, bytes, reads, writes) for the objects sel
// matches ("{label=~...}"), summed by the labels in by.
func (m mixSrc) queries(by, sel string) [4]string {
	q := func(names string) string {
		return fmt.Sprintf("sum by (%s) (avg_over_time({__name__=~%q,%s[15m]))", by, names, strings.TrimPrefix(sel, "{"))
	}
	return [4]string{q(m.ops), q(m.bytes), q(m.reads), q(m.writes)}
}

// mix works out object k's numbers from the four reads. Pure, for tests.
func (m mixSrc) mix(v [4]map[string]float64, k string) IOMix {
	var out IOMix
	if ops := v[0][k]; ops > 0 {
		if b, ok := v[1][k]; ok {
			// Under one 512-byte sector per I/O is a unit or counter mismatch (a source that sends
			// no bytes metric, or blocks for bytes), not a real size: leave it out rather than say "0.0 KB".
			if kb := b * m.bytesPer / 1024 / ops; kb >= 0.5 {
				out.IOKB = &kb
			}
		}
	}
	r, okR := v[2][k]
	w, okW := v[3][k]
	if okR && okW && r+w > 0 {
		p := 100 * r / (r + w)
		out.ReadPct = &p
	}
	return out
}

// load runs the four reads side by side through try and returns each
// object's mix by key. A failed read only leaves its numbers out.
func (m mixSrc) load(try func(string, func(map[string]string) string) map[string]float64, by, sel string, key func(map[string]string) string) func(string) IOMix {
	qs := m.queries(by, sel)
	var v [4]map[string]float64
	all(
		func() { v[0] = try(qs[0], key) },
		func() { v[1] = try(qs[1], key) },
		func() { v[2] = try(qs[2], key) },
		func() { v[3] = try(qs[3], key) },
	)
	return func(k string) IOMix { return m.mix(v, k) }
}

// ioSizeCheck is the diagnosis row for an object's I/O size, with its read
// share in the note. Large I/O is a warning only while the object is slow
// (latency warn or bad): then it is a likely reason, else just a fact.
func ioSizeCheck(m IOMix, latState string) Check {
	c := Check{Label: "I/O size", Unit: "KB", Now: m.IOKB, State: stateOf(m.IOKB)}
	if m.ReadPct != nil {
		c.Note = fmt.Sprintf("%.0f%% reads", *m.ReadPct)
	}
	if m.IOKB != nil && *m.IOKB >= largeIOKB && (latState == "warn" || latState == "bad") {
		c.State = "warn"
		c.Note = strings.TrimPrefix(c.Note+"; large I/O, latency per I/O is higher", "; ")
	}
	return c
}

// largeIOText is the sentence a verdict adds when the slow object's I/O is large.
func largeIOText(c *Check) string {
	if c == nil || c.State != "warn" || c.Now == nil {
		return ""
	}
	return fmt.Sprintf(" Its I/O is large (%.0f KB on average): latency per I/O is higher.", *c.Now)
}

package sim

import (
	"fmt"
	"strconv"
)

// PowerFlex per-SDC QoS limits (mappedSdcInfo limitIops / limitBwInMbps):
// volumes hashing to 1 in 12, plus the second volume of every system (so a
// small estate has some), carry a limit on their first SDC mapping. On the
// bad day one of them runs at about 97% of its IOPS limit.

// PFVolumeLimit is the per-SDC limit of a volume: IOPS 2000-10000, and on
// one in three of them MB/s 200-800 (0 = none). ok false: no limit.
func (e *Estate) PFVolumeLimit(idx, n int) (iops, mbs int, ok bool) {
	if n >= e.Scale.PFVolumes { // snapshots are mapped to nothing
		return 0, 0, false
	}
	id := PFVolumeID(idx, n)
	if n != 1 && fnvIdx(id+"#qos", 12) != 0 {
		return 0, 0, false
	}
	iops = 2000 + 1000*fnvIdx(id+"#qos/iops", 9)
	if fnvIdx(id+"#qos/bw", 3) == 0 {
		mbs = 200 + 100*fnvIdx(id+"#qos/mbs", 7)
	}
	return iops, mbs, true
}

// pfQoSHotSystem is the PowerFlex system whose second volume runs near its
// IOPS limit on the bad day (not the rebuilding one).
func (e *Estate) pfQoSHotSystem() int { return min(1, e.Scale.PowerFlex-1) }

// PFQoSHot says whether the volume (by id) runs at about 97% of its IOPS
// limit: the bad day, system pfQoSHotSystem, volume 1. Returns the limit.
func (e *Estate) PFQoSHot(idx int, id string) (int, bool) {
	if !e.Bad.On || idx != e.pfQoSHotSystem() || id != PFVolumeID(idx, 1) {
		return 0, false
	}
	iops, _, ok := e.PFVolumeLimit(idx, 1)
	return iops, ok
}

// pfQoSHotIOPS is the per-direction IOPS of the hot volume (read and write
// share 97% of the limit).
func pfQoSHotIOPS(limit int) float64 { return float64(limit) * 0.97 / 2 }

// pfAddLimit puts the volume's limit on its first mapping. A 3.6 gateway
// (one system in three) sends the numbers as strings, and one volume in two
// there its bandwidth as bandwidthLimitInKbps.
func (e *Estate) pfAddLimit(idx, n int, maps []any) {
	iops, mbs, ok := e.PFVolumeLimit(idx, n)
	if !ok || len(maps) == 0 {
		return
	}
	m, _ := maps[0].(map[string]any)
	if m == nil {
		return
	}
	if idx%3 == 0 && !e.PFIsGen2(idx) {
		m["limitIops"], m["limitBwInMbps"] = strconv.Itoa(iops), strconv.Itoa(mbs)
		if mbs > 0 && n%2 == 1 {
			delete(m, "limitBwInMbps")
			m["bandwidthLimitInKbps"] = mbs * 1024
		}
		return
	}
	m["limitIops"], m["limitBwInMbps"] = iops, mbs
}

// pfCoolIOPS caps a limited volume that is not the hot one well under its
// limit (35% per direction, 70% together), so only the planted volume reads
// near its IOPS limit, whatever the minute's noise.
func (e *Estate) pfCoolIOPS(idx int, id string, perDir float64) float64 {
	var i, v int
	if _, err := fmt.Sscanf(id, "4a1b%04x%08x", &i, &v); err != nil || i != idx || v < 1 {
		return perDir
	}
	lim, _, ok := e.PFVolumeLimit(idx, v-1)
	if !ok || lim <= 0 {
		return perDir
	}
	return min(perDir, float64(lim)*0.35)
}

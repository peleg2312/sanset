package api

import (
	"fmt"
	"strings"
)

// naLunWhy fills what the LUN page's "Why" sentence names for a NetApp LUN
// (web/src/pages/LunPage.tsx why()): the delay center where ONTAP spends the
// most time and the share of writes that are not 4 KB aligned. Two instant
// reads of stored Harvest numbers, no source call. Not in a detective game
// day: SANset's reading is the answer there.
func (s *Server) naLunWhy(v *VolumeHealth, vol string, try func(string, func(map[string]string) string) map[string]float64) {
	if s.gameBlind || v.Name == "" {
		return
	}
	lsel := fmt.Sprintf("{cluster=%q,volume=%q,lun=%q}", v.System, vol, v.Name)
	if m := try("max(avg_over_time(lun_write_partial_blocks"+lsel+"[15m]))", func(map[string]string) string { return "" }); m != nil {
		if x, ok := m[""]; ok {
			x = round2(x)
			v.Misaligned = &x
		}
	}
	vsel := fmt.Sprintf("cluster=%q,volume=%q", v.System, vol)
	m := try(`max by (resource) (avg_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",`+vsel+`}[15m])) / 1000`,
		func(l map[string]string) string { return l["resource"] })
	best, bestMs := "", 0.0
	for r, ms := range m {
		if ms > bestMs || ms == bestMs && r < best {
			best, bestMs = r, ms
		}
	}
	if best != "" && bestMs > 0 {
		_, name := delayCenter(best)
		ms := round2(bestMs)
		v.Delay, v.DelayMs = strings.TrimSpace(name), &ms
	}
}

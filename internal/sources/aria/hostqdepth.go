package aria

import (
	"fmt"
	"github.com/peleg2312/sanset/internal/probe"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Device queue depth per LUN on each ESXi host (DQLEN): Aria's host disk
// metric disk:<naa>|maxQueueDepth_average ("Disk|Maximum Queue Depth",
// Aria Operations 8.12 host system metrics). It is configuration more than
// performance (the HBA driver's LUN queue depth, lowered by adaptive
// queuing), so it is asked once an hour in the same host stats queries,
// kept, and re-sent every cycle as sanset_esx_lun_queue_depth (no-gap
// rule 1). Only when the learning host lists the key (instanced disk
// metrics are off in Aria's default policy); never a call of its own.

const (
	depthStat   = "maxqueuedepth_average"
	depthMetric = "sanset_esx_lun_queue_depth"
	depthEvery  = time.Hour
)

// depthKeyFrom finds the queue depth key among one host's stat keys: zero
// when the host lists none.
func depthKeyFrom(stats []string) keyRef {
	for _, s := range stats {
		g, inst, st := splitKey(s)
		lg := strings.ToLower(g)
		if inst != "" && (lg == "disk" || lg == "storagedevice") && strings.ToLower(st) == depthStat {
			return keyRef{g, st}
		}
	}
	return keyRef{}
}

// depthKeys are the queue depth keys of a batch's LUNs, when this cycle asks for them.
func (k hostKeys) depthKeys(naas map[string]bool) []string {
	if !k.depthOn || k.depth.stat == "" {
		return nil
	}
	out := make([]string, 0, len(naas))
	for n := range naas {
		out = append(out, k.depth.of(n))
	}
	return out
}

// isDepth says whether a stat key (group|stat, lower case) is the queue depth key.
func (k hostKeys) isDepth(gk string) bool {
	return k.depth.stat != "" && gk == strings.ToLower(k.depth.group+"|"+k.depth.stat)
}

// takeDepth moves the queue depth samples out of a stats answer's samples
// into the kept values (newest wins); the rest are returned.
func (h *hostCol) takeDepth(in []metrics.Sample) []metrics.Sample {
	out := in[:0]
	for _, x := range in {
		if x.Name != depthMetric {
			out = append(out, x)
			continue
		}
		if h.depth == nil {
			h.depth = map[[3]string]float64{}
		}
		var k [3]string
		for _, l := range x.Labels {
			switch l.Name {
			case "vc":
				k[0] = l.Value
			case "host":
				k[1] = l.Value
			case "naa":
				k[2] = l.Value
			}
		}
		h.depth[k] = x.Value
	}
	return out
}

// depthState re-sends every kept queue depth with the cycle time.
func (h *hostCol) depthState(now time.Time, instance string) []metrics.Sample {
	out := make([]metrics.Sample, 0, len(h.depth))
	for k, v := range h.depth {
		out = append(out, metrics.NewSample(depthMetric, v, now, metrics.L("vc", k[0]), metrics.L("host", k[1]),
			metrics.L("naa", k[2]), metrics.L("instance", instance)))
	}
	return out
}

// depthDue: the hourly cycle that also asks for the queue depth.
func (h *hostCol) depthDue(now time.Time) bool {
	return h.depthAt.IsZero() || now.Sub(h.depthAt) >= depthEvery
}

// probeDepth is the probe's row for the queue depth key.
func probeDepth(rec *probe.Recorder, k hostKeys, got []metrics.Sample) {
	if k.depth.stat == "" {
		rec.R.Check(probe.Info, "aria LUN queue depth", "not listed: the host has no disk:<naa>|maxQueueDepth_average (Disk|Maximum Queue Depth, an instanced metric off in Aria's default policy). The diagnosis cannot say a LUN's queue depth is too small; QAVG still shows time in ESXi's queue")
		return
	}
	n := 0
	for _, x := range got {
		if x.Name == depthMetric {
			n++
		}
	}
	if n == 0 {
		rec.R.Check(probe.Warn, "aria LUN queue depth", "listed as "+k.depth.of("<naa>")+" but the stats query returned none")
		return
	}
	rec.R.Check(probe.Info, "aria LUN queue depth", fmt.Sprintf("%d samples (%s): asked once an hour with the host stats, re-sent every cycle as %s", n, k.depth.of("<naa>"), depthMetric))
}

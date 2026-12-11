package unisphere

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// How one array's performance numbers were read this cycle
// (sanset_powermax_perf_source, value).
const (
	ViaPoll      = 0 // REST (per category or the 10.5 bulk read)
	ViaTelemetry = 1 // the array's own stream
	ViaFallback  = 2 // telemetry chosen, the stream stopped: REST
	ViaWaiting   = 3 // telemetry chosen, nothing received yet (or not usable yet): REST
)

// PerfSourceMetric: {array, instance, mode} = Via*.
const PerfSourceMetric = "sanset_powermax_perf_source"

// TelemetryAgeMetric: {array, instance} = seconds since the array's last push.
const TelemetryAgeMetric = "sanset_powermax_telemetry_age_seconds"

// telPlan is the decision for one array in one cycle.
type telPlan struct {
	mode string
	via  int
	why  string
	pre  map[string]CategoryMetrics // categories served from the stream
}

// below105 says whether the array's PowerMaxOS is known to be older than
// 10.5. Unisphere reports ucode as "5978.711.711" (PowerMaxOS 5978: below 10)
// or "6079.x" (every 10.x release: unknown), some releases "10.5.0.x".
func below105(ucode string) (below, known bool) {
	u := strings.TrimSpace(ucode)
	if u == "" {
		return false, false
	}
	parts := strings.Split(u, ".")
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false, false
	}
	switch {
	case major >= 5000 && major < 6079: // 5876, 5977, 5978: PowerMaxOS / HYPERMAX before 10
		return true, true
	case major >= 6079:
		return false, false
	case major < 10:
		return true, true
	case major > 10:
		return false, true
	}
	if len(parts) < 2 {
		return false, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false, false
	}
	return minor < 5, true
}

// telemetryPlan decides where array a's numbers come from this cycle.
// refill: the gap checker asked for history, which only REST has.
func (col *Collector) telemetryPlan(a string, now time.Time, refill bool) telPlan {
	src := col.c.src
	p := telPlan{mode: src.Unisphere.PerfSourceFor(a), via: ViaPoll}
	if p.mode == config.PerfPoll {
		return p
	}
	wantTel := p.mode == config.PerfTelemetry
	if below, known := below105(col.info[a].Ucode); below && known {
		p.why = "PowerMaxOS " + col.info[a].Ucode + " is below 10.5: polled"
		return p
	}
	if col.Tel == nil {
		if wantTel {
			p.via, p.why = ViaWaiting, "the collector has no telemetry receiver (collector.telemetry.listen): polled"
		}
		return p
	}
	st, seen := col.Tel.Status(a)
	if !seen {
		if wantTel {
			p.via, p.why = ViaWaiting, "no telemetry received from this array yet: polled"
		}
		return p
	}
	step := st.Step
	if step <= 0 {
		step = src.Interval.Duration
	}
	if age := now.Sub(st.LastRecv); age > 2*step {
		p.via, p.why = ViaFallback, fmt.Sprintf("no telemetry for %s (over 2 intervals of %s): polled until it comes back", age.Round(time.Second), step)
		return p
	}
	if refill {
		p.why = "refill asked by the gap checker: polled"
		return p
	}
	pre := col.Tel.take(a, func(cat string) time.Time { return col.lastEnd[a+"/"+cat] })
	var uncovered []string
	for cat := range pre {
		last := col.lastEnd[a+"/"+cat]
		// The stream must reach back to the last stored interval, or the
		// interval in between would be lost: REST refills it this cycle
		// (start, restart, failover, a stream that stopped and resumed).
		if last.IsZero() || st.Since.After(last.Add(step+step/2)) {
			delete(pre, cat)
			uncovered = append(uncovered, cat)
		}
	}
	if len(pre) == 0 {
		p.via, p.why = ViaWaiting, "telemetry is coming in; the first cycle polls to close the gap before it"
		return p
	}
	p.via, p.pre = ViaTelemetry, pre
	if len(uncovered) > 0 {
		p.why = "telemetry; polled to close a gap: " + strings.Join(uncovered, ", ")
	}
	return p
}

// telemetryState writes the decision and reports a fallback on Sources.
func (col *Collector) telemetryState(a string, p telPlan, now time.Time, labels []metrics.Label) []metrics.Sample {
	src := col.c.src
	if p.mode == config.PerfPoll && col.Tel == nil {
		return nil // nothing to say: the default, no receiver
	}
	out := []metrics.Sample{metrics.NewSample(PerfSourceMetric, float64(p.via), now, append(labels, metrics.L("mode", p.mode))...)}
	if st, ok := col.Tel.Status(a); ok {
		out = append(out, metrics.NewSample(TelemetryAgeMetric, now.Sub(st.LastRecv).Seconds(), now, labels...))
		if len(st.Unmapped) > 0 {
			sources.Problem(config.TypeUnisphere, src.Name, "telemetry_unmapped", "array "+a+": metrics SANset cannot place (dropped): "+strings.Join(st.Unmapped, ", "))
		}
	}
	switch p.via {
	case ViaFallback:
		sources.Problem(config.TypeUnisphere, src.Name, "telemetry_fallback", "array "+a+": "+p.why)
	case ViaWaiting:
		if p.mode == config.PerfTelemetry {
			sources.Problem(config.TypeUnisphere, src.Name, "telemetry_waiting", "array "+a+": "+p.why)
		}
	}
	return out
}

package demo

import (
	"fmt"
	"sort"
	"strings"
)

// PowerMax 10.5 telemetry (docs/powermax-telemetry.md): unis02's arrays
// stream their numbers (setting telemetry), one of them stopped 14 minutes
// ago and is read from Unisphere again (fallback); unis04 is on auto, half
// its arrays stream, one has its own setting poll. The other servers poll.

// TelemetrySetting is the demo's setting for one Unisphere source: the mode
// ("" = poll) and per-array overrides.
func (e *Estate) TelemetrySetting(source string) (string, map[string]string) {
	switch source {
	case "unis02":
		return "telemetry", nil
	case "unis04":
		arr := e.arraysOf(source)
		if len(arr) > 1 {
			return "auto", map[string]string{arr[1]: "poll"}
		}
		return "auto", nil
	}
	return "", nil
}

// TelemetryYAML is the setting as config.yaml flow-map text for sanset-demo
// ("" when the source polls).
func (e *Estate) TelemetryYAML(source string) string {
	mode, over := e.TelemetrySetting(source)
	if mode == "" {
		return ""
	}
	s := ", unisphere: {perf_source: " + mode
	if len(over) > 0 {
		var parts []string
		for a, m := range over {
			parts = append(parts, fmt.Sprintf("%q: %s", a, m))
		}
		sort.Strings(parts)
		s += ", perf_source_arrays: {" + strings.Join(parts, ", ") + "}"
	}
	return s + "}"
}

func (e *Estate) arraysOf(source string) []string {
	var out []string
	for _, a := range e.Arrays {
		if e.unisphereOf(a) == source {
			out = append(out, a)
		}
	}
	return out
}

// telemetryVia: how the last cycle read the array (0 poll, 1 telemetry,
// 2 fallback, 3 waiting, as unisphere.Via*), its mode, and the stream's age
// in seconds (-1: no stream).
func (e *Estate) telemetryVia(array string) (via float64, mode string, age float64) {
	src := e.unisphereOf(array)
	mode, over := e.TelemetrySetting(src)
	if m, ok := over[array]; ok {
		mode = m
	}
	arr := e.arraysOf(src)
	i := 0
	for j, a := range arr {
		if a == array {
			i = j
		}
	}
	switch {
	case mode == "telemetry" && i == 0:
		return 2, mode, 14 * 60
	case mode == "telemetry", mode == "auto" && i%2 == 0:
		return 1, mode, float64(40 + 17*i%150)
	case mode == "auto":
		return 0, mode, -1
	case mode == "poll" && src == "unis04":
		return 0, mode, float64(55 + 9*i) // streams, but its own setting is poll
	}
	return 0, "poll", -1
}

func (m *Metrics) telemetrySeries(name string) ([]gen, bool) {
	if name != "sanset_powermax_perf_source" && name != "sanset_powermax_telemetry_age_seconds" {
		return nil, false
	}
	var out []gen
	for _, a := range m.E.Arrays {
		src := m.E.unisphereOf(a)
		if mode, _ := m.E.TelemetrySetting(src); mode == "" {
			continue // poll and no receiver: the collector writes nothing
		}
		via, mode, age := m.E.telemetryVia(a)
		if name == "sanset_powermax_perf_source" {
			out = append(out, gen{labels: map[string]string{"array": a, "instance": src, "mode": mode}, f: func(float64) float64 { return via }})
		} else if age >= 0 {
			out = append(out, gen{labels: map[string]string{"array": a, "instance": src}, f: func(float64) float64 { return age }})
		}
	}
	return out, true
}

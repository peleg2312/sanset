package api

// PowerMax 10.5 telemetry intake (docs/powermax-telemetry.md): per array,
// the chosen setting (unisphere.perf_source and its per-array overrides),
// how the last cycle actually read it (stream, poll, fallback, waiting) and
// how old the stream is. Settings come from the live config; the state from
// the collector's series (sanset_powermax_perf_source,
// sanset_powermax_telemetry_age_seconds); names SANset could not place
// from the collector's hub when it answers.
//
//	GET /api/powermax/telemetry

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// TelemetryRow is one array.
type TelemetryRow struct {
	Instance string
	Array    string
	Mode     string   // the setting: poll, telemetry, auto
	Override bool     // the array has its own setting
	Via      string   // last cycle: telemetry, poll, fallback, waiting; "" = not read yet
	Age      *float64 `json:",omitempty"` // seconds since the array's last push
	Ucode    string   `json:",omitempty"`
	Note     string   `json:",omitempty"`
	Unmapped []string `json:",omitempty"`
}

type telemetryResp struct {
	Receiver *bool  `json:",omitempty"` // the collector's receiver runs (nil: collector not asked)
	Listen   string `json:",omitempty"`
	Counts   map[string]int
	// Off: telemetry is not in use (every array's setting is poll and no
	// receiver runs): the Sources page hides the table (docs/powermax-telemetry.md).
	Off   bool `json:",omitempty"`
	Rows  []TelemetryRow
	Help  string
	Error string `json:",omitempty"`
}

const telemetryHelp = "PowerMaxOS 10.5 arrays can stream their performance numbers with OpenTelemetry. Choose per Unisphere server (and per array) in Settings > Sources: poll (Unisphere REST, the default), telemetry (the array's stream; Unisphere again when it stops for two intervals) or auto (the stream where a 10.5 array sends one). Arrays below 10.5 always poll. The storage team points the array at the collector's receiver; SANset changes nothing on the array."

func (s *Server) telemetryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/powermax/telemetry", s.pmaxTelemetry)
}

var viaNames = map[float64]string{unisphere.ViaPoll: "poll", unisphere.ViaTelemetry: "telemetry", unisphere.ViaFallback: "fallback", unisphere.ViaWaiting: "waiting"}

func (s *Server) pmaxTelemetry(w http.ResponseWriter, r *http.Request) {
	resp, err := s.telCache.getTTL("all", time.Minute, func() (telemetryResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.loadTelemetry(ctx), nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) loadTelemetry(ctx context.Context) telemetryResp {
	out := telemetryResp{Counts: map[string]int{}, Rows: []TelemetryRow{}, Help: telemetryHelp}
	srcs := map[string]config.Source{}
	for _, src := range s.sourceList() {
		if src.Type == config.TypeUnisphere && !src.Disabled {
			srcs[src.Name] = src
		}
	}
	rows := map[string]*TelemetryRow{} // instance/array
	row := func(inst, arr string) *TelemetryRow {
		k := inst + "/" + arr
		if rows[k] == nil {
			src := srcs[inst]
			r := &TelemetryRow{Instance: inst, Array: arr, Mode: src.Unisphere.PerfSourceFor(arr)}
			for a := range src.Unisphere.PerfSourceArrays {
				if strings.TrimLeft(a, "0") == strings.TrimLeft(arr, "0") {
					r.Override = true
				}
			}
			rows[k] = r
		}
		return rows[k]
	}
	if s.Metrics == nil {
		out.Error = "metrics store not configured"
		return out
	}
	key := func(l map[string]string) string {
		return l["instance"] + "/" + l["array"] + "/" + l["mode"] + "/" + l["ucode"]
	}
	parts := func(k string) []string { return strings.SplitN(k, "/", 4) }
	var arrays, via, age, info map[string]float64
	var errs []string
	parallel(
		func() {
			var err error
			if arrays, err = s.instant(ctx, `max by (instance, array) (last_over_time(sanset_powermax_volumes[1h]))`, key); err != nil {
				errs = append(errs, err.Error())
			}
		},
		func() {
			via, _ = s.instant(ctx, `max by (instance, array, mode) (last_over_time(sanset_powermax_perf_source[15m]))`, key)
		},
		func() {
			age, _ = s.instant(ctx, `max by (instance, array) (last_over_time(sanset_powermax_telemetry_age_seconds[15m]))`, key)
		},
		func() {
			info, _ = s.instant(ctx, `max by (instance, array, ucode) (last_over_time(sanset_powermax_array_info[2h]))`, key)
		},
	)
	if len(errs) > 0 {
		out.Error = errs[0]
	}
	polled := map[string]bool{} // instance/array with inventory read from Unisphere
	for k := range arrays {
		p := parts(k)
		if _, ok := srcs[p[0]]; ok {
			row(p[0], p[1])
			polled[p[0]+"/"+p[1]] = true
		}
	}
	for k, v := range via {
		p := parts(k)
		if _, ok := srcs[p[0]]; !ok {
			continue
		}
		r := row(p[0], p[1])
		if p[2] == r.Mode || r.Via == "" { // a series from before a setting change loses to the current one
			r.Via = viaNames[v]
		}
	}
	for k, v := range age {
		p := parts(k)
		if _, ok := srcs[p[0]]; ok {
			v := v
			row(p[0], p[1]).Age = &v
		}
	}
	for k := range info {
		p := parts(k)
		if r := rows[p[0]+"/"+p[1]]; r != nil {
			r.Ucode = p[3]
		}
	}
	// The hub's view: names it could not place (best effort; no collector in the demo).
	if s.CollectorURL != "" {
		var st struct {
			On     bool
			Listen string
			Arrays []unisphere.TelStatus
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if err := s.collectorGet(cctx, "/status/telemetry", url.Values{}, &st); err == nil {
			on := st.On
			out.Receiver, out.Listen = &on, st.Listen
			for _, a := range st.Arrays {
				for _, r := range rows {
					if strings.TrimLeft(r.Array, "0") == strings.TrimLeft(a.Array, "0") {
						r.Unmapped = a.Unmapped
					}
				}
			}
		}
		cancel()
	}
	out.Off = out.Receiver == nil || !*out.Receiver
	for _, r := range rows {
		if r.Mode != config.PerfPoll {
			out.Off = false
		}
		if r.Via == "" && r.Mode == config.PerfPoll && polled[r.Instance+"/"+r.Array] && (out.Receiver == nil || !*out.Receiver) {
			// Poll mode without a receiver writes no perf-source series
			// (telcycle.go: nothing to say): the array is polled, not unread.
			r.Via = "poll"
		}
		r.Note = telemetryNote(*r)
		out.Counts[cmpOr(r.Via, "unread")]++
		out.Rows = append(out.Rows, *r)
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Instance != b.Instance {
			return a.Instance < b.Instance
		}
		return a.Array < b.Array
	})
	return out
}

// telemetryNote says in plain words what the row means.
func telemetryNote(r TelemetryRow) string {
	ageText := ""
	if r.Age != nil {
		ageText = " (last push " + shortDur(time.Duration(*r.Age)*time.Second) + " ago)"
	}
	switch r.Via {
	case "telemetry":
		return "Numbers from the array's own stream" + ageText + "; no performance calls to Unisphere."
	case "fallback":
		return "The stream stopped" + ageText + ": read from Unisphere until it comes back, with no gap."
	case "waiting":
		if r.Age != nil {
			return "The stream started" + ageText + "; this cycle read Unisphere to close the gap before it."
		}
		return "Telemetry is chosen but nothing came from this array yet: read from Unisphere. Point the array's OpenTelemetry export at the collector's receiver."
	case "poll":
		if r.Mode != config.PerfPoll {
			if r.Age == nil {
				return "No stream from this array (below 10.5, or not pointed at SANset): read from Unisphere."
			}
			return "Read from Unisphere" + ageText + "."
		}
		return "Read from Unisphere (setting: poll)."
	}
	return "Not read yet."
}

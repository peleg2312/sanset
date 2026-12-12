package api

import (
	"context"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
)

// The demo estate: unis02 streams (one array fell back to polling), unis04
// is on auto (half stream, one array set to poll), the others poll.
func TestDemoTelemetry(t *testing.T) {
	e := demo.Build(demo.Full)
	var srcs []config.Source
	for _, n := range []string{"unis01", "unis02", "unis03", "unis04", "unis05"} {
		s := config.Source{Name: n, Type: config.TypeUnisphere}
		s.Unisphere.PerfSource, s.Unisphere.PerfSourceArrays = e.TelemetrySetting(n)
		srcs = append(srcs, s)
	}
	srv := &Server{Metrics: &VMClient{Direct: &demo.Metrics{E: e}}, Sources: srcs}
	h := srv.Handler()
	var r telemetryResp
	if code := get(t, h, "/api/powermax/telemetry", &r); code != 200 {
		t.Fatalf("telemetry: %d", code)
	}
	if r.Counts["telemetry"] == 0 || r.Counts["fallback"] != 1 || r.Counts["poll"] == 0 {
		t.Fatalf("counts %v", r.Counts)
	}
	over := 0
	for _, x := range r.Rows {
		if x.Instance != "unis02" && x.Instance != "unis04" {
			t.Errorf("row of a polling server: %+v", x)
		}
		if x.Via == "fallback" && (x.Instance != "unis02" || x.Age == nil || !strings.Contains(x.Note, "stopped")) {
			t.Errorf("fallback row %+v", x)
		}
		if x.Override {
			over++
			if x.Mode != "poll" || x.Via != "poll" {
				t.Errorf("override row %+v", x)
			}
		}
		if x.Note == "" {
			t.Errorf("no note: %+v", x)
		}
	}
	if over != 1 {
		t.Errorf("%d override rows", over)
	}
	text, isErr, err := srv.RunTool(context.Background(), "powermax_telemetry", map[string]any{"via": "fallback"})
	if err != nil || isErr || !strings.Contains(text, `"fallback"`) || strings.Contains(text, `"Via":"telemetry"`) {
		t.Errorf("tool: %v %v %s", err, isErr, text)
	}
}

func TestPerfSourceIn(t *testing.T) {
	m, o := perfSourceIn(SourceSetting{PerfSource: " Poll ", PerfSourceArrays: map[string]string{"": "poll", "0001": " Telemetry ", "0002": ""}})
	if m != "" || len(o) != 1 || o["0001"] != "telemetry" {
		t.Errorf("%q %v", m, o)
	}
	m, o = perfSourceIn(SourceSetting{PerfSource: "auto"})
	if m != "auto" || o != nil {
		t.Errorf("%q %v", m, o)
	}
	// Through the screen's round trip: saved, read back, shown.
	src, err := fromSetting(SourceSetting{Name: "u", Type: config.TypeUnisphere, URL: "https://u", PerfSource: "telemetry",
		PerfSourceArrays: map[string]string{"000197900001": "poll"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if src.Unisphere.PerfSourceFor("197900001") != "poll" || src.Unisphere.PerfSourceFor("000197900002") != "telemetry" {
		t.Errorf("saved %+v", src.Unisphere)
	}
	if back := toSetting(src); back.PerfSource != "telemetry" || back.PerfSourceArrays["000197900001"] != "poll" {
		t.Errorf("shown %+v", back)
	}
	// A wrong mode is refused by the config check.
	cfg := &config.Config{Sources: []config.Source{src}}
	cfg.Sources[0].Unisphere.PerfSource = "stream"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "perf_source") {
		t.Errorf("validate: %v", err)
	}
}

// Every Unisphere set to poll and no receiver: the collector writes no
// perf-source series (telcycle.go), so every array read "not read yet".
// Telemetry is off: the answer says so (the page hides the table) and the
// arrays that were read are "poll", not unread.
func TestTelemetryOffInPollMode(t *testing.T) {
	e := demo.Build(demo.Full)
	var srcs []config.Source
	for _, n := range []string{"unis01", "unis02", "unis03", "unis04", "unis05"} {
		srcs = append(srcs, config.Source{Name: n, Type: config.TypeUnisphere})
	}
	srv := &Server{Metrics: &VMClient{Direct: &demo.Metrics{E: e}}, Sources: srcs}
	r := srv.loadTelemetry(context.Background())
	if len(r.Rows) == 0 {
		t.Fatal("no rows: the demo reads arrays")
	}
	if !r.Off {
		t.Errorf("telemetry not off: %+v", r.Counts)
	}
	if r.Counts["unread"] != 0 {
		t.Errorf("%d arrays not read yet in poll mode: %v", r.Counts["unread"], r.Counts)
	}
	for _, x := range r.Rows {
		if x.Mode == "poll" && x.Via == "" {
			t.Errorf("row %+v", x)
		}
	}
	// One server on telemetry: the table is in use.
	srcs[1].Unisphere.PerfSource = "telemetry"
	srv = &Server{Metrics: &VMClient{Direct: &demo.Metrics{E: e}}, Sources: srcs}
	if r := srv.loadTelemetry(context.Background()); r.Off && len(r.Rows) > 0 {
		t.Error("off with a telemetry server")
	}
}

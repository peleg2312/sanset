package mds

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var healthNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// fixtureOutputs answers every health command from its fixture.
func fixtureOutputs(t *testing.T, refused ...string) []Output {
	files := map[string]string{
		"show system resources": "system_resources.json", "show system internal flash": "system_internal_flash.json",
		"show cores": "cores.json", "show cfs lock": "cfs_lock.json", "show zone status": "zone_status.json",
		"show fcns database local": "fcns_local.json", "show flogi database": "flogi.json", "show module": "module.json",
		"show process creditmon credit-loss-events": "creditmon.json", "show version": "show_version.json",
	}
	var outs []Output
	for _, c := range HealthCommands {
		o := Output{Cmd: c}
		for _, r := range refused {
			if r == c {
				o.Err = errors.New("400 Input CLI command error")
			}
		}
		if o.Err == nil {
			o.Body = body(t, files[c])
		}
		outs = append(outs, o)
	}
	return outs
}

func TestParseHealth(t *testing.T) {
	h := ParseHealth(fixtureOutputs(t), healthNow)
	for k, want := range map[string]float64{
		"cpu_used_pct": 16.5, "mem_used_pct": 65, "mem_status": 0,
		"bootflash_free_pct": 15, "bootflash_free_mb": 572,
		"cores": 2, "cores_7d": 1, "cfs_locks": 1, "zone_locks": 1,
		"fcns_local": 3, "flogi": 3, "fcns_mismatch": 0,
		"module_versions": 1, "modules_bad": 0, "credit_loss_7d": 2,
		"uptime_seconds": 2*86400 + 3*3600 + 4*60 + 5,
	} {
		if got, ok := h.Values[k]; !ok || got != want {
			t.Errorf("%s = %v (%v), want %v", k, got, ok, want)
		}
	}
	for k, want := range map[string]string{
		"cores":      "fcdomain 2026-12-03, snmpd 2026-08-14",
		"cfs":        "device-alias by admin",
		"zone":       "VSAN 20 (cli [netops1])",
		"creditloss": "fc1/5 (2)",
		"uptime":     "Reset Requested by CLI command reload (2026-12-05 06:55)",
	} {
		if h.Details[k] != want {
			t.Errorf("detail %s = %q, want %q", k, h.Details[k], want)
		}
	}
	if len(h.Keys["show system resources"]) == 0 || len(h.Refused) != 0 {
		t.Errorf("keys %v refused %v", h.Keys, h.Refused)
	}
	got := map[string]string{}
	for _, c := range Judge(h.Values, h.Details) {
		got[c.Name] = c.State
		if c.Reason == "" {
			t.Errorf("%s: no reason", c.Name)
		}
	}
	want := map[string]string{"cpu": "pass", "memory": "pass", "bootflash": "warn", "cores": "fail", "locks": "fail",
		"fcns": "pass", "modules": "pass", "creditloss": "warn", "uptime": "warn"}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("check %s = %s, want %s", k, got[k], w)
		}
	}
}

// Table of the judgement rules on values alone.
func TestJudge(t *testing.T) {
	for _, tc := range []struct {
		name, check, want string
		v                 map[string]float64
	}{
		{"cpu busy", "cpu", "fail", map[string]float64{"cpu_used_pct": 95}},
		{"cpu warm", "cpu", "warn", map[string]float64{"cpu_used_pct": 75}},
		{"memory critical status", "memory", "fail", map[string]float64{"mem_used_pct": 50, "mem_status": 2}},
		{"flash full", "bootflash", "fail", map[string]float64{"bootflash_free_pct": 4}},
		{"old core", "cores", "warn", map[string]float64{"cores": 1, "cores_7d": 0}},
		{"no core", "cores", "pass", map[string]float64{"cores": 0}},
		{"cfs only", "locks", "warn", map[string]float64{"cfs_locks": 1, "zone_locks": 0}},
		{"fcns mismatch", "fcns", "warn", map[string]float64{"fcns_local": 2, "flogi": 3, "fcns_mismatch": 1}},
		{"mixed firmware", "modules", "fail", map[string]float64{"module_versions": 2}},
		{"failed module", "modules", "fail", map[string]float64{"module_versions": 1, "modules_bad": 1}},
		{"many credit loss", "creditloss", "fail", map[string]float64{"credit_loss_7d": 12}},
		{"long uptime", "uptime", "pass", map[string]float64{"uptime_seconds": 400 * 86400}},
		{"not read", "cpu", "unknown", map[string]float64{}},
	} {
		for _, c := range Judge(tc.v, nil) {
			if c.Name == tc.check && c.State != tc.want {
				t.Errorf("%s: %s = %s (%s), want %s", tc.name, c.Name, c.State, c.Reason, tc.want)
			}
		}
	}
}

func TestFCNSMismatch(t *testing.T) {
	h := &Health{Values: map[string]float64{}, Details: map[string]string{}}
	compareFCNS(map[int]int{10: 2, 20: 5}, map[int]int{10: 3, 20: 5}, h)
	if h.Values["fcns_mismatch"] != 1 || h.Details["fcns"] != "VSAN 10: 3 FLOGI, 2 in FCNS" {
		t.Errorf("%v %v", h.Values, h.Details)
	}
}

// A refused command leaves only its own checks unknown.
func TestHealthRefused(t *testing.T) {
	h := ParseHealth(fixtureOutputs(t, "show system internal flash", "show process creditmon credit-loss-events"), healthNow)
	for _, c := range Judge(h.Values, h.Details) {
		unknown := c.Name == "bootflash" || c.Name == "creditloss"
		if (c.State == "unknown") != unknown {
			t.Errorf("%s: %s", c.Name, c.State)
		}
	}
	if len(h.Refused) != 2 {
		t.Errorf("refused %v", h.Refused)
	}
	n := 0
	for _, s := range HealthSamples("mds-a1", "A", h) {
		if s.Name == "sanset_mds_health_check" {
			n++
		}
	}
	if n != len(HealthChecks) {
		t.Errorf("%d check samples", n)
	}
}

// Read on the first cycle, then not again until health_every has passed.
// A release whose joined call breaks is asked one by one, and the breaking
// command is left out of the next read.
func TestHealthSchedule(t *testing.T) {
	fs := &fakeSwitch{t: t, breaks: "show cores"}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000 // no need to pace a fake switch
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	if err := col.readHealth(context.Background(), healthNow); err != nil {
		t.Fatal(err)
	}
	// Plus the text asks: the refused command and one whose JSON had no known
	// key, joined (broken again by show cores), then one by one.
	if fs.calls.Load() != int32(1+len(HealthCommands)+3+1) {
		t.Errorf("broken call: %d calls", fs.calls.Load())
	}
	if col.health.Refused["show cores"] == "" || col.health.Values["cpu_used_pct"] != 16.5 {
		t.Errorf("health %+v", col.health)
	}
	n := fs.calls.Load()
	// One joined JSON call without show cores, one text call for it.
	if err := col.readHealth(context.Background(), healthNow.Add(6*time.Hour)); err != nil || fs.calls.Load()-n != 3 { // joined, text for show cores, show clock
		t.Errorf("second read: %v, %d calls", err, fs.calls.Load()-n)
	}
	if !strings.Contains(col.health.Refused["show cores"], "left out") {
		t.Errorf("show cores %q", col.health.Refused["show cores"])
	}

	// Through Cycle: due on the first cycle, not an hour later, due again after 6 h.
	fs2 := &fakeSwitch{t: t}
	srv2 := httptest.NewServer(fs2)
	defer srv2.Close()
	src2 := testSource(t, srv2.URL)
	src2.Budget.MaxCallsPerSecond = 1000
	c2, _ := New(src2, nil)
	col2 := NewCollector(c2, "")
	has := func(r Result) bool {
		for _, s := range r.State {
			if s.Name == "sanset_mds_health_check" {
				return true
			}
		}
		return false
	}
	// Read in the first cycle that has no other slow read (+10 min: the
	// inventory goes first, then the optics), then every 6 h. Its state is
	// sent every cycle in between (the Switch health page reads the last hour).
	for _, step := range []struct {
		after  time.Duration
		read   bool
		series bool
	}{{0, false, false}, {5 * time.Minute, false, false}, {10 * time.Minute, true, true}, {time.Hour, false, true},
		{5 * time.Hour, false, true}, {5*time.Hour + 30*time.Minute, false, true}} {
		at := healthNow.Add(step.after)
		r, _ := col2.Cycle(context.Background(), at)
		if read := col2.healthAt.Equal(at); read != step.read || has(r) != step.series {
			t.Errorf("+%v: health read %v sent %v, want %v %v", step.after, read, has(r), step.read, step.series)
		}
		for _, s := range r.State {
			if s.Name == "sanset_mds_health_check" && !s.Time.Equal(at) {
				t.Errorf("+%v: health sample at %v, want the cycle time", step.after, s.Time)
			}
		}
	}
	// Due again 6 h after the read: within three cycles (inventory and optics go first).
	read := false
	for k := 0; k < 3 && !read; k++ {
		at := healthNow.Add(6*time.Hour + time.Duration(10+5*k)*time.Minute)
		col2.Cycle(context.Background(), at)
		read = col2.healthAt.Equal(at)
	}
	if !read {
		t.Error("health not read again after 6 h")
	}
	// Not read for over 2 intervals + 1 h: no longer sent as current.
	col2.healthTried = healthNow.Add(30 * time.Hour) // no new read
	if r, _ := col2.Cycle(context.Background(), healthNow.Add(20*time.Hour)); has(r) {
		t.Error("health from 14 h ago still sent")
	}
}

func TestParseSwitchTime(t *testing.T) {
	for _, s := range []string{"Thu Dec  3 10:11:12 2026", "2026-12-03 10:11:12", "Dec 3 10:11:12 2026", "2026-12-03T10:11:12Z"} {
		if got, ok := parseSwitchTime(s); !ok || got.Day() != 3 || got.Hour() != 10 {
			t.Errorf("%q: %v %v", s, got, ok)
		}
	}
}

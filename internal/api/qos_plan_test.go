package api

import (
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The script's helpers, by its own examples.
func TestPlanScriptParity(t *testing.T) {
	for _, c := range [][2]float64{{1234, 1500}, {1000, 1000}, {760, 800}, {2600, 3000}, {7000, 7500}, {81, 100}} {
		if got := niceUp(c[0]); got != c[1] {
			t.Errorf("niceUp(%v) = %v, want %v", c[0], got, c[1])
		}
	}
	// normal_top: 7+ days drop only far-out days; 3-6 days drop the top one only if > 3x the next.
	days := []float64{900, 1000, 1100, 950, 1050, 980, 1020, 9000}
	if top, out := normalTop(days); top != 1100 || out != 1 {
		t.Errorf("normalTop = %v, %d", top, out)
	}
	if top, out := normalTop([]float64{100, 120, 400}); top != 120 || out != 1 {
		t.Errorf("few days: %v, %d", top, out)
	}
	if top, out := normalTop([]float64{100, 120, 300}); top != 300 || out != 0 {
		t.Errorf("few days, no drop: %v, %d", top, out)
	}
	// Level change x1.8 lasting 2+ days.
	if k, b, a, ok := findShift([]float64{500, 520, 480, 510, 1200, 1250, 1180}); !ok || k != 4 || b > 520 || a < 1180 {
		t.Errorf("findShift = %d %v %v %v", k, b, a, ok)
	}
	if w := weekendDays(""); !w[time.Friday] || !w[time.Saturday] || w[time.Sunday] {
		t.Errorf("default weekend %v", w)
	}
	if w := weekendDays("sat,sun"); !w[time.Sunday] || w[time.Friday] {
		t.Errorf("sat,sun %v", w)
	}
}

func TestFindRoutine(t *testing.T) {
	wd := func(i int) time.Weekday { return time.Weekday(i % 7) }
	// The busiest moment near 02:00 on 9 of 10 days.
	mod := []int{118, 125, 100, 122, 900, 119, 130, 117, 121, 124}
	p := findRoutine(mod, wd)
	if p == nil || p.Weekly || p.Runs != 9 || math.Abs(float64(p.Mod-120)) > 30 {
		t.Fatalf("daily: %+v", p)
	}
	if !isRun(p, 100, 0) || isRun(p, 900, 0) {
		t.Errorf("isRun")
	}
	// Random times: no job.
	if p := findRoutine([]int{10, 300, 700, 1000, 1300, 200, 600, 900, 1200, 50}, wd); p != nil {
		t.Errorf("random: %+v", p)
	}
	// Weekly: the same weekday and time 4 weeks running.
	w := make([]int, 28)
	for i := range w {
		w[i] = (i * 197) % 1440
	}
	for i := 3; i < 28; i += 7 {
		w[i] = 1320
	}
	if p := findRoutine(w, wd); p == nil || !p.Weekly || p.WD != 3 || p.Runs != 4 {
		t.Errorf("weekly: %+v", p)
	}
	if circMeanMin([]int{1430, 10}) != 0 {
		t.Errorf("circMeanMin across midnight = %d", circMeanMin([]int{1430, 10}))
	}
}

// The three CSVs carry the script's columns first.
func TestPlanCSVColumns(t *testing.T) {
	o := &QoSPlanResp{Tiers: []QoSTier{{No: 1, Limit: 1000, VMs: 1, Active: 1}}, VMs: []QoSPlanVM{{VC: "vc", Name: "vm1", Tier: 1, Limit: 1000, Need: 700,
		Events: []QoSEvent{{Kind: "peak", Day: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Peak: 1600, XUsual: 3, XLimit: 1.6, Above: true}}}}}
	want := map[string]string{
		"tiers":      "tier,limit_iops,vms,active_vms,idle_vms,need_min_iops,need_max_iops,need_max_mbps_info",
		"vms":        "vm,cluster,vm_id,tier,limit_iops,need_iops,need_mbps,idle,days_used,p99_1min_iops,max_1min_iops,max_20s_iops,max_1min_mbps,substantial_peaks,routine_jobs_over_limit,check_tier,level_change,abnormal_days_left_out,provisional,coverage_pct,vcenter,disk,vmdk_file,",
		"exceptions": "vm,cluster,tier,limit_iops,category,above_limit,routine_job,start,end,duration_s,peak_iops,peak_mbps,x_usual_daily_high,x_limit,latency_ms,vcenter,disk",
	}
	for f, head := range want {
		rec := httptest.NewRecorder()
		writePlanCSV(rec, o, f)
		lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
		if !strings.HasPrefix(lines[0], head) || len(lines) != 2 {
			t.Errorf("%s: %q", f, rec.Body.String())
		}
	}
}

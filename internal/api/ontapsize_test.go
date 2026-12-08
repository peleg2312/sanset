package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
)

func TestSizeVolume(t *testing.T) {
	const G = float64(gib)
	for _, c := range []struct {
		name    string
		v       NetAppVol
		dir     string
		change  float64 // GiB, 0 = not checked
		auto    bool
		whyPart string
	}{
		{"fits", NetAppVol{LUNs: 2, LUNBytes: 1000 * G, SizeBytes: 1120 * G}, "", 0, false, ""},
		{"oversized", NetAppVol{LUNs: 1, LUNBytes: 1024 * G, SizeBytes: 4096 * G}, "shrink", 4096 - 1127, false, "LUNs fill 25%"},
		{"reserve kept", NetAppVol{LUNs: 1, LUNBytes: 800 * G, ReservePct: 20, SizeBytes: 1100 * G, SnapBytes: 100 * G}, "", 0, false, ""},
		{"reserve unused", NetAppVol{LUNs: 1, LUNBytes: 800 * G, ReservePct: 20, SizeBytes: 2000 * G, SnapBytes: 10 * G}, "shrink", 2000 - 1100, false, "snapshot reserve 20% kept"},
		{"small shrink skipped", NetAppVol{LUNs: 1, LUNBytes: 40 * G, SizeBytes: 50 * G}, "", 0, false, ""},
		{"snap spill", NetAppVol{LUNs: 3, LUNBytes: 3072 * G, SnapBytes: 640 * G, SizeBytes: 3379 * G}, "grow", 4084 - 3379, false, "take LUN space"},
		{"overcommit", NetAppVol{LUNs: 3, LUNBytes: 6144 * G, SizeBytes: 4096 * G}, "grow", 6759 - 4096, false, "more than the volume"},
		{"autosize covers", NetAppVol{LUNs: 2, LUNBytes: 1024 * G, ReservePct: 5, SnapBytes: 50 * G, SizeBytes: 1126 * G, AutosizeMode: "grow", AutosizeMax: 2048 * G}, "grow", 0, true, "autosize can grow it"},
		{"autosize too low", NetAppVol{LUNs: 1, LUNBytes: 1024 * G, SizeBytes: 1030 * G, AutosizeMode: "grow_shrink", AutosizeMax: 1100 * G}, "grow", 0, false, "autosize stops at"},
		{"thick", NetAppVol{LUNs: 2, LUNBytes: 2048 * G, OverwriteBytes: 2048 * G, SnapBytes: 90 * G, SizeBytes: 4198 * G}, "grow", 0, false, "fractional reserve"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := c.v
			got := sizeVolume(&v)
			if got != (c.dir != "") || v.Dir != c.dir {
				t.Fatalf("dir %q (listed %v), want %q; need %.0f right %.0f GiB", v.Dir, got, c.dir, v.NeedBytes/G, v.RightBytes/G)
			}
			if c.change != 0 && int(v.Change/G+0.5) != int(c.change) {
				t.Errorf("change %.1f GiB, want %.0f", v.Change/G, c.change)
			}
			if v.Autosize != c.auto {
				t.Errorf("autosize %v", v.Autosize)
			}
			if !strings.Contains(v.Why, c.whyPart) {
				t.Errorf("why %q lacks %q", v.Why, c.whyPart)
			}
		})
	}
}

// TestDemoNetAppSizing checks the demo's right-sizing cases end to end
// through the fake VictoriaMetrics.
func TestDemoNetAppSizing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 60, VMs: 600})
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var r naSizingResp
	if code := get(t, h, "/api/reclaim/netapp?limit=500", &r); code != 200 {
		t.Fatalf("code %d", code)
	}
	got := map[string]NetAppVol{}
	for _, v := range r.Rows {
		got[v.Volume] = v
	}
	want := map[string]string{"vol_bkp_oversized": "shrink", "vol_ora_arch_rsv": "shrink", "vol_exch_snapspill": "grow",
		"vol_vdi_overcommit": "grow", "vol_web_autosize": "grow", "vol_sap_thick": "grow"}
	for name, dir := range want {
		if got[name].Dir != dir {
			t.Errorf("%s: %q, want %q (%s)", name, got[name].Dir, dir, got[name].Why)
		}
	}
	for _, skip := range []string{"vol_home_nas", "vol_ora_dr_mirror"} {
		if _, ok := got[skip]; ok {
			t.Errorf("%s listed: no LUNs or a mirror destination", skip)
		}
	}
	if !got["vol_web_autosize"].Autosize || got["vol_exch_snapspill"].Autosize {
		t.Error("autosize cover wrong")
	}
	if r.Rows[0].Dir != "grow" || r.Rows[0].Autosize {
		t.Errorf("first row %+v, want an uncovered grow", r.Rows[0])
	}
	if r.Shrink.Count < 4 || r.Grow.Count != 4 || r.GrowAuto != 1 || r.Fine < 20 || r.Checked != r.Fine+r.Shrink.Count+r.Grow.Count {
		t.Errorf("totals: checked %d fine %d shrink %+v grow %+v auto %d", r.Checked, r.Fine, r.Shrink, r.Grow, r.GrowAuto)
	}
	var g naSizingResp
	get(t, h, "/api/reclaim/netapp?dir=grow&q=thick", &g)
	if g.Total != 1 || g.Rows[0].Volume != "vol_sap_thick" {
		t.Errorf("filter: %+v", g.Rows)
	}
}

func TestShrinkGaps(t *testing.T) {
	for _, c := range []struct {
		snap, reserve, labels bool
		want                  int
	}{
		{true, true, true, 0},
		{false, true, true, 1},
		{true, false, true, 1},
		{true, true, false, 1},
		{false, false, false, 3},
	} {
		if got := shrinkGaps(c.snap, c.reserve, c.labels); len(got) != c.want {
			t.Errorf("shrinkGaps(%v,%v,%v) = %v, want %d gaps", c.snap, c.reserve, c.labels, got, c.want)
		}
	}
}

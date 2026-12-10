package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// A vCenter source keeps its name, prefer settings and switches through the screen.
func TestSettingVCenterRoundTrip(t *testing.T) {
	off := false
	src := config.Source{Name: "vc01-direct", Type: config.TypeVCenter, URL: "https://vc01", Username: "ro",
		VCenter: config.VCenterOptions{Name: "vc01.corp", PreferPerf: config.PreferAria, PreferInventory: config.PreferKuparashit, Perf: &off}}
	in := toSetting(src)
	if in.VCName != "vc01.corp" || in.PreferPerf != "aria" || in.PreferInventory != "kuparashit" || in.VCPerf == nil || *in.VCPerf || in.VCInventory == nil || !*in.VCInventory {
		t.Fatalf("toSetting: %+v", in)
	}
	in.PreferPerf = "direct"
	on := true
	in.VCPerf = &on
	out, err := fromSetting(in, &src)
	if err != nil {
		t.Fatal(err)
	}
	if out.VCenter.Name != "vc01.corp" || out.VCenter.PreferPerf != "direct" || out.VCenter.PreferInventory != "kuparashit" || !out.VCenter.PerfOn() || !out.VCenter.InventoryOn() {
		t.Fatalf("fromSetting: %+v", out.VCenter)
	}
}

package collector

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func TestSameVC(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"vc01", "VC01", true}, {"vc01", "vc01.corp.local", true}, {"vc01.corp.local", "vc01.other", false},
		{"vc01", "vc02", false}, {"", "", false},
	} {
		if got := sameVC(c.a, c.b); got != c.want {
			t.Errorf("sameVC(%q,%q) = %v", c.a, c.b, got)
		}
	}
}

func TestMergeExportsPrefers(t *testing.T) {
	dir := t.TempDir()
	file := func(name string, age time.Duration) string {
		f := filepath.Join(dir, name)
		os.WriteFile(f, []byte("{}"), 0o644)
		at := time.Now().Add(-age)
		os.Chtimes(f, at, at)
		return f
	}
	kup := []*kuparashit.Export{
		{VC: "vc01", File: file("k1", time.Hour)},
		{VC: "vc02", File: file("k2", time.Hour)},
		{VC: "vc03", File: file("k3", time.Hour)},
	}
	direct := []*kuparashit.Export{
		{VC: "vc01", File: file("d1", time.Minute)},
		{VC: "vc02", File: file("d2", time.Minute)},
		{VC: "vc03", File: file("d3", 30*time.Hour)}, // stale: kuparashit's is used
		{VC: "vc09", File: file("d9", time.Minute)},  // no source names it any more
	}
	src := func(vc, pref string) config.Source {
		return config.Source{Name: vc, Type: config.TypeVCenter, VCenter: config.VCenterOptions{PreferInventory: pref}}
	}
	srcs := []config.Source{src("vc01", config.PreferDirect), src("vc02", config.PreferKuparashit), src("vc03", config.PreferDirect)}
	out := mergeExports(kup, direct, srcs, time.Now())
	got := map[string]string{}
	for _, e := range out {
		if got[e.VC] != "" {
			t.Fatalf("%s twice", e.VC)
		}
		got[e.VC] = filepath.Base(e.File)
	}
	want := map[string]string{"vc01": "d1", "vc02": "k2", "vc03": "k3"}
	for vc, f := range want {
		if got[vc] != f {
			t.Errorf("%s from %s, want %s", vc, got[vc], f)
		}
	}
	if len(got) != 3 {
		t.Errorf("exports %v", got)
	}
}

func TestDedupePerf(t *testing.T) {
	c := &Collector{srcs: []config.Source{
		{Name: "vc01", Type: config.TypeVCenter, VCenter: config.VCenterOptions{PreferPerf: config.PreferAria}},
		{Name: "vc02", Type: config.TypeVCenter, VCenter: config.VCenterOptions{PreferPerf: config.PreferDirect}},
	}}
	// Aria preferred and fresh for vc01: the direct source reads no numbers.
	if !c.directPerf("vc01")("vc01") {
		t.Fatal("no Aria numbers yet: the direct source must read them")
	}
	c.vcd.ariaAt = map[string]time.Time{"vc01": time.Now()}
	if c.directPerf("vc01")("vc01") {
		t.Fatal("Aria preferred and fresh: the direct source must not read numbers")
	}
	c.vcd.ariaAt["vc01"] = time.Now().Add(-time.Hour)
	if !c.directPerf("vc01")("vc01") {
		t.Fatal("Aria stale: the direct source takes over")
	}
	// Direct preferred: Aria skips vc02 only once the direct source wrote.
	if c.ariaSkip("vc02") {
		t.Fatal("direct source has written nothing: Aria keeps the vCenter")
	}
	if c.ariaSkip("vc01") {
		t.Fatal("Aria preferred: never skipped")
	}
}

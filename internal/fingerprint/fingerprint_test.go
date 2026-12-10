package fingerprint

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQuantRoundTrip(t *testing.T) {
	for _, x := range []float64{0, 0.4, 1, 37, 1200, 95000, 1.5e6} {
		got := dIOPS(qIOPS(x))
		if math.Abs(got-x) > 0.04*(x+1) {
			t.Errorf("iops %v -> %v", x, got)
		}
	}
	for _, kb := range []float64{0.5, 4, 8, 64, 256, 4096} {
		l := math.Log2(kb)
		if got := dBlock(BWSz, qBlock(BWSz, l)); math.Abs(got-l) > 0.03 {
			t.Errorf("size %v KB -> 2^%v", kb, got)
		}
	}
	for _, f := range []float64{0, 0.3, 1} {
		if got := dBlock(BWFrac, qBlock(BWFrac, f)); math.Abs(got-f) > 0.003 {
			t.Errorf("frac %v -> %v", f, got)
		}
	}
	if !math.IsNaN(dIOPS(qIOPS(math.NaN()))) || !math.IsNaN(dBlock(BRand, 0)) {
		t.Error("missing must stay missing")
	}
}

func TestMedianMAD(t *testing.T) {
	tests := []struct {
		in       []float64
		med, mad float64
	}{
		{[]float64{3, 1, 2}, 2, madScale},
		{[]float64{4, 1, 2, 3}, 2.5, madScale},
		{[]float64{1, math.NaN(), 3}, 2, madScale},
		{[]float64{5, 5, 5, 5, 5, 5, 5, 5, 5, 100}, 5, 0},
	}
	for _, tc := range tests {
		m := median(tc.in)
		if m != tc.med || math.Abs(mad(tc.in, m)-tc.mad) > 1e-9 {
			t.Errorf("%v: median %v mad %v", tc.in, m, mad(tc.in, m))
		}
	}
}

// Ledoit-Wolf: the shrunk matrix keeps the trace, sits between S and mu I,
// and an identity-like sample shrinks a lot.
func TestLedoitWolf(t *testing.T) {
	var x [][]float64
	for i := 0; i < 30; i++ {
		r := make([]float64, 5)
		for j := range r {
			r[j] = gauss(7, int64(i), int64(j))
		}
		x = append(x, r)
	}
	S, d := ledoitWolf(x)
	if d <= 0.2 || d > 1 {
		t.Errorf("shrinkage %v for white noise with n=30, p=5", d)
	}
	L := cholesky(S)
	if L == nil {
		t.Fatal("not positive definite")
	}
	b := []float64{1, 2, 3, 4, 5}
	y := solveChol(L, b)
	for i := range b {
		var s float64
		for j := range y {
			s += S[i][j] * y[j]
		}
		if math.Abs(s-b[i]) > 1e-9 {
			t.Fatalf("solve: row %d %v != %v", i, s, b[i])
		}
	}
	// Two perfectly correlated features: no shrink to the identity would make
	// S singular; LW keeps it invertible.
	for i := range x {
		x[i][1] = x[i][0]
	}
	S2, _ := ledoitWolf(x)
	if cholesky(S2) == nil {
		t.Error("correlated features: not invertible")
	}
}

func TestSiegmund(t *testing.T) {
	// Known values: k=0.5, h=4 -> ARL0 about 336 (Siegmund; exact ~ 336).
	if a := SiegmundARL(0.5, 4); a < 300 || a > 380 {
		t.Errorf("ARL0(0.5,4) = %v", a)
	}
	h := HForARL(0.75, 180*24)
	if a := SiegmundARL(0.75, h); math.Abs(a-180*24) > 1 {
		t.Errorf("HForARL: %v gives %v", h, a)
	}
}

func TestWilsonHilferty(t *testing.T) {
	// chi2(10) 97.5% quantile is 20.48.
	if q := chi2Q(1.96, 10); math.Abs(q-20.48) > 0.2 {
		t.Errorf("chi2Q = %v", q)
	}
	if z := whZ(20.48, 10); math.Abs(z-1.96) > 0.05 {
		t.Errorf("whZ = %v", z)
	}
}

// CUSUM: a step of 3 sigma is found near where it starts; noise alone is not.
func TestCusum(t *testing.T) {
	p := DefaultParams()
	h := HForARL(p.CusumK, p.ARLDays*24)
	mk := func(step int, size float64) stream {
		s := stream{feature: "level", step: time.Hour, minLen: 2}
		for i := 0; i < 168; i++ {
			v := 0.8 * gauss(3, int64(i), 0)
			if step >= 0 && i >= step {
				v += size
			}
			s.t = append(s.t, 500000+int64(i))
			s.r = append(s.r, v)
			s.center = append(s.center, 1)
			s.x = append(s.x, 1+v*0.1)
		}
		return s
	}
	if cps := cusum(mk(-1, 0), p, h); len(cps) != 0 {
		t.Errorf("noise alarmed: %+v", cps)
	}
	cps := cusum(mk(100, 3), p, h)
	if len(cps) != 1 || !cps[0].Up || !cps[0].End.IsZero() {
		t.Fatalf("step: %+v", cps)
	}
	if d := HourOf(cps[0].Start) - (500000 + 100); d < -2 || d > 2 {
		t.Errorf("start off by %d hours", d)
	}
}

// A store survives a save and a load; quiet gaps read as missing.
func TestStoreSaveLoad(t *testing.T) {
	s := NewStore()
	k := Key{"sg", "000197900001", "SG_A"}
	h := HourOf(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	s.PutHour(k, "a1", h, 100)
	s.PutHour(k, "a1", h+5, 200)
	b := NaNBlock()
	b[BWFrac] = 0.4
	s.PutBlock(k, "a1", h/4, b)
	path := filepath.Join(t.TempDir(), "fp.store")
	s.Through["sg"] = h + 5
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	s2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	o := s2.Get(k)
	if o == nil || s2.Through["sg"] != h+5 || o.Group != "a1" {
		t.Fatalf("loaded %+v", o)
	}
	if v := o.Hour(h); math.Abs(v-100) > 5 {
		t.Errorf("hour h = %v", v)
	}
	if v := o.Hour(h + 2); !math.IsNaN(v) {
		t.Errorf("gap hour = %v, want missing", v)
	}
	if v := o.BlockAt(BWFrac, h/4); math.Abs(v-0.4) > 0.01 {
		t.Errorf("block = %v", v)
	}
	if v := o.Hour(h - Hours); !math.IsNaN(v) {
		t.Errorf("hour older than the ring = %v", v)
	}
}

// One object, each plant: flagged with words that say what happened.
func TestPlantsExplained(t *testing.T) {
	p := DefaultParams()
	p.Loc = jerusalem()
	end := time.Date(2026, 12, 9, 14, 0, 0, 0, p.Loc)
	tests := []struct {
		plant, want string
		arch        int
	}{
		{PlantBackupMoved, "now busy", ArchBackup},
		{PlantRansomware, "unreducible", ArchOLTP},
		{PlantNewApp, "read size", ArchOLTP},
		{PlantQuiet, "of normal", ArchOLTP},
	}
	for _, tc := range tests {
		w := NewWorkload("obj-"+tc.plant, tc.arch, 800)
		w.Plant, w.PlantAt = tc.plant, end.Add(-30*time.Hour)
		s := NewStore()
		k := Key{"sg", "a", tc.plant}
		w.Fill(s, k, "a", HourOf(end)-Hours, HourOf(end), p.Loc, true, true, true)
		r := Analyze(s.Get(k), end.Add(time.Minute), p, false)
		ex := Explain(&r, "", "")
		if r.Status != StatusChanged || !containsAny(ex, tc.want) {
			t.Errorf("%s: status %s z %.1f, %q", tc.plant, r.Status, r.Z, ex)
		}
		// The same object without the plant is fine.
		w.Plant = ""
		s = NewStore()
		w.Fill(s, k, "a", HourOf(end)-Hours, HourOf(end), p.Loc, true, true, true)
		if r := Analyze(s.Get(k), end.Add(time.Minute), p, false); r.Status != StatusOK {
			t.Errorf("%s unplanted: %s z %.1f", tc.plant, r.Status, r.Z)
		}
	}
}

func containsAny(ss []string, sub string) bool {
	for _, s := range ss {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// Learning and tiny objects are not judged.
func TestStatusLearningTiny(t *testing.T) {
	p := DefaultParams()
	end := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	s := NewStore()
	k := Key{"vm", "vc1", "young"}
	NewWorkload("young", ArchOLTP, 500).Fill(s, k, "vc1", HourOf(end)-10*24, HourOf(end), time.UTC, true, false, false)
	if r := Analyze(s.Get(k), end, p, false); r.Status != StatusLearning {
		t.Errorf("10 days: %s", r.Status)
	}
	k2 := Key{"vm", "vc1", "tiny"}
	NewWorkload("tiny", ArchOLTP, 3).Fill(s, k2, "vc1", HourOf(end)-Hours, HourOf(end), time.UTC, true, false, false)
	if r := Analyze(s.Get(k2), end, p, false); r.Status != StatusTiny {
		t.Errorf("3 IOPS: %s", r.Status)
	}
}

// Clustering finds the archetypes: objects of one archetype mostly share a type.
func TestClusterArchetypes(t *testing.T) {
	p := DefaultParams()
	end := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	s := NewStore()
	for i := 0; i < 160; i++ {
		arch := []int{ArchOLTP, ArchBackup, ArchDSS, ArchVDI}[i%4]
		k := Key{"sg", "a", string(rune('A'+i%26)) + string(rune('a'+i/26))}
		NewWorkload(k.ID, arch, 0).Fill(s, k, "a", HourOf(end)-Hours, HourOf(end), time.UTC, true, true, false)
	}
	e := NewEngine(p)
	rep := e.Run(s, end)
	if rep.K < 3 || len(rep.Types) != rep.K {
		t.Fatalf("k=%d types %d", rep.K, len(rep.Types))
	}
	// purity: per archetype, the most common type holds >= 80%.
	count := map[[2]int]int{}
	for i, k := range e.Keys() {
		_ = i
		d, _ := e.Detail(k, 3)
		tid := -1
		for _, ty := range rep.Types {
			if ty.Name == d.TypeBase {
				tid = ty.ID
			}
		}
		var arch int
		for j := 0; j < 160; j++ {
			if string(rune('A'+j%26))+string(rune('a'+j/26)) == k.ID {
				arch = j % 4
			}
		}
		count[[2]int{arch, tid}]++
	}
	for a := 0; a < 4; a++ {
		best, tot := 0, 0
		for key, n := range count {
			if key[0] == a {
				tot += n
				best = max(best, n)
			}
		}
		if float64(best) < 0.8*float64(tot) {
			t.Errorf("archetype %s split across types: %v", ArchNames[[]int{ArchOLTP, ArchBackup, ArchDSS, ArchVDI}[a]], count)
		}
	}
	names := map[string]bool{}
	for _, ty := range rep.Types {
		names[ty.Name] = true
	}
	if !names["backup target (big writes at night)"] {
		t.Errorf("no backup type in %v", rep.Types)
	}
}

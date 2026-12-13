package analysis

import (
	"fmt"
	"math"
	"testing"
)

func TestMedianMAD(t *testing.T) {
	for _, c := range []struct {
		in       []float64
		med, mad float64
	}{
		{[]float64{1, 2, 3}, 2, 1},
		{[]float64{1, 2, 3, 4}, 2.5, 1},
		{[]float64{5, 5, 5, 50}, 5, 0},
		{[]float64{7}, 7, 0},
	} {
		if m := Median(c.in); m != c.med {
			t.Errorf("Median(%v) = %v, want %v", c.in, m, c.med)
		}
		if m := MAD(c.in); m != c.mad {
			t.Errorf("MAD(%v) = %v, want %v", c.in, m, c.mad)
		}
	}
	if !math.IsNaN(Median(nil)) {
		t.Error("Median(nil) should be NaN")
	}
}

func members(vals ...float64) []Member {
	var out []Member
	for i, v := range vals {
		out = append(out, Member{Name: fmt.Sprint("m", i), Value: v})
	}
	return out
}

func TestOutliers(t *testing.T) {
	lat := Rule{Z: 3.5, Ratio: 3, Floor: 5, MinScale: 0.2}
	hba := Rule{Floor: 10, SmallRatio: 10, MinPeers: 3}
	for _, c := range []struct {
		name string
		vals []float64
		rule Rule
		want []string
	}{
		{"one host 5x its peers", []float64{1.1, 0.9, 1.0, 1.2, 0.95, 6.2}, lat, []string{"m5"}},
		{"everyone slow: nothing stands out", []float64{6, 6.5, 7, 6.2, 6.8}, lat, nil},
		{"under the floor", []float64{0.5, 0.4, 0.6, 0.5, 3.9}, lat, nil},
		{"high z but under ratio", []float64{4, 4, 4, 4, 9}, Rule{Z: 3.5, Ratio: 3, Floor: 5, MinScale: 0.2}, nil},
		{"identical peers, MAD 0", []float64{1, 1, 1, 1, 8}, lat, []string{"m4"}},
		{"too few peers, no small rule", []float64{1, 9}, lat, nil},
		{"two HBAs, one with errors", []float64{0, 420}, hba, []string{"m1"}},
		{"two HBAs, both with errors", []float64{300, 420}, hba, nil},
		{"four HBAs, one with errors", []float64{0, 0, 1, 420}, hba, []string{"m3"}},
		{"NaN skipped", []float64{1, math.NaN(), 1.1, 0.9, 7}, lat, []string{"m4"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Outliers(Group{Kind: "k", Key: "g", Members: members(c.vals...)}, c.rule)
			var names []string
			for _, o := range got {
				names = append(names, o.Member)
			}
			if fmt.Sprint(names) != fmt.Sprint(c.want) {
				t.Fatalf("got %v (%+v), want %v", names, got, c.want)
			}
		})
	}
	o := Outliers(Group{Members: members(1, 1, 1, 1, 5)}, lat)[0]
	if o.PeerMedian != 1 || o.Ratio != 5 || o.Peers != 4 {
		t.Errorf("outlier numbers: %+v", o)
	}
}

func TestBubbleUp(t *testing.T) {
	b := NewAttrBuilder()
	// 100 VMs on two directors; 10 VMs on director 1D are slow, plus 2 elsewhere.
	var slow []string
	for i := 0; i < 100; i++ {
		k := fmt.Sprint("vc/vm", i)
		id := b.Item(k)
		b.Add(id, "vcenter", "vc")
		dir := "2D"
		if i < 12 {
			dir = "1D"
		}
		b.Add(id, "director", "000197900123 FA-"+dir)
		b.Add(id, "director", "000197900123 FA-"+dir) // repeats ignored
		b.Add(id, "host", fmt.Sprint("esx", i%20))
		if i < 12 { // the same 12 VMs: folds into the director
			b.Add(id, "fi", "dc1 FI-A")
			b.Add(id, "fi", "dc1 FI-B")
		}
		if i < 10 || i == 50 || i == 70 {
			slow = append(slow, k)
		}
	}
	ix := b.Build()
	r := ix.BubbleUp(append(slow, "vc/gone"), BubbleOpts{})
	if r.SlowItems != 12 || r.AllItems != 100 || r.Unknown != 1 {
		t.Fatalf("counts: %+v", r)
	}
	if len(r.Lifts) == 0 {
		t.Fatal("no lifts")
	}
	top := r.Lifts[0]
	if top.Value != "000197900123 FA-1D" || top.Slow != 10 || top.All != 12 {
		t.Fatalf("top = %+v", top)
	}
	if len(top.Same) != 2 {
		t.Errorf("same VMs not folded: %+v", r.Lifts)
	}
	if math.Abs(top.SlowPct-83.33) > 0.1 || math.Abs(top.AllPct-12) > 0.01 {
		t.Errorf("pcts = %+v", top)
	}
	for _, l := range r.Lifts {
		if l.Kind == "vcenter" {
			t.Errorf("a value every VM has is not a lift: %+v", l)
		}
	}
	if got := ix.BubbleUp(nil, BubbleOpts{}); len(got.Lifts) != 0 {
		t.Error("no slow VMs: no lifts")
	}
}

func steps(n, at int, before, after float64) Series {
	s := make(Series, n)
	for i := range s {
		s[i] = before
		if i >= at {
			s[i] = after
		}
		s[i] *= 1 + 0.03*math.Sin(float64(i)*1.7) // a little noise
	}
	return s
}

func TestChangePoint(t *testing.T) {
	cp := ChangePoint(steps(30, 12, 1, 5), 3)
	if cp.At != 12 || cp.Score < 0.9 {
		t.Fatalf("change point: %+v", cp)
	}
	if cp := ChangePoint(steps(30, 0, 2, 2), 3); cp.Score > 0.5 {
		t.Errorf("flat series scored a step: %+v", cp)
	}
	if cp := ChangePoint(Series{1, 2}, 3); cp.At != -1 {
		t.Errorf("too short: %+v", cp)
	}
}

func TestPearson(t *testing.T) {
	a := steps(20, 10, 1, 3)
	if r := Pearson(a, a); math.Abs(r-1) > 1e-9 {
		t.Errorf("self correlation %v", r)
	}
	flat := steps(20, 0, 1, 1)
	for i := range flat {
		flat[i] = 1
	}
	if !math.IsNaN(Pearson(a, flat)) {
		t.Error("flat series: NaN")
	}
}

func TestAttribute(t *testing.T) {
	const n, at = 36, 18
	lat := steps(n, at, 1, 6)
	flat := steps(n, 0, 2000, 2000)
	greedy := steps(n, at-2, 3000, 9600) // rose 2 steps before the latency
	late := steps(n, at+2, 500, 1500)    // rose after
	quiet := steps(n, 0, 800, 800)
	cands := []Candidate{
		{Name: "late", Shared: "director FA-1D", Load: Load{IOPS: late}},
		{Name: "SG_ORA_RAC", Shared: "director FA-1D", Load: Load{IOPS: greedy}},
		{Name: "quiet", Shared: "pool", Load: Load{IOPS: quiet}},
	}
	for _, c := range []struct {
		name    string
		lat     Series
		self    Load
		verdict string
		first   string
	}{
		{"contention: greedy neighbour first", lat, Load{IOPS: flat}, "contention", "SG_ORA_RAC"},
		{"its IOPS rose a little, a neighbour far more and first", lat, Load{IOPS: steps(n, at, 2000, 2800)}, "contention", "SG_ORA_RAC"},
		{"self: its own IOPS rose", lat, Load{IOPS: steps(n, at, 2000, 7000)}, "self", ""},
		{"self: bigger I/O, same IOPS", lat, Load{IOPS: flat, MBs: steps(n, at, 30, 120)}, "self", ""},
		{"steady latency", steps(n, 0, 1, 1), Load{IOPS: flat}, "steady", ""},
		{"no data", Series{math.NaN(), math.NaN()}, Load{}, "nodata", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := Attribute(c.lat, c.self, cands, AttribOpts{})
			if a.Verdict != c.verdict {
				t.Fatalf("verdict %s, want %s (%+v)", a.Verdict, c.verdict, a)
			}
			if c.first != "" {
				// The late riser (2 steps after the latency) is not a suspect at all.
				if len(a.Suspects) != 1 || a.Suspects[0].Name != c.first || !a.Suspects[0].First || a.Suspects[0].LeadSteps != 2 {
					t.Fatalf("suspects: %+v", a.Suspects)
				}
			}
		})
	}
	// Only a neighbour that rose 2 steps after the latency: not the cause.
	if a := Attribute(lat, Load{IOPS: flat}, []Candidate{{Name: "late", Load: Load{IOPS: late}}}, AttribOpts{}); a.Verdict != "unclear" || len(a.Suspects) != 0 {
		t.Errorf("late riser named: %s %+v", a.Verdict, a.Suspects)
	}
	// One step after still counts (5-minute samples can split one change).
	if a := Attribute(lat, Load{IOPS: flat}, []Candidate{{Name: "next", Load: Load{IOPS: steps(n, at+1, 500, 1500)}}}, AttribOpts{}); a.Verdict != "contention" {
		t.Errorf("one-step-late riser dropped: %s %+v", a.Verdict, a.Suspects)
	}
	if a := Attribute(lat, Load{IOPS: flat}, []Candidate{{Name: "quiet", Load: Load{IOPS: quiet}}}, AttribOpts{}); a.Verdict != "unclear" {
		t.Errorf("nobody rose: %s", a.Verdict)
	}
	// A neighbour that went from 1 to 2 IOPS rose x2 with the latency but
	// adds nothing: seen live as a "who is hurting it" VM (IOPS 1 -> 2).
	tiny := steps(n, at-2, 1, 2)
	if a := Attribute(lat, Load{IOPS: flat}, []Candidate{{Name: "tiny", Kind: "vm", Load: Load{IOPS: tiny}}}, AttribOpts{}); a.Verdict != "unclear" || len(a.Suspects) != 0 {
		t.Errorf("tiny riser counted: %s %+v", a.Verdict, a.Suspects)
	}
	// Only MB/s known: 5 MB/s more counts, 1 MB/s more does not.
	if a := Attribute(lat, Load{IOPS: flat}, []Candidate{{Name: "mbs", Load: Load{MBs: steps(n, at-2, 10, 40)}}, {Name: "mbs-tiny", Load: Load{MBs: steps(n, at-2, 0.5, 1.5)}}}, AttribOpts{}); len(a.Suspects) != 1 || a.Suspects[0].Name != "mbs" {
		t.Errorf("MB/s floor: %+v", a.Suspects)
	}
}

func TestPCMemberRule(t *testing.T) {
	for _, c := range []struct {
		name string
		vals []float64
		want []string
	}{
		{"four members, one carries the load", []float64{0.08, 0.07, 0.64, 0.09}, []string{"m2"}},
		{"four members, even", []float64{0.55, 0.6, 0.58, 0.62}, nil},
		{"four members, all quiet but one at 15%", []float64{0.01, 0.02, 0.15, 0.01}, nil},
		{"eight members, one at 2.5x", []float64{0.3, 0.32, 0.31, 0.29, 0.3, 0.33, 0.3, 0.78}, []string{"m7"}},
		{"two members, one idle", []float64{0.05, 0.45}, []string{"m1"}},
		{"two members, both busy", []float64{0.35, 0.6}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Outliers(Group{Kind: "pc-member", Key: "mds-a1 port-channel1", Members: members(c.vals...)}, PCMemberRule)
			var names []string
			for _, o := range got {
				names = append(names, o.Member)
			}
			if fmt.Sprint(names) != fmt.Sprint(c.want) {
				t.Errorf("got %v, want %v (%+v)", names, c.want, got)
			}
		})
	}
}

// A backup that starts from idle has "rise" +Inf (after / 0). JSON cannot
// carry Inf: the whole contention answer failed with it.
func TestAttributeFromIdleNeighbour(t *testing.T) {
	const n, at = 36, 18
	lat := steps(n, at, 1, 6)
	idleThenBusy := steps(n, at, 0, 5000)
	a := Attribute(lat, Load{IOPS: steps(n, 0, 2000, 2000)}, []Candidate{{Name: "backup", Load: Load{IOPS: idleThenBusy}}}, AttribOpts{})
	if a.Verdict != "contention" || len(a.Suspects) != 1 {
		t.Fatalf("%s %+v", a.Verdict, a.Suspects)
	}
	for _, v := range []float64{a.Suspects[0].Rise, a.Suspects[0].Before, a.Suspects[0].After, a.Suspects[0].Corr} {
		if math.IsInf(v, 0) || math.IsNaN(v) {
			t.Errorf("not a finite number: %+v", a.Suspects[0])
		}
	}
}

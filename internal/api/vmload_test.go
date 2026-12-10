package api

import "testing"

func TestVMStatFillLoad(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tests := []struct {
		name                    string
		wi, ri, wk, rk          map[string]float64
		iopsOK, kbOK            bool
		wantRI, wantWI          *float64
		wantRBps, wantWBps, bps *float64
	}{
		{"both sides", map[string]float64{"a": 10}, map[string]float64{"a": 30}, map[string]float64{"a": 2}, map[string]float64{"a": 1},
			true, true, f(30), f(10), f(1024), f(2048), f(3072)},
		{"unknown stays nil", nil, nil, nil, nil, true, true, nil, nil, nil, nil, nil},
		{"one side only: no total", nil, nil, map[string]float64{"a": 1}, nil, true, true, nil, nil, nil, f(1024), nil},
		{"read failed: nothing", map[string]float64{"a": 1}, map[string]float64{"a": 1}, map[string]float64{"a": 1}, map[string]float64{"a": 1}, false, false, nil, nil, nil, nil, nil},
		{"real zero is kept", map[string]float64{"a": 0}, map[string]float64{"a": 0}, nil, nil, true, true, f(0), f(0), nil, nil, nil},
	}
	eq := func(a, b *float64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var st VMStat
			st.fillLoad("a", tt.wi, tt.ri, tt.wk, tt.rk, tt.iopsOK, tt.kbOK)
			if !eq(st.ReadIOPS, tt.wantRI) || !eq(st.WriteIOPS, tt.wantWI) || !eq(st.ReadBps, tt.wantRBps) || !eq(st.WriteBps, tt.wantWBps) || !eq(st.Bps, tt.bps) {
				t.Errorf("got %+v", st)
			}
		})
	}
}

func TestVMSumPartsMbps(t *testing.T) {
	p, ok := vmSumParts["mbps"]
	if !ok || p.read != "sanset_vm_read_kbps" || p.write != "sanset_vm_write_kbps" || p.scale != 1024 {
		t.Fatalf("mbps parts: %+v", p)
	}
	if _, ok := vmMetricSorts["mbps"]; !ok {
		t.Fatal("mbps is not a metric sort")
	}
}

func TestFoldLoad(t *testing.T) {
	m := func(v float64) map[string]float64 { return map[string]float64{"a": v} }
	// NetApp / PowerFlex: read and write sides, totals are their sums.
	got := foldLoad([6]map[string]float64{m(100), m(50), nil, m(2e6), m(1e6), nil}, 1)["a"]
	if got.IOPS == nil || *got.IOPS != 150 || got.Bps == nil || *got.Bps != 3e6 || *got.ReadBps != 2e6 {
		t.Errorf("split sides: %+v", got)
	}
	// PowerMax device: only totals, MB scaled to bytes, no split invented.
	got = foldLoad([6]map[string]float64{nil, nil, m(400), nil, nil, m(2)}, 1<<20)["a"]
	if got.IOPS == nil || *got.IOPS != 400 || got.Bps == nil || *got.Bps != 2*(1<<20) || got.ReadIOPS != nil || got.WriteBps != nil {
		t.Errorf("totals only: %+v", got)
	}
	// One side only: no total from half.
	got = foldLoad([6]map[string]float64{m(7), nil, nil, nil, nil, nil}, 1)["a"]
	if got.IOPS != nil || got.ReadIOPS == nil {
		t.Errorf("half: %+v", got)
	}
	if len(foldLoad([6]map[string]float64{}, 1)) != 0 {
		t.Error("nothing known must give no rows")
	}
}

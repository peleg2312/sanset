package api

import "testing"

func TestCellState(t *testing.T) {
	for _, c := range []struct {
		name        string
		now, normal *float64
		want        string
	}{
		{"no number", nil, fp(1), ""},
		{"slow against normal", fp(10), fp(1), "crit"},
		{"drifting", fp(3), fp(1.5), "warn"},
		{"fine", fp(1), fp(1), "ok"},
		{"no normal, under floor", fp(12), nil, "ok"},
		{"no normal, at floor", fp(20), nil, "warn"},
		{"chronically slow", fp(25), fp(24), "warn"},
	} {
		if got := cellState(c.now, c.normal); got != c.want {
			t.Errorf("%s: cellState = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDress(t *testing.T) {
	st := &VMStat{Write: fp(10), Read: fp(1), Spark: []float64{1, 2, 3, 2}}
	st.dress()
	if st.Normal == nil || *st.Normal != 2 || st.NormalDays != 1 {
		t.Fatalf("24 h normal: got %v days %d, want 2 days 1", st.Normal, st.NormalDays)
	}
	if st.WState != "crit" || st.RState != "ok" {
		t.Errorf("states: %q %q", st.WState, st.RState)
	}
	if st.Line != "M0.0,14.0L32.0,8.0L64.0,2.0L96.0,8.0" {
		t.Errorf("line: %q", st.Line)
	}
	st.WriteNormal = fp(8)
	st.dress()
	if *st.Normal != 8 || st.NormalDays != 28 || st.WState != "ok" {
		t.Errorf("4-week normal: %v %d %q", *st.Normal, st.NormalDays, st.WState)
	}
	// No 4-week normal yet (first days after install): red on the 5 ms mark,
	// as the VM page and the slow list say, even when the 24 h median is as high.
	young := &VMStat{Write: fp(31), Read: fp(12), Spark: []float64{30, 31, 32}}
	young.dress()
	if young.WState != "crit" || young.RState != "crit" || young.NormalDays != 1 {
		t.Errorf("no 4-week normal: %q %q days %d, want crit crit 1", young.WState, young.RState, young.NormalDays)
	}
	under := &VMStat{Write: fp(4), Read: fp(1)}
	under.dress()
	if under.WState != "ok" || under.RState != "ok" {
		t.Errorf("under the mark: %q %q", under.WState, under.RState)
	}
	if (&VMStat{Spark: []float64{1}}).Line != "" || sparkPath([]float64{1}, 96, 22) != "" {
		t.Error("one point draws no line")
	}
}

func TestSortSlow(t *testing.T) {
	rows := []SlowVM{
		{Name: "b", Measure: Measure{fp(10), fp(5)}},
		{Name: "a", Measure: Measure{fp(8), fp(1)}},
		{Name: "c", Measure: Measure{fp(9), nil}},
	}
	names := func() string {
		s := ""
		for _, r := range rows {
			s += r.Name
		}
		return s
	}
	for _, c := range []struct {
		key  string
		desc bool
		want string
	}{
		{"now", true, "bca"}, {"name", false, "abc"}, {"ratio", true, "cab"}, {"normal", false, "cab"},
	} {
		sortSlow(rows, c.key, c.desc)
		if got := names(); got != c.want {
			t.Errorf("sort %s desc=%v: %s, want %s", c.key, c.desc, got, c.want)
		}
	}
}

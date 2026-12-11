package api

import "testing"

func TestRiseUsual(t *testing.T) {
	// 6 hours at 20 MB/s, then 600 MB/s for the last hour.
	var pts [][2]float64
	for i := 0; i < 72; i++ {
		v := 20.0
		if i >= 60 {
			v = 600
		}
		pts = append(pts, [2]float64{float64(i * 300), v})
	}
	since, normal, now, ok := riseOf(pts, 20)
	if !ok || since != 60*300 || normal != 20 || now != 600 {
		t.Fatalf("riseOf: %d %v %v %v", since, normal, now, ok)
	}
	band := func(hi float64) *UsualBand {
		b := &UsualBand{}
		for i := 60; i < 72; i++ {
			b.Hi = append(b.Hi, [2]float64{float64(i * 300), hi})
			b.Lo = append(b.Lo, [2]float64{float64(i * 300), hi / 2})
		}
		return b
	}
	for _, tc := range []struct {
		hi    float64
		usual bool
	}{{580, true}, {500, true}, {300, false}, {20, false}} {
		c := LoadChange{Now: now, Normal: normal, Since: since}
		judgeUsual(&c, band(tc.hi), 20)
		if c.IsUsual != tc.usual || c.Usual == nil || *c.Usual != tc.hi {
			t.Errorf("earlier days up to %v: usual %v, want %v", tc.hi, c.IsUsual, tc.usual)
		}
	}
	c := LoadChange{Now: now, Since: since}
	judgeUsual(&c, nil, 20) // no earlier days: not judged
	if c.Usual != nil || c.IsUsual {
		t.Errorf("no band: %+v", c)
	}
}

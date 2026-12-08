package api

import "testing"

// The array tile names its worst storage group. With no normals (every ratio 1)
// it used to be whichever group the map gave first, often a calm sub-ms one.
func TestWorseGroup(t *testing.T) {
	type g struct {
		name  string
		slow  bool
		ratio float64
		now   float64
	}
	for _, tc := range []struct {
		name string
		in   []g
		want string
	}{
		{"no normals: highest latency", []g{{"calm", false, 1, 0.9}, {"hot", true, 1, 15}, {"warm", false, 1, 4}}, "hot"},
		{"no normals, order reversed", []g{{"warm", false, 1, 4}, {"hot", true, 1, 15}, {"calm", false, 1, 0.9}}, "hot"},
		{"slow beats a higher ratio", []g{{"jumpy", false, 3, 2}, {"slow", true, 2.1, 9}}, "slow"},
		{"higher ratio among slow", []g{{"a", true, 2.5, 20}, {"b", true, 4, 8}}, "b"},
		{"none slow: higher ratio", []g{{"a", false, 1.2, 3}, {"b", false, 1.8, 1.5}}, "b"},
	} {
		a := &ArrayHealth{}
		for _, x := range tc.in {
			if worseGroup(x.slow, x.ratio, x.now, a) {
				v := x.now
				a.Ratio, a.Worst, a.WorstNow, a.worstSlow = x.ratio, x.name, &v, x.slow
			}
		}
		if a.Worst != tc.want {
			t.Errorf("%s: worst %s, want %s", tc.name, a.Worst, tc.want)
		}
	}
}

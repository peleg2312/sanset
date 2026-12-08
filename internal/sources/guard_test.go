package sources

import "testing"

func TestShrunk(t *testing.T) {
	for _, tc := range []struct {
		prev, cur int
		want      bool
	}{
		{0, 0, false}, {0, 10, false}, {10, 0, true}, {10, 5, false}, {10, 4, true},
		{10, 10, false}, {10, 20, false}, {1, 0, true}, {3, 1, true}, {3, 2, false},
	} {
		if got := Shrunk(tc.prev, tc.cur); got != tc.want {
			t.Errorf("Shrunk(%d,%d) = %v, want %v", tc.prev, tc.cur, got, tc.want)
		}
	}
}

func TestGuardConfirms(t *testing.T) {
	var g Guard
	steps := []struct {
		prev, cur int
		want      bool
	}{
		{100, 0, false}, {100, 0, false}, {100, 0, true}, // third in a row is believed
		{100, 0, false}, {100, 90, true}, {100, 0, false}, // a good read resets the count
		{100, 0, false}, {100, 0, true},
	}
	for i, s := range steps {
		if got := g.Allow("x", "i", "k", s.prev, s.cur); got != s.want {
			t.Fatalf("step %d: Allow(%d,%d) = %v, want %v", i, s.prev, s.cur, got, s.want)
		}
	}
	if !g.Allow("x", "i", "other", 0, 0) {
		t.Fatal("nothing known yet must be allowed")
	}
}

package sources

import (
	"errors"
	"testing"
)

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

// Deletes are normal: fewer objects is partial only when the read failed or
// nothing answered (site 2026-12-10: PowerFlex "fewer objects than expected").
func TestAbsent(t *testing.T) {
	inc := errors.New("incomplete")
	if err := Absent("powerflex", "pf1", false, 98, 100, "volumes", "removed", inc); err != nil {
		t.Errorf("2 volumes removed: %v, want a note only", err)
	}
	if err := Absent("powerflex", "pf1", true, 98, 100, "volumes", "x", inc); !errors.Is(err, inc) {
		t.Errorf("read failed: %v, want incomplete", err)
	}
	if err := Absent("mds", "sw1", false, 0, 100, "ports", "x", inc); !errors.Is(err, inc) {
		t.Errorf("nothing answered: %v, want incomplete", err)
	}
	if err := Absent("mds", "sw1", false, 100, 100, "ports", "x", inc); err != nil {
		t.Errorf("all there: %v", err)
	}
}

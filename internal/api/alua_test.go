package api

import "testing"

func TestALUAOf(t *testing.T) {
	ok := func(a string) DevicePath { return DevicePath{LoggedIn: true, Zoned: true, Sees: true, ALUA: a} }
	if got := aluaOf([]DevicePath{{LoggedIn: true, Zoned: true, Sees: true}}); got != nil {
		t.Errorf("no ALUA: %+v", got)
	}
	got := aluaOf([]DevicePath{ok("optimized"), ok("optimized"), ok("non-optimized"), ok("not known"), {ALUA: "optimized"}})
	if got == nil || got.Optimized != 2 || got.NonOptimized != 1 || got.Unknown != 1 || got.Policy != "alua" {
		t.Errorf("got %+v", got)
	}
}

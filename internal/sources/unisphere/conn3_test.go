package unisphere

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sim"
)

// unisphere-wrong-password through the real collector: each cycle sent one
// failed sign-in (the version call), 6 in 30 minutes, past the site's AD
// lockout of 5. Now at most 2 per httpx.AuthPause, and the error says why.
func TestCycleSimWrongPassword(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultUniWrongPassword); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(e.Scale.Unispheres - 1))
	defer srv.Close()
	src := testSource(srv.URL)
	// Arrays listed in the config (or known from the last inventory): every
	// array and category used to be asked, each a failed sign-in.
	src.Unisphere.Arrays = e.ArrayIDs
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	before := sim.Refused401.Load()
	var cerr error
	for i := 0; i < 6; i++ { // 30 minutes: an AD lockout of 5 counts over such a window
		_, cerr = col.Cycle(context.Background(), time.Now().Add(time.Duration(i)*5*time.Minute))
	}
	if n := sim.Refused401.Load() - before; n > 2 {
		t.Fatalf("%d failed sign-ins in 6 cycles, want at most 2", n)
	}
	if k, plain, _ := httpx.Explain(cerr); k != httpx.KindAuthPaused && k != httpx.KindAuth {
		t.Fatalf("kind %q (%s): %v", k, plain, cerr)
	}
}

// unisphere-conn-close: a connection cut without an answer is tried again
// (GET) and the cycle still reads every array.
func TestCycleSimConnClose(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	e.SetFaults(sim.FaultUniConnClose)
	srv := httptest.NewServer(e.Unisphere(e.Scale.Unispheres - 1))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, _ := New(src, nil)
	col := NewCollector(c)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if r.Pull.Progress < 1 || len(r.Samples) == 0 {
		t.Fatalf("progress %v samples %d", r.Pull.Progress, len(r.Samples))
	}
}

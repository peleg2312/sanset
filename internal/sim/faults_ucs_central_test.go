package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// stateValue is the value of name{instance=inst[,fi=fi]} in a cycle's
// state, summed over the other labels; -1 when absent.
func stateValue(r ucs.Result, name, inst string) float64 {
	v, found := 0.0, false
	for _, s := range r.State {
		if s.Name != name {
			continue
		}
		for _, l := range s.Labels {
			if l.Name == "instance" && l.Value == inst {
				v += s.Value
				found = true
			}
		}
	}
	if !found {
		return -1
	}
	return v
}

func TestUCSCentralFaults(t *testing.T) {
	t.Run(FaultUCSSessionLimit, func(t *testing.T) {
		old := UCSLeakedSessionLife
		UCSLeakedSessionLife = 300 * time.Millisecond
		defer func() { UCSLeakedSessionLife = old }()
		e := New(Small, 1).with(FaultUCSSessionLimit)
		col := ucsCollector(t, e)
		now := time.Now()
		_, err := col.Cycle(context.Background(), now)
		if err == nil || !strings.Contains(err.Error(), "572") || !strings.Contains(err.Error(), "32 per user") {
			t.Fatalf("first cycle: %v", err)
		}
		time.Sleep(UCSLeakedSessionLife)
		for i := 1; i <= 40; i++ { // more cycles than the cap: none may leak
			if _, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*20*time.Minute)); err != nil {
				t.Fatalf("cycle %d: %v", i, err)
			}
		}
		if n := e.UCSOpenSessions(); n != 0 {
			t.Errorf("%d sessions left open", n)
		}
		if a := ucsAnswer(e, `<configResolveClass cookie="sim-cookie-1" classId="computeSystem"/>`); !strings.Contains(a, `errorCode="552"`) {
			t.Errorf("logged-out cookie answered %s", a[:min(len(a), 120)])
		}
	})

	t.Run(FaultUCSError200, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSError200)
		col := ucsCollector(t, e)
		now := time.Now()
		r, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		want := stateValue(r, "sanset_ucs_vhbas", "ucs-01")
		for i, msg := range []string{"Central database busy", "HTML page"} {
			r, err := col.Cycle(context.Background(), now.Add(time.Duration(i+1)*time.Hour))
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Errorf("read %d: err %v, want %q", i+2, err, msg)
			}
			if got := stateValue(r, "sanset_ucs_vhbas", "ucs-01"); got != want || want <= 0 {
				t.Errorf("read %d: ucs-01 vHBAs %v, want %v kept", i+2, got, want)
			}
		}
		if n := e.UCSOpenSessions(); n != 0 {
			t.Errorf("%d sessions left open", n)
		}
	})

	t.Run(FaultUCSLostVisibility, func(t *testing.T) {
		e := New(Small, 1).with()
		col := ucsCollector(t, e)
		now := time.Now()
		r, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		want := stateValue(r, "sanset_ucs_vhbas", "ucs-02")
		if want <= 0 {
			t.Fatalf("ucs-02 has no vHBAs in the clean estate")
		}
		e.SetFaults(FaultUCSLostVisibility)
		if a := ucsAnswer(e, `<configResolveClass cookie="c" classId="adaptorHostFcIf"/>`); strings.Contains(a, "compute/sys-1002/") {
			t.Fatal("ucs-02 rows still answered")
		}
		for i := 1; i <= 4; i++ { // longer than the 3-read guard
			r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if got := stateValue(r, "sanset_ucs_vhbas", "ucs-02"); got != want {
				t.Errorf("read %d: ucs-02 vHBAs %v, want %v", i, got, want)
			}
			if stateValue(r, "sanset_ucs_domain_stale", "ucs-02") != 1 || stateValue(r, "sanset_ucs_domain_stale", "ucs-01") != 0 {
				t.Errorf("read %d: stale flags wrong", i)
			}
		}
	})

	t.Run(FaultUCSSlow, func(t *testing.T) {
		old := UCSSlowDelay
		UCSSlowDelay = 30 * time.Millisecond
		defer func() { UCSSlowDelay = old }()
		e := New(Small, 1).with(FaultUCSSlow)
		r, err := ucsCollector(t, e).Cycle(context.Background(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if r.Pull.Duration < time.Duration(r.Pull.Calls)*UCSSlowDelay {
			t.Errorf("%d calls in %v", r.Pull.Calls, r.Pull.Duration)
		}
		if n := e.UCSOpenSessions(); n != 0 {
			t.Errorf("%d sessions left open", n)
		}
	})

	// Every UCS fault mode, many cycles: no session is ever left open
	// (session-expiry's first cookie is dropped by Central itself).
	t.Run("no-leak", func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSError200, FaultUCSLostVisibility, FaultUCSClassError, FaultUCSNoAdaptors, FaultUCSOddWWPNs)
		col := ucsCollector(t, e)
		now := time.Now()
		for i := 0; i < 12; i++ {
			col.Cycle(context.Background(), now.Add(time.Duration(i)*30*time.Minute))
		}
		if n := e.UCSOpenSessions(); n != 0 {
			t.Errorf("%d sessions left open", n)
		}
	})
}

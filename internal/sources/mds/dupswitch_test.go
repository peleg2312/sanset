package mds

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The same switch configured under two names is polled twice: after the
// inventory both sources say so (reason, problem, probe), nothing is dropped.
func TestSameSwitchTwoNames(t *testing.T) {
	ResetIdentities()
	defer ResetIdentities()
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	cycle := func(name string, at time.Time) string {
		src := testSource(t, srv.URL)
		src.Name = name
		src.Budget.MaxCallsPerSecond = 1000
		src.MDS.Optics, src.MDS.Health = new(bool), new(bool)
		c, _ := New(src, nil)
		r, err := NewCollector(c, "").Cycle(context.Background(), at)
		if err != nil {
			t.Fatal(err)
		}
		return r.Pull.Reason
	}
	tests := []struct {
		name, src string
		at        time.Duration
		want      string
	}{
		{"first name alone", "mds-a1", 0, ""},
		{"second name: same switch", "mds-a1-by-ip", time.Minute, "same switch as source mds-a1"},
		{"first name again sees the second", "mds-a1", 5 * time.Minute, "same switch as source mds-a1-by-ip"},
		{"other one gone for hours: fine", "mds-a1", 5 * time.Hour, ""},
	}
	for _, tc := range tests {
		got := cycle(tc.src, now.Add(tc.at))
		if (tc.want == "") != !strings.Contains(got, "same switch as") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: reason %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Two switches behind one jump host (same host, other ports) are not the same
// switch; the same host:port is.
func TestIdentitiesAddressHasPort(t *testing.T) {
	a := identities(&Inventory{SwitchWWN: "20:00:00:00:00:00:00:01", MgmtIP: "127.0.0.1"}, pollAddr("https://127.0.0.1:19020"))
	b := identities(&Inventory{SwitchWWN: "20:00:00:00:00:00:00:02", MgmtIP: "127.0.0.1"}, pollAddr("https://127.0.0.1:19021"))
	c := identities(&Inventory{MgmtIP: "127.0.0.1"}, pollAddr("https://127.0.0.1:19020"))
	shared := func(x, y []string) bool {
		for _, i := range x {
			for _, j := range y {
				if i == j {
					return true
				}
			}
		}
		return false
	}
	if shared(a, b) {
		t.Errorf("other ports flagged as one switch: %v %v", a, b)
	}
	if !shared(a, c) {
		t.Errorf("same host:port not matched: %v %v", a, c)
	}
}

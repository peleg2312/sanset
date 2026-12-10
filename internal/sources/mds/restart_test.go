package mds

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A new collector (pod restart, leader failover to the other replica, a
// config reload) starts from the switch's saved inventory: when its first
// hourly read has the zoneset refused, the saved zones are kept and their
// read time with them, instead of a file with no zones replacing them.
func TestNewCollectorKeepsSavedZones(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	if _, err := NewCollector(c, dir).Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	saved, _ := LoadDir(dir)
	if len(saved) != 1 || !saved[0].ZonesRead || len(saved[0].Zones) == 0 || !saved[0].ZonesAt.Equal(now) {
		t.Fatalf("first read: %+v", saved)
	}
	zones := len(saved[0].Zones)

	fs.fail = map[string]bool{"show zoneset active": true}
	later := now.Add(2 * time.Hour)
	if _, err := NewCollector(c, dir).Cycle(context.Background(), later); err == nil {
		t.Error("refused zoneset not reported")
	}
	saved, _ = LoadDir(dir)
	if len(saved) != 1 || !saved[0].ZonesRead || len(saved[0].Zones) != zones {
		t.Fatalf("after restart and a refused zoneset: zones read %v, %d zones (want %d)", saved[0].ZonesRead, len(saved[0].Zones), zones)
	}
	if !saved[0].ZonesAt.Equal(now) || !saved[0].Collected.Equal(later) {
		t.Errorf("zones_at %v collected %v: the kept zones must keep their read time", saved[0].ZonesAt, saved[0].Collected)
	}
}

// "show flogi database" that answers 200 with no login it can read (a new
// release's layout, a cut-short read) while F ports are up: the last logins
// are kept and the cycle says why, instead of a saved inventory with no
// login turning every HBA on the switch into "not logged in".
func TestEmptyFLOGIKeepsLogins(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"empty table", `{"TABLE_flogi_entry": {"ROW_flogi_entry": []}}`},
		{"unknown layout", `{"TABLE_flogi": {"ROW_flogi": [{"zzz": "fc1/1", "yyy": "21:00:00:24:ff:00:00:01"}]}}`},
		{"empty body", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeSwitch{t: t}
			srv := httptest.NewServer(fs)
			defer srv.Close()
			c, err := New(testSource(t, srv.URL), nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			col := NewCollector(c, dir)
			now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
			if _, err := col.Cycle(context.Background(), now); err != nil {
				t.Fatal(err)
			}
			saved, _ := LoadDir(dir)
			want := len(saved[0].Logins)
			if want == 0 {
				t.Fatal("fixture has no logins")
			}
			fs.overrideRaw = map[string]string{"show flogi database": tc.body}
			fs.noText = map[string]bool{"show flogi database": true}
			_, err = col.Cycle(context.Background(), now.Add(time.Hour))
			if err == nil || !strings.Contains(err.Error(), "no login read") {
				t.Errorf("err %v, want it to say no login was read", err)
			}
			saved, _ = LoadDir(dir)
			if len(saved) != 1 || len(saved[0].Logins) != want {
				t.Errorf("saved logins %d, want the last %d kept", len(saved[0].Logins), want)
			}
			// A brand-new collector with no saved file does not save an empty list.
			dir2 := t.TempDir()
			if _, err := NewCollector(c, dir2).Cycle(context.Background(), now.Add(2*time.Hour)); err == nil {
				t.Error("no error for an empty FLOGI read")
			}
			if got, _ := LoadDir(dir2); len(got) != 0 {
				t.Errorf("an inventory with no login was saved: %d logins", len(got[0].Logins))
			}
		})
	}
}

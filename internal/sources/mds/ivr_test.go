package mds

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"
)

var wantIVR = []IVRZone{
	{Zoneset: "IVR_ZONESET1", Name: "ivr_zone1", Members: []IVRMember{
		{WWPN: "21:00:00:e0:8b:1f:fe:d9", VSAN: 10, AFID: 1}, {WWPN: "21:00:00:04:cf:8c:53:13", VSAN: 20, AFID: 1}}},
	{Zoneset: "IVR_ZONESET1", Name: "ivr_zone2", Members: []IVRMember{
		{WWPN: "21:00:00:e0:8b:1f:fe:da", VSAN: 10}, {Alias: "pmax_fa2", VSAN: 30}}},
}

func TestParseIVRZones(t *testing.T) {
	txt, _ := os.ReadFile("testdata/ivr_zoneset.txt")
	raw, _ := os.ReadFile("testdata/ivr_zoneset.json")
	var js any
	if err := json.Unmarshal(raw, &js); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body any
		want []IVRZone
	}{
		{"text (Cisco TechNote 200087 layout)", string(txt), wantIVR},
		{"json (guessed keys)", js, wantIVR},
		{"empty text: IVR on, nothing active", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseIVRZones(tc.body); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// IVR read hourly with the zones: refused (no feature ivr) is no error and is
// not asked again for a day; read as JSON or, in an unknown layout, as text.
func TestCollectorIVR(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override string
		want     int
		off      bool
	}{
		{"no IVR on the switch", "", 0, true},
		{"IVR zoneset JSON", "ivr_zoneset.json", 2, false},
		{"unknown JSON layout: printed form", "ivr_unknown_layout.json", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeSwitch{t: t}
			if tc.override != "" {
				fs.override = map[string]string{cmdIVR: tc.override}
			}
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
				t.Fatalf("cycle: %v", err)
			}
			saved, _ := LoadDir(dir)
			if len(saved) != 1 || len(saved[0].IVRZones) != tc.want {
				t.Fatalf("IVR zones saved %+v, want %d", saved, tc.want)
			}
			if !col.ivrOff.IsZero() != tc.off {
				t.Errorf("ivrOff %v, want set: %v", col.ivrOff, tc.off)
			}
		})
	}
}

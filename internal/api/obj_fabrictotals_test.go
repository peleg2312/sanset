package api

import (
	"context"
	"math"
	"net/url"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
)

// An MDS switch, a UCS FI and a fabric each draw a total (UX audit F131):
// Rx and Tx, busy and the busiest port, with history and a normal band.
// Over a small demo estate with its fake VictoriaMetrics.
func TestFabricTotals(t *testing.T) {
	s, h := demoSpeedServer(t, demo.Scale{VCenters: 1, Hosts: 40, VMs: 400})
	snap, err := s.Snaps.Get()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sws, err := snap.Switches(ctx)
	if err != nil || len(sws) == 0 {
		t.Fatalf("switches: %v", err)
	}
	fis, err := snap.FIs(ctx)
	if err != nil || len(fis) == 0 {
		t.Fatalf("FIs: %v (%d)", err, len(fis))
	}
	for _, c := range []struct {
		kind string
		q    url.Values
	}{
		{"mds-switch", url.Values{"name": {sws[0].Name}}},
		{"fi", url.Values{"domain": {fis[0].Domain}, "side": {fis[0].Side}}},
		{"fabric", url.Values{"fabric": {"A"}}},
		{"fabric", url.Values{"fabric": {"B"}, "fsite": {sws[len(sws)-1].Site}}},
	} {
		path := "/api/obj/" + c.kind + "?" + c.q.Encode() + "&range=6h"
		var p ObjPage
		if code := get(t, h, path, &p); code != 200 {
			t.Errorf("%s: %d", path, code)
			continue
		}
		got := map[string]ObjMetric{}
		for _, m := range p.Metrics {
			if m.Total && len(m.Points) >= 2 && m.Now != nil {
				got[m.Key] = m
			}
		}
		for _, k := range []string{"t_rx", "t_tx", "t_busy", "t_peak"} {
			if _, ok := got[k]; !ok {
				t.Errorf("%s: no total %s (have %v)", path, k, len(got))
			}
		}
		if b, ok := got["t_busy"]; ok {
			if *b.Now <= 0 || *b.Now > 100 || b.NormalLo == nil || b.NormalHi == nil {
				t.Errorf("%s: busy %+v", path, b)
			}
			if pk, ok := got["t_peak"]; ok && *pk.Now+0.5 < *b.Now {
				t.Errorf("%s: busiest port %.1f%% under the whole %.1f%%", path, *pk.Now, *b.Now)
			}
		}
	}
	if code := get(t, h, "/api/obj/mds-switch?name=nope", &ObjPage{}); code != 404 {
		t.Errorf("unknown switch: %d", code)
	}
}

// busyOf: the busier of Rx and Tx over the line rate, point by point.
func TestBusyOf(t *testing.T) {
	rx := &ObjMetric{Points: [][2]float64{{1, 100}, {2, 300}}, Normal: fp(100)}
	tx := &ObjMetric{Points: [][2]float64{{1, 200}, {2, 100}}, Normal: fp(150)}
	b := busyOf(rx, tx, 1000)
	if b == nil || len(b.Points) != 2 || b.Points[0][1] != 20 || b.Points[1][1] != 30 || *b.Now != 30 || *b.Peak != 30 || math.Abs(*b.Normal-15) > 1e-9 {
		t.Fatalf("%+v", b)
	}
	if busyOf(rx, tx, 0) != nil || busyOf(nil, tx, 1) != nil {
		t.Fatal("no line rate or no Rx: no busy")
	}
}

// A port-channel member carries its channel's link (UX audit F132), not "nothing logged in".
func TestTopMembers(t *testing.T) {
	ps := []TopPort{
		{Switch: "s", Port: "port-channel102", Link: "fi", Kind: "host", FI: "dom/A", Hosts: 40, Attached: "UCS FI dom/A"},
		{Switch: "s", Port: "fc2/33", Link: "other", Kind: "other"},
		{Switch: "s", Port: "fc1/1", Link: "host", Kind: "host", Host: "vc/h", Attached: "h"},
	}
	topMembers(ps, map[string]string{"s/fc2/33": "port-channel102"})
	if m := ps[1]; m.Member != "port-channel102" || m.Link != "fi" || m.Kind != "host" || m.FI != "dom/A" || m.Attached != "UCS FI dom/A" {
		t.Fatalf("%+v", m)
	}
	if ps[2].Member != "" || ps[2].Attached != "h" {
		t.Fatalf("%+v", ps[2])
	}
}

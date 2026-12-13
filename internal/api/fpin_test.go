package api

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestFPINCheck(t *testing.T) {
	last := time.Date(2026, 12, 10, 10, 35, 0, 0, time.UTC)
	for _, tc := range []struct {
		rows  []FPINRow
		state string
		ok    bool
	}{
		{nil, "", false},
		{[]FPINRow{{Type: "congestion", Count: 3, Last: last, Array: "000120000001"}}, "warn", true},
		{[]FPINRow{{Type: "congestion", Count: 9, Last: last}, {Type: "peer-congestion", Count: 1, Last: last}}, "bad", true},
		{[]FPINRow{{Type: "link-integrity", Count: 40, Last: last}}, "warn", true},
	} {
		c, ok := fpinCheck(tc.rows)
		if ok != tc.ok || ok && c.State != tc.state {
			t.Errorf("%v: %v %q, want %v %q", tc.rows, ok, c.State, tc.ok, tc.state)
		}
	}
	it := &DiagItem{Checks: []Check{}}
	if fpinEvidence(it) != "" {
		t.Error("evidence without a check")
	}
	c, _ := fpinCheck([]FPINRow{{Type: "congestion", Count: 12, Last: last, Array: "000120000001", Port: "OR-1C:0"}})
	it.Checks = append(it.Checks, c)
	if e := fpinEvidence(it); !strings.Contains(e, "12 FPIN notices") || !strings.Contains(e, "OR-1C:0") {
		t.Errorf("evidence %q", e)
	}
	f := fpinFilter{Host: "esx-01.corp", Types: []string{"congestion"}}
	if !f.match(FPINRow{Host: "esx-01", Type: "congestion"}) || f.match(FPINRow{Host: "esx-02", Type: "congestion"}) || f.match(FPINRow{Host: "esx-01", Type: "delivery"}) {
		t.Error("filter")
	}
}

// The demo's slow-drain host: its notices are listed with its host and
// switch port, show on /api/events and the host's notices reach its
// diagnosis as evidence for slow drain.
func TestDemoFPIN(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{Direct: &demo.Metrics{E: e}}}
	h := srv.Handler()
	cases := e.FPINCases()
	if len(cases) != 2 {
		t.Fatalf("%d planted cases", len(cases))
	}
	var r fpinResp
	if code := get(t, h, "/api/fpin", &r); code != 200 {
		t.Fatalf("fpin: %d", code)
	}
	if r.Read == 0 || r.RowsN != 2 || r.Totals["congestion"] < 30 || r.Totals["link-integrity"] != 1 {
		t.Fatalf("answer %+v", r)
	}
	sd := cases[0]
	var row *FPINRow
	for i := range r.Rows {
		if r.Rows[i].Type == "congestion" {
			row = &r.Rows[i]
		}
	}
	if row == nil || row.Host != sd.Host || row.VC != sd.VC || row.Switch == "" || row.SwitchPort == "" {
		t.Fatalf("slow-drain row %+v, want host %s", row, sd.Host)
	}
	var one fpinResp
	get(t, h, "/api/fpin?vc="+url.QueryEscape(sd.VC)+"&host="+url.QueryEscape(sd.Host), &one)
	if one.RowsN != 1 {
		t.Errorf("host filter: %d rows", one.RowsN)
	}
	var ev eventsResp
	get(t, h, "/api/events", &ev)
	if ev.ArrayFPIN == nil || ev.ArrayFPIN.RowsN != 2 {
		t.Errorf("events without syslog: ArrayFPIN %+v", ev.ArrayFPIN)
	}
	var vm string
	for _, s := range e.Scenarios {
		if s.Cause == "fab-slow-drain-host" {
			vm = s.VM
		}
	}
	var d Diagnosis
	if code := get(t, h, "/api/vms/"+url.PathEscape(sd.VC)+"/"+url.PathEscape(vm)+"/diagnosis", &d); code != 200 {
		t.Fatalf("diagnosis: %d", code)
	}
	if d.Verdict.Case != "fab-slow-drain-host" {
		t.Errorf("verdict %s, want fab-slow-drain-host", d.Verdict.Case)
	}
	if !strings.Contains(d.Verdict.Detail, "FPIN") {
		t.Errorf("slow-drain detail has no FPIN evidence: %s", d.Verdict.Detail)
	}
	found := false
	for _, hop := range d.Hops {
		for _, it := range hop.Items {
			if findCheck(&it, fpinCheckLabel) != nil {
				found = true
			}
		}
	}
	if !found {
		t.Error("no FPIN check on the host-side port")
	}
}

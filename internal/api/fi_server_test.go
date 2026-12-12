package api

import (
	"strings"
	"testing"
)

// fakeTry answers instant queries from canned series: the first entry whose
// needle is in the query, every series passed through key.
type fakeSeries struct {
	labels map[string]string
	v      float64
}

func fakeTry(t *testing.T, canned map[string][]fakeSeries) tryFunc {
	return func(q string, key func(map[string]string) string) map[string]float64 {
		out := map[string]float64{}
		best := ""
		for needle := range canned { // "a&&b": every part in the query; the longest wins
			all := true
			for _, part := range strings.Split(needle, "&&") {
				all = all && strings.Contains(q, part)
			}
			if all && len(needle) > len(best) {
				best = needle
			}
		}
		for _, s := range canned[best] {
			out[key(s.labels)] = s.v
		}
		return out
	}
}

func TestServerPortsAndBladeLinks(t *testing.T) {
	lnk := func(fi, port, ch, iom, ip string) map[string]string {
		return map[string]string{"instance": "ucs-01", "fi": fi, "port": port, "chassis": ch, "iom": iom, "iom_port": ip}
	}
	canned := map[string][]fakeSeries{
		"sanset_ucs_server_port_up": {{lnk("A", "1/1", "chassis-1", "1", "1"), 1}, {lnk("A", "1/2", "chassis-1", "1", "2"), 0},
			{lnk("A", "1/10", "chassis-2", "1", "1"), 1}, {lnk("B", "1/1", "chassis-1", "2", "1"), 1}},
		"sanset_ucs_server_port_speed_gbps": {{lnk("A", "1/1", "", "", ""), 10}, {lnk("A", "1/2", "", "", ""), 10}, {lnk("A", "1/10", "", "", ""), 10}, {lnk("B", "1/1", "", "", ""), 10}},
		// 1/1: 1 GB/s from the FI to the IOM, 0.2 GB/s back: 80% of 10 Gbps.
		"sanset_ucs_server_port_tx_bytes_total": {{lnk("A", "1/1", "", "", ""), 1e9}},
		"sanset_ucs_iom_port_tx_bytes_total":    {{map[string]string{"instance": "ucs-01", "chassis": "chassis-1", "iom": "1", "port": "1"}, 2e8}},
		serverPortErrRE:                         {{lnk("A", "1/1", "", "", ""), 4}},
		iomPortErrRE + `&&kind="fabric"`:        {{map[string]string{"instance": "ucs-01", "chassis": "chassis-1", "iom": "1", "port": "1"}, 3}},
		"sanset_ucs_server_stats_available":     {{map[string]string{}, 1}},
		"sanset_ucs_iom_port_up": {{map[string]string{"instance": "ucs-01", "fi": "A", "server": "chassis-1/blade-3", "chassis": "chassis-1", "iom": "1", "port": "5"}, 1},
			{map[string]string{"instance": "ucs-01", "fi": "B", "server": "chassis-1/blade-3", "chassis": "chassis-1", "iom": "2", "port": "5"}, 1}},
		iomPortErrRE + `&&kind="host"`:     {{map[string]string{"instance": "ucs-01", "fi": "A", "server": "chassis-1/blade-3"}, 120}},
		"sanset_ucs_vhba_rx_errors_total":  {{map[string]string{"wwpn": "20:00:00:25:b5:aa:00:01"}, 31}},
		"sanset_ucs_vhba_rx_dropped_total": {{map[string]string{"wwpn": "20:00:00:25:b5:aa:00:01"}, 2}},
		"sanset_ucs_vhba_rx_bytes_total":   {{map[string]string{"wwpn": "20:00:00:25:b5:aa:00:01"}, 5e7}},
	}
	try := fakeTry(t, canned)
	ports, stats := serverPorts(try, []string{"ucs-01"}, "A")
	a := ports["ucs-01/A"]
	if !stats || len(a) != 3 || a[0].Port != "1/1" || a[1].Port != "1/2" || a[2].Chassis != "chassis-2" {
		t.Fatalf("ports %+v", a)
	}
	if a[0].Util == nil || *a[0].Util != 0.8 || a[0].Errors == nil || *a[0].Errors != 7 || !a[0].Up || a[1].Up || a[0].Speed != 10 {
		t.Errorf("link 1/1 %+v util %v errors %v", a[0], a[0].Util, a[0].Errors)
	}
	bl := bladeLinks(try, []bladeKey{
		{WWPN: "20:00:00:25:b5:aa:00:01", Domain: "ucs-01", Side: "A", Server: "chassis-1/blade-3"},
		{WWPN: "20:00:00:25:b5:aa:00:02", Domain: "ucs-01", Side: "B", Server: "chassis-1/blade-3"},
		{WWPN: "20:00:00:25:b5:aa:00:09", Domain: "ucs-01", Side: "A"}, // no server: not read
	})
	if len(bl) != 2 {
		t.Fatalf("blade links %d", len(bl))
	}
	b := bl["20:00:00:25:b5:aa:00:01"]
	if b.Chassis != "chassis-1" || b.IOM != "1" || b.HostPort != "5" || b.HostPortUp == nil || !*b.HostPortUp {
		t.Errorf("host port %+v", b)
	}
	// Chassis-1 on FI-A through IOM 1: 1/1 (up, busy) and 1/2 (down); chassis-2's link is not this blade's.
	if b.Links != 2 || b.LinksUp != 1 || *b.LinkUtil != 0.8 || *b.LinkErrors != 7 || *b.HostPortErrors != 120 || *b.VHBAErrors != 31 || *b.VHBADropped != 2 || !b.StatsAvailable {
		t.Errorf("blade A %+v", b)
	}
	if e := b.bladeErrors(); e == nil || *e != 153 {
		t.Errorf("blade errors %v", e)
	}
	if b2 := bl["20:00:00:25:b5:aa:00:02"]; b2.Links != 1 || b2.LinksUp != 1 || b2.VHBAErrors != nil {
		t.Errorf("blade B %+v", b2)
	}

	// The FI step: blade errors bad (153 >= 10), one of two links down (warn), server-port errors 7 (warn).
	fd := &fiDiag{blades: bl}
	cs := fd.bladeChecks(FIHealth{Domain: "ucs-01", Side: "A"})
	if len(cs) != 4 {
		t.Fatalf("checks %+v", cs)
	}
	want := map[string]string{"Blade link errors": "bad", "Chassis links to this FI down": "warn", "Errors on the chassis' FI server ports": "warn", "Utilisation of the chassis' FI server ports": ""}
	for _, c := range cs {
		for pre, st := range want {
			if strings.HasPrefix(c.Label, pre) && st != "" && c.State != st {
				t.Errorf("%s: %s (%s), want %s", c.Label, c.State, c.Note, st)
			}
		}
	}
	if !strings.Contains(cs[0].Note, "chassis-1/blade-3") || !strings.Contains(cs[0].Note, "IOM 1 host port 5") {
		t.Errorf("blade note %q", cs[0].Note)
	}
	if fd.bladeChecks(FIHealth{Domain: "ucs-02", Side: "A"}) != nil {
		t.Error("checks for an FI with no blade on the path")
	}
}

// UCS Central without counters: states only, every count check "nodata" with the reason.
func TestBladeChecksNoStats(t *testing.T) {
	try := fakeTry(t, map[string][]fakeSeries{
		"sanset_ucs_server_port_up": {{map[string]string{"instance": "d", "fi": "A", "port": "1/1", "chassis": "chassis-1", "iom": "1", "iom_port": "1"}, 1}},
		"sanset_ucs_iom_port_up":    {{map[string]string{"instance": "d", "fi": "A", "server": "chassis-1/blade-1", "chassis": "chassis-1", "iom": "1", "port": "1"}, 1}},
	})
	bl := bladeLinks(try, []bladeKey{{WWPN: "w1", Domain: "d", Side: "A", Server: "chassis-1/blade-1"}})
	if b := bl["w1"]; b.StatsAvailable || b.Links != 1 || b.LinksUp != 1 {
		t.Fatalf("%+v", b)
	}
	fd := &fiDiag{blades: bl}
	for _, c := range fd.bladeChecks(FIHealth{Domain: "d", Side: "A"}) {
		if strings.HasPrefix(c.Label, "Chassis links") {
			if c.State != "ok" {
				t.Errorf("%s: %s", c.Label, c.State)
			}
			continue
		}
		if c.State != "nodata" || !strings.Contains(c.Note, "UCS Central") {
			t.Errorf("%s: %s %q", c.Label, c.State, c.Note)
		}
	}
	if n := fd.notCollected(); len(n) != 0 {
		// notCollected speaks only when the FI step has FIs.
		t.Logf("%v", n)
	}
}

func TestNatLess(t *testing.T) {
	for _, c := range [][2]string{{"chassis-2", "chassis-10"}, {"1/2", "1/10"}, {"1/2", "1/2/1"}, {"chassis-1", "fex-1"}} {
		if !natLess(c[0], c[1]) || natLess(c[1], c[0]) {
			t.Errorf("%s < %s", c[0], c[1])
		}
	}
}

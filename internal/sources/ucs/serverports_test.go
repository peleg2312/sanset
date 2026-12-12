package ucs

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

func TestServerPortDns(t *testing.T) {
	for _, tc := range []struct {
		dn                  string
		ch, iom, kind, port string
		ok                  bool
	}{
		{"sys/chassis-1/slot-1/fabric/port-3", "chassis-1", "1", "fabric", "3", true},
		{"compute/sys-1008/chassis-12/slot-2/host/port-17", "chassis-12", "2", "host", "17", true},
		{"sys/chassis-1/slot-1/host/aggr-port-1/port-2", "chassis-1", "1", "host", "1/2", true},
		{"sys/fex-101/slot-1/fabric/port-1", "fex-101", "1", "fabric", "1", true},
		{"sys/switch-A/slot-1/switch-ether/port-1", "", "", "", "", false},
		{"sys/chassis-1/slot-1/fabric/port-3/err-stats", "", "", "", "", false},
	} {
		ch, iom, kind, port, ok := iomPort(tc.dn)
		if ok != tc.ok || ch != tc.ch || iom != tc.iom || kind != tc.kind || port != tc.port {
			t.Errorf("iomPort(%s) = %s %s %s %s %v", tc.dn, ch, iom, kind, port, ok)
		}
	}
	for dn, want := range map[string]string{
		"sys/switch-A/slot-1/switch-ether/port-17":                  "A 1/17",
		"compute/sys-1008/switch-b/slot-1/switch-ether/port-5":      "B 1/5",
		"sys/switch-A/slot-1/switch-ether/aggr-port-49/port-2":      "A 1/49/2",
		"sys/switch-A/slot-1/switch-fc/port-1":                      "",
		"compute/sys-1008/chassis-1/slot-1/fabric/port-1/err-stats": "",
	} {
		fi, port, ok := fiEthPort(dn)
		got := ""
		if ok {
			got = fi + " " + port
		}
		if got != want {
			t.Errorf("fiEthPort(%s) = %q, want %q", dn, got, want)
		}
	}
	for dn, want := range map[string]string{
		"sys/chassis-1/blade-3": "chassis-1/blade-3", "chassis-1/blade-3": "chassis-1/blade-3",
		"compute/sys-1008/chassis-2/blade-8/adaptor-1/host-fc-1": "chassis-2/blade-8", "sys/rack-unit-4": "rack-unit-4", "org-root/ls-x": "",
	} {
		if got := ServerKey(dn); got != want {
			t.Errorf("ServerKey(%s) = %q, want %q", dn, got, want)
		}
	}
}

func sampleMap(ss []metrics.Sample) map[string]metrics.Sample {
	m := map[string]metrics.Sample{}
	for _, s := range ss {
		k := s.Name
		for _, l := range s.Labels {
			if l.Name != "source" {
				k += "," + l.Name + "=" + l.Value
			}
		}
		m[k] = s
	}
	return m
}

// UCS Manager answers every class: links, blades, VIC interfaces and their counters.
func TestServerPortsManager(t *testing.T) {
	f := &fakeUCSM{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	inv := col.invs[0]
	// The sfp-not-present port on no FI is left out; the B link names its FI port from peerSlotId/peerPortId.
	if len(inv.ServerLinks) != 3 || inv.ServerLinks[2] != (IOMLink{FI: "B", Chassis: "chassis-1", IOM: "2", Port: "1", FIPort: "1/1", State: "link-down", Speed: 10}) {
		t.Fatalf("links %+v", inv.ServerLinks)
	}
	if len(inv.HostPorts) != 2 || inv.HostPorts[0] != (IOMHostPort{FI: "A", Chassis: "chassis-1", IOM: "1", Port: "1", Server: "chassis-1/blade-1", Adaptor: "adaptor-1/ext-eth-1", State: "up"}) ||
		inv.HostPorts[1].FI != "B" {
		t.Fatalf("host ports %+v", inv.HostPorts)
	}
	if inv.VHBAs[0].HostIf != "adaptor-1/host-fc-1" || inv.VHBAs[1].HostIf != "adaptor-1/host-fc-2" {
		t.Errorf("host ifs %+v", inv.VHBAs)
	}
	got := sampleMap(r.State)
	at := time.Date(2026, 12, 8, 21, 55, 0, 0, time.UTC)
	for _, tc := range []struct {
		key string
		v   float64
		at  time.Time
	}{
		{"sanset_ucs_server_port_up,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,iom_port=1,port=1/1", 1, now},
		{"sanset_ucs_server_port_up,chassis=chassis-1,fi=B,instance=ucs-dc1,iom=2,iom_port=1,port=1/1", 0, now},
		{"sanset_ucs_server_port_speed_gbps,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,iom_port=2,port=1/2", 10, now},
		{"sanset_ucs_iom_port_up,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,kind=host,port=1,server=chassis-1/blade-1", 1, now},
		{"sanset_ucs_server_port_crc_errors_total,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,port=1/1", 12, at},
		{"sanset_ucs_server_port_out_discards_total,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,port=1/1", 3, at},
		{"sanset_ucs_server_port_tx_bytes_total,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,port=1/1", 912345678901, at},
		{"sanset_ucs_iom_port_tx_bytes_total,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,kind=fabric,port=1", 812345678901, at},
		{"sanset_ucs_iom_port_crc_errors_total,chassis=chassis-1,fi=A,instance=ucs-dc1,iom=1,kind=host,port=1,server=chassis-1/blade-1", 840, at},
		{"sanset_ucs_vhba_rx_errors_total,fi=A,instance=ucs-dc1,server=chassis-1/blade-1,vhba=fc0,wwpn=20:00:00:25:b5:aa:00:01", 31, at},
		{"sanset_ucs_vhba_rx_dropped_total,fi=A,instance=ucs-dc1,server=chassis-1/blade-1,vhba=fc0,wwpn=20:00:00:25:b5:aa:00:01", 4, at},
		{"sanset_ucs_vhba_tx_bytes_total,fi=B,instance=ucs-dc1,server=chassis-1/blade-1,vhba=fc1,wwpn=20:00:00:25:b5:aa:00:03", 7100000, at},
		{"sanset_ucs_server_stats_available,instance=ucs-dc1", 1, now},
	} {
		s, ok := got[tc.key]
		if !ok || s.Value != tc.v || !s.Time.Equal(tc.at) {
			t.Errorf("%s: %v %v %v", tc.key, ok, s.Value, s.Time)
		}
	}
	for k := range got {
		// An FI port that is no server port (port-40) and a host port with no blade (port-3) are left out.
		if strings.Contains(k, "port=1/40") || strings.Contains(k, "kind=host,port=3") {
			t.Errorf("unknown port exported: %s", k)
		}
	}
	// Inventory hash ignores the server ports: a link state change rebuilds no topology.
	h := inv.Hash()
	inv.ServerLinks[0].State = "down"
	if inv.Hash() != h {
		t.Error("server port state changed the inventory hash")
	}
}

// UCS Central keeps no statistics: the hourly read gets the states, the
// counters are asked once an hour (and remembered absent), never every 5 minutes.
func TestServerPortsCentralNoStats(t *testing.T) {
	f := &fakeUCSM{t: t, dir: "central"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	var d *Inventory
	for _, inv := range col.invs {
		if inv.SysID == "1008" {
			d = inv
		}
	}
	if d == nil || len(d.ServerLinks) != 2 || d.ServerLinks[0].FIPort != "1/5" || d.ServerLinks[0].Speed != 40 || len(d.HostPorts) != 2 || d.HostPorts[1].FI != "B" {
		t.Fatalf("central server ports %+v", d)
	}
	if d.VHBAs[0].HostIf != "adaptor-1/host-fc-1" {
		t.Errorf("central host if %+v", d.VHBAs[0])
	}
	got := sampleMap(r.State)
	if s := got["sanset_ucs_server_stats_available,instance=ucs-dc1"]; s.Value != 0 {
		t.Errorf("stats available %v", s.Value)
	}
	for k := range got {
		if strings.HasSuffix(strings.SplitN(k, ",", 2)[0], "_total") && strings.HasPrefix(k, "sanset_ucs_") && !strings.HasPrefix(k, "sanset_ucs_fc_port") {
			t.Errorf("counter from a Central without statistics: %s", k)
		}
	}
	f.classes = nil
	if _, err := col.Cycle(context.Background(), now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, cl := range f.classes {
		if cl == "etherErrStats" || cl == "etherTxStats" || cl == "adaptorVnicStats" {
			t.Errorf("5-minute cycle asked %s of a Central that has no statistics: %v", cl, f.classes)
		}
	}
}

// server_ports: false asks none of the new classes and exports none of the series.
func TestServerPortsOff(t *testing.T) {
	f := &fakeUCSM{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	src := source(t, srv.URL)
	off := false
	src.UCS.ServerPorts = &off
	c, _ := New(src, nil)
	col := NewCollector(c, t.TempDir())
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.classes, ",") != "lsServer,vnicFc,fcPIo,fabricFcSanPcEp,fabricFcSanPc,dcxVc,fcStats,fcErrStats,faultInst" {
		t.Errorf("classes %v", f.classes)
	}
	for _, s := range r.State {
		if strings.HasPrefix(s.Name, "sanset_ucs_server_") || strings.HasPrefix(s.Name, "sanset_ucs_iom_") || strings.HasPrefix(s.Name, "sanset_ucs_vhba_") {
			t.Errorf("series with server_ports off: %s", s.Name)
		}
	}
	cfg, err := config.Parse([]byte("sources:\n  - {name: u, type: ucs, url: https://u, username: x, password_env: P, ucs: {server_ports: false}}\n  - {name: v, type: ucs, url: https://v, username: x, password_env: P}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].UCS.ServerPortsOn() || !cfg.Sources[1].UCS.ServerPortsOn() {
		t.Error("server_ports flag not read (default on)")
	}
}

// Budget: the 5-minute cycle of a UCS Manager adds exactly the 3 counter
// calls, the hourly read 3 (2 on Central), one session each.
func TestServerPortsBudget(t *testing.T) {
	for _, tc := range []struct {
		mode, dir       string
		hourly, fiveMin int // configResolveClass calls added by server_ports
	}{
		{"manager", "", 6, 3},
		{"central", "central", 2 + 5, 0}, // Central: etherErrStats asked at each of the 5 data managers once an hour; absent, the other two are not asked
	} {
		count := func(on bool) (int, int) {
			f := &fakeUCSM{t: t, dir: tc.dir}
			srv := httptest.NewServer(f)
			defer srv.Close()
			src := sourceMode(t, srv.URL, tc.mode)
			src.UCS.ServerPorts = &on
			c, _ := New(src, nil)
			col := NewCollector(c, t.TempDir())
			now := time.Now()
			col.Cycle(context.Background(), now)
			h := len(f.classes)
			f.classes = nil
			col.Cycle(context.Background(), now.Add(5*time.Minute))
			if f.logouts.Load() != 2 {
				t.Errorf("%s: sessions not closed", tc.mode)
			}
			return h, len(f.classes)
		}
		h1, m1 := count(true)
		h0, m0 := count(false)
		if h1-h0 != tc.hourly || m1-m0 != tc.fiveMin {
			t.Errorf("%s: added %d calls hourly, %d per 5 min; want %d, %d", tc.mode, h1-h0, m1-m0, tc.hourly, tc.fiveMin)
		}
	}
}

// A refused etherSwitchIntFIo keeps the last read's server ports.
func TestServerPortsRefusedKept(t *testing.T) {
	inv := &Inventory{Domain: "d", unread: map[string]bool{partServerPorts: true}}
	p := &Inventory{Domain: "d", ServerLinks: []IOMLink{{FI: "A", Chassis: "chassis-1", IOM: "1", Port: "1", FIPort: "1/1", State: "up"}},
		HostPorts: []IOMHostPort{{FI: "A", Server: "chassis-1/blade-1"}}, ServerPortsRead: true}
	kept := keepUnread(inv, p)
	if len(kept) != 1 || kept[0] != "server ports" || len(inv.ServerLinks) != 1 || len(inv.HostPorts) != 1 {
		t.Errorf("kept %v %+v", kept, inv)
	}
}

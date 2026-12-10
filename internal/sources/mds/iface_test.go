package mds

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func jsonOf(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Releases name the interface key and print the name in other ways.
func TestParseInterfacesKeyVariants(t *testing.T) {
	for _, tc := range []struct{ name, body, port string }{
		{"interface", `{"TABLE_interface":{"ROW_interface":[{"interface":"fc1/1","state":"up","rx_bytes":5}]}}`, "fc1/1"},
		{"interface_name", `{"TABLE_interface":{"ROW_interface":[{"interface_name":"fc1/1","state":"up","rx_bytes":5}]}}`, "fc1/1"},
		{"intf upper name", `{"TABLE_intf":{"ROW_intf":{"intf":"FC01/01","state":"up","rx_bytes":5}}}`, "fc1/1"},
		{"ifName", `{"rows":[{"ifName":"fc2/10","state":"up","rx_bytes":5}]}`, "fc2/10"},
		{"if_name", `[{"if_name":" fc1/1 ","state":"up","rx_bytes":5}]`, "fc1/1"},
		{"port-channel spaced", `{"TABLE_interface":{"ROW_interface":{"interface":"port-channel 5","state":"trunking","rx_bytes":5}}}`, "port-channel5"},
		{"san-port-channel spaced", `{"TABLE_interface":{"ROW_interface":{"Interface_Name":"san-port-channel 7","state":"up","rx_bytes":5}}}`, "san-port-channel7"},
		{"row keyed by name", `{"interfaces":{"fc1/1":{"state":"up","rx_bytes":5},"mgmt0":{"state":"up"}}}`, "fc1/1"},
	} {
		got := ParseInterfaces(jsonOf(t, tc.body))
		f := got[tc.port]
		if len(got) != 1 || f == nil || f.Port.State == "" || textCount(f.Fields, "rx_bytes") != 5 {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	// A member reference alone is not a port row.
	if got := ParseInterfaces(jsonOf(t, `{"intf":"fc1/4"}`)); len(got) != 0 {
		t.Errorf("member reference read as a port: %v", got)
	}
	if n := NormIface("FC01/01"); n != "fc1/1" {
		t.Errorf("NormIface %q", n)
	}
}

func textCount(f map[string]any, k string) float64 {
	v, _ := num(f[k])
	return v
}

func TestKeysSeen(t *testing.T) {
	ks := KeysSeen(15, jsonOf(t, `{"TABLE_x":{"ROW_x":[{"foo":1,"bar":2},{"baz":3}]}}`))
	if strings.Join(ks, ",") != "TABLE_x,ROW_x,bar,foo" {
		t.Errorf("%v", ks)
	}
}

// The printed show interface (8.2 to 9.4, CRLF, spaces missing after commas)
// gives the same fields as its JSON.
func TestParseInterfacesText(t *testing.T) {
	raw, err := os.ReadFile("testdata/show_interface.txt")
	if err != nil {
		t.Fatal(err)
	}
	got := ParseInterfacesText(string(raw))
	want := ParseInterfaces(body(t, "show_interface.json"))
	if len(got) != 4 || len(want) != 4 {
		t.Fatalf("text %d ports, json %d", len(got), len(want))
	}
	for name, w := range want {
		g := got[name]
		if g == nil {
			t.Fatalf("%s missing from text", name)
		}
		if g.Port.State != w.Port.State || w.Port.VSAN != 0 && g.Port.VSAN != w.Port.VSAN || w.Port.PortWWN != "" && g.Port.PortWWN != w.Port.PortWWN || w.Port.Mode != g.Port.Mode {
			t.Errorf("%s port text %+v json %+v", name, g.Port, w.Port)
		}
		gv, _ := g.Counters()
		wv, _ := w.Counters()
		for m, v := range wv {
			if gv[m] != v {
				t.Errorf("%s %s: text %v json %v", name, m, gv[m], v)
			}
		}
	}
	f := got["fc1/1"]
	vals, _ := f.Counters()
	if f.Port.Mode != "F" || f.Port.Speed != "32 Gbps" || f.Fields["fcid"] != "0x010000" ||
		vals["sanset_mds_port_txwait_total"] != 7 || vals["sanset_mds_port_tx_credit_zero_total"] != 4 ||
		textCount(f.Fields, "tx_ols") != 1 || textCount(f.Fields, "rx_b2b_credit_remaining") != 32 {
		t.Errorf("fc1/1 %+v %v %v", f.Port, f.Fields, vals)
	}
	if got["fc1/3"].Fields["port_down_reason"] != "Link failure or not-connected" || got["port-channel10"].Port.Speed != "64 Gbps" {
		t.Errorf("fc1/3 %v pc %+v", got["fc1/3"].Fields, got["port-channel10"].Port)
	}
}

func ifaceCollector(t *testing.T, fs *fakeSwitch) (*Collector, func()) {
	srv := httptest.NewServer(fs)
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.Optics, src.MDS.Health = new(bool), new(bool)
	c, _ := New(src, nil)
	return NewCollector(c, ""), srv.Close
}

// A release that refuses show interface JSON is read as text, and remembered
// for a day (the JSON is not asked meanwhile).
func TestCycleInterfaceText(t *testing.T) {
	fs := &fakeSwitch{t: t, noJSON: map[string]bool{"show interface": true}}
	col, done := ifaceCollector(t, fs)
	defer done()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for k, at := range []time.Time{now, now.Add(5 * time.Minute), now.Add(25 * time.Hour)} {
		r, err := col.Cycle(context.Background(), at)
		if err != nil || !r.Pull.OK || r.Pull.Objects != 4 {
			t.Fatalf("cycle %d: err %v ok %v ports %d reason %q", k, err, r.Pull.OK, r.Pull.Objects, r.Pull.Reason)
		}
		if k == 0 && (r.Inventory == nil || len(r.Inventory.Ports) != 4 || !col.textRead["show interface"]) {
			t.Fatalf("inventory %v text %v", r.Inventory, col.textRead)
		}
	}
	if j, a := fs.asked["cli_show show interface"], fs.asked["cli_show_ascii show interface"]; j != 2 || a != 3 {
		t.Errorf("show interface asked as JSON %d (want 2: first and a day later), as text %d (want 3)", j, a)
	}
}

// JSON in another layout: read when the name key is known, else as text;
// nothing either way names the keys seen.
func TestCycleInterfaceOtherKeys(t *testing.T) {
	fs := &fakeSwitch{t: t, overrideRaw: map[string]string{"show interface": `{"TABLE_intf":{"ROW_intf":[{"intf_name":"FC01/01","state":"up","rx_bytes":5},{"intf_name":"fc01/02","state":"up","rx_bytes":6}]}}`}}
	col, done := ifaceCollector(t, fs)
	r, err := col.Cycle(context.Background(), time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	done()
	if err != nil || r.Pull.Objects != 2 || fs.asked["cli_show_ascii show interface"] != 0 {
		t.Fatalf("err %v ports %d text asks %d", err, r.Pull.Objects, fs.asked["cli_show_ascii show interface"])
	}

	fs = &fakeSwitch{t: t, overrideRaw: map[string]string{"show interface": `{"TABLE_port":{"ROW_port":[{"port":"x","oper":"up"}]}}`}}
	col, done = ifaceCollector(t, fs)
	r, err = col.Cycle(context.Background(), time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	done()
	if err != nil || r.Pull.Objects != 4 || !col.textRead["show interface"] {
		t.Fatalf("text fallback: err %v ports %d reason %q", err, r.Pull.Objects, r.Pull.Reason)
	}

	fs = &fakeSwitch{t: t, overrideRaw: map[string]string{"show interface": `{"TABLE_port":{"ROW_port":[{"port":"x","oper":"up"}]}}`}}
	textFiles["show interface"] = "wwn_switch.txt" // printed text with no port line
	defer func() { textFiles["show interface"] = "show_interface.txt" }()
	col, done = ifaceCollector(t, fs)
	r, _ = col.Cycle(context.Background(), time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	done()
	if !strings.Contains(r.Pull.Reason, "keys seen: TABLE_port") || !strings.Contains(r.Pull.Reason, "ROW_port") || !strings.Contains(r.Pull.Reason, "no port line") {
		t.Errorf("reason %q ok %v objects %d asked %v", r.Pull.Reason, r.Pull.OK, r.Pull.Objects, fs.asked)
	}
}

// A slow switch whose inventory and health do not fit one cycle deadline:
// counters every cycle, the rest carried over and asked once, the inventory
// and health assembled when complete, no cycle failed.
func TestSlowCarryOver(t *testing.T) {
	defer func(m time.Duration) { minCmdTime = m }(minCmdTime)
	minCmdTime = 30 * time.Millisecond
	fs := &fakeSwitch{t: t, slowEach: 120 * time.Millisecond}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.Optics = new(bool)
	c, _ := New(src, nil)
	c.slow.Store(true)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	carried, healthCarried := false, false
	var inv *Inventory
	for k := 0; k < 3*carryRounds && col.health == nil; k++ {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		r, err := col.Cycle(ctx, now.Add(time.Duration(k)*5*time.Minute))
		cancel()
		if err != nil || !r.Pull.OK || r.Pull.Objects != 4 {
			t.Fatalf("cycle %d: err %v ok %v ports %d reason %q", k, err, r.Pull.OK, r.Pull.Objects, r.Pull.Reason)
		}
		carried = carried || strings.Contains(r.Pull.Reason, "inventory continues next cycle")
		healthCarried = healthCarried || strings.Contains(r.Pull.Reason, "health read continues next cycle")
		if r.Inventory != nil {
			inv = r.Inventory
		}
	}
	if !carried || !healthCarried || inv == nil || len(inv.Logins) != 3 || len(inv.Zones) != 3 || col.health == nil {
		t.Fatalf("carried %v %v inventory %v health %v", carried, healthCarried, inv, col.health != nil)
	}
	n := 0
	for _, cmd := range []string{cmdFLOGI, cmdZoneset, cmdAliases, cmdIVR, cmdPortChannel, cmdTopology} {
		n += fs.asked["cli_show "+cmd]
	}
	if n > 6+carryRounds {
		t.Errorf("inventory commands asked %d times (6 + at most one cut per cycle)", n)
	}
}

// No command but the counters starts when the deadline would cut it.
func TestFitsMargin(t *testing.T) {
	col := &Collector{c: &Client{src: testSource(t, "http://x")}, cmdTime: map[string]time.Duration{"show flogi database": 40 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if col.fits(ctx, "show flogi database") || !col.fits(ctx, "show version") {
		t.Error("fits: flogi (40 s seen) must wait with 45 s left, version (unseen) may go")
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if col.fits(ctx2, "show version") {
		t.Error("fits: 5 s left is under the minimum")
	}
}

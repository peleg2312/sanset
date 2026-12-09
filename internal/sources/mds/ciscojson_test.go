package mds

import (
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Fixtures in testdata/cisco follow the layouts of Cisco's MDS NX-API
// reference (zoning, topology, port-channel, flogi) and of real NX-OS
// 9.4(3)/9.4(5) answers (NetApp Harvest test data: show interface,
// transceiver details, environment), with documentation WWNs and addresses.
// Sources: docs/mds.md "JSON keys per release".

func TestCiscoJSONZones(t *testing.T) {
	tests := []struct {
		file string
		want []string // vsan/zoneset/zone: members | refs
	}{
		{"cisco/zoneset_cisco.json", []string{
			// fcalias: its pWWN is a member, its interface member a port ref
			// (fcalias_wwn there is the SWITCH wwn, not a member), its
			// device-alias member a ref; the alias row itself is nothing.
			"10/ZS_A/z_esx01: 10:00:00:00:5e:00:53:01,50:00:09:73:00:00:53:01 | 20:00:00:2a:6a:00:53:a0|fc1/9|||0,||pmax_fa2||0",
			"10/ZS_A/z_pc:  | 20:00:00:2a:6a:00:53:a0|port-channel5|||0",
			"20/ZS_A20/z_esx01: 20:07:00:00:5e:00:53:05 | ||||0,||||0",
		}},
		{"cisco/zone_active.json", []string{
			"1//zone1: 10:00:54:7f:ee:eb:2c:25 | 20:00:00:2a:6a:fd:04:a0|fc1/5|||0,|||0x2c0040|0",
			"1//zone2: 21:00:00:24:ff:00:00:01 | ",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			zs := ParseZones(body(t, tc.file))
			var got []string
			for _, z := range zs {
				var refs []string
				for _, r := range z.Refs {
					refs = append(refs, refKey(r))
				}
				got = append(got, fmt.Sprintf("%d/%s/%s: %s | %s", z.VSAN, z.Zoneset, z.Name, strings.Join(z.Members, ","), strings.Join(refs, ",")))
				if z.Unresolved != len(z.Refs) {
					t.Errorf("%s: unresolved %d, refs %d", z.Name, z.Unresolved, len(z.Refs))
				}
			}
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			if ZonesWithoutMembers(zs) {
				t.Error("zones with members reported as without")
			}
		})
	}
}

func TestZonesWithoutMembers(t *testing.T) {
	for _, tc := range []struct {
		zs   []Zone
		want bool
	}{
		{nil, false},
		{[]Zone{{Name: "a"}, {Name: "b"}}, true},
		{[]Zone{{Name: "a"}, {Name: "b", Members: []string{"x"}}}, false},
		{[]Zone{{Name: "a", Unresolved: 1}}, false},
	} {
		if got := ZonesWithoutMembers(tc.zs); got != tc.want {
			t.Errorf("%v: got %v", tc.zs, got)
		}
	}
}

func TestFLOGITotal(t *testing.T) {
	for _, tc := range []struct {
		name string
		body any
		n    int
		ok   bool
	}{
		{"json", body(t, "cisco/flogi_94.json"), 4, true},
		{"assumed layout", body(t, "flogi.json"), 3, true},
		{"no total", map[string]any{"TABLE_flogi_entry": map[string]any{}}, 0, false},
		{"text", "fc1/1 10 0x010000 ...\n\nTotal number of flogi = 3.\n", 3, true},
		{"string number", map[string]any{"total_no_of_flogi": "12"}, 12, true},
		{"none", "nothing", 0, false},
	} {
		n, ok := FLOGITotal(tc.body)
		if n != tc.n || ok != tc.ok {
			t.Errorf("%s: got %d %v, want %d %v", tc.name, n, ok, tc.n, tc.ok)
		}
	}
	// NPIV: three logins on fc1/5, one in another VSAN; device_alias_for_pwwn ignored.
	ls := ParseFLOGI(body(t, "cisco/flogi_94.json"))
	if len(ls) != 4 || ls[2].VSAN != 20 || ls[3].Port != "fc1/5" || ls[0].FCID != "0x410000" {
		t.Errorf("logins %+v", ls)
	}
}

func TestCiscoJSONInterface94(t *testing.T) {
	ifs := ParseInterfaces(body(t, "cisco/interface_94.json"))
	if _, ok := ifs["sup-fc0"]; ok {
		t.Error("sup-fc0 read as an FC port")
	}
	if _, ok := ifs["mgmt0"]; ok {
		t.Error("mgmt0 read as an FC port")
	}
	p := ifs["fc1/1"]
	if p == nil || p.Port.State != "up" || p.Port.Mode != "F" || p.Port.VSAN != 10 || p.Port.SpeedBits() != 64e9 {
		t.Fatalf("fc1/1 %+v", p)
	}
	if !ifs["fc1/16"].Port.Up() {
		t.Error("trunking TE port not up")
	}
	vals, _ := p.Counters()
	for metric, want := range map[string]float64{
		"sanset_mds_port_crc_errors_total":       3, // "3" as a string
		"sanset_mds_port_txwait_total":           35886131,
		"sanset_mds_port_rxwait_total":           125,
		"sanset_mds_port_credit_loss_total":      2,
		"sanset_mds_port_timeout_discards_total": 7,
		"sanset_mds_port_tx_credit_zero_total":   3083222, // tx_b2b_credit_to_zero; rx_ not added
		"sanset_mds_port_tx_bytes_total":         142836488042508,
	} {
		if vals[metric] != want {
			t.Errorf("%s = %v, want %v", metric, vals[metric], want)
		}
	}
	// Named twice (counters detailed spells it out too): counted once.
	p.Fields["tx_b2b_credit_transitions_to_zero"] = float64(3083222)
	if vals, _ := p.Counters(); vals["sanset_mds_port_tx_credit_zero_total"] != 3083222 {
		t.Errorf("credit zero counted twice: %v", vals["sanset_mds_port_tx_credit_zero_total"])
	}
}

func TestCiscoJSONOptics94(t *testing.T) {
	op := ParseOptics(body(t, "cisco/transceiver_94.json"))
	o := op["fc1/1"]
	if len(op) != 1 || o == nil {
		t.Fatalf("optics %v", op)
	}
	for name, x := range map[string][2]float64{
		"rx": {o.RxDBm, -8.01}, "tx": {o.TxDBm, 0.85}, "temp": {o.TempC, 42.19},
		"rxwarn": {o.RxWarnLo, -7}, "rxalarm": {o.RxAlarmLo, -10}, "txwarn": {o.TxWarnLo, -7.5}, "txalarm": {o.TxAlarmLo, -10.5},
	} {
		if math.Abs(x[0]-x[1]) > 1e-9 {
			t.Errorf("%s = %v, want %v", name, x[0], x[1])
		}
	}
}

func TestCiscoJSONEnvironment94(t *testing.T) {
	fans, power, temps := ParseEnvironment(body(t, "cisco/environment_94.json"))
	if len(fans) != 2 || !fans[0].OK {
		t.Errorf("fans %+v", fans)
	}
	if len(power) != 2 || power[0].Name != "Power supply 1" || !power[0].OK || power[1].OK {
		t.Errorf("power %+v", power)
	}
	// "--" sensor left out, not 0 °C; thresholds from major_thres/minor_thres.
	if len(temps) != 1 || temps[0].Celsius != 24 || temps[0].Major != 60 || temps[0].Minor != 45 || temps[0].Module != "1" {
		t.Errorf("temps %+v", temps)
	}
}

func TestCiscoJSONTopology(t *testing.T) {
	got := ParseTopology(body(t, "cisco/topology.json"))
	want := []ISLPeer{
		{Port: "fc1/16", VSAN: 3, PeerPort: "fc2/16", PeerDomain: 171, PeerIP: "192.0.2.45", PeerName: "mds-b03"},
		{Port: "port-channel5", VSAN: 1, PeerPort: "port-channel5", PeerDomain: 170, PeerIP: "192.0.2.44", PeerName: "mds-b02"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestCiscoJSONPortChannels(t *testing.T) {
	got := pcText(ParsePortChannels(body(t, "cisco/port_channel_database.json")))
	want := "port-channel1=fcip1:down port-channel2= port-channel5=fc1/19:down,fc1/25:up"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// TestCiscoJSONCycleFallbacks: a FLOGI answer with fewer rows than its own
// total_no_of_flogi is read again as text; a zoneset whose zones carry no
// member the parser knows is read again as text, not served as "nothing zoned".
func TestCiscoJSONCycleFallbacks(t *testing.T) {
	fs := &fakeSwitch{t: t, override: map[string]string{
		cmdFLOGI: "cisco/flogi_cut.json", cmdZoneset: "cisco/zoneset_unknown_members.json"}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	r, err := col.Cycle(context.Background(), time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	if err != nil || r.Inventory == nil {
		t.Fatalf("err %v inventory %v", err, r.Inventory)
	}
	want := ParseFLOGIText(string(readFile(t, "flogi.txt")))
	if len(r.Inventory.Logins) != len(want) || len(want) != 3 {
		t.Errorf("logins %d, want the %d of the printed table", len(r.Inventory.Logins), len(want))
	}
	if !col.textRead[cmdFLOGI] || !col.textRead[cmdZoneset] {
		t.Errorf("text read %v", col.textRead)
	}
	members := 0
	for _, z := range r.Inventory.Zones {
		members += len(z.Members)
	}
	if !r.Inventory.ZonesRead || members == 0 {
		t.Errorf("zones %+v", r.Inventory.Zones)
	}
}

// TestCheckFLOGIKeepsLastGood: no better text either: the last good table
// is kept, not half of it.
func TestCheckFLOGIKeepsLastGood(t *testing.T) {
	fs := &fakeSwitch{t: t, override: map[string]string{cmdFLOGI: "cisco/flogi_cut.json"},
		noJSON: map[string]bool{}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	old := []Login{{Port: "fc1/1"}, {Port: "fc1/2"}, {Port: "fc1/3"}, {Port: "fc1/4"}}
	col.inv = &Inventory{Logins: old}
	cut := ParseFLOGI(body(t, "cisco/flogi_cut.json"))
	// The printed table (3 logins) is better than 1: taken.
	if got := col.checkFLOGI(context.Background(), body(t, "cisco/flogi_cut.json"), cut); len(got) != 3 {
		t.Errorf("got %d logins, want the 3 printed", len(got))
	}
	// Given as text already and still short: the last good 4 are kept.
	txt := "fc1/1 10 0x010000 20:00:00:25:b5:a0:00:01 20:00:00:25:b5:00:00:01\nTotal number of flogi = 9.\n"
	if got := col.checkFLOGI(context.Background(), txt, ParseFLOGIText(txt)); len(got) != 4 {
		t.Errorf("got %d logins, want the last good 4", len(got))
	}
	// Complete: as read.
	if got := col.checkFLOGI(context.Background(), body(t, "cisco/flogi_94.json"), ParseFLOGI(body(t, "cisco/flogi_94.json"))); len(got) != 4 {
		t.Errorf("complete answer changed: %d", len(got))
	}
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseLicensesInstallStatus(t *testing.T) {
	ls := ParseLicenses(map[string]any{"TABLE_lic_usage": map[string]any{"ROW_lic_usage": []any{
		map[string]any{"feature_name": "PORT_ACTIVATION_PKG", "install_status": "Yes", "lic_count": " 16", "status": "In use", "expiry": "Never", "comments": "-"},
		map[string]any{"feature_name": "ENTERPRISE_PKG", "install_status": "No", "lic_count": "0", "status": "Unused", "expiry": "-"},
	}}})
	if len(ls) != 2 || ls[0].Feature != "ENTERPRISE_PKG" || ls[0].Installed || !ls[1].Installed || ls[1].Count != 16 {
		t.Errorf("licenses %+v", ls)
	}
}

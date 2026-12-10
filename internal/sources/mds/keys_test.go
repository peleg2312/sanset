package mds

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

func jsonBody(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// FLOGI rows in the key names of other releases.
func TestParseFLOGIKeyVariants(t *testing.T) {
	for _, tc := range []struct {
		name, body, port, wwpn string
	}{
		{"8.x", `{"TABLE_flogi_entry":{"ROW_flogi_entry":[{"interface":"fc1/5","vsan":10,"fcid":"0x0a0100","port_name":"21:00:00:24:ff:00:00:01","node_name":"20:00:00:24:ff:00:00:01"}]}}`, "fc1/5", "21:00:00:24:ff:00:00:01"},
		{"pwwn/intf", `{"TABLE_flogi":{"ROW_flogi":{"intf":"FC1/5","vsan_id":"10","fc_id":"0x0a0100","pwwn":"21:00:00:24:ff:00:00:01"}}}`, "fc1/5", "21:00:00:24:ff:00:00:01"},
		{"camel", `{"TABLE_flogi_entry":{"ROW_flogi_entry":{"Interface":"fc01/05","VSAN":10,"FCID":"0x0a0100","Port_Name":"21:00:00:24:ff:00:00:01"}}}`, "fc1/5", "21:00:00:24:ff:00:00:01"},
		{"fcid number", `{"ROW_flogi_entry":{"if_name":"fc1/5","vsan":10,"fcid":655616,"port_wwn":"21:00:00:24:ff:00:00:01"}}`, "fc1/5", "21:00:00:24:ff:00:00:01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := ParseFLOGI(jsonBody(t, tc.body))
			if len(l) != 1 || l[0].Port != tc.port || l[0].WWPN != tc.wwpn || l[0].VSAN != 10 || l[0].FCID != "0x0a0100" {
				t.Fatalf("got %+v", l)
			}
		})
	}
}

// Zones with the keys cased or named another way, basic and enhanced layouts.
func TestParseZonesKeyVariants(t *testing.T) {
	for _, tc := range []struct {
		name, body           string
		zones, members, refs int
	}{
		{"cisco name/vsan", `{"TABLE_zoneset":{"ROW_zoneset":{"name":"zs1","vsan":10,"TABLE_zone":{"ROW_zone":{"name":"z1","TABLE_zone_member":{"ROW_zone_member":[{"type":"pwwn","wwn":"21:00:00:24:ff:00:00:01"},{"type":"pwwn","wwn":"50:00:09:72:00:00:00:01"}]}}}}}}`, 1, 2, 0},
		{"camel keys", `{"TABLE_zoneset":{"ROW_zoneset":{"ZonesetName":"zs1","ZonesetVsanId":10,"TABLE_zone":{"ROW_zone":{"ZoneName":"z1","TABLE_zone_member":{"ROW_zone_member":{"Type":"pwwn","PWWN":"21:00:00:24:ff:00:00:01"}}}}}}}`, 1, 1, 0},
		{"enhanced zone_name + alias member", `{"TABLE_zone":{"ROW_zone":{"zone_name":"z1","zone_vsan_id":10,"TABLE_zone_member":{"ROW_zone_member":[{"type":"device-alias","dev_alias":"esx01"},{"type":"pwwn","pwwn":"50:00:09:72:00:00:00:01"}]}}}}`, 1, 1, 1},
		{"interface member", `{"TABLE_zone":{"ROW_zone":{"name":"z1","vsan":10,"TABLE_zone_member":{"ROW_zone_member":{"type":"interface","wwn":"20:00:00:de:fb:00:00:01","Intf_FC":"fc1/5"}}}}}`, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			z := ParseZones(jsonBody(t, tc.body))
			if len(z) != tc.zones {
				t.Fatalf("zones %+v", z)
			}
			if len(z[0].Members) != tc.members || len(z[0].Refs) != tc.refs || z[0].VSAN != 10 || z[0].Zoneset == "" && tc.name != "enhanced zone_name + alias member" && tc.name != "interface member" {
				t.Fatalf("got %+v", z[0])
			}
		})
	}
}

func TestParseDeviceAliasKeyVariants(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"8.x", `{"TABLE_device_alias_database":{"ROW_device_alias_database":[{"dev_alias_name":"esx01","pwwn":"21:00:00:24:ff:00:00:01"}]}}`},
		{"device_alias_name", `{"TABLE_da":{"ROW_da":{"device_alias_name":"esx01","device_alias_pwwn":"21:00:00:24:ff:00:00:01"}}}`},
		{"Alias/wwpn", `{"TABLE_x":{"ROW_x":{"Alias":"esx01","WWPN":"21:00:00:24:ff:00:00:01"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ParseDeviceAliases(jsonBody(t, tc.body))
			if m["esx01"] != "21:00:00:24:ff:00:00:01" {
				t.Fatalf("got %v", m)
			}
		})
	}
}

func TestHasRows(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"number_of_entries":0}`, false},
		{`{}`, false},
		{`{"TABLE_x":{"ROW_x":[]}}`, false},
		{`{"TABLE_x":{"ROW_x":{"a":"b"}}}`, true},
		{`{"TABLE_x":{"ROW_x":[{"a":1}]}}`, true},
	} {
		if got := hasRows(jsonBody(t, tc.body)); got != tc.want {
			t.Errorf("%s: %v", tc.body, got)
		}
	}
}

func TestTextReaders(t *testing.T) {
	pcs := ParsePortChannelsText("port-channel 5\n    First operational port is fc1/1\n    Ports:   fc1/1     [up] *\n             fc1/2     [up]\n\nsan-port-channel 12\n    Ports:   fc2/3     [up] *\n             fc2/4     [down]\n")
	if len(pcs) != 2 || pcs[0].Name != "port-channel5" || len(pcs[0].Members) != 2 || pcs[0].Members[0].State != "up" || pcs[1].Name != "san-port-channel12" || pcs[1].Members[1].State != "down" {
		t.Errorf("port-channels %+v", pcs)
	}
	inv := parseInventoryText("NAME: \"Chassis\",  DESCR: \"MDS 9710 (10 Slot) Chassis\"\nPID: DS-C9710            ,  VID: V03 ,  SN: JAE1234\n\nNAME: \"Slot 1\",  DESCR: \"2/4/8/10/16 Gbps Advanced FC Module\"\nPID: DS-X9448-768K9      ,  VID: V02 ,  SN: JAE5678\n")
	if len(inv) != 2 || inv[0].PID != "DS-C9710" || inv[1].Serial != "JAE5678" {
		t.Errorf("inventory %+v", inv)
	}
	vs := parseVSANsText("vsan 1 information\n         name:VSAN0001  state:active \n         interoperability mode:default\n         loadbalancing:src-id/dst-id/oxid\n         operational state:up\n\nvsan 10 information\n         name:prod  state:active \n         operational state:up\n\nvsan 4079:evfp_isolated_vsan\nvsan 4094:isolated_vsan\n")
	if len(vs) != 2 || vs[1].ID != 10 || vs[1].Name != "prod" || vs[0].Oper != "up" || vs[0].LB != "src-id/dst-id/oxid" {
		t.Errorf("vsans %+v", vs)
	}
	ls := parseLicensesText("Feature                      Ins  Lic   Status Expiry Date Comments\n                                 Count\n--------------------------------------------------------------------------------\nFM_SERVER_PKG                 No    -   Unused             -\nENTERPRISE_PKG                Yes   -   In use never       -\nPORT_ACTIVATION_PKG           Yes  48   In use never       -\n")
	if len(ls) != 3 || !ls[0].Installed || ls[0].Feature != "ENTERPRISE_PKG" || ls[2].Count != 0 && ls[1].Count != 0 {
		t.Errorf("licenses %+v", ls)
	}
	env := "Fan:\n---------------------------------------------------\nFan             Model                Hw     Status\n---------------------------------------------------\nChassis         DS-C9710-FAN         --     Ok\nFan_in_PS1      --                   --     Absent\n\nTemperature:\n--------------------------------------------------------------------\nModule   Sensor        MajorThresh   MinorThresh   CurTemp     Status\n                       (Celsius)     (Celsius)     (Celsius)\n--------------------------------------------------------------------\n1        Intake        65            55            30          Ok\n\nPower Supply:\nVoltage: 50 Volts\nPS  Model                Power       Power     Status\n                         (Watts)     (Amp)\n--  -------------------  -------     ----      ----------\n1   DS-CAC-3000W         1000        20.0      Ok\n"
	fans, power, temps := parseEnvironmentText(env)
	if len(fans) != 2 || !fans[0].OK || len(power) != 1 || power[0].Model != "DS-CAC-3000W" || len(temps) != 1 || temps[0].Celsius != 30 || temps[0].Major != 65 {
		t.Errorf("env fans %+v power %+v temps %+v", fans, power, temps)
	}
	if v := nxosVersionText("Software\n  BIOS: version 3.1.0\n  NXOS: version 9.4(2a)\n  System version: 9.4(2a)\n"); v != "9.4(2a)" {
		t.Errorf("version %q", v)
	}
}

// A switch whose device-alias, port-channel and topology JSON has rows in keys
// SANset does not know is read as text, and asked as text first afterwards.
func TestOddKeysFallToText(t *testing.T) {
	odd := `{"TABLE_zz":{"ROW_zz":[{"qqq":"a","rrr":"b"}]}}`
	fs := &fakeSwitch{t: t, overrideRaw: map[string]string{cmdAliases: odd, cmdPortChannel: odd, cmdTopology: odd}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	col := NewCollector(c, dir)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		if _, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		saved, _ := LoadDir(dir)
		if len(saved) != 1 || len(saved[0].Aliases) != 3 || len(saved[0].PortChannels) != 2 || len(saved[0].ISLs) != 2 {
			t.Fatalf("round %d: aliases %d, port-channels %d, ISLs %d", i, len(saved[0].Aliases), len(saved[0].PortChannels), len(saved[0].ISLs))
		}
	}
	for _, c := range []string{cmdAliases, cmdPortChannel, cmdTopology} {
		if col.textPref[c].IsZero() {
			t.Errorf("%s not remembered as text", c)
		}
	}
}

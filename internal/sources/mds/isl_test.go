package mds

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseTopology(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []ISLPeer
	}{
		{"json per vsan, trunk listed twice", `{"TABLE_topology_vsan":{"ROW_topology_vsan":[
			{"vsan_id":"20","TABLE_topology":{"ROW_topology":{"interface":"port-channel1","peer_domain":"0x02(2)","peer_interface":"port-channel2","peer_ip_address":"10.1.2.10","peer_switch_name":"mds-a02"}}},
			{"vsan_id":"1","TABLE_topology":{"ROW_topology":[{"interface":"port-channel1","peer_domain":"0x02(2)","peer_interface":"port-channel2","peer_ip_address":"10.1.2.10"},
			 {"interface":"fc1/48","peer_domain":"239","peer_interface":"fc2/1","peer_ip_address":"10.9.9.9(core-x)"}]}}]}}`,
			[]ISLPeer{{Port: "fc1/48", VSAN: 1, PeerPort: "fc2/1", PeerDomain: 239, PeerIP: "10.9.9.9", PeerName: "core-x"},
				{Port: "port-channel1", VSAN: 1, PeerPort: "port-channel2", PeerDomain: 2, PeerIP: "10.1.2.10", PeerName: "mds-a02"}}},
		{"single object, other key names", `{"TABLE_topo":{"ROW_topo":{"intf":"Port-Channel 10","peer_domain_id":12,"peer_intf":"port-channel 11","peer_sysname":"b1","vsan":"10"}}}`,
			[]ISLPeer{{Port: "port-channel10", VSAN: 10, PeerPort: "port-channel11", PeerDomain: 12, PeerName: "b1"}}},
		{"no isl", `{}`, []ISLPeer{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var body any
			if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
				t.Fatal(err)
			}
			got := ParseTopology(body)
			b1, _ := json.Marshal(got)
			b2, _ := json.Marshal(tc.want)
			if string(b1) != string(b2) {
				t.Errorf("got  %s\nwant %s", b1, b2)
			}
		})
	}
}

func TestParseTopologyText(t *testing.T) {
	text := `
FC Topology for VSAN 10 :
--------------------------------------------------------------------------------
       Interface  Peer Domain Peer Interface     Peer IP Address(Switch Name)
--------------------------------------------------------------------------------
  port-channel10 0xef(239)    port-channel10  10.1.1.1(mds-b01)
           fc1/5 0x0a(10)            fc1/7  10.1.1.2(mds-b02)
`
	got := ParseTopologyText(text)
	if len(got) != 2 || got[1].Port != "port-channel10" || got[1].PeerDomain != 239 || got[1].PeerName != "mds-b01" || got[1].VSAN != 10 || got[0].PeerPort != "fc1/7" {
		t.Errorf("%+v", got)
	}
}

func TestParseHardware(t *testing.T) {
	js := func(s string) any {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	outs := []Output{
		{Cmd: "show inventory", Body: js(`{"TABLE_inv":{"ROW_inv":[{"name":"Chassis","desc":"MDS 9706 (6 Slot) Chassis","productid":"DS-C9706","vendorid":"V02","serialnum":"JAE1"},
			{"name":"Slot 1","desc":"FC module","productid":"DS-X9748-3072K9","serialnum":"JAE2"},{"name":"fc1/1","desc":"SFP","productid":"DS-SFP-FC32G-SW"}]}}`)},
		{Cmd: "show environment", Body: js(`{"fandetails":{"TABLE_faninfo":{"ROW_faninfo":[{"fanname":"Fan Module-1","fanmodel":"F","fanstatus":"Ok"},{"fanname":"Fan Module-2","fanstatus":"Failure"}]}},
			"powersup":{"TABLE_psinfo":{"ROW_psinfo":[{"psnum":"1","psmodel":"P","ps_status":"Ok"},{"psnum":"2","ps_status":"Shutdown"}]}},
			"TABLE_tempinfo":{"ROW_tempinfo":[{"tempmod":"1","sensor":"Inlet","majthres":"85","minthres":"75","curtemp":"27","alarmstatus":"Ok"}]}}`)},
		{Cmd: "show license usage", Body: js(`{"TABLE_lic_usage":{"ROW_lic_usage":[{"feature_name":"PORT_ACTIVATION_PKG","ins":"Yes","lic_count":"48","status":"In use","expiry_date":"Never"},
			{"feature_name":"DMM","ins":"No","lic_count":"-","status":"Unused","expiry_date":"-"}]}}`)},
		{Cmd: "show vsan", Body: js(`{"TABLE_vsan":{"ROW_vsan":[{"vsan_id":"1","vsan_name":"VSAN0001","state":"active"},{"vsan_id":"4094","vsan_name":"isolated_vsan","state":"active"},{"vsan_id":"10","vsan_name":"PROD","state":"active","operational_state":"up"}]}}`)},
	}
	h := ParseHardware(outs, time.Unix(0, 0))
	if pid, sn, _ := h.Model(); pid != "DS-C9706" || sn != "JAE1" || len(h.Items) != 2 {
		t.Errorf("items %+v", h.Items)
	}
	if len(h.Fans) != 2 || h.Fans[1].OK || !h.Fans[0].OK || len(h.Power) != 2 || h.Power[1].OK || h.Power[0].Name != "Power supply 1" {
		t.Errorf("env %+v %+v", h.Fans, h.Power)
	}
	if len(h.Temps) != 1 || h.Temps[0].Celsius != 27 || h.Temps[0].Minor != 75 {
		t.Errorf("temps %+v", h.Temps)
	}
	if len(h.Licenses) != 2 || h.Licenses[1].Feature != "PORT_ACTIVATION_PKG" || h.Licenses[1].Count != 48 || !h.Licenses[1].Installed || h.Licenses[0].Installed {
		t.Errorf("licences %+v", h.Licenses)
	}
	if len(h.VSANs) != 2 || h.VSANs[1].ID != 10 || h.VSANs[1].Oper != "up" {
		t.Errorf("vsans %+v", h.VSANs)
	}
	// A refused command leaves only its part empty.
	h = ParseHardware([]Output{{Cmd: "show license usage", Err: errOutputCount}}, time.Unix(0, 0))
	if len(h.Refused) != 1 {
		t.Errorf("refused %+v", h.Refused)
	}
}

func TestInventoryHashIgnoresTemperature(t *testing.T) {
	a := &Inventory{Switch: "s", Hardware: &Hardware{At: time.Unix(1, 0), Temps: []Temp{{Sensor: "x", Celsius: 30}}}}
	b := &Inventory{Switch: "s", Hardware: &Hardware{At: time.Unix(2, 0), Temps: []Temp{{Sensor: "x", Celsius: 31}}}}
	if a.Hash() != b.Hash() {
		t.Error("a degree changed the hash")
	}
	b.Hardware.Fans = []EnvItem{{Name: "f", Status: "Failure"}}
	if a.Hash() == b.Hash() {
		t.Error("a failed fan did not change the hash")
	}
	if a.Hardware.Temps[0].Celsius != 30 {
		t.Error("hash changed the inventory")
	}
}

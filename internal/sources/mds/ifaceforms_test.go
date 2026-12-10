package mds

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestParseInterfacesForms(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
		bytes      float64 // rx_bytes of the first want, 0 = not checked
	}{
		{"nested list", `{"output":{"body":{"TABLE_interface":{"ROW_interface":[{"interface":"fc1/1","oper_port_state":"up","rx_bytes":5}]}}}}`, []string{"fc1/1"}, 5},
		{"single row object", `{"TABLE_interface":{"ROW_interface":{"interface":"fc1/1","state":"up","rx_bytes":5}}}`, []string{"fc1/1"}, 5},
		{"interface_name", `{"TABLE_counters":{"ROW_counters":[{"interface_name":"fc1/1","rx_bytes":5}]}}`, []string{"fc1/1"}, 5},
		{"if_name", `{"a":{"b":{"c":[{"if_name":"fc1/1","rx_bytes":5}]}}}`, []string{"fc1/1"}, 5},
		{"name", `{"T":{"R":[{"name":"fc1/1","rx_bytes":5}]}}`, []string{"fc1/1"}, 5},
		{"port", `{"T":{"R":[{"port":"fc1/1","rx_bytes":5}]}}`, []string{"fc1/1"}, 5},
		{"spaced and capital", `{"R":[{"interface":"fc 1/1","rx_bytes":5},{"interface":"Fc1/2","rx_bytes":6},{"interface":"port-channel 10","rx_bytes":7}]}`, []string{"fc1/1", "fc1/2", "port-channel10"}, 5},
		{"rx tx subtables", `{"TABLE_counters":{"ROW_counters":{"interface":"fc1/1","TABLE_rx":{"ROW_rx":{"rx_bytes":5}},"TABLE_tx":{"ROW_tx":{"tx_bytes":6}}}}}`, []string{"fc1/1"}, 5},
		{"san-port-channel and vfc", `{"R":[{"interface":"san-port-channel 3","tx_bytes":1},{"interface":"vfc12","tx_bytes":1}]}`, []string{"san-port-channel3", "vfc12"}, 0},
		{"brief fc", `{"TABLE_interface_brief_fc":{"ROW_interface_brief_fc":[{"interface":"fc1/1","vsan":"10","admin_mode":"F","status":"up","oper_mode":"F","oper_speed":"32"}]}}`, []string{"fc1/1"}, 0},
		{"zone name is not a port", `{"R":[{"name":"fcprod","vsan":1}]}`, nil, 0},
	} {
		got := ParseInterfaces(jsonBody(t, tc.body))
		if len(got) != len(tc.want) {
			t.Errorf("%s: %d ports, want %v", tc.name, len(got), tc.want)
			continue
		}
		for _, w := range tc.want {
			if got[w] == nil {
				t.Errorf("%s: no %s in %v", tc.name, w, got)
			}
		}
		if tc.bytes != 0 {
			if v, _ := got[tc.want[0]].Counters(); v["sanset_mds_port_rx_bytes_total"] != tc.bytes {
				t.Errorf("%s: rx_bytes %v", tc.name, v)
			}
		}
	}
}

const textShowInterface = `fc1/1 is up
    Hardware is Fibre Channel, SFP is short wave laser w/o OFC (SN)
    Port WWN is 20:01:00:3a:9c:00:00:01
    Admin port mode is auto, trunk mode is on
    Port mode is F, FCID is 0x010000
    Port vsan is 10
    Speed is 32 Gbps
    Transmit B2B Credit is 64
    5 minutes input rate 8000 bits/sec, 1000 bytes/sec, 5 frames/sec
    5 minutes output rate 1600 bits/sec, 200 bytes/sec, 1 frames/sec
      1000 frames input, 2000000 bytes
        1 discard, 3 CRC/FCS
        0 unknown class
      900 frames output, 1800000 bytes
        2 discard, 4 error
        77 transmit B2B credit transitions to zero
fc1/3 is down (Link failure or not-connected)
    Port vsan is 10
    Speed is auto
port-channel 10 is trunking
    Port mode is TE
    Speed is 64 Gbps
      5 frames input, 6 bytes
      7 frames output, 8 bytes
`

const textBrief = `-------------------------------------------------------------------------------
Interface  Vsan   Admin  Admin   Status          SFP    Oper  Oper   Port
                  Mode   Trunk                          Mode  Speed  Channel
                         Mode                                 (Gbps)
-------------------------------------------------------------------------------
fc1/1      10     auto   on      trunking        swl    TF    32     --
fc1/2      1      F      --      notConnected    swl    --    --     --
fc1/3      10     F      --      up              swl    F     16     10

-------------------------------------------------------------------------------
Interface  Vsan   Admin  Admin   Status          SFP    Oper  Oper   Port
                  Mode   Trunk                          Mode  Speed  Channel
                         Mode                                 (Gbps)
-------------------------------------------------------------------------------
port-channel 10  10  auto  on  trunking  --  TE  48  --
`

func TestParseInterfacesText(t *testing.T) {
	got := ParseInterfacesText(textShowInterface)
	f := got["fc1/1"]
	if len(got) != 3 || f == nil || got["fc1/3"] == nil || got["port-channel10"] == nil {
		t.Fatalf("ports %v", got)
	}
	v, _ := f.Counters()
	for k, want := range map[string]float64{
		"sanset_mds_port_rx_frames_total": 1000, "sanset_mds_port_rx_bytes_total": 2000000,
		"sanset_mds_port_tx_frames_total": 900, "sanset_mds_port_tx_bytes_total": 1800000,
		"sanset_mds_port_rx_discards_total": 1, "sanset_mds_port_crc_errors_total": 3,
		"sanset_mds_port_tx_discards_total": 2, "sanset_mds_port_tx_errors_total": 4,
		"sanset_mds_port_rx_bytes_per_second": 1000, "sanset_mds_port_tx_bytes_per_second": 200,
		"sanset_mds_port_tx_credit_zero_total": 77,
	} {
		if v[k] != want {
			t.Errorf("%s = %v, want %v (all %v)", k, v[k], want, v)
		}
	}
	if !f.Port.Up() || f.Port.VSAN != 10 || f.Port.Mode != "F" || f.Port.SpeedBits() != 32e9 || f.Port.PortWWN == "" {
		t.Errorf("port %+v", f.Port)
	}
	if d := got["fc1/3"].Port; d.Up() || d.State != "down" {
		t.Errorf("down port %+v", d)
	}
	if pc := got["port-channel10"].Port; !pc.Up() || pc.SpeedBits() != 64e9 {
		t.Errorf("pc %+v", pc)
	}
	// the bare-header "show interface counters" form
	c := ParseInterfacesText("fc2/1\n    1000 frames input, 2000 bytes\n    9 frames output, 8 bytes\n")
	if v, _ := c["fc2/1"].Counters(); v["sanset_mds_port_rx_bytes_total"] != 2000 || v["sanset_mds_port_tx_frames_total"] != 9 {
		t.Errorf("counters form %v", c)
	}
	b := ParseInterfacesText(textBrief)
	if len(b) != 4 || !b["fc1/1"].Port.Up() || b["fc1/2"].Port.Up() || b["fc1/3"].Port.SpeedBits() != 16e9 || b["port-channel10"].Port.SpeedBits() != 48e9 || b["fc1/1"].Port.VSAN != 10 {
		t.Errorf("brief %v", b)
	}
	// a string body goes through ParseInterfaces
	if n := len(ParseInterfaces(textShowInterface)); n != 3 {
		t.Errorf("string body: %d ports", n)
	}
}

// JSON with no port: the printed form is asked, then show interface brief;
// with nothing at all the message names the keys seen.
func TestCountersFallbackCycle(t *testing.T) {
	for _, tc := range []struct {
		name         string
		text, brief  string // ascii answers
		briefJSON    string
		ports        int
		reasonHas    string
		wantNotErr   bool
		wantTextCall bool
	}{
		{name: "text counters", text: textShowInterface, ports: 3, wantNotErr: true},
		{name: "brief text only", brief: textBrief, ports: 4, reasonHas: "show interface brief", wantNotErr: true},
		{name: "brief json only", briefJSON: `{"TABLE_interface_brief_fc":{"ROW_interface_brief_fc":{"interface":"fc1/1","status":"up","vsan":"1","oper_speed":"16"}}}`, ports: 1, reasonHas: "show interface brief", wantNotErr: true},
		{name: "nothing", reasonHas: "TABLE_x"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Ins struct {
					Type  string `json:"type"`
					Input string `json:"input"`
				} `json:"ins_api"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			cmds := strings.Split(req.Ins.Input, " ;")
			var outs []string
			for _, c := range cmds {
				c = strings.TrimSpace(c)
				body := `{"TABLE_x":{"ROW_x":[{"foo":1}]}}`
				switch {
				case req.Ins.Type == "cli_show_ascii" && c == cmdIfBrief && tc.brief != "":
					body = fmt.Sprintf("%q", tc.brief)
				case req.Ins.Type == "cli_show_ascii" && c != cmdIfBrief && tc.text != "":
					body = fmt.Sprintf("%q", tc.text)
				case req.Ins.Type == "cli_show" && c == cmdIfBrief && tc.briefJSON != "":
					body = tc.briefJSON
				}
				outs = append(outs, fmt.Sprintf(`{"code":"200","msg":"Success","input":%q,"body":%s}`, c, body))
			}
			fmt.Fprintf(w, `{"ins_api":{"outputs":{"output":[%s]}}}`, strings.Join(outs, ","))
		}))
		src := testSource(t, srv.URL)
		src.Budget.MaxCallsPerSecond = 1000
		c, _ := New(src, nil)
		col := NewCollector(c, "")
		col.inv, col.invAt, col.invTried = &Inventory{Switch: "mds-a1"}, time.Now(), time.Now()
		r, err := col.Cycle(context.Background(), time.Now())
		srv.Close()
		ports := 0
		for _, s := range r.Samples {
			if s.Name == "sanset_mds_port_up" {
				ports++
			}
		}
		if tc.wantNotErr != (err == nil) || ports != tc.ports || !strings.Contains(r.Pull.Reason, tc.reasonHas) {
			t.Errorf("%s: err %v ports %d reason %q", tc.name, err, ports, r.Pull.Reason)
		}
		if tc.name == "nothing" && !strings.Contains(r.Pull.Reason, "no port read") {
			t.Errorf("reason %q", r.Pull.Reason)
		}
	}
}

package mds

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func pcText(pcs []PortChannel) string {
	var b []string
	for _, pc := range pcs {
		var m []string
		for _, x := range pc.Members {
			m = append(m, x.Port+":"+x.State)
		}
		b = append(b, pc.Name+"="+strings.Join(m, ","))
	}
	return strings.Join(b, " ")
}

func TestParsePortChannels(t *testing.T) {
	for _, tc := range []struct {
		name string
		body any
		want string
	}{
		{"fixture", body(t, "port_channel_database.json"),
			"port-channel1=fc1/45:up,fc1/46:up,fc2/45:up,fc2/46:up port-channel10=fc1/47:up,fc1/48:down port-channel20=fc3/1:up"},
		{"interface keys, Nexus-like", mustJSON(t, `{"TABLE_interface":{"ROW_interface":[{"interface":"port-channel5","total_ports":"2",
			"TABLE_member":{"ROW_member":[{"port":"fc1/2","port-flag":"up"},{"port":"fc1/1","port-flag":"up"}]}}]}}`),
			"port-channel5=fc1/1:up,fc1/2:up"},
		{"bare number, members as one string", mustJSON(t, `{"ROW_port_channel":{"port-channel":7,"members":"fc1/3, fc1/4"}}`),
			"port-channel7=fc1/3:,fc1/4:"},
		{"san-port-channel", mustJSON(t, `{"ROW_port_channel":{"interface":"san-port-channel 3","TABLE_member":{"ROW_member":{"interface":"fc1/9","status":"up"}}}}`),
			"san-port-channel3=fc1/9:up"},
		{"empty", "", ""},
		{"no port-channel", mustJSON(t, `{"TABLE_x":{"ROW_x":[{"port":"fc1/1","port_status":"up"}]}}`), ""},
	} {
		if got := pcText(ParsePortChannels(tc.body)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func mustJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestPortChannelCycle: membership comes with the hourly inventory call (no
// extra call); refused, the cycle is not failed, the last members are kept
// and the command is not asked again for a day.
func TestPortChannelCycle(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err != nil || r.Inventory == nil || len(r.Inventory.PortChannels) != 3 || len(r.Inventory.PortChannels[0].Members) != 4 {
		t.Fatalf("err %v port-channels %+v", err, r.Inventory)
	}
	fs.breaks = cmdPortChannel
	_, err = col.Cycle(context.Background(), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("refused port-channel database failed the cycle: %v", err)
	}
	if len(col.inv.PortChannels) != 3 || col.pcOff.IsZero() {
		t.Fatalf("kept %d port-channels, pcOff %v", len(col.inv.PortChannels), col.pcOff)
	}
	if got := fmt.Sprint(col.inv.Logins != nil); got != "true" {
		t.Error("logins lost")
	}
	calls := fs.calls.Load()
	if _, err := col.Cycle(context.Background(), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Not asked again the next hour: the joined call is not split again.
	if n := fs.calls.Load() - calls; n > 4 {
		t.Errorf("third cycle made %d calls: the refused command was asked again", n)
	}
}

func TestSamplesPortKind(t *testing.T) {
	mk := func(n string) *Iface {
		return &Iface{Port: Port{Name: n, State: "up", Speed: "32 Gbps"}, Fields: map[string]any{"rx_bytes": 10.0}}
	}
	ifs := map[string]*Iface{"fc1/1": mk("fc1/1"), "fc1/2": mk("fc1/2"), "fc1/9": mk("fc1/9"), "port-channel1": mk("port-channel1"), "san-port-channel2": mk("san-port-channel2")}
	pcs := []PortChannel{{Name: "port-channel1", Members: []PCMember{{Port: "FC1/1"}, {Port: "fc1/2"}}}}
	want := map[string]string{"fc1/1": "member", "fc1/2": "member", "fc1/9": "port", "port-channel1": "portchannel", "san-port-channel2": "portchannel"}
	for _, withPCs := range []bool{true, false} {
		var ss []metrics.Sample
		if withPCs {
			ss = Samples("sw", "A", ifs, time.Now(), pcs...)
		} else {
			ss = Samples("sw", "A", ifs, time.Now())
		}
		n := 0
		for _, s := range ss {
			var port, kind string
			for _, l := range s.Labels {
				switch l.Name {
				case "port":
					port = l.Value
				case "port_kind":
					kind = l.Value
				}
			}
			w := want[port]
			if !withPCs && w == "member" {
				w = "port" // memberships not known yet: the name alone says portchannel
			}
			if kind != w {
				t.Errorf("withPCs=%v %s port %s: port_kind %q, want %q", withPCs, s.Name, port, kind, w)
			}
			n++
		}
		if n == 0 {
			t.Fatal("no samples")
		}
	}
}

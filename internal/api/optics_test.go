package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestClassifyOptics(t *testing.T) {
	ports := []topology.FabricPort{
		{Switch: "s1", Fabric: "A", Port: "fc1/1", Mode: "F", Logins: 1, Host: "vc1/esx1"},
		{Switch: "s1", Fabric: "A", Port: "fc1/2", Mode: "F", Logins: 1, Host: "vc1/esx2"},
		{Switch: "s1", Fabric: "A", Port: "fc1/3", Mode: "F", Logins: 1, Host: "vc1/esx3"},
		{Switch: "s1", Fabric: "A", Port: "fc1/4", Mode: "F", Logins: 1, Host: "vc1/esx4"},
		{Switch: "s1", Fabric: "A", Port: "fc1/5", Mode: "F", Logins: 1, Host: "vc1/esx5"},
		{Switch: "s1", Fabric: "A", Port: "fc1/6"}, // empty: no optic
		{Switch: "s1", Fabric: "A", Port: "fc1/7", Mode: "F", Logins: 1, Host: "vc1/esx7"},
	}
	all := func(v float64) map[string]float64 {
		m := map[string]float64{}
		for _, p := range []string{"fc1/1", "fc1/2", "fc1/3", "fc1/4", "fc1/5"} {
			m["s1/"+p] = v
		}
		return m
	}
	o := opticReadings{
		rx:      map[string]float64{"s1/fc1/1": -3, "s1/fc1/2": -12.4, "s1/fc1/3": -16, "s1/fc1/4": -6.5, "s1/fc1/5": -3.1, "s1/fc1/7": -20},
		tx:      all(-2.3),
		rxNorm:  map[string]float64{"s1/fc1/1": -3.1, "s1/fc1/2": -12.2, "s1/fc1/4": -4.0, "s1/fc1/7": -20},
		rxWarn:  all(-11),
		rxAlarm: all(-15),
		txWarn:  all(-7.2),
		txAlarm: all(-11.2),
		crc:     map[string]float64{"s1/fc1/2": 1284},
	}
	o.tx["s1/fc1/5"] = -8
	out := classifyOptics(ports, o, 1.5)
	want := map[string]string{"fc1/1": "ok", "fc1/2": "weak", "fc1/3": "bad", "fc1/4": "dropping", "fc1/5": "weak", "fc1/7": "ok"}
	if out.Total != 6 || out.Bad != 1 || out.Weak != 2 || out.Dropping != 1 {
		t.Fatalf("counts %+v", out)
	}
	for _, p := range out.Ports {
		if want[p.Port] != p.State {
			t.Errorf("%s: %s, want %s (%s)", p.Port, p.State, want[p.Port], p.Text)
		}
	}
	if len(out.Switches) != 1 || out.Switches[0].Total != 6 || out.Switches[0].Bad != 1 || out.Switches[0].Weak != 2 || out.Switches[0].CRC24h != 1284 || !out.Switches[0].HasMargin {
		t.Errorf("switch summary %+v", out.Switches)
	}
	if out.Ports[0].Port != "fc1/3" {
		t.Errorf("bad optic first: %s", out.Ports[0].Port)
	}
	for _, p := range out.Ports {
		switch p.Port {
		case "fc1/2":
			if p.RxMargin != -1.4 || p.CRC24h != 1284 || p.Attached != "esx2" {
				t.Errorf("fc1/2 %+v", p)
			}
		case "fc1/4":
			if p.RxDrop != 2.5 || p.RxMargin != 4.5 {
				t.Errorf("fc1/4 %+v", p)
			}
		case "fc1/7": // no levels reported: never weak or bad on a guess
			if p.RxMargin != 0 || p.RxWarnLo != 0 {
				t.Errorf("fc1/7 %+v", p)
			}
		}
	}
}

func TestOpticsView(t *testing.T) {
	v := &opticsResp{Ports: []OpticPort{
		{Switch: "s1", Port: "fc1/1", State: "bad"},
		{Switch: "s2", Port: "fc1/1", State: "weak"},
		{Switch: "s1", Port: "fc1/2", State: "dropping"},
		{Switch: "s1", Port: "fc1/3", State: "ok"},
		{Switch: "s2", Port: "fc1/2", State: "ok"},
	}, Bad: 1, Weak: 1, Dropping: 1, Total: 5, DropDB: 1.5}
	ports := func(r *opticsResp) (out []string) {
		for _, p := range r.Ports {
			out = append(out, p.Switch+"/"+p.Port)
		}
		return out
	}
	for _, c := range []struct {
		name                 string
		all                  bool
		sw                   string
		want                 []string
		bad, weak, drop, tot int
	}{
		{"problems", false, "", []string{"s1/fc1/1", "s2/fc1/1", "s1/fc1/2"}, 1, 1, 1, 5},
		{"all", true, "", []string{"s1/fc1/1", "s2/fc1/1", "s1/fc1/2", "s1/fc1/3", "s2/fc1/2"}, 1, 1, 1, 5},
		{"switch problems", false, "s1", []string{"s1/fc1/1", "s1/fc1/2"}, 1, 0, 1, 3},
		{"switch all", true, "s1", []string{"s1/fc1/1", "s1/fc1/2", "s1/fc1/3"}, 1, 0, 1, 3},
		{"other switch", true, "s2", []string{"s2/fc1/1", "s2/fc1/2"}, 0, 1, 0, 2},
		{"unknown switch", true, "s9", nil, 0, 0, 0, 0},
	} {
		got := opticsView(v, c.all, c.sw)
		if g := ports(got); len(g) != len(c.want) || (len(g) > 0 && strings.Join(g, ",") != strings.Join(c.want, ",")) {
			t.Errorf("%s: ports %v, want %v", c.name, g, c.want)
		}
		if got.Bad != c.bad || got.Weak != c.weak || got.Dropping != c.drop || got.Total != c.tot || got.DropDB != 1.5 {
			t.Errorf("%s: counts %d/%d/%d/%d", c.name, got.Bad, got.Weak, got.Dropping, got.Total)
		}
		if got.Ports == nil {
			t.Errorf("%s: nil Ports (JSON null)", c.name)
		}
	}
	if len(v.Ports) != 5 || v.Total != 5 {
		t.Fatal("the cached answer changed")
	}
}

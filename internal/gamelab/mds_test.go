package gamelab

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestGamelabMDS(t *testing.T) {
	const m1 = "member pwwn 20:00:00:25:b5:aa:00:01"
	cases := []struct {
		name    string
		a       Action
		before  State
		changed func(m *sim.LabMDS) bool
		back    func(m *sim.LabMDS) bool
		cmds    []string
	}{
		{
			name:    "speed on an auto port",
			a:       act("mds-port-speed", "lab-mds-01", "port", "fc1/3", "speed", "4000"),
			before:  State{"speed": "auto"},
			changed: func(m *sim.LabMDS) bool { s, _ := m.Port("fc1/3"); return s == "4000" },
			back:    func(m *sim.LabMDS) bool { s, _ := m.Port("fc1/3"); return s == "auto" },
			cmds: []string{"interface fc1/3", "switchport speed 4000", "interface fc1/3", "switchport speed 4000",
				"interface fc1/3", "no switchport speed", "interface fc1/3", "no switchport speed"},
		},
		{
			name:    "speed on a fixed port",
			a:       act("mds-port-speed", "lab-mds-01", "port", "fc1/2", "speed", "2000"),
			before:  State{"speed": "8000"},
			changed: func(m *sim.LabMDS) bool { s, _ := m.Port("fc1/2"); return s == "2000" },
			back:    func(m *sim.LabMDS) bool { s, _ := m.Port("fc1/2"); return s == "8000" },
			cmds: []string{"interface fc1/2", "switchport speed 2000", "interface fc1/2", "switchport speed 2000",
				"interface fc1/2", "switchport speed 8000", "interface fc1/2", "switchport speed 8000"},
		},
		{
			name:    "shut an up port",
			a:       act("mds-port-shut", "lab-mds-01", "port", "port-channel10"),
			before:  State{"shutdown": "false"},
			changed: func(m *sim.LabMDS) bool { _, s := m.Port("port-channel10"); return s },
			back:    func(m *sim.LabMDS) bool { _, s := m.Port("port-channel10"); return !s },
			cmds: []string{"interface port-channel10", "shutdown", "interface port-channel10", "shutdown",
				"interface port-channel10", "no shutdown", "interface port-channel10", "no shutdown"},
		},
		{
			name:    "zone member, basic zoning",
			a:       act("mds-zone-member", "lab-mds-01", "zone", "lab_z_esx01", "vsan", "10", "member", m1, "zoneset", "lab_zs_a"),
			before:  State{"members": m1 + "\nmember pwwn 50:0a:09:81:00:00:00:01"},
			changed: func(m *sim.LabMDS) bool { return len(m.Zone("lab_z_esx01", "10")) == 1 },
			back: func(m *sim.LabMDS) bool {
				return len(m.Zone("lab_z_esx01", "10")) == 2 && m.Activations("lab_zs_a", "10") == 2
			},
			cmds: []string{"zone name lab_z_esx01 vsan 10", "no " + m1, "exit", "zoneset activate name lab_zs_a vsan 10",
				"zone name lab_z_esx01 vsan 10", m1, "exit", "zoneset activate name lab_zs_a vsan 10"},
		},
		{
			name:    "zone member, enhanced zoning commits",
			a:       act("mds-zone-member", "lab-mds-01", "zone", "lab_z_esx02", "vsan", "20", "member", "member fcalias esx02_hba0", "zoneset", "lab_zs_b"),
			before:  State{"members": "member fcalias esx02_hba0\nmember pwwn 50:0a:09:82:00:00:00:02"},
			changed: func(m *sim.LabMDS) bool { return len(m.Zone("lab_z_esx02", "20")) == 1 && !m.Open("20") },
			back: func(m *sim.LabMDS) bool {
				return len(m.Zone("lab_z_esx02", "20")) == 2 && !m.Open("20") && m.Activations("lab_zs_b", "20") == 2
			},
			cmds: []string{"zone name lab_z_esx02 vsan 20", "no member fcalias esx02_hba0", "exit", "zoneset activate name lab_zs_b vsan 20", "zone commit vsan 20",
				"zone name lab_z_esx02 vsan 20", "member fcalias esx02_hba0", "exit", "zoneset activate name lab_zs_b vsan 20", "zone commit vsan 20"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := sim.NewLabMDS()
			srv := httptest.NewTLSServer(m)
			defer srv.Close()
			ex, err := New(labSys("lab-mds-01", MDS, srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			b := roundTrip(t, ex, c.a, func() bool { return c.changed(m) })
			if !reflect.DeepEqual(b, c.before) {
				t.Errorf("before = %q, want %q", b, c.before)
			}
			if !c.back(m) {
				t.Error("state not back after undo")
			}
			if got := m.Commands(); !reflect.DeepEqual(got, c.cmds) {
				t.Errorf("commands:\n got %q\nwant %q", got, c.cmds)
			}
		})
	}
}

func TestGamelabMDSShutStaysDown(t *testing.T) {
	m := sim.NewLabMDS()
	srv := httptest.NewTLSServer(m)
	defer srv.Close()
	ex, _ := New(labSys("lab-mds-01", MDS, srv.URL))
	a := act("mds-port-shut", "lab-mds-01", "port", "fc1/8") // down before the game
	ctx := t.Context()
	b, err := ex.Read(ctx, a)
	if err != nil || b["shutdown"] != "true" {
		t.Fatalf("before %v %v", b, err)
	}
	if err := ex.Apply(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if err := ex.Undo(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if ok, why, err := ex.Same(ctx, a, b); !ok || err != nil {
		t.Fatalf("same: %v %q %v", ok, why, err)
	}
	if _, s := m.Port("fc1/8"); !s {
		t.Error("port up after undo")
	}
	for _, c := range m.Commands() {
		if c == "no shutdown" {
			t.Error("undo brought up a port that was down before")
		}
	}
}

func TestGamelabMDSPreviewAndRefusal(t *testing.T) {
	m := sim.NewLabMDS()
	srv := httptest.NewTLSServer(m)
	defer srv.Close()
	ex, _ := New(labSys("lab-mds-01", MDS, srv.URL))
	p, err := ex.Preview(act("mds-zone-member", "", "zone", "z1", "vsan", "10", "member", "member pwwn 20:00:00:25:b5:aa:00:01", "zoneset", "zs1"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"zone name z1 vsan 10", "no member pwwn 20:00:00:25:b5:aa:00:01", "exit", "zoneset activate name zs1 vsan 10", "zone commit vsan 10  (only when the VSAN uses enhanced zoning)"}
	if !reflect.DeepEqual(p.Calls, want) || len(p.Undo) != 5 || p.Undo[1] != "member pwwn 20:00:00:25:b5:aa:00:01" {
		t.Errorf("preview %q / %q", p.Calls, p.Undo)
	}
	if len(m.Commands()) != 0 {
		t.Error("preview made a call")
	}
	// A refused command surfaces the switch's answer.
	_, err = ex.Read(t.Context(), act("mds-port-speed", "", "port", "fc9/1", "speed", "4000"))
	if err == nil || !strings.Contains(err.Error(), "Invalid interface") {
		t.Errorf("unknown port: %v", err)
	}
	// A zone that does not exist.
	_, err = ex.Read(t.Context(), act("mds-zone-member", "", "zone", "nozone", "vsan", "10", "member", "member fcalias a", "zoneset", "lab_zs_a"))
	if err == nil || !strings.Contains(err.Error(), "not in its running-config") {
		t.Errorf("unknown zone: %v", err)
	}
}

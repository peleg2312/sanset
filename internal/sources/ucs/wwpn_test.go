package ucs

import (
	"encoding/xml"
	"testing"
)

func mkMO(kv map[string]string) mo {
	var m mo
	for k, v := range kv {
		m.Attrs = append(m.Attrs, xml.Attr{Name: xml.Name{Local: k}, Value: v})
	}
	return m
}

// vnicFc addr "derived" / "0" / "pending" in a Manager domain: the WWPN comes
// from adaptorHostFcIf wwn or vnicFcIf initiator; with none, the vHBA is kept
// keyed by profile, name and FI.
func TestProfileVHBAsWWPNForms(t *testing.T) {
	servers := []mo{mkMO(map[string]string{"dn": "org-root/ls-h1", "name": "h1", "pnDn": "sys/chassis-1/blade-1"}), mkMO(map[string]string{"dn": "org-root/ls-h2", "name": "h2", "pnDn": "sys/chassis-1/blade-2"}), mkMO(map[string]string{"dn": "org-root/ls-off", "name": "off"})}
	vnics := []mo{
		mkMO(map[string]string{"dn": "org-root/ls-h1/fc-fc0", "name": "fc0", "addr": "20:00:00:25:B5:AA:00:01", "switchId": "A"}),
		mkMO(map[string]string{"dn": "org-root/ls-h1/fc-fc1", "name": "fc1", "addr": "derived", "switchId": "b"}),
		mkMO(map[string]string{"dn": "org-root/ls-h2/fc-fc0", "name": "fc0", "addr": "0", "switchId": "A"}),
		mkMO(map[string]string{"dn": "org-root/ls-h2/fc-fc1", "name": "fc1", "addr": "pending", "switchId": ""}),
		mkMO(map[string]string{"dn": "org-root/ls-off/fc-fc0", "name": "fc0", "addr": "pending", "switchId": "A"}),
	}
	if !needsIndex(servers, vnics) {
		t.Fatal("needsIndex false")
	}
	idx := &vnicIndex{
		addr: map[string]string{}, fi: map[string]string{"org-root/ls-h2/fc-fc1": "B"}, adaptorFI: map[string]string{},
		adaptor:   map[string]string{"org-root/ls-h1/fc-fc1": "0x20000025b5aa0002"},
		initiator: map[string]string{"org-root/ls-h2/fc-fc0": "20:00:00:25:b5:aa:00:03"},
	}
	for _, tc := range []struct {
		name string
		idx  *vnicIndex
		want []VHBA
	}{
		{"all forms", idx, []VHBA{
			{WWPN: "20:00:00:25:b5:aa:00:01", FI: "A", Name: "fc0", Profile: "h1", Server: "sys/chassis-1/blade-1"},
			{WWPN: "20:00:00:25:b5:aa:00:02", WWPNFrom: "adaptorHostFcIf wwn", FI: "B", Name: "fc1", Profile: "h1", Server: "sys/chassis-1/blade-1"},
			{WWPN: "20:00:00:25:b5:aa:00:03", WWPNFrom: "vnicFcIf initiator", FI: "A", Name: "fc0", Profile: "h2", Server: "sys/chassis-1/blade-2"},
			{FI: "B", Name: "fc1", Profile: "h2", Server: "sys/chassis-1/blade-2"},
		}},
		{"no other class", nil, []VHBA{
			{WWPN: "20:00:00:25:b5:aa:00:01", FI: "A", Name: "fc0", Profile: "h1", Server: "sys/chassis-1/blade-1"},
			{FI: "B", Name: "fc1", Profile: "h1", Server: "sys/chassis-1/blade-1"},
			{FI: "A", Name: "fc0", Profile: "h2", Server: "sys/chassis-1/blade-2"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := &Inventory{}
			var sk skips
			profileVHBAs(servers, vnics, &sk, tc.idx, func(string, string) *Inventory { return inv })
			if len(inv.VHBAs) != len(tc.want) {
				t.Fatalf("%+v", inv.VHBAs)
			}
			for i, w := range tc.want {
				if inv.VHBAs[i] != w {
					t.Errorf("vhba %d: %+v, want %+v", i, inv.VHBAs[i], w)
				}
			}
		})
	}
}

func TestVSANID(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{{"10", 10}, {" 4094", 4094}, {"0", 0}, {"", 0}, {"default", 0}, {"4095", 0}, {"-1", 0}} {
		if got := vsanID(c.in); got != c.want {
			t.Errorf("vsanID(%q) = %d, want %d", c.in, got, c.want)
		}
	}
	x := &vnicIndex{vsans: map[string]int{"a": 20, "b": -1}}
	if v, from := x.vsan("a"); v != 20 || from != "vnicFcIf vnet" {
		t.Errorf("a: %d %s", v, from)
	}
	if v, _ := x.vsan("b"); v != 0 {
		t.Errorf("two VSANs: %d, want not known", v)
	}
	if v, _ := (*vnicIndex)(nil).vsan("a"); v != 0 {
		t.Error("nil index")
	}
}

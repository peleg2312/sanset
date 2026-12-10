package topology

import "testing"

func TestWWPNVendor(t *testing.T) {
	for _, c := range []struct{ w, want string }{
		{"50:00:09:73:13:00:00:04", "powermax"},
		{"20:01:00:a0:98:6e:00:40", "netapp"},
		{"50:0a:09:81:00:00:00:01", "netapp"},
		{"20:00:00:25:b5:01:40:00", ""},
	} {
		if got := wwpnVendor(c.w); got != c.want {
			t.Errorf("%s: %q, want %q", c.w, got, c.want)
		}
	}
}

func TestNetAppSerial(t *testing.T) {
	if s := NetAppSerial("naa.600a098038304b713337384633324444"); s != "38304b713337384633324444" {
		t.Errorf("serial %q", s)
	}
	if s := NetAppSerial("naa.60000970000197901115533030324241"); s != "" {
		t.Errorf("PowerMax NAA gave serial %q", s)
	}
}

func TestTargetsFor(t *testing.T) {
	ts := []Target{
		{WWPN: "50:00:09:73:13:00:00:04", Array: "000197901115", Vendor: "powermax"},
		{WWPN: "50:00:09:73:14:00:00:04", Array: "000197901200", Vendor: "powermax"},
		{WWPN: "20:01:00:a0:98:6e:00:40", Vendor: "netapp"},
	}
	if got := targetsFor(&PathRow{Platform: "netapp"}, ts); len(got) != 1 || got[0].Vendor != "netapp" {
		t.Errorf("netapp: %+v", got)
	}
	if got := targetsFor(&PathRow{Platform: "powermax", Array: "000197901115"}, ts); len(got) != 1 || got[0].Array != "000197901115" {
		t.Errorf("powermax: %+v", got)
	}
	if got := targetsFor(&PathRow{}, ts); len(got) != 3 {
		t.Errorf("unknown platform keeps every port: %+v", got)
	}
	// An iSCSI NetApp LUN on a host that also has FC zoned to PowerMax: those
	// ports do not serve it.
	if got := targetsFor(&PathRow{Platform: "netapp"}, ts[:2]); len(got) != 0 {
		t.Errorf("only PowerMax ports zoned: none serve a NetApp LUN, got %+v", got)
	}
	// Ports whose vendor is not known stay when nothing matches.
	if got := targetsFor(&PathRow{Platform: "netapp"}, []Target{{WWPN: "21:00:00:00:00:00:00:01"}}); len(got) != 1 {
		t.Errorf("unknown vendor kept, got %+v", got)
	}
}

func TestIPPaths(t *testing.T) {
	rows := []PathRow{
		{NAA: "eui.1", WWPN: "a", Platform: "powerflex", HostSeesLUN: false},
		{NAA: "eui.1", WWPN: "b", Platform: "powerflex", HostSeesLUN: true},
		{NAA: "naa.1", WWPN: "a", Platform: "powermax"},
	}
	out := ipPaths(rows)
	if len(out) != 2 || out[0].WWPN != "" || !out[0].HostSeesLUN || out[1].NAA != "naa.1" {
		t.Errorf("%+v", out)
	}
}

package ucs

import (
	"encoding/xml"
	"testing"
)

func moOf(attrs ...string) mo {
	m := mo{XMLName: xml.Name{Local: "x"}}
	for i := 0; i+1 < len(attrs); i += 2 {
		m.Attrs = append(m.Attrs, xml.Attr{Name: xml.Name{Local: attrs[i]}, Value: attrs[i+1]})
	}
	return m
}

func TestFiSide(t *testing.T) {
	for in, want := range map[string]string{"A": "A", "b": "B", " a ": "A", "fabric-A": "A", "Fabric B": "B", "FI-B": "B", "fabricA": "A",
		"fi_a": "A", "": "", "C": "", "none": "", "AB": ""} {
		if got := fiSide(in); got != want {
			t.Errorf("fiSide(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAttrVariants(t *testing.T) {
	m := moOf("OperState", "up", "Switch_Id", "fabric-b", "pwwn", "20:00:00:25:b5:aa:00:01")
	if m.get("operState") != "up" || m.get("switchId") != "fabric-b" {
		t.Errorf("case/separator variants not read: %q %q", m.get("operState"), m.get("switchId"))
	}
	if m.getAny("addr", "wwn", "pwwn") != "20:00:00:25:b5:aa:00:01" {
		t.Error("pwwn not read as the address")
	}
	if fiSide(m.getAny("switchId", "fiId")) != "B" {
		t.Error("fabric-b not read as FI B")
	}
	if moOf("addr", "  ", "wwn", "20:00:00:25:b5:aa:00:02").getAny("addr", "wwn") != "20:00:00:25:b5:aa:00:02" {
		t.Error("blank addr must fall through to wwn")
	}
}

func TestCentralDnLayouts(t *testing.T) {
	for dn, want := range map[string]string{"compute/sys-1008/chassis-1": "1008", "sys-1008/chassis-1": "1008", "compute/sys-7": "7"} {
		m := centralSys.FindStringSubmatch(dn)
		if m == nil || m[1] != want {
			t.Errorf("%s: %v", dn, m)
		}
	}
	for _, dn := range []string{"compute/sys-1008/chassis-1/blade-2/adaptor-1/host-fc-1", "sys-1008/chassis-1/blade-2/adaptor-1/host-fc-1"} {
		if m := centralServer.FindStringSubmatch(dn); m == nil || m[1] != "chassis-1/blade-2" {
			t.Errorf("%s: %v", dn, m)
		}
	}
}

package ucs

import (
	"context"
	"encoding/xml"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// One description UCS cannot write as clean XML (a Latin-1 byte, a control
// character, an HTML entity, an ISO-8859-1 declaration) used to fail the
// whole class: with computeSystem, the whole hourly read.
func TestLenientXML(t *testing.T) {
	for _, tc := range []struct{ name, systems string }{
		{"latin1 byte", answerOf("computeSystem", "<computeSystem dn=\"compute/sys-1008\" id=\"1008\" name=\"ucs-dc1\" descr=\"Salle caf\xe9\"/><computeSystem dn=\"compute/sys-1009\" id=\"1009\" name=\"ucs-dc2\"/><computeSystem dn=\"compute/sys-1010\" id=\"1010\" name=\"\"/>")},
		{"control char", answerOf("computeSystem", "<computeSystem dn=\"compute/sys-1008\" id=\"1008\" name=\"ucs-dc1\" descr=\"row\x01 4\"/><computeSystem dn=\"compute/sys-1009\" id=\"1009\" name=\"ucs-dc2\"/><computeSystem dn=\"compute/sys-1010\" id=\"1010\" name=\"\"/>")},
		{"html entity", answerOf("computeSystem", `<computeSystem dn="compute/sys-1008" id="1008" name="ucs-dc1" descr="a&nbsp;b"/><computeSystem dn="compute/sys-1009" id="1009" name="ucs-dc2"/><computeSystem dn="compute/sys-1010" id="1010" name=""/>`)},
		{"iso-8859-1 declaration", `<?xml version="1.0" encoding="ISO-8859-1"?>` + answerOf("computeSystem", "<computeSystem dn=\"compute/sys-1008\" id=\"1008\" name=\"ucs-dc1\" descr=\"caf\xe9\"/><computeSystem dn=\"compute/sys-1009\" id=\"1009\" name=\"ucs-dc2\"/><computeSystem dn=\"compute/sys-1010\" id=\"1010\" name=\"\"/>")},
		{"xml entity in name", answerOf("computeSystem", `<computeSystem dn="compute/sys-1008" id="1008" name="ucs-dc1"/><computeSystem dn="compute/sys-1009" id="1009" name="ucs-dc2"/><computeSystem dn="compute/sys-1010" id="1010" name="R&amp;D"/>`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &siteUCS{t: t, override: map[string]string{"computeSystem": tc.systems}}
			_, r, err := centralCycle(t, f, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			d := byDomain(r.Changed)
			if len(d["ucs-dc1"].VHBAs) != 2 || len(r.Changed) != 3 {
				t.Errorf("domains %v", d)
			}
			if tc.name == "xml entity in name" && d["R&D"] == nil {
				t.Errorf("R&D domain missing: %v", d)
			}
		})
	}
}

func TestCleanReader(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"caf\xe9", "café"},
		{"a\x01b\tc", "a b\tc"},
		{"ok ü", "ok ü"},
		{strings.Repeat("\xe9", 5000), strings.Repeat("é", 5000)},
	} {
		var a answer
		err := a.DecodeStream(strings.NewReader(answerOf("x", `<x descr="`+tc.in+`"/>`)))
		if err != nil || len(a.OutConfigs.Items) != 1 || a.OutConfigs.Items[0].get("descr") != tc.want {
			t.Errorf("%q: %v %+v", tc.in[:min(len(tc.in), 10)], err, a.OutConfigs.Items)
		}
	}
}

func TestCentralDomainNames(t *testing.T) {
	sys := func(rows ...[2]string) []mo {
		var out []mo
		for _, r := range rows {
			out = append(out, mo{Attrs: attrs("dn", "compute/sys-"+r[0], "id", r[0], "name", r[1])})
		}
		return out
	}
	names := func(ds []centralDomain) map[string]string {
		m := map[string]string{}
		for _, d := range ds {
			m[d.id] = d.name
		}
		return m
	}
	for _, tc := range []struct {
		name  string
		sys   []mo
		known map[string]string
		want  map[string]string
	}{
		{"plain", sys([2]string{"1008", "dc1"}, [2]string{"1009", "dc2"}), nil, map[string]string{"1008": "dc1", "1009": "dc2"}},
		{"numeric order", sys([2]string{"1008", "dc"}, [2]string{"999", "dc"}), nil, map[string]string{"999": "dc", "1008": "dc sys-1008"}},
		{"case and file clash", sys([2]string{"1008", "UCS-DC1"}, [2]string{"1009", "ucs dc1"}, [2]string{"1010", "ucs-dc1"}, [2]string{"1011", "ucs_dc1"}), nil,
			map[string]string{"1008": "UCS-DC1", "1009": "ucs dc1", "1010": "ucs-dc1 sys-1010", "1011": "ucs_dc1 sys-1011"}},
		// The namesake left Central (or lost its listing): the other keeps its name.
		{"namesake gone", sys([2]string{"1012", "dc1"}), map[string]string{"1008": "dc1", "1012": "dc1 sys-1012"}, map[string]string{"1012": "dc1 sys-1012"}},
		// Central has no name for a domain in this read: it keeps its name.
		{"blank name", sys([2]string{"1008", ""}, [2]string{"1009", "dc2"}), map[string]string{"1008": "dc1"}, map[string]string{"1008": "dc1", "1009": "dc2"}},
		// Renamed in Central: the new name.
		{"renamed", sys([2]string{"1008", "dc-new"}), map[string]string{"1008": "dc1"}, map[string]string{"1008": "dc-new"}},
		{"same id twice", sys([2]string{"1008", "dc1"}, [2]string{"1008", "dc1"}), nil, map[string]string{"1008": "dc1"}},
	} {
		got := names(centralDomains(tc.sys, tc.known))
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v", tc.name, got)
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s: %s = %q, want %q (%v)", tc.name, k, got[k], v, got)
			}
		}
	}
}

func attrs(kv ...string) (out []xml.Attr) {
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, xml.Attr{Name: xml.Name{Local: kv[i]}, Value: kv[i+1]})
	}
	return out
}

func TestDomainState(t *testing.T) {
	for _, tc := range []struct{ attr, val, want string }{
		{"operState", "ok", ""},
		{"operState", "registered", ""},
		{"operState", "Lost-Visibility", "lost-visibility"},
		{"suspendState", "suspend", "suspend"},
		{"connStatus", "unreachable", "unreachable"},
		{"suspendState", "off", ""},
	} {
		if got := domainState(mo{Attrs: attrs(tc.attr, tc.val)}); got != tc.want {
			t.Errorf("%s=%s: %q", tc.attr, tc.val, got)
		}
	}
}

// A domain Central lost contact with answers no vHBAs: its last good
// inventory stays as long as Central says so, not only 3 reads, and its
// blank name does not rename it.
func TestLostVisibilityDomainKept(t *testing.T) {
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.override = map[string]string{
		"computeSystem":   answerOf("computeSystem", `<computeSystem dn="compute/sys-1008" id="1008" name="" operState="lost-visibility"/><computeSystem dn="compute/sys-1009" id="1009" name="ucs-dc2"/><computeSystem dn="compute/sys-1010" id="1010" name=""/>`),
		"adaptorHostFcIf": answerOf("adaptorHostFcIf", `<adaptorHostFcIf dn="compute/sys-1009/rack-unit-4/adaptor-1/host-fc-1" wwn="20:00:00:25:b5:bb:00:01" switchId="A" vnicDn="org-root/ls-db-01/fc-vhba-a"/>`),
	}
	f.mu.Unlock()
	for h := 1; h <= 5; h++ {
		if _, err := col.Cycle(context.Background(), now.Add(time.Duration(h)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		d := byDomain(col.invs)
		if d["ucs-dc1"] == nil || len(d["ucs-dc1"].VHBAs) != 2 || d["sys-1008"] != nil {
			t.Fatalf("hour %d: %v", h, d)
		}
	}
}

// The same WWPN answered twice in one domain (a profile moving between
// blades) is one vHBA, and the pick does not change between reads.
func TestDuplicateVHBAs(t *testing.T) {
	rows := `<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-5/adaptor-1/host-fc-1" wwn="20:00:00:25:b5:aa:00:01" switchId="A" vnicDn=""/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-1/adaptor-1/host-fc-1" wwn="20:00:00:25:B5:AA:00:01" switchId="A" vnicDn="org-root/org-ESX/ls-esx-a1/fc-fc0"/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-1/adaptor-1/host-fc-2" wwn="20:00:00:25:B5:AA:00:03" switchId="B" vnicDn="org-root/org-ESX/ls-esx-a1/fc-fc1"/>`
	f := &siteUCS{t: t, override: map[string]string{"adaptorHostFcIf": answerOf("adaptorHostFcIf", rows)}}
	col, r, err := centralCycle(t, f, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v := byDomain(r.Changed)["ucs-dc1"].VHBAs
	if len(v) != 2 || v[0].Profile != "esx-a1" || v[0].Server != "chassis-1/blade-1" {
		t.Errorf("vhbas %+v", v)
	}
	found := false
	for _, is := range col.c.Issues() {
		found = found || strings.Contains(is, "1 vHBA WWPNs answered more than once")
	}
	if !found {
		t.Errorf("issues %v", col.c.Issues())
	}
}

// Lenient decoding must still refuse a body cut mid-answer: a partial
// class would look like vHBAs that left.
func TestLenientXMLTruncated(t *testing.T) {
	full := answerOf("adaptorHostFcIf", `<adaptorHostFcIf dn="compute/sys-1/chassis-1/blade-1/adaptor-1/host-fc-1" wwn="20:00:00:25:b5:aa:00:01"/><adaptorHostFcIf dn="compute/sys-1/chassis-1/blade-2/adaptor-1/host-fc-1" wwn="20:00:00:25:b5:aa:00:02"/>`)
	for _, cut := range []int{len(full) - 10, len(full) / 2, 30} {
		var a answer
		if err := a.DecodeStream(strings.NewReader(full[:cut])); err == nil {
			t.Errorf("cut at %d: no error, %d items", cut, len(a.OutConfigs.Items))
		}
	}
}

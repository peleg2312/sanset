package kuparashit

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestParseOneBadItem: an item SANset cannot read is left out and counted;
// the rest of the vCenter is read. Before, each case failed the whole file.
func TestParseOneBadItem(t *testing.T) {
	for _, c := range []struct {
		name, doc string
		hosts     int
		vms       int
		ds        int
		problem   string
	}{
		{"host not an object", `{"vc":"v","esx":{"h1":"oops","h2":{"luns":["naa.600a"]}},"vms":{},"ds":{}}`, 1, 0, 0, "1 esx items SANset cannot read: left out: h1"},
		{"vm null", `{"vc":"v","esx":{},"vms":{"a":null,"b":{"hostname":"h"}},"ds":{}}`, 0, 1, 0, "1 vms items SANset cannot read: left out: a"},
		{"vms as empty list", `{"vc":"v","esx":{"h":{}},"vms":[],"ds":{}}`, 1, 0, 0, ""},
		{"vms as a string", `{"vc":"v","esx":{"h":{}},"vms":"error","ds":{}}`, 1, 0, 0, "vms is"},
		{"section keys in other case", `{"VC":"v","ESX":{"h":{}},"VMs":{"a":{}},"DS":{"d":{}}}`, 1, 1, 1, ""},
		{"hostname number, url object", `{"vc":"v","esx":{},"vms":{"a":{"hostname":12,"url":{"href":"x"}}},"ds":{}}`, 0, 1, 0, ""},
		{"ds cluster object", `{"vc":"v","esx":{},"vms":{},"ds":{"d":{"cluster":{"name":"c"},"naa":"naa.600a"}}}`, 0, 0, 1, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, err := Parse([]byte(c.doc), "x")
			if err != nil {
				t.Fatal(err)
			}
			if len(e.ESX) != c.hosts || len(e.VMs) != c.vms || len(e.DS) != c.ds {
				t.Errorf("hosts %d vms %d ds %d", len(e.ESX), len(e.VMs), len(e.DS))
			}
			p := strings.Join(e.Problems, "\n")
			if c.problem == "" && p != "" || !strings.Contains(p, c.problem) {
				t.Errorf("problems %q, want %q", p, c.problem)
			}
		})
	}
}

// TestLooseFields: ids and names in other JSON types are read, not failed.
func TestLooseFields(t *testing.T) {
	doc := `{"vc":"v","esx":{
	  "h1":{"pwwns":[{"wwpn":"500143802426BAF4","state":"online"}, true, null],"fi":["fi01-a","fi01-b"],"luns":["600A0980383030","mpx.vmhba32:C0:T0:L0","N/A"],"cluster":null},
	  "h2":{"pwwns":{"vmhba2":"0x500143802426BAF6"},"luns":"naa.600A0B, NAA.600A0C"},
	  "esx03.corp.local":{}},
	"vms":{
	  "a":{"hostname":["H1"],"naas":[{"naa":"naa.600A0B"}],"datastore":"ds1 "},
	  "b":{"hostname":"esx03","naas":"Not Found","datastore":"[ds1] b/b.vmx"},
	  "c":{"hostname":"h2","naas":"N/A","datastore":["ds1",{"name":"ds2"}]},
	  "d":{"hostname":"h2","naas":["vml.02000000006000097000012000000153303030304453594d4d4554"]}},
	"ds":{"ds1":{"naa":"naa.600a0b"},"ds2":{"naa":"naa.600a0c"}}}`
	e, err := Parse([]byte(doc), "x")
	if err != nil {
		t.Fatal(err)
	}
	h1, h2 := e.ESX["h1"], e.ESX["h2"]
	if want := []string{"50:01:43:80:24:26:ba:f4"}; !reflect.DeepEqual([]string(h1.PWWNs), want) || h1.FI != "fi01-a, fi01-b" {
		t.Errorf("h1 %+v", h1)
	}
	if want := []string{"naa.600a0980383030"}; !reflect.DeepEqual([]string(h1.LUNs), want) {
		t.Errorf("h1 luns %v (mpx and N/A must go)", h1.LUNs)
	}
	if !reflect.DeepEqual([]string(h2.PWWNs), []string{"50:01:43:80:24:26:ba:f6"}) || len(h2.LUNs) != 2 {
		t.Errorf("h2 %+v", h2)
	}
	for _, c := range []struct {
		vm, host string
		ds       []string
		naas     []string
	}{
		{"a", "h1", []string{"ds1"}, []string{"naa.600a0b"}},
		{"b", "esx03.corp.local", []string{"ds1"}, nil},
		{"c", "h2", []string{"ds1", "ds2"}, nil},
		{"d", "h2", nil, []string{"naa.60000970000120000001533030303044"}},
	} {
		v := e.VMs[c.vm]
		if v.Hostname != c.host || !reflect.DeepEqual(v.AllDatastores(), c.ds) || !reflect.DeepEqual([]string(v.NAAs), c.naas) {
			t.Errorf("vm %s: host %q ds %v naas %v", c.vm, v.Hostname, v.AllDatastores(), v.NAAs)
		}
	}
	if p := strings.Join(e.Problems, "\n"); !strings.Contains(p, "1 device ids in luns or naas that are not SAN devices (local mpx.* disks, placeholders): left out: mpx.vmhba32") {
		t.Errorf("problems %q", p)
	}
}

func TestNameIndexFind(t *testing.T) {
	hosts := nameIndex(map[string]int{"esx01.corp": 0, "ESX02": 0, "esx03.a.corp": 0, "esx03.b.corp": 0, "10.1.2.3": 0}, true)
	for _, c := range []struct{ in, want string }{
		{"esx01.corp", "esx01.corp"}, {"ESX01.CORP ", "esx01.corp"}, {"esx01", "esx01.corp"},
		{"esx02.corp.local", "ESX02"}, {"esx03", ""}, {"10.1.2.4", ""}, {"10", ""}, {"", ""},
	} {
		if got, _ := hosts.find(c.in); got != c.want {
			t.Errorf("host %q -> %q, want %q", c.in, got, c.want)
		}
	}
	ds := nameIndex(map[string]int{"ds.prod.01": 0}, false)
	if got, _ := ds.find("ds.other"); got != "" {
		t.Errorf("datastores must not match by first label: %q", got)
	}
}

func TestIsNoneAndVML(t *testing.T) {
	for _, s := range []string{"", "not found", "Not Found", "N/A", "n/a", "none", "-", "null", " NA "} {
		if !isNone(s) {
			t.Errorf("isNone(%q) false", s)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"vml.02000000006000097000012000000153303030304453594d4d4554", "naa.60000970000120000001533030303044"},
		{"vml.0200010000500a0980383030ab53594d", "naa.500a0980383030ab"},
		{"vml.0100000000", "vml.0100000000"},
	} {
		if got := NormNAA(c.in); got != c.want {
			t.Errorf("NormNAA(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestParseDownloadMessy: one bad row, a gzipped body without
// Content-Encoding and an HTML page are handled per case.
func TestParseDownloadMessy(t *testing.T) {
	d, err := ParseDownload(KindVM, strings.NewReader(`[{"vc":"v","name":"a"},null,"x",5,{"vc":"v","name":"b"}]`))
	if err != nil || d.Count() != 2 || !strings.Contains(strings.Join(d.Problems, ""), "3 vm rows that are not objects") {
		t.Fatalf("bad rows: %v %+v", err, d)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte("\xef\xbb\xbf" + `{"v":{"a":{"hostname":"h"}}}`))
	w.Close()
	if d, err := ParseDownload(KindVM, &gz); err != nil || d.Count() != 1 {
		t.Fatalf("raw gzip: %v", err)
	}
	if _, err := ParseDownload(KindVM, strings.NewReader("\n<HTML><HEAD><TITLE>Access Denied</TITLE>")); err == nil || !strings.Contains(err.Error(), `titled "Access Denied"`) {
		t.Fatalf("html: %v", err)
	}
}

// TestVCGroupsShortName: "vc01" in one download and "VC01.corp.local" in
// another are one vCenter, named as the esx download names it; two long
// names sharing a first label stay apart.
func TestVCGroupsShortName(t *testing.T) {
	mk := func(vcs ...string) *Download {
		d := &Download{Items: map[string]map[string]json.RawMessage{}}
		for _, vc := range vcs {
			d.Items[vc] = map[string]json.RawMessage{"x": json.RawMessage(`{}`)}
		}
		return d
	}
	g := vcGroups(map[string]*Download{KindESX: mk("vc01", "vc02.a", "vc02.b"), KindVM: mk("VC01.corp.local", "vc02"), KindDS: mk("vc01")})
	if want := []string{"VC01.corp.local", "vc01"}; !reflect.DeepEqual(g["vc01"], want) || len(g) != 4 {
		t.Errorf("groups %v", g)
	}
}

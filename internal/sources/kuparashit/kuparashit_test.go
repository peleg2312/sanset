package kuparashit

import (
	"testing"
)

const pfx = "naa.600009700001200000015330303030"

func TestNorm(t *testing.T) {
	tests := []struct {
		f       func(string) string
		in, out string
	}{
		{NormNAA, "60000970000120000001533030303031", pfx + "31"},
		{NormNAA, "NAA.60000970000120000001533030303031", pfx + "31"},
		{NormNAA, "eui.0025385b71b0aa01", "eui.0025385b71b0aa01"},
		{NormNAA, " 60:00:09:70:00:01:20:00:00:01:53:30:30:30:30:31 ", pfx + "31"},
		{NormNAA, "naa.6000-0970-0001-2000-0001-5330-3030-3031", pfx + "31"},
		{NormNAA, "0x60000970000120000001533030303031", pfx + "31"},
		{NormNAA, "t10.ATA_Disk 1", "t10.ata_disk 1"}, // not hex: left as it is
		{NormWWPN, "20:00:00:25:B5:AA:00:01", "20:00:00:25:b5:aa:00:01"},
		{NormWWPN, "2000002535aa0002", "20:00:00:25:35:aa:00:02"},
		{NormWWPN, "20-00-00-25-b5-bb-00-01", "20:00:00:25:b5:bb:00:01"},
		{NormWWPN, "0x2000002535aa0002", "20:00:00:25:35:aa:00:02"},
		{NormWWPN, "weird", "weird"},
		// ESXi adapter id: node WWN then port WWN.
		{NormWWPN, "fc.20000025b5aa0001:2100002535AA0002", "21:00:00:25:35:aa:00:02"},
		// PortWorldWideName as an integer (pyVmomi, PowerCLI).
		{NormWWPN, "2305843169027817474", "20:00:00:25:35:aa:00:02"},
		{NormWWPN, "5764617914037740737", "50:00:09:73:58:12:a4:c1"},
		{NormWWPN, "2100002535000002", "21:00:00:25:35:00:00:02"}, // 16 digits: hex
	}
	for _, tc := range tests {
		if got := tc.f(tc.in); got != tc.out {
			t.Errorf("%q -> %q, want %q", tc.in, got, tc.out)
		}
	}
}

func TestLoadDir(t *testing.T) {
	ex, err := LoadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if len(ex) != 2 {
		t.Fatalf("%d exports", len(ex))
	}
	a, b := ex[0], ex[1]
	if a.VC != "vc-a" || b.VC != "vc-b" {
		t.Errorf("vcs %q %q", a.VC, b.VC)
	}
	if got := a.VMs["app01"].NAAs; len(got) != 0 {
		t.Errorf(`"not found" should mean no RDM, got %v`, got)
	}
	if got := a.VMs["mixed"].NAAs; len(got) != 1 || got[0] != pfx+"33" {
		t.Errorf("single-string naas: %v", got)
	}
	if a.DS["DS-02"].Size != 549755813888 {
		t.Errorf("string size: %d", a.DS["DS-02"].Size)
	}
	if a.Hash == "" || a.Hash == b.Hash {
		t.Error("hashes missing or equal")
	}
}

func TestClassify(t *testing.T) {
	ex, err := LoadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	luns := Classify(ex)
	tests := []struct {
		suffix     string
		kind       string
		hosts      int
		ds         int
		rdmNoHosts bool
	}{
		{"31", KindDatastore, 3, 2, false}, // shared across vCenters
		{"32", KindRDM, 2, 0, false},
		{"33", KindConflict, 1, 1, false},
		{"ff", KindUnused, 1, 0, false},
		{"ee", KindRDM, 0, 0, true}, // stale RDM
	}
	if len(luns) != len(tests) {
		t.Errorf("%d luns, want %d", len(luns), len(tests))
	}
	for _, tc := range tests {
		l := luns[pfx+tc.suffix]
		if l == nil {
			t.Errorf("%s missing", tc.suffix)
			continue
		}
		if l.Kind != tc.kind || len(l.Hosts) != tc.hosts || len(l.Datastores) != tc.ds || l.RDMNoHosts != tc.rdmNoHosts {
			t.Errorf("%s: %+v", tc.suffix, l)
		}
	}
}

// TestParseWWPNForms: pwwns as JSON integers, ESXi adapter ids or one
// joined string all give the same HBAs; integers no longer fail the export.
func TestParseWWPNForms(t *testing.T) {
	b := []byte(`{"vc":"vc1","esx":{
  "a":{"pwwns":[2305843169027817474, "fc.20000025b5aa0003:20000025b5aa0004"]},
  "b":{"pwwns":"20:00:00:25:b5:aa:00:05, 20:00:00:25:b5:aa:00:06"},
  "c":{"pwwns":[null, "not found"]}}}`)
	e, err := Parse(b, "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"a": {"20:00:00:25:35:aa:00:02", "20:00:00:25:b5:aa:00:04"},
		"b": {"20:00:00:25:b5:aa:00:05", "20:00:00:25:b5:aa:00:06"},
		"c": nil,
	}
	for h, w := range want {
		got := []string(e.ESX[h].PWWNs)
		if len(got) != len(w) {
			t.Errorf("%s: %v, want %v", h, got, w)
			continue
		}
		for i := range w {
			if got[i] != w[i] {
				t.Errorf("%s: %v, want %v", h, got, w)
			}
		}
	}
}

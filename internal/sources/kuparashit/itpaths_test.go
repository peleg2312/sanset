package kuparashit

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestEncodeDecodeIT(t *testing.T) {
	for _, tc := range []struct {
		in   []ITPath
		want string
	}{
		{nil, ""},
		{[]ITPath{{0, "active"}, {1, "active"}, {12, "standby"}, {3, "dead"}, {4, "disabled"}}, "0A1A12S3D4O"},
	} {
		got := EncodeIT(tc.in)
		if got != tc.want {
			t.Errorf("EncodeIT = %q, want %q", got, tc.want)
		}
		back := DecodeIT(got)
		if len(back) != len(tc.in) {
			t.Fatalf("DecodeIT(%q) = %v", got, back)
		}
	}
	if got := DecodeIT("0Ax1S2"); len(got) != 2 || got[1].Index != 1 || got[1].State != "standby" {
		t.Errorf("DecodeIT with junk = %v", got)
	}
}

const kupDoc = `{"vc": "vc01", "esx": {"esx01": {"luns": ["naa.60000970000197600123533030303141", "naa.60000970000197600123533030303142"],
  "cluster": "c1", "multipath": [{"naa": "naa.60000970000197600123533030303141", "psp": "RR", "iops": 1}]}},
 "vms": {"vm1": {"hostname": "esx01", "datastore": "ds1", "naas": "not found"}},
 "ds": {"ds1": {"naa": "naa.60000970000197600123533030303141", "size": 100}}}`

const directDoc = `{"vc": "VC01", "esx": {
  "esx01.corp.local": {"pwwns": ["20:00:00:25:b5:00:00:01"], "luns": ["naa.60000970000197600123533030303141", "naa.60000970000197600123533030303143"],
    "fc_paths": [{"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:01", "active": 2}],
    "multipath": [{"naa": "naa.60000970000197600123533030303141", "psp": "VMW_PSP_RR", "satp": "VMW_SATP_SYMM", "paths": 1, "active": 1, "standby": 0, "dead": 0, "it": "0A"},
                  {"naa": "naa.60000970000197600123533030303143", "psp": "VMW_PSP_RR", "paths": 1, "active": 0, "standby": 0, "dead": 1, "it": "0D"}]},
  "esx02.corp.local": {"pwwns": ["20:00:00:25:b5:00:00:02"], "luns": []}},
 "vms": {"vm1": {"hostname": "esx01.corp.local", "datastores": ["ds1", "ds2"], "naas": ["naa.60000970000197600123533030303143"]}},
 "ds": {"ds1": {"naa": "naa.60000970000197600123533030303141", "size": 100}, "ds2": {"naa": "naa.60000970000197600123533030303142", "size": 100}}}`

func TestMergeDirect(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, DirectDir), 0o755)
	os.WriteFile(filepath.Join(dir, "vc01.json"), []byte(kupDoc), 0o644)
	os.WriteFile(filepath.Join(dir, DirectDir, "direct-vcs.json"), []byte(directDoc), 0o644)
	var l Loader
	ex, err := l.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ex) != 1 {
		t.Fatalf("%d exports, want 1 (merged)", len(ex))
	}
	e := ex[0]
	if e.VC != "vc01" {
		t.Errorf("vc %q", e.VC)
	}
	h, ok := e.ESX["esx01"]
	if !ok {
		t.Fatalf("hosts %v", e.ESX)
	}
	if _, ok := e.ESX["esx02.corp.local"]; !ok {
		t.Errorf("host only vCenter has is missing")
	}
	if len(h.PWWNs) != 1 || len(h.ITs) != 1 || h.ITs[0].TargetWWPN != "50:00:09:73:00:30:00:01" {
		t.Errorf("host not supplemented: %+v", h)
	}
	if len(h.LUNs) != 3 {
		t.Errorf("luns %v", h.LUNs)
	}
	p := h.PathOf(slices.Index(h.LUNs, "naa.60000970000197600123533030303141"))
	if p.IT() != "0A" || p.RRIOPS != 1 || p.SATP() != "VMW_SATP_SYMM" {
		t.Errorf("merged record: it %q iops %d satp %q", p.IT(), p.RRIOPS, p.SATP())
	}
	if p := h.PathOf(slices.Index(h.LUNs, "naa.60000970000197600123533030303143")); p.Dead != 1 || p.IT() != "0D" {
		t.Errorf("direct-only record %+v", p)
	}
	v := e.VMs["vm1"]
	if got := v.AllDatastores(); !slices.Equal(got, []string{"ds1", "ds2"}) || len(v.NAAs) != 1 {
		t.Errorf("vm %v %v", got, v.NAAs)
	}
	if _, ok := e.DS["ds2"]; !ok {
		t.Errorf("ds2 not added")
	}
	// Alone, the direct export stands as it is.
	os.Remove(filepath.Join(dir, "vc01.json"))
	ex, _ = (&Loader{}).Load(dir)
	if len(ex) != 1 || ex[0].VC != "VC01" || len(ex[0].ESX) != 2 {
		t.Fatalf("alone: %+v", ex)
	}
}

func TestMergeDirectSameLabelDifferentFQDN(t *testing.T) {
	mk := func(vc, file string) *Export { return &Export{VC: vc, File: file, VMs: map[string]VM{}} }
	k := mk("vc01.sitea.corp", "/x/vc01.sitea.corp.json")
	dB := mk("vc01.siteb.corp", "/x/"+DirectDir+"/b.json")
	if got := MergeDirect([]*Export{k, dB}); len(got) != 2 {
		t.Errorf("two FQDNs with one first label merged: %d exports, want 2", len(got))
	}
	d1, d2 := mk("vc01", "/x/"+DirectDir+"/1.json"), mk("vc01.other", "/x/"+DirectDir+"/2.json")
	if got := MergeDirect([]*Export{k, d1, d2}); len(got) != 3 {
		t.Errorf("two direct vCenters sharing a label folded into one: %d, want 3", len(got))
	}
}

package kuparashit

import (
	"testing"
)

const naa1, naa2 = "naa.60000970000120000001533030303031", "naa.600a098038304b733030313530303030"

func TestMultipathForms(t *testing.T) {
	for _, c := range []struct {
		name, host string
		want       map[string][7]int // naa -> rr iops, qd, paths, active, standby, dead, known
		psp        map[string]string
		satp       string
		forms      string
	}{
		{name: "multipath list",
			host:  `{"luns":["` + naa1 + `","` + naa2 + `"],"multipath":[{"naa":"` + naa1 + `","psp":"VMW_PSP_RR","rr_iops":1,"satp":"VMW_SATP_SYMM","queue_depth":64,"paths":4,"active":4,"standby":0,"dead":0}]}`,
			want:  map[string][7]int{naa1: {1, 64, 4, 4, 0, 0, 1}, naa2: {0, 0, 0, 0, 0, 0, 0}},
			psp:   map[string]string{naa1: "VMW_PSP_RR"}, satp: "VMW_SATP_SYMM", forms: "multipath"},
		{name: "luns as objects, other key names, strings",
			host:  `{"luns":[{"device":"60000970000120000001533030303031","Path_Policy":"MRU","IOPS_Limit":"1000","SATP":"vmw_satp_symm","DQLen":"32","path_states":["active","active","dead"]}]}`,
			want:  map[string][7]int{naa1: {1000, 32, 3, 2, 0, 1, 1}},
			psp:   map[string]string{naa1: "VMW_PSP_MRU"}, satp: "VMW_SATP_SYMM", forms: "luns[{}]"},
		{name: "map by device, policy only",
			host:  `{"luns":["` + naa2 + `"],"lun_paths":{"` + naa2 + `":{"policy":"Fixed (VMware)"}}}`,
			want:  map[string][7]int{naa2: {-1, -1, -1, -1, -1, -1, 1}},
			psp:   map[string]string{naa2: "VMW_PSP_FIXED"}, forms: "lun_paths"},
		{name: "one row per path",
			host: `{"luns":["` + naa1 + `"],"paths":[{"device":"` + naa1 + `","state":"active","adapter":"vmhba1","psp":"VMW_PSP_RR"},` +
				`{"device":"` + naa1 + `","state":"standby","adapter":"vmhba2"},{"device":"` + naa1 + `","state":"dead","adapter":"vmhba2"}]}`,
			want: map[string][7]int{naa1: {-1, -1, 3, 1, 1, 1, 1}},
			psp:  map[string]string{naa1: "VMW_PSP_RR"}, forms: "paths"},
		{name: "plain export: no records",
			host: `{"luns":["` + naa1 + `"],"pwwns":["2000002535aa0001"]}`,
			want: map[string][7]int{naa1: {0, 0, 0, 0, 0, 0, 0}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, err := Parse([]byte(`{"vc":"vc1","esx":{"h1":`+c.host+`},"vms":{},"ds":{}}`), "")
			if err != nil {
				t.Fatal(err)
			}
			h := e.ESX["h1"]
			for i, n := range h.LUNs {
				p := h.PathOf(i)
				w, ok := c.want[n]
				if !ok {
					t.Errorf("unexpected LUN %s", n)
					continue
				}
				if (w[6] == 1) != p.Known() {
					t.Errorf("%s known %v", n, p.Known())
				}
				if !p.Known() {
					continue
				}
				got := [7]int{int(p.RRIOPS), int(p.QueueDepth), p.TotalPaths(), int(p.Active), int(p.Standby), int(p.Dead), 1}
				if got != w {
					t.Errorf("%s: %v, want %v", n, got, w)
				}
				if p.PSP() != c.psp[n] {
					t.Errorf("%s psp %q, want %q", n, p.PSP(), c.psp[n])
				}
				if c.satp != "" && p.SATP() != c.satp {
					t.Errorf("%s satp %q", n, p.SATP())
				}
			}
			if len(h.LUNs) != len(c.want) {
				t.Errorf("LUNs %v", h.LUNs)
			}
			if c.forms != "" && (len(h.MPForms) == 0 || h.MPForms[0] != c.forms) {
				t.Errorf("forms %v", h.MPForms)
			}
		})
	}
}

func TestHBAInfo(t *testing.T) {
	e, err := Parse([]byte(`{"vc":"vc1","esx":{
	 "h1":{"pwwns":["2000002535aa0001","2000002535aa0002"],"hbas":[{"wwpn":"20:00:00:25:B5:AA:00:01","model":"VIC 1440","driver":"nfnic 5.0.0.37","firmware":"5.2(3a)"}]},
	 "h2":{"pwwns":["2000002535aa0003"],"hba_driver":"lpfc 14.0.326.12","hba_firmware":"14.0.499.25"}},"vms":{},"ds":{}}`), "")
	if err != nil {
		t.Fatal(err)
	}
	h1, h2 := e.ESX["h1"], e.ESX["h2"]
	if len(h1.HBAs) != 1 || h1.HBAs[0].WWPN != "20:00:00:25:b5:aa:00:01" || h1.HBAs[0].Driver != "nfnic 5.0.0.37" || h1.HBAs[0].Firmware != "5.2(3a)" {
		t.Errorf("h1 %+v", h1.HBAs)
	}
	if len(h2.HBAs) != 1 || h2.HBAs[0].Driver != "lpfc 14.0.326.12" || h2.HBAs[0].Model != "" {
		t.Errorf("h2 %+v", h2.HBAs)
	}
}

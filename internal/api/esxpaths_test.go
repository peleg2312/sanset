package api

import (
	"testing"
)

func TestInactiveHosts(t *testing.T) {
	tests := []struct {
		name          string
		total, active map[string]float64
		want          []string
	}{
		{"all active", map[string]float64{"vc01/esx01": 16}, map[string]float64{"vc01/esx01": 16}, nil},
		{"some dead, worst first", map[string]float64{"vc01/esx01": 16, "vc01/esx02": 16, "vc02/esx09": 8},
			map[string]float64{"vc01/esx01": 12, "vc01/esx02": 16, "vc02/esx09": 2}, []string{"vc02/esx09", "vc01/esx01"}},
		{"active not read: no finding", map[string]float64{"vc01/esx01": 16}, nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := inactiveHosts(tc.total, tc.active)
			if len(got) != len(tc.want) {
				t.Fatalf("%v, want %v", got, tc.want)
			}
			for i, w := range tc.want {
				if got[i].VC+"/"+got[i].Host != w {
					t.Errorf("%d: %s/%s, want %s", i, got[i].VC, got[i].Host, w)
				}
			}
		})
	}
	f := esxFinding(esxInactive{VC: "vc01", Host: "esx01", Paths: 16, Active: 12})
	if f.Detail != "4 of 16 paths not active (dead or standby) — Aria" || f.Object != "vc01/esx01" || f.Refs[0] != "host:vc01/esx01" {
		t.Errorf("finding %+v", f)
	}
}

func TestESXVerdict(t *testing.T) {
	p := func(v float64) *float64 { return &v }
	tests := []struct {
		name string
		lun  ESXLUN
		want string
	}{
		{"kernel queues", ESXLUN{NAA: "naa.1", DeviceMs: p(3), KernelMs: p(6), QueueMs: p(5)}, "host-kavg"},
		{"device slow", ESXLUN{NAA: "naa.1", DeviceMs: p(40), KernelMs: p(0.1)}, "host-davg"},
		{"all fine", ESXLUN{NAA: "naa.1", DeviceMs: p(2), KernelMs: p(0.1)}, ""},
		{"another LUN of the host only", ESXLUN{NAA: "naa.9", DeviceMs: p(40)}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := esxHopOf("esx01", []string{"naa.1"}, []ESXLUN{tc.lun})
			got := ""
			find := func(k, label string, states ...string) (*DiagItem, *Check) {
				if h == nil {
					return nil, nil
				}
				for i := range h.Items {
					for j := range h.Items[i].Checks {
						c := &h.Items[i].Checks[j]
						if len(c.Label) >= len(label) && c.Label[:len(label)] == label && c.State == states[0] {
							return &h.Items[i], c
						}
					}
				}
				return nil, nil
			}
			set := func(key, code, title, detail string, next ...string) {
				if got == "" {
					got = code
				}
			}
			esxVerdict(find, set, p(30))
			if got != tc.want {
				t.Errorf("verdict %q, want %q", got, tc.want)
			}
		})
	}
}

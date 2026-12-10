package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestFilterReclaim(t *testing.T) {
	gb := func(n int64) *int64 { v := n << 30; return &v }
	items := []topology.ReclaimItem{
		{Kind: "lun", Name: "00A1", Where: "000120000002", SizeBytes: 100 << 30, AllocBytes: gb(10), Safe: true},
		{Kind: "datastore", Name: "DS-07", Where: "vc01", SizeBytes: 50 << 30, Detail: "no VMs"},
		{Kind: "lun", Name: "00B2", Where: "000120000001", SizeBytes: 30 << 30},
		{Kind: "pv", Name: "pvc-1", Where: "ocp-a", SizeBytes: 5 << 30, Safe: true, Array: "000120000001"},
		{Kind: "datastore", Name: "DS-09", Where: "vc02", SizeBytes: 40 << 30, Array: "000120000002"},
	}
	names := func(rows []topology.ReclaimItem) string {
		var s []string
		for _, r := range rows {
			s = append(s, r.Name)
		}
		return strings.Join(s, ",")
	}
	for _, tc := range []struct {
		name, kind, safe, text, where, sort string
		want                                string
		wheres                              string
	}{
		{"all, own order", "", "", "", "", "", "00A1,DS-07,00B2,pvc-1,DS-09", "map[000120000001:2 000120000002:2 ocp-a:1 vc01:1 vc02:1]"},
		{"where keeps the other counts", "", "", "", "vc01", "", "DS-07", "map[000120000001:2 000120000002:2 ocp-a:1 vc01:1 vc02:1]"},
		{"a datastore under the array that holds it", "", "", "", "000120000002", "", "00A1,DS-09", ""},
		{"a PV under the array that holds it", "", "", "", "000120000001", "", "00B2,pvc-1", ""},
		{"kind and safe", "lun", "1", "", "", "", "00A1", "map[000120000002:1]"},
		{"check only", "", "0", "", "", "", "DS-07,00B2,DS-09", ""},
		{"text in detail", "", "", "NO VMS", "", "", "DS-07", ""},
		{"by name", "", "", "", "", "name", "00A1,00B2,DS-07,DS-09,pvc-1", ""},
		{"largest first: allocated, then rows with none by provisioned", "", "", "", "", "-size", "00A1,DS-07,DS-09,00B2,pvc-1", ""},
		{"smallest first: rows with no allocated still last", "", "", "", "", "size", "00A1,pvc-1,00B2,DS-09,DS-07", ""},
		{"by where, descending", "", "", "", "", "-where", "DS-09,DS-07,pvc-1,00A1,00B2", ""},
	} {
		rows, wheres := filterReclaim(items, tc.kind, tc.safe, tc.text, tc.where, tc.sort)
		if got := names(rows); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
		if tc.wheres != "" && fmt.Sprint(wheres) != tc.wheres {
			t.Errorf("%s: wheres %v, want %s", tc.name, wheres, tc.wheres)
		}
	}
}

func TestReclaimAtSite(t *testing.T) {
	names := map[string]string{"vc01": "maof", "000120000001": "maof", "vc02": "fn", "pflex-09": "fn"}
	items := []topology.ReclaimItem{
		{Kind: "datastore", Name: "ds1", Where: "vc01"},
		{Kind: "datastore", Name: "ds2", Where: "vc02", Array: "000120000001"}, // vCenter at fn, space on a maof array: its vCenter decides
		{Kind: "powerflex", Name: "v1", Where: "pflex-09"},
		{Kind: "lun", Name: "u1", Where: "unknown-where"},
		{Kind: "lun", Name: "u2", Where: "", Array: "000120000001"},
	}
	for _, tc := range []struct {
		site string
		want []string
	}{
		{"maof", []string{"ds1", "u1", "u2"}},
		{"fn", []string{"ds2", "v1", "u1"}},
		{"none", []string{"u1"}},
	} {
		var got []string
		for _, it := range reclaimAtSite(items, tc.site, names) {
			got = append(got, it.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("site %s: got %v, want %v", tc.site, got, tc.want)
		}
	}
}

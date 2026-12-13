package api

import (
	"testing"
	"time"
)

func TestNaTopRiser(t *testing.T) {
	const mb = 1 << 20
	ls := naLoadsOf(
		map[string]float64{
			"c/s/v1/own\x00n1":   9000, // the VM's own LUN: never the culprit
			"c/s/v1/sib\x00n1":   6000, // same volume, rose x3
			"c/s/v2/other\x00n1": 6300, // other volume, rose 4300: a near tie, the sibling (4000 x1.1) wins
			"c/s/v3/flat\x00n1":  9000, // busy but always so
		},
		map[string]float64{"c/s/v1/own\x00n1": 1000, "c/s/v1/sib\x00n1": 2000, "c/s/v2/other\x00n1": 2000, "c/s/v3/flat\x00n1": 8000},
		nil, nil,
		map[string]float64{"c/s/v2/other\x00n1": 650 * mb, "c/s/v1/sib\x00n1": 40 * mb},
		map[string]float64{"c/s/v2/other\x00n1": 2 * mb, "c/s/v1/sib\x00n1": 1 * mb},
	)
	own := map[string]bool{"c/s/v1/own": true}
	ownVol := map[string]bool{"c/s/v1": true}
	for _, tc := range []struct {
		what, want string
		same       bool
	}{
		{"IOPS", "sib", true},          // 4000 rise x1.1 beats 4500
		{"write MB/s", "other", false}, // the big writer, not the IOPS riser
		{"read IOPS", "", false},       // no read series: no culprit
	} {
		got := naTopRiser(ls, own, ownVol, tc.what)
		if tc.want == "" {
			if got != nil {
				t.Errorf("%s: got %s, want none", tc.what, got.lun)
			}
			continue
		}
		if got == nil || got.lun != tc.want || got.sameVolume != tc.same {
			t.Errorf("%s: got %+v, want %s (same volume %v)", tc.what, got, tc.want, tc.same)
		}
	}
	// A small rise (under naCulIOPS) is no culprit, even at x3.
	small := naLoadsOf(map[string]float64{"c/s/v/l\x00n": 900}, map[string]float64{"c/s/v/l\x00n": 300}, nil, nil, nil, nil)
	if got := naTopRiser(small, nil, nil, "IOPS"); got != nil {
		t.Errorf("small rise named %s", got.lun)
	}
}

func TestNaDiskTops(t *testing.T) {
	got := naDiskTops(map[string]float64{
		"c/aggr1\x001.1.9\x00rg1": 93,
		"c/aggr1\x001.1.1\x00rg0": 20,
		"c/aggr1\x001.1.2\x00rg0": 32,
		"c/aggr2\x002.0.1\x00rg0": 10,
		"c/aggr3\x00\x00rg0":      99, // no disk name: skipped
	})
	a := got["c/aggr1"]
	if a.disk != "1.1.9" || a.rg != "rg1" || a.busy != 93 || a.avg != 26 {
		t.Errorf("aggr1: %+v", a)
	}
	if b := got["c/aggr2"]; b.disk != "2.0.1" || b.avg != 0 {
		t.Errorf("aggr2 (one disk): %+v", b)
	}
	if _, ok := got["c/aggr3"]; ok {
		t.Error("aggr3 has no named disk and must be absent")
	}
}

func TestNaCulpritText(t *testing.T) {
	at := time.Date(2026, 12, 12, 20, 36, 0, 0, time.Local)
	for _, tc := range []struct {
		c         naCulprit
		text, who string
	}{
		{naCulprit{volume: "vol_g1", lun: "ds_na_13", what: "IOPS", now: 11300, norm: 1700, sameVolume: true, vm: "na-sql-181", rose: at},
			"LUN ds_na_13 (in the same volume vol_g1, VM na-sql-181) at 11k IOPS against 1.7k IOPS normally, since 20:36", "LUN ds_na_13 (VM na-sql-181)"},
		{naCulprit{volume: "vol_g1", lun: "ds_na_01", what: "write MB/s", now: 651, norm: 2},
			"LUN ds_na_01 (in volume vol_g1) at 651 MB/s written against 2 MB/s written normally", "LUN ds_na_01"},
	} {
		if got := tc.c.text(); got != tc.text {
			t.Errorf("text:\n got %q\nwant %q", got, tc.text)
		}
		if got := tc.c.who(); got != tc.who {
			t.Errorf("who: got %q want %q", got, tc.who)
		}
	}
	var nilC *naCulprit
	if nilC.text() != "" {
		t.Error("nil culprit has text")
	}
}

package api

import (
	"strings"
	"testing"
)

func TestRankDrainers(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name   string
		rows   []DrainRank
		likely string
		note   bool
	}{
		{"slow vHBA, not the heaviest talker", []DrainRank{
			{Host: "esx-heavy", WWPN: "a", MBps: f(900), ECTMs: f(1.2), Outstanding: f(6), AbortsPerMin: f(0)},
			{Host: "esx-norm1", WWPN: "b", MBps: f(120), ECTMs: f(1.0), Outstanding: f(1), AbortsPerMin: f(0)},
			{Host: "esx-norm2", WWPN: "c", MBps: f(80), ECTMs: f(1.1), Outstanding: f(1), AbortsPerMin: f(0)},
			{Host: "esx-slow", WWPN: "d", HBA: "vmhba3", MBps: f(4), ECTMs: f(38), Outstanding: f(22), AbortsPerMin: f(2)},
		}, "esx-slow", false},
		{"all alike", []DrainRank{
			{Host: "x", WWPN: "a", MBps: f(100), ECTMs: f(1), Outstanding: f(1)},
			{Host: "y", WWPN: "b", MBps: f(110), ECTMs: f(1.1), Outstanding: f(1)},
		}, "", false},
		{"no analytics rows", []DrainRank{{Host: "x", WWPN: "a"}}, "", true},
	}
	for _, c := range cases {
		out := &FIDrain{}
		rankDrainers(out, c.rows)
		got := ""
		if out.Likely != nil {
			got = out.Likely.Host
		}
		if got != c.likely || (out.Note != "") != c.note || out.Text == "" {
			t.Errorf("%s: likely %q note %q text %q", c.name, got, out.Note, out.Text)
		}
		if c.likely != "" && !strings.Contains(out.Text, "vHBA vmhba3") {
			t.Errorf("%s: text %q", c.name, out.Text)
		}
	}
}

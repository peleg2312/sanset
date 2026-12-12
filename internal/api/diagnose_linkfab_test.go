package api

import (
	"strings"
	"testing"
)

func TestLinkResetCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n     linkNums
		state string
		note  string
	}{
		{"quiet", linkNums{resets: 0}, "ok", ""},
		{"one", linkNums{resets: 1, member: "fc1/5"}, "warn", "once"},
		{"six on a member", linkNums{resets: 6, member: "fc1/5"}, "bad", "(member fc1/5)"},
		{"with credit loss", linkNums{resets: 6, loss: 3, member: "port-channel12"}, "warn", "credit-loss recoveries"},
	} {
		c := linkResetCheck(tc.n, "port-channel12", "FI-A ucs-03")
		if c.State != tc.state || !strings.Contains(c.Note, tc.note) {
			t.Errorf("%s: %s %q", tc.name, c.State, c.Note)
		}
	}
}

func TestFECCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n     linkNums
		state string
	}{
		{"steady", linkNums{fecOK: 900, fecNorm: 800, hasNorm: true}, "ok"},
		{"busy but usual", linkNums{fecOK: 5000, fecNorm: 4000, hasNorm: true}, "ok"},
		{"10x", linkNums{fecOK: 25000, fecNorm: 1000, hasNorm: true}, "bad"},
		{"5x", linkNums{fecOK: 5000, fecNorm: 1000, hasNorm: true}, "warn"},
		{"under the floor", linkNums{fecOK: 900, fecNorm: 10, hasNorm: true}, "ok"},
		{"no history", linkNums{fecOK: 25000}, "ok"},
		{"uncorrected", linkNums{fecOK: 10, fecBad: 2, fecNorm: 10, hasNorm: true}, "bad"},
	} {
		if c := fecCheck(tc.n, "fc4/3", ""); c.State != tc.state {
			t.Errorf("%s: %s %q", tc.name, c.State, c.Note)
		}
	}
}

func TestDIRLCheck(t *testing.T) {
	c := dirlCheck(linkNums{dirl: 40, dirlNow: true}, "port-channel12", "FI-A ucs-03", true)
	if c.State != "bad" || !strings.Contains(c.Note, "every host on FI-A ucs-03") || !strings.Contains(c.Note, "40 %") {
		t.Errorf("limited: %s %q", c.State, c.Note)
	}
	if c := dirlCheck(linkNums{dirl: 100}, "fc1/1", "", false); c.State != "ok" {
		t.Errorf("100 %%: %s", c.State)
	}
	if c := dirlCheck(linkNums{dirl: 60}, "fc1/1", "", true); !strings.Contains(c.Note, "lifted since") {
		t.Errorf("earlier: %q", c.Note)
	}
}

func TestFabLinkVerdict(t *testing.T) {
	pc := func(checks ...Check) DiagItem {
		return DiagItem{Name: "mds-a1 port-channel12", Sub: "to the host (FI uplink)", Checks: checks}
	}
	for _, tc := range []struct {
		name string
		hops []DiagHop
		want string
		in   string
	}{
		{"dirl", []DiagHop{{Key: "host-port", Items: []DiagItem{pc(dirlCheck(linkNums{dirl: 40, dirlNow: true}, "port-channel12", "FI-A ucs-03", true))}}},
			"fab-dirl-active", "mds-a1 is rate-limiting port-channel12 (FI-A ucs-03) to 40 %"},
		{"fec", []DiagHop{{Key: "array-port", Items: []DiagItem{{Name: "mds-b1 fc2/9", Sub: "to the array port", Checks: []Check{fecCheck(linkNums{fecOK: 40000, fecNorm: 400, hasNorm: true}, "fc2/9", "array port 2D:8")}}}}},
			"fab-fec-degrading", "Link mds-b1 fc2/9 (array port 2D:8) is degrading: FEC corrects 100x more blocks than usual"},
		{"fec with crc", []DiagHop{{Key: "array-port", Items: []DiagItem{{Name: "mds-b1 fc2/9", Checks: []Check{
			fecCheck(linkNums{fecOK: 40000, fecNorm: 400, hasNorm: true}, "fc2/9", "array port 2D:8"), {Label: "CRC errors", State: "bad"}}}}}}, "", ""},
		{"reset", []DiagHop{{Key: "host-port", Items: []DiagItem{pc(linkResetCheck(linkNums{resets: 6, member: "fc1/5"}, "port-channel12", "FI-A ucs-03"))}}},
			"fab-link-reset", "mds-a1 port-channel12 (FI-A ucs-03) re-initialised 6 times"},
		{"reset from credit loss", []DiagHop{{Key: "host-port", Items: []DiagItem{pc(linkResetCheck(linkNums{resets: 6, loss: 2}, "port-channel12", ""))}}}, "", ""},
	} {
		find := func(k, label string, states ...string) (*DiagItem, *Check) {
			for i := range tc.hops {
				if tc.hops[i].Key != k {
					continue
				}
				for j := range tc.hops[i].Items {
					it := &tc.hops[i].Items[j]
					for x := range it.Checks {
						if strings.HasPrefix(it.Checks[x].Label, label) && in(it.Checks[x].State, states...) {
							return it, &it.Checks[x]
						}
					}
				}
			}
			return nil, nil
		}
		var got []string
		title := ""
		set := func(key, code, ti, detail string, next ...string) {
			got = append(got, code)
			title = ti
			if ti == "" || detail == "" || len(next) == 0 || whereOf(code) == "" || candLabels[code] == nil {
				t.Errorf("%s: incomplete %q %q %v", code, ti, detail, next)
			}
		}
		fabLinkVerdict(&Diagnosis{}, false, find, set)
		if len(got) > 0 {
			t.Fatalf("%s: not slow: %v", tc.name, got)
		}
		fabLinkVerdict(&Diagnosis{}, true, find, set)
		if strings.Join(got, ",") != tc.want || !strings.Contains(title, tc.in) {
			t.Errorf("%s: %v %q", tc.name, got, title)
		}
	}
	if depOf("fab-credit-loss", "fab-link-reset") == "" || depOf("fab-slow-drain-host", "fab-dirl-active") == "" || depOf("fab-link-reset", "fab-path-aborts") == "" {
		t.Error("caseDeps")
	}
}

package kuparashit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// export builds a small export with n hosts and n VMs.
func export(vc string, n int) string {
	var esx, vms []string
	for i := range n {
		esx = append(esx, fmt.Sprintf(`"esx%d":{"pwwns":"2000002535aa%04d","luns":["naa.6000097000012000000153303030%04d"]}`, i, i, i))
		vms = append(vms, fmt.Sprintf(`"vm%d":{"hostname":"esx%d","naas":"not found"}`, i, i))
	}
	return fmt.Sprintf(`{"vc":%q,"esx":{%s},"vms":{%s},"ds":{}}`, vc, strings.Join(esx, ","), strings.Join(vms, ","))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoaderKeepsLastGood(t *testing.T) {
	full := export("vc-a", 10)
	tests := []struct {
		name      string
		next      string // second content of vc-a.json
		later     time.Duration
		wantHosts int
		wantProb  string
	}{
		{"truncated file keeps last good", full[:len(full)/2], 0, 10, "did not parse"},
		{"empty file keeps last good", "", 0, 10, "did not parse"},
		{"zero hosts keeps last good", export("vc-a", 0), 0, 10, "shrank"},
		{"60% fewer keeps last good", export("vc-a", 4), 0, 10, "shrank"},
		{"shrink lasting ShrinkHold is believed", export("vc-a", 4), ShrinkHold, 4, ""},
		{"small drop is normal", export("vc-a", 8), 0, 8, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Unix(1e9, 0)
			l := &Loader{now: func() time.Time { return now }}
			write(t, dir, "vc-a.json", full)
			write(t, dir, "vc-b.json", export("vc-b", 3))
			if ex, err := l.Load(dir); err != nil || len(ex) != 2 {
				t.Fatalf("first load: %v %d", err, len(ex))
			}
			write(t, dir, "vc-a.json", tc.next)
			ex, err := l.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.later > 0 {
				now = now.Add(tc.later)
				if ex, err = l.Load(dir); err != nil {
					t.Fatal(err)
				}
			}
			if len(ex) != 2 || ex[0].VC != "vc-a" || ex[1].VC != "vc-b" {
				t.Fatalf("exports: %d", len(ex))
			}
			if got := len(ex[0].ESX); got != tc.wantHosts {
				t.Errorf("hosts %d, want %d", got, tc.wantHosts)
			}
			p := strings.Join(ex[0].Problems, "; ")
			if tc.wantProb != "" && !strings.Contains(p, tc.wantProb) || tc.wantProb == "" && p != "" {
				t.Errorf("problems %q, want %q", p, tc.wantProb)
			}
		})
	}
}

func TestLoaderBadFileWithoutHistory(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "vc-a.json", `{"vc":"vc-a","esx":{"h1":`)
	write(t, dir, "vc-b.json", export("vc-b", 2))
	ex, err := (&Loader{}).Load(dir)
	if err != nil {
		t.Fatalf("one bad file must not fail the load: %v", err)
	}
	// vc-a comes back as an empty Unread export, so the topology knows it is missing.
	if len(ex) != 2 || ex[0].VC != "vc-a" || !ex[0].Unread || ex[1].VC != "vc-b" || ex[1].Unread {
		t.Fatalf("got %d exports", len(ex))
	}
}

func TestHostListsTolerant(t *testing.T) {
	for _, tc := range []struct {
		in          string
		pwwns, luns int
	}{
		{`{"pwwns":"2000002535aa0002","luns":"naa.60000970000120000001533030303031"}`, 1, 1},
		{`{"pwwns":["2000002535aa0002","2000002535aa0003"],"luns":[]}`, 2, 0},
		{`{"pwwns":null,"luns":"not found"}`, 0, 0},
		{`{}`, 0, 0},
	} {
		e, err := Parse([]byte(`{"vc":"v","esx":{"h":`+tc.in+`}}`), "v")
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		h := e.ESX["h"]
		if len(h.PWWNs) != tc.pwwns || len(h.LUNs) != tc.luns {
			t.Errorf("%s: pwwns %v luns %v", tc.in, h.PWWNs, h.LUNs)
		}
	}
}

func TestDuplicateNames(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want map[string]int
	}{
		{`{"vms":{"a":{},"b":{},"a":{"hostname":"x"}},"esx":{"h":{"pwwns":["1"]}}}`, map[string]int{"vms": 1}},
		{`{"esx":{"h":{},"h":{},"h":{}},"ds":{"d":{},"d":{}},"vms":{}}`, map[string]int{"esx": 1, "ds": 1}},
		{`{"vc":"x","other":{"a":1,"a":2},"vms":{"a":{"naas":["x","y"]}}}`, map[string]int{}},
		{`{"vms":{"a":{},"a":`, map[string]int{"vms": 1}}, // truncated: no crash, what was read counts
		{`[]`, map[string]int{}},
	} {
		got := duplicateKeys([]byte(tc.in))
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v", tc.in, got)
		}
		for k, n := range tc.want {
			if len(got[k]) != n {
				t.Errorf("%s: %s %v", tc.in, k, got[k])
			}
		}
	}
	e, err := Parse([]byte(`{"vc":"v","vms":{"a":{},"a":{"hostname":"h2"}}}`), "v")
	if err != nil || len(e.Problems) != 1 || e.VMs["a"].Hostname != "h2" {
		t.Fatalf("parse with duplicate: %v %v %+v", err, e.Problems, e.VMs)
	}
}

// A file broken since start: no good copy in memory. With KeepDir the copy
// from an earlier run is used; without one the vCenter comes back Unread.
func TestLoaderKeepDirAndUnread(t *testing.T) {
	dir, keep := t.TempDir(), t.TempDir()
	full := export("vc-a", 5)
	write(t, dir, "vc-a.json", full)
	first := &Loader{KeepDir: keep}
	if ex, err := first.Load(dir); err != nil || len(ex) != 1 || ex[0].Unread {
		t.Fatalf("first: %v %+v", err, ex)
	}
	write(t, dir, "vc-a.json", full[:len(full)/3])

	restarted := &Loader{KeepDir: keep} // new process, same keep folder
	ex, err := restarted.Load(dir)
	if err != nil || len(ex) != 1 || ex[0].Unread || len(ex[0].ESX) != 5 {
		t.Fatalf("kept copy not used: %v %+v", err, ex)
	}

	bare := &Loader{} // no keep folder: unread stub
	ex, err = bare.Load(dir)
	if err != nil || len(ex) != 1 || !ex[0].Unread || ex[0].VC != "vc-a" || len(ex[0].ESX) != 0 {
		t.Fatalf("want unread stub: %v %+v", err, ex)
	}
}

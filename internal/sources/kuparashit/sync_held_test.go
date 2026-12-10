package kuparashit

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// estateN is estate with n VMs per vCenter (vm download), skipping the
// vCenters in noVM from the vm download only.
func estateN(n map[string]int, noVM ...string) map[string]string {
	var esx, vm, ds []string
	for _, vc := range slices.Sorted(maps.Keys(n)) {
		esx = append(esx, fmt.Sprintf(`%q:{"esx-%s":{"cluster":"c","pwwns":["20:00:00:25:b5:00:00:01"]}}`, vc, vc))
		ds = append(ds, fmt.Sprintf(`%q:{"ds-%s":{"naa":"naa.6000097000012000000153303030aaaa","size":"1TB"}}`, vc, vc))
		skip := false
		for _, x := range noVM {
			skip = skip || x == vc
		}
		if skip {
			continue
		}
		var items []string
		for i := range n[vc] {
			items = append(items, fmt.Sprintf(`"vm%d-%s":{"hostname":"esx-%s","datastore":"ds-%s"}`, i, vc, vc, vc))
		}
		vm = append(vm, fmt.Sprintf(`%q:{%s}`, vc, strings.Join(items, ",")))
	}
	j := func(p []string) string { return "{" + strings.Join(p, ",") + "}" }
	return map[string]string{KindESX: j(esx), KindVM: j(vm), KindDS: j(ds)}
}

func vmsInFile(t *testing.T, dir, vc string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, FileName(vc)))
	if err != nil {
		t.Fatal(err)
	}
	e, err := Parse(b, vc)
	if err != nil {
		t.Fatal(err)
	}
	return len(e.VMs)
}

// A vCenter missing from one download (vm) but present in the others, or a
// vCenter whose VMs drop sharply in one download, must not empty that
// vCenter's file: its last VMs are kept (and said so) until the thin answer
// repeats ConfirmReads times; also across a collector restart.
func TestSyncHoldsThinVCenterSection(t *testing.T) {
	full := map[string]int{"vc-1": 10, "vc-2": 10, "vc-3": 10, "vc-4": 10}
	thin := map[string]int{"vc-1": 10, "vc-2": 10, "vc-3": 10, "vc-4": 2}
	small := map[string]int{"vc-1": 10, "vc-2": 10, "vc-3": 10, "vc-4": 8}
	type step struct {
		api     map[string]string
		restart bool
		want    int    // VMs in vc-4's file after the step
		held    string // in res.Held, "" for none
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"vCenter missing from the vm download keeps its VMs", []step{
			{api: estateN(full), want: 10},
			{api: estateN(full, "vc-4"), want: 10, held: "vc-4 vm"},
			{api: estateN(full, "vc-4"), want: 10, held: "vc-4 vm"},
			{api: estateN(full, "vc-4"), want: 0}, // third in a row: believed
		}},
		{"sharp drop in one vCenter keeps its VMs", []step{
			{api: estateN(full), want: 10},
			{api: estateN(thin), want: 10, held: "vc-4 vm"},
			{api: estateN(full), want: 10},
		}},
		{"small drop is normal", []step{
			{api: estateN(full), want: 10},
			{api: estateN(small), want: 8},
		}},
		{"after a restart the files on disk are the last good", []step{
			{api: estateN(full), want: 10},
			{api: estateN(full, "vc-4"), restart: true, want: 10, held: "vc-4 vm"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := &Syncer{Dir: dir, Instance: "t"}
			for i, st := range tc.steps {
				if st.restart {
					s = &Syncer{Dir: dir, Instance: "t"}
				}
				res, err := s.Sync(context.Background(), fakeAPI(st.api, ""), nil)
				if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if got := vmsInFile(t, dir, "vc-4"); got != st.want {
					t.Errorf("step %d: vc-4 has %d VMs, want %d", i, got, st.want)
				}
				if got := strings.Join(res.Held, ","); got != st.held {
					t.Errorf("step %d: held %q, want %q", i, got, st.held)
				}
				if got := vmsInFile(t, dir, "vc-1"); got != 10 {
					t.Errorf("step %d: vc-1 has %d VMs", i, got)
				}
			}
		})
	}
}

// The topology job loads the folder every 30 s: a problem that lasts (a
// bad item, a broken file) is logged and counted once, and again only after
// it went away and came back.
func TestLoaderSaysProblemsOnce(t *testing.T) {
	var got []string
	old := problemFn
	problemFn = func(_, _, kind, _ string) { got = append(got, kind) }
	defer func() { problemFn = old }()
	dir := t.TempDir()
	l := &Loader{}
	write(t, dir, "vc-a.json", `{"vc":"vc-a","esx":{"h1":{"pwwns":"x"},"h2":"not an object"},"vms":{},"ds":{}}`)
	for range 3 {
		if _, err := l.Load(dir); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 1 {
		t.Fatalf("problems said %v, want once", got)
	}
	write(t, dir, "vc-a.json", `{"vc":"vc-a","esx":{"h1":{"pwwns":"x"}},"vms":{},"ds":{}}`)
	l.Load(dir)
	write(t, dir, "vc-a.json", `{"vc":"vc-a","esx":{"h1":{"pwwns":"x"},"h2":"not an object"},"vms":{},"ds":{}}`)
	l.Load(dir)
	l.Load(dir)
	if len(got) != 2 {
		t.Errorf("problems said %v, want twice (gone, then back)", got)
	}
}

// A datastore size with no unit is bytes, unless it is too small to be a
// datastore's bytes: then GB (PowerCLI CapacityGB) or MB, said as a problem.
func TestPlainSizeUnits(t *testing.T) {
	tests := []struct {
		raw  string
		want int64
		unit string
	}{
		{`1814305505280`, 1814305505280, ""},
		{`"1814305505280"`, 1814305505280, ""},
		{`1689.75`, int64(1689.75 * (1 << 30)), "GB"},
		{`"2048"`, 2048 << 30, "GB"},
		{`1730560`, 1730560 << 20, "MB"},
		{`"1.65TB"`, 1814194185830, ""},
		{`0`, 0, ""},
	}
	for _, tc := range tests {
		e, err := Parse([]byte(`{"vc":"v","esx":{},"vms":{},"ds":{"d1":{"naa":"naa.60000970000120000001533030300001","size":`+tc.raw+`}}}`), "v")
		if err != nil {
			t.Fatal(err)
		}
		d := e.DS["d1"]
		if int64(d.Size) != tc.want || d.SizeUnit != tc.unit {
			t.Errorf("%s: size %d unit %q, want %d %q", tc.raw, d.Size, d.SizeUnit, tc.want, tc.unit)
		}
		if tc.unit != "" && !strings.Contains(strings.Join(e.Problems, ";"), "read as "+tc.unit) {
			t.Errorf("%s: not said: %v", tc.raw, e.Problems)
		}
	}
}

// Python's json.dumps writes NaN and Infinity bare. They are read as null
// (inside strings they stay), in a download and in a folder file, and said.
func TestNaNInfinity(t *testing.T) {
	body := `{"vc01":{"ds1":{"naa":"naa.60000970000120000001533030300001","size":NaN,"cluster":"NaN-cl"},"ds2":{"naa":"naa.60000970000120000001533030300002","size":-Infinity,"x":[Infinity,-1]}}}`
	d, err := ParseDownload(KindDS, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 2 || !strings.Contains(strings.Join(d.Problems, ";"), "3 bare NaN/Infinity") {
		t.Errorf("count %d problems %v", d.Count(), d.Problems)
	}
	if !strings.Contains(string(d.Items["vc01"]["ds1"]), `"NaN-cl"`) {
		t.Errorf("string changed: %s", d.Items["vc01"]["ds1"])
	}
	e, err := Parse([]byte(`{"vc":"v","esx":{},"vms":{},"ds":{"d":{"naa":"naa.60000970000120000001533030300001","size":NaN}}}`), "v")
	if err != nil || len(e.DS) != 1 || !strings.Contains(strings.Join(e.Problems, ";"), "NaN") {
		t.Errorf("file: %v %+v", err, e)
	}
}

// WWPN forms a host's pwwns may take beyond the usual ones.
func TestWWPNPairsAndSpaces(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{`"20000025b500a001:20000025b500a011"`, "20:00:00:25:b5:00:a0:11"},                                       // wwnn:wwpn
		{`"20:00:00:25:b5:00:a0:01 20:00:00:25:b5:00:a0:11"`, "20:00:00:25:b5:00:a0:01 20:00:00:25:b5:00:a0:11"}, // two, space
		{`"20000025b500a001\n20000025b500a011"`, "20:00:00:25:b5:00:a0:01 20:00:00:25:b5:00:a0:11"},
		{`"20 00 00 25 b5 00 a0 01"`, "20:00:00:25:b5:00:a0:01"},
		{`"WWPN: 20:00:00:25:B5:00:A0:01"`, "20:00:00:25:b5:00:a0:01"},
	}
	for _, tc := range tests {
		e, err := Parse([]byte(`{"vc":"v","esx":{"h":{"pwwns":`+tc.in+`}},"vms":{},"ds":{}}`), "v")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(e.ESX["h"].PWWNs, "|"); got != strings.ReplaceAll(tc.want, " ", "|") {
			t.Errorf("%s: %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A VM name twice in one vCenter's map of a download is said, not lost silently.
func TestDownloadDuplicateNames(t *testing.T) {
	d, err := ParseDownload(KindVM, strings.NewReader(`{"vc01":{"a":{"hostname":"h1"},"a":{"hostname":"h2"},"b":{"hostname":"h1"}},"vc02":{"a":{"hostname":"h9"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 3 || !strings.Contains(strings.Join(d.Problems, ";"), "1 duplicate vm names") {
		t.Errorf("count %d, problems %v", d.Count(), d.Problems)
	}
}

// The datastore list failing (500 on that one endpoint, every cycle) must not
// freeze hosts and VMs: they are written, the last datastores stay in the
// files, however many cycles in a row ds fails. With no files yet there is
// nothing to hold and the first sync still fails.
func TestSyncKeepsLastDatastoresWhenDSFails(t *testing.T) {
	dir := t.TempDir()
	s := &Syncer{Dir: dir, Instance: "t"}
	ctx := context.Background()
	if _, err := s.Sync(ctx, fakeAPI(estateN(map[string]int{"vc-1": 3}), KindDS), nil); err == nil {
		t.Fatal("first sync with no ds and no files must fail")
	}
	if _, err := s.Sync(ctx, fakeAPI(estateN(map[string]int{"vc-1": 3}), ""), nil); err != nil {
		t.Fatal(err)
	}
	for i := range 5 { // more than ConfirmReads
		res, err := s.Sync(ctx, fakeAPI(estateN(map[string]int{"vc-1": 4 + i}), KindDS), nil)
		if err != nil {
			t.Fatalf("cycle %d: ds failing failed the source: %v", i, err)
		}
		if got := vmsInFile(t, dir, "vc-1"); got != 4+i {
			t.Errorf("cycle %d: %d VMs, want %d (VMs must keep updating)", i, got, 4+i)
		}
		b, _ := os.ReadFile(filepath.Join(dir, FileName("vc-1")))
		e, err := Parse(b, "vc-1")
		if err != nil || len(e.DS) != 1 {
			t.Fatalf("cycle %d: datastores %d (%v), want the 1 last good", i, len(e.DS), err)
		}
		if res.Counts[KindDS]["vc-1"] != 1 {
			t.Errorf("cycle %d: ds count %v", i, res.Counts[KindDS])
		}
	}
	// ds back: believed again.
	if _, err := s.Sync(ctx, fakeAPI(estateN(map[string]int{"vc-1": 9}), ""), nil); err != nil {
		t.Fatal(err)
	}
}

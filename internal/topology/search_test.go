package topology

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// What people paste into search: IDs as other tools print them, words inside
// names, FTS syntax, junk. Nothing errors, and the IDs find their object.
func TestSearchInputs(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ex {
		if e.VC == "vc-a" {
			e.VMs["prd-sql-001"] = kuparashit.VM{Hostname: "esx-a1", Datastore: "DS-01"}
			e.VMs["שרת-דואר"] = kuparashit.VM{Hostname: "esx-a1", Datastore: "DS-01"}
		}
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	for _, tc := range []struct{ q, kind, name string }{
		{"20-00-00-25-B5-AA-00-01", "host", "esx-a1"}, // Windows / Brocade dashes
		{"20-00-00-25-b5-aa-0", "host", "esx-a1"},     // half typed
		{"0x20000025b5aa0001", "host", "esx-a1"},      // 0x
		{"20.00.00.25.b5.aa.00.01", "host", "esx-a1"}, // dots
		{"20:00:00:25:B5:AA:00:01", "host", "esx-a1"},
		{"360000970000120000001533030303031", "lun", "naa.60000970000120000001533030303031"}, // Linux multipath WWID
		{"NAA.60000970000120000001533030303031", "lun", "naa.60000970000120000001533030303031"},
		{"60000970000120000001533030303031", "lun", "naa.60000970000120000001533030303031"},
		{"sql", "vm", "prd-sql-001"}, // a word inside the name
		{"001", "vm", "prd-sql-001"},
		{"דואר", "vm", "שרת-דואר"}, // Hebrew, second word
		{"שרת", "vm", "שרת-דואר"},
		{`"db01"`, "vm", "db01"}, // quoted
		{"(db01)", "vm", "db01"},
		{"esx-a1 esx-a1 esx-a1", "host", "esx-a1"}, // repeats count once
		{"DS-01", "datastore", "DS-01"},
	} {
		hits, err := s.Search(ctx, tc.q, 20)
		if err != nil {
			t.Fatalf("%q: %v", tc.q, err)
		}
		ok := false
		for _, h := range hits {
			ok = ok || h.Kind == tc.kind && h.Name == tc.name
		}
		if !ok {
			t.Errorf("%q: no %s %q in %+v", tc.q, tc.kind, tc.name, hits)
		}
	}
	// A part inside a name is found too ("01" in prd-sql-001).
	if hits, _ := s.Search(ctx, "01", 20); !func() bool {
		for _, h := range hits {
			if h.Name == "prd-sql-001" {
				return true
			}
		}
		return false
	}() {
		t.Errorf(`"01" does not find prd-sql-001`)
	}
	// A name with dashes that looks like hex stays a name.
	if f := termForms("db-01"); len(f) != 1 {
		t.Errorf("termForms(db-01) = %v", f)
	}

	// FTS5 and SQL syntax, very long and empty input: no error.
	long := strings.Repeat("a", 5000)
	many := strings.Repeat("v ", 500)
	for _, q := range []string{`"`, `'`, `*`, `-`, `:`, `^`, `(`, `)`, `a OR b`, `NEAR(a b)`, `name:x`, `extra : x`, `AND`, `NOT`, `a"b`,
		`\`, `%`, `_`, `{x}`, `[x]`, `+`, `'; DROP TABLE vms; --`, long, many, "", "   ", "\x00", "ש" + long, "db01*", "-db01", "db01:"} {
		t0 := time.Now()
		if _, err := s.Search(ctx, q, 20); err != nil {
			t.Errorf("%.30q: %v", q, err)
		}
		if d := time.Since(t0); d > 500*time.Millisecond {
			t.Errorf("%.30q took %v", q, d)
		}
	}
	if n := len(searchTerms(many)); n != 1 {
		t.Errorf("500 repeated terms -> %d terms", n)
	}
	if n := len(searchTerms("a b c d e f g h i j k")); n != searchMaxTerms {
		t.Errorf("11 terms -> %d", n)
	}
	if q := searchTerms(strings.Repeat("ש", 200)); len(q) != 1 || len(q[0]) > searchMaxBytes || !strings.HasPrefix(strings.Repeat("ש", 200), q[0]) {
		t.Errorf("cut Hebrew: %q", q)
	}

	// A datastore hit opens its LUN's page (the VMs on it), not an unfiltered VM list.
	hits, _ := s.Search(ctx, "DS-01", 20)
	for _, h := range hits {
		if h.Kind == "datastore" && h.Page != "/luns/naa.60000970000120000001533030303031" {
			t.Errorf("datastore hit page %q", h.Page)
		}
	}
}

// A name typed in full comes first even when hundreds of longer names start
// with it, and the same name in every vCenter is listed with its vCenter.
func TestSearchWholeNameFirst(t *testing.T) {
	var ex []*kuparashit.Export
	for v := 1; v <= 3; v++ {
		e := &kuparashit.Export{VC: fmt.Sprintf("vc%d", v), ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}
		e.VMs["web1"] = kuparashit.VM{}
		for i := 0; i < 400; i++ {
			e.VMs[fmt.Sprintf("web1%03d", i)] = kuparashit.VM{}
		}
		ex = append(ex, e)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{"web1", "WEB1"} {
		hits, err := s.Search(context.Background(), q, 12)
		if err != nil || len(hits) != 12 {
			t.Fatalf("%s: %d hits, %v", q, len(hits), err)
		}
		vcs := map[string]bool{}
		for _, h := range hits[:3] {
			if h.Name != "web1" {
				t.Errorf("%s: %+v before a whole-name hit", q, h)
			}
			vcs[h.Where] = true
		}
		if len(vcs) != 3 {
			t.Errorf("%s: whole-name hits do not name their 3 vCenters: %+v", q, hits[:3])
		}
	}
}

// The short serial the UI shows for a PowerMax ("…0001", as people type it) finds the
// array first, before devices whose id starts the same way.
func TestSearchArrayBySerialTail(t *testing.T) {
	s := estateWithEverything(t)
	hits, err := s.Search(context.Background(), "0001", 12)
	if err != nil || len(hits) == 0 || hits[0].Kind != "array" || hits[0].Name != "000120000001" {
		t.Errorf("0001: %+v %v", hits, err)
	}
}

func TestSerialTails(t *testing.T) {
	for in, want := range map[string]string{
		"000120000020": "0020 020 120000020",
		"ntap-01":      "",
		"1234":         "",
	} {
		if got := serialTails(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// What a storage admin pastes lands on the right object as the FIRST hit, so
// Enter opens it: a NAA start without "naa.", a WWPN in any spelling (the
// owner before the switch port), "switch:port", "array device".
func TestSearchFirstHit(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	for _, tc := range []struct{ q, kind, name string }{
		{"600a098038304b7330303135", "lun", naLUN}, // NAA start, no "naa."
		{"600A098038304B733030313530303030", "lun", naLUN},
		{esxHBA, "host", "esx-a1"},
		{"2000-0025-b5aa-0001", "host", "esx-a1"}, // groups of four
		{"2000.0025.B5AA.0001", "host", "esx-a1"},
		{"20000025B5AA0001", "host", "esx-a1"},
		{pmTarget, "feport", "FA-2D:4"}, // the array port, not the switch port it logs in on
		{"5000097300 0f0a00", "", ""},   // two words: no error, whatever matches
		{"mds-a01:fc11/45", "port", "mds-a01 fc11/45"},
		{"mds-a01/fc11/45", "port", "mds-a01 fc11/45"},
		{"000120000001 0093C", "device", "0093C"},
		{"pflex-07", "array", "pflex-07"},
	} {
		hits, err := s.Search(ctx, tc.q, 12)
		if err != nil {
			t.Fatalf("%q: %v", tc.q, err)
		}
		if tc.kind == "" {
			continue
		}
		if len(hits) == 0 || hits[0].Kind != tc.kind || hits[0].Name != tc.name {
			t.Errorf("%q: first hit %+v, want %s %s", tc.q, hits, tc.kind, tc.name)
		}
	}
	// A system is listed once, even when its gateway has its name.
	hits, _ := s.Search(ctx, "pflex-07", 12)
	n := 0
	for _, h := range hits {
		if h.Kind == "array" && h.Name == "pflex-07" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("pflex-07 listed %d times: %+v", n, hits)
	}
	// The Hosts list filter takes a WWPN too.
	for _, q := range []string{esxHBA, "20000025B5AA0001", "20-00-00-25-b5-aa-00-01", "esx-a1"} {
		rows, total, err := s.ListHostsFilter(ctx, HostFilter{Q: q}, Page{Limit: 10})
		if err != nil || total != 1 || len(rows) != 1 || rows[0].Name != "esx-a1" {
			t.Errorf("hosts q=%q: %d %+v %v", q, total, rows, err)
		}
	}
}

func TestColonWWPN(t *testing.T) {
	for in, want := range map[string]string{
		"20000025B5AA0001":        "20:00:00:25:b5:aa:00:01",
		"0x20000025b5aa0001":      "20:00:00:25:b5:aa:00:01",
		"20-00-00-25-b5":          "20:00:00:25:b5",
		"20000025b":               "20:00:00:25:b",
		"esx-a1":                  "",
		"0093C":                   "",
		"20:00:00:25:b5:aa:00:01": "20:00:00:25:b5:aa:00:01",
	} {
		if got := colonWWPN(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// A name is found by any part of it, the start of a word first; the list
// name filters work the same way.
func TestSearchAnywhereInName(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	waitSearchIndex(t, s)
	for _, tc := range []struct{ q, kind, name string }{
		{"5330303031", "", ""},                // anywhere: may match nothing in this fixture, must not fail
		{"b733030313530303030", "lun", naLUN}, // the tail of an NAA
		{"B7330303135", "lun", naLUN},         // any case
		{"PowerMax 000120000001", "array", "000120000001"},
		{"powermax 0001", "array", "000120000001"},
		{"0001", "array", "000120000001"},
		{"sx-a", "host", "esx-a1"}, // inside a name
	} {
		hits, err := s.Search(ctx, tc.q, 12)
		if err != nil {
			t.Fatalf("%q: %v", tc.q, err)
		}
		if tc.kind == "" {
			continue
		}
		found := false
		for _, h := range hits {
			found = found || h.Kind == tc.kind && h.Name == tc.name
		}
		if !found {
			t.Errorf("%q: %+v, want %s %s", tc.q, hits, tc.kind, tc.name)
		}
	}
	// Prefix hits stay ahead of the names that only hold the text.
	hits, err := s.Search(ctx, "esx", 50)
	if err != nil || len(hits) == 0 || !strings.HasPrefix(hits[0].Name, "esx") {
		t.Errorf("esx: %+v %v", hits, err)
	}
	// The label alone is still a word to match; a limit is kept.
	if hits, err := s.Search(ctx, "x", 3); err != nil || len(hits) > 3 {
		t.Errorf("x: %d hits %v", len(hits), err)
	}
	// dropSystemLabel.
	for in, want := range map[string]string{
		"PowerMax 0001": "0001", "netapp ntap": "ntap", "PowerFlex pflex-07": "pflex-07",
		"powermax": "powermax", "powermax x y": "x y", "db 0001": "db 0001",
	} {
		if got := strings.Join(dropSystemLabel(searchTerms(in)), " "); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestListNameFiltersAnywhere(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	all, n, err := s.ListVMs(ctx, VMFilter{}, Page{Limit: 200})
	if err != nil || n == 0 {
		t.Fatalf("vms: %d %v", n, err)
	}
	name := all[0].Name
	if len(name) < 3 {
		t.Skip("name too short")
	}
	for _, q := range []string{name[1:], strings.ToUpper(name[1:]), name[len(name)-2:]} {
		rows, _, err := s.ListVMs(ctx, VMFilter{Q: q}, Page{Limit: 200})
		found := false
		for _, r := range rows {
			if !strings.Contains(strings.ToLower(r.Name), strings.ToLower(q)) {
				t.Errorf("vm q=%q returned %q", q, r.Name)
			}
			found = found || r.Name == name
		}
		if err != nil || !found {
			t.Errorf("vm q=%q: %v found=%v", q, err, found)
		}
	}
	hosts, _, err := s.ListHostsFilter(ctx, HostFilter{Q: "sx-A"}, Page{Limit: 50})
	if err != nil || len(hosts) == 0 {
		t.Errorf("host q=sx-A: %d %v", len(hosts), err)
	}
	if rows, _, err := s.ListVMs(ctx, VMFilter{Q: "100%_"}, Page{Limit: 50}); err != nil || len(rows) != 0 {
		t.Errorf("wildcards are text: %d %v", len(rows), err)
	}
}

// waitSearchIndex waits for the background name index that Open starts.
func waitSearchIndex(t *testing.T, s *Snapshot) {
	t.Helper()
	for i := 0; s.searchWarm.Load(); i++ {
		if i > 1000 {
			t.Fatal("search index not built in 10 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Right after Open the index is still being built: a search answers at once
// with the word-start hits instead of waiting for it.
func TestSearchDoesNotWaitForIndex(t *testing.T) {
	s := estateWithEverything(t)
	s.searchWarm.Store(true)
	hits, err := s.containsHits(context.Background(), []string{"0001"}, nil, 5)
	if err != nil || len(hits) != 0 {
		t.Fatalf("while warming: %v %v", hits, err)
	}
	s.searchWarm.Store(false)
	if hits, _ := s.containsHits(context.Background(), []string{"0001"}, nil, 5); len(hits) == 0 {
		t.Fatal("after warming: no hits")
	}
}

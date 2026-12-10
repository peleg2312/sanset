package kuparashit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestParseDownloadShapes(t *testing.T) {
	esxA := `{"vc-1":{"esx1":{"pwwns":["2000002535aa0001"],"luns":"naa.1","cluster":"c1"},"esx2":{"cluster":"c1"}},"vc-2":{"esx3":{"fi":"ucs-01"}}}`
	esxSec := `{"vc-1":{"vc":"vc-1","esx":{"esx1":{"cluster":"c1"},"esx2":{}}},"vc-2":{"esx":{"esx3":{}}}}`
	esxVCRows := `{"vc-1":[{"name":"esx1","cluster":"c1"},{"name":"esx2"}],"vc-2":[{"hostname":"esx3"}]}`
	esxB := `[{"vcenter":"vc-1","name":"esx1","cluster":"c1"},{"vc":"vc-1","hostname":"esx2"},{"vCenter":"vc-2","esx":"esx3"}]`
	esxC := `{"esx1":{"vc":"vc-1","cluster":"c1"},"esx2":{"vc_name":"vc-1"},"esx3":{"vcenter":"vc-2","pwwns":[]}}`
	vmB := `[{"vc":"vc-1","name":"vm1","hostname":"esx1","datastore":"ds1","naas":"not found"},{"vc":"vc-2","vm":"vm2","hostname":"esx3"}]`
	tests := []struct {
		name, kind, body string
		shape, wrapper   string
		count            int
		vcs              string
		problem          string
		err              string
	}{
		{"a by vcenter", KindESX, esxA, ShapeByVC, "", 3, "vc-1 vc-2", "", ""},
		{"a with sections", KindESX, esxSec, ShapeByVC, "", 3, "vc-1 vc-2", "", ""},
		{"a with row lists", KindESX, esxVCRows, ShapeByVC, "", 3, "vc-1 vc-2", "", ""},
		{"b rows", KindESX, esxB, ShapeRows, "", 3, "vc-1 vc-2", "", ""},
		{"b vm rows: hostname is not the name", KindVM, vmB, ShapeRows, "", 2, "vc-1 vc-2", "", ""},
		{"c by name", KindESX, esxC, ShapeByName, "", 3, "vc-1 vc-2", "", ""},
		{"d data wrapper", KindESX, `{"data":` + esxB + `,"count":3}`, ShapeRows, "data", 3, "vc-1 vc-2", "", ""},
		{"d items wrapper of a", KindESX, `{"items":` + esxA + `}`, ShapeByVC, "items", 3, "vc-1 vc-2", "", ""},
		{"d nested results", KindDS, `{"results":{"data":[{"vc":"v","name":"d1","naa":"x"}]}}`, ShapeRows, "data", 1, "v", "", ""},
		{"rows without vc left out", KindDS, `[{"vc":"v","name":"d1"},{"name":"d2"}]`, ShapeRows, "", 1, "v", "without a vCenter", ""},
		{"duplicate", KindDS, `[{"vc":"v","name":"d1"},{"vc":"v","name":"d1"}]`, ShapeRows, "", 1, "v", "duplicate", ""},
		{"empty array", KindESX, `[]`, "", "", 0, "", "", "unknown shape or empty"},
		{"empty body", KindESX, ``, "", "", 0, "", "", "empty"},
		{"unknown shape names keys", KindESX, `{"status":"ok","total":5}`, "", "", 0, "", "", "top-level keys seen: [status total]"},
		{"rows without any vc", KindESX, `[{"name":"e1"}]`, "", "", 0, "", "", "none names its vCenter"},
		{"not json", KindESX, `<html>`, "", "", 0, "", "", "HTML or XML page"},
		{"truncated", KindESX, esxB[:40], "", "", 0, "", "", "EOF"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, err := ParseDownload(tc.kind, strings.NewReader(tc.body))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if d.Shape != tc.shape || d.Wrapper != tc.wrapper || d.Count() != tc.count || strings.Join(d.VCs(), " ") != tc.vcs {
				t.Errorf("shape %q wrapper %q count %d vcs %v", d.Shape, d.Wrapper, d.Count(), d.VCs())
			}
			if tc.problem != "" && !strings.Contains(strings.Join(d.Problems, ";"), tc.problem) {
				t.Errorf("problems %v, want %q", d.Problems, tc.problem)
			}
		})
	}
}

// TestSplitParses: the files written from any shape read back with Parse
// like the export files, fields normalised.
func TestSplitParses(t *testing.T) {
	dl := map[string]*Download{}
	for kind, body := range map[string]string{
		KindESX: `[{"vc":"vc-1","name":"esx1","pwwns":"2000002535AA0001","luns":["60000970000120000001533030303031"],"cluster":"c1","fi":"ucs-01"}]`,
		KindVM:  `{"vc-1":{"vm1":{"hostname":"esx1","datastore":"ds1","naas":["60000970000120000001533030303032"]}}}`,
		KindDS:  `{"ds1":{"vc":"vc-1","naa":"60000970000120000001533030303033","size":"1073741824","cluster":"dsc"}}`,
	} {
		d, err := ParseDownload(kind, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		dl[kind] = d
	}
	docs := Split(dl)
	e, err := Parse(docs["vc-1"], "x")
	if err != nil {
		t.Fatal(err)
	}
	h, v, d := e.ESX["esx1"], e.VMs["vm1"], e.DS["ds1"]
	if e.VC != "vc-1" || h.PWWNs[0] != "20:00:00:25:35:aa:00:01" || h.LUNs[0] != pfx+"31" || h.FI != "ucs-01" || h.VC != "vc-1" {
		t.Errorf("host %+v", h)
	}
	if v.Hostname != "esx1" || v.NAAs[0] != pfx+"32" || d.NAA != pfx+"33" || d.Size != 1<<30 || d.Cluster != "dsc" {
		t.Errorf("vm %+v ds %+v", v, d)
	}
}

// fakeAPI serves downloads from bodies; fail names a kind that errors.
func fakeAPI(bodies map[string]string, fail string) Fetch {
	return func(_ context.Context, kind string) (*Download, error) {
		if kind == fail {
			return nil, errors.New("503 Service Unavailable")
		}
		return ParseDownload(kind, strings.NewReader(bodies[kind]))
	}
}

func estate(vcs ...string) map[string]string {
	var esx, vm, ds []string
	for _, vc := range vcs {
		esx = append(esx, fmt.Sprintf(`%q:{"esx-%s":{"cluster":"c"}}`, vc, vc))
		vm = append(vm, fmt.Sprintf(`%q:{"vm-%s":{"hostname":"esx-%s"}}`, vc, vc, vc))
		ds = append(ds, fmt.Sprintf(`%q:{"ds-%s":{"naa":"naa.1"}}`, vc, vc))
	}
	j := func(p []string) string { return "{" + strings.Join(p, ",") + "}" }
	return map[string]string{KindESX: j(esx), KindVM: j(vm), KindDS: j(ds)}
}

func dirFiles(t *testing.T, dir string) string {
	m, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var n []string
	for _, f := range m {
		n = append(n, strings.TrimSuffix(filepath.Base(f), ".json"))
	}
	return strings.Join(n, " ")
}

func TestSyncGuards(t *testing.T) {
	type step struct {
		api     map[string]string
		fail    string
		wantErr string
		files   string
		changed bool
	}
	four := estate("vc-1", "vc-2", "vc-3", "vc-4")
	tests := []struct {
		name  string
		steps []step
	}{
		{"first fetch writes one file per vCenter", []step{{api: four, files: "vc-1 vc-2 vc-3 vc-4", changed: true}}},
		{"same answer writes nothing", []step{{api: four, files: "vc-1 vc-2 vc-3 vc-4", changed: true}, {api: four, files: "vc-1 vc-2 vc-3 vc-4"}}},
		{"one download fails: nothing written", []step{{api: four, fail: KindVM, wantErr: "vm download", files: ""}}},
		{"failure after a good fetch keeps the files", []step{{api: four, changed: true, files: "vc-1 vc-2 vc-3 vc-4"}, {api: four, fail: KindVM, wantErr: "vm download", files: "vc-1 vc-2 vc-3 vc-4"}}},
		{"ds failing after a good fetch keeps the files and does not fail", []step{{api: four, changed: true, files: "vc-1 vc-2 vc-3 vc-4"}, {api: four, fail: KindDS, files: "vc-1 vc-2 vc-3 vc-4"}}},
		{"empty download: nothing written", []step{{api: map[string]string{KindESX: four[KindESX], KindVM: `[]`, KindDS: four[KindDS]}, wantErr: "empty", files: ""}}},
		{"one vCenter missing kept until 3 fetches", []step{
			{api: four, changed: true, files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1", "vc-2", "vc-3"), files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1", "vc-2", "vc-3"), files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1", "vc-2", "vc-3"), changed: true, files: "vc-1 vc-2 vc-3"},
		}},
		{"missing vCenter back resets the count", []step{
			{api: four, changed: true, files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1", "vc-2", "vc-3"), files: "vc-1 vc-2 vc-3 vc-4"},
			{api: four, files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1", "vc-2", "vc-3"), files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1", "vc-2", "vc-3"), files: "vc-1 vc-2 vc-3 vc-4"},
		}},
		{"vCenter set shrank sharply: nothing written until it repeats", []step{
			{api: four, changed: true, files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1"), wantErr: "nothing written", files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1"), wantErr: "nothing written", files: "vc-1 vc-2 vc-3 vc-4"},
			{api: estate("vc-1"), files: "vc-1 vc-2 vc-3 vc-4"}, // believed; the others age out
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := &Syncer{Dir: dir, Instance: "t"}
			for i, st := range tc.steps {
				res, err := s.Sync(context.Background(), fakeAPI(st.api, st.fail), nil)
				if st.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), st.wantErr) {
						t.Fatalf("step %d: err %v, want %q", i, err, st.wantErr)
					}
				} else if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if got := dirFiles(t, dir); got != st.files {
					t.Errorf("step %d: files %q, want %q", i, got, st.files)
				}
				if res.Changed() != st.changed {
					t.Errorf("step %d: changed %v", i, res.Changed())
				}
			}
			// Every written file is one the Loader reads.
			ex, err := (&Loader{}).Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range ex {
				if e.Unread || len(e.ESX) != 1 {
					t.Errorf("%s: unread %v hosts %d", e.VC, e.Unread, len(e.ESX))
				}
			}
		})
	}
}

func TestWriteFileAtomicLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.json")
	if err := WriteFileAtomic(p, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("%d entries", len(ents))
	}
}

// A collector killed mid-write leaves ".<vc>.json.tmp*" behind; the next
// process sweeps them on its first sync, and never a real export.
func TestSyncSweepsKilledWrites(t *testing.T) {
	dir := t.TempDir()
	left := []string{".vc-1.json.tmp123", ".vc-2.json.tmp9"}
	for _, f := range append(left, "keep.txt") {
		os.WriteFile(filepath.Join(dir, f), []byte("half"), 0o644)
	}
	past := time.Now().Add(-2 * time.Hour) // leftovers of a dead process; a young one may be another pod's write
	for _, f := range left {
		os.Chtimes(filepath.Join(dir, f), past, past)
	}
	s := &Syncer{Dir: dir, Instance: "t"}
	if _, err := s.Sync(context.Background(), fakeAPI(estate("vc-1", "vc-2"), ""), nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range left {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s still there", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Error("swept a file that is not ours")
	}
	if got := dirFiles(t, dir); got != "vc-1 vc-2" {
		t.Errorf("exports %q", got)
	}
}

// TestWindowsText: exports from Windows tools carry a BOM (UTF-8) or are
// UTF-16; Hebrew VM names must come through unchanged.
func TestWindowsText(t *testing.T) {
	body := `[{"vc":"vc-1","name":"שרת-דואר 01","hostname":"esx1"}]`
	utf16le := func(s string, be bool) []byte {
		out := []byte{0xFF, 0xFE}
		if be {
			out = []byte{0xFE, 0xFF}
		}
		for _, r := range utf16.Encode([]rune(s)) {
			if be {
				out = append(out, byte(r>>8), byte(r))
			} else {
				out = append(out, byte(r), byte(r>>8))
			}
		}
		return out
	}
	for name, b := range map[string][]byte{
		"plain":     []byte(body),
		"utf-8 bom": append([]byte{0xEF, 0xBB, 0xBF}, body...),
		"utf-16le":  utf16le(body, false),
		"utf-16be":  utf16le(body, true),
	} {
		t.Run(name, func(t *testing.T) {
			d, err := ParseDownload(KindVM, bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := d.Items["vc-1"]["שרת-דואר 01"]; !ok {
				t.Errorf("items %v", d.Items)
			}
		})
	}
	file := `{"vc":"vc-1","vms":{"שרת":{"hostname":"esx1"}}}`
	for name, b := range map[string][]byte{
		"utf-8 bom": append([]byte{0xEF, 0xBB, 0xBF}, file...),
		"utf-16le":  utf16le(file, false),
	} {
		e, err := Parse(b, "x")
		if err != nil || e.VC != "vc-1" || e.VMs["שרת"].Hostname != "esx1" {
			t.Errorf("file %s: %v %+v", name, err, e)
		}
	}
}

// TestPagingNoticed: an answer that is one page of many is never taken
// for the whole download.
func TestPagingNoticed(t *testing.T) {
	tests := []struct {
		name, body, next, why string
	}{
		{"no paging", `{"data":[{"vc":"v","name":"a"}],"count":1}`, "", ""},
		{"total reached", `{"data":[{"vc":"v","name":"a"},{"vc":"v","name":"b"}],"total":2}`, "", ""},
		{"total not reached", `{"data":[{"vc":"v","name":"a"}],"total":36180}`, "", "1 of the 36180"},
		{"next link", `{"data":[{"vc":"v","name":"a"}],"next":"/vm?page=2"}`, "/vm?page=2", ""},
		{"odata", `{"value":[{"vc":"v","name":"a"}],"@odata.nextLink":"https://k/vm?$skip=1"}`, "https://k/vm?$skip=1", ""},
		{"links object", `{"links":{"next":{"href":"vm?page=2"}},"items":[{"vc":"v","name":"a"}]}`, "vm?page=2", ""},
		{"meta pages", `{"meta":{"page":1,"total_pages":"4"},"data":[{"vc":"v","name":"a"}]}`, "", "4 pages"},
		{"cursor", `{"data":[{"vc":"v","name":"a"}],"nextPageToken":"abc"}`, "", "pages"},
		{"null next", `{"data":[{"vc":"v","name":"a"}],"next":null,"total":"1"}`, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, err := ParseDownload(KindVM, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if d.Next != tc.next {
				t.Errorf("next %q, want %q", d.Next, tc.next)
			}
			why := d.Incomplete(1)
			if tc.next == "" && (tc.why == "") != (why == "") || tc.why != "" && !strings.Contains(why, tc.why) {
				t.Errorf("incomplete %q, want %q", why, tc.why)
			}
			if d.VCs()[0] != "v" || len(d.VCs()) != 1 {
				t.Errorf("paging keys read as vCenters: %v", d.VCs())
			}
		})
	}
}

// TestSplitVCCase: a vCenter spelled with other case in another download
// is the same vCenter (its VMs must meet their hosts in one file).
func TestSplitVCCase(t *testing.T) {
	esx, _ := ParseDownload(KindESX, strings.NewReader(`[{"vc":"VC01.corp","name":"esx1"}]`))
	vm, _ := ParseDownload(KindVM, strings.NewReader(`[{"vc":"vc01.corp","name":"vm1","hostname":"esx1"},{"vc":"vc01.corp ","name":"vm2"}]`))
	ds, _ := ParseDownload(KindDS, strings.NewReader(`[{"vc":"Vc01.Corp","name":"ds1"}]`))
	docs := Split(map[string]*Download{KindESX: esx, KindVM: vm, KindDS: ds})
	if len(docs) != 1 {
		t.Fatalf("%d files: %v", len(docs), docs)
	}
	e, err := Parse(docs["VC01.corp"], "x")
	if err != nil || len(e.ESX) != 1 || len(e.VMs) != 2 || len(e.DS) != 1 {
		t.Errorf("%v %+v", err, e)
	}
}

func TestFileNameNeverShared(t *testing.T) {
	seen := map[string]string{}
	for _, vc := range []string{"vc01.corp.local", "vc 01", "vc_01", "מרכז-1", "מרכז-2", "צפון", "/", ".."} {
		n := FileName(vc)
		if o, ok := seen[n]; ok {
			t.Errorf("%q and %q share %s", vc, o, n)
		}
		seen[n] = vc
		if strings.ContainsAny(n, "/ ") || strings.HasPrefix(n, ".") {
			t.Errorf("%q -> unsafe %q", vc, n)
		}
	}
	if FileName("vc01.corp.local") != "vc01.corp.local.json" {
		t.Errorf("plain name changed: %s", FileName("vc01.corp.local"))
	}
}

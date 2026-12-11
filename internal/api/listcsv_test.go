package api

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Cells with commas, quotes, line breaks, Hebrew, formulas and zero-led
// serials come back from Excel's CSV reader as they were written.
func TestListCSVQuoting(t *testing.T) {
	cases := []struct {
		in   any
		want string // the cell as a CSV reader returns it
	}{
		{"plain", "plain"},
		{"a,b", "a,b"},
		{`say "hi"`, `say "hi"`},
		{"two\nlines", "two\nlines"},
		{"שרת-01", "שרת-01"},
		{"=SUM(A1)", "'=SUM(A1)"},
		{"-2.5", "-2.5"},
		{"@cmd", "'@cmd"},
		{"000197900412", `="000197900412"`},
		{int64(1099511627776), "1099511627776"},
		{1.5, "1.5"},
		{nil, ""},
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	for _, c := range cases {
		w.Write([]string{csvCell(c.in), "x"})
	}
	w.Flush()
	got, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		if got[i][0] != c.want || got[i][1] != "x" {
			t.Errorf("%q: got %q", c.in, got[i])
		}
	}
}

func TestListCSVFileName(t *testing.T) {
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.Local)
	for _, c := range []struct{ list, site, want string }{
		{"luns", "", "sanset-luns-2026-12-11.csv"},
		{"vms", "east", "sanset-vms-east-2026-12-11.csv"},
		{"zones", `a/b "c"`, "sanset-zones-a_b_c-2026-12-11.csv"},
	} {
		if got := csvFileName(c.list, c.site, at); got != c.want {
			t.Errorf("%q %q: %q", c.list, c.site, got)
		}
	}
}

// Arrays and pools are sorted in the browser: the CSV sorts the same way, empty values last both ways.
func TestListCSVSortEmptyLast(t *testing.T) {
	spec := csvLists["/api/arrays"]
	rows := []csvRow{
		{"Name": "a", "Platform": "powermax", "IOPS": json.Number("5")},
		{"Name": "b", "Platform": "powermax", "IOPS": nil},
		{"Name": "c", "Platform": "ontap", "IOPS": json.Number("9")},
	}
	names := func(rs []csvRow) string {
		var s []string
		for _, r := range rs {
			s = append(s, r["Name"].(string))
		}
		return strings.Join(s, "")
	}
	for _, c := range []struct{ q, want string }{
		{"sort=-iops", "cab"}, {"sort=iops", "acb"}, {"sort=-iops&platform=powermax", "ab"}, {"q=C", "c"}, {"", "abc"},
	} {
		q, _ := url.ParseQuery(c.q)
		in := append([]csvRow(nil), rows...)
		if got := names(csvFilterSort(spec, q, in)); got != c.want {
			t.Errorf("%s: %s, want %s", c.q, got, c.want)
		}
	}
}

func getCSV(t *testing.T, h http.Handler, path string) (int, [][]string, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != 200 {
		return rec.Code, nil, rec.Header()
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, "\ufeff") {
		t.Fatalf("%s: no BOM", path)
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\ufeff")))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return rec.Code, recs, rec.Header()
}

// Each list's CSV has as many rows as its API says match the same filters,
// on the demo estate (paged lists over several internal pages).
func TestListCSVCountsDemo(t *testing.T) {
	_, h := aiDemo(t)
	type tc struct {
		path  string
		count func(m map[string]any) int // matches in the JSON answer
	}
	total := func(m map[string]any) int { n, _ := m["Total"].(float64); return int(n) }
	lenOf := func(key, plat string) func(m map[string]any) int {
		return func(m map[string]any) int {
			n := 0
			l, _ := m[key].([]any)
			for _, e := range l {
				if plat == "" || e.(map[string]any)["Platform"] == plat {
					n++
				}
			}
			return n
		}
	}
	cases := []tc{
		{"/api/vms", total},
		{"/api/vms?sort=-name&q=1", total},
		{"/api/vms?problems=1", total},
		{"/api/hosts", total},
		{"/api/hosts?paths=problem&sort=paths", total},
		{"/api/luns", total},
		{"/api/luns?kind=datastore&sort=-size", total},
		{"/api/arrays", lenOf("Arrays", "")},
		{"/api/arrays?platform=powermax&sort=-iops", lenOf("Arrays", "powermax")},
		{"/api/capacity", lenOf("Pools", "")},
		{"/api/capacity?platform=ontap", lenOf("Pools", "ontap")},
		{"/api/capacity/find?kind=pool", total},
		{"/api/fabric/zones", total},
		{"/api/fabric/devices", total},
		{"/api/fabric/devices?notzoned=1", total},
	}
	for _, c := range cases {
		u, _ := url.Parse(c.path)
		q := u.Query()
		jq := url.Values{}
		for k, v := range q {
			jq[k] = v
		}
		if k := u.Path; k == "/api/arrays" || k == "/api/capacity" {
			jq.Del("platform") // filtered in the browser: count from the whole answer
			jq.Del("q")
		} else {
			jq.Set("limit", "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", u.Path+"?"+jq.Encode(), nil))
		if rec.Code != 200 {
			t.Fatalf("%s: JSON %d %s", c.path, rec.Code, rec.Body.String())
		}
		var m map[string]any
		json.Unmarshal(rec.Body.Bytes(), &m)
		want := c.count(m)
		q.Set("format", "csv")
		code, recs, hd := getCSV(t, h, u.Path+"?"+q.Encode())
		if code != 200 {
			t.Fatalf("%s: CSV %d", c.path, code)
		}
		if got := len(recs) - 1; got != want {
			t.Errorf("%s: CSV %d rows, API %d", c.path, got, want)
		}
		if hd.Get("X-SANset-Rows") != strconv.Itoa(want) {
			t.Errorf("%s: X-SANset-Rows %s, want %d", c.path, hd.Get("X-SANset-Rows"), want)
		}
		if cd := hd.Get("Content-Disposition"); !strings.Contains(cd, "sanset-"+csvLists[u.Path].name+"-") {
			t.Errorf("%s: %s", c.path, cd)
		}
		t.Logf("%s: %d rows", c.path, want)
	}
	// The CSV keeps the page's order: the first rows are the JSON's first page.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/vms?sort=-name&limit=3", nil))
	var page struct{ Rows []struct{ VC, Name string } }
	json.Unmarshal(rec.Body.Bytes(), &page)
	_, recs, _ := getCSV(t, h, "/api/vms?sort=-name&format=csv")
	for i, r := range page.Rows {
		if recs[i+1][0] != r.VC || recs[i+1][1] != r.Name {
			t.Errorf("row %d: CSV %v, page %v", i, recs[i+1][:2], r)
		}
	}
	// A bad filter is an error answer, not an empty file.
	if code, _, _ := getCSV(t, h, "/api/vms?site=nowhere&format=csv"); code == 200 {
		t.Error("unknown site: 200")
	}
}

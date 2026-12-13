package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/xml"
	"io"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// sheetRows reads an .xlsx back with archive/zip and encoding/xml: every part
// well-formed, and per sheet its number of rows and the header row.
func sheetRows(t *testing.T, b []byte) (names []string, rows []int, heads [][]string, first [][]string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		body, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = body
		dec := xml.NewDecoder(bytes.NewReader(body))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", f.Name, err)
			}
		}
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	xml.Unmarshal(files["xl/workbook.xml"], &wb)
	for i, s := range wb.Sheets {
		var ws struct {
			Rows []struct {
				Cells []struct {
					V string `xml:"v"`
					S string `xml:"is>t"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		if err := xml.Unmarshal(files["xl/worksheets/sheet"+strconv.Itoa(i+1)+".xml"], &ws); err != nil {
			t.Fatal(err)
		}
		names = append(names, s.Name)
		rows = append(rows, len(ws.Rows)-1)
		cells := func(r int) []string {
			var out []string
			if r < len(ws.Rows) {
				for _, c := range ws.Rows[r].Cells {
					out = append(out, c.S+c.V)
				}
			}
			return out
		}
		heads = append(heads, cells(0))
		first = append(first, cells(1))
	}
	return
}

func TestEstateExport(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	dm := &demo.Metrics{E: e}
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: "http://metrics.demo", Direct: dm}}
	h := srv.Handler()

	t0 := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/export/estate.xlsx", nil))
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), ".xlsx") {
		t.Fatalf("xlsx: %d %s", rec.Code, rec.Body.String())
	}
	t.Logf("xlsx %d KB in %v", rec.Body.Len()/1024, time.Since(t0))
	if p := os.Getenv("SANSET_EXPORT_OUT"); p != "" { // manual check: python3 -c 'import openpyxl; ...'
		os.WriteFile(p, rec.Body.Bytes(), 0o644)
	}
	names, rows, heads, first := sheetRows(t, rec.Body.Bytes())
	want := []string{"VMs", "Hosts", "LUNs", "Storage groups", "Pools capacity", "Switch ports", "Performance profile", "About"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("sheets %v", names)
	}
	ctx := context.Background()
	ref, _ := snaps.Acquire()
	sum, _ := ref.Snap.Summary(ctx)
	ref.Release()
	if rows[0] != sum.VMs || rows[1] != sum.Hosts || rows[2] < sum.LUNs {
		t.Errorf("rows %v, summary VMs %d hosts %d LUNs %d", rows, sum.VMs, sum.Hosts, sum.LUNs)
	}
	for i, n := range rows[:7] {
		if n == 0 {
			t.Errorf("sheet %s empty", names[i])
		}
	}
	if heads[0][10] != "Write latency p95 ms (7 d)" || len(first[0]) < 11 {
		t.Errorf("VMs head %v first %v", heads[0], first[0])
	}
	if first[6][0] == "" || first[6][1] == "" {
		t.Errorf("profile %v", first[6])
	}

	// One sheet as CSV.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/export/estate/hosts.csv", nil))
	body := rec.Body.String()
	if !strings.HasPrefix(body, "\ufeffvCenter,Host,") || !strings.Contains(body, "\r\n") {
		t.Errorf("csv without BOM or CRLF: %.40q", body)
	}
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\ufeff"))).ReadAll()
	if rec.Code != 200 || err != nil || len(recs) != sum.Hosts+1 || recs[0][1] != "Host" {
		t.Errorf("csv %d %v %d", rec.Code, err, len(recs))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/export/estate/nope.csv", nil))
	if rec.Code != 404 {
		t.Errorf("unknown sheet: %d", rec.Code)
	}
}

func TestBuildProfiles(t *testing.T) {
	old := time.Local
	time.Local = time.UTC
	defer func() { time.Local = old }()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Unix()
	ops, bytes, reads, writes := map[int64]float64{}, map[int64]float64{}, map[int64]float64{}, map[int64]float64{}
	for h := int64(0); h < 48; h++ {
		v := 1000.0
		if h%24 == 14 {
			v = 5000 // busiest at 14:00 UTC
		}
		ts := base + h*3600
		ops[ts], bytes[ts], reads[ts], writes[ts] = v, v*32*1024, v*0.75, v*0.25
	}
	m := func(x map[int64]float64) map[string]map[int64]float64 { return map[string]map[int64]float64{"arr1": x} }
	ps := buildProfiles("PowerFlex", 1, m(ops), m(bytes), m(reads), m(writes))
	if len(ps) != 1 {
		t.Fatal(ps)
	}
	p := ps[0]
	if p.PeakHour != 14 || p.IOPSMax != 5000 || math.Abs(p.ReadPct-75) > 1e-9 || math.Abs(p.IOKB-32) > 1e-9 || p.Days != 2 {
		t.Errorf("%+v", p)
	}
	if math.Abs(p.IOPSAvg-(46*1000+2*5000)/48.0) > 1e-9 {
		t.Errorf("avg %v", p.IOPSAvg)
	}
}

func TestPoolExportRowNewPoolHasNoGrowth(t *testing.T) {
	d := 40.0
	for _, tc := range []struct {
		name       string
		p          Pool
		wantGrowth any
		wantDays   any
	}{
		{"new pool", Pool{Platform: "powermax", Array: "1", Name: "SRP_1", Used: 1 << 40, Total: 2 << 40, New: true}, nil, nil},
		{"flat pool", Pool{Platform: "powermax", Array: "1", Name: "SRP_1", Used: 1 << 40, Total: 2 << 40}, 0.0, nil},
		{"growing", Pool{Platform: "ontap", Array: "c", Name: "aggr1", Used: 1 << 40, Total: 2 << 40, GrowthPerDay: 10 << 30, DaysLeft: &d}, 10.0, 40.0},
	} {
		r := poolExportRow(tc.p)
		if len(r) != 9 || r[7] != tc.wantGrowth || r[8] != tc.wantDays {
			t.Errorf("%s: %v", tc.name, r)
		}
	}
}

// Names come from vCenter and the arrays as typed by people: a VM called
// "=cmd|' /C calc'!A0" or "-db01" must open in Excel as text.
func TestCSVCell(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{"=HYPERLINK(\"x\")", "'=HYPERLINK(\"x\")"},
		{"+1+2", "'+1+2"},
		{"-db01", "'-db01"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\t=cmd", "'\t=cmd"},
		{"\r=cmd", "'\r=cmd"},
		{"-2.5", "-2.5"},
		{"+3", "+3"},
		{"שרת-דואר", "שרת-דואר"},
		{"000197900412", `="000197900412"`},
		{"0A1F", "0A1F"},
		{"12345678901234567", `="12345678901234567"`},
		{"0", "0"},
		{"4096", "4096"},
		{"", ""},
		{nil, ""},
		{math.NaN(), ""},
		{math.Inf(1), ""},
		{math.Inf(-1), ""},
		{2.5, "2.5"},
		{int64(-3), "-3"},
	} {
		if got := csvCell(c.in); got != c.want {
			t.Errorf("csvCell(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A LUN or group size of 0 is a size the array did not report: blank in the
// sheet, not "0" (which sums as real). Allocated 0 is real (thin, unwritten).
func TestSizeGBUnknownIsBlank(t *testing.T) {
	for _, c := range []struct {
		in   any
		want any
	}{
		{int64(0), nil}, {float64(0), nil}, {nil, nil}, {int64(-1), nil},
		{int64(100 << 30), 100.0}, {float64(1 << 29), 0.5},
	} {
		if got := sizeGB(c.in); got != c.want {
			t.Errorf("sizeGB(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	if gb(int64(0)) != 0.0 {
		t.Error("allocated 0 must stay 0")
	}
}

// The peak hour is the site's clock hour, not UTC: the site reads Israel time.
func TestBuildProfilesPeakHourInSiteZone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Skip("no tzdata")
	}
	old := time.Local
	time.Local = loc
	defer func() { time.Local = old }()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Unix()
	ops := map[int64]float64{}
	for h := int64(0); h < 48; h++ {
		v := 1000.0
		if h%24 == 12 { // 12:00 UTC = 14:00 in Israel (UTC+2 in November)
			v = 5000
		}
		ops[base+h*3600] = v
	}
	m := map[string]map[int64]float64{"a": ops}
	ps := buildProfiles("PowerFlex", 1, m, m, m, m)
	if len(ps) != 1 || ps[0].PeakHour != 14 {
		t.Errorf("%+v", ps)
	}
}

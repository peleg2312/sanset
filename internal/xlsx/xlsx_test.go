package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

// readSheets is a minimal reader: every part must be well-formed XML; each
// worksheet comes back as rows of cell text (inline strings, numbers, bools).
func readSheets(t *testing.T, b []byte) (names []string, sheets [][][]string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = body
		dec := xml.NewDecoder(bytes.NewReader(body))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s: not well-formed: %v", f.Name, err)
			}
		}
	}
	for _, p := range []string{"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl/styles.xml"} {
		if files[p] == nil {
			t.Fatalf("missing part %s", p)
		}
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(files["xl/workbook.xml"], &wb); err != nil {
		t.Fatal(err)
	}
	for i, s := range wb.Sheets {
		names = append(names, s.Name)
		var ws struct {
			Rows []struct {
				R     int `xml:"r,attr"`
				Cells []struct {
					R string `xml:"r,attr"`
					T string `xml:"t,attr"`
					V string `xml:"v"`
					S string `xml:"is>t"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		body := files["xl/worksheets/sheet"+strconv.Itoa(i+1)+".xml"]
		if body == nil {
			t.Fatalf("sheet %d missing", i+1)
		}
		if err := xml.Unmarshal(body, &ws); err != nil {
			t.Fatal(err)
		}
		var rows [][]string
		for _, r := range ws.Rows {
			var row []string
			for _, c := range r.Cells {
				col := colIndex(strings.TrimRight(c.R, "0123456789"))
				for len(row) < col {
					row = append(row, "")
				}
				if c.T == "inlineStr" {
					row = append(row, c.S)
				} else {
					row = append(row, c.V)
				}
			}
			rows = append(rows, row)
		}
		sheets = append(sheets, rows)
	}
	return names, sheets
}

func colIndex(s string) int {
	n := 0
	for _, r := range s {
		n = n*26 + int(r-'A'+1)
	}
	return n - 1
}

func TestWorkbook(t *testing.T) {
	var buf2 bytes.Buffer
	w := NewWriter(&buf2)
	s, err := w.Sheet("VMs", []Col{{Name: "VM", Width: 30}, {Name: "Latency"}, {Name: "OK"}, {Name: "Note"}})
	if err != nil {
		t.Fatal(err)
	}
	w2 := NewWriter(io.Discard)
	if err := w2.Close(); err == nil {
		t.Error("a workbook with no sheet")
	}
	s.Row("db<01> & \"x\"", 1.5, true, "line\x01bad")
	s.Row("empty", nil, false, "")
	s.Row("nan", math.NaN(), nil, time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC))
	h, _ := w.Sheet("Hosts/with:bad*chars and a very long name", []Col{{Name: "Host"}})
	for i := 0; i < 30; i++ {
		h.Row(i)
	}
	if _, err := w.Sheet("vms", nil); err == nil {
		t.Error("same sheet name twice")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	names, sheets := readSheets(t, buf2.Bytes())
	if len(names) != 2 || names[0] != "VMs" || names[1] != "Hosts_with_bad_chars and a very" {
		t.Fatalf("names %q", names)
	}
	want := [][]string{{"VM", "Latency", "OK", "Note"}, {`db<01> & "x"`, "1.5", "1", "linebad"}, {"empty", "", "0"}, {"nan", "", "", "2026-12-08T01:00:00Z"}}
	for i, r := range want {
		if strings.Join(sheets[0][i], "|") != strings.Join(r, "|") {
			t.Errorf("row %d: %q, want %q", i, sheets[0][i], r)
		}
	}
	if len(sheets[1]) != 31 || sheets[1][30][0] != "29" {
		t.Errorf("sheet 2: %d rows", len(sheets[1]))
	}
	if !bytes.Contains(buf2.Bytes(), []byte("PK")) {
		t.Error("not a zip")
	}
}

func TestColName(t *testing.T) {
	for i, want := range map[int]string{0: "A", 25: "Z", 26: "AA", 27: "AB", 701: "ZZ", 702: "AAA"} {
		if got := colName(i); got != want {
			t.Errorf("colName(%d) = %s, want %s", i, got, want)
		}
	}
}

// 100k rows x 10 columns stream through in bounded memory and a few seconds.
func TestManyRows(t *testing.T) {
	if testing.Short() {
		t.Skip("large")
	}
	cols := make([]Col, 10)
	for i := range cols {
		cols[i] = Col{Name: "c" + colName(i)}
	}
	w := NewWriter(io.Discard)
	s, _ := w.Sheet("Big", cols)
	t0 := time.Now()
	for i := 0; i < 100_000; i++ {
		if err := s.Row("naa.60000970000197900412533030303141", i, 1.25, "vc-01/esx-r01-01.example.local", "SG_ORA_PROD", "fabric A", 3.5, 120.0, "x", "y"); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 10*time.Second {
		t.Errorf("100k rows took %v", d)
	}
}

// Every Go integer type is a number cell (a uint or int16 count used to fall
// through to text, which Excel left-aligns and cannot sum or sort as numbers).
func TestRowIntegerTypes(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	s, _ := w.Sheet("N", []Col{{Name: "n"}})
	s.Row(uint(7), uint8(8), uint16(9), uint32(10), uint64(11), int8(-1), int16(-2), int32(-3), int64(-4), 5)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	for _, f := range zr.File {
		if f.Name != "xl/worksheets/sheet1.xml" {
			continue
		}
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		if strings.Contains(string(b)[strings.Index(string(b), `<row r="2"`):], "inlineStr") {
			t.Errorf("an integer was written as text: %s", b)
		}
	}
}

// Package xlsx writes Office Open XML spreadsheets (.xlsx) with the
// standard library only: a zip of XML parts. Rows are streamed straight into
// the zip, one sheet after the other, with inline strings (no shared string
// table), so memory stays flat whatever the row count. Enough for an export:
// text and number cells, a bold frozen header row, column widths and an
// autofilter. Not a general spreadsheet library.
package xlsx

import (
	"archive/zip"
	"bufio"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxRows is Excel's row limit per sheet (header included).
const MaxRows = 1_048_576

// maxCell is Excel's limit of characters in one cell.
const maxCell = 32767

// Col is one column: its header and width in characters (0 = 14).
type Col struct {
	Name  string
	Width float64
}

// Writer writes one workbook.
type Writer struct {
	zw     *zip.Writer
	cur    *Sheet
	sheets []string
	filter []string // per sheet: autofilter range in $A$1:$K$9 form, "" = none
	err    error
	mod    time.Time
}

// NewWriter starts a workbook on w. Close it to finish the file.
func NewWriter(w io.Writer) *Writer {
	return &Writer{zw: zip.NewWriter(w), mod: time.Now()}
}

// Sheet is the sheet being written.
type Sheet struct {
	w    *Writer
	bw   *bufio.Writer
	cols int
	rows int
	buf  []byte
	full bool
}

// Sheet ends the current sheet and starts a new one. Names are cut to
// Excel's 31 characters and must be unique.
func (w *Writer) Sheet(name string, cols []Col) (*Sheet, error) {
	if w.err != nil {
		return nil, w.err
	}
	name = sheetName(name)
	for _, s := range w.sheets {
		if strings.EqualFold(s, name) {
			return nil, fmt.Errorf("xlsx: sheet %q twice", name)
		}
	}
	if err := w.endSheet(); err != nil {
		return nil, err
	}
	w.sheets = append(w.sheets, name)
	f, err := w.zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("xl/worksheets/sheet%d.xml", len(w.sheets)), Method: zip.Deflate, Modified: w.mod})
	if err != nil {
		w.err = err
		return nil, err
	}
	s := &Sheet{w: w, bw: bufio.NewWriterSize(f, 64<<10), cols: len(cols)}
	s.bw.WriteString(xml.Header + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	s.bw.WriteString(`<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
	s.bw.WriteString(`<sheetFormatPr defaultRowHeight="15"/><cols>`)
	for i, c := range cols {
		wd := c.Width
		if wd <= 0 {
			wd = 14
		}
		fmt.Fprintf(s.bw, `<col min="%d" max="%d" width="%g" customWidth="1"/>`, i+1, i+1, wd)
	}
	s.bw.WriteString(`</cols><sheetData>`)
	head := make([]any, len(cols))
	for i, c := range cols {
		head[i] = c.Name
	}
	w.cur = s
	if err := s.row(head, 1); err != nil {
		return nil, err
	}
	return s, nil
}

// Row writes one row. Values: string, numbers (int*, uint*, float*), bool,
// time.Time (written as RFC 3339 text), nil or NaN (empty). Past Excel's row
// limit rows are dropped and Full reports true.
func (s *Sheet) Row(vals ...any) error {
	if s.w.cur != s {
		return errors.New("xlsx: row on a finished sheet")
	}
	if s.rows >= MaxRows {
		s.full = true
		return nil
	}
	return s.row(vals, 0)
}

// Full reports whether rows were dropped at Excel's limit.
func (s *Sheet) Full() bool { return s.full }

// Rows is the number of rows written, header included.
func (s *Sheet) Rows() int { return s.rows }

func (s *Sheet) row(vals []any, style int) error {
	s.rows++
	b := s.buf[:0]
	b = append(b, `<row r="`...)
	b = strconv.AppendInt(b, int64(s.rows), 10)
	b = append(b, `">`...)
	for i, v := range vals {
		ref := colName(i) + strconv.Itoa(s.rows)
		st := ""
		if style > 0 {
			st = ` s="` + strconv.Itoa(style) + `"`
		}
		var num string
		isNum := true
		switch x := v.(type) {
		case nil:
			continue
		case string:
			isNum = false
			if x == "" {
				continue
			}
			b = append(b, `<c r="`...)
			b = append(b, ref...)
			b = append(b, `" t="inlineStr"`...)
			b = append(b, st...)
			b = append(b, `><is><t xml:space="preserve">`...)
			b = appendEscaped(b, x)
			b = append(b, `</t></is></c>`...)
		case float64:
			if math.IsNaN(x) || math.IsInf(x, 0) {
				continue
			}
			num = strconv.FormatFloat(x, 'f', -1, 64)
		case float32:
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				continue
			}
			num = strconv.FormatFloat(float64(x), 'f', -1, 32)
		case int:
			num = strconv.Itoa(x)
		case int64:
			num = strconv.FormatInt(x, 10)
		case int32:
			num = strconv.FormatInt(int64(x), 10)
		case int8:
			num = strconv.FormatInt(int64(x), 10)
		case int16:
			num = strconv.FormatInt(int64(x), 10)
		case uint64:
			num = strconv.FormatUint(x, 10)
		case uint:
			num = strconv.FormatUint(uint64(x), 10)
		case uint32:
			num = strconv.FormatUint(uint64(x), 10)
		case uint16:
			num = strconv.FormatUint(uint64(x), 10)
		case uint8:
			num = strconv.FormatUint(uint64(x), 10)
		case bool:
			isNum = false
			b = append(b, `<c r="`...)
			b = append(b, ref...)
			b = append(b, `" t="b"`...)
			b = append(b, st...)
			b = append(b, `><v>`...)
			if x {
				b = append(b, '1')
			} else {
				b = append(b, '0')
			}
			b = append(b, `</v></c>`...)
		case time.Time:
			isNum = false
			if x.IsZero() {
				continue
			}
			b = append(b, `<c r="`...)
			b = append(b, ref...)
			b = append(b, `" t="inlineStr"`...)
			b = append(b, st...)
			b = append(b, `><is><t>`...)
			b = append(b, x.UTC().Format(time.RFC3339)...)
			b = append(b, `</t></is></c>`...)
		default:
			isNum = false
			b = append(b, `<c r="`...)
			b = append(b, ref...)
			b = append(b, `" t="inlineStr"`...)
			b = append(b, st...)
			b = append(b, `><is><t xml:space="preserve">`...)
			b = appendEscaped(b, fmt.Sprint(x))
			b = append(b, `</t></is></c>`...)
		}
		if isNum {
			b = append(b, `<c r="`...)
			b = append(b, ref...)
			b = append(b, '"')
			b = append(b, st...)
			b = append(b, `><v>`...)
			b = append(b, num...)
			b = append(b, `</v></c>`...)
		}
	}
	b = append(b, `</row>`...)
	s.buf = b
	_, err := s.bw.Write(b)
	if err != nil {
		s.w.err = err
	}
	return err
}

// appendEscaped writes s as XML text: escapes markup, drops characters
// XML 1.0 forbids (control characters), cuts at Excel's cell limit.
func appendEscaped(b []byte, s string) []byte {
	n := 0
	for _, r := range s {
		if n >= maxCell {
			break
		}
		n++
		switch {
		case r == '<':
			b = append(b, "&lt;"...)
		case r == '>':
			b = append(b, "&gt;"...)
		case r == '&':
			b = append(b, "&amp;"...)
		case r == '"':
			b = append(b, "&quot;"...)
		case r == '\t' || r == '\n' || r == '\r':
			b = utf8.AppendRune(b, r)
		case r < 0x20 || r == 0xFFFE || r == 0xFFFF || r == utf8.RuneError:
			// not allowed in XML
		default:
			b = utf8.AppendRune(b, r)
		}
	}
	return b
}

// colName is the column letter(s): 0 -> A, 25 -> Z, 26 -> AA.
func colName(i int) string {
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('A'+(i-1)%26)) + s
	}
	return s
}

func sheetName(n string) string {
	n = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`[]:*?/\`, r) {
			return '_'
		}
		return r
	}, n)
	if utf8.RuneCountInString(n) > 31 {
		n = string([]rune(n)[:31])
	}
	if n == "" {
		n = "Sheet"
	}
	return n
}

func (w *Writer) endSheet() error {
	s := w.cur
	if s == nil {
		return nil
	}
	w.cur = nil
	s.bw.WriteString(`</sheetData>`)
	if s.cols > 0 && s.rows > 0 {
		fmt.Fprintf(s.bw, `<autoFilter ref="A1:%s%d"/>`, colName(s.cols-1), s.rows)
		w.filter = append(w.filter, fmt.Sprintf("$A$1:$%s$%d", colName(s.cols-1), s.rows))
	} else {
		w.filter = append(w.filter, "")
	}
	s.bw.WriteString(`<pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/></worksheet>`)
	if err := s.bw.Flush(); err != nil {
		w.err = err
		return err
	}
	return nil
}

// Close ends the last sheet and writes the workbook parts.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if err := w.endSheet(); err != nil {
		return err
	}
	if len(w.sheets) == 0 {
		return errors.New("xlsx: no sheet")
	}
	var ct, wb, rels strings.Builder
	ct.WriteString(xml.Header + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
		`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)
	wb.WriteString(xml.Header + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	rels.WriteString(xml.Header + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i, n := range w.sheets {
		fmt.Fprintf(&ct, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1)
		fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, string(appendEscaped(nil, n)), i+1, i+1)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
	}
	ct.WriteString(`</Types>`)
	wb.WriteString(`</sheets>`)
	// Excel keeps an autofilter's range as a hidden name per sheet.
	names := ""
	for i, f := range w.filter {
		if f != "" {
			names += fmt.Sprintf(`<definedName name="_xlnm._FilterDatabase" localSheetId="%d" hidden="1">'%s'!%s</definedName>`,
				i, string(appendEscaped(nil, strings.ReplaceAll(w.sheets[i], "'", "''"))), f)
		}
	}
	if names != "" {
		wb.WriteString(`<definedNames>` + names + `</definedNames>`)
	}
	wb.WriteString(`</workbook>`)
	fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/></Relationships>`, len(w.sheets)+1)
	parts := []struct{ name, body string }{
		{"[Content_Types].xml", ct.String()},
		{"_rels/.rels", xml.Header + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/></Relationships>`},
		{"docProps/core.xml", xml.Header + `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
			`<dc:creator>SANset</dc:creator><dcterms:created xsi:type="dcterms:W3CDTF">` + w.mod.UTC().Format(time.RFC3339) + `</dcterms:created></cp:coreProperties>`},
		{"xl/workbook.xml", wb.String()},
		{"xl/_rels/workbook.xml.rels", rels.String()},
		{"xl/styles.xml", styles},
	}
	for _, p := range parts {
		f, err := w.zw.CreateHeader(&zip.FileHeader{Name: p.name, Method: zip.Deflate, Modified: w.mod})
		if err != nil {
			return err
		}
		if _, err := io.WriteString(f, p.body); err != nil {
			return err
		}
	}
	return w.zw.Close()
}

// styles: 0 plain, 1 bold (the header row).
const styles = xml.Header + `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
	`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>` +
	`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>` +
	`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
	`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
	`<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/></cellXfs>` +
	`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles></styleSheet>`

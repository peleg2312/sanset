package interop

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/advisory"
)

// Import turns an offline file into rows. Formats:
//   - our row JSON: an array of Row (or {"rows": [...]});
//   - our CSV (columns below, docs/interop.md);
//   - the Broadcom Compatibility Guide IO-device export, CSV or JSON
//     (ConvertVCG), told apart by its columns.
//
// The import is tolerant: unknown columns are listed in Ignored, a row that
// does not parse or validate is listed in Problems (with its line) and left
// out; the rest are kept.
type ImportResult struct {
	Format   string   `json:"format"` // rows-json | csv | vcg-csv | vcg-json
	Rows     []Row    `json:"rows"`
	Problems []string `json:"problems"`
	Ignored  []string `json:"ignored"` // columns not used
}

// MaxImportRows caps one file (a whole VCG export of FC devices is a few
// thousand rows; keep the site's own models).
const MaxImportRows = 20000

// Import reads one file. name is its file name (for ids and messages).
func Import(name string, b []byte) (*ImportResult, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	t := bytes.TrimSpace(b)
	if len(t) == 0 {
		return nil, fmt.Errorf("%s is empty", name)
	}
	if t[0] == '[' || t[0] == '{' {
		var any any
		if err := json.Unmarshal(t, &any); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		recs := jsonRecords(any)
		if recs == nil {
			return nil, fmt.Errorf("%s: no list of rows in the JSON", name)
		}
		if looksOurs(recs) {
			return importOurJSON(name, t)
		}
		return convertVCGRecords(name, recs, "vcg-json")
	}
	head, recs, err := readCSV(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if isVCGHeader(head) {
		return convertVCGRecords(name, recs, "vcg-csv")
	}
	return importCSV(name, head, recs)
}

// looksOurs: the JSON uses our row keys (component, and models or os).
func looksOurs(recs []map[string]any) bool {
	for _, r := range recs {
		if _, ok := r["component"]; ok {
			return true
		}
	}
	return false
}

func importOurJSON(name string, b []byte) (*ImportResult, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(b, &rows); err != nil {
		var w struct{ Rows []json.RawMessage }
		if err2 := json.Unmarshal(b, &w); err2 != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		rows = w.Rows
	}
	out := &ImportResult{Format: "rows-json", Rows: []Row{}, Problems: []string{}, Ignored: []string{}}
	for i, raw := range rows {
		var r Row
		if err := json.Unmarshal(raw, &r); err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("row %d: %s", i+1, err))
			continue
		}
		if err := r.Validate(); err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("row %d: %s", i+1, err))
			continue
		}
		out.Rows = append(out.Rows, r)
		if len(out.Rows) > MaxImportRows {
			return nil, fmt.Errorf("%s: more than %d rows", name, MaxImportRows)
		}
	}
	return out, nil
}

// jsonRecords finds the list of objects in a JSON answer: the top array, or
// the first array under data, results, rows, items, list or devices.
func jsonRecords(v any) []map[string]any {
	switch x := v.(type) {
	case []any:
		out := []map[string]any{}
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		for _, k := range []string{"data", "results", "rows", "items", "list", "devices", "Rows", "Data", "Results"} {
			if e, ok := x[k]; ok {
				if r := jsonRecords(e); r != nil {
					return r
				}
			}
		}
	}
	return nil
}

func readCSV(b []byte) ([]string, []map[string]any, error) {
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.TrimLeadingSpace = true
	if first, _, _ := bytes.Cut(b, []byte("\n")); bytes.Count(first, []byte(";")) > bytes.Count(first, []byte(",")) {
		r.Comma = ';' // a spreadsheet saved with ';' (European locale)
	}
	head, err := r.Read()
	if err != nil {
		return nil, nil, err
	}
	var recs []map[string]any
	for line := 2; ; line++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		m := map[string]any{"\x00line": line}
		empty := true
		for i, h := range head {
			if i < len(rec) {
				m[h] = rec[i]
				empty = empty && strings.TrimSpace(rec[i]) == ""
			}
		}
		if !empty {
			recs = append(recs, m)
		}
		if len(recs) > MaxImportRows {
			return nil, nil, fmt.Errorf("more than %d rows", MaxImportRows)
		}
	}
	return head, recs, nil
}

// normKey: "Driver Version(s)" -> "driverversions".
func normKey(k string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(k) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Our CSV columns (normalized) and their synonyms.
var csvCols = map[string]string{
	"id": "id", "source": "source", "list": "source", "component": "component", "kind": "component", "status": "status",
	"model": "models", "models": "models", "hbamodel": "models", "pci": "pci", "pciid": "pci", "pciids": "pci",
	"driver": "driver", "drivername": "driver", "driverversion": "driver_versions", "driverversions": "driver_versions",
	"firmware": "firmware", "firmwareversion": "firmware", "esxi": "esxi", "esxirelease": "esxi", "esxireleases": "esxi",
	"ucs": "ucs", "ucsrelease": "ucs", "servermodel": "server_models", "servermodels": "server_models",
	"os": "os", "osversion": "os", "osversions": "os", "arrayos": "os", "title": "title", "note": "note", "notes": "note", "link": "link", "url": "link",
}

func cell(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func lineOf(m map[string]any, i int) string {
	if l, ok := m["\x00line"].(int); ok {
		return fmt.Sprintf("line %d", l)
	}
	return fmt.Sprintf("row %d", i+1)
}

func listCell(s string) []string {
	return clean(strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == '|' || r == '\n' }))
}

var reOp = regexp.MustCompile(`^(>=|<=|<)\s*(.+)$`)

// ParseRanges reads a version cell: items split by ';' or '|' (or newline).
// An item is
//
//	9.14.1P3          that version (and its own builds: 9.14.1P3 to 9.14.1P3.x)
//	9.14.* or 9.14.x  the whole train
//	9.14.1..9.14.1P6  from and to, both included
//	>=9.14.1 <9.15    from (included) and below (not included): any of >=, <=, <
//	8.0 GA            ESXi: that release with no update (8.0, not 8.0U1)
func ParseRanges(s string) ([]advisory.Range, error) {
	var out []advisory.Range
	for _, item := range listCell(s) {
		var g advisory.Range
		if strings.HasPrefix(item, ">") && !strings.HasPrefix(item, ">=") {
			return nil, fmt.Errorf("%q: > is not supported; use >= with the next version", item)
		}
		switch {
		case strings.HasSuffix(item, ".*") || strings.HasSuffix(item, ".x") || strings.HasSuffix(item, "*"):
			g.Prefix = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(item, "*"), ".x"), ".")
		case strings.Contains(item, ".."):
			a, b, _ := strings.Cut(item, "..")
			g.From, g.To = strings.TrimSpace(a), strings.TrimSpace(b)
		case reOp.MatchString(item):
			for _, part := range strings.Fields(strings.NewReplacer(">= ", ">=", "<= ", "<=", "< ", "<").Replace(item)) {
				mm := reOp.FindStringSubmatch(part)
				if mm == nil {
					return nil, fmt.Errorf("%q: want >=, <= or < before each version", item)
				}
				switch mm[1] {
				case ">=":
					g.From = mm[2]
				case "<=":
					g.To = mm[2]
				case "<":
					g.Below = mm[2]
				}
			}
		default:
			if r, ok := gaRange(item); ok {
				g = r
			} else {
				g.From, g.To = item, item
			}
		}
		for _, v := range []string{g.From, g.To, g.Below, g.Prefix} {
			if v != "" && !advisory.Valid(v) {
				return nil, fmt.Errorf("%q is not a version", v)
			}
		}
		if g != (advisory.Range{}) {
			out = append(out, g)
		}
	}
	return out, nil
}

var reGA = regexp.MustCompile(`(?i)^(?:vmware\s+)?(?:esxi?\s*)?(\d+\.\d+)(?:\.0)?\s*(?:ga)?$`)

// gaRange: "8.0 GA" or "ESXi 8.0" is 8.0 with no update: from 8.0 below 8.0.1.
func gaRange(s string) (advisory.Range, bool) {
	t := strings.TrimSpace(s)
	if !strings.HasSuffix(strings.ToLower(t), "ga") && !strings.HasPrefix(strings.ToLower(t), "esx") {
		return advisory.Range{}, false
	}
	mm := reGA.FindStringSubmatch(t)
	if mm == nil {
		return advisory.Range{}, false
	}
	return advisory.Range{From: mm[1], Below: mm[1] + ".1"}, true
}

// ESXiRange reads one ESXi release as the vendors write it: "ESXi 8.0 U3",
// "8.0U3", "ESXi 8.0 Update 3" (the update and its patches: prefix 8.0.3) or
// "ESXi 8.0" (8.0 with no update).
func ESXiRange(s string) (advisory.Range, bool) {
	if r, ok := gaRange(s); ok {
		return r, true
	}
	t := strings.TrimSpace(s)
	low := strings.ToLower(t)
	for _, p := range []string{"vmware ", "esxi ", "esx "} {
		if strings.HasPrefix(low, p) {
			t, low = strings.TrimSpace(t[len(p):]), low[len(p):]
		}
	}
	if !advisory.Valid(t) {
		return advisory.Range{}, false
	}
	return advisory.Range{Prefix: t}, true
}

func importCSV(name string, head []string, recs []map[string]any) (*ImportResult, error) {
	out := &ImportResult{Format: "csv", Rows: []Row{}, Problems: []string{}, Ignored: []string{}}
	col := map[string]string{} // our field -> header
	for _, h := range head {
		if f, ok := csvCols[normKey(h)]; ok {
			if _, dup := col[f]; !dup {
				col[f] = h
				continue
			}
		}
		if strings.TrimSpace(h) != "" {
			out.Ignored = append(out.Ignored, h)
		}
	}
	if col["component"] == "" {
		return nil, fmt.Errorf("%s: no component column (and not a Broadcom Compatibility Guide export): see docs/interop.md for the columns", name)
	}
	base := strings.TrimSuffix(path.Base(name), path.Ext(name))
	get := func(m map[string]any, f string) string {
		if h := col[f]; h != "" {
			return cell(m, h)
		}
		return ""
	}
	for i, m := range recs {
		r := Row{ID: get(m, "id"), Source: get(m, "source"), Component: get(m, "component"), Status: get(m, "status"),
			Models: listCell(get(m, "models")), PCI: listCell(get(m, "pci")), Driver: get(m, "driver"), ServerModels: listCell(get(m, "server_models")),
			Title: get(m, "title"), Note: get(m, "note"), Link: get(m, "link"), Origin: "csv:" + path.Base(name)}
		if r.ID == "" {
			r.ID = fmt.Sprintf("%s-%d", base, i+1)
		}
		var err error
		for _, f := range []struct {
			field string
			dst   *[]advisory.Range
		}{{"driver_versions", &r.DriverVersions}, {"firmware", &r.Firmware}, {"esxi", &r.ESXi}, {"ucs", &r.UCS}, {"os", &r.OS}} {
			if err != nil {
				break
			}
			if *f.dst, err = ParseRanges(get(m, f.field)); err != nil {
				err = fmt.Errorf("%s: %w", f.field, err)
			}
		}
		if err == nil {
			err = r.Validate()
		}
		if err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("%s: %s", lineOf(m, i), err))
			continue
		}
		out.Rows = append(out.Rows, r)
	}
	return out, nil
}

// The Broadcom Compatibility Guide (VCG) IO-device export. ASSUMPTION
// (docs/interop.md): its CSV and JSON carry, per device and release, the
// brand, model, device type, VID/DID/SVID/SSID, the ESXi release, the
// driver ("nfnic version 5.0.0.43") and the firmware. Column names are
// matched loosely (vcgCols); a nested list of releases under "releases" is
// expanded.
var vcgCols = map[string]string{
	"brandname": "brand", "brand": "brand", "partner": "brand", "partnername": "brand", "vendor": "brand", "vendorname": "brand",
	"model": "model", "modelname": "model", "devicemodel": "model", "productname": "model", "product": "model",
	"devicetype": "type", "type": "type", "vid": "vid", "did": "did", "svid": "svid", "ssid": "ssid",
	"release": "release", "releases": "release", "esxirelease": "release", "supportedrelease": "release", "supportedreleases": "release",
	"releaseversion": "release", "productrelease": "release", "esxrelease": "release", "releasename": "release",
	"devicedriver": "driver", "devicedrivers": "driver", "driver": "driver", "drivers": "driver", "drivername": "driver", "driverversion": "driverversion",
	"firmware": "firmware", "firmwareversion": "firmware", "firmwareversions": "firmware",
	"url": "link", "link": "link", "detailurl": "link", "vcglink": "link", "note": "note", "notes": "note", "footnotes": "note",
}

func isVCGHeader(head []string) bool {
	var hasModel, hasRel, hasID, ours bool
	for _, h := range head {
		switch vcgCols[normKey(h)] {
		case "model":
			hasModel = true
		case "release":
			hasRel = true
		case "vid", "did":
			hasID = true
		}
		if normKey(h) == "component" {
			ours = true
		}
	}
	return !ours && hasModel && (hasRel || hasID)
}

var reVer = regexp.MustCompile(`\d+(?:[.\-_]\w+)+|\d+\(\w+\)|\d+`)

// vcgDriver: "nfnic version 5.0.0.43" -> nfnic, 5.0.0.43; "lpfc 14.4.0.12" -> lpfc, 14.4.0.12.
func vcgDriver(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	f := strings.Fields(s)
	name := strings.ToLower(f[0])
	if name[0] >= '0' && name[0] <= '9' {
		return "", s
	}
	if n, v := SplitDriver(f[0]); v != "" {
		return n, v
	}
	rest := strings.Join(f[1:], " ")
	return name, reVer.FindString(rest)
}

func convertVCGRecords(name string, recs []map[string]any, format string) (*ImportResult, error) {
	out := &ImportResult{Format: format, Rows: []Row{}, Problems: []string{}, Ignored: []string{}}
	ignored := map[string]bool{}
	base := strings.TrimSuffix(path.Base(name), path.Ext(name))
	n := 0
	var walk func(rec map[string]any, inherit map[string]string, i int)
	walk = func(rec map[string]any, inherit map[string]string, i int) {
		f := map[string]string{}
		for k, v := range inherit {
			f[k] = v
		}
		var nested []map[string]any
		for k, v := range rec {
			if k == "\x00line" {
				continue
			}
			if l, ok := v.([]any); ok && len(l) > 0 {
				if _, isObj := l[0].(map[string]any); isObj {
					nested = append(nested, jsonRecords(l)...)
					continue
				}
				var parts []string
				for _, e := range l {
					parts = append(parts, fmt.Sprint(e))
				}
				v = strings.Join(parts, ";")
			}
			key, ok := vcgCols[normKey(k)]
			if !ok {
				ignored[k] = true
				continue
			}
			if s := cell(map[string]any{"v": v}, "v"); s != "" {
				f[key] = s
			}
		}
		if len(nested) > 0 {
			for _, nr := range nested {
				walk(nr, f, i)
			}
			return
		}
		n++
		r := Row{ID: fmt.Sprintf("vcg-%s-%d", base, n), Source: "broadcom", Component: CompHBA, Origin: "vcg:" + path.Base(name),
			Note: f["note"], Link: f["link"]}
		model := f["model"]
		if b := f["brand"]; b != "" && model != "" && !strings.Contains(strings.ToLower(model), strings.ToLower(b)) {
			model = b + " " + model
		}
		if model != "" {
			r.Models = []string{model}
		}
		if f["vid"] != "" && f["did"] != "" {
			p := hex4(f["vid"]) + ":" + hex4(f["did"])
			if f["svid"] != "" && f["ssid"] != "" {
				p += ":" + hex4(f["svid"]) + ":" + hex4(f["ssid"])
			}
			r.PCI = []string{p}
		}
		if t := f["type"]; t != "" {
			r.Title = t
		}
		for _, rel := range listCell(strings.ReplaceAll(f["release"], ",", ";")) {
			if g, ok := ESXiRange(rel); ok {
				r.ESXi = append(r.ESXi, g)
			} else {
				out.Problems = append(out.Problems, fmt.Sprintf("%s: release %q is not an ESXi release", lineOf(rec, i), rel))
			}
		}
		dn, dv := vcgDriver(f["driver"])
		if f["driverversion"] != "" {
			dv = f["driverversion"]
		}
		r.Driver = dn
		if dv != "" {
			r.DriverVersions = []advisory.Range{{From: dv, To: dv}}
		}
		if fw := f["firmware"]; fw != "" && !strings.EqualFold(fw, "n/a") && !strings.EqualFold(fw, "any") {
			for _, x := range listCell(strings.ReplaceAll(fw, ",", ";")) {
				if advisory.Valid(x) {
					r.Firmware = append(r.Firmware, advisory.Range{From: x, To: x})
				}
			}
		}
		if err := r.Validate(); err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("%s: %s", lineOf(rec, i), err))
			return
		}
		out.Rows = append(out.Rows, r)
	}
	for i, rec := range recs {
		walk(rec, nil, i)
		if len(out.Rows) > MaxImportRows {
			return nil, fmt.Errorf("%s: more than %d rows", name, MaxImportRows)
		}
	}
	for k := range ignored {
		out.Ignored = append(out.Ignored, k)
	}
	sort.Strings(out.Ignored)
	return out, nil
}

// hex4: "0x1137" or "1137" -> "1137" (lower case).
func hex4(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0x"), "0X"))
}

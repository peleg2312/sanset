package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CSV export of the main lists (docs/export.md, "List CSV"): every list
// endpoint below also answers ?format=csv with the same filters and sort as
// its page, and the file has every matching row, not one page.
//
// One path for all of them: listCSV reads the list's own JSON answer page by
// page (csvPage rows at a time, through the same handler, so a filter or sort
// added to a list later is in its CSV too) and writes each page out before it
// asks for the next. Memory is one page, not the list.

// csvPage is the page size of the internal reads (the lists' largest limit).
const csvPage = 500

// csvMaxRows caps one file. The largest list at full scale is the LUN list
// (83k); a file stopped at the cap ends with a line that says so.
const csvMaxRows = 250_000

// csvRow is one row of a list's JSON answer.
type csvRow = map[string]any

type csvCol struct {
	head string
	get  func(r csvRow) any
}

// csvList says how one list endpoint becomes a CSV file.
type csvList struct {
	name    string // in the file name: sanset-<name>[-<site>]-<date>.csv
	rowsKey string // the JSON field with the rows
	paged   bool   // the endpoint pages (offset, limit); else it answers every row at once
	// Lists the page filters and sorts in the browser (arrays, pools): the
	// same filters and sort, here. strip: query keys not passed to the endpoint.
	strip []string
	keep  func(q url.Values, r csvRow) bool
	sorts map[string]func(r csvRow) any // sort key ("-key" descending) -> value; nil sorts last
	cols  []csvCol
}

// csvLists: path -> list. A list added here gets ?format=csv.
var csvLists = map[string]*csvList{
	// The slow VMs (/vms?slow=1): the page passes all=1, so the file has every
	// slow VM that matches, not the slowest 200 (UX audit F34).
	"/api/estate/slow": {name: "slow-vms", rowsKey: "Slow", cols: []csvCol{
		c("vCenter", "VC"), c("VM", "Name"), c("Cluster", "Cluster"), c("Host", "Host"), c("Datastore", "Datastore"),
		{"Write latency ms", func(r csvRow) any { return roundAny(field(r, "Now")) }}, {"Normal ms", func(r csvRow) any { return roundAny(field(r, "Normal")) }},
		c("Fabrics", "Fabrics")}},
	"/api/vms": {name: "vms", rowsKey: "Rows", paged: true, cols: []csvCol{
		c("vCenter", "VC"), c("VM", "Name"), c("Cluster", "Cluster"), c("Host", "Host"), c("Datastore", "Datastore"),
		c("Datastore device (NAA)", "DatastoreNAA"), c("Site", "Site"), c("RDMs", "RDMs"), c("Paths", "Paths"),
		c("Paths the host does not see", "BlindPaths"), c("Fabrics", "Fabrics")}},
	"/api/hosts": {name: "hosts", rowsKey: "Rows", paged: true, cols: []csvCol{
		c("vCenter", "VC"), c("Host", "Name"), c("Cluster", "Cluster"), c("Fabric interconnect", "FI"), c("Site", "Site"),
		c("HBAs", "HBAs"), c("LUNs", "LUNs"), c("VMs", "VMs"), c("Path state", "Paths.State"),
		c("HBAs logged in", "Paths.LoggedIn"), c("HBAs zoned", "Paths.Up"), c("Fabrics", "Paths.Fabrics")}},
	"/api/luns": {name: "luns", rowsKey: "Rows", paged: true, cols: []csvCol{
		c("NAA", "NAA"), c("Use", "Kind"), c("Array / system", "Array", "System"), c("Device / volume", "Device", "Volume"),
		c("Storage group", "Group"), {"Size GB", func(r csvRow) any { return sizeGB(field(r, "SizeBytes")) }},
		c("Hosts", "Hosts"), c("Datastores", "Datastores"), c("Datastore names", "DatastoreNames"), c("RDM VMs", "RDMVMs"),
		c("RDM VM names", "RDMNames"), c("VMs", "VMs"), c("Site", "Site"), c("Not read", "NotRead.Reason")}},
	"/api/arrays": {name: "arrays", rowsKey: "Arrays", strip: []string{"q", "platform"},
		keep: func(q url.Values, r csvRow) bool {
			if p := q.Get("platform"); p != "" && str(field(r, "Platform")) != p {
				return false
			}
			return textHas(q.Get("q"), r, "Name", "Label", "Site", "Model", "Source")
		},
		// The keys of the Arrays page's column headers (ArrayPage.tsx ArrayList); no sort: the API's worst first.
		sorts: map[string]func(r csvRow) any{
			"name":   func(r csvRow) any { return strings.ToLower(firstStr(r, "Label", "Name")) },
			"health": func(r csvRow) any { return field(r, "Score") },
			"used": func(r csvRow) any {
				if t := csvNum(field(r, "Total")); t > 0 {
					return csvNum(field(r, "Used")) / t
				}
				return nil
			},
			"days": func(r csvRow) any { return field(r, "DaysLeft") },
			"iops": func(r csvRow) any { return field(r, "IOPS") },
			"slow": func(r csvRow) any {
				if csvNum(field(r, "Measured")) > 0 {
					return field(r, "Slow")
				}
				return nil
			},
			"lat":   func(r csvRow) any { return field(r, "WorstNow") },
			"busy":  func(r csvRow) any { return field(r, "Busy") },
			"hosts": func(r csvRow) any { return nonZero(field(r, "Hosts")) },
			"repl": func(r csvRow) any {
				return nonZero((csvNum(field(r, "ReplCrit"))*1000+csvNum(field(r, "ReplWarn")))*1000 + csvNum(field(r, "Repl")))
			},
		},
		cols: []csvCol{
			c("Platform", "Platform"), c("Array / system", "Name"), c("Label", "Label"), c("Site", "Site"), c("Model", "Model"),
			c("Code", "Code"), c("Source", "Source"), c("Health score", "Score"), c("Top issue", "Top"),
			{"Used TB", func(r csvRow) any { return tb(field(r, "Used")) }}, {"Total TB", func(r csvRow) any { return tb(field(r, "Total")) }},
			{"Used %", func(r csvRow) any { return csvPct(field(r, "Used"), field(r, "Total")) }},
			c("Pools", "Pools"), {"Days until full", func(r csvRow) any { return roundAny(field(r, "DaysLeft")) }}, c("Soonest pool", "SoonestPool"),
			{"IOPS", func(r csvRow) any { return roundAny(field(r, "IOPS")) }}, c("Groups measured", "Measured"), c("Slow now", "Slow"),
			c("Worst group", "Worst"), {"Worst latency ms", func(r csvRow) any { return roundAny(field(r, "WorstNow")) }},
			{"Its normal ms", func(r csvRow) any { return roundAny(field(r, "WorstNormal")) }},
			{"FE busy %", func(r csvRow) any { return roundAny(field(r, "Busy")) }}, c("Hosts", "Hosts"), c("Storage groups / volumes", "Groups"),
			c("Devices / volumes", "Volumes"), c("Replication", "Repl"), c("Replication critical", "ReplCrit"), c("Replication warning", "ReplWarn"),
			c("Not read", "NotRead.Reason")}},
	"/api/capacity": {name: "pools", rowsKey: "Pools", strip: []string{"platform"},
		keep: func(q url.Values, r csvRow) bool {
			p := q.Get("platform")
			return p == "" || str(field(r, "Platform")) == p
		},
		cols: []csvCol{
			c("Platform", "Platform"), c("Array / system", "Array"), c("Pool", "Name"),
			{"Used TB", func(r csvRow) any { return tb(field(r, "Used")) }}, {"Total TB", func(r csvRow) any { return tb(field(r, "Total")) }},
			{"Used %", func(r csvRow) any { return csvPct(field(r, "Used"), field(r, "Total")) }},
			{"Subscribed TB", func(r csvRow) any {
				if csvNum(field(r, "Subscribed")) > 0 {
					return tb(field(r, "Subscribed"))
				}
				return nil
			}},
			{"Growth GB/day", func(r csvRow) any {
				if field(r, "New") == true || field(r, "Stale") == true {
					return nil // no trend: blank, not 0 (0 reads "not growing")
				}
				return round1(csvNum(field(r, "GrowthPerDay")) / (1 << 30))
			}},
			{"Days until full", func(r csvRow) any { return roundAny(field(r, "DaysLeft")) }},
			{"Days until full, low", func(r csvRow) any { return roundAny(field(r, "DaysLow")) }},
			{"Days until full, high", func(r csvRow) any { return roundAny(field(r, "DaysHigh")) }},
			{"Trend", func(r csvRow) any {
				switch {
				case field(r, "Stale") == true:
					return "old numbers"
				case field(r, "New") == true:
					return "under 7 days of history"
				case field(r, "DaysLeft") == nil:
					return "not growing"
				}
				return "growing"
			}}}},
	"/api/capacity/find": {name: "capacity", rowsKey: "Rows", paged: true, cols: []csvCol{
		c("Kind", "Kind"), c("Platform", "Platform"), c("Name", "Name"), c("Array / system", "Array"), c("vCenter", "VC"),
		c("Parent", "Parent"), {"Size GB", func(r csvRow) any { return sizeGB(field(r, "Size")) }},
		{"Used GB", func(r csvRow) any { return gb(field(r, "Used")) }}, {"Free GB", func(r csvRow) any { return gb(field(r, "Free")) }},
		{"Used %", func(r csvRow) any { return roundAny(field(r, "Pct")) }}, {"Growth GB (30 d)", func(r csvRow) any { return gb(field(r, "Growth")) }},
		{"Days until full", func(r csvRow) any { return roundAny(field(r, "DaysLeft")) }}, c("Count", "Count"), c("VMs", "VMs"),
		c("NAA", "NAA"), c("Trend", "Trend")}},
	"/api/fabric/zones": {name: "zones", rowsKey: "Rows", paged: true, cols: []csvCol{
		c("Fabric", "Fabric"), c("Site", "Site"), c("VSAN", "VSAN"), c("Zoneset", "Zoneset"), c("Zone", "Name"),
		c("Members", "Members"), c("Initiators", "Initiators"), c("Targets", "Targets"), c("Logged in", "LoggedIn"),
		c("Unresolved", "Unresolved"), c("Flags", "Flags")}},
	"/api/fabric/devices": {name: "end-devices", rowsKey: "Rows", paged: true, cols: []csvCol{
		c("WWPN", "WWPN"), c("Alias", "Alias"), c("Kind", "Kind"), c("Initiator", "Initiator"), c("What", "Text"),
		c("Switch", "Switch"), c("Fabric", "Fabric"), c("Site", "Site"), c("Port", "Port"), c("VSAN", "VSAN"),
		c("FCID", "FCID"), c("Speed", "Speed"), c("Zones", "Zones"), c("vCenter", "VC"), c("Host", "Host"), c("HBA", "HBA"),
		c("Server", "Server"), c("Array", "Array"), c("Array port", "ArrayPort"), c("FI", "FI"), c("FI port", "FIPort")}},
}

// c is a column of one field, or the first of several that is not empty ("Array", "System").
func c(head string, paths ...string) csvCol {
	return csvCol{head, func(r csvRow) any {
		for _, p := range paths {
			if v := field(r, p); v != nil && v != "" {
				return v
			}
		}
		return nil
	}}
}

// field reads "A" or "A.B" from a row: numbers as int64 or float64, a list as its items joined by spaces.
func field(r csvRow, path string) any {
	var v any = r
	for _, k := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case []any:
		parts := make([]string, 0, len(x))
		for _, e := range x {
			parts = append(parts, fmt.Sprint(e))
		}
		return strings.Join(parts, " ")
	case map[string]any:
		return nil
	}
	return v
}

func csvNum(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	}
	return math.NaN()
}

func nonZero(v any) any {
	if f := csvNum(v); f == 0 || math.IsNaN(f) {
		return nil
	}
	return v
}

func roundAny(v any) any {
	if v == nil {
		return nil
	}
	return round1(csvNum(v))
}

func tb(v any) any {
	f := csvNum(v)
	if math.IsNaN(f) {
		return nil
	}
	return math.Round(f/(1<<40)*100) / 100
}

func csvPct(used, total any) any {
	if t := csvNum(total); t > 0 {
		return round1(csvNum(used) / t * 100)
	}
	return nil
}

func firstStr(r csvRow, keys ...string) string {
	for _, k := range keys {
		if s := str(field(r, k)); s != "" {
			return s
		}
	}
	return ""
}

// textHas: every word of q is in one of the row's fields (case ignored), as the pages' search boxes.
func textHas(q string, r csvRow, keys ...string) bool {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 {
		return true
	}
	var hay strings.Builder
	for _, k := range keys {
		hay.WriteString(strings.ToLower(fmt.Sprint(field(r, k))))
		hay.WriteByte(' ')
	}
	h := hay.String()
	for _, w := range words {
		if !strings.Contains(h, w) {
			return false
		}
	}
	return true
}

// csvLess orders as the pages' sortRows: empty values last either way, numbers by value, text by text.
func csvLess(a, b any, desc bool) (less, equal bool) {
	empty := func(v any) bool { return v == nil || v == "" || (isNum(v) && math.IsNaN(csvNum(v))) }
	ea, eb := empty(a), empty(b)
	if ea || eb {
		return !ea && eb, ea == eb
	}
	if isNum(a) && isNum(b) {
		x, y := csvNum(a), csvNum(b)
		if x == y {
			return false, true
		}
		return (x < y) != desc, false
	}
	x, y := strings.ToLower(fmt.Sprint(a)), strings.ToLower(fmt.Sprint(b))
	if x == y {
		return false, true
	}
	return (x < y) != desc, false
}

func isNum(v any) bool {
	switch v.(type) {
	case int64, float64:
		return true
	}
	return false
}

// listCSV answers ?format=csv on the lists in csvLists; everything else passes to next.
func (s *Server) listCSV(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spec := csvLists[r.URL.Path]
		if spec == nil || r.Method != http.MethodGet || r.URL.Query().Get("format") != "csv" {
			next.ServeHTTP(w, r)
			return
		}
		s.serveListCSV(w, r, spec, next)
	})
}

// capture keeps one internal page answer.
type capture struct {
	h    http.Header
	code int
	buf  bytes.Buffer
}

func (c *capture) Header() http.Header         { return c.h }
func (c *capture) WriteHeader(code int)        { c.code = code }
func (c *capture) Write(b []byte) (int, error) { return c.buf.Write(b) }

type csvErr struct {
	code int
	msg  string
}

func (e csvErr) Error() string { return e.msg }

// csvFetch reads one page of the list's JSON answer through next.
func csvFetch(ctx context.Context, r *http.Request, next http.Handler, q url.Values, key string) ([]csvRow, int, error) {
	sub := r.Clone(ctx)
	sub.URL.RawQuery = q.Encode()
	sub.RequestURI = sub.URL.RequestURI()
	sub.Header.Del("Accept-Encoding")
	cw := &capture{h: http.Header{}, code: http.StatusOK}
	next.ServeHTTP(cw, sub)
	if cw.code != http.StatusOK {
		var e struct{ Error string }
		json.Unmarshal(cw.buf.Bytes(), &e)
		if e.Error == "" {
			e.Error = http.StatusText(cw.code)
		}
		return nil, 0, csvErr{cw.code, e.Error}
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(cw.buf.Bytes(), &body); err != nil {
		return nil, 0, csvErr{http.StatusBadGateway, "list answer not read: " + err.Error()}
	}
	var rows []csvRow
	if raw := body[key]; len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&rows); err != nil {
			return nil, 0, csvErr{http.StatusBadGateway, "list rows not read: " + err.Error()}
		}
	}
	total := len(rows)
	if raw := body["Total"]; len(raw) > 0 {
		json.Unmarshal(raw, &total)
	}
	return rows, total, nil
}

var fileSafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// csvFileName: sanset-<list>[-<site>]-<date>.csv.
func csvFileName(list, site string, at time.Time) string {
	parts := []string{"sanset", list}
	if s := strings.Trim(fileSafe.ReplaceAllString(site, "_"), "_"); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "-") + "-" + at.In(time.Local).Format("2006-01-02") + ".csv"
}

func (s *Server) serveListCSV(w http.ResponseWriter, r *http.Request, spec *csvList, next http.Handler) {
	select {
	case exportSem <- struct{}{}:
		defer func() { <-exportSem }()
	default:
		writeErr(w, http.StatusTooManyRequests, errors.New("two exports are running already; try again in a minute"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	t0 := time.Now()
	asked := r.URL.Query()
	q := url.Values{}
	for k, v := range asked {
		q[k] = v
	}
	q.Del("format")
	for _, k := range spec.strip {
		q.Del(k)
	}
	off := 0
	if spec.paged {
		q.Set("offset", "0")
		q.Set("limit", strconv.Itoa(csvPage))
	} else {
		q.Del("offset")
		q.Del("limit")
	}
	sha0, _ := s.Snaps.Info()
	rows, total, err := csvFetch(ctx, r, next, q, spec.rowsKey)
	if err != nil {
		var ce csvErr
		if errors.As(err, &ce) {
			writeErr(w, ce.code, errors.New(ce.msg))
		} else {
			writeErr(w, http.StatusInternalServerError, err)
		}
		return
	}
	if !spec.paged {
		rows = csvFilterSort(spec, asked, rows)
		total = len(rows)
	}
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, csvFileName(spec.name, asked.Get("site"), t0)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-SANset-Rows", strconv.Itoa(min(total, csvMaxRows)))
	// UTF-8 BOM and CRLF, as the estate CSV (export.go) and the UI's own CSV files.
	io.WriteString(w, "\ufeff")
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	head := make([]string, len(spec.cols))
	for i, col := range spec.cols {
		head[i] = col.head
	}
	cw.Write(head)
	rec := make([]string, len(spec.cols))
	rc := http.NewResponseController(w)
	n := 0
	for {
		for _, row := range rows {
			if n >= csvMaxRows {
				break
			}
			for i, col := range spec.cols {
				rec[i] = csvCell(col.get(row))
			}
			cw.Write(rec)
			n++
		}
		cw.Flush()
		rc.Flush()
		if !spec.paged || n >= csvMaxRows || len(rows) == 0 {
			break
		}
		off += csvPage
		if off >= total {
			break
		}
		q.Set("offset", strconv.Itoa(off))
		if rows, _, err = csvFetch(ctx, r, next, q, spec.rowsKey); err != nil {
			cw.Write([]string{fmt.Sprintf("(export stopped after %d of %d rows: %s)", n, total, err)})
			break
		}
	}
	if total > csvMaxRows && n >= csvMaxRows {
		cw.Write([]string{fmt.Sprintf("(cut at %d of %d rows: narrow the filters)", csvMaxRows, total)})
	}
	if sha1, _ := s.Snaps.Info(); spec.paged && sha1 != sha0 {
		cw.Write([]string{"(the topology was refreshed during the export: rows may repeat or be missing; export again)"})
	}
	cw.Flush()
	if err := cw.Error(); err != nil && ctx.Err() == nil {
		slog.Error("list csv", "list", spec.name, "err", err)
	}
	slog.Info("list csv", "list", spec.name, "rows", n, "took", time.Since(t0).Round(time.Millisecond))
}

// csvFilterSort applies a browser-side list's filters and sort.
func csvFilterSort(spec *csvList, q url.Values, rows []csvRow) []csvRow {
	if spec.keep != nil {
		out := rows[:0]
		for _, r := range rows {
			if spec.keep(q, r) {
				out = append(out, r)
			}
		}
		rows = out
	}
	key := q.Get("sort")
	desc := strings.HasPrefix(key, "-")
	if by := spec.sorts[strings.TrimPrefix(key, "-")]; by != nil {
		sort.SliceStable(rows, func(i, j int) bool {
			less, _ := csvLess(by(rows[i]), by(rows[j]), desc)
			return less
		})
	}
	return rows
}

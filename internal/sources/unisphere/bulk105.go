package unisphere

// Lighter reads on Unisphere / PowerMaxOS 10.5 (docs/powermax-105.md).
//
// Dell says 10.5 answers performance metrics "through a single
// filter-driven request", up to 14x faster than one call per category.
// The exact path and answer were not published where SANset could read
// them, so the call below is an ASSUMPTION, feature-detected at run time:
//
//	GET /univmax/rest/v1/systems/{id}/performance-categories?categories=StorageGroup,FEPort,...&filter=...&metric_type=All
//	-> {"system": "...", "categories": [{"id": "StorageGroup", "metric_instances": [...]}, ...]}
//
// Each category item has the same metric_instances as the per-category
// answer, so the series, labels and source timestamps are the ones the old
// path writes. Any other answer (404, 405, 400, a list of category names
// as 10.1-10.4 may answer the bare path, no metric_instances at all) turns
// the bulk read off on this server for an hour and every category is read
// the old way in the same cycle. A category missing from a bulk answer, or
// carrying its own error, is read the old way on its own (per call).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources"
)

// BulkCategory is the category name the devices go under in a bulk read.
const BulkCategory = "Volume"

// Version105 reports whether this Unisphere is 10.5 or later (bulk reads, FPIN in REST).
func (v Version) Version105() bool {
	m := verRe.FindStringSubmatch(v.Version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 10 || (major == 10 && minor >= 5)
}

// is105 says whether the last version answer was 10.5 or later.
func (c *Client) is105() bool {
	v := c.ver.Load()
	return v != nil && v.Version105()
}

func (c *Client) bulkKey() string { return c.src.Name + "|bulk-perf-missing" }

// BulkOn says whether the bulk performance read is tried now.
func (c *Client) BulkOn() bool {
	switch strings.ToLower(strings.TrimSpace(c.src.Unisphere.BulkPerf)) {
	case "off", "false", "no":
		return false
	case "on", "true", "yes":
		return !c.learn.has(c.bulkKey())
	}
	return c.is105() && !c.learn.has(c.bulkKey())
}

// PerfPath is the performance path the last cycle used for an array, for
// the probe and the Sources page: "bulk (10.5)", "per category (enhanced)",
// "per category (classic)" or "" before the first cycle.
func (c *Client) PerfPath(array string) string {
	if v, ok := c.bulkInfo.Load(array); ok {
		return v.(string)
	}
	return ""
}

func (c *Client) notePath(array string, bulk bool) {
	p := "per category (enhanced)"
	switch {
	case bulk:
		p = "bulk (10.5)"
	case c.learn.has(c.src.Name + "|" + array + "|perf-enhanced-missing"):
		p = "per category (classic)"
	}
	c.bulkInfo.Store(array, p)
}

// errBulkShape: a 2xx answer that is not a bulk answer (no category with
// metric_instances): the server does not have the bulk read.
var errBulkShape = errors.New("answer has no category with metric_instances (no bulk performance read on this Unisphere)")

// bulkAnswer is one bulk answer, decoded as it arrives.
type bulkAnswer struct {
	keep   func(string) bool // union of the asked categories' fields; nil keeps all
	Cats   map[string]CategoryMetrics
	Failed map[string]string // category -> its own error in the answer
}

// bulkNameKeys are the fields a category item may name its category with.
var bulkNameKeys = []string{"id", "category", "category_name", "categoryName", "name", "performance_category"}

// DecodeStream reads {"...": [ {category item}, ... ], ...} or a bare list
// of items. Unknown fields and non-object items are skipped.
func (b *bulkAnswer) DecodeStream(r io.Reader) error {
	b.Cats, b.Failed = map[string]CategoryMetrics{}, map[string]string{}
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('['):
		return b.items(dec, true)
	case json.Delim('{'):
	default:
		return fmt.Errorf("bulk answer: want an object or a list, got %v", tok)
	}
	var skip json.RawMessage
	for dec.More() {
		if _, err := keyToken(dec); err != nil {
			return err
		}
		t, err := dec.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('['):
			if err := b.items(dec, false); err != nil {
				return err
			}
		case json.Delim('{'):
			// skip a nested object (paging, links)
			for dec.More() {
				if _, err := keyToken(dec); err != nil {
					return err
				}
				if err := dec.Decode(&skip); err != nil {
					return err
				}
			}
			if err := wantDelim(dec, '}'); err != nil {
				return err
			}
		}
	}
	return wantDelim(dec, '}')
}

// items reads a list after its '['; ends at ']'.
func (b *bulkAnswer) items(dec *json.Decoder, _ bool) error {
	var skip json.RawMessage
	keep := b.keep
	if keep == nil {
		keep = func(string) bool { return true }
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if t != json.Delim('{') {
			if d, ok := t.(json.Delim); ok && d == '[' { // a nested list: skip it whole
				depth := 1
				for depth > 0 {
					x, err := dec.Token()
					if err != nil {
						return err
					}
					if d, ok := x.(json.Delim); ok {
						if d == '[' || d == '{' {
							depth++
						} else {
							depth--
						}
					}
				}
			}
			continue // a string (a category name list), a number
		}
		m := CategoryMetrics{keep: keep}
		var name, fail string
		hasInst, bad := false, false
		for dec.More() {
			key, err := keyToken(dec)
			if err != nil {
				return err
			}
			switch {
			case strings.EqualFold(key, "metric_instances"):
				hasInst = true
				if err := m.decodeInstances(dec); err != nil {
					return err
				}
			case slices.ContainsFunc(bulkNameKeys, func(k string) bool { return strings.EqualFold(k, key) }):
				if err := dec.Decode(&skip); err != nil {
					return err
				}
				if s := flexID(skip); s != "" && (name == "" || !strings.EqualFold(key, "id")) {
					name = s
				}
			case strings.EqualFold(key, "error"), strings.EqualFold(key, "message"):
				if err := dec.Decode(&skip); err != nil {
					return err
				}
				if s := strings.TrimSpace(string(skip)); s != "" && s != "null" && s != `""` {
					var txt string
					if json.Unmarshal(skip, &txt) != nil {
						txt = s
					}
					fail = strings.TrimSpace(fail + " " + clipText(txt, 160))
				}
			case strings.EqualFold(key, "status"):
				if err := dec.Decode(&skip); err != nil {
					return err
				}
				if !okStatus(skip) {
					bad = true
					fail = strings.TrimSpace(fail + " status " + clipText(strings.Trim(string(skip), `"`), 40))
				}
			default:
				if err := dec.Decode(&skip); err != nil {
					return err
				}
			}
		}
		if err := wantDelim(dec, '}'); err != nil {
			return err
		}
		switch {
		case name == "":
		case hasInst && !bad:
			// A message next to the numbers is kept as the per-category
			// answer keeps it (an array whose data is not ready).
			m.keep, m.Message = nil, fail
			b.Cats[name] = m
		case fail != "":
			b.Failed[name] = fail
		}
	}
	return wantDelim(dec, ']')
}

// okStatus: a per-item status that means success (200, "OK", "success").
func okStatus(raw json.RawMessage) bool {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	return s == "" || s == "null" || s == "200" || s == "ok" || s == "success" || s == "succeeded"
}

// bulkKeep is the union of the categories' decode filters (nil: keep all).
func bulkKeep(cats []string) func(string) bool {
	var fs []func(string) bool
	for _, c := range cats {
		f := bulkDecode(c)
		if f == nil {
			return nil
		}
		fs = append(fs, f)
	}
	return func(field string) bool {
		for _, f := range fs {
			if f(field) {
				return true
			}
		}
		return false
	}
}

// bulkDecode is keepDecode, plus the device fields for the Volume category.
func bulkDecode(cat string) func(string) bool {
	if cat == BulkCategory {
		return func(field string) bool {
			if strings.EqualFold(field, "timestamp") {
				return true
			}
			for _, k := range vendorDeviceMetrics {
				if strings.EqualFold(k, field) {
					return true
				}
			}
			_, ok := DeviceBulkMetrics[field]
			return ok || strings.EqualFold(field, "ResponseTime")
		}
	}
	return keepDecode(cat)
}

// trimFields drops, from a category's rows, the fields its own read would
// not have kept (the stream kept the union of the asked categories).
func trimFields(cat string, m *CategoryMetrics) {
	f := keepDecode(cat)
	if f == nil {
		return
	}
	for i := range m.MetricInstances {
		for _, row := range m.MetricInstances[i].Metrics {
			for k := range row {
				if !f(k) {
					delete(row, k)
				}
			}
		}
	}
}

// BulkCategories reads several categories of one array in one call. The
// answer holds the categories that came back; failed lists the ones the
// answer named with an error. A missing-path or shape error turns the
// bulk read off on this server for an hour.
func (c *Client) BulkCategories(ctx context.Context, array string, cats []string, filters []string) (map[string]CategoryMetrics, map[string]string, error) {
	q := url.Values{"categories": {strings.Join(cats, ",")}}
	if len(filters) > 0 {
		q.Set("filter", strings.Join(filters, ","))
	}
	if !c.kpiOnly.Load() {
		q.Set("metric_type", "All")
	}
	p := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/performance-categories?" + q.Encode()
	b := &bulkAnswer{keep: bulkKeep(cats)}
	err := c.http.GetJSON(ctx, p, b)
	if err == nil && len(b.Cats) == 0 && len(b.Failed) == 0 {
		err = errBulkShape
	}
	if err != nil {
		var se *httpx.StatusError
		if isMissingPath(err) || errors.Is(err, errBulkShape) || errors.As(err, &se) && se.Code == http.StatusBadRequest {
			c.learn.set(c.bulkKey(), nil)
			sources.Problem(config.TypeUnisphere, c.src.Name, "bulk_perf_missing",
				"the 10.5 bulk performance read did not answer ("+clipText(err.Error(), 160)+"): read per category as before, tried again in an hour")
			slog.Info("unisphere bulk performance read not here: per category for an hour", "source", c.src.Name, "array", array, "err", err)
		}
		return nil, nil, err
	}
	c.perfEnhOK.Store(true)
	for cat, m := range b.Cats {
		if cat != BulkCategory {
			trimFields(cat, &m)
			normArrayIDs(cat, &m)
		}
		b.Cats[cat] = m
	}
	return b.Cats, b.Failed, nil
}

// BulkDevices reads every device of an array with numbers in one bulk call
// (category Volume): the newest interval (hours 0) or the last hour.
func (c *Client) BulkDevices(ctx context.Context, array string, hours int) ([]DeviceRow, error) {
	var f []string
	if hours > 0 {
		f = []string{"time_range eq " + strconv.Itoa(hours)}
	}
	cats, failed, err := c.BulkCategories(ctx, array, []string{BulkCategory}, f)
	if err != nil {
		return nil, err
	}
	m, ok := cats[BulkCategory]
	if !ok {
		return nil, fmt.Errorf("bulk answer has no %s category: %s", BulkCategory, failed[BulkCategory])
	}
	return bulkDeviceRows(m)
}

// bulkDeviceRows turns Volume metric instances into device rows, read as
// the ranged per-device answer is (parseDeviceRows: same fields, same
// derived HostMBs, same lenient values).
func bulkDeviceRows(m CategoryMetrics) ([]DeviceRow, error) {
	rows := make([]map[string]any, 0, len(m.MetricInstances))
	for _, in := range m.MetricInstances {
		for _, r := range in.Metrics {
			row := make(map[string]any, len(r)+1)
			for k, v := range r {
				var x any
				if json.Unmarshal(v, &x) == nil {
					row[k] = x
				}
			}
			row["volumeId"] = in.ID
			rows = append(rows, row)
		}
	}
	return parseDeviceRows(rows, "bulk", "bulk-all")
}

// bulkPlan is the categories of one array read in one bulk call this cycle.
type bulkPlan struct {
	cats    []string
	filters []string
}

// planBulk picks, among the keys of this array, those the bulk read may
// carry: not a slow key (those keep their own smaller steps, slowperf.go)
// and a window of at most one hour (a longer refill keeps the per-category
// read and its time-out handling). The widest window among them is asked:
// rows at or before each key's own last stored time are dropped anyway.
func (col *Collector) planBulk(a string, now time.Time, cats []string) bulkPlan {
	var p bulkPlan
	hours := -1
	for _, cat := range cats {
		key := a + "/" + cat
		if col.slow[key] != nil {
			continue
		}
		h := windowHours(col.window(key, now))
		if h > 1 {
			continue
		}
		p.cats = append(p.cats, cat)
		hours = max(hours, h)
	}
	if hours > 0 {
		p.filters = []string{"time_range eq " + strconv.Itoa(hours)}
	}
	if len(p.cats) < 2 {
		p.cats = nil // one category: the bulk call saves nothing
	}
	return p
}

// bulkRead runs the plan: the categories that came back, keyed by name.
// On any error the map is nil and every category is read the old way; a
// busy answer is returned for the cycle's busy handling.
func (col *Collector) bulkRead(ctx context.Context, a string, p bulkPlan) (map[string]CategoryMetrics, error) {
	if len(p.cats) == 0 || ctx.Err() != nil {
		return nil, nil
	}
	cctx, cancel := perfCtx(ctx)
	defer cancel()
	got, failed, err := col.c.BulkCategories(cctx, a, p.cats, p.filters)
	if err != nil {
		slog.Warn("unisphere bulk performance read failed: per category this cycle", "source", col.c.src.Name, "array", a, "err", err)
		return nil, err
	}
	if len(failed) > 0 {
		var l []string
		for k, v := range failed {
			l = append(l, k+" ("+v+")")
		}
		slices.Sort(l)
		slog.Info("unisphere bulk answer: categories with an error, read on their own", "source", col.c.src.Name, "array", a, "categories", strings.Join(l, ", "))
	}
	return got, nil
}

// readPre is perfRead, served from the bulk answer when it carried cat.
func (col *Collector) readPre(ctx context.Context, now time.Time, a, cat, key string, filters []string, pre map[string]CategoryMetrics) (CategoryMetrics, string, error) {
	if m, ok := pre[cat]; ok {
		return m, "", nil
	}
	return col.perfRead(ctx, now, a, cat, key, filters)
}

// bulkDeviceWindow is the time_range for one bulk device read (0 = newest
// interval only) and the oldest start it covers.
func (col *Collector) bulkDeviceWindow(a string, now time.Time, chunks [][]Volume) (hours int, covers time.Time) {
	iv := col.c.src.Interval.Duration
	srcNow := now.Add(-col.sourceDelay())
	for _, ch := range chunks {
		last := col.lastEnd[a+"/Volume/"+ch[0].ID]
		if last.IsZero() || srcNow.Sub(last) > iv+iv/2 {
			hours = 1
		}
	}
	if hours == 0 {
		return 0, srcNow.Add(-(iv + iv/2))
	}
	return 1, now.Add(-time.Hour + iv/2)
}

// probe105 says, per array, which performance path the collector will use
// (one bulk call, or one call per category) and whether FPIN events are
// offered: one bulk call and one FPIN list per array on 10.5, none before.
func (c *Client) probe105(ctx context.Context, rec *probe.Recorder, ver Version, a string) {
	path := "per category (enhanced, one call per category; version " + ver.Version + " has no bulk read)"
	if c.BulkOn() {
		rec.Step(a+" perf bulk (10.5)", func() (int, error) {
			got, failed, err := c.BulkCategories(ctx, a, c.src.Unisphere.Categories, nil)
			n := 0
			for _, m := range got {
				n += m.Instances()
			}
			switch {
			case err != nil:
				path = "per category (the bulk read did not answer: " + clipText(err.Error(), 120) + ")"
			case len(failed) > 0:
				path = fmt.Sprintf("bulk (10.5): %d categories in one call, %d read on their own", len(got), len(failed))
			default:
				path = fmt.Sprintf("bulk (10.5): %d categories in one call", len(got))
			}
			return n, nil
		})
	} else if strings.EqualFold(c.src.Unisphere.BulkPerf, "off") {
		path = "per category (bulk_perf: off)"
	}
	rec.R.Note(a+" performance path", "array "+a+": "+path)
	if m := c.src.Unisphere.PerfSourceFor(a); m != "poll" { // PowerMax telemetry (docs/powermax-telemetry.md)
		rec.R.Note(a+" perf source", "array "+a+": perf_source "+m+": the collector takes the array's OpenTelemetry stream when it comes; the probe does not listen for it")
	}
	if !c.FPINOn() {
		rec.R.Note(a+" fpin", "array "+a+": FPIN events not read (needs Unisphere 10.5 REST; version "+ver.Version+")")
		return
	}
	rec.Step(a+" FPIN events (10.5)", func() (int, error) {
		evs, err := c.FPINEvents(ctx, a, 24)
		switch {
		case errors.Is(err, errNotHere):
			rec.R.Note(a+" fpin", "array "+a+": this Unisphere has no FPIN list in its REST API: none read")
			return 0, nil
		case err != nil:
			return 0, err
		}
		rec.R.Note(a+" fpin", fmt.Sprintf("array %s: %d FPIN notifications in 24 h", a, len(evs)))
		return len(evs), nil
	})
}

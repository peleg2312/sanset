package unisphere

// PowerMax 10.5 telemetry intake (docs/powermax-telemetry.md).
//
// PowerMaxOS 10.5 can stream its performance numbers with OpenTelemetry.
// The collector's receiver (internal/collector/telemetry.go) hands every
// OTLP point to a Telemetry hub; the hub maps it onto the same category,
// component id and field the REST answer carries (StorageGroup "SG_A"
// ResponseTime ...) and keeps the rows until the Unisphere collector of the
// array takes them in its 5-minute cycle. The cycle then treats them as a
// REST answer (readPre), so every series, label, source timestamp, window
// and re-fetch rule is the one the poller already has.
//
// Dell has not published the metric names or attributes (checked
// 2026-12-11). The mapping is lenient: several spellings of category,
// component and field are read, units are converted to the REST ones (ms,
// MB/s), cumulative counters become per-second rates, and whatever cannot
// be mapped is counted and dropped (Sources and the probe show the names).

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/otlp"
)

// telKeep is how far back the hub keeps rows nobody took (source time).
const telKeep = time.Hour

// Telemetry holds the array streams until the collectors take them. Safe
// for concurrent use. One per collector process; it outlives source jobs
// (a hot-reload restarts the job, not the hub).
type Telemetry struct {
	// ArrayAttr: the attribute naming the array (collector.telemetry.array_attribute).
	ArrayAttr string

	mu     sync.Mutex
	arrays map[string]*telArray // canonical array id -> stream
}

// NewTelemetry returns an empty hub.
func NewTelemetry(arrayAttr string) *Telemetry {
	return &Telemetry{ArrayAttr: arrayAttr, arrays: map[string]*telArray{}}
}

type telArray struct {
	id        string    // as sent
	firstRecv time.Time // first push received
	lastRecv  time.Time // newest push received
	since     time.Time // oldest source time of the current unbroken stream
	sinceRecv time.Time // the push that set since
	newest    time.Time // newest source time
	step      time.Duration
	points    int64
	unmapped  map[string]int // metric name -> points dropped (capped)
	cats      map[string]bool
	rows      map[string]map[string]map[int64]map[string]float64 // category -> id -> ms -> field -> value
	counters  map[string]counter
	prunedAt  time.Time
}

type counter struct {
	t, start int64
	v        float64
}

// TelStatus is what the hub knows of one array's stream.
type TelStatus struct {
	Array     string        `json:"array"`
	FirstRecv time.Time     `json:"first_received"`
	LastRecv  time.Time     `json:"last_received"`
	Since     time.Time     `json:"since"`  // oldest source time of the current unbroken stream
	Newest    time.Time     `json:"newest"` // newest source time
	Step      time.Duration `json:"step"`   // interval between the array's samples
	Points    int64         `json:"points"`
	Cats      []string      `json:"categories"`
	Unmapped  []string      `json:"unmapped,omitempty"` // metric names SANset could not place (at most 10)
}

// IngestResult counts one request.
type IngestResult struct {
	otlp.Stats
	Mapped   int
	Unmapped int
	NoArray  int
	Arrays   []string
}

// Ingest decodes one OTLP/HTTP request and keeps the points it can map.
func (t *Telemetry) Ingest(body []byte, contentType string, recv time.Time) (IngestResult, error) {
	var res IngestResult
	seen := map[string]bool{}
	t.mu.Lock()
	defer t.mu.Unlock()
	st, err := otlp.Decode(body, contentType, func(p otlp.Point) {
		arr := t.arrayOf(p)
		if arr == "" {
			res.NoArray++
			return
		}
		ta := t.stream(arr, recv)
		if !seen[arr] {
			seen[arr] = true
			res.Arrays = append(res.Arrays, arr)
		}
		if ta.add(p) {
			res.Mapped++
		} else {
			res.Unmapped++
		}
	})
	res.Stats = st
	for a := range seen {
		t.arrays[canonArray(a)].prune()
	}
	return res, err
}

func (t *Telemetry) stream(arr string, recv time.Time) *telArray {
	k := canonArray(arr)
	ta := t.arrays[k]
	if ta == nil {
		ta = &telArray{id: arr, firstRecv: recv, cats: map[string]bool{}, unmapped: map[string]int{},
			rows: map[string]map[string]map[int64]map[string]float64{}, counters: map[string]counter{}}
		t.arrays[k] = ta
	}
	// A push after a silence of more than 2 steps starts a new unbroken
	// stream: rows between the old and the new one are not in the hub.
	if !ta.lastRecv.IsZero() && recv.Sub(ta.lastRecv) > 2*ta.stepOr(5*time.Minute) {
		ta.since = time.Time{}
	}
	if recv.After(ta.lastRecv) {
		ta.lastRecv = recv
	}
	return ta
}

func (ta *telArray) stepOr(d time.Duration) time.Duration {
	if ta.step > 0 {
		return ta.step
	}
	return d
}

// add maps one point; false when it names nothing SANset stores.
func (ta *telArray) add(p otlp.Point) bool {
	cat, id, field, ok := mapPoint(p)
	if !ok {
		if len(ta.unmapped) < 50 || ta.unmapped[p.Metric] > 0 {
			ta.unmapped[p.Metric]++
		}
		return false
	}
	if cat == "Array" {
		id = ta.id // the array's own serial, as the REST Array category names it
	}
	ts := time.Unix(0, p.Time).UTC()
	v, ok := ta.value(p, cat, id, field)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return true // mapped (a counter's first point, or no number): nothing to keep
	}
	v = convertUnit(field, p, v)
	if !ta.newest.IsZero() && ts.Before(ta.newest.Add(-telKeep)) {
		return true // older than the hub keeps
	}
	switch {
	case ta.newest.IsZero():
	case ts.After(ta.newest):
		if d := ts.Sub(ta.newest); d >= 10*time.Second && d <= 30*time.Minute {
			ta.step = d // the array's own interval
		}
	}
	if ts.After(ta.newest) {
		ta.newest = ts
	}
	// since: the oldest source time of the unbroken stream, taken from the
	// push that (re)started it (its points may come in any order).
	if ta.since.IsZero() {
		ta.since, ta.sinceRecv = ts, ta.lastRecv
	} else if ts.Before(ta.since) && ta.sinceRecv.Equal(ta.lastRecv) {
		ta.since = ts
	}
	ta.points++
	ta.cats[cat] = true
	byID := ta.rows[cat]
	if byID == nil {
		byID = map[string]map[int64]map[string]float64{}
		ta.rows[cat] = byID
	}
	byTS := byID[id]
	if byTS == nil {
		byTS = map[int64]map[string]float64{}
		byID[id] = byTS
	}
	row := byTS[ts.UnixMilli()]
	if row == nil {
		row = map[string]float64{}
		byTS[ts.UnixMilli()] = row
	}
	row[field] = v
	return true
}

// value: the gauge, or the per-second rate of a sum.
func (ta *telArray) value(p otlp.Point, cat, id, field string) (float64, bool) {
	if p.Kind != otlp.Sum {
		return p.Value, true
	}
	if !p.Cumulative { // delta: the count over [start, time]
		d := float64(p.Time-p.Start) / 1e9
		if p.Start == 0 || d <= 0 {
			d = ta.stepOr(5 * time.Minute).Seconds()
		}
		return p.Value / d, true
	}
	k := cat + "\x00" + id + "\x00" + field
	prev, had := ta.counters[k]
	ta.counters[k] = counter{t: p.Time, start: p.Start, v: p.Value}
	if !had || p.Time <= prev.t || p.Value < prev.v || (p.Start != 0 && prev.start != 0 && p.Start != prev.start) {
		return 0, false // first point, an old one, or a reset: no rate yet
	}
	return (p.Value - prev.v) / (float64(p.Time-prev.t) / 1e9), true
}

// prune drops rows older than the hub keeps (at most once a minute).
func (ta *telArray) prune() {
	if time.Since(ta.prunedAt) < time.Minute || ta.newest.IsZero() {
		return
	}
	ta.prunedAt = time.Now()
	cut := ta.newest.Add(-telKeep).UnixMilli()
	for cat, byID := range ta.rows {
		for id, byTS := range byID {
			for ms := range byTS {
				if ms < cut {
					delete(byTS, ms)
				}
			}
			if len(byTS) == 0 {
				delete(byID, id)
			}
		}
		if len(byID) == 0 {
			delete(ta.rows, cat)
		}
	}
	if s := time.UnixMilli(cut).UTC(); ta.since.Before(s) {
		ta.since = s
	}
	for k, c := range ta.counters {
		if c.t < cut*int64(time.Millisecond)-int64(telKeep) {
			delete(ta.counters, k)
		}
	}
}

// Status of one array's stream (false: never seen).
func (t *Telemetry) Status(array string) (TelStatus, bool) {
	if t == nil {
		return TelStatus{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ta := t.arrays[canonArray(array)]
	if ta == nil {
		return TelStatus{}, false
	}
	return ta.status(), true
}

// All is the status of every array that streamed, by id.
func (t *Telemetry) All() []TelStatus {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]TelStatus, 0, len(t.arrays))
	for _, ta := range t.arrays {
		out = append(out, ta.status())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Array < out[j].Array })
	return out
}

func (ta *telArray) status() TelStatus {
	s := TelStatus{Array: ta.id, FirstRecv: ta.firstRecv, LastRecv: ta.lastRecv, Since: ta.since, Newest: ta.newest, Step: ta.step, Points: ta.points}
	for c := range ta.cats {
		s.Cats = append(s.Cats, c)
	}
	slices.Sort(s.Cats)
	type kv struct {
		k string
		n int
	}
	var um []kv
	for k, n := range ta.unmapped {
		um = append(um, kv{k, n})
	}
	sort.Slice(um, func(i, j int) bool { return um[i].n > um[j].n || um[i].n == um[j].n && um[i].k < um[j].k })
	for i := 0; i < len(um) && i < 10; i++ {
		s.Unmapped = append(s.Unmapped, um[i].k)
	}
	return s
}

// take returns, per category the stream carried, the rows newer than
// after(cat) as a REST-shaped answer, and forgets rows at or before it
// (already stored). A category the stream carried with nothing new is
// present and empty: nothing to write this cycle, and no REST read either.
func (t *Telemetry) take(array string, after func(cat string) time.Time) map[string]CategoryMetrics {
	t.mu.Lock()
	defer t.mu.Unlock()
	ta := t.arrays[canonArray(array)]
	if ta == nil {
		return nil
	}
	out := map[string]CategoryMetrics{}
	for cat := range ta.cats {
		cut := after(cat).UnixMilli()
		m := CategoryMetrics{ID: cat}
		byID := ta.rows[cat]
		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			byTS := byID[id]
			tss := make([]int64, 0, len(byTS))
			for ms := range byTS {
				if ms <= cut {
					delete(byTS, ms) // stored already
					continue
				}
				tss = append(tss, ms)
			}
			if len(byTS) == 0 {
				delete(byID, id)
			}
			if len(tss) == 0 {
				continue
			}
			slices.Sort(tss)
			inst := metricInstance{ID: id}
			for _, ms := range tss {
				row := map[string]json.RawMessage{"timestamp": json.RawMessage(strconv.FormatInt(ms, 10))}
				for f, v := range byTS[ms] {
					row[f] = json.RawMessage(strconv.FormatFloat(v, 'g', -1, 64))
				}
				inst.Metrics = append(inst.Metrics, row)
			}
			m.MetricInstances = append(m.MetricInstances, inst)
		}
		out[cat] = m
	}
	return out
}

// canonArray: "000197900123" and "197900123" are one array.
func canonArray(s string) string {
	s = strings.TrimSpace(s)
	if t := strings.TrimLeft(s, "0"); t != "" && strings.Trim(s, "0123456789") == "" {
		return t
	}
	return strings.ToUpper(s)
}

// ---------- mapping ----------

// normKey: lower case letters and digits only ("powermax.storage_group.id" -> "powermaxstoragegroupid").
func normKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// vendorPrefixes are left off attribute keys and metric names.
var vendorPrefixes = []string{"dell", "emc", "powermaxos", "powermax", "pmax", "performance", "perf"}

func stripVendor(k string) string {
	for again := true; again; {
		again = false
		for _, p := range vendorPrefixes {
			if strings.HasPrefix(k, p) && len(k) > len(p) {
				k, again = k[len(p):], true
			}
		}
	}
	return k
}

// attrOf finds the first attribute (the point's, then the resource's) whose
// key is one of keys, compared as normKey without vendor prefixes.
func attrOf(p otlp.Point, keys ...string) string {
	for _, m := range []map[string]string{p.Attrs, p.Resource} {
		for k, v := range m {
			nk := stripVendor(normKey(k))
			if slices.Contains(keys, nk) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

var arrayKeys = []string{"symmetrixid", "symmid", "arrayid", "array", "arrayserial", "sid", "serial", "serialnumber", "systemid", "system", "storagesystemid"}

// arrayOf names the point's array.
func (t *Telemetry) arrayOf(p otlp.Point) string {
	if t.ArrayAttr != "" {
		if v := p.Attrs[t.ArrayAttr]; v != "" {
			return v
		}
		if v := p.Resource[t.ArrayAttr]; v != "" {
			return v
		}
	}
	if v := attrOf(p, arrayKeys...); v != "" {
		return v
	}
	// service.instance.id holding a serial (digits only, 9 or more).
	for _, m := range []map[string]string{p.Resource, p.Attrs} {
		if v := strings.TrimSpace(m["service.instance.id"]); len(v) >= 9 && strings.Trim(v, "0123456789") == "" {
			return v
		}
	}
	return ""
}

// catNames: metric name prefixes and category attribute values, normalized
// with "_" kept between words, to the REST category.
var catNames = []struct {
	names []string
	cat   string
}{
	{[]string{"storage_group", "storagegroup", "sg"}, "StorageGroup"},
	{[]string{"fe_port", "feport", "front_end_port", "frontend_port", "fa_port"}, "FEPort"},
	{[]string{"fe_director", "fedirector", "front_end_director", "frontend_director"}, "FEDirector"},
	{[]string{"be_director", "bedirector", "back_end_director", "backend_director"}, "BEDirector"},
	{[]string{"rdf_director", "rdfdirector"}, "RDFDirector"},
	{[]string{"disk_group", "diskgroup"}, "DiskGroup"},
	{[]string{"storage_resource_pool", "srp"}, "SRP"},
	{[]string{"rdfa", "rdf_a", "srdf_a"}, "RDFA"},
	{[]string{"rdfs", "rdf_s", "srdf_s"}, "RDFS"},
	{[]string{"array", "system", "symmetrix"}, "Array"},
	{[]string{"volume", "device"}, "Volume"},
}

// snakeName: lower case, every other character an "_", no doubles.
func snakeName(s string) string {
	var b strings.Builder
	us := true
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			us = false
		} else if !us {
			b.WriteByte('_')
			us = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

// splitCategory finds the category in a metric name; leaf is the rest.
func splitCategory(name string) (cat, leaf string) {
	n := snakeName(name)
	for again := true; again; { // vendor words in front: dell_powermax_..., pmax_...
		again = false
		for _, p := range vendorPrefixes {
			if strings.HasPrefix(n, p+"_") {
				n, again = n[len(p)+1:], true
			}
		}
	}
	best := ""
	for _, c := range catNames {
		for _, x := range c.names {
			if strings.HasPrefix(n, x+"_") && len(x) > len(best) {
				best, cat = x, c.cat
			}
		}
	}
	if cat == "" {
		return "", n
	}
	return cat, n[len(best)+1:]
}

func catFromValue(v string) string {
	n := snakeName(v)
	nk := normKey(v)
	for _, c := range catNames {
		for _, x := range c.names {
			if n == x || nk == strings.ReplaceAll(x, "_", "") {
				return c.cat
			}
		}
	}
	return ""
}

// idKeys: attributes that name the component of a category.
var idKeys = map[string][]string{
	"StorageGroup": {"storagegroup", "storagegroupid", "storagegroupname", "sg", "sgid", "sgname"},
	"FEDirector":   {"fedirector", "fedirectorid", "director", "directorid", "dir", "dirid"},
	"BEDirector":   {"bedirector", "bedirectorid", "director", "directorid", "dir", "dirid"},
	"RDFDirector":  {"rdfdirector", "rdfdirectorid", "director", "directorid", "dir", "dirid"},
	"SRP":          {"srp", "srpid", "srpname", "storageresourcepool", "pool", "poolid"},
	"DiskGroup":    {"diskgroup", "diskgroupid", "diskgroupname", "dg", "dgid"},
	"RDFA":         {"rdfgroup", "rdfgroupid", "rdfgroupnumber", "rdfg", "rdfgroupname"},
	"RDFS":         {"rdfgroup", "rdfgroupid", "rdfgroupnumber", "rdfg", "rdfgroupname"},
}

var genericIDKeys = []string{"id", "instanceid", "componentid", "objectid", "name", "componentname"}

// componentID names the component of the point within its category.
func componentID(p otlp.Point, cat string) string {
	switch cat {
	case "Array":
		return "" // the array itself: filled in by the caller
	case "FEPort":
		port := attrOf(p, "feport", "feportid", "portid", "port", "portnumber", "dirport", "directorport")
		if strings.Contains(port, ":") {
			return port
		}
		dir := attrOf(p, "fedirector", "fedirectorid", "director", "directorid", "dir", "dirid")
		if dir != "" && port != "" {
			return dir + ":" + port
		}
		return attrOf(p, genericIDKeys...)
	}
	if v := attrOf(p, idKeys[cat]...); v != "" {
		return v
	}
	return attrOf(p, genericIDKeys...)
}

// fieldVocab: normKey -> the REST field name, from every field the poller stores.
var fieldVocab = func() map[string]string {
	m := map[string]string{}
	add := func(fs ...string) {
		for _, f := range fs {
			if _, ok := m[normKey(f)]; !ok {
				m[normKey(f)] = f
			}
		}
	}
	for _, fs := range CategoryKeep {
		add(fs...)
	}
	for _, ks := range []map[string][]string{SGDeepKeys, ArrayDeepKeys, BEDirKeys, DiskGroupKeys, RDFDirKeys, ArrayWPKeys, RDFSKeys} {
		for _, fs := range ks {
			add(fs...)
		}
	}
	add(sgReadParts...)
	add(FEPortDeep...)
	add(rdfaFields...)
	return m
}()

// rdfaFields: what rdfaLag reads (seconds, as REST sends them).
var rdfaFields = []string{"TimeSinceLastSwitch", "TimeSinceLastCycleSwitch", "DurationOfLastCycle", "LastCycleDuration", "AvgCycleTime", "AverageCycleTime"}

// fieldAlias: other spellings (normKey of the leaf, units stripped) ->
// REST fields, the first one the category stores wins.
var fieldAlias = map[string][]string{
	"latency":          {"ResponseTime"},
	"responsetime":     {"ResponseTime"},
	"avgresponsetime":  {"ResponseTime"},
	"readlatency":      {"ReadResponseTime"},
	"writelatency":     {"WriteResponseTime"},
	"iops":             {"HostIOs", "IOs"},
	"ios":              {"HostIOs", "IOs"},
	"iorate":           {"HostIOs", "IOs"},
	"hostiops":         {"HostIOs"},
	"readiops":         {"HostReads"},
	"readios":          {"HostReads"},
	"reads":            {"HostReads"},
	"writeiops":        {"HostWrites"},
	"writeios":         {"HostWrites"},
	"writes":           {"HostWrites"},
	"throughput":       {"HostMBs", "MBs"},
	"bandwidth":        {"HostMBs", "MBs"},
	"bw":               {"HostMBs", "MBs"},
	"mbs":              {"HostMBs", "MBs"},
	"mbps":             {"HostMBs", "MBs"},
	"hostbandwidth":    {"HostMBs"},
	"readbw":           {"MBRead"},
	"readthroughput":   {"MBRead"},
	"readbandwidth":    {"MBRead"},
	"writebw":          {"MBWritten"},
	"writethroughput":  {"MBWritten"},
	"writebandwidth":   {"MBWritten"},
	"busy":             {"PercentBusy"},
	"utilization":      {"PercentBusy"},
	"busypercent":      {"PercentBusy"},
	"utilizationratio": {"PercentBusy"},
	"queuedepth":       {"QueueDepthUtilization"},
	"readhit":          {"PercentReadHit"},
	"readhitpercent":   {"PercentReadHit"},
	"writepending":     {"WPCount"},
	"cachewppercent":   {"PercentCacheWP"},
}

// unitSuffixes are left off a leaf before it is looked up.
var unitSuffixes = []string{"_total", "_per_second", "_per_sec", "_ps", "_milliseconds", "_millisecond", "_ms",
	"_microseconds", "_us", "_seconds", "_second", "_megabytes", "_mb", "_bytes", "_percent", "_pct", "_ratio", "_count", "_avg", "_average"}

func stripUnits(leaf string) (string, []string) {
	var cut []string
	for again := true; again; {
		again = false
		for _, s := range unitSuffixes {
			if strings.HasSuffix(leaf, s) && len(leaf) > len(s) {
				leaf, again = leaf[:len(leaf)-len(s)], true
				cut = append(cut, s)
			}
		}
	}
	return leaf, cut
}

// mapPoint places one point: REST category, component id and field.
// Points of the devices (Volume) are not placed: per-device numbers stay
// with the REST device read (docs/powermax-telemetry.md).
func mapPoint(p otlp.Point) (cat, id, field string, ok bool) {
	cat, leaf := splitCategory(p.Metric)
	if cat == "" {
		cat = catFromValue(attrOf(p, "category", "component", "componenttype", "objecttype", "resourcetype", "type", "metriccategory"))
	}
	if cat == "" || cat == "Volume" || leaf == "" {
		return "", "", "", false
	}
	field = restField(cat, leaf)
	if field == "" {
		return "", "", "", false
	}
	id = componentID(p, cat)
	if cat == "Array" {
		id = "-" // the array itself: telArray.add names it
	}
	if id == "" {
		return "", "", "", false
	}
	return cat, id, field, true
}

// restField is the REST field for a leaf of a category, "" when unknown.
func restField(cat, leaf string) string {
	try := func(k string) string {
		if f, ok := fieldVocab[k]; ok {
			return f
		}
		if alts, ok := fieldAlias[k]; ok {
			for _, a := range alts {
				if keepField(cat, a) || inDeep(cat, a) {
					return a
				}
			}
			return alts[0]
		}
		return ""
	}
	// The whole leaf first, then without its unit words, then without its
	// first words ("io_response_time" -> "response_time").
	for l := leaf; l != ""; {
		if f := try(normKey(l)); f != "" {
			return f
		}
		if base, _ := stripUnits(l); base != l {
			if f := try(normKey(base)); f != "" {
				return f
			}
		}
		_, rest, ok := strings.Cut(l, "_")
		if !ok {
			break
		}
		l = rest
	}
	return ""
}

func inDeep(cat, f string) bool {
	for _, alts := range deepKeys(cat) {
		if slices.ContainsFunc(alts, func(x string) bool { return strings.EqualFold(x, f) }) {
			return true
		}
	}
	return false
}

// convertUnit turns seconds and microseconds into ms (response times) and
// bytes into MB (Unisphere's MB: 1,048,576 bytes) by the point's unit or name.
func convertUnit(field string, p otlp.Point, v float64) float64 {
	_, cut := stripUnits(snakeName(p.Metric))
	unit := strings.TrimSpace(p.Unit)
	lf := strings.ToLower(field)
	switch {
	case strings.Contains(lf, "responsetime") || strings.Contains(lf, "servicetime") || strings.Contains(lf, "delay"):
		switch {
		case unit == "s" || slices.Contains(cut, "_seconds") || slices.Contains(cut, "_second"):
			return v * 1000
		case unit == "us" || slices.Contains(cut, "_microseconds") || slices.Contains(cut, "_us"):
			return v / 1000
		}
	case strings.Contains(lf, "mb"):
		if strings.HasPrefix(unit, "By") || slices.Contains(cut, "_bytes") {
			return v / (1 << 20)
		}
	case strings.HasPrefix(lf, "percent") && unit == "1":
		if v <= 1 { // a ratio 0..1
			return v * 100
		}
	}
	return v
}

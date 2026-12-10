package ontaprest

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Performance numbers come as cumulative counters. ONTAP 9.11+ serves them
// from the counter manager tables (api/cluster/counter/tables/<table>/rows,
// what Harvest's RestPerf reads), with a schema saying how each one is
// cooked: rate (per second), delta, raw, average (over a base counter) or
// percent. Older releases (9.7+) carry cumulative "statistics" on the objects
// themselves (iops_raw, latency_raw, throughput_raw); they are read into the
// same rows under the counter names below, so one cooking serves both.

// counterSchema is one counter of a table.
type counterSchema struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // rate, delta, raw, average, percent, string
	Unit        string `json:"unit"`
	Denominator struct {
		Name string `json:"name"`
	} `json:"denominator"`
}

type tableSchema struct {
	Name     string          `json:"name"`
	Counters []counterSchema `json:"counter_schemas"`
}

// row is one instance of a table at one read: its properties and the raw
// counter values (strings for string counters such as link.speed). An
// array counter's elements are kept as "<counter>#<label>".
type row struct {
	ID      string
	Props   map[string]string
	Vals    map[string]float64
	Strs    map[string]string
	Partial bool
}

// snap is one read of a table.
type snap struct {
	Rows map[string]*row
	At   time.Time // server time (Date of the last page)
	Mono time.Time // local receive time, for the interval
}

// counterRec is a row of /rows.
type counterRec struct {
	ID         string `json:"id"`
	Properties []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	} `json:"properties"`
	Counters []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
		// Array counters (domain_busy, cp_count, cp_phase_times): one value per label.
		Values []json.RawMessage `json:"values"`
		Labels []string          `json:"labels"`
	} `json:"counters"`
	Aggregation *struct {
		Complete *bool `json:"complete"`
	} `json:"aggregation"`
}

func rawString(b json.RawMessage) string {
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	return strings.Trim(string(b), `"`)
}

func rawNumber(b json.RawMessage) (float64, bool) {
	var n json.Number
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if d.Decode(&n) != nil {
		var s string
		if json.Unmarshal(b, &s) != nil {
			return 0, false
		}
		n = json.Number(s)
	}
	f, err := n.Float64()
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

const pathTables = "/api/cluster/counter/tables/"

// readSchema reads a table's counter schemas (once; they do not change).
func (c *Client) readSchema(ctx context.Context, table string) (map[string]counterSchema, error) {
	p := pathTables + table
	if c.isMissingPath(p) {
		return nil, errNotHere
	}
	ts, _, err := get[tableSchema](ctx, c, p+"?fields=counter_schemas")
	if err != nil {
		if isMissing(err) {
			c.setMissing(p)
			return nil, fmt.Errorf("%s: %w", p, errNotHere)
		}
		return nil, err
	}
	out := map[string]counterSchema{}
	for _, s := range ts.Counters {
		out[s.Name] = s
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no counter schemas", p)
	}
	return out, nil
}

// readRows reads the rows of a table with only the named counters.
func (c *Client) readRows(ctx context.Context, table string, counters []string) (*snap, error) {
	p := pathTables + table + "/rows"
	if c.isMissingPath(pathTables + table) {
		return nil, errNotHere
	}
	q := url.Values{}
	q.Set("fields", "id,properties,counters")
	q.Set("counters.name", strings.Join(counters, "|"))
	q.Set("max_records", strconv.Itoa(max(c.src.ONTAP.MaxRecords, 1)))
	q.Set("return_records", "true")
	q.Set("return_timeout", "120")
	recs, at, err := pages[counterRec](ctx, c, p+"?"+q.Encode())
	if err != nil {
		if isMissing(err) {
			c.setMissing(pathTables + table)
			return nil, fmt.Errorf("%s: %w", p, errNotHere)
		}
		return nil, err
	}
	s := &snap{Rows: make(map[string]*row, len(recs)), At: at, Mono: c.now()}
	for _, r := range recs {
		rw := &row{ID: r.ID, Props: map[string]string{}, Vals: map[string]float64{}, Strs: map[string]string{}}
		for _, pr := range r.Properties {
			rw.Props[pr.Name] = rawString(pr.Value)
		}
		for _, ct := range r.Counters {
			if len(ct.Value) == 0 {
				// A one-dimensional array (domain_busy{idle,kahuna,...}): one value
				// per label. Two-dimensional ones (histograms) are not used.
				if len(ct.Values) > 0 && len(ct.Values) == len(ct.Labels) {
					for i, lb := range ct.Labels {
						if f, ok := rawNumber(ct.Values[i]); ok {
							rw.Vals[ct.Name+arraySep+lb] = f
						}
					}
				}
				continue
			}
			if ct.Value[0] == '"' { // a string counter (link.speed: "32000000" or "auto"), or a number as text
				rw.Strs[ct.Name] = rawString(ct.Value)
				if f, ok := rawNumber(ct.Value); ok {
					rw.Vals[ct.Name] = f
				}
				continue
			}
			if f, ok := rawNumber(ct.Value); ok {
				rw.Vals[ct.Name] = f
			} else {
				rw.Strs[ct.Name] = rawString(ct.Value)
			}
		}
		if r.Aggregation != nil && r.Aggregation.Complete != nil && !*r.Aggregation.Complete {
			rw.Partial = true
		}
		s.Rows[r.ID] = rw
	}
	return s, nil
}

// arraySep joins an array counter's name and an element's label in row.Vals.
const arraySep = "#"

// harvestPollSeconds: Harvest's RestPerf reads every minute (conf/restperf/
// default.yaml data: 1m), so its delta counters (cp_count, the fcp error
// counts) are per minute. A direct read 5 minutes apart scales its delta to
// that, so the series mean the same thing whichever way a cluster is read.
const harvestPollSeconds = 60

// latencyIOReqd: below this many operations a second, an average latency is
// 0, as Harvest does (latency_io_reqd, default 5): a few operations make
// meaningless averages.
const latencyIOReqd = 5

// cook turns two reads of a row into values per counter, per the schema.
// Counters that went down (a reset, a takeover) or have no previous value
// give nothing. dt is in seconds.
func cook(prev, cur *row, schema map[string]counterSchema, want []string, dt float64) map[string]float64 {
	out := map[string]float64{}
	if cur == nil || dt <= 0 {
		return out
	}
	delta := func(n string) (float64, bool) {
		if prev == nil {
			return 0, false
		}
		a, ok1 := prev.Vals[n]
		b, ok2 := cur.Vals[n]
		if !ok1 || !ok2 || b < a {
			return 0, false
		}
		return b - a, true
	}
	one := func(n string, s counterSchema) {
		switch s.Type {
		case "raw":
			if v, ok := cur.Vals[n]; ok {
				out[n] = v
			}
		case "rate":
			if d, ok := delta(n); ok {
				out[n] = d / dt
			}
		case "delta":
			if d, ok := delta(n); ok {
				out[n] = d * harvestPollSeconds / dt
			}
		case "average", "percent":
			d, ok1 := delta(n)
			b, ok2 := delta(s.Denominator.Name)
			if !ok1 || !ok2 {
				return
			}
			// optimal_point.latency's base (optimal_point.samples) is always a
			// few: Harvest makes the same exception.
			if (strings.HasSuffix(n, "latency") || strings.HasSuffix(n, "_time")) && n != "optimal_point.latency" {
				if b < latencyIOReqd*dt {
					out[n] = 0
					return
				}
			}
			if b == 0 {
				return
			}
			v := d / b
			if s.Type == "percent" {
				v *= 100
			}
			out[n] = v
		}
	}
	for _, n := range want {
		s, ok := schema[n]
		if !ok {
			continue
		}
		if _, ok := cur.Vals[n]; ok {
			one(n, s)
			continue
		}
		// An array counter: each element cooks alone, over the same base.
		pre := n + arraySep
		for k := range cur.Vals {
			if strings.HasPrefix(k, pre) {
				one(k, s)
			}
		}
	}
	return out
}

// need lists want plus every base counter the schema needs for them. A
// counter this release's schema does not have is not asked (an older
// release without average_processor_busy_percent answers the rest).
func need(schema map[string]counterSchema, want []string) []string {
	out := slices.DeleteFunc(slices.Clone(want), func(n string) bool { _, ok := schema[n]; return !ok })
	for _, n := range want {
		if d := schema[n].Denominator.Name; d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// tableRead is one table the cycle reads: which counters, how cooked.
type tableRead struct {
	Table string
	Want  []string // counters to cook
	Raw   []string // extra counters read as they are (strings such as link.speed)
	// NoBase: the caller cooks the raw deltas itself; base counters are not asked.
	NoBase bool
}

var perfTables = []tableRead{
	{Table: "lun", Want: []string{"average_read_latency", "average_write_latency", "read_ops", "write_ops", "read_data", "write_data", "remote_ops", "queue_full", "write_partial_blocks"}},
	{Table: "namespace", Want: []string{"average_read_latency", "average_write_latency", "read_ops", "write_ops", "read_data", "write_data"}},
	{Table: "volume", Want: []string{"total_ops", "total_read_ops", "total_write_ops", "read_latency", "write_latency", "average_latency", "bytes_read", "bytes_written"}},
	{Table: "fcp_lif", Want: []string{"average_latency", "average_read_latency", "average_write_latency", "read_data", "write_data", "read_ops", "write_ops", "total_ops"}},
	{Table: "fcp", Want: []string{"read_data", "write_data", "threshold_full", "total_ops",
		"invalid.crc", "invalid.transmission_word", "link_failure", "loss_of_sync", "loss_of_signal"}, Raw: []string{"link.speed"}},
	{Table: "system:node", Want: []string{"cpu_busy", "average_processor_busy_percent", "domain_busy"}},
	// Inside the node (internal/api/diagnose_ontap_deep.go), Harvest's WAFL and
	// Disk templates: consistency points per node, disk busy per disk (the
	// aggregate's mean and max are made here, as Harvest's Aggregator and Max).
	{Table: "wafl", Want: []string{"cp_count", "cp_phase_times", "total_cp_util"}},
	{Table: "disk:constituent", Want: []string{"disk_busy_percent"}},
	// Headroom (internal/api/netapp_pressure.go): where the aggregate or node
	// CPU sits against its optimal point, its latency there, and the EWMAs.
	{Table: "headroom_aggregate", Want: headroomWant},
	{Table: "headroom_cpu", Want: headroomWant},
}

// headroomWant: the headroom counters Harvest's resource_headroom_* templates read (but ops).
var headroomWant = []string{"current_utilization", "current_latency", "optimal_point.utilization", "optimal_point.latency",
	"optimal_point.confidence_factor", "ewma.hourly", "ewma.daily"}

// qosTables: the per-volume workload ops and the delay centers per workload.
var (
	qosVolume = tableRead{Table: "qos_volume", Want: []string{"ops"}, NoBase: true}
	qosDetail = tableRead{Table: "qos_detail_volume", Want: []string{"service_time", "wait_time"}, NoBase: true}
)

// statistics fallback (ONTAP 9.7 to 9.10: no counter manager over REST).

type statsBlock struct {
	Timestamp string `json:"timestamp"`
	Status    string `json:"status"`
	IOPSRaw   struct {
		Read  *float64 `json:"read"`
		Write *float64 `json:"write"`
		Other *float64 `json:"other"`
		Total *float64 `json:"total"`
	} `json:"iops_raw"`
	LatencyRaw struct {
		Read  *float64 `json:"read"`
		Write *float64 `json:"write"`
		Other *float64 `json:"other"`
		Total *float64 `json:"total"`
	} `json:"latency_raw"`
	ThroughputRaw struct {
		Read  *float64 `json:"read"`
		Write *float64 `json:"write"`
		Other *float64 `json:"other"`
		Total *float64 `json:"total"`
	} `json:"throughput_raw"`
	ProcessorUtilizationRaw  *float64 `json:"processor_utilization_raw"`
	ProcessorUtilizationBase *float64 `json:"processor_utilization_base"`
}

type statsRec struct {
	Name     string `json:"name"`
	UUID     string `json:"uuid"`
	SVM      named  `json:"svm"`
	Node     named  `json:"node"`
	Location struct {
		Volume named `json:"volume"`
		Node   named `json:"node"`
		Port   named `json:"port"`
	} `json:"location"`
	Speed struct {
		Negotiated *float64 `json:"negotiated"`
	} `json:"speed"`
	Statistics statsBlock `json:"statistics"`
}

// statsSchema: how the statistics rows' counters cook (latency in microseconds).
var statsSchema = map[string]counterSchema{
	"read_ops": {Name: "read_ops", Type: "rate"}, "write_ops": {Name: "write_ops", Type: "rate"},
	"other_ops": {Name: "other_ops", Type: "rate"}, "total_ops": {Name: "total_ops", Type: "rate"},
	"read_data": {Name: "read_data", Type: "rate"}, "write_data": {Name: "write_data", Type: "rate"},
	"average_read_latency":  sch("average_read_latency", "average", "read_ops"),
	"average_write_latency": sch("average_write_latency", "average", "write_ops"),
	"average_latency":       sch("average_latency", "average", "total_ops"),
	// processor_utilization is KeyPerf's avg_processor_busy (Harvest
	// conf/keyperf/9.15.0/system_node.yaml): 9.8 has no cpu_busy.
	"average_processor_busy_percent": sch("average_processor_busy_percent", "percent", "cpu_base"),
	"cpu_base":                       {Name: "cpu_base", Type: "delta"},
}

func sch(name, typ, den string) counterSchema {
	s := counterSchema{Name: name, Type: typ}
	s.Denominator.Name = den
	return s
}

func statsRow(id string, props map[string]string, st statsBlock) *row {
	r := &row{ID: id, Props: props, Vals: map[string]float64{}, Strs: map[string]string{}}
	set := func(k string, v *float64) {
		if v != nil {
			r.Vals[k] = *v
		}
	}
	set("read_ops", st.IOPSRaw.Read)
	set("write_ops", st.IOPSRaw.Write)
	set("other_ops", st.IOPSRaw.Other)
	set("total_ops", st.IOPSRaw.Total)
	set("average_read_latency", st.LatencyRaw.Read)
	set("average_write_latency", st.LatencyRaw.Write)
	set("average_latency", st.LatencyRaw.Total)
	set("read_data", st.ThroughputRaw.Read)
	set("write_data", st.ThroughputRaw.Write)
	set("average_processor_busy_percent", st.ProcessorUtilizationRaw)
	set("cpu_base", st.ProcessorUtilizationBase)
	return r
}

// statsPaths: the objects whose statistics stand in for a table.
var statsPaths = map[string]struct {
	path   string
	fields []string
}{
	"lun":         {pathLUNs, []string{"name", "uuid", "svm.name", "location.volume.name"}},
	"namespace":   {pathNamespaces, []string{"name", "uuid", "svm.name", "location.volume.name"}},
	"volume":      {pathVolumes, []string{"name", "uuid", "svm.name"}},
	"fcp_lif":     {pathFCLIFs, []string{"name", "uuid", "svm.name", "location.node.name", "location.port.name"}},
	"fcp":         {pathFCPorts, []string{"name", "uuid", "node.name", "speed.negotiated"}},
	"system:node": {pathNodes, []string{"name", "uuid"}},
}

// readStats reads one object list's statistics as table rows.
func (c *Client) readStats(ctx context.Context, table string) (*snap, error) {
	sp, ok := statsPaths[table]
	if !ok {
		return nil, errNotHere
	}
	st := []string{"statistics.timestamp", "statistics.iops_raw", "statistics.latency_raw", "statistics.throughput_raw"}
	if table == "system:node" {
		st = []string{"statistics.timestamp", "statistics.processor_utilization_raw", "statistics.processor_utilization_base"}
	}
	if table == "fcp" {
		st = []string{"statistics.timestamp", "statistics.throughput_raw"}
	}
	recs, _, at, err := list[statsRec](ctx, c, sp.path, sp.fields, st, nil)
	if err != nil {
		return nil, err
	}
	s := &snap{Rows: map[string]*row{}, At: at, Mono: c.now()}
	for _, r := range recs {
		props := map[string]string{"name": r.Name, "svm.name": r.SVM.Name, "node.name": cmpOr(r.Node.Name, r.Location.Node.Name),
			"volume": r.Location.Volume.Name, "port": r.Location.Port.Name}
		rw := statsRow(cmpOr(r.UUID, r.SVM.Name+":"+r.Name), props, r.Statistics)
		if r.Speed.Negotiated != nil { // Gbit/s; as kbit/s, the unit of the counter table's link.speed
			rw.Strs["link.speed"] = strconv.FormatFloat(*r.Speed.Negotiated*1e6, 'f', -1, 64)
		}
		if len(rw.Vals) == 0 {
			continue
		}
		s.Rows[rw.ID] = rw
	}
	if len(s.Rows) == 0 && len(recs) > 0 {
		return nil, fmt.Errorf("%s: no statistics in the answer: %w", sp.path, errNotHere)
	}
	return s, nil
}

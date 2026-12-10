package mds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// SAN Analytics (MDS 32G/64G ports, NX-OS 8.2+, "feature analytics" and
// "analytics type fc-scsi" on the ports) counts every initiator-target-LUN
// conversation it sees. SANset reads it with pull queries only:
//
//   - hourly, with the inventory: which ports have analytics
//     (select port from fc-scsi.logical_port);
//   - every cycle: initiator-target (IT) flow totals, one query per side.
//
// It never sends "clear" (zeroes the counters) or "differential" (moves the
// baseline that NDFC SAN Insights relies on); config.SafeShow refuses both.
// Per-LUN (ITL) rows are read on demand only: a fabric has hundreds of
// thousands of them, too many series to store every 5 minutes.
// Field names follow Cisco's ShowAnalytics script (github.com/Cisco-SAN/ShowAnalytics);
// times are microseconds and every metric is a running total.

const (
	queryPorts = "show analytics query 'select port from fc-scsi.logical_port'"
	flowCols   = "port,vsan,initiator_id,target_id,total_read_io_count,total_write_io_count," +
		"total_time_metric_based_read_io_count,total_time_metric_based_write_io_count,total_read_io_time,total_write_io_time," +
		"total_read_io_initiation_time,total_write_io_initiation_time"
	// flowLimit bounds every IT/ITL query: "limit number" is the last clause of
	// the query grammar (Cisco Live BRKSAN-2883, ciscolive.com/c/dam/r/ciscolive/emea/docs/2020/pdf/BRKSAN-2883.pdf:
	// "select ... from view [where ..] [sort col] [asc|desc] [limit number]").
	// Cisco documents no maximum row count for the pull query itself; 20000 is
	// the default of its own ShowAnalytics --limit (1-20000) and is a GUESS
	// for what one switch answers safely. A reply with this many rows is
	// treated as cut off and reported (analytics_rows_capped), never silent.
	flowLimit = 20000
	itlCols   = flowCols + ",lun,read_io_completion_time_max,write_io_completion_time_max"
)

// FlowSides are the views read every cycle: rows for flows whose initiator,
// or whose target, is on an analytics port of this switch.
var FlowSides = []string{"initiator", "target"}

func flowQuery(side string) string {
	return "show analytics query 'select " + flowCols + " from fc-scsi.scsi_" + side + "_it_flow limit " + strconv.Itoa(flowLimit) + "'"
}

// ITLQuery reads the per-LUN rows of one initiator on one port. The where
// clause takes key fields with "=" only.
func ITLQuery(side, port string, vsan int, initiator string) string {
	return fmt.Sprintf("show analytics query 'select %s from fc-scsi.scsi_%s_itl_flow where port=%s and vsan=%d and initiator_id=%s limit %d'",
		itlCols, side, port, vsan, initiator, flowLimit)
}

// Flow is one row of an IT or ITL view: running totals since the switch
// started counting the flow.
type Flow struct {
	Side                    string // initiator | target: which end is on this switch's analytics port
	Port                    string
	VSAN                    int
	Initiator, Target, LUN  string // FCIDs as 0xNNNNNN; LUN only in ITL rows
	ReadIOs, WriteIOs       float64
	ReadTimeUs, WriteTimeUs float64 // exchange completion time (ECT): command to status
	ReadDALUs, WriteDALUs   float64 // data access latency (DAL): command to first data / transfer-ready, time in the array
	ReadMaxUs, WriteMaxUs   float64 // ITL rows only
}

// DALMs is the average data access latency (reads and writes) since the flow started.
func (f Flow) DALMs() float64 { return avgMs(f.ReadDALUs+f.WriteDALUs, f.ReadIOs+f.WriteIOs) }

// ReadLatencyMs is the average read completion time since the flow started.
func (f Flow) ReadLatencyMs() float64 { return avgMs(f.ReadTimeUs, f.ReadIOs) }

// WriteLatencyMs is the average write completion time since the flow started.
func (f Flow) WriteLatencyMs() float64 { return avgMs(f.WriteTimeUs, f.WriteIOs) }

// DALAvgMs is DALMs, nil when the flow had no I/O (shown as "–", not 0 ms).
func (f Flow) DALAvgMs() *float64 { return AvgMs(f.ReadDALUs+f.WriteDALUs, f.ReadIOs+f.WriteIOs) }

func avgMs(us, n float64) float64 {
	if n <= 0 {
		return 0
	}
	return us / n / 1000
}

// AvgMs is the average in ms, or nil when the flow has no I/Os of that kind
// (no data is not "0 ms").
func AvgMs(us, n float64) *float64 {
	if n <= 0 || us < 0 {
		return nil
	}
	v := us / n / 1000
	return &v
}

// NormLUN turns the LUN a switch prints into the number a host shows. NX-OS
// prints the 8-byte SCSI LUN as "0001-0000-0000-0000" (guide: ShowAnalytics
// samples) or as hex "0x0001000000000000"; a short value is already the number.
// Peripheral addressing (first byte 00) keeps the LUN in byte 1, flat
// addressing (01) in the low 6 bits of byte 0 plus byte 1.
func NormLUN(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return ""
	}
	t = strings.ReplaceAll(strings.TrimPrefix(t, "0x"), "-", "")
	if len(t) != 16 {
		return strings.TrimSpace(s)
	}
	v, err := strconv.ParseUint(t[:4], 16, 16)
	if err != nil {
		return strings.TrimSpace(s)
	}
	switch v >> 14 {
	case 0:
		return strconv.Itoa(int(v & 0xff))
	case 1:
		return strconv.Itoa(int(v & 0x3fff))
	}
	return strings.TrimSpace(s) // extended addressing: show as printed
}

var (
	rePort = regexp.MustCompile(`^(fc|fcoe|port-channel)?[0-9]+(/[0-9]+)*$`)
	reFCID = regexp.MustCompile(`^0x[0-9a-f]{1,6}$`)
)

// parseQuery reads the JSON a "show analytics query" prints:
// {"values": {"1": {"port": "fc1/1", ...}, "2": {...}}}. Values may be
// strings or numbers. Rows come back in key order.
// jsonStarts lists where a JSON object may start in text: each "{" at the
// start of a line first, then every other "{" (at most 16 tries).
func jsonStarts(text string) []int {
	var line, other []int
	for i := 0; i < len(text) && len(line)+len(other) < 16; i++ {
		if text[i] != '{' {
			continue
		}
		k := i - 1
		for k >= 0 && (text[k] == ' ' || text[k] == '\t') {
			k--
		}
		if k < 0 || text[k] == '\n' || text[k] == '\r' {
			line = append(line, i)
		} else {
			other = append(other, i)
		}
	}
	return append(line, other...)
}

func parseQuery(text string) ([]map[string]string, error) {
	text = strings.TrimSpace(text)
	// Some releases print a line before or instead of the JSON ("Table is
	// empty", "Total ..."): read the JSON object wherever it is, and an
	// answer without one as no rows (site 2026-12-09: "invalid character 'T'").
	// A warning before the JSON may hold a brace of its own ("{" in a
	// message, a "%{...}" placeholder), and text may follow it: try each
	// "{" that starts a line first, then the others, and decode one JSON
	// value from there, ignoring what follows.
	var doc struct {
		Values map[string]map[string]any `json:"values"`
	}
	var firstErr error
	found := false
	for _, i := range jsonStarts(text) {
		doc.Values = nil
		if err := json.NewDecoder(strings.NewReader(text[i:])).Decode(&doc); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		found = true
		if doc.Values != nil {
			break // an object without "values" ({} in a warning) may precede the answer
		}
	}
	if !found {
		if firstErr == nil {
			if text != "" && !emptyAnswer(text) {
				return nil, fmt.Errorf("analytics answered text, not JSON: %q", firstLine(text))
			}
			return nil, nil
		}
		return nil, fmt.Errorf("analytics answer: %w", firstErr)
	}
	keys := make([]string, 0, len(doc.Values))
	for k := range doc.Values {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, _ := strconv.Atoi(keys[i])
		b, _ := strconv.Atoi(keys[j])
		return a < b
	})
	rows := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		row := make(map[string]string, len(doc.Values[k]))
		for f, v := range doc.Values[k] {
			row[f] = str(v)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// emptyAnswer: the lines a switch prints for a query with no rows.
func emptyAnswer(t string) bool {
	t = strings.ToLower(t)
	for _, k := range []string{"empty", "no data", "no flow", "no entries", "total number of rows", "0 rows"} {
		if strings.Contains(t, k) {
			return true
		}
	}
	return false
}

// ParsePorts reads the analytics-enabled ports.
func ParsePorts(text string) ([]string, error) {
	rows, err := parseQuery(text)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		if p := r["port"]; p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ParseFlows reads IT or ITL rows of one side.
func ParseFlows(text, side string) ([]Flow, error) {
	rows, err := parseQuery(text)
	if err != nil {
		return nil, err
	}
	f64 := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
	// Rows without the time totals (a release that names them differently,
	// or a view without latency) must not read as "0 ms latency".
	if len(rows) > 0 {
		for _, k := range []string{"total_read_io_time", "total_write_io_time", "total_read_io_initiation_time", "total_write_io_initiation_time"} {
			if _, ok := rows[0][k]; !ok {
				return nil, fmt.Errorf("analytics rows have no %s (fields: %s)", k, fieldList(rows[0]))
			}
		}
	}
	out := make([]Flow, 0, len(rows))
	for _, r := range rows {
		f := Flow{Side: side, Port: NormIface(r["port"]), VSAN: int(f64(r["vsan"])), Initiator: fcid(r["initiator_id"]), Target: fcid(r["target_id"]), LUN: NormLUN(r["lun"]),
			ReadTimeUs: f64(r["total_read_io_time"]), WriteTimeUs: f64(r["total_write_io_time"]),
			ReadDALUs: f64(r["total_read_io_initiation_time"]), WriteDALUs: f64(r["total_write_io_initiation_time"]),
			ReadMaxUs: f64(r["read_io_completion_time_max"]), WriteMaxUs: f64(r["write_io_completion_time_max"])}
		// Since 8.3(2) the time totals cover only the I/Os counted in
		// total_time_metric_based_*; 8.3(1) has only total_*_io_count.
		f.ReadIOs, f.WriteIOs = f64(r["total_read_io_count"]), f64(r["total_write_io_count"])
		if v, ok := r["total_time_metric_based_read_io_count"]; ok {
			f.ReadIOs = f64(v)
		}
		if v, ok := r["total_time_metric_based_write_io_count"]; ok {
			f.WriteIOs = f64(v)
		}
		if f.Port == "" || f.Initiator == "" || f.Target == "" {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

// fcid normalises an FCID to 0xNNNNNN (lower case), the form flogi reports.
func fcid(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 32)
	if err != nil {
		return s
	}
	return fmt.Sprintf("0x%06x", v)
}

// FlowSamples turns IT rows into running-total series. Latency over a
// window is rate(time) / rate(ios), so counter resets (a flow aged out and
// came back) are handled by the query.
func FlowSamples(sw, fabric string, flows []Flow, now time.Time) []metrics.Sample {
	out := make([]metrics.Sample, 0, 6*len(flows))
	for _, f := range flows {
		ls := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric), metrics.L("side", f.Side), metrics.L("port", NormIface(f.Port)),
			metrics.L("vsan", strconv.Itoa(f.VSAN)), metrics.L("initiator", f.Initiator), metrics.L("target", f.Target)}
		out = append(out,
			metrics.NewSample("sanset_mds_flow_read_ios_total", f.ReadIOs, now, ls...),
			metrics.NewSample("sanset_mds_flow_write_ios_total", f.WriteIOs, now, ls...),
			metrics.NewSample("sanset_mds_flow_read_time_us_total", f.ReadTimeUs, now, ls...),
			metrics.NewSample("sanset_mds_flow_write_time_us_total", f.WriteTimeUs, now, ls...),
			metrics.NewSample("sanset_mds_flow_read_dal_us_total", f.ReadDALUs, now, ls...),
			metrics.NewSample("sanset_mds_flow_write_dal_us_total", f.WriteDALUs, now, ls...))
	}
	return out
}

// readAnalytics checks which ports have analytics. A switch without the
// feature answers with a CLI error; that is "not available", not a failure.
func (col *Collector) readAnalytics(ctx context.Context) (ports []string, note string, err error) {
	outs, err := col.c.ShowText(ctx, queryPorts)
	if err != nil {
		return nil, "", err
	}
	// The running config (daily copy) says where analytics is configured: when
	// the query names no port, those ports are tried, and the note quotes what
	// the switch answered so the operator sees why.
	fromCfg := func(why string) ([]string, string, error) {
		// After a restart the daily copy is not read again until tomorrow:
		// the newest kept copy stands in (site: analytics "off" all day after
		// a collector restart or failover).
		if !col.cfgRead && col.Dir != "" {
			if c := LatestConfig(col.Dir, col.c.src.Name); c != nil {
				col.cfgAnalytics, col.cfgRead = AnalyticsPortsFromConfig(c.Text), true
			}
		}
		if len(col.cfgAnalytics) > 0 {
			slog.Info("analytics query named no port; using the ports the running config enables it on",
				"switch", col.c.src.Name, "ports", len(col.cfgAnalytics), "query", why)
			return col.cfgAnalytics, "", nil
		}
		if col.cfgRead {
			why += "; the running config enables analytics on no interface (no \"analytics type\" line)"
		} else if col.c.src.MDS.ReadConfigBackup() && col.Dir != "" {
			why += "; the running config (second opinion) is not read yet: checked again when it is"
		}
		return nil, why, nil
	}
	if outs[0].Err != nil {
		slog.Info("analytics query refused", "switch", col.c.src.Name, "err", outs[0].Err)
		return fromCfg("SAN Analytics query refused: " + Why(outs[0].Err) + " (is feature analytics on, and the account allowed show analytics?)")
	}
	text, _ := outs[0].Body.(string)
	ports, err = ParsePorts(text)
	if err != nil {
		// Not understood: no flows on this switch, said once, not a failed source.
		slog.Info("analytics answer not understood", "switch", col.c.src.Name, "err", err)
		return fromCfg("SAN Analytics answer not understood: " + firstLine(text))
	}
	if len(ports) == 0 {
		if t := strings.TrimSpace(text); t != "" && !strings.Contains(t, "{") {
			return fromCfg("analytics query answered no port (" + firstLine(t) + ")")
		}
		return fromCfg("analytics query answered no port (fc-scsi.logical_port is empty: analytics not on any port, or no SCSI traffic seen yet)")
	}
	return ports, "", nil
}

// PartialError: some of the answers were read, the rest failed.
type PartialError struct{ error }

func (e *PartialError) Unwrap() error { return e.error }

// readFlows reads both sides' IT rows in one call. at is when the switch answered.
func (col *Collector) readFlows(ctx context.Context) (all []Flow, at time.Time, err error) {
	cmds := make([]string, len(FlowSides))
	for i, s := range FlowSides {
		cmds[i] = flowQuery(s)
	}
	outs, err := col.c.ShowText(ctx, cmds...)
	if errors.Is(err, errTooLarge) || errors.Is(err, errOutputCount) {
		// Both sides together are too large for one reply (thousands of
		// flows on a host-facing switch): each side alone, one more call.
		slog.Info("analytics flows too large for one reply, one side per call", "switch", col.c.src.Name, "err", err)
		outs, err = nil, nil
		for _, cmd := range cmds {
			o, e := col.c.ShowText(ctx, cmd)
			if e != nil && !errors.Is(e, errTooLarge) && !errors.Is(e, errOutputCount) {
				return nil, at, e
			}
			if e == nil && len(o) != 1 {
				e = fmt.Errorf("asked 1 query, got %d outputs", len(o))
			}
			if e != nil {
				o = []Output{{Cmd: cmd, Err: e}}
			}
			outs = append(outs, o[0])
		}
	}
	if err != nil {
		return nil, at, err
	}
	var errs []string
	capped := false
	for i, o := range outs {
		at = o.At
		if o.Err != nil {
			errs = append(errs, o.Err.Error())
			continue
		}
		text, _ := o.Body.(string)
		fl, err := ParseFlows(text, FlowSides[i])
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if len(fl) >= flowLimit {
			msg := fmt.Sprintf("%s IT flow query returned %d rows, the limit: flows beyond it are missing", FlowSides[i], len(fl))
			sources.Problem(config.TypeMDS, col.c.src.Name, "analytics_rows_capped", msg)
			errs = append(errs, msg)
			capped = true
		}
		all = append(all, fl...)
	}
	if len(errs) == len(outs) && !capped {
		return nil, at, fmt.Errorf("analytics flows: %s", strings.Join(errs, "; "))
	}
	if capped {
		return all, at, &PartialError{fmt.Errorf("analytics flows: %s", strings.Join(errs, "; "))}
	}
	if len(errs) > 0 {
		// One side read: its flows are kept; the other side is said, not lost silently.
		sources.Problem(config.TypeMDS, col.c.src.Name, "analytics_side_unread", strings.Join(errs, "; "))
		// One side answered: keep its rows, and say which side did not.
		slog.Warn("analytics flows: one side failed", "switch", col.c.src.Name, "err", strings.Join(errs, "; "))
		return all, at, &PartialError{fmt.Errorf("analytics flows: %s", strings.Join(errs, "; "))}
	}
	return all, at, nil
}

// ReadITL reads one initiator's per-LUN rows on one port (on demand).
func (c *Client) ReadITL(ctx context.Context, side, port string, vsan int, initiator string) ([]Flow, error) {
	// The values go inside a quoted query: only port names and FCIDs.
	if !rePort.MatchString(strings.ToLower(port)) || !reFCID.MatchString(fcid(initiator)) || vsan < 1 || vsan > 4093 || (side != "initiator" && side != "target") {
		return nil, fmt.Errorf("not a valid port %q, vsan %d or initiator %q", port, vsan, initiator)
	}
	outs, err := c.ShowText(ctx, ITLQuery(side, port, vsan, fcid(initiator)))
	if err != nil {
		return nil, err
	}
	if outs[0].Err != nil {
		return nil, outs[0].Err
	}
	text, _ := outs[0].Body.(string)
	fl, err := ParseFlows(text, side)
	if err == nil && len(fl) >= flowLimit {
		slog.Warn("analytics ITL query hit the row limit: LUNs missing", "switch", c.src.Name, "initiator", initiator, "rows", len(fl))
		return fl, fmt.Errorf("analytics returned %d rows, the query limit: the LUN list is incomplete", len(fl))
	}
	return fl, err
}

func fieldList(r map[string]string) string {
	k := make([]string, 0, len(r))
	for f := range r {
		k = append(k, f)
	}
	sort.Strings(k)
	if len(k) > 12 {
		k = append(k[:12], "...")
	}
	return strings.Join(k, ",")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 80 {
		s = s[:80]
	}
	return strings.TrimSpace(s)
}

var (
	cfgIface     = regexp.MustCompile(`^interface\s+(\S+)`)
	cfgIfaceRng  = regexp.MustCompile(`^(fc\d+/)(\d+)-(\d+)$`)
	cfgAnalytics = regexp.MustCompile(`^\s+analytics\s+type\s+(fc-\S+)`)
)

// AnalyticsPortsFromConfig lists the ports the running config enables SAN
// Analytics on ("interface fc1/1" followed by an indented "analytics type
// fc-scsi" or "fc-nvme"; an "interface fc1/1-4" range is expanded). It is the
// second opinion when the analytics query answers no port: on site the query
// said "enabled on no port" on a switch with analytics configured.
func AnalyticsPortsFromConfig(text string) []string {
	seen := map[string]bool{}
	var cur []string
	for _, ln := range textLines(text) {
		if m := cfgIface.FindStringSubmatch(ln); m != nil {
			cur = nil
			for _, part := range strings.Split(m[1], ",") {
				p := strings.ToLower(strings.TrimSpace(part))
				if r := cfgIfaceRng.FindStringSubmatch(p); r != nil {
					a, _ := strconv.Atoi(r[2])
					b, _ := strconv.Atoi(r[3])
					for i := a; i <= b && i-a < 256; i++ {
						cur = append(cur, r[1]+strconv.Itoa(i))
					}
				} else if p != "" {
					cur = append(cur, p)
				}
			}
			continue
		}
		if ln != "" && ln[0] != ' ' && ln[0] != '\t' {
			cur = nil
			continue
		}
		if cfgAnalytics.MatchString(ln) {
			for _, p := range cur {
				seen[p] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// analyticsFromNewConfig: the running config read after the hourly analytics
// check found no port (first start: the config is read cycles after the
// inventory) enables analytics on some ports: use them now, not at the next
// hourly read (site: "analytics off" for an hour after every fresh start).
// The changed inventory is saved and returned; nil when nothing changed.
func (col *Collector) analyticsFromNewConfig() *Inventory {
	if col.inv == nil || len(col.inv.AnalyticsPorts) > 0 || col.inv.AnalyticsNote == "" || len(col.cfgAnalytics) == 0 {
		return nil
	}
	inv := *col.inv
	inv.AnalyticsPorts, inv.AnalyticsNote = col.cfgAnalytics, ""
	slog.Info("analytics query named no port; the running config just read enables it on some: using those",
		"switch", col.c.src.Name, "ports", len(inv.AnalyticsPorts))
	if col.Dir != "" {
		if err := inv.Save(col.Dir); err != nil {
			slog.Warn("mds: inventory not saved", "switch", col.c.src.Name, "err", err)
		}
	}
	col.inv, col.lastHash = &inv, inv.Hash()
	return &inv
}

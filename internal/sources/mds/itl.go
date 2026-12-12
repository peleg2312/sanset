package mds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Per initiator-target-LUN (ITL) read of SAN Analytics: per-path latency
// (docs/path-latency.md).
//
// Every mds.itl.every (15 minutes) one pull query reads every ITL row of
// the switch: exchange completion time (ECT), data access latency (DAL),
// I/O and byte counts, aborts and failures, outstanding I/Os and, on
// NX-OS 9.2(2)+, the write host/array delay split. Rows are running totals.
// The collector keeps the last totals per ITL, takes the difference, and
// adds it to its own counters per path (host HBA x array port), so the
// number of stored series is the number of paths, not of ITLs. Only the
// slowest mds.itl.top_n ITLs per switch, and the siblings of a LUN whose
// one path is much slower than the others, get their own series.
//
// Never "clear" or "differential" (config.SafeShow refuses both): other
// tools (NDFC SAN Insights) read the same counters.

// ITL field sets, newest release first. Names from Cisco's ShowAnalytics
// script (github.com/Cisco-SAN/ShowAnalytics, analytics.py): the
// total_time_metric_based_* counts are not in 8.3(1); the write host/array
// delay totals are asked from 9.2(2) on (ver >= 922 in that script);
// active_io_*_count is what its --outstanding-io (8.4(1)+) reads.
const (
	itlKeys    = "port,vsan,initiator_id,target_id,"
	itlMinimal = "total_read_io_count,total_write_io_count,total_read_io_time,total_write_io_time," +
		"total_read_io_initiation_time,total_write_io_initiation_time"
	itl831  = itlMinimal + ",total_read_io_bytes,total_write_io_bytes,read_io_aborts,write_io_aborts,read_io_failures,write_io_failures"
	itlBase = itl831 + ",total_time_metric_based_read_io_count,total_time_metric_based_write_io_count,active_io_read_count,active_io_write_count"
	itlFull = itlBase + ",total_write_io_host_delay_time,total_write_io_array_delay_time,total_write_io_sequences_count"
)

// ITLFieldSets: rung 0 is the richest. A switch that refuses a rung gets the next.
var ITLFieldSets = []string{itlFull, itlBase, itl831, itlMinimal}

// itlStartRung picks the first field set to ask from the NX-OS release.
func itlStartRung(ver string) int {
	switch {
	case releaseAtLeast(ver, 9, 2, 2):
		return 0
	case ver != "" && !releaseAtLeast(ver, 8, 3, 2):
		return 2 // 8.3(1): no time-metric-based counts, no outstanding I/O
	}
	return 1
}

var reRelease = regexp.MustCompile(`(\d+)\.(\d+)\((\d+)`)

// releaseAtLeast: "9.3(2a)" >= 9.2(2). An unknown release is false.
func releaseAtLeast(ver string, a, b, c int) bool {
	m := reRelease.FindStringSubmatch(ver)
	if m == nil {
		return false
	}
	x := [3]int{}
	for i := range x {
		x[i], _ = strconv.Atoi(m[i+1])
	}
	if x[0] != a {
		return x[0] > a
	}
	if x[1] != b {
		return x[1] > b
	}
	return x[2] >= c
}

// ITLView is the analytics view of one protocol and side:
// fc-scsi.scsi_initiator_itl_flow, fc-nvme.nvme_target_itn_flow.
func ITLView(proto, side string) string {
	if proto == "nvme" {
		return "fc-nvme.nvme_" + side + "_itn_flow"
	}
	return "fc-scsi.scsi_" + side + "_itl_flow"
}

// ITLReadQuery is the pull query of the periodic ITL read: one view, one
// field set, optionally one port, bounded by limit.
func ITLReadQuery(proto, side string, rung int, port string, limit int) string {
	lun := "lun,"
	if proto == "nvme" {
		lun = "namespace_id,"
	}
	rung = max(0, min(rung, len(ITLFieldSets)-1))
	where := ""
	if port != "" {
		where = " where port=" + port
	}
	return "show analytics query 'select " + itlKeys + lun + ITLFieldSets[rung] + " from " + ITLView(proto, side) + where + " limit " + strconv.Itoa(limit) + "'"
}

// ITLStat is one ITL row: running totals since the switch started counting it.
type ITLStat struct {
	Proto, Side            string // scsi | nvme; initiator | target
	Port                   string
	VSAN                   int
	Initiator, Target, LUN string  // FCIDs 0xNNNNNN; LUN as the host numbers it (NVMe: "ns<id>")
	ReadIOs, WriteIOs      float64 // every I/O
	ReadTimed, WriteTimed  float64 // I/Os whose times are in the totals (8.3(2)+; else = the I/O count)
	ReadECTUs, WriteECTUs  float64 // exchange completion time totals, µs
	ReadDALUs, WriteDALUs  float64 // data access latency totals, µs
	ReadBytes, WriteBytes  float64
	Aborts, Failures       float64
	Active                 float64 // outstanding I/Os now (a gauge)
	HostDelayUs, ArrayDlUs float64 // write host / array delay totals (9.2(2)+)
	WriteSeqs              float64
	Has                    ITLHas
}

// ITLHas says which optional fields the row carried.
type ITLHas struct{ Bytes, Errors, Active, Delay bool }

// Key identifies an ITL inside one switch.
func (s ITLStat) Key() string {
	return s.Proto + "|" + s.Side + "|" + s.Port + "|" + strconv.Itoa(s.VSAN) + "|" + s.Initiator + "|" + s.Target + "|" + s.LUN
}

// ParseITL reads ITL (or NVMe ITN) rows of one view.
func ParseITL(text, proto, side string) ([]ITLStat, error) {
	rows, err := parseQuery(text)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		for _, k := range []string{"total_read_io_time", "total_write_io_time", "total_read_io_initiation_time", "total_write_io_initiation_time"} {
			if _, ok := rows[0][k]; !ok {
				return nil, fmt.Errorf("%w: rows have no %s (fields: %s)", errITLFields, k, fieldList(rows[0]))
			}
		}
	}
	f64 := func(s string) float64 {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return 0
		}
		return v
	}
	out := make([]ITLStat, 0, len(rows))
	for _, r := range rows {
		s := ITLStat{Proto: proto, Side: side, Port: NormIface(r["port"]), VSAN: int(f64(r["vsan"])),
			Initiator: fcid(r["initiator_id"]), Target: fcid(r["target_id"]),
			ReadIOs: f64(r["total_read_io_count"]), WriteIOs: f64(r["total_write_io_count"]),
			ReadECTUs: f64(r["total_read_io_time"]), WriteECTUs: f64(r["total_write_io_time"]),
			ReadDALUs: f64(r["total_read_io_initiation_time"]), WriteDALUs: f64(r["total_write_io_initiation_time"]),
		}
		if proto == "nvme" {
			if ns := strings.TrimSpace(r["namespace_id"]); ns != "" {
				s.LUN = "ns" + ns
			}
		} else {
			s.LUN = NormLUN(r["lun"])
		}
		s.ReadTimed, s.WriteTimed = s.ReadIOs, s.WriteIOs
		if v, ok := r["total_time_metric_based_read_io_count"]; ok {
			s.ReadTimed = f64(v)
		}
		if v, ok := r["total_time_metric_based_write_io_count"]; ok {
			s.WriteTimed = f64(v)
		}
		if _, ok := r["total_read_io_bytes"]; ok {
			s.Has.Bytes = true
			s.ReadBytes, s.WriteBytes = f64(r["total_read_io_bytes"]), f64(r["total_write_io_bytes"])
		}
		if _, ok := r["read_io_aborts"]; ok {
			s.Has.Errors = true
			s.Aborts = f64(r["read_io_aborts"]) + f64(r["write_io_aborts"])
			s.Failures = f64(r["read_io_failures"]) + f64(r["write_io_failures"])
		}
		if _, ok := r["active_io_read_count"]; ok {
			s.Has.Active = true
			s.Active = f64(r["active_io_read_count"]) + f64(r["active_io_write_count"])
		}
		if _, ok := r["total_write_io_array_delay_time"]; ok {
			s.Has.Delay = true
			s.HostDelayUs, s.ArrayDlUs = f64(r["total_write_io_host_delay_time"]), f64(r["total_write_io_array_delay_time"])
			s.WriteSeqs = f64(r["total_write_io_sequences_count"])
		}
		if s.Port == "" || s.Initiator == "" || s.Target == "" || s.LUN == "" {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

var errITLFields = errors.New("analytics ITL fields not known to this release")

// itlDelta is the difference of two reads of one ITL (or a sum of them).
type itlDelta struct {
	IOs, Timed          float64
	ReadECT, WriteECT   float64
	ReadTimed, WriteTim float64
	DAL, Bytes          float64
	Aborts, Failures    float64
	HostDelay, ArrayDl  float64
	WriteSeqs           float64
	Active              float64 // gauge: the value of the newer read
	Has                 ITLHas
	Secs                float64 // time between the reads
}

func (d *itlDelta) add(x itlDelta) {
	d.IOs += x.IOs
	d.Timed += x.Timed
	d.ReadECT += x.ReadECT
	d.WriteECT += x.WriteECT
	d.ReadTimed += x.ReadTimed
	d.WriteTim += x.WriteTim
	d.DAL += x.DAL
	d.Bytes += x.Bytes
	d.Aborts += x.Aborts
	d.Failures += x.Failures
	d.HostDelay += x.HostDelay
	d.ArrayDl += x.ArrayDl
	d.WriteSeqs += x.WriteSeqs
	d.Active += x.Active
	d.Has.Bytes = d.Has.Bytes || x.Has.Bytes
	d.Has.Errors = d.Has.Errors || x.Has.Errors
	d.Has.Active = d.Has.Active || x.Has.Active
	d.Has.Delay = d.Has.Delay || x.Has.Delay
}

// ECTMs is the average completion time of the I/Os in the delta (nil: none).
func (d itlDelta) ECTMs() *float64 { return AvgMs(d.ReadECT+d.WriteECT, d.Timed) }

// diffITL: cur minus prev, per counter. A counter that went down was reset
// (the flow aged out and came back, the switch was reloaded): its whole
// new value is the difference.
func diffITL(prev, cur ITLStat, secs float64) itlDelta {
	d := func(a, b float64) float64 {
		if b < a {
			return b
		}
		return b - a
	}
	x := itlDelta{
		IOs:       d(prev.ReadIOs, cur.ReadIOs) + d(prev.WriteIOs, cur.WriteIOs),
		ReadTimed: d(prev.ReadTimed, cur.ReadTimed), WriteTim: d(prev.WriteTimed, cur.WriteTimed),
		ReadECT: d(prev.ReadECTUs, cur.ReadECTUs), WriteECT: d(prev.WriteECTUs, cur.WriteECTUs),
		DAL:    d(prev.ReadDALUs, cur.ReadDALUs) + d(prev.WriteDALUs, cur.WriteDALUs),
		Bytes:  d(prev.ReadBytes, cur.ReadBytes) + d(prev.WriteBytes, cur.WriteBytes),
		Aborts: d(prev.Aborts, cur.Aborts), Failures: d(prev.Failures, cur.Failures),
		HostDelay: d(prev.HostDelayUs, cur.HostDelayUs), ArrayDl: d(prev.ArrayDlUs, cur.ArrayDlUs),
		WriteSeqs: d(prev.WriteSeqs, cur.WriteSeqs),
		Active:    cur.Active, Has: cur.Has, Secs: secs,
	}
	x.Timed = x.ReadTimed + x.WriteTim
	return x
}

// PathKey is the series key of a path: where it was seen and its two ends.
type PathKey struct {
	Proto, Side       string
	VSAN              int
	Initiator, Target string
}

// pathOf is the path an ITL runs on.
func pathOf(s ITLStat) PathKey {
	return PathKey{Proto: s.Proto, Side: s.Side, VSAN: s.VSAN, Initiator: s.Initiator, Target: s.Target}
}

// itlAcc is a running total SANset keeps itself (summed deltas): a counter
// that only grows while this collector runs; a restart or failover starts
// it again from 0, which rate() reads as a counter reset.
type itlAcc struct {
	tot  itlDelta
	seen time.Time
}

// ITLState is what the collector keeps between ITL reads of one switch.
type ITLState struct {
	// prev: the last totals per ITL, without the ITL's strings (the key
	// has them): ~125k ITLs on the switches read port by port at full
	// scale, 350 bytes each as whole ITLStats.
	prev     map[string]itlPrev
	ports    map[string]string    // one copy of each port name
	prevAt   map[string]time.Time // per port: when its rows were last read
	paths    map[PathKey]*itlAcc
	itls     map[string]*itlAcc
	itlRow   map[string]ITLStat // the ITLs that have their own series
	keep     map[string]time.Time
	lastRead time.Time
	tried    time.Time
	// rung per protocol, and when it was set (a refused rung is kept a day).
	rung   map[string]int
	rungAt map[string]time.Time
	// side: the view that answered rows; sideAt when it was chosen.
	side   string
	sideAt time.Time
	// byPort: the whole-switch query hit its row limit; ask port by port
	// for a day. pending: ports of the current round not read yet.
	byPort   time.Time
	pending  []string
	round    []itlRow
	roundAt  time.Time
	offAt    time.Time // nothing answered on any side: asked again a day later
	Note     string    // why no ITL rows (for probe and Flows)
	Rows     int       // rows in the last complete round
	Capped   bool
	nvmeSeen bool
}

type itlRow struct {
	s ITLStat
	d itlDelta
}

// itlPrev is what diffITL needs of the last read of an ITL, and its port.
type itlPrev struct {
	port                                     string
	readIOs, writeIOs, readTimed, writeTimed float64
	readECT, writeECT, readDAL, writeDAL     float64
	readBytes, writeBytes, aborts, failures  float64
	hostDelay, arrayDl, writeSeqs            float64
}

func prevOf(s ITLStat, port string) itlPrev {
	return itlPrev{port: port, readIOs: s.ReadIOs, writeIOs: s.WriteIOs, readTimed: s.ReadTimed, writeTimed: s.WriteTimed,
		readECT: s.ReadECTUs, writeECT: s.WriteECTUs, readDAL: s.ReadDALUs, writeDAL: s.WriteDALUs,
		readBytes: s.ReadBytes, writeBytes: s.WriteBytes, aborts: s.Aborts, failures: s.Failures,
		hostDelay: s.HostDelayUs, arrayDl: s.ArrayDlUs, writeSeqs: s.WriteSeqs}
}

// stat is the totals as an ITLStat (counters only) for diffITL.
func (p itlPrev) stat() ITLStat {
	return ITLStat{Port: p.port, ReadIOs: p.readIOs, WriteIOs: p.writeIOs, ReadTimed: p.readTimed, WriteTimed: p.writeTimed,
		ReadECTUs: p.readECT, WriteECTUs: p.writeECT, ReadDALUs: p.readDAL, WriteDALUs: p.writeDAL,
		ReadBytes: p.readBytes, WriteBytes: p.writeBytes, Aborts: p.aborts, Failures: p.failures,
		HostDelayUs: p.hostDelay, ArrayDlUs: p.arrayDl, WriteSeqs: p.writeSeqs}
}

// rankable: the row can be picked by PickITLs (it has timed I/O at
// itlMinIOPS or more). Only these, and the ITLs already kept, are kept in
// the round: an idle ITL can never be picked.
func (d itlDelta) rankable() bool {
	return d.ECTMs() != nil && d.Secs > 0 && d.IOs/d.Secs >= itlMinIOPS
}

func newITLState() *ITLState {
	return &ITLState{prev: map[string]itlPrev{}, ports: map[string]string{}, prevAt: map[string]time.Time{}, paths: map[PathKey]*itlAcc{}, itls: map[string]*itlAcc{},
		itlRow: map[string]ITLStat{}, keep: map[string]time.Time{}, rung: map[string]int{}, rungAt: map[string]time.Time{}}
}

// itlKey is the cmdTime entry of one ITL call.
const itlKey = "analytics itl"

// itlPortsPerCall: port queries joined in one NX-API call in port mode.
const itlPortsPerCall = 4

// ImbalanceRatio and ImbalanceMinMs: one ITL of a LUN is "much slower than
// its siblings" when its ECT is at least ImbalanceRatio times their median
// and ImbalanceMinMs above it (docs/path-latency.md).
const (
	ImbalanceRatio = 2.0
	ImbalanceMinMs = 2.0
	// itlMinIOPS: an ITL with fewer I/Os per second is not ranked (one slow
	// I/O of an idle LUN is noise).
	itlMinIOPS = 1.0
)

// itlDue reports whether this cycle should read ITL rows.
func (col *Collector) itlDue(now time.Time) bool {
	o := col.c.src.MDS
	if !o.ReadITL() || col.inv == nil || len(col.inv.AnalyticsPorts) == 0 {
		return false
	}
	st := col.itl
	if st == nil {
		return true
	}
	if len(st.pending) > 0 {
		return true
	}
	if !st.offAt.IsZero() && now.Sub(st.offAt) < 24*time.Hour {
		return false
	}
	return now.Sub(st.tried) >= o.ITL.Interval()-30*time.Second
}

// readITL runs one ITL round (or continues one). It returns the samples of
// the paths and ITLs it updated, stamped with the switch's answer time.
func (col *Collector) readITL(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	if col.itl == nil {
		col.itl = newITLState()
	}
	st := col.itl
	src := col.c.src
	opt := src.MDS.ITL
	if len(st.pending) == 0 {
		st.tried, st.round, st.roundAt, st.Capped = now, nil, now, false
	}
	ver := ""
	if col.inv != nil {
		ver = col.inv.Version
	}
	protos := []string{"scsi"}
	if col.nvmeAnalytics() && releaseAtLeast(ver, 8, 4, 1) {
		protos = append(protos, "nvme")
	}
	for _, p := range protos {
		if r, ok := st.rung[p]; !ok || now.Sub(st.rungAt[p]) >= 24*time.Hour {
			if ok && r != itlStartRung(ver) {
				slog.Info("analytics ITL: asking the richer field set again after a day", "switch", src.Name, "proto", p)
			}
			st.rung[p], st.rungAt[p] = itlStartRung(ver), now
		}
	}
	if st.side != "" && now.Sub(st.sideAt) >= 24*time.Hour {
		st.side = "" // which side has rows is checked again daily
	}
	if !st.byPort.IsZero() && now.Sub(st.byPort) >= 24*time.Hour && len(st.pending) == 0 {
		st.byPort = time.Time{}
	}
	limit := min(opt.Rows(), flowLimit)
	var errs []string
	var out []metrics.Sample
	got := 0
	for _, proto := range protos {
		if !st.byPort.IsZero() && proto == "scsi" {
			s, n, err := col.itlByPort(ctx, proto, limit)
			out, got = append(out, s...), got+n
			if err != nil {
				errs = append(errs, err.Error())
			}
			continue
		}
		sides := opt.Sides()
		if st.side != "" && proto == "scsi" {
			sides = []string{st.side}
		}
		read := false
		for _, side := range sides {
			if !col.fits(ctx, itlKey) {
				errs = append(errs, "no cycle time left, read next cycle")
				break
			}
			rows, at, err := col.itlCall(ctx, proto, side, "", limit)
			if errors.Is(err, errITLFields) || isRefused(err) {
				if st.rung[proto] < len(ITLFieldSets)-1 {
					st.rung[proto]++
					st.rungAt[proto] = now
					slog.Info("analytics ITL query refused; fewer fields from now on (a day)", "switch", src.Name, "proto", proto, "side", side, "rung", st.rung[proto], "err", err)
					rows, at, err = col.itlCall(ctx, proto, side, "", limit)
				}
			}
			if err != nil {
				errs = append(errs, side+" "+proto+": "+Why(err))
				continue
			}
			if len(rows) == 0 {
				continue // no rows on this side: the other one
			}
			read = true
			if proto == "scsi" && st.side != side {
				st.side, st.sideAt = side, now
			}
			if proto == "nvme" {
				st.nvmeSeen = true
			}
			if len(rows) >= limit && proto == "scsi" {
				// Cut off: port by port from now on (a day), starting now.
				slog.Info("analytics ITL query returned the limit's rows: reading port by port for a day", "switch", src.Name, "side", side, "rows", len(rows))
				st.byPort = now
				s, n, err := col.itlByPort(ctx, proto, limit)
				out, got = append(out, s...), got+n
				if err != nil {
					errs = append(errs, err.Error())
				}
				break
			}
			out = append(out, col.foldITL(rows, at, "")...)
			got += len(rows)
			break
		}
		if !read && proto == "scsi" && len(errs) == 0 && st.byPort.IsZero() {
			st.Note = "the analytics ITL views answered no rows"
		}
	}
	if len(st.pending) > 0 {
		return out, &carryError{what: "analytics ITL read", done: got, total: got + len(st.pending)}
	}
	// The round is complete: pick the ITLs that keep their own series.
	out = append(out, col.finishITLRound(now)...)
	if got == 0 && len(errs) > 0 {
		st.offAt = now
		st.Note = "ITL rows not read: " + strings.Join(errs, "; ")
		sources.Problem(config.TypeMDS, src.Name, "analytics_itl_unread", st.Note)
		return out, errors.New(st.Note)
	}
	st.offAt = time.Time{}
	if got > 0 {
		st.Note = ""
	}
	st.Rows = got
	if st.Capped {
		msg := fmt.Sprintf("ITL read stopped at mds.itl.max_rows (%d rows): some ports' LUNs are missing", opt.Rows())
		sources.Problem(config.TypeMDS, src.Name, "analytics_itl_capped", msg)
		return out, &PartialError{errors.New(msg)}
	}
	if len(errs) > 0 {
		return out, &PartialError{fmt.Errorf("analytics ITL: %s", strings.Join(errs, "; "))}
	}
	return out, nil
}

// isRefused: the switch answered and refused the query (a field or view
// this release does not know), as opposed to a timeout.
func isRefused(err error) bool {
	if err == nil {
		return false
	}
	var oe *outErr
	return errors.As(err, &oe)
}

type outErr struct{ error }

func (e *outErr) Unwrap() error { return e.error }

// itlCall runs one ITL query.
func (col *Collector) itlCall(ctx context.Context, proto, side, port string, limit int) ([]ITLStat, time.Time, error) {
	q := ITLReadQuery(proto, side, col.itl.rung[proto], port, limit)
	t := time.Now()
	outs, err := col.c.ShowText(ctx, q)
	col.noteTime(itlKey, time.Since(t), err != nil && ctx.Err() != nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(outs) != 1 {
		return nil, time.Time{}, fmt.Errorf("asked 1 query, got %d outputs", len(outs))
	}
	if outs[0].Err != nil {
		return nil, outs[0].At, &outErr{outs[0].Err}
	}
	text, _ := outs[0].Body.(string)
	rows, err := ParseITL(text, proto, side)
	return rows, outs[0].At, err
}

// itlByPort reads the analytics ports one query each (joined a few per
// call), as many as the cycle has time for; the rest continue next cycle.
func (col *Collector) itlByPort(ctx context.Context, proto string, limit int) ([]metrics.Sample, int, error) {
	st := col.itl
	side := st.side
	if side == "" {
		side = col.c.src.MDS.ITL.Sides()[0]
	}
	if len(st.pending) == 0 {
		st.pending = append([]string(nil), col.inv.AnalyticsPorts...)
	}
	var out []metrics.Sample
	got := 0
	var errs []string
	maxRows := col.c.src.MDS.ITL.Rows()
	for len(st.pending) > 0 {
		if !col.fits(ctx, itlKey) {
			break
		}
		if len(st.round)+got >= maxRows {
			st.Capped, st.pending = true, nil
			break
		}
		n := min(itlPortsPerCall, len(st.pending))
		batch := st.pending[:n]
		cmds := make([]string, n)
		for i, p := range batch {
			cmds[i] = ITLReadQuery(proto, side, st.rung[proto], p, limit)
		}
		t := time.Now()
		outs, err := col.c.ShowText(ctx, cmds...)
		col.noteTime(itlKey, time.Since(t), err != nil && ctx.Err() != nil)
		if err != nil {
			if errors.Is(err, errTooLarge) || errors.Is(err, errOutputCount) {
				// One port per call from here: ask the first one alone.
				outs, err = col.c.ShowText(ctx, cmds[0])
				batch = batch[:1]
			}
			if err != nil {
				return out, got, fmt.Errorf("port %s: %s", batch[0], Why(err))
			}
		}
		st.pending = st.pending[len(batch):]
		for i, o := range outs {
			if i >= len(batch) {
				break
			}
			if o.Err != nil {
				errs = append(errs, batch[i]+": "+Why(o.Err))
				continue
			}
			text, _ := o.Body.(string)
			rows, err := ParseITL(text, proto, side)
			if err != nil {
				errs = append(errs, batch[i]+": "+err.Error())
				continue
			}
			if len(rows) >= limit {
				st.Capped = true
				sources.Problem(config.TypeMDS, col.c.src.Name, "analytics_itl_capped",
					fmt.Sprintf("port %s: ITL query returned %d rows, the limit: some of its LUNs are missing", batch[i], len(rows)))
			}
			out = append(out, col.foldITL(rows, o.At, batch[i])...)
			got += len(rows)
		}
	}
	if len(errs) > 0 {
		return out, got, errors.New(strings.Join(errs, "; "))
	}
	return out, got, nil
}

// foldITL adds the rows' differences since the last read to the path
// counters and returns the updated paths' samples. port is the port the
// rows were asked for ("" = the whole switch).
func (col *Collector) foldITL(rows []ITLStat, at time.Time, port string) []metrics.Sample {
	st := col.itl
	if at.IsZero() {
		at = time.Now()
	}
	touched := map[PathKey]bool{}
	seen := make(map[string]bool, len(rows))
	active := map[PathKey]float64{}
	for _, r := range rows {
		k := r.Key()
		seen[k] = true
		p := pathOf(r)
		active[p] += r.Active
		pn, ok := st.ports[r.Port]
		if !ok {
			pn = r.Port
			st.ports[pn] = pn
		}
		pv, ok := st.prev[k]
		st.prev[k] = prevOf(r, pn)
		if !ok {
			// First sight: no difference yet (the totals may cover days).
			// The path still gets a sample, so it is listed.
			if st.paths[p] == nil {
				st.paths[p] = &itlAcc{}
			}
			st.paths[p].tot.Has = r.Has
			st.paths[p].seen = at
			touched[p] = true
			continue
		}
		pAt := st.prevAt[port]
		if port != "" && pAt.IsZero() {
			pAt = st.prevAt[""]
		}
		secs := at.Sub(pAt).Seconds()
		d := diffITL(pv.stat(), r, secs)
		if _, kept := st.keep[k]; kept || d.rankable() {
			st.round = append(st.round, itlRow{r, d})
		}
		a := st.paths[p]
		if a == nil {
			a = &itlAcc{}
			st.paths[p] = a
		}
		act := d.Active
		d.Active = 0
		a.tot.add(d)
		a.seen = at
		touched[p] = true
		if acc := st.itls[k]; acc != nil {
			acc.tot.add(d)
			acc.tot.Active = act
			acc.seen = at
			st.itlRow[k] = r
		}
	}
	// ITLs gone from a read of the same scope are forgotten.
	for k, r := range st.prev {
		if !seen[k] && (port == "" || r.port == port) && rows != nil {
			delete(st.prev, k)
		}
	}
	st.prevAt[port] = at
	src := col.c.src
	out := make([]metrics.Sample, 0, 12*len(touched))
	for p := range touched {
		a := st.paths[p]
		a.tot.Active = active[p]
		out = append(out, PathSamples(src.Name, src.MDS.Fabric, p, a.tot, at)...)
	}
	return out
}

// finishITLRound picks the ITLs that keep their own series (the slowest
// TopN with I/O, plus every ITL of a LUN whose one path is much slower than
// its siblings) and returns their samples. A pick is kept an hour, so a
// series does not start and stop every round. Paths and ITLs not seen for
// an hour are forgotten.
func (col *Collector) finishITLRound(now time.Time) []metrics.Sample {
	st := col.itl
	src := col.c.src
	top := src.MDS.ITL.Top()
	picks := PickITLs(st.round, top)
	for _, k := range picks {
		st.keep[k] = now
	}
	for k, t := range st.keep {
		if now.Sub(t) > time.Hour {
			delete(st.keep, k)
			delete(st.itls, k)
			delete(st.itlRow, k)
		}
	}
	// Bounded: never more than 2 x TopN ITL series per switch.
	if len(st.keep) > 2*top {
		ks := make([]string, 0, len(st.keep))
		for k := range st.keep {
			ks = append(ks, k)
		}
		sort.Slice(ks, func(i, j int) bool {
			return st.keep[ks[i]].After(st.keep[ks[j]]) || st.keep[ks[i]].Equal(st.keep[ks[j]]) && ks[i] < ks[j]
		})
		for _, k := range ks[2*top:] {
			delete(st.keep, k)
			delete(st.itls, k)
			delete(st.itlRow, k)
		}
	}
	var out []metrics.Sample
	byKey := make(map[string]int, len(st.keep))
	for i := range st.round {
		k := st.round[i].s.Key()
		if _, ok := st.keep[k]; ok {
			byKey[k] = i
		}
	}
	for k := range st.keep {
		i, ok := byKey[k]
		if !ok {
			continue
		}
		r := &st.round[i]
		acc := st.itls[k]
		if acc == nil {
			// Picked now: its first difference starts its counter.
			acc = &itlAcc{}
			acc.tot.add(r.d)
			st.itls[k] = acc
		}
		acc.seen = now
		st.itlRow[k] = r.s
		out = append(out, ITLSamples(src.Name, src.MDS.Fabric, r.s, acc.tot, now)...)
	}
	for p, a := range st.paths {
		if now.Sub(a.seen) > time.Hour {
			delete(st.paths, p)
		}
	}
	st.lastRead = now
	st.round = nil
	return out
}

// PickITLs ranks the round's ITLs: the slowest top (by ECT, at least
// itlMinIOPS), then every ITL of an (initiator, LUN) whose one target path
// is ImbalanceRatio x slower than the median of the others. Keys, slowest first.
func PickITLs(rows []itlRow, top int) []string {
	type cand struct {
		k   string
		ect float64
	}
	var c []cand
	groups := map[string][]int{} // indexes into rows (not copies: a round holds ~100k rows)
	for i := range rows {
		r := &rows[i]
		if !r.d.rankable() {
			continue
		}
		c = append(c, cand{r.s.Key(), *r.d.ECTMs()})
		g := r.s.Proto + "|" + r.s.Side + "|" + strconv.Itoa(r.s.VSAN) + "|" + r.s.Initiator + "|" + r.s.LUN
		groups[g] = append(groups[g], i)
	}
	sort.Slice(c, func(i, j int) bool { return c[i].ect > c[j].ect || c[i].ect == c[j].ect && c[i].k < c[j].k })
	var out []string
	seen := map[string]bool{}
	for _, x := range c {
		if len(out) >= top {
			break
		}
		out = append(out, x.k)
		seen[x.k] = true
	}
	gk := make([]string, 0, len(groups))
	for g := range groups {
		gk = append(gk, g)
	}
	sort.Strings(gk)
	for _, g := range gk {
		rs := groups[g]
		if len(rs) < 2 {
			continue
		}
		ects := make([]float64, len(rs))
		for i, j := range rs {
			ects[i] = *rows[j].d.ECTMs()
		}
		for i := range rs {
			others := append(append([]float64(nil), ects[:i]...), ects[i+1:]...)
			med := median(others)
			if Imbalanced(ects[i], med) {
				for _, j := range rs {
					if k := rows[j].s.Key(); !seen[k] && len(out) < 2*top {
						seen[k] = true
						out = append(out, k)
					}
				}
				break
			}
		}
	}
	return out
}

// Imbalanced: a path's ECT against the median of its siblings.
func Imbalanced(ect, siblingMedian float64) bool {
	return ect >= ImbalanceRatio*siblingMedian && ect-siblingMedian >= ImbalanceMinMs
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if n := len(s); n%2 == 1 {
		return s[n/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// PathSamples are one path's series (docs/path-latency.md). Counters are
// SANset's own running totals of the switch's differences.
func PathSamples(sw, fabric string, p PathKey, t itlDelta, at time.Time) []metrics.Sample {
	ls := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric), metrics.L("proto", p.Proto), metrics.L("side", p.Side),
		metrics.L("vsan", strconv.Itoa(p.VSAN)), metrics.L("initiator", p.Initiator), metrics.L("target", p.Target)}
	return itlSeries("sanset_mds_path_", ls, t, at)
}

// ITLSamples are the series of one picked ITL: the path's labels plus lun.
func ITLSamples(sw, fabric string, s ITLStat, t itlDelta, at time.Time) []metrics.Sample {
	ls := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric), metrics.L("proto", s.Proto), metrics.L("side", s.Side),
		metrics.L("vsan", strconv.Itoa(s.VSAN)), metrics.L("initiator", s.Initiator), metrics.L("target", s.Target), metrics.L("lun", s.LUN)}
	return itlSeries("sanset_mds_itl_", ls, t, at)[:6]
}

// itlSeries: the order matters, ITLSamples keeps the first six.
func itlSeries(prefix string, ls []metrics.Label, t itlDelta, at time.Time) []metrics.Sample {
	op := func(o string) []metrics.Label { return append(append([]metrics.Label(nil), ls...), metrics.L("op", o)) }
	out := []metrics.Sample{
		metrics.NewSample(prefix+"ios_total", t.IOs, at, ls...),
		metrics.NewSample(prefix+"timed_ios_total", t.ReadTimed, at, op("read")...),
		metrics.NewSample(prefix+"timed_ios_total", t.WriteTim, at, op("write")...),
		metrics.NewSample(prefix+"ect_us_total", t.ReadECT, at, op("read")...),
		metrics.NewSample(prefix+"ect_us_total", t.WriteECT, at, op("write")...),
		metrics.NewSample(prefix+"dal_us_total", t.DAL, at, ls...),
	}
	if t.Has.Bytes {
		out = append(out, metrics.NewSample(prefix+"bytes_total", t.Bytes, at, ls...))
	}
	if t.Has.Errors {
		out = append(out, metrics.NewSample(prefix+"errors_total", t.Aborts+t.Failures, at, ls...))
	}
	if t.Has.Active {
		out = append(out, metrics.NewSample(prefix+"active_ios", t.Active, at, ls...))
	}
	if t.Has.Delay {
		out = append(out,
			metrics.NewSample(prefix+"write_host_delay_us_total", t.HostDelay, at, ls...),
			metrics.NewSample(prefix+"write_array_delay_us_total", t.ArrayDl, at, ls...),
			metrics.NewSample(prefix+"write_seqs_total", t.WriteSeqs, at, ls...))
	}
	return out
}

// nvmeAnalytics: the running config enables fc-nvme (or fc-all) analytics
// on some port. The NVMe view is asked only then.
func (col *Collector) nvmeAnalytics() bool {
	if col.Dir == "" {
		return false
	}
	c := LatestConfig(col.Dir, col.c.src.Name)
	if c == nil {
		return false
	}
	return AnalyticsNVMe(c.Text)
}

var cfgNVMe = regexp.MustCompile(`(?m)^\s+analytics\s+type\s+fc-(nvme|all)\b`)

// AnalyticsNVMe: an interface has "analytics type fc-nvme" or "fc-all".
func AnalyticsNVMe(text string) bool { return cfgNVMe.MatchString(text) }

// ITLRows is the number of ITL rows of the last complete round (for probe and tests).
func (col *Collector) ITLRows() int {
	if col.itl == nil {
		return 0
	}
	return col.itl.Rows
}

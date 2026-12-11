package api

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
	"github.com/peleg2312/sanset/internal/xlsx"
)

// Estate export (docs/report.md, "Estate export"), like RVTools or Live
// Optics: one workbook with every VM, host, LUN, storage group, pool and
// switch port, plus a per-array performance profile for refresh sizing.
//
//	GET /api/export/estate.xlsx          the workbook
//	GET /api/export/estate/{sheet}.csv   one sheet as CSV (sheet ids below)
//
// Rows stream from the snapshot into the response; the only things held in
// memory are the per-VM latency and IOPS numbers (one map of 36k entries)
// and the hourly array series of the profile.

// exportSem: at most 2 exports at once per api pod (each reads the whole snapshot).
var exportSem = make(chan struct{}, 2)

// exportWindow is the window of the VM latency and IOPS columns.
const exportWindow = "7d"

// profileDays is the window of the performance profile.
const profileDays = 30

type exportCol struct {
	name  string
	width float64
}

type exportSheet struct {
	id, title string
	cols      []exportCol
	// rows emits each row; the slice may be reused by the caller.
	rows func(ctx context.Context, x *exportRun, emit func([]any) error) error
}

// exportRun is one export's shared state: the snapshot and the metric numbers.
type exportRun struct {
	s     *Server
	t     *topology.Snapshot
	at    time.Time
	notes []string
	vm    map[string][3]float64 // vc/vm -> write p95 ms, read p95 ms, IOPS avg (NaN = none)
	vmOK  bool
	// The metric parts load once each, in the background from the start of
	// a workbook (prefetch) while the topology sheets stream; a sheet that
	// needs one waits for it. Their notes join x.notes where the sheet would
	// have written them, so the About sheet reads as before.
	vmOnce, profOnce sync.Once
	vmNotes          []string
	prof             profileResult
	site             string            // site= asked for: rows that name only another site's objects are left out
	names            map[string]string // where each name is (nameSitesCtx), with site
}

// keep says whether a row stays in the export at x.site (always, with no site).
func (x *exportRun) keep(row []any) bool {
	if x.site == "" {
		return true
	}
	cells := make([]any, len(row))
	copy(cells, row)
	return cellsAt(cells, x.site, x.names)
}

func gb(v any) any {
	switch x := v.(type) {
	case int64:
		return math.Round(float64(x)/(1<<30)*10) / 10
	case float64:
		return math.Round(x/(1<<30)*10) / 10
	}
	return nil
}

// sizeGB is a provisioned size in GB, blank when not known: no LUN or group
// is 0 bytes, so 0 means the array did not report it (a size SANset could
// not read is left out as 0). "0" in a capacity sheet was added up as real.
func sizeGB(v any) any {
	switch x := v.(type) {
	case int64:
		if x <= 0 {
			return nil
		}
	case float64:
		if x <= 0 {
			return nil
		}
	}
	return gb(v)
}

func round1(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return math.Round(v*10) / 10
}

var exportSheets = []exportSheet{
	{id: "vms", title: "VMs", cols: []exportCol{{"vCenter", 14}, {"VM", 28}, {"Cluster", 18}, {"Host", 26}, {"Datastore", 24},
		{"Devices (NAA)", 40}, {"Arrays / systems", 20}, {"Storage groups", 24}, {"Fabric path (fabric:switch/port)", 36}, {"Fabrics", 8},
		{"Write latency p95 ms (7 d)", 12}, {"Read latency p95 ms (7 d)", 12}, {"IOPS avg (7 d)", 12}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error {
			x.vmOnce.Do(func() { x.loadVMStats(ctx) })
			x.notes = append(x.notes, x.vmNotes...)
			row := make([]any, 13)
			return x.t.ExportRows(ctx, topology.ExportVMs, func(r []any) error {
				copy(row, r)
				m, ok := x.vm[vmKey(str(r[0]), str(r[1]))]
				for i := 0; i < 3; i++ {
					row[10+i] = nil
					if ok {
						row[10+i] = round1(m[i])
					}
				}
				return emit(row)
			})
		}},
	{id: "hosts", title: "Hosts", cols: []exportCol{{"vCenter", 14}, {"Host", 28}, {"Cluster", 18}, {"Fabric interconnect", 16},
		{"HBA WWPNs", 40}, {"Fabric logins (fabric:switch/port)", 40}, {"VMs", 8}, {"LUNs", 8}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error {
			return x.t.ExportRows(ctx, topology.ExportHosts, emit)
		}},
	{id: "luns", title: "LUNs", cols: []exportCol{{"NAA", 38}, {"Use", 10}, {"Platform", 10}, {"Array / system", 16}, {"Device", 22},
		{"Size GB", 10}, {"Allocated GB", 10}, {"Storage groups / pool", 24}, {"Hosts", 7}, {"Datastores", 9}, {"RDM VMs", 8}, {"Datastore names", 26}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error {
			return x.t.ExportRows(ctx, topology.ExportLUNs, func(r []any) error {
				r[5], r[6] = sizeGB(r[5]), gb(r[6])
				return emit(r)
			})
		}},
	{id: "groups", title: "Storage groups", cols: []exportCol{{"Platform", 10}, {"Array / system", 16}, {"Storage group / volume", 30},
		{"Pool / aggregate", 16}, {"Devices", 8}, {"Size GB", 10}, {"Allocated GB", 10}, {"Visible LUNs / SDCs", 10}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error {
			return x.t.ExportRows(ctx, topology.ExportGroups, func(r []any) error {
				r[5], r[6] = sizeGB(r[5]), gb(r[6])
				return emit(r)
			})
		}},
	{id: "pools", title: "Pools capacity", cols: []exportCol{{"Platform", 10}, {"Array / system", 16}, {"Pool", 20}, {"Used TB", 10},
		{"Total TB", 10}, {"Used %", 8}, {"Subscribed TB", 12}, {"Growth GB/day (90 d)", 12}, {"Days until full", 10}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error { return x.pools(ctx, emit) }},
	{id: "ports", title: "Switch ports", cols: []exportCol{{"Switch", 14}, {"Fabric", 7}, {"Port", 14}, {"State", 10}, {"Mode", 7},
		{"Speed", 9}, {"VSAN", 7}, {"Logins", 7}, {"WWPNs", 40}, {"ESXi hosts", 30}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error {
			return x.t.ExportRows(ctx, topology.ExportSwitches, emit)
		}},
	{id: "profile", title: "Performance profile", cols: []exportCol{{"Platform", 10}, {"Array / system", 16}, {"IOPS avg", 10},
		{"IOPS p95", 10}, {"IOPS peak", 10}, {"MB/s avg", 10}, {"MB/s p95", 10}, {"Read %", 8}, {"I/O size KB", 10},
		{"Peak hour (site time)", 12}, {"Days of data", 8}},
		rows: func(ctx context.Context, x *exportRun, emit func([]any) error) error { return x.profile(ctx, emit) }},
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// loadVMStats reads every VM's 7-day write and read latency p95 and average IOPS, three queries.
func (x *exportRun) loadVMStats(ctx context.Context) {
	x.vm = map[string][3]float64{}
	if x.s.Metrics == nil {
		x.vmNotes = append(x.vmNotes, "VM latency and IOPS: no metrics store configured.")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	// One VM's number is max over its series (two Aria sources may report one
	// vCenter); read and write IOPS are added here, per VM.
	qs := [4]string{
		"max by (vc, vm) (quantile_over_time(0.95, sanset_vm_write_latency_ms[" + exportWindow + "]))",
		"max by (vc, vm) (quantile_over_time(0.95, sanset_vm_read_latency_ms[" + exportWindow + "]))",
		"max by (vc, vm) (avg_over_time(sanset_vm_read_iops[" + exportWindow + "]))",
		"max by (vc, vm) (avg_over_time(sanset_vm_write_iops[" + exportWindow + "]))",
	}
	var res [4]map[string]float64
	var errs [4]error
	parallel(
		func() { res[0], errs[0] = x.s.instantAt(ctx, qs[0], x.at, vmKeyOf) },
		func() { res[1], errs[1] = x.s.instantAt(ctx, qs[1], x.at, vmKeyOf) },
		func() { res[2], errs[2] = x.s.instantAt(ctx, qs[2], x.at, vmKeyOf) },
		func() { res[3], errs[3] = x.s.instantAt(ctx, qs[3], x.at, vmKeyOf) },
	)
	for i, e := range errs {
		if e != nil {
			x.vmNotes = append(x.vmNotes, fmt.Sprintf("VM %s: not read (%s).", []string{"write latency", "read latency", "read IOPS", "write IOPS"}[i], shortErr(e)))
		}
	}
	keys := map[string]bool{}
	for _, m := range res {
		for k := range m {
			keys[k] = true
		}
	}
	for k := range keys {
		v := [3]float64{math.NaN(), math.NaN(), math.NaN()}
		for i := range 2 {
			if f, ok := res[i][k]; ok {
				v[i] = f
			}
		}
		r, rok := res[2][k]
		w, wok := res[3][k]
		switch {
		case rok && wok:
			v[2] = r + w
		case rok:
			v[2] = r
		case wok:
			v[2] = w
		}
		x.vm[k] = v
	}
	x.vmOK = len(keys) > 0
}

// pools: the Capacity page's numbers (90-day window), from its cache.
func (x *exportRun) pools(ctx context.Context, emit func([]any) error) error {
	if x.s.Metrics == nil {
		x.notes = append(x.notes, "Pools capacity: no metrics store configured.")
		return nil
	}
	v, err := x.s.capCache.get("90d", func() (*capacityResp, error) {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return x.s.loadCapacity(cctx, "90d", 90, time.Now()), nil
	})
	if err != nil {
		x.notes = append(x.notes, "Pools capacity: "+shortErr(err))
		return nil
	}
	x.notes = append(x.notes, v.Errors...)
	for _, c := range capacityCaveats(v) {
		x.notes = append(x.notes, "Pools capacity: "+c)
	}
	for _, p := range v.Pools {
		if err := emit(poolExportRow(p)); err != nil {
			return err
		}
	}
	return nil
}

// poolExportRow is one Pools capacity row. A pool with under minTrendDays of
// history has no growth yet: blank, not 0 (0 reads "not growing").
func poolExportRow(p Pool) []any {
	tb := func(b float64) any { return math.Round(b/(1<<40)*100) / 100 }
	var pct, sub, growth, days any
	if p.Total > 0 {
		pct = round1(p.Used / p.Total * 100)
	}
	if p.Subscribed > 0 {
		sub = tb(p.Subscribed)
	}
	if !p.New {
		growth = round1(p.GrowthPerDay / (1 << 30))
	}
	if p.DaysLeft != nil {
		days = math.Round(*p.DaysLeft)
	}
	return []any{platformLabel[p.Platform], p.Array, p.Name, tb(p.Used), tb(p.Total), pct, sub, growth, days}
}

// profileSrc is one platform's performance profile: mixSrc's metrics summed by key.
type profileSrc struct {
	platform, key string
	mix           mixSrc
}

var profileSrcs = []profileSrc{
	{"PowerMax", "array", pmaxMix},
	{"PowerFlex", "system", pfMix},
	{"NetApp", "cluster", naMix},
}

// Profile is one array's (or system's, cluster's) load over profileDays, from hourly averages.
type Profile struct {
	Platform, Name            string
	IOPSAvg, IOPSP95, IOPSMax float64
	MBAvg, MBP95              float64
	ReadPct, IOKB             float64 // NaN = not known
	PeakHour                  int     // hour of day (site zone, time.Local from Helm global.timeZone) with the highest average IOPS
	Days                      float64
}

// hourly sums series by key label per timestamp (the store answers summed
// already; summing again is a no-op there and covers stores that do not).
func hourly(ser []Series, key string) map[string]map[int64]float64 {
	out := map[string]map[int64]float64{}
	for _, s := range ser {
		k := s.Labels[key]
		if k == "" {
			continue
		}
		m := out[k]
		if m == nil {
			m = map[int64]float64{}
			out[k] = m
		}
		for _, p := range s.Points {
			if !math.IsNaN(p[1]) {
				m[int64(p[0])] += p[1]
			}
		}
	}
	return out
}

func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	i := q * float64(len(s)-1)
	lo := int(math.Floor(i))
	hi := int(math.Ceil(i))
	return s[lo] + (s[hi]-s[lo])*(i-float64(lo))
}

// buildProfiles turns the four hourly reads (ops, bytes, reads, writes) into profiles. Pure, for tests.
func buildProfiles(platform string, bytesPer float64, ops, bytes, reads, writes map[string]map[int64]float64) []Profile {
	var out []Profile
	for _, name := range sortedKeysOf(ops) {
		o := ops[name]
		var vals []float64
		var tsMin, tsMax int64 = math.MaxInt64, 0
		byHour := [24]float64{}
		nHour := [24]float64{}
		sum := 0.0
		for t, v := range o {
			vals = append(vals, v)
			sum += v
			h := time.Unix(t, 0).In(time.Local).Hour()
			byHour[h] += v
			nHour[h]++
			tsMin, tsMax = min(tsMin, t), max(tsMax, t)
		}
		if len(vals) == 0 {
			continue
		}
		p := Profile{Platform: platform, Name: name, IOPSAvg: sum / float64(len(vals)), IOPSP95: quantile(vals, 0.95),
			IOPSMax: quantile(vals, 1), MBAvg: math.NaN(), MBP95: math.NaN(), ReadPct: math.NaN(), IOKB: math.NaN(),
			Days: math.Round(float64(tsMax-tsMin)/86400*10) / 10}
		best := -1.0
		for h := 0; h < 24; h++ {
			if nHour[h] > 0 && byHour[h]/nHour[h] > best {
				best, p.PeakHour = byHour[h]/nHour[h], h
			}
		}
		if b := bytes[name]; len(b) > 0 {
			var mbs []float64
			bsum, osum := 0.0, 0.0
			for t, v := range b {
				mbs = append(mbs, v*bytesPer/(1<<20))
				if ov, ok := o[t]; ok {
					bsum += v * bytesPer
					osum += ov
				}
			}
			s := 0.0
			for _, v := range mbs {
				s += v
			}
			p.MBAvg, p.MBP95 = s/float64(len(mbs)), quantile(mbs, 0.95)
			if osum > 0 {
				p.IOKB = bsum / 1024 / osum
			}
		}
		rs, ws := 0.0, 0.0
		for _, v := range reads[name] {
			rs += v
		}
		for _, v := range writes[name] {
			ws += v
		}
		if rs+ws > 0 {
			p.ReadPct = rs / (rs + ws) * 100
		}
		out = append(out, p)
	}
	return out
}

func sortedKeysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// profileResult is the performance profile sheet: its rows and its notes.
type profileResult struct {
	rows  [][]any
	notes []string
}

// exportProfiles keeps the profile per hour (its window ends at the last
// whole hour): a second export in the same hour does not read 30 days of
// hourly series again (4-5 s at full scale). A profile with a platform not
// read is not kept.
var exportProfiles = cache[profileResult]{max: 4}

var errProfilePartial = errors.New("a platform was not read")

// profile emits the performance profile (loadProfile, kept per hour).
func (x *exportRun) profile(ctx context.Context, emit func([]any) error) error {
	x.profOnce.Do(func() { x.prof = x.profileCached(ctx) })
	x.notes = append(x.notes, x.prof.notes...)
	for _, r := range x.prof.rows {
		if err := emit(r); err != nil {
			return err
		}
	}
	return nil
}

func (x *exportRun) profileCached(ctx context.Context) profileResult {
	if x.s.Metrics == nil {
		return profileResult{notes: []string{"Performance profile: no metrics store configured."}}
	}
	end := x.at.Truncate(time.Hour)
	res, _ := exportProfiles.getTTL(fmt.Sprintf("%p|%s", x.s.Metrics, end.Format(time.RFC3339)), time.Hour, func() (profileResult, error) {
		// Not the request's context: requests waiting on this load share it.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		r := x.loadProfile(lctx, end)
		if len(r.notes) > 0 {
			return r, errProfilePartial
		}
		return r, nil
	})
	return res
}

// loadProfile reads each platform's hourly ops, bytes, reads and writes over profileDays up to end.
func (x *exportRun) loadProfile(ctx context.Context, end time.Time) profileResult {
	var out profileResult
	start := end.Add(-profileDays * 24 * time.Hour)
	for _, src := range profileSrcs {
		var got [4]map[string]map[int64]float64
		var errs [4]error
		names := [4]string{src.mix.ops, src.mix.bytes, src.mix.reads, src.mix.writes}
		fns := make([]func(), 4)
		for i := range names {
			fns[i] = func() {
				q := fmt.Sprintf("sum by (%s) (avg_over_time({__name__=~%q}[1h]))", src.key, names[i])
				ser, err := x.s.Metrics.QueryRange(ctx, q, start, end, time.Hour)
				got[i], errs[i] = hourly(ser, src.key), err
			}
		}
		parallel(fns...)
		if errs[0] != nil {
			out.notes = append(out.notes, fmt.Sprintf("Performance profile %s: not read (%s).", src.platform, shortErr(errs[0])))
			continue
		}
		for _, p := range buildProfiles(src.platform, src.mix.bytesPer, got[0], got[1], got[2], got[3]) {
			out.rows = append(out.rows, []any{p.Platform, p.Name, round1(p.IOPSAvg), round1(p.IOPSP95), round1(p.IOPSMax), round1(p.MBAvg),
				round1(p.MBP95), round1(p.ReadPct), round1(p.IOKB), fmt.Sprintf("%02d:00", p.PeakHour), p.Days})
		}
	}
	return out
}

// prefetch starts the workbook's metric parts (VM numbers, profile) at
// once, so they load while the topology sheets stream instead of one after
// another. wait returns when both ended (call it before the snapshot is let go).
func (x *exportRun) prefetch(ctx context.Context) (wait func()) {
	var wg sync.WaitGroup
	wg.Go(func() {
		defer logx.Recover("export:vm")
		x.vmOnce.Do(func() { x.loadVMStats(ctx) })
	})
	wg.Go(func() {
		defer logx.Recover("export:profile")
		x.profOnce.Do(func() { x.prof = x.profileCached(ctx) })
	})
	return wg.Wait
}

func (s *Server) exportStart(w http.ResponseWriter, r *http.Request) (*exportRun, func(), bool) {
	select {
	case exportSem <- struct{}{}:
	default:
		writeErr(w, http.StatusTooManyRequests, errors.New("two exports are running already; try again in a minute"))
		return nil, nil, false
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		<-exportSem
		writeErr(w, http.StatusServiceUnavailable, err)
		return nil, nil, false
	}
	x := &exportRun{s: s, t: ref.Snap, at: time.Now()}
	if x.site, err = siteParam(w, r, ref.Snap); err != nil {
		ref.Release()
		<-exportSem
		writeErr(w, http.StatusBadRequest, err)
		return nil, nil, false
	}
	if x.site != "" {
		x.names = nameSitesCtx(r.Context(), ref.Snap)
		x.notes = append(x.notes, "Site "+x.site+" only: rows that name another site's vCenter, array, switch or host are left out.")
	}
	return x, func() { ref.Release(); <-exportSem }, true
}

// exportXLSX streams the whole workbook.
func (s *Server) exportXLSX(w http.ResponseWriter, r *http.Request) {
	x, done, ok := s.exportStart(w, r)
	if !ok {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	wait := x.prefetch(ctx)
	defer func() { cancel(); wait() }() // before done lets the snapshot go
	t0 := time.Now()
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="sanset-estate-%s.xlsx"`, x.at.Format("2006-01-02")))
	w.Header().Set("Cache-Control", "no-store")
	xw := xlsx.NewWriter(w)
	counts := map[string]int{}
	for _, sh := range exportSheets {
		cols := make([]xlsx.Col, len(sh.cols))
		for i, c := range sh.cols {
			cols[i] = xlsx.Col{Name: c.name, Width: c.width}
		}
		sheet, err := xw.Sheet(sh.title, cols)
		if err != nil {
			slog.Error("export", "sheet", sh.id, "err", err)
			return
		}
		if err := sh.rows(ctx, x, func(row []any) error {
			if !x.keep(row) {
				return nil
			}
			return sheet.Row(row...)
		}); err != nil {
			// Headers are gone: the file ends here; the About sheet would not be reached.
			slog.Error("export", "sheet", sh.id, "err", err)
			x.notes = append(x.notes, fmt.Sprintf("%s: stopped (%s).", sh.title, shortErr(err)))
		}
		if sheet.Full() {
			x.notes = append(x.notes, sh.title+": cut at Excel's 1,048,576 rows.")
		}
		counts[sh.title] = sheet.Rows() - 1
	}
	about, err := xw.Sheet("About", []xlsx.Col{{Name: "Item", Width: 26}, {Name: "Value", Width: 90}})
	if err == nil {
		sum, _ := x.t.Summary(ctx)
		about.Row("Exported", x.at.In(time.Local).Format("2006-01-02 15:04:05 MST"))
		if sum != nil {
			about.Row("Topology built", siteStamp(sum.BuiltAt))
		}
		for _, sh := range exportSheets {
			about.Row(sh.title+" rows", counts[sh.title])
		}
		about.Row("VM latency, IOPS", "p95 of write and read latency and average IOPS over the last "+exportWindow)
		about.Row("Performance profile", strconv.Itoa(profileDays)+" days of hourly averages per array (PowerMax), system (PowerFlex), cluster (NetApp): IOPS average, p95 and peak hour, MB/s, read share, average I/O size")
		about.Row("Sizes", "GB and TB are binary (GiB, TiB)")
		about.Row("Times", "Site time zone ("+time.Local.String()+"), including the peak hour")
		for _, n := range x.notes {
			about.Row("Note", n)
		}
		about.Row("Source", "SANset, read-only. CSV per sheet: /api/export/estate/<sheet>.csv with sheet one of "+sheetIDs())
	}
	if err := xw.Close(); err != nil {
		slog.Error("export", "err", err)
		return
	}
	slog.Info("estate export", "took", time.Since(t0).Round(time.Millisecond), "vms", counts["VMs"], "luns", counts["LUNs"])
}

func sheetIDs() string {
	var ids []string
	for _, sh := range exportSheets {
		ids = append(ids, sh.id)
	}
	return strings.Join(ids, ", ")
}

// exportCSV streams one sheet as CSV.
func (s *Server) exportCSV(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(r.PathValue("sheet"), ".csv")
	var sh *exportSheet
	for i := range exportSheets {
		if exportSheets[i].id == id {
			sh = &exportSheets[i]
		}
	}
	if sh == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no sheet %q; sheets: %s", id, sheetIDs()))
		return
	}
	x, done, ok := s.exportStart(w, r)
	if !ok {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="sanset-%s-%s.csv"`, sh.id, x.at.Format("2006-01-02")))
	w.Header().Set("Cache-Control", "no-store")
	// UTF-8 BOM and CRLF, as the UI's own CSV files (web/src/csv.ts): without
	// the BOM, Excel on the site's Windows desktops reads Hebrew VM, host and
	// datastore names as cp1255 garbage.
	io.WriteString(w, "\ufeff")
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	head := make([]string, len(sh.cols))
	for i, c := range sh.cols {
		head[i] = c.name
	}
	cw.Write(head)
	rec := make([]string, len(sh.cols))
	err := sh.rows(ctx, x, func(row []any) error {
		if !x.keep(row) {
			return nil
		}
		for i := range rec {
			rec[i] = ""
			if i < len(row) {
				rec[i] = csvCell(row[i])
			}
		}
		return cw.Write(rec)
	})
	cw.Flush()
	if err != nil {
		slog.Error("export csv", "sheet", id, "err", err)
	}
}

func csvCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		// A cell starting with = + - @ (or a tab or CR, which Excel skips
		// before one) runs as a formula in Excel: keep it text. A plain
		// number ("-2.5") stays a number.
		if x != "" && strings.ContainsRune("=+-@\t\r", rune(x[0])) {
			if _, err := strconv.ParseFloat(x, 64); err != nil || strings.ContainsAny(x, "\t\r") {
				return "'" + x
			}
		}
		// Excel turns a digit-only text into a number when it opens a CSV: a
		// PowerMax serial "000197900412" loses its zeros, a 15+ digit id is
		// rounded and shown as 1.97E+11. ="..." keeps it text (XLSX cells
		// are typed already and need none of this).
		if digitsOnly(x) && (x[0] == '0' && len(x) > 1 || len(x) >= 11) {
			return `="` + x + `"`
		}
		return x
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return ""
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	}
	return fmt.Sprint(v)
}

func digitsOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

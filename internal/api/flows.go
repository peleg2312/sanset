package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// SAN flows: initiator-target conversations measured by MDS SAN Analytics.
// The collector stores running totals per IT flow; latency over the window
// is rate(time) / rate(I/Os). Per-LUN rows are read live from the switch
// through the collector (flowLUNs).

const (
	flowWindow   = "10m"
	flowBaseline = "7d"
	// The baseline window ends an hour ago, so a slowdown does not raise its
	// own normal, and a flow with less than an hour of history has none.
	flowBaselineOffset = "1h"
	flowMax            = 100000 // flows kept per answer; a fabric this size has ~20k
	flowLabels         = "instance,fabric,side,port,vsan,initiator,target"
)

// FlowSwitch tells the page whether a switch can show flows at all.
type FlowSwitch struct {
	Name, Fabric   string
	Available      bool
	AnalyticsPorts int
	Note           string // why not, in the switch's words
	Flows          int
}

// FlowEnd is one end of a flow.
type FlowEnd struct {
	FCID, WWPN, Switch, Port string
	VC, Host, Cluster        string // ESXi host behind an initiator, when known
	VMs                      int
	Array                    string `json:",omitempty"` // PowerMax serial when the WWPN is a known array port
	FEPort                   string `json:",omitempty"` // its front-end port, e.g. FA-1D:4
}

// FlowRow is one initiator-target flow. ECT is the exchange completion
// time the switch sees (command to status); DAL the data access latency
// (command to first data or transfer-ready), the part spent in the array.
type FlowRow struct {
	Switch, Fabric, Side, Port string // where analytics saw it
	VSAN                       int
	Initiator, Target          FlowEnd
	ECTMs, DALMs               *float64 // now (last 10 minutes), reads and writes together
	ReadMs, WriteMs            *float64
	NormalMs                   *float64 // ECT over the last 7 days
	IOPS                       float64
	Verdict                    string       // array | fabric | unsplit (slow, switch gives no DAL) | normal | idle
	Trend                      [][2]float64 `json:",omitempty"` // ECT over the chosen range, page rows only
}

type flowsResp struct {
	Window     string
	Switches   []FlowSwitch
	Rows       []FlowRow
	Total      int
	Off        int          // flows off baseline (all switches in the answer)
	OffArray   int          // of those, time spent in the array
	OffUnsplit int          // of those, no DAL from the switch: where the time goes is not known
	Scatter    [][2]float64 // DAL, ECT of every flow with I/O
	Errors     []string
}

type flowSet struct {
	rows []FlowRow
	errs []string
}

func (s *Server) flows(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	q := r.URL.Query()
	resp := &flowsResp{Window: flowWindow}
	sws, err := t.Switches(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	for _, sw := range sws {
		fs := FlowSwitch{Name: sw.Name, Fabric: sw.Fabric, Available: len(sw.AnalyticsPorts) > 0, AnalyticsPorts: len(sw.AnalyticsPorts), Note: sw.AnalyticsNote}
		if !fs.Available && fs.Note == "" {
			fs.Note = "not checked yet"
		}
		resp.Switches = append(resp.Switches, fs)
	}
	if s.Metrics == nil {
		resp.Errors = append(resp.Errors, "metrics store not configured")
		writeJSON(w, resp)
		return
	}
	sha := ref.SHA
	set, err := s.flowCache.get(sha, held(s.Snaps, t, func() (*flowSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadFlows(ctx, t)
	}))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	resp.Errors = set.errs
	counts := map[string]int{}
	for _, row := range set.rows {
		counts[row.Switch]++
	}
	for i := range resp.Switches {
		resp.Switches[i].Flows = counts[resp.Switches[i].Name]
	}

	fabric, sw, show := q.Get("fabric"), q.Get("switch"), q.Get("show")
	f := strings.ToLower(strings.TrimSpace(q.Get("q")))
	var rows []FlowRow
	for _, row := range set.rows {
		if (fabric != "" && row.Fabric != fabric) || (sw != "" && row.Switch != sw) {
			continue
		}
		if f != "" && !strings.Contains(strings.ToLower(strings.Join([]string{row.Switch, row.Port, row.Initiator.Host, row.Initiator.Cluster,
			row.Initiator.WWPN, row.Target.WWPN, row.Target.Switch, row.Target.Port, row.Target.Array, row.Target.FEPort}, " ")), f) {
			continue
		}
		off := row.Verdict == "array" || row.Verdict == "fabric" || row.Verdict == "unsplit"
		if off {
			resp.Off++
			switch row.Verdict {
			case "array":
				resp.OffArray++
			case "unsplit":
				resp.OffUnsplit++
			}
		}
		if row.ECTMs != nil && row.DALMs != nil && len(resp.Scatter) < 5000 {
			// 2 decimals (10 µs) is finer than the chart draws, and keeps 5,000 pairs short
			resp.Scatter = append(resp.Scatter, [2]float64{round2(*row.DALMs), round2(*row.ECTMs)})
		}
		if !flowShown(show, row.Verdict) {
			continue
		}
		rows = append(rows, row)
	}
	resp.Total = len(rows)
	off, lim := intParam(r, "offset", 0, 1<<30), intParam(r, "limit", 50, 500)
	if off < len(rows) {
		resp.Rows = append([]FlowRow(nil), rows[off:min(len(rows), off+lim)]...)
	}
	rng := map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour}[q.Get("range")]
	if rng == 0 {
		rng = 6 * time.Hour
	}
	if err := s.flowTrends(r.Context(), resp.Rows, rng); err != nil {
		resp.Errors = append(resp.Errors, "trend: "+err.Error())
	}
	writeJSON(w, resp)
}

// flowShown says whether a row is listed for show: "all" lists every flow,
// "array" the off-baseline flows that lose their time in the array, "fabric"
// those that lose it between host and array (fabric, link, host); anything
// else (the default) every off-baseline flow.
func flowShown(show, verdict string) bool {
	switch show {
	case "all":
		return true
	case "array", "fabric", "unsplit":
		return verdict == show
	}
	return verdict == "array" || verdict == "fabric" || verdict == "unsplit"
}

func flowKey(l map[string]string) string {
	return l["instance"] + "|" + l["side"] + "|" + l["port"] + "|" + l["vsan"] + "|" + l["initiator"] + "|" + l["target"] + "|" + l["fabric"]
}

func flowRate(m, window string) string {
	return fmt.Sprintf("sum by (%s) (rate(sanset_mds_flow_%s[%s]))", flowLabels, m, window)
}

// ectExpr is reads and writes together: total time over total I/Os, in ms.
func ectExpr(window, sel, offset string) string {
	r := func(m string) string {
		if offset != "" {
			return fmt.Sprintf("sum by (%s) (rate(sanset_mds_flow_%s%s[%s] offset %s))", flowLabels, m, sel, window, offset)
		}
		return fmt.Sprintf("sum by (%s) (rate(sanset_mds_flow_%s%s[%s]))", flowLabels, m, sel, window)
	}
	return fmt.Sprintf("(%s + %s) / (%s + %s) / 1000", r("read_time_us_total"), r("write_time_us_total"), r("read_ios_total"), r("write_ios_total"))
}

func (s *Server) loadFlows(ctx context.Context, t *topology.Snapshot) (*flowSet, error) {
	set := &flowSet{}
	names := []string{"read_time_us_total", "write_time_us_total", "read_ios_total", "write_ios_total", "read_dal_us_total", "write_dal_us_total"}
	vals := make([]map[string]float64, len(names))
	errs := make([]error, len(names))
	loads := make([]func(), 0, len(names)+1)
	for i, m := range names {
		loads = append(loads, func() { vals[i], errs[i] = s.instant(ctx, flowRate(m, flowWindow), flowKey) })
	}
	var normal map[string]float64
	var normErr error
	loads = append(loads, func() { normal, normErr = s.instant(ctx, ectExpr(flowBaseline, "", flowBaselineOffset), flowKey) })
	parallel(loads...)
	now := map[string]map[string]float64{}
	for i, m := range names {
		if errs[i] != nil {
			return nil, errs[i]
		}
		now[m] = vals[i]
	}
	if normErr != nil {
		set.errs = append(set.errs, "baseline: "+normErr.Error())
	}
	ends := map[string]map[string]topology.Endpoint{}
	endpoint := func(sw, fabric string, vsan int, fcid string) FlowEnd {
		ek := fabric + "|" + sw
		if ends[ek] == nil {
			m, err := t.EndpointsAt(ctx, fabric, sw)
			if err != nil {
				set.errs = append(set.errs, err.Error())
			}
			ends[ek] = m
		}
		e := ends[ek][topology.EndpointKey(vsan, fcid)]
		return FlowEnd{FCID: fcid, WWPN: e.WWPN, Switch: e.Switch, Port: e.Port, VC: e.VC, Host: e.Host, Cluster: e.Cluster, VMs: e.VMs, Array: e.Array, FEPort: e.FEPort}
	}
	div := func(a, b float64) *float64 {
		if b <= 0 || math.IsNaN(a) || math.IsInf(a, 0) {
			return nil
		}
		v := a / b / 1000
		return &v
	}
	// The same flow seen on the host's switch and the array's switch: keep
	// the initiator side's row.
	seen := map[string]int{}
	fabOf := t.VSANFabricOf(ctx) // a switch that carries both fabrics: the VSAN's
	for k := range now["read_ios_total"] {
		p := strings.Split(k, "|")
		if len(p) != 7 || len(set.rows) >= flowMax {
			continue
		}
		vsan, _ := strconv.Atoi(p[3])
		ri, wi := now["read_ios_total"][k], now["write_ios_total"][k]
		// A counter the switch does not export (DAL needs a recent NX-OS) is
		// absent, not zero: a zero DAL would read "the time is outside the
		// array" and blame the fabric.
		has := func(m string) bool { _, ok := now[m][k]; return ok }
		row := FlowRow{Switch: p[0], Side: p[1], Port: p[2], VSAN: vsan, Fabric: fabOf(p[0], vsan, p[6]), IOPS: ri + wi}
		if has("read_time_us_total") || has("write_time_us_total") {
			row.ECTMs = div(now["read_time_us_total"][k]+now["write_time_us_total"][k], ri+wi)
		}
		if has("read_dal_us_total") || has("write_dal_us_total") {
			row.DALMs = div(now["read_dal_us_total"][k]+now["write_dal_us_total"][k], ri+wi)
		}
		if has("read_time_us_total") {
			row.ReadMs = div(now["read_time_us_total"][k], ri)
		}
		if has("write_time_us_total") {
			row.WriteMs = div(now["write_time_us_total"][k], wi)
		}
		row.NormalMs = finite(normal, k)
		row.Verdict = verdict(row)
		row.Initiator, row.Target = endpoint(row.Switch, row.Fabric, vsan, p[4]), endpoint(row.Switch, row.Fabric, vsan, p[5])
		id := row.Fabric + "|" + p[3] + "|" + p[4] + "|" + p[5]
		if i, dup := seen[id]; dup {
			if set.rows[i].Side == "target" && row.Side == "initiator" {
				set.rows[i] = row
			}
			continue
		}
		seen[id] = len(set.rows)
		set.rows = append(set.rows, row)
	}
	rank := map[string]int{"array": 0, "fabric": 1, "unsplit": 2, "normal": 3, "idle": 4}
	sort.SliceStable(set.rows, func(i, j int) bool {
		a, b := set.rows[i], set.rows[j]
		if rank[a.Verdict] != rank[b.Verdict] {
			return rank[a.Verdict] < rank[b.Verdict]
		}
		if x, y := val(a.ECTMs), val(b.ECTMs); x != y {
			return x > y
		}
		return a.Switch+a.Initiator.FCID+a.Target.FCID < b.Switch+b.Initiator.FCID+b.Target.FCID
	})
	return set, nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func val(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}

// verdict says where a slow flow loses its time. Off baseline means ECT of at
// least lim().SlowMs and at least lim().SlowRatio times its 7-day normal (or no normal
// yet). Then DAL near ECT puts the time in the array; ECT well above DAL
// puts it between host and array (fabric, link, slow drain).
func verdict(r FlowRow) string {
	if r.ECTMs == nil || r.IOPS < 0.1 {
		return "idle"
	}
	ect := *r.ECTMs
	if ect < lim().SlowMs || (r.NormalMs != nil && ect < lim().SlowRatio**r.NormalMs) {
		return "normal"
	}
	if r.DALMs == nil { // the switch gave no DAL: where the time goes is not known
		return "unsplit"
	}
	if *r.DALMs >= 0.6*ect {
		return "array"
	}
	return "fabric"
}

// flowTrends adds each page row's ECT over the range (24 points).
func (s *Server) flowTrends(ctx context.Context, rows []FlowRow, rng time.Duration) error {
	if len(rows) == 0 {
		return nil
	}
	inits := map[string]bool{}
	for _, r := range rows {
		inits[r.Initiator.FCID] = true
	}
	var alt []string
	for k := range inits {
		alt = append(alt, k)
	}
	sort.Strings(alt)
	sel := fmt.Sprintf(`{initiator=~%s}`, metricRE(alt))
	// Cached like the flows themselves: paging back and forth, the fabric
	// page and several users ask for the same trends.
	by, err := s.trendCache.get(rng.String()+sel, func() (map[string][][2]float64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		end := time.Now()
		ser, err := s.Metrics.QueryRange(ctx, ectExpr(flowWindow, sel, ""), end.Add(-rng), end, rng/24)
		if err != nil {
			return nil, err
		}
		by := map[string][][2]float64{}
		for _, x := range ser {
			var pts [][2]float64
			for _, p := range x.Points {
				if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
					pts = append(pts, p)
				}
			}
			by[flowKey(x.Labels)] = pts
		}
		return by, nil
	})
	if err != nil {
		return err
	}
	for i := range rows {
		r := &rows[i]
		r.Trend = by[r.Switch+"|"+r.Side+"|"+r.Port+"|"+strconv.Itoa(r.VSAN)+"|"+r.Initiator.FCID+"|"+r.Target.FCID+"|"+r.Fabric]
	}
	return nil
}

func finite(m map[string]float64, k string) *float64 {
	v, ok := m[k]
	if !ok || math.IsInf(v, 0) || math.IsNaN(v) {
		return nil
	}
	return &v
}

// collectorGet asks the active collector for an on-demand read.
func (s *Server) collectorGet(ctx context.Context, path string, q url.Values, out any) error {
	if s.CollectorURL == "" {
		return errors.New("on-demand reads need api.collector_url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.CollectorURL, "/")+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	c := s.CollectorClient
	if c == nil {
		c = collectorClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		err := fmt.Errorf("collector: HTTP %d", resp.StatusCode)
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			err = errors.New(e.Error)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return &liveReadBusy{err: err, retryAfter: resp.Header.Get("Retry-After")}
		}
		return err
	}
	return json.Unmarshal(b, out)
}

// liveReadBusy: the collector refused a live read because the source's
// per-minute allowance is used up (docs/source-load.md).
type liveReadBusy struct {
	err        error
	retryAfter string
}

func (e *liveReadBusy) Error() string { return e.err.Error() }

// writeLiveErr answers a failed live read: 429 with Retry-After when the
// allowance is used up, else 502 (the source or collector failed).
func writeLiveErr(w http.ResponseWriter, err error) {
	var b *liveReadBusy
	if errors.As(err, &b) {
		if b.retryAfter != "" {
			w.Header().Set("Retry-After", b.retryAfter)
		}
		writeErr(w, http.StatusTooManyRequests, err)
		return
	}
	writeErr(w, http.StatusBadGateway, err)
}

var collectorClient = &http.Client{Timeout: 40 * time.Second, Transport: &http.Transport{Proxy: nil}}

// ITLRow mirrors the collector's answer: one LUN of a flow.
type ITLRow struct {
	Target, LUN           string
	ReadIOs, WriteIOs     float64
	ReadAvgMs, WriteAvgMs *float64
	DALMs                 *float64
	ReadMaxMs, WriteMaxMs float64
	TargetEnd             FlowEnd
}

// flowLUNs reads one flow's per-LUN rows live from the switch.
func (s *Server) flowLUNs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if _, err := strconv.Atoi(q.Get("vsan")); err != nil || q.Get("switch") == "" || q.Get("port") == "" || q.Get("initiator") == "" ||
		(q.Get("side") != "initiator" && q.Get("side") != "target") {
		writeErr(w, http.StatusBadRequest, errors.New("switch, side (initiator|target), port, vsan and initiator are required"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	var rows []ITLRow
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	err = s.collectorGet(ctx, "/ondemand/mds/itl", url.Values{"source": {q.Get("switch")}, "side": {q.Get("side")}, "port": {q.Get("port")},
		"vsan": {q.Get("vsan")}, "initiator": {q.Get("initiator")}}, &rows)
	if err != nil {
		writeLiveErr(w, err)
		return
	}
	vsan, _ := strconv.Atoi(q.Get("vsan"))
	if ends, err := t.EndpointsAt(ctx, q.Get("fabric"), q.Get("switch")); err == nil {
		for i := range rows {
			e := ends[topology.EndpointKey(vsan, rows[i].Target)]
			rows[i].TargetEnd = FlowEnd{FCID: rows[i].Target, WWPN: e.WWPN, Switch: e.Switch, Port: e.Port, Array: e.Array, FEPort: e.FEPort}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return val(rows[i].ReadAvgMs)+val(rows[i].WriteAvgMs) > val(rows[j].ReadAvgMs)+val(rows[j].WriteAvgMs)
	})
	writeJSON(w, cutITL(rows))
}

// flowLUNsMax bounds /api/flows/luns: a target port with no initiator asked
// for can carry every host's LUNs (tens of thousands of ITLs).
const flowLUNsMax = 2000

// cutITL keeps the slowest flowLUNsMax rows (rows are slowest first) and
// says in Note when rows were left out.
func cutITL(rows []ITLRow) map[string]any {
	note := "Averages since the switch started counting this flow; read live from the switch."
	total := len(rows)
	if total > flowLUNsMax {
		rows = rows[:flowLUNsMax]
		note += fmt.Sprintf(" Showing the slowest %d of %d LUNs.", flowLUNsMax, total)
	}
	return map[string]any{"Rows": rows, "Note": note, "Total": total, "Truncated": total > len(rows)}
}

// DeviceLatency is one PowerMax device's last hour, read live from Unisphere.
type DeviceLatency struct {
	Unisphere, Array, Device string
	Points                   []struct {
		Time   time.Time
		Values map[string]float64
	}
}

// deviceLatency answers the device page's "read this device's latency now".
func (s *Server) deviceLatency(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	d, err := t.LUN(r.Context(), r.PathValue("naa"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if d.PowerMax == nil {
		writeErr(w, http.StatusNotFound, errors.New("not a PowerMax device that Unisphere reports"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	out := DeviceLatency{Unisphere: d.PowerMax.Unisphere, Array: d.PowerMax.Array, Device: d.PowerMax.Device}
	if err := s.collectorGet(ctx, "/ondemand/powermax/device", url.Values{"source": {out.Unisphere}, "array": {out.Array}, "device": {out.Device}}, &out); err != nil {
		writeLiveErr(w, err)
		return
	}
	writeJSON(w, out)
}

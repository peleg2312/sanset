package api

// PowerMax service level compliance (docs/powermax-slo.md), from numbers
// SANset already stores (no new source call):
//
//   - Missing now: every storage group with its service level
//     (sanset_powermax_storage_group_slo_info, hourly) and its write response
//     time over the last 15 minutes, "over" when sloOver says so (twice the
//     level's expected time and 1 ms over it, the rule of the SG page).
//     Storage groups the topology has with no level read are listed as
//     "no service level". Three queries for the estate, not one per group.
//   - Compliance: per level, the share of 5-minute intervals of the last 30
//     days each group ran within that line, from ONE subquery per level
//     (five in all). Averaged per level, array and owner, each group alike.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// sloLevels in display order (best first).
var sloLevels = []string{"Diamond", "Platinum", "Gold", "Silver", "Bronze"}

// sloLine is the response time above which a level counts as missed.
func sloLine(target float64) float64 { return math.Max(2*target, target+1) }

// SLORow is one storage group's service level now.
type SLORow struct {
	Array, SG, Level string
	TargetMs         *float64 `json:",omitempty"` // the level's expected response time
	LineMs           *float64 `json:",omitempty"` // missed above this
	NowMs            *float64 `json:",omitempty"` // write response time, last 15 minutes
	IOPS             *float64 `json:",omitempty"`
	Ratio            *float64 `json:",omitempty"` // NowMs / TargetMs
	// Status: over | within | no_target (Optimized, None) | no_level (none read) | no_latency
	Status string
	Owner  string `json:",omitempty"`
	Link   string
}

type sloResp struct {
	Rows   []SLORow
	Total  int            // rows after the filter
	Counts map[string]int // per status, before the filter
	Note   string         `json:",omitempty"`
	Read   bool           // service levels were read for some group
}

var sloStatusRank = map[string]int{"over": 0, "no_level": 1, "no_latency": 2, "within": 3, "no_target": 4}

// loadSLO builds every row of one array ("" = all), cached a minute.
func (s *Server) loadSLO(ctx context.Context, t *topology.Snapshot, array string) (*sloResp, error) {
	if s.Metrics == nil {
		return nil, errNoMetrics
	}
	sha, _ := s.Snaps.Info()
	return s.dell.slo.get(sha+"|"+array, func() (*sloResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		sel := ""
		if array != "" {
			sel = "{array=" + promQ(array) + "}"
		}
		now := time.Now()
		levels, err := s.Metrics.QueryRange(ctx, "last_over_time(sanset_powermax_storage_group_slo_info"+sel+"[3h])", now, now, time.Minute)
		if err != nil {
			return nil, err
		}
		key := func(a, g string) string { return a + "\x00" + g }
		lv := map[string]string{}
		for _, x := range levels {
			if a, g, l := x.Labels["array"], x.Labels["id"], x.Labels["slo"]; a != "" && g != "" && len(x.Points) > 0 {
				lv[key(a, g)] = l
			}
		}
		byKey := func(q string) map[string]float64 {
			out := map[string]float64{}
			ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
			if err != nil {
				return out
			}
			for _, x := range ser {
				if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) {
					out[key(x.Labels["array"], x.Labels["id"])] = x.Points[n-1][1]
				}
			}
			return out
		}
		wrt := byKey("max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time" + sel + "[15m]))")
		ios := byKey("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios" + sel + "[15m]))")
		// Every storage group the topology knows (groups with no level read too).
		groups := map[string][2]string{}
		for k := range lv {
			a, g, _ := strings.Cut(k, "\x00")
			groups[k] = [2]string{a, g}
		}
		rows, err := t.Rows(ctx, `SELECT DISTINCT v.array, g.sg FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE ?1 = '' OR v.array = ?1`, array)
		if err == nil {
			for _, r := range rows {
				a, g := rowStr(r, "array"), rowStr(r, "sg")
				groups[key(a, g)] = [2]string{a, g}
			}
		}
		owner := s.objOwner(t)
		out := &sloResp{Counts: map[string]int{}, Read: len(lv) > 0}
		for k, ag := range groups {
			r := SLORow{Array: ag[0], SG: ag[1], Level: lv[k], Link: objHref("pmax-sg", "array", ag[0], "sg", ag[1])}
			if v, ok := ios[k]; ok {
				r.IOPS = &v
			}
			rt, haveNow := wrt[k]
			if haveNow {
				r.NowMs = &rt
			}
			target, hasTarget := pmaxSLOTarget(r.Level)
			switch {
			case r.Level == "":
				r.Status = "no_level"
			case !hasTarget:
				r.Status = "no_target"
			case !haveNow:
				r.Status = "no_latency"
			case sloOver(rt, target):
				r.Status = "over"
			default:
				r.Status = "within"
			}
			if hasTarget {
				line := sloLine(target)
				r.TargetMs, r.LineMs = &target, &line
				if haveNow {
					ratio := rt / target
					r.Ratio = &ratio
				}
			}
			r.Owner, _ = owner(OffNormal{Kind: "sg", System: ag[0], ID: ag[1]})
			out.Rows = append(out.Rows, r)
			out.Counts[r.Status]++
		}
		if !out.Read {
			out.Note = "No service level read: Unisphere's storage group read (hourly, with the host I/O limits) has given none yet."
		}
		return out, nil
	})
}

// sloAPI answers GET /api/powermax/slo?array=&status=&q=&sort=&desc=&offset=&limit=.
func (s *Server) sloAPI(w http.ResponseWriter, r *http.Request) {
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	q := r.URL.Query()
	all, err := s.loadSLO(r.Context(), t, q.Get("array"))
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, errNoMetrics) {
			code = http.StatusServiceUnavailable
		}
		writeErr(w, code, err)
		return
	}
	status := map[string]bool{}
	for _, v := range strings.Split(q.Get("status"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			status[v] = true
		}
	}
	text := strings.ToLower(strings.TrimSpace(q.Get("q")))
	rows := make([]SLORow, 0, len(all.Rows))
	for _, x := range all.Rows {
		if len(status) > 0 && !status[x.Status] {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(x.Array+" "+x.SG+" "+x.Level+" "+x.Owner), text) {
			continue
		}
		rows = append(rows, x)
	}
	sortSLO(rows, q.Get("sort"), q.Get("desc") == "1")
	off, lim := pageParams(r)
	out := sloResp{Total: len(rows), Counts: all.Counts, Note: all.Note, Read: all.Read}
	out.Rows = rows[min(off, len(rows)):min(off+lim, len(rows))]
	writeJSON(w, out)
}

func sortSLO(rows []SLORow, by string, desc bool) {
	num := func(p *float64) float64 {
		if p == nil {
			return -1
		}
		return *p
	}
	less := func(a, b SLORow) int {
		switch by {
		case "array":
			return cmp.Compare(a.Array, b.Array)
		case "sg":
			return cmp.Compare(a.SG, b.SG)
		case "level":
			return cmp.Compare(slices.Index(sloLevels, a.Level), slices.Index(sloLevels, b.Level))
		case "now":
			return cmp.Compare(num(a.NowMs), num(b.NowMs))
		case "iops":
			return cmp.Compare(num(a.IOPS), num(b.IOPS))
		case "owner":
			return cmp.Compare(a.Owner, b.Owner)
		case "ratio":
			return cmp.Compare(num(a.Ratio), num(b.Ratio))
		}
		// Default: missed first, worst ratio first.
		if c := cmp.Compare(sloStatusRank[a.Status], sloStatusRank[b.Status]); c != 0 {
			return c
		}
		return cmp.Compare(num(b.Ratio), num(a.Ratio))
	}
	slices.SortStableFunc(rows, func(a, b SLORow) int {
		c := less(a, b)
		if desc {
			c = -c
		}
		if c == 0 {
			c = cmp.Compare(a.Array+"/"+a.SG, b.Array+"/"+b.SG)
		}
		return c
	})
}

// SLOShare is one compliance number: the share of intervals within the line.
type SLOShare struct {
	Name   string  // level, array or owner
	Level  string  `json:",omitempty"` // for array and owner rows
	Pct    float64 // 0-100
	Groups int
}

type sloCompliance struct {
	Days     int
	From, To time.Time
	Levels   []SLOShare // per level, estate (or the asked array)
	Arrays   []SLOShare // per array and level, worst first
	Owners   []SLOShare // per owner and level, worst first
	Worst    []SLOShare // the groups least often within (Name = array/sg)
	Errors   []string   `json:",omitempty"`
	Note     string     `json:",omitempty"`
}

// sloComplianceQuery: per group of one level, the share of 5-minute
// intervals its write response time was at or under the line.
func sloComplianceQuery(level string, line float64, sel string, days int) string {
	return fmt.Sprintf(`avg_over_time(((max by (array, id) (sanset_powermax_storage_group_write_response_time%s) <= bool %g) and on (array, id) max by (array, id) (last_over_time(sanset_powermax_storage_group_slo_info{slo=~"(?i)%s"%s}[1h])))[%dd:5m])`,
		sel, line, level, strings.TrimSuffix(strings.Replace(sel, "{", ",", 1), "}"), days)
}

// loadSLOCompliance reads the last days ending at end, cached an hour.
func (s *Server) loadSLOCompliance(t *topology.Snapshot, array string, days int, end time.Time) (*sloCompliance, error) {
	if s.Metrics == nil {
		return nil, errNoMetrics
	}
	end = end.Truncate(time.Hour)
	key := array + "|" + fmt.Sprint(days) + "|" + end.UTC().Format(time.RFC3339)
	return s.dell.comp.getTTL(key, time.Hour, func() (*sloCompliance, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		sel := ""
		if array != "" {
			sel = "{array=" + promQ(array) + "}"
		}
		out := &sloCompliance{Days: days, From: end.Add(-time.Duration(days) * 24 * time.Hour), To: end}
		owner := s.objOwner(t)
		type acc struct {
			sum float64
			n   int
		}
		arr, own := map[[2]string]*acc{}, map[[2]string]*acc{}
		var worst []SLOShare
		for _, lv := range sloLevels {
			target, _ := pmaxSLOTarget(lv)
			ser, err := s.Metrics.QueryRange(ctx, sloComplianceQuery(lv, sloLine(target), sel, days), end, end, time.Minute)
			if err != nil {
				out.Errors = append(out.Errors, lv+": "+shortErr(err))
				continue
			}
			var tot acc
			for _, x := range ser {
				n := len(x.Points)
				if n == 0 || math.IsNaN(x.Points[n-1][1]) {
					continue
				}
				v := math.Min(math.Max(x.Points[n-1][1], 0), 1)
				a, g := x.Labels["array"], x.Labels["id"]
				tot.sum, tot.n = tot.sum+v, tot.n+1
				for _, m := range []struct {
					to  map[[2]string]*acc
					key string
				}{{arr, a}, {own, ownerName(owner, a, g)}} {
					k := [2]string{m.key, lv}
					if m.to[k] == nil {
						m.to[k] = &acc{}
					}
					m.to[k].sum, m.to[k].n = m.to[k].sum+v, m.to[k].n+1
				}
				worst = append(worst, SLOShare{Name: a + "/" + g, Level: lv, Pct: 100 * v, Groups: 1})
			}
			if tot.n > 0 {
				out.Levels = append(out.Levels, SLOShare{Name: lv, Pct: 100 * tot.sum / float64(tot.n), Groups: tot.n})
			}
		}
		flat := func(m map[[2]string]*acc) []SLOShare {
			var l []SLOShare
			for k, a := range m {
				l = append(l, SLOShare{Name: k[0], Level: k[1], Pct: 100 * a.sum / float64(a.n), Groups: a.n})
			}
			sort.Slice(l, func(i, j int) bool {
				if l[i].Pct != l[j].Pct {
					return l[i].Pct < l[j].Pct
				}
				return l[i].Name+l[i].Level < l[j].Name+l[j].Level
			})
			return l
		}
		out.Arrays, out.Owners = flat(arr), flat(own)
		sort.Slice(worst, func(i, j int) bool {
			if worst[i].Pct != worst[j].Pct {
				return worst[i].Pct < worst[j].Pct
			}
			return worst[i].Name < worst[j].Name
		})
		out.Worst = worst[:min(len(worst), 20)]
		if len(out.Levels) == 0 && len(out.Errors) == 0 {
			out.Note = "No storage group with a Diamond to Bronze service level and write latency in this window."
		}
		return out, nil
	})
}

func ownerName(owner func(OffNormal) (string, string), a, g string) string {
	n, _ := owner(OffNormal{Kind: "sg", System: a, ID: g})
	return cmp.Or(n, "Unknown")
}

// sloComplianceAPI answers GET /api/powermax/slo/compliance?array=&days=30.
func (s *Server) sloComplianceAPI(w http.ResponseWriter, r *http.Request) {
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	days := intParam(r, "days", 30, 90)
	out, err := s.loadSLOCompliance(t, r.URL.Query().Get("array"), max(days, 1), time.Now())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, out)
}

// sloReportSection is the monthly report's service level part.
func (s *Server) sloReportSection(t *topology.Snapshot, win periodWin) ReportSection {
	sec := ReportSection{ID: "slo", Title: "Service level compliance (PowerMax)", Link: "/arrays"}
	c, err := s.loadSLOCompliance(t, "", win.Days, win.To)
	if err != nil {
		sec.Note = "Not read: " + shortErr(err)
		return sec
	}
	if len(c.Levels) == 0 {
		sec.Summary = "No storage group with a service level target and write latency in the period."
		sec.Note = c.Note
		return sec
	}
	var parts []string
	for _, l := range c.Levels {
		lvl := "ok"
		switch {
		case l.Pct < 95:
			lvl = "crit"
		case l.Pct < 99:
			lvl = "warn"
		}
		sec.Counts = append(sec.Counts, ReportCount{Label: l.Name + " within target", N: math.Round(l.Pct*10) / 10, Unit: "%", Level: lvl})
		parts = append(parts, fmt.Sprintf("%s %.1f%%", l.Name, l.Pct))
	}
	sec.Summary = "Share of 5-minute intervals each storage group's write response time stayed within its service level: " + strings.Join(parts, ", ") + "."
	tb := ReportTable{Title: "Lowest per array and level", Cols: []string{"Array", "Level", "Within target", "Storage groups"}, Total: len(c.Arrays), Link: "/arrays"}
	for _, a := range c.Arrays[:min(len(c.Arrays), 10)] {
		tb.Rows = append(tb.Rows, []string{a.Name, a.Level, fmt.Sprintf("%.1f%%", a.Pct), fmt.Sprint(a.Groups)})
		tb.Links = append(tb.Links, "/arrays/"+url.PathEscape(a.Name)+"?tab=groups")
	}
	ob := ReportTable{Title: "Lowest per owner and level", Cols: []string{"Owner", "Level", "Within target", "Storage groups"}, Total: len(c.Owners)}
	for _, a := range c.Owners[:min(len(c.Owners), 10)] {
		ob.Rows = append(ob.Rows, []string{a.Name, a.Level, fmt.Sprintf("%.1f%%", a.Pct), fmt.Sprint(a.Groups)})
	}
	sec.Tables = []ReportTable{tb, ob}
	sec.Note = "Within target: write response time at most twice the level's expected time and no more than 1 ms over it (Diamond 1.6 ms, Platinum 1.8, Gold 2, Silver 7.2, Bronze 14.4). Each storage group counts alike."
	if len(c.Errors) > 0 {
		sec.Note += " Not read: " + strings.Join(c.Errors, "; ") + "."
	}
	return sec
}

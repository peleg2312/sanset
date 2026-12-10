package api

// FPIN notices from the PowerMax arrays (docs/powermax-105.md). Unisphere
// 10.5 lists the Fabric Performance Impact Notifications each array
// received: the fabric telling the array a port is congested, has a bad
// link, or dropped frames. The collector stores them as
// sanset_powermax_fpin_events (one sample per notice time); here they are
// counted per port pair, named with the host whose HBA they are about, and
// shown on the host page, in /api/events, in the slow-drain diagnosis and
// in the MCP tools.
//
//	GET /api/fpin?since=24h&vc=&host=&wwn=&array=&type=&limit=100

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

const fpinTTL = 5 * time.Minute

// fpinCached is one read of the notices and how many arrays offer them.
type fpinCached struct {
	rows []FPINRow
	read int
}

// FPINRow is the notices of one type about one port, seen by one array port.
type FPINRow struct {
	Array, Instance string
	Type            string // congestion, peer-congestion, link-integrity, delivery, other
	WWN             string // the port the notices are about (a host HBA, an array port)
	DetectingWWN    string `json:",omitempty"` // the switch port that detected it
	Port            string `json:",omitempty"` // the array port that received them
	Count           float64
	Last            time.Time // the newest 5-minute step with a notice
	// From the topology: the HBA's host and the switch port it logs in on.
	VC, Host, Fabric, Switch, SwitchPort string `json:",omitempty"`
}

type fpinResp struct {
	Since  string
	Read   int    // arrays whose Unisphere offers FPIN in REST (10.5+)
	Help   string `json:",omitempty"`
	Error  string `json:",omitempty"`
	Totals map[string]float64
	Rows   []FPINRow
	RowsN  int
}

const fpinHelp = "FPIN notices come from Unisphere for PowerMax 10.5 or later (REST). No Unisphere here offers them yet: older releases show FPIN only in their own Alerts page and SAN Health view."

func (s *Server) fpinRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/fpin", s.fpinList)
}

// fpinRows reads every notice of the last 24 hours (or 7 days), once per 5
// minutes, joined to the hosts' HBA logins.
func (s *Server) fpinRows(ctx context.Context, window time.Duration) ([]FPINRow, int, error) {
	if s.Metrics == nil {
		return nil, 0, errors.New("no metrics store")
	}
	key := "24h"
	if window > 24*time.Hour {
		key, window = "7d", 7*24*time.Hour
	} else {
		window = 24 * time.Hour
	}
	v, err := s.fpinCache.getTTL(key, fpinTTL, func() (fpinCached, error) {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		end := evalAt(ctx)
		// Each 5-minute step sums the notices stamped inside it: every notice counts once.
		ser, err := s.Metrics.QueryRange(cctx, "sum by (array, instance, type, wwn, detecting_wwn, port) (sum_over_time(sanset_powermax_fpin_events[5m]))", end.Add(-window), end, 5*time.Minute)
		if err != nil {
			return fpinCached{}, err
		}
		var out fpinCached
		for _, x := range ser {
			r := FPINRow{Array: x.Labels["array"], Instance: x.Labels["instance"], Type: x.Labels["type"], WWN: x.Labels["wwn"],
				DetectingWWN: x.Labels["detecting_wwn"], Port: x.Labels["port"]}
			for _, p := range x.Points {
				if math.IsNaN(p[1]) || p[1] <= 0 {
					continue
				}
				r.Count += p[1]
				if t := time.Unix(int64(p[0]), 0).UTC(); t.After(r.Last) {
					r.Last = t
				}
			}
			if r.Count > 0 {
				out.rows = append(out.rows, r)
			}
		}
		if m, err := s.instant(cctx, "max by (array) (last_over_time(sanset_powermax_fpin_read[15m]))", func(l map[string]string) string { return l["array"] }); err == nil {
			out.read = len(m)
		}
		logins := s.hbaLogins()
		for i := range out.rows {
			if l, ok := logins[strings.ToLower(out.rows[i].WWN)]; ok {
				r := &out.rows[i]
				r.VC, r.Host, r.Fabric, r.Switch, r.SwitchPort = l.VC, l.Host, l.Fabric, l.Switch, l.Port
			}
		}
		sort.Slice(out.rows, func(i, j int) bool {
			a, b := out.rows[i], out.rows[j]
			if a.Last.Equal(b.Last) {
				return a.Count > b.Count
			}
			return a.Last.After(b.Last)
		})
		return out, nil
	})
	return v.rows, v.read, err
}

// hbaLogins maps an HBA WWPN (lower case) to its host and switch port, once per snapshot.
func (s *Server) hbaLogins() map[string]topology.HostLogin {
	if s.Snaps == nil {
		return nil
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil
	}
	defer ref.Release()
	v, err := s.pageCache.get(ref.Snap, "fpin-hba-logins", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ls, err := ref.Snap.HostLogins(ctx)
		if err != nil {
			return nil, err
		}
		m := make(map[string]topology.HostLogin, len(ls))
		for _, l := range ls {
			m[strings.ToLower(l.WWPN)] = l
		}
		return m, nil
	})
	if err != nil {
		return nil
	}
	m, _ := v.(map[string]topology.HostLogin)
	return m
}

// fpinFilter picks rows; empty fields match anything.
type fpinFilter struct {
	VC, Host, WWN, Array string
	Types                []string
	Since                time.Time
}

func fpinFilterOf(q url.Values) fpinFilter {
	f := fpinFilter{VC: q.Get("vc"), Host: q.Get("host"), WWN: strings.ToLower(q.Get("wwn")), Array: q.Get("array")}
	for _, t := range strings.Split(q.Get("type"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			f.Types = append(f.Types, t)
		}
	}
	return f
}

func (f fpinFilter) match(r FPINRow) bool {
	short := func(h string) string { h, _, _ = strings.Cut(strings.ToLower(h), "."); return h }
	switch {
	case !f.Since.IsZero() && r.Last.Before(f.Since):
	case f.VC != "" && !strings.EqualFold(f.VC, r.VC):
	case f.Host != "" && short(f.Host) != short(r.Host):
	case f.WWN != "" && f.WWN != strings.ToLower(r.WWN) && f.WWN != strings.ToLower(r.DetectingWWN):
	case f.Array != "" && f.Array != r.Array:
	case len(f.Types) > 0 && !slices.Contains(f.Types, r.Type):
	default:
		return true
	}
	return false
}

func (s *Server) fpinList(w http.ResponseWriter, r *http.Request) {
	since := 24 * time.Hour
	if v := r.URL.Query().Get("since"); v != "" {
		d, err := parseSince(v)
		if err != nil || d > 7*24*time.Hour || d <= 0 {
			writeErr(w, http.StatusBadRequest, errors.New("since: want 1h to 7d"))
			return
		}
		since = d
	}
	out := s.fpinAnswer(r.Context(), since, fpinFilterOf(r.URL.Query()), intParam(r, "limit", 100, 500))
	writeJSON(w, out)
}

// fpinAnswer is the /api/fpin answer (also part of /api/events).
func (s *Server) fpinAnswer(ctx context.Context, since time.Duration, f fpinFilter, limit int) *fpinResp {
	out := &fpinResp{Since: fmtSince(since), Totals: map[string]float64{}, Rows: []FPINRow{}}
	rows, read, err := s.fpinRows(ctx, since)
	out.Read = read
	if err != nil {
		out.Error = "metrics: " + shortErr(err)
		return out
	}
	if read == 0 && len(rows) == 0 {
		out.Help = fpinHelp
	}
	f.Since = evalAt(ctx).Add(-since)
	for _, x := range rows {
		if !f.match(x) {
			continue
		}
		out.Totals[x.Type] += x.Count
		out.RowsN++
		if len(out.Rows) < limit {
			out.Rows = append(out.Rows, x)
		}
	}
	return out
}

// fpinText is one plain line for a row: "12 congestion notices about
// vmhba2's port, last 10:35, array 0001979... port OR-1C:0".
func fpinText(r FPINRow) string {
	what := map[string]string{"congestion": "congestion", "peer-congestion": "peer congestion (a device it talks to is congested)",
		"link-integrity": "link integrity (bad link: CRC, loss of signal)", "delivery": "delivery disruption (frames dropped)"}[r.Type]
	if what == "" {
		what = r.Type
	}
	s := fmt.Sprintf("%s %s FPIN notice%s, last %s UTC, logged by array %s", strconv.FormatFloat(r.Count, 'f', -1, 64), what, fpinS(r.Count), r.Last.Format("15:04"), r.Array)
	if r.Port != "" {
		s += " port " + r.Port
	}
	return s
}

func fpinS(n float64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// fpinChecks adds, to each MDS port on the VM's host side, the FPIN notices
// the arrays logged about the host HBAs that log in there (24 h).
func (s *Server) fpinChecks(ctx context.Context, d *topology.VMDetail, hp *DiagHop) {
	if hp == nil || len(d.Paths) == 0 {
		return
	}
	rows, _, err := s.fpinRows(ctx, 24*time.Hour)
	if err != nil || len(rows) == 0 {
		return
	}
	byPort := map[string][]FPINRow{} // "switch port" -> rows about HBAs there
	for _, p := range d.Paths {
		w := strings.ToLower(p.WWPN)
		if w == "" || p.Switch == "" {
			continue
		}
		for _, r := range rows {
			if strings.ToLower(r.WWN) == w {
				k := p.Switch + " " + p.SwitchPort
				if !slices.ContainsFunc(byPort[k], func(x FPINRow) bool { return x == r }) {
					byPort[k] = append(byPort[k], r)
				}
			}
		}
	}
	for i := range hp.Items {
		it := &hp.Items[i]
		rs := byPort[it.Name]
		if len(rs) == 0 {
			continue
		}
		if c, ok := fpinCheck(rs); ok {
			it.Checks = append(it.Checks, c)
			it.Status = worst(it.Checks)
		}
	}
}

// fpinCheckLabel starts the check's label (fpinEvidence finds it by it).
const fpinCheckLabel = "FPIN notices about the host HBA"

// fpinCheck: congestion notices (the fabric says this HBA's port is
// congested or slow to take frames) warn from one and are bad from ten in
// 24 h; link-integrity and delivery notices warn.
func fpinCheck(rs []FPINRow) (Check, bool) {
	var cong, other float64
	var lines []string
	for _, r := range rs {
		if r.Type == "congestion" || r.Type == "peer-congestion" {
			cong += r.Count
		} else {
			other += r.Count
		}
		lines = append(lines, fpinText(r))
	}
	n := cong + other
	if n == 0 {
		return Check{}, false
	}
	c := Check{Label: fpinCheckLabel + " (from the array, 24 h)", Unit: "count", Now: &n, State: "warn", Note: strings.Join(lines, "; ")}
	if cong >= 10 {
		c.State = "bad"
	}
	return c, true
}

// fpinEvidence is the sentence added to the slow-drain cause when the
// array also logged FPIN notices about the host behind that port ("" if none).
func fpinEvidence(it *DiagItem) string {
	if it == nil {
		return ""
	}
	c := findCheck(it, fpinCheckLabel)
	if c == nil || c.Now == nil {
		return ""
	}
	return fmt.Sprintf(" The array confirms it: the fabric sent it %s FPIN notices about the host's HBA in 24 hours (%s).", num(c.Now), c.Note)
}

package api

// Ransomware signals from block storage (docs/ransomware.md):
//   - PowerMax: each storage group's unreducible share of its data, learned
//     over two weeks; encrypted data does not reduce, so a sudden rise of the
//     unreducible share (or a drop of the reduction ratio) is flagged.
//   - ONTAP: Autonomous Ransomware Protection (ARP, ARP/AI) state of each SAN
//     volume from Harvest, and ARP events from Harvest's EMS collector.
//   - Coverage gaps: what has no signal at all.
// The numbers and verdicts are SANset's own; nothing is asked of a model.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// Thresholds of the PowerMax signal.
const (
	ransomLearnDays   = 14   // days of history before a group is judged
	ransomRiseSignal  = 0.20 // unreducible share up by 20 points or more...
	ransomRiseWatch   = 0.10 // ...10 points: watch
	ransomMinGrowth   = 50e9 // ...and at least this much more unreducible data (bytes)
	ransomWatchGrowth = 20e9 //
	ransomDRRSignal   = 0.6  // DRR at or below 60% of normal (only when the shares are not reported)
	ransomDRRWatch    = 0.75 //
	ransomMinBaseDRR  = 1.5  // a group that never reduced much says nothing
)

type RansomSG struct {
	Array, SG, Source string
	Unreducible       float64 // bytes now
	Share, BaseShare  float64 // unreducible share of the data now and normally (0-1); -1 = not reported
	DRR, BaseDRR      float64 // x:1; 0 = not reported
	Days              float64 // days of history; -1 = not known
	Status            string  // signal | watch | learning | normal
	Why               string
}

type RansomVol struct {
	Cluster, SVM, Volume string
	State                string // protected | learning | paused | off | unknown
	Raw                  string // the state as Harvest reports it
}

type RansomEvent struct {
	Cluster, Node, Message, Volume, Severity string
	At                                       time.Time
	Signal                                   bool // an attack was suspected
}

type RansomGap struct {
	What, Detail string
	Count        int
	// Link opens the list of what the gap counts, when SANset has one.
	Link string `json:",omitempty"`
	// Arrays the gap names (PowerMax serials), for links to each array.
	Arrays []string `json:",omitempty"`
}

type ransomSet struct {
	Groups      []RansomSG
	Signals     int
	Watch       int
	Learning    int
	Normal      int
	ONTAP       []RansomVol
	ONTAPCounts map[string]int
	Events      []RansomEvent
	Gaps        []RansomGap
	Thresholds  map[string]float64
	Errors      []string
	At          time.Time
}

func (s *Server) ransomRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ransomware", s.ransomware)
}

func (s *Server) ransomware(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	set, err := s.ransomSignals(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := *set
	if r.URL.Query().Get("all") != "1" { // the normal groups only as a count
		out.Groups = make([]RansomSG, 0, len(set.Groups))
		for _, g := range set.Groups {
			if g.Status != "normal" {
				out.Groups = append(out.Groups, g)
			}
		}
	}
	writeJSON(w, out)
}

func (s *Server) ransomSignals(ctx context.Context) (*ransomSet, error) {
	if s.Metrics == nil {
		return nil, errors.New("metrics store not configured")
	}
	return s.ransomCache.getTTL("", 5*time.Minute, func() (*ransomSet, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		return s.loadRansom(ctx)
	})
}

// ransomQueries are the PromQL (MetricsQL) asked; the demo answers the same.
var ransomQueries = map[string]string{
	"uNow":  "last_over_time(sanset_powermax_sg_unreducible_bytes[3h])",
	"rNow":  "last_over_time(sanset_powermax_sg_reducible_bytes[3h])",
	"dNow":  "last_over_time(sanset_powermax_sg_drr[3h])",
	"uBase": "quantile_over_time(0.5, sanset_powermax_sg_unreducible_bytes[13d] offset 1d)",
	"rBase": "quantile_over_time(0.5, sanset_powermax_sg_reducible_bytes[13d] offset 1d)",
	"dBase": "quantile_over_time(0.5, sanset_powermax_sg_drr[13d] offset 1d)",
	// When each group's history starts (VictoriaMetrics' tfirst_over_time).
	"first":  "min by (array, sg) (tfirst_over_time(sanset_powermax_sg_unreducible_bytes[15d]))",
	"firstD": "min by (array, sg) (tfirst_over_time(sanset_powermax_sg_drr[15d]))",
	// ONTAP: SAN volumes (they hold LUNs), their ARP state, ARP events.
	"san":  "count by (cluster, svm, volume) (last_over_time(lun_labels[3h]))",
	"arp":  "max by (cluster, svm, volume, antiRansomwareState, anti_ransomware_state, arw_status, arwStatus) (last_over_time(volume_labels[3h]))",
	"ems":  `max by (cluster, svm, vserver, node, message, volume, severity) (last_over_time(ems_events{message=~"arw\\..*|callhome\\.arw\\..*"}[7d]))`,
	"emsT": `max by (cluster, svm, vserver, node, message, volume) (tlast_over_time(ems_events{message=~"arw\\..*|callhome\\.arw\\..*"}[7d]))`,
}

type qres struct {
	vals   map[string]float64
	labels map[string]map[string]string
	err    error
}

func (s *Server) loadRansom(ctx context.Context) (*ransomSet, error) {
	now := time.Now()
	sgKey := func(l map[string]string) string { return l["array"] + "/" + l["sg"] }
	volKey := func(l map[string]string) string { return l["cluster"] + "/" + l["svm"] + "/" + l["volume"] }
	keys := map[string]func(map[string]string) string{
		"san": volKey, "arp": volKey,
		"ems": func(l map[string]string) string {
			return l["cluster"] + "|" + l["svm"] + l["vserver"] + "|" + l["node"] + "|" + l["message"] + "|" + l["volume"]
		},
		"emsT": func(l map[string]string) string {
			return l["cluster"] + "|" + l["svm"] + l["vserver"] + "|" + l["node"] + "|" + l["message"] + "|" + l["volume"]
		},
	}
	res := map[string]*qres{}
	var fns []func()
	for name, q := range ransomQueries {
		r := &qres{vals: map[string]float64{}, labels: map[string]map[string]string{}}
		res[name] = r
		key := keys[name]
		if key == nil {
			key = sgKey
		}
		fns = append(fns, func() {
			ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
			if err != nil {
				r.err = err
				return
			}
			for _, x := range ser {
				if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) {
					k := key(x.Labels)
					r.vals[k] = x.Points[n-1][1]
					r.labels[k] = x.Labels
				}
			}
		})
	}
	parallel(fns...)
	out := &ransomSet{Groups: []RansomSG{}, ONTAP: []RansomVol{}, ONTAPCounts: map[string]int{}, Events: []RansomEvent{}, Gaps: []RansomGap{}, Errors: []string{}, At: now.UTC(),
		Thresholds: map[string]float64{"learn_days": ransomLearnDays, "rise_signal": ransomRiseSignal, "rise_watch": ransomRiseWatch,
			"min_growth_bytes": ransomMinGrowth, "drr_signal": ransomDRRSignal, "drr_watch": ransomDRRWatch}}
	for _, name := range []string{"uNow", "dNow", "uBase", "first", "san", "arp"} {
		if res[name].err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s: %s", name, shortErr(res[name].err)))
		}
	}
	// PowerMax groups: every group with any reduction number.
	seen := map[string]bool{}
	for _, name := range []string{"uNow", "dNow"} {
		for k, l := range res[name].labels {
			if seen[k] {
				continue
			}
			seen[k] = true
			out.Groups = append(out.Groups, judgeSG(k, l, res, now))
		}
	}
	sort.Slice(out.Groups, func(i, j int) bool {
		a, b := out.Groups[i], out.Groups[j]
		if ra, rb := ransomRank(a.Status), ransomRank(b.Status); ra != rb {
			return ra < rb
		}
		if a.Share-a.BaseShare != b.Share-b.BaseShare {
			return a.Share-a.BaseShare > b.Share-b.BaseShare
		}
		return a.Array+a.SG < b.Array+b.SG
	})
	arraysWith := map[string]bool{}
	for _, g := range out.Groups {
		arraysWith[g.Array] = true
		switch g.Status {
		case "signal":
			out.Signals++
		case "watch":
			out.Watch++
		case "learning":
			out.Learning++
		default:
			out.Normal++
		}
	}
	// ONTAP: SAN volumes and their ARP state.
	stateLabel := false
	for k := range res["san"].vals {
		l := res["san"].labels[k]
		v := RansomVol{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], State: "unknown"}
		if al := res["arp"].labels[k]; al != nil {
			for _, n := range []string{"antiRansomwareState", "anti_ransomware_state", "arw_status", "arwStatus"} {
				if al[n] != "" {
					v.Raw, stateLabel = al[n], true
					break
				}
			}
			v.State = arpState(v.Raw)
		}
		out.ONTAPCounts[v.State]++
		out.ONTAP = append(out.ONTAP, v)
	}
	sort.Slice(out.ONTAP, func(i, j int) bool {
		a, b := out.ONTAP[i], out.ONTAP[j]
		if ra, rb := arpRank(a.State), arpRank(b.State); ra != rb {
			return ra < rb
		}
		return a.Cluster+a.SVM+a.Volume < b.Cluster+b.SVM+b.Volume
	})
	// ARP events (Harvest's EMS collector).
	for k, l := range res["ems"].labels {
		e := RansomEvent{Cluster: l["cluster"], Node: l["node"], Message: l["message"], Volume: l["volume"], Severity: l["severity"]}
		if t, ok := res["emsT"].vals[k]; ok && t > 0 {
			e.At = time.Unix(int64(t), 0).UTC()
		}
		e.Signal = strings.Contains(e.Message, "activity.seen") || strings.Contains(e.Message, "attack") || strings.Contains(e.Message, "snapshot.created")
		out.Events = append(out.Events, e)
	}
	sort.Slice(out.Events, func(i, j int) bool {
		if out.Events[i].Signal != out.Events[j].Signal {
			return out.Events[i].Signal
		}
		return out.Events[i].At.After(out.Events[j].At)
	})
	// Coverage gaps.
	if t, err := s.Snaps.Get(); err == nil {
		if so, err := t.SourceObjects(ctx); err == nil {
			var miss []string
			for a := range so.Arrays {
				if !arraysWith[a] {
					miss = append(miss, a)
				}
			}
			sort.Strings(miss)
			if len(miss) > 0 {
				out.Gaps = append(out.Gaps, RansomGap{What: "PowerMax arrays with no data reduction numbers", Count: len(miss), Arrays: miss,
					Detail: "Unisphere did not return reducible/unreducible data per storage group. Check the field names with sanset probe."})
			}
			if n := len(so.PowerFlex); n > 0 {
				out.Gaps = append(out.Gaps, RansomGap{What: "PowerFlex systems", Count: n, Detail: "PowerFlex reports no reducible data per volume: no signal."})
			}
		}
	}
	if len(out.ONTAP) > 0 && !stateLabel {
		out.Gaps = append(out.Gaps, RansomGap{What: "ONTAP SAN volumes with no ARP state", Count: len(out.ONTAP),
			Detail: "Harvest's volume_labels has no antiRansomwareState label: add anti_ransomware.state to Harvest's volume template."})
	} else if n := out.ONTAPCounts["off"] + out.ONTAPCounts["unknown"]; n > 0 {
		out.Gaps = append(out.Gaps, RansomGap{What: "ONTAP SAN volumes without ARP", Count: n, Link: "/ransomware?arp=off#ontap",
			Detail: "ARP is off on these SAN volumes. ARP/AI covers SAN volumes from ONTAP 9.17.1 (licence needed)."})
	}
	if res["ems"].err == nil && len(res["ems"].vals) == 0 && len(out.ONTAP) > 0 {
		out.Gaps = append(out.Gaps, RansomGap{What: "No ARP events from Harvest", Detail: "Either no event in 7 days, or Harvest's EMS collector is off (ems_events)."})
	}
	return out, nil
}

// judgeSG decides one group's status from now vs its normal.
func judgeSG(k string, l map[string]string, res map[string]*qres, now time.Time) RansomSG {
	g := RansomSG{Array: l["array"], SG: l["sg"], Source: l["instance"], Share: -1, BaseShare: -1, Days: -1, Status: "normal"}
	u, okU := res["uNow"].vals[k]
	r, okR := res["rNow"].vals[k]
	ub, okUB := res["uBase"].vals[k]
	rb, okRB := res["rBase"].vals[k]
	g.Unreducible = u
	if okU && okR && u+r > 0 {
		g.Share = u / (u + r)
	}
	if okUB && okRB && ub+rb > 0 {
		g.BaseShare = ub / (ub + rb)
	}
	g.DRR, g.BaseDRR = res["dNow"].vals[k], res["dBase"].vals[k]
	first, ok := res["first"].vals[k]
	if !ok {
		first, ok = res["firstD"].vals[k]
	}
	if ok && first > 0 {
		g.Days = now.Sub(time.Unix(int64(first), 0)).Hours() / 24
	}
	verdict, why := "normal", ""
	switch {
	case g.Share >= 0 && g.BaseShare >= 0:
		rise, growth := g.Share-g.BaseShare, u-ub
		switch {
		case rise >= ransomRiseSignal && g.Share >= 1.5*g.BaseShare && growth >= ransomMinGrowth:
			verdict = "signal"
		case rise >= ransomRiseWatch && growth >= ransomWatchGrowth:
			verdict = "watch"
		}
		if verdict != "normal" {
			why = fmt.Sprintf("unreducible %.0f%% of the data, normally %.0f%% (+%s)", 100*g.Share, 100*g.BaseShare, sizeGiB(growth))
		}
	case g.DRR > 0 && g.BaseDRR >= ransomMinBaseDRR:
		switch {
		case g.DRR <= ransomDRRSignal*g.BaseDRR:
			verdict = "signal"
		case g.DRR <= ransomDRRWatch*g.BaseDRR:
			verdict = "watch"
		}
		if verdict != "normal" {
			why = fmt.Sprintf("data reduction %.1f:1, normally %.1f:1", g.DRR, g.BaseDRR)
		}
	}
	if g.Days >= 0 && g.Days < ransomLearnDays {
		g.Status = "learning"
		g.Why = fmt.Sprintf("learning: %.0f of %d days", math.Floor(g.Days), ransomLearnDays)
		if verdict != "normal" {
			g.Why += "; would flag: " + why
		}
		return g
	}
	g.Status, g.Why = verdict, why
	return g
}

func sizeGiB(b float64) string {
	if math.Abs(b) >= 1<<40 {
		return fmt.Sprintf("%.1f TB", b/(1<<40))
	}
	return fmt.Sprintf("%.0f GB", b/(1<<30))
}

func ransomRank(s string) int {
	return map[string]int{"signal": 0, "watch": 1, "learning": 2, "normal": 3}[s]
}

func arpRank(s string) int {
	return map[string]int{"off": 0, "unknown": 1, "paused": 2, "learning": 3, "protected": 4}[s]
}

// arpState maps ONTAP's anti_ransomware.state (enabled, disabled,
// dry_run, paused, enable_paused, dry_run_paused, disable_in_progress...)
// and ARP/AI's evaluation states onto five words.
func arpState(raw string) string {
	s := strings.ToLower(raw)
	switch {
	case s == "":
		return "unknown"
	case strings.Contains(s, "pause"):
		return "paused"
	case strings.Contains(s, "dry") || strings.Contains(s, "learn") || strings.Contains(s, "evaluat"):
		return "learning"
	case strings.Contains(s, "disabl") || s == "off" || s == "false":
		return "off"
	case strings.Contains(s, "enabl") || strings.Contains(s, "active") || s == "on" || s == "true":
		return "protected"
	}
	return "unknown"
}

// ransomProblems: signals for Home (critical).
func (s *Server) ransomProblems(ctx context.Context) []Problem {
	if s.Metrics == nil {
		return nil
	}
	set, err := s.ransomSignals(ctx)
	if err != nil {
		return nil
	}
	var out []Problem
	if set.Signals > 0 {
		p := Problem{Rule: "ransomware", Category: catProt, Link: "/ransomware", Count: set.Signals}
		for _, g := range set.Groups {
			if g.Status == "signal" {
				if p.Detail == "" {
					p.Detail = g.Array + " " + g.SG + ": " + g.Why
				}
				if len(p.Objects) < problemObjectsMax {
					p.Objects = append(p.Objects, g.Array+" "+g.SG)
				}
			}
		}
		if set.Signals == 1 {
			p.Title = "Ransomware signal: " + p.Objects[0] + " stopped reducing (encrypted writes?)"
		} else {
			p.Title = fmt.Sprintf("Ransomware signal: %d storage groups stopped reducing (encrypted writes?)", set.Signals)
		}
		out = append(out, p)
	}
	var ev []RansomEvent
	for _, e := range set.Events {
		if e.Signal {
			ev = append(ev, e)
		}
	}
	if len(ev) > 0 {
		p := Problem{Rule: "ransomware_arp", Category: catProt, Link: "/ransomware", Count: len(ev),
			Title: fmt.Sprintf("ONTAP ARP suspects an attack on %d volume(s)", len(ev)), Detail: ev[0].Cluster + " " + ev[0].Volume + ": " + ev[0].Message}
		for _, e := range ev {
			if len(p.Objects) < problemObjectsMax {
				p.Objects = append(p.Objects, e.Cluster+" "+e.Volume)
			}
		}
		out = append(out, p)
	}
	return out
}

// securityBrief adds ransomware signals (open now) and critical advisories
// that are new in the window (a pack loaded, or a draft confirmed) to the brief.
func (s *Server) securityBrief(ctx context.Context, b *Brief, from time.Time) {
	for _, p := range s.ransomProblems(ctx) {
		// After the open root causes (slow storage keeps the lead), before what was fixed.
		i := 0
		for i < len(b.Broke) && b.Broke[i].Open {
			i++
		}
		b.Broke = slices.Insert(b.Broke, i, BriefItem{Text: p.Title, Level: "crit", Link: p.Link, Open: true})
		b.BrokeN++
	}
	v, st, err := s.advisoryView(ctx)
	if err != nil || v.Pack == nil {
		return
	}
	newPack := st.LoadedAt.After(from)
	for _, m := range v.Matches {
		if m.Rule.Severity != "critical" || m.Affected == 0 {
			continue
		}
		fresh := newPack
		if d := st.Drafts[strings.TrimPrefix(m.Rule.Source, "draft:")]; d != nil && d.At.After(from) {
			fresh = true
		}
		if fresh {
			b.Todo = append(b.Todo, BriefItem{Text: "New critical advisory: " + m.Line(), Level: "crit", Link: "/advisories"})
		}
	}
}

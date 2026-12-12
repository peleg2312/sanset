package api

// PowerMax array alerts (Unisphere /system/alert, sources/unisphere/alerts.go)
// and PowerFlex MDM cluster, SDS maintenance and disk errors, for the health
// scores (components), Home's problems, incidents, the Events page and the
// array page. Alerts come from VictoriaMetrics (one cached query); the
// PowerFlex states from the topology. Unread is "not read", never "no alert"
// (docs/powermax-alerts.md).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// SrcArrayAlert: incident signals from PowerMax array alerts.
const SrcArrayAlert = "arrayalert"

// dellCaches are the Dell answers' caches (one field in Server).
type dellCaches struct {
	alerts cache[*pmaxAlertSet]
	slo    cache[*sloResp]
	comp   cache[*sloCompliance]
	cap    cache[*dellCapResp]
}

func init() {
	ruleTitle["pmax_alert"] = "Critical array alerts"
	ruleTitle["pflex_mdm"] = "PowerFlex MDM cluster not normal"
}

// PmaxAlert is one open Unisphere alert.
type PmaxAlert struct {
	ID, Instance, Array, Severity, State, Type, Object, ObjectType, Text string
	Created                                                              *time.Time `json:",omitempty"`
	Level                                                                string     // crit | warn | info
}

type pmaxAlertSet struct {
	Alerts []PmaxAlert       // worst and newest first
	Read   map[string]bool   // Unisphere source -> its alert list answered
	Open   map[string]int    // Unisphere source -> open alerts at the last hourly count
	at     time.Time
}

// alertLevel maps a Unisphere severity to SANset's.
func alertLevel(sev string) string {
	switch strings.ToLower(sev) {
	case "fatal", "critical":
		return "crit"
	case "major", "warning":
		return "warn"
	case "minor":
		return "info"
	}
	return ""
}

func (s *Server) pmaxAlerts() (*pmaxAlertSet, error) {
	if s.Metrics == nil {
		return nil, errNoMetrics
	}
	return s.dell.alerts.get("all", func() (*pmaxAlertSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		now := time.Now()
		out := &pmaxAlertSet{Read: map[string]bool{}, Open: map[string]int{}, at: now}
		read, err := s.Metrics.QueryRange(ctx, "max by (instance) (last_over_time("+unisphere.AlertsReadMetric+"[15m]))", now, now, time.Minute)
		if err != nil {
			return nil, err
		}
		for _, x := range read {
			if len(x.Points) > 0 && x.Points[len(x.Points)-1][1] > 0 {
				out.Read[x.Labels["instance"]] = true
			}
		}
		if open, err := s.Metrics.QueryRange(ctx, "max by (instance) (last_over_time("+unisphere.AlertsOpenMetric+"[2h]))", now, now, time.Minute); err == nil {
			for _, x := range open {
				if len(x.Points) > 0 {
					out.Open[x.Labels["instance"]] = int(x.Points[len(x.Points)-1][1])
				}
			}
		}
		ser, err := s.Metrics.QueryRange(ctx, "last_over_time("+unisphere.AlertMetric+"[15m])", now, now, time.Minute)
		if err != nil {
			return nil, err
		}
		for _, x := range ser {
			if len(x.Points) == 0 {
				continue
			}
			l := x.Labels
			a := PmaxAlert{ID: l["id"], Instance: l["instance"], Array: l["array"], Severity: l["severity"], State: l["state"], Type: l["type"],
				Object: l["object"], ObjectType: l["object_type"], Text: l["text"], Level: alertLevel(l["severity"])}
			if v := x.Points[len(x.Points)-1][1]; v > 0 {
				t := time.Unix(int64(v), 0).UTC()
				a.Created = &t
			}
			out.Alerts = append(out.Alerts, a)
		}
		sort.SliceStable(out.Alerts, func(i, j int) bool {
			a, b := out.Alerts[i], out.Alerts[j]
			if ra, rb := unisphere.AlertSevRank(a.Severity), unisphere.AlertSevRank(b.Severity); ra != rb {
				return ra < rb
			}
			if (a.Created == nil) != (b.Created == nil) {
				return a.Created != nil
			}
			if a.Created != nil && !a.Created.Equal(*b.Created) {
				return a.Created.After(*b.Created)
			}
			return a.Array+a.ID < b.Array+b.ID
		})
		return out, nil
	})
}

// pmaxAlertsResp answers /api/powermax/alerts and the Events page's block.
type pmaxAlertsResp struct {
	Items []PmaxAlert
	Total int
	// Read: the alert list of the array's (or every) Unisphere answered.
	// Unread names the Unisphere servers whose alerts are not read.
	Read   bool
	Unread []string `json:",omitempty"`
	Open   *int     `json:",omitempty"` // open alerts at the last hourly count (may include ones without detail yet)
	Note   string   `json:",omitempty"`
}

// alertsFor filters the set to one array ("" all) and severity levels.
func alertsFor(set *pmaxAlertSet, sources map[string]string, array string, levels map[string]bool, limit int) *pmaxAlertsResp {
	out := &pmaxAlertsResp{Items: []PmaxAlert{}}
	if set == nil {
		out.Note = "Array alerts not read: no metrics store."
		return out
	}
	want := map[string]bool{} // Unisphere sources concerned
	if array != "" {
		if src := sources[array]; src != "" {
			want[src] = true
		}
	} else {
		for _, src := range sources {
			want[src] = true
		}
		for src := range set.Read {
			want[src] = true
		}
	}
	open, anyOpen := 0, false
	for src := range want {
		if set.Read[src] {
			out.Read = true
			if n, ok := set.Open[src]; ok && array == "" {
				open, anyOpen = open+n, true
			}
		} else {
			out.Unread = append(out.Unread, src)
		}
	}
	sort.Strings(out.Unread)
	if anyOpen {
		out.Open = &open
	}
	for _, a := range set.Alerts {
		if array != "" && a.Array != array || len(levels) > 0 && !levels[a.Level] {
			continue
		}
		out.Total++
		if len(out.Items) < limit {
			out.Items = append(out.Items, a)
		}
	}
	switch {
	case !out.Read && array != "" && len(want) == 0:
		out.Note = "Array alerts not read: SANset does not know which Unisphere serves this array yet."
	case !out.Read:
		out.Note = "Array alerts not read: this Unisphere's alert list did not answer (older release, or the account has no access). Not the same as no alert."
	case len(out.Unread) > 0:
		out.Note = "Alerts not read from " + strings.Join(out.Unread, ", ") + ": their arrays are left out."
	}
	return out
}

func (s *Server) unisphereOf(ctx context.Context) map[string]string {
	if s.Snaps == nil {
		return nil
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil
	}
	defer ref.Release()
	so, err := ref.Snap.SourceObjects(ctx)
	if err != nil {
		return nil
	}
	return so.Arrays
}

// pmaxAlertsAPI answers GET /api/powermax/alerts?array=&level=crit,warn&limit=.
func (s *Server) pmaxAlertsAPI(w http.ResponseWriter, r *http.Request) {
	set, err := s.pmaxAlerts()
	if err != nil && !errors.Is(err, errNoMetrics) {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	levels := map[string]bool{}
	for _, l := range strings.Split(r.URL.Query().Get("level"), ",") {
		if l = strings.TrimSpace(l); l != "" {
			levels[l] = true
		}
	}
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		fmt.Sscan(v, &limit)
		limit = min(max(limit, 1), 500)
	}
	writeJSON(w, alertsFor(set, s.unisphereOf(r.Context()), r.URL.Query().Get("array"), levels, limit))
}

// pmaxAlertSignals: crit and warn alerts as incident signals, on their array.
func (s *Server) pmaxAlertSignals(p *pathCache) []incidents.Signal {
	set, err := s.pmaxAlerts()
	if err != nil || set == nil {
		return nil
	}
	var out []incidents.Signal
	for _, a := range set.Alerts {
		if a.Array == "" || a.Level != "crit" && a.Level != "warn" {
			continue
		}
		subj := []string{"array:" + a.Array}
		if strings.EqualFold(a.ObjectType, "director") && a.Object != "" {
			subj = append([]string{"director:" + a.Array + "/" + strings.ToUpper(a.Object)}, subj...)
		}
		sig := incidents.Signal{Key: "pmaxalert:" + a.Array + "/" + a.ID, Severity: a.Level, Title: "PowerMax " + a.Array + ": " + cmp.Or(a.Text, a.Severity+" alert"),
			Detail: alertDetail(a), Link: "/arrays/" + url.PathEscape(a.Array), Element: subj[len(subj)-1], Subjects: subj, Start: set.at}
		if a.Created != nil {
			sig.Start = *a.Created
		}
		if p != nil {
			sig.Elements = p.elements(subj)
		}
		out = append(out, sig)
	}
	return out
}

func alertDetail(a PmaxAlert) string {
	var parts []string
	if a.Severity != "" {
		parts = append(parts, "Unisphere severity "+a.Severity)
	}
	if a.Object != "" {
		parts = append(parts, strings.TrimSpace(a.ObjectType+" "+a.Object))
	}
	if a.State != "" {
		parts = append(parts, "state "+a.State)
	}
	return strings.Join(parts, ", ")
}

// dellHealthIn is what the Dell health rules read. A nil part was not read.
type dellHealthIn struct {
	alerts *pmaxAlertSet
	pf     *topology.DellState
}

func (s *Server) loadDellHealth(ctx context.Context, t *topology.Snapshot) *dellHealthIn {
	in := &dellHealthIn{}
	if set, err := s.pmaxAlerts(); err == nil {
		in.alerts = set
	}
	if st, err := t.DellState(ctx, ""); err == nil && st.Read {
		in.pf = st
	}
	return in
}

// dellDeductions: PowerMax alerts and PowerFlex MDM, SDS maintenance and disk
// errors, as components issues.
func dellDeductions(in healthInputs, add func(kind, name string, d HealthDeduction)) {
	d := in.dell
	if d == nil {
		return
	}
	if d.alerts != nil {
		type grp struct {
			n     int
			first PmaxAlert
		}
		g := map[string]*grp{}
		var order []string
		for _, a := range d.alerts.Alerts {
			if a.Array == "" || a.Level == "" {
				continue
			}
			k := a.Array + "\x00" + a.Level
			if g[k] == nil {
				g[k] = &grp{first: a}
				order = append(order, k)
			}
			g[k].n++
		}
		word := map[string]string{"crit": "critical", "warn": "warning", "info": "minor"}
		for _, k := range order {
			x := g[k]
			title := nWord(x.n, word[x.first.Level]+" array alert")
			if x.n == 1 && x.first.Text != "" {
				title = "Alert: " + clipStr(x.first.Text, 80)
			}
			detail := cmp.Or(x.first.Text, x.first.Severity+" alert")
			if ad := alertDetail(x.first); ad != "" {
				detail += " (" + ad + ")"
			}
			add(hkPowerMax, x.first.Array, HealthDeduction{Category: catComp, Severity: x.first.Level, Rule: "pmax_alert", Title: title, Detail: detail,
				Link: "/arrays/" + url.PathEscape(x.first.Array)})
		}
	}
	if d.pf != nil {
		for _, m := range d.pf.MDM {
			link := "/arrays/" + url.PathEscape(m.System) + "?platform=powerflex&tab=frontend"
			switch {
			case powerflex.MDMStateBad(m.State):
				det := "MDM cluster " + m.State
				if m.GoodNodes != nil {
					det += fmt.Sprintf(", %d good nodes (%s)", *m.GoodNodes, cmp.Or(m.Mode, "mode not read"))
				}
				add(hkPowerFlex, m.System, HealthDeduction{Category: catComp, Severity: "crit", Rule: "pflex_mdm", Title: "MDM cluster " + m.State,
					Detail: det + ": one more MDM fault stops the system", Link: link})
			case strings.EqualFold(m.Mode, "OneNode"):
				add(hkPowerFlex, m.System, HealthDeduction{Category: catComp, Severity: "warn", Rule: "pflex_mdm_single", Title: "MDM cluster on one node",
					Detail: "No MDM redundancy: losing the one MDM stops the system", Link: link})
			}
		}
		maint := map[string][]string{}
		disks := map[string][]string{}
		var sys []string
		for _, x := range d.pf.SDS {
			if powerflex.SDSInMaintenance(x.Maintenance) {
				if maint[x.System] == nil && disks[x.System] == nil {
					sys = append(sys, x.System)
				}
				maint[x.System] = append(maint[x.System], x.Name+" ("+x.Maintenance+")")
			}
		}
		for _, x := range d.pf.Disks {
			if powerflex.DeviceErrorBad(x.ErrorState) {
				if maint[x.System] == nil && disks[x.System] == nil {
					sys = append(sys, x.System)
				}
				disks[x.System] = append(disks[x.System], x.SDS+" "+x.Name+" ("+x.ErrorState+")")
			}
		}
		for _, sy := range sys {
			link := "/arrays/" + url.PathEscape(sy) + "?platform=powerflex&tab=frontend"
			if l := maint[sy]; len(l) > 0 {
				add(hkPowerFlex, sy, HealthDeduction{Category: catComp, Severity: "warn", Rule: "pflex_sds_maint", Title: nWord(len(l), "SDS") + " in maintenance",
					Detail: strings.Join(l[:min(len(l), 4)], ", ") + ": its data has one copy until it is back; another SDS down in its domain loses data", Link: link})
			}
			if l := disks[sy]; len(l) > 0 {
				add(hkPowerFlex, sy, HealthDeduction{Category: catComp, Severity: "warn", Rule: "pflex_disk_error", Title: nWord(len(l), "disk") + " with errors",
					Detail: strings.Join(l[:min(len(l), 4)], ", "), Link: link})
			}
		}
	}
}

// dellNotRead marks a PowerMax array's or PowerFlex system's components
// "not read" when SANset reads nothing of its parts (no alert list, no MDM
// state) and found no issue there: never a quiet 100.
func dellNotRead(in healthInputs, o *HealthScore) {
	read := true
	switch o.Kind {
	case hkPowerMax:
		read = in.dell != nil && in.dell.alerts != nil && in.dell.alerts.Read[in.arrays[o.Name]]
	case hkPowerFlex:
		read = false
		if in.dell != nil && in.dell.pf != nil {
			for _, m := range in.dell.pf.MDM {
				if m.System == o.Name {
					read = true
				}
			}
		}
	default:
		return
	}
	if read {
		return
	}
	for i := range o.Categories {
		if o.Categories[i].Name == catComp && o.Categories[i].Issues == 0 {
			o.Categories[i].NotRead = true
		}
	}
}

func clipStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n-1]) + "…"
}

// pflexStateAPI answers GET /api/powerflex/state?system=: the MDM cluster,
// SDSs (maintenance, version, fault set) and disks with an error state.
func (s *Server) pflexStateAPI(w http.ResponseWriter, r *http.Request) {
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	st, err := t.DellState(r.Context(), r.URL.Query().Get("system"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if st.MDM == nil {
		st.MDM = []topology.PFMDM{}
	}
	if st.SDS == nil {
		st.SDS = []topology.PFSDSState{}
	}
	if st.Disks == nil {
		st.Disks = []topology.PFDiskState{}
	}
	writeJSON(w, st)
}

package ontap

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/atomicfile"
	"github.com/peleg2312/sanset/internal/metrics"
)

// ONTAP EMS events, from Harvest's EMS collector (docs/ems.md). Harvest
// polls ONTAP's EMS log and exports one `ems_events` series per event with
// value 1; a bookend event (LUN.offline cleared by LUN.online) turns its
// series to 0 when the clearing event arrives. SANset reads only the
// storage events below, over a bounded window, from the same database it
// reads Harvest's other metrics from. It never talks to ONTAP.

// EMSFile is the saved events' name in the inventory dir.
const EMSFile = "ontap-ems.json"

// EMSKeep is how long saved events are kept; the read window is at most this.
const EMSKeep = 7 * 24 * time.Hour

// EMSMax caps the events one read or file holds (newest kept).
const EMSMax = 2000

// Event is one ONTAP EMS event.
type Event struct {
	Name     string    `json:"name"`     // EMS message name, e.g. LUN.offline
	Category string    `json:"category"` // lun, volume, space, aggregate, disk, port, ransomware, replication, nvme
	Severity string    `json:"severity,omitempty"`
	Cluster  string    `json:"cluster"`
	Node     string    `json:"node,omitempty"`
	SVM      string    `json:"svm,omitempty"`
	Volume   string    `json:"volume,omitempty"`
	LUN      string    `json:"lun,omitempty"` // LUN name or path
	Aggr     string    `json:"aggr,omitempty"`
	Port     string    `json:"port,omitempty"` // FC port or LIF
	At       time.Time `json:"at"`             // raised (first sample seen at 1)
	// Cleared is when the bookend event cleared it; zero while active or
	// when the event has no bookend.
	Cleared time.Time `json:"cleared,omitzero"`
	// Active: the series still read 1 at the end of the window.
	Active bool `json:"active,omitempty"`
	// Before: already raised when the window started (At is the window start).
	Before bool `json:"before,omitempty"`
	// NAAs are the ESXi device ids of the LUNs it touches (the LUN, or the
	// LUNs of the volume), from the ONTAP inventory. At most emsMaxNAAs.
	NAAs []string `json:"naas,omitempty"`
}

// Key identifies one occurrence (for merging reads).
func (e Event) Key() string {
	return strings.Join([]string{e.Name, e.Cluster, e.Node, e.SVM, e.Volume, e.LUN, e.Aggr, e.Port, e.At.UTC().Format(time.RFC3339)}, "\x00")
}

// Object names what the event is about, most specific first.
func (e Event) Object() string {
	switch {
	case e.LUN != "":
		if e.Volume != "" && !strings.HasPrefix(e.LUN, "/") {
			return e.Cluster + ":" + e.Volume + "/" + e.LUN
		}
		return e.Cluster + ":" + e.LUN
	case e.Volume != "":
		return e.Cluster + ":" + e.Volume
	case e.Aggr != "":
		return e.Cluster + ":" + e.Aggr
	case e.Port != "":
		return e.Cluster + ":" + strings.Trim(e.Node+"/"+e.Port, "/")
	case e.Node != "":
		return e.Cluster + ":" + e.Node
	}
	return e.Cluster
}

// Text is one plain line: what happened and where.
func (e Event) Text() string {
	what := categoryText[e.Category]
	if what == "" {
		what = "event"
	}
	s := fmt.Sprintf("%s (%s) on %s", e.Name, what, e.Object())
	if e.Severity != "" {
		s += ", " + e.Severity
	}
	switch {
	case !e.Cleared.IsZero():
		s += fmt.Sprintf(", cleared after %s", shortDur(e.Cleared.Sub(e.At)))
	case e.Active:
		s += ", still active"
	}
	return s
}

func shortDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f h", d.Hours())
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

var categoryText = map[string]string{
	"lun": "LUN state", "volume": "volume state", "space": "volume full", "aggregate": "aggregate",
	"disk": "disk", "port": "FC port or LIF", "ransomware": "ransomware protection",
	"replication": "SnapMirror", "nvme": "NVMe namespace",
	"ha": "node taken over, not an upgrade",
}

// emsCategories maps an EMS name prefix (lower case) to its category. The
// first match wins, so the longer prefixes come first. Names that match
// none are not storage events and are dropped.
var emsCategories = []struct{ prefix, cat string }{
	{"wafl.vol.full", "space"}, {"wafl.vol.autosize", "space"}, {"wafl.vol.nearly", "space"},
	{"monitor.volume.full", "space"}, {"monitor.volume.nearlyfull", "space"}, {"wafl.vvol.full", "space"},
	{"wafl.aggr.", "aggregate"}, {"monitor.aggr", "aggregate"}, {"aggr.", "aggregate"}, {"raid.disk", "disk"},
	{"raid.", "aggregate"}, {"wafl.vol.", "volume"}, {"wafl.vvol.", "volume"}, {"monitor.volume", "volume"},
	{"vol.", "volume"}, {"volume.", "volume"}, {"lun.", "lun"}, {"disk.", "disk"}, {"diskshelf.", "disk"},
	{"shelf.", "disk"}, {"callhome.dsk", "disk"}, {"callhome.arw", "ransomware"}, {"arw.", "ransomware"},
	{"callhome.fcp", "port"}, {"fcp.", "port"}, {"scsitarget.fct", "port"}, {"scsiblade.", "port"},
	{"vifmgr.", "port"}, {"lif.", "port"}, {"netif.", "port"}, {"snapmirror", "replication"},
	{"smc.snapmir", "replication"}, {"sms.", "replication"}, {"nvmf.", "nvme"}, {"nvme", "nvme"},
}

// Category is the storage category of an EMS name, or "" when SANset does not show it.
func Category(name string) string {
	n := strings.ToLower(name)
	for _, c := range emsCategories {
		if strings.HasPrefix(n, c.prefix) {
			return c.cat
		}
	}
	return ""
}

// emsSelector limits the read to storage events on the server side; the
// Go side (Category) has the final say.
const emsSelector = `ems_events{message=~"(?i)(lun|wafl|monitor|aggr|raid|disk|diskshelf|shelf|callhome|arw|fcp|scsitarget|scsiblade|vifmgr|lif|netif|snapmirror|smc|sms|nvmf|nvme|vol|volume)[._].*"}`

// EMSStep is the read resolution for a window: 5 minutes up to a day, then
// coarser so a 7-day read stays near 700 points per series.
func EMSStep(window time.Duration) time.Duration {
	if window <= 24*time.Hour {
		return 5 * time.Minute
	}
	return 15 * time.Minute
}

// EMSQuery is the PromQL for one read: any sample at 1 inside a step counts,
// so an event shorter than the step is not missed.
func EMSQuery(step time.Duration) string {
	return fmt.Sprintf("max_over_time(%s[%ds])", emsSelector, int(step.Seconds()))
}

// ReadEvents reads the storage EMS events raised or active in [from, to].
// The window is cut to EMSKeep. No series is not an error (EMS collector
// off, or a quiet estate).
func ReadEvents(ctx context.Context, q Querier, from, to time.Time) ([]Event, error) {
	if to.Sub(from) > EMSKeep {
		from = to.Add(-EMSKeep)
	}
	step := EMSStep(to.Sub(from))
	ss, err := q.QueryRange(ctx, EMSQuery(step), from, to, step)
	if err != nil {
		return nil, fmt.Errorf("harvest ems_events: %w", err)
	}
	return EventsFromSeries(ss, from, to, step), nil
}

// label returns the first non-empty label of keys. Harvest names the
// parameters per event in its ems.yaml; these are the usual names.
func label(l map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := l[k]; v != "" {
			return v
		}
	}
	return ""
}

// Label names SANset reads from an ems_events series (assumptions, docs/ems.md).
var (
	emsNameKeys   = []string{"message", "ems_name", "name"}
	emsSVMKeys    = []string{"svm", "vserver", "vserver_name", "svm_name"}
	emsVolumeKeys = []string{"volume", "volume_name", "vol", "vol_name"}
	emsLUNKeys    = []string{"lun", "lun_path", "path", "object_path"}
	emsAggrKeys   = []string{"aggr", "aggr_name", "aggregate"}
	emsPortKeys   = []string{"port", "lif", "lif_name", "adapter", "port_name"}
	emsNodeKeys   = []string{"node", "node_name"}
)

// EventsFromSeries turns ems_events series (values 1 raised, 0 cleared)
// into events, newest first, at most EMSMax. Pure, for tests.
func EventsFromSeries(ss []metrics.Series, from, to time.Time, step time.Duration) []Event {
	var out []Event
	for _, s := range ss {
		l := s.Labels
		name := label(l, emsNameKeys...)
		cat := Category(name)
		if cat == "" || l["cluster"] == "" {
			continue
		}
		base := Event{Name: name, Category: cat, Severity: strings.ToLower(l["severity"]), Cluster: l["cluster"],
			Node: label(l, emsNodeKeys...), SVM: label(l, emsSVMKeys...), Volume: label(l, emsVolumeKeys...),
			LUN: label(l, emsLUNKeys...), Aggr: label(l, emsAggrKeys...), Port: label(l, emsPortKeys...)}
		// A LUN path names its volume: /vol/<volume>/<lun>.
		if base.Volume == "" && strings.HasPrefix(base.LUN, "/vol/") {
			if p := strings.Split(base.LUN, "/"); len(p) >= 4 {
				base.Volume = p[2]
			}
		}
		pts := s.Points
		sort.Slice(pts, func(i, j int) bool { return pts[i][0] < pts[j][0] })
		var cur *Event
		prevT := math.Inf(-1)
		for i, p := range pts {
			t := time.Unix(int64(p[0]), 0).UTC()
			on := p[1] >= 0.5 && !math.IsNaN(p[1])
			// A hole of more than two steps ends an occurrence without a clear.
			if cur != nil && p[0]-prevT > 2*step.Seconds() {
				out = append(out, *cur)
				cur = nil
			}
			switch {
			case on && cur == nil:
				e := base
				e.At = t
				e.Before = i == 0 && t.Sub(from) < 2*step
				cur = &e
			case !on && cur != nil:
				cur.Cleared = t
				out = append(out, *cur)
				cur = nil
			}
			prevT = p[0]
		}
		if cur != nil {
			cur.Active = to.Sub(time.Unix(int64(prevT), 0)) <= 2*step
			out = append(out, *cur)
		}
	}
	out = dedupEvents(out)
	SortEvents(out)
	if len(out) > EMSMax {
		out = out[:EMSMax]
	}
	return out
}

// dedupEvents folds occurrences with one Key: two Harvest pollers for one
// cluster (or one poller scraped twice) export each event twice, with a
// different datacenter, poller or instance label. Active if either is;
// else the later clear.
func dedupEvents(es []Event) []Event {
	at := map[string]int{}
	out := es[:0]
	for _, e := range es {
		i, ok := at[e.Key()]
		if !ok {
			at[e.Key()] = len(out)
			out = append(out, e)
			continue
		}
		o := &out[i]
		switch {
		case o.Active:
		case e.Active:
			o.Active, o.Cleared = true, time.Time{}
		case e.Cleared.After(o.Cleared):
			o.Cleared = e.Cleared
		}
		if o.Severity == "" {
			o.Severity = e.Severity
		}
	}
	return out
}

// SortEvents orders newest first, then by object.
func SortEvents(es []Event) {
	sort.SliceStable(es, func(i, j int) bool {
		if !es[i].At.Equal(es[j].At) {
			return es[i].At.After(es[j].At)
		}
		return es[i].Key() < es[j].Key()
	})
}

// emsMaxNAAs bounds the devices one event lists (a volume with many LUNs).
const emsMaxNAAs = 50

// Resolve fills each event's NAAs from the inventory: the named LUN, or
// every LUN of the named volume. Names repeat across clusters, so the
// match is always within the event's cluster (and SVM when it has one).
func Resolve(es []Event, inv *Inventory) {
	if inv == nil {
		return
	}
	byVol := map[string][]LUN{}
	for _, l := range inv.LUNs {
		byVol[l.Cluster+"\x00"+l.Volume] = append(byVol[l.Cluster+"\x00"+l.Volume], l)
	}
	for i := range es {
		e := &es[i]
		if e.Volume == "" {
			continue
		}
		lunName := e.LUN
		if j := strings.LastIndex(lunName, "/"); j >= 0 {
			lunName = lunName[j+1:]
		}
		qtree := "" // /vol/<volume>/<qtree>/<lun>: two LUNs may share a name in two qtrees
		if p := strings.Split(strings.Trim(e.LUN, "/"), "/"); len(p) == 4 && p[0] == "vol" {
			qtree = p[2]
		}
		var naas []string
		for _, l := range byVol[e.Cluster+"\x00"+e.Volume] {
			if e.SVM != "" && l.SVM != "" && l.SVM != e.SVM {
				continue
			}
			if lunName != "" && l.Name != lunName {
				continue
			}
			if qtree != "" && l.Qtree != "" && l.Qtree != qtree {
				continue
			}
			if n := l.NAA(); n != "" {
				naas = append(naas, n)
			}
			if len(naas) >= emsMaxNAAs {
				break
			}
		}
		sort.Strings(naas)
		e.NAAs = naas
	}
}

// MergeEvents adds cur to prev: the same occurrence (Key) takes cur's state
// (cleared, active); events raised before now-EMSKeep are dropped. Newest
// first, at most EMSMax.
func MergeEvents(prev, cur []Event, now time.Time) []Event {
	byKey := map[string]int{}
	var out []Event
	cut := now.Add(-EMSKeep)
	for _, e := range prev {
		if e.At.Before(cut) {
			continue
		}
		byKey[e.Key()] = len(out)
		out = append(out, e)
	}
	for _, e := range cur {
		// An event read as "already raised at window start" has the window
		// start as its time: keep the older, true one.
		if e.Before {
			if i, ok := findSame(out, e); ok {
				o := &out[i]
				o.Cleared, o.Active = e.Cleared, e.Active
				if len(e.NAAs) > 0 {
					o.NAAs = e.NAAs
				}
				continue
			}
		}
		if i, ok := byKey[e.Key()]; ok {
			out[i] = e
			continue
		}
		byKey[e.Key()] = len(out)
		out = append(out, e)
	}
	SortEvents(out)
	if len(out) > EMSMax {
		out = out[:EMSMax]
	}
	return out
}

// findSame finds the newest saved occurrence of the same series that is
// not cleared yet.
func findSame(es []Event, e Event) (int, bool) {
	k := e
	k.At = time.Time{}
	want := k.Key()
	best, ok := 0, false
	for i, o := range es {
		o.At = time.Time{}
		if o.Key() == want && es[i].Cleared.IsZero() && (!ok || es[i].At.After(es[best].At)) {
			best, ok = i, true
		}
	}
	return best, ok
}

// EventsFile is the saved form.
type EventsFile struct {
	Collected time.Time `json:"collected"`
	Events    []Event   `json:"events"`
}

// SaveEvents writes dir/EMSFile atomically.
func SaveEvents(dir string, f *EventsFile) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, EMSFile)
	return atomicfile.WriteFile(p, b, 0o644)
}

// LoadEvents reads the saved events; nil, nil when there are none.
func LoadEvents(dir string) (*EventsFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, EMSFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f EventsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", EMSFile, err)
	}
	// Excluded NetApp clusters and SVMs (Settings > NetApp): their saved
	// events leave the change history and the event lists too.
	if metrics.NetAppExcludeSet() {
		f.Events = slices.DeleteFunc(f.Events, func(e Event) bool { return metrics.NetAppExcluded(e.Cluster, e.SVM) })
	}
	return &f, nil
}

// EventFilter selects events for a page or a tool.
type EventFilter struct {
	Cluster, SVM, Volume, LUN, Node, Category, Severity, Q string
	NAA                                                    string // touches this device
	ActiveOnly                                             bool
}

var sevRank = map[string]int{"emergency": 0, "alert": 1, "critical": 1, "error": 2, "warning": 3, "notice": 4, "informational": 5, "info": 5, "debug": 6}

// SevAtLeast says whether sev is at least min (emergency is the highest).
// An unknown severity passes.
func SevAtLeast(sev, min string) bool {
	r, ok := sevRank[strings.ToLower(sev)]
	m, ok2 := sevRank[strings.ToLower(min)]
	return !ok || !ok2 || r <= m
}

var reFold = regexp.MustCompile(`\s+`)

// Match says whether e passes f.
func (f EventFilter) Match(e Event) bool {
	eq := func(want, have string) bool { return want == "" || strings.EqualFold(want, have) }
	if !eq(f.Cluster, e.Cluster) || !eq(f.SVM, e.SVM) || !eq(f.Volume, e.Volume) || !eq(f.Node, e.Node) || !eq(f.Category, e.Category) {
		return false
	}
	if f.LUN != "" && !strings.EqualFold(f.LUN, e.LUN) && !strings.HasSuffix(strings.ToLower(e.LUN), "/"+strings.ToLower(f.LUN)) {
		return false
	}
	if f.Severity != "" && !SevAtLeast(e.Severity, f.Severity) {
		return false
	}
	if f.ActiveOnly && !e.Active {
		return false
	}
	if f.NAA != "" {
		hit := false
		for _, n := range e.NAAs {
			if strings.EqualFold(n, f.NAA) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if f.Q != "" {
		q := strings.ToLower(reFold.ReplaceAllString(strings.TrimSpace(f.Q), " "))
		if !strings.Contains(strings.ToLower(e.Text()+" "+e.SVM+" "+e.Node), q) {
			return false
		}
	}
	return true
}

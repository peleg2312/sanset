package api

// Replication health (docs/replication.md): PowerMax SRDF state and SRDF/A
// lag per storage group and RDF group (Unisphere, hourly state re-emitted
// every cycle, lag from the RDFA category every 5 minutes), NetApp SnapMirror
// health and lag (Harvest's SnapMirror object), and snapshot sprawl (PowerMax
// SnapVX snapshots per storage group, ONTAP snapshots per volume). Problems
// first.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// Limits. SRDF/A normally keeps the remote copy 2 cycles (about 30-60 s)
// behind; SnapMirror is late when it lags more than twice its schedule.
// PowerMax allows 256 snapshots per device, ONTAP 1023 per volume.
const (
	srdfLagWarn     = 120.0 // seconds
	srdfLagCrit     = 600.0
	smNoSchedule    = 48 * 3600.0 // limit for relationships without a known schedule
	snapCountWarn   = 200
	pmaxSnapCrit    = 240
	ontapSnapCrit   = 900
	snapNoReserve   = 0.30 // snapshots over this share of a volume without a reserve
	replStateWindow = "2h" // state is re-emitted every 5 minutes; hourly reads
)

// ReplItem is one replicated object (or a snapshot problem) with its verdict.
type ReplItem struct {
	Kind     string // srdf | snapmirror | snapshots
	Platform string // PowerMax | NetApp
	Severity string // crit | warn | ok
	Problem  string // short verdict for the tag
	Text     string // one line for people
	System   string // array or cluster
	Object   string // storage group, or destination svm:volume
	Source   string // NetApp: source svm:volume ("svm:" for SVM DR: every volume of the SVM)
	Remote   string // PowerMax: remote array
	Group    string // PowerMax: RDF group number and label
	Role     string `json:",omitempty"` // PowerMax: R1, R2 or R1+R2 of this array's side (Unisphere volumeRdfTypes); "" when not given
	Mode     string
	State    string
	Schedule string
	LagSec   *float64
	LimitSec float64 `json:",omitempty"`
	// LastTransfer is the end of the last SnapMirror transfer (unix seconds).
	LastTransfer  *float64
	TransferBytes *float64
	Tracks        *float64 // SRDF invalid (owed) tracks
	Snapshots     *float64
	SnapPct       *float64 // snapshot space, % of the reserve (or of the volume without one)
	// SourceCluster is the NetApp source's cluster (Harvest's source_cluster
	// label, from ONTAP's relationships API); "" when Harvest does not give it.
	SourceCluster string `json:",omitempty"`

	// Href: the object's own page (storage group, NetApp volume), set only
	// when the topology holds it: a DR cluster known from Harvest alone has
	// no volume page, and a link there would be "not found".
	Href string `json:",omitempty"`
}

// ReplCount is how many objects of one kind there are and how many are in trouble.
type ReplCount struct{ Total, Crit, Warn int }

type replSet struct {
	Items                       []ReplItem
	SRDF, SnapMirror, Snapshots ReplCount
	Errors                      []string
	// For the delete checks (deleteguard.go): SnapVX snapshots of every
	// storage group (array/sg), and which reads worked.
	pmSnaps                    map[string]float64
	naSnaps                    map[string]float64 // ONTAP snapshots per volume (cluster/svm/volume)
	naSize                     map[string]float64 // ONTAP volume size, bytes (cluster/svm/volume), for protection.go
	srdfRead, smRead, snapRead bool
	// pmUnread are the arrays whose collector says their SRDF and SnapVX
	// state was not read (sanset_powermax_replication_read 0).
	pmUnread map[string]bool
	// pmUnreadSG are array/sg keys whose own read failed while the array's did not.
	pmUnreadSG map[string]bool
}

type replResp struct {
	Items                       []ReplItem
	Total                       int
	SRDF, SnapMirror, Snapshots ReplCount
	SRDFLagWarn, SRDFLagCrit    float64
	SnapWarn                    int
	Errors                      []string
	At                          time.Time
	// Systems: rows per array or cluster that match every filter but array (the page's Array list).
	Systems map[string]int
}

// replication answers /api/replication?show=problems|all&kind=&q=&offset=&limit=.
func (s *Server) replication(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	all, err := s.replCache.get("", func() (*replSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadReplication(ctx)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	q := r.URL.Query()
	p := page(r)
	out := &replResp{SRDF: all.SRDF, SnapMirror: all.SnapMirror, Snapshots: all.Snapshots,
		SRDFLagWarn: srdfLagWarn, SRDFLagCrit: srdfLagCrit, SnapWarn: snapCountWarn, Errors: all.Errors, At: time.Now().UTC()}
	rows, systems := filterRepl(all.Items, q.Get("show"), q.Get("kind"), q.Get("q"), q.Get("array"), q.Get("sort"))
	out.Total, out.Systems = len(rows), systems
	out.Items = rows[min(p.Offset, len(rows)):min(p.Offset+p.Limit, len(rows))]
	out.Items = s.replHrefs(r.Context(), out.Items)
	writeJSON(w, out)
}

// replData is what the rules read, by series.
type replData struct {
	srdf, groups, smLabels                 []map[string]string
	tracks, lag, snaps                     map[string]float64 // array/sg/rdfg, array/rdfg, array/sg
	repRead                                map[string]float64 // array -> 1 read, 0 not read
	sgUnread                               map[string]float64 // array/sg -> 1 when that group's replication read failed
	smLag, smEnd, smSize                   map[string]float64 // cluster/relationship
	volCount, volSnap, volReserve, volSize map[string]float64 // cluster/svm/volume
}

func (s *Server) loadReplication(ctx context.Context) (*replSet, error) {
	var (
		d    replData
		mu   sync.Mutex
		errs []string
	)
	lo := func(m string) string { return "last_over_time(" + m + "[" + replStateWindow + "])" }
	fail := func(what string, err error) {
		mu.Lock()
		errs = append(errs, what+": "+err.Error())
		mu.Unlock()
	}
	labels := func(dst *[]map[string]string, what, q string) func() {
		return func() {
			now := time.Now()
			ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
			if err != nil {
				fail(what, err)
				return
			}
			for _, x := range ser {
				if len(x.Points) > 0 {
					*dst = append(*dst, x.Labels)
				}
			}
		}
	}
	num := func(dst *map[string]float64, what, q string, key func(map[string]string) string) func() {
		return func() {
			m, err := s.instant(ctx, q, key)
			if err != nil {
				fail(what, err)
				m = map[string]float64{}
			}
			*dst = m
		}
	}
	sgKey := func(l map[string]string) string { return l["array"] + "/" + l["sg"] + "/" + l["rdf_group"] }
	grpKey := func(l map[string]string) string { return l["array"] + "/" + l["rdf_group"] }
	snapKey := func(l map[string]string) string { return l["array"] + "/" + l["sg"] }
	smKey := func(l map[string]string) string { return l["cluster"] + "/" + l["relationship_id"] }
	volKey := func(l map[string]string) string { return l["cluster"] + "/" + l["svm"] + "/" + l["volume"] }
	byVol := "max by (cluster, svm, volume) (" + lo("%s") + ")"
	bySM := "max by (cluster, relationship_id) (" + lo("%s") + ")"
	parallel(
		labels(&d.srdf, "SRDF state", "max by (array, sg, rdf_group, remote_array, mode, state, states, rdf_type) ("+lo("sanset_powermax_srdf_state")+")"),
		num(&d.sgUnread, "PowerMax unread storage groups", "max by (array, sg) ("+lo("sanset_powermax_sg_replication_unread")+")", snapKey),
		labels(&d.groups, "RDF groups", "max by (array, rdf_group, label, remote_array, mode) ("+lo("sanset_powermax_rdf_group_devices")+")"),
		num(&d.tracks, "SRDF tracks", "max by (array, sg, rdf_group) ("+lo("sanset_powermax_srdf_invalid_tracks")+")", sgKey),
		num(&d.lag, "SRDF/A lag", "max by (array, rdf_group) (last_over_time(sanset_powermax_srdf_lag_seconds[15m]))", grpKey),
		num(&d.snaps, "PowerMax snapshots", "max by (array, sg) ("+lo("sanset_powermax_sg_snapshots")+")", snapKey),
		num(&d.repRead, "PowerMax replication read", "min by (array) (last_over_time(sanset_powermax_replication_read[15m]))", func(l map[string]string) string { return l["array"] }),
		labels(&d.smLabels, "SnapMirror", "max by (cluster, relationship_id, source_cluster, source_vserver, source_volume, destination_vserver, destination_volume, "+
			"schedule, policy_type, healthy, unhealthy_reason, relationship_status) ("+lo("snapmirror_labels")+")"),
		num(&d.smLag, "SnapMirror lag", fmt.Sprintf(bySM, "snapmirror_lag_time"), smKey),
		num(&d.smEnd, "SnapMirror last transfer", fmt.Sprintf(bySM, "snapmirror_last_transfer_end_timestamp"), smKey),
		num(&d.smSize, "SnapMirror transfer size", fmt.Sprintf(bySM, "snapmirror_last_transfer_size"), smKey),
		num(&d.volCount, "volume snapshot count", fmt.Sprintf(byVol, "volume_snapshot_count"), volKey),
		num(&d.volSnap, "volume snapshot space", fmt.Sprintf(byVol, "volume_snapshots_size_used"), volKey),
		num(&d.volReserve, "volume snapshot reserve", fmt.Sprintf(byVol, "volume_snapshot_reserve_percent"), volKey),
		num(&d.volSize, "volume size", fmt.Sprintf(byVol, "volume_size"), volKey),
	)
	if len(errs) == 15 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	out := classifyReplication(d, time.Now())
	sort.Strings(errs)
	out.Errors = errs
	out.srdfRead, out.smRead, out.snapRead = true, true, true
	for _, e := range errs {
		switch {
		case strings.HasPrefix(e, "SRDF state:"):
			out.srdfRead = false
		case strings.HasPrefix(e, "SnapMirror:"):
			out.smRead = false
		case strings.HasPrefix(e, "PowerMax snapshots:"):
			out.snapRead = false
		}
	}
	return out, nil
}

func fp(v float64) *float64 { return &v }

// classifyReplication applies the rules. Pure, for tests.
func classifyReplication(d replData, now time.Time) *replSet {
	out := &replSet{Items: []ReplItem{}, pmSnaps: d.snaps, naSnaps: d.volCount, naSize: d.volSize}
	for a, v := range d.repRead {
		if v < 1 {
			if out.pmUnread == nil {
				out.pmUnread = map[string]bool{}
			}
			out.pmUnread[a] = true
		}
	}
	for k, v := range d.sgUnread {
		if v >= 1 {
			if out.pmUnreadSG == nil {
				out.pmUnreadSG = map[string]bool{}
			}
			out.pmUnreadSG[k] = true
		}
	}
	add := func(c *ReplCount, it ReplItem) {
		c.Total++
		switch it.Severity {
		case "crit":
			c.Crit++
		case "warn":
			c.Warn++
		}
		out.Items = append(out.Items, it)
	}

	// PowerMax SRDF: one row per storage group and RDF group.
	label := map[string]string{}
	for _, g := range d.groups {
		label[g["array"]+"/"+g["rdf_group"]] = g["label"]
	}
	for _, l := range d.srdf {
		a, n := l["array"], l["rdf_group"]
		it := ReplItem{Kind: "srdf", Platform: "PowerMax", System: a, Object: l["sg"], Remote: l["remote_array"],
			Group: strings.TrimSpace(n + " " + label[a+"/"+n]), Mode: l["mode"], State: l["state"], Role: l["rdf_type"], Severity: "ok"}
		if v, ok := d.tracks[a+"/"+l["sg"]+"/"+n]; ok {
			it.Tracks = fp(v)
		}
		async := strings.Contains(strings.ToLower(it.Mode), "async")
		if v, ok := d.lag[a+"/"+n]; ok && async {
			it.LagSec, it.LimitSec = fp(v), srdfLagWarn
		}
		switch unisphere.StateRank(it.State) {
		case 2:
			it.Severity, it.Problem = "crit", it.State
			if it.State == "" {
				it.Problem = "Unknown state"
			}
			it.Text = "Not replicating: the pairs are " + strings.ToLower(it.Problem) + ", so the remote copy falls behind."
			if it.Tracks != nil && *it.Tracks > 0 {
				it.Text += fmt.Sprintf(" %s tracks are owed to the remote array.", fmtCount(*it.Tracks))
			}
		case 1:
			it.Severity, it.Problem = "warn", it.State
			if it.State == "" {
				it.Problem = "No state"
			}
			it.Text = "Copying: the pairs are catching up (" + it.Problem + "); the remote copy is not usable until they are in sync."
		}
		if it.LagSec != nil && it.Severity != "crit" {
			switch lag := *it.LagSec; {
			case lag >= srdfLagCrit:
				it.Severity, it.Problem = "crit", "Lag "+fmtDur(lag)
				it.Text = fmt.Sprintf("SRDF/A lag is %s, over %s: the remote copy is that far behind.", fmtDur(lag), fmtDur(srdfLagCrit))
			case lag >= srdfLagWarn && it.Severity == "ok":
				it.Severity, it.Problem = "warn", "Lag "+fmtDur(lag)
				it.Text = fmt.Sprintf("SRDF/A lag is %s, over %s: cycles take longer than usual (link or remote array busy).", fmtDur(lag), fmtDur(srdfLagWarn))
			}
		}
		if it.Severity == "ok" {
			it.Text = "Replicating (" + it.State + ")."
		}
		add(&out.SRDF, it)
	}

	// NetApp SnapMirror: one row per relationship.
	for _, l := range d.smLabels {
		k := l["cluster"] + "/" + l["relationship_id"]
		it := ReplItem{Kind: "snapmirror", Platform: "NetApp", System: l["cluster"], Severity: "ok",
			Object: l["destination_vserver"] + ":" + l["destination_volume"], Source: l["source_vserver"] + ":" + l["source_volume"],
			Mode: l["policy_type"], State: l["relationship_status"], Schedule: l["schedule"], SourceCluster: l["source_cluster"]}
		if v, ok := d.smLag[k]; ok {
			it.LagSec = fp(v)
		}
		if v, ok := d.smEnd[k]; ok && v > 0 {
			it.LastTransfer = fp(v)
		}
		if v, ok := d.smSize[k]; ok {
			it.TransferBytes = fp(v)
		}
		sync := strings.Contains(strings.ToLower(it.Mode), "sync") && !strings.Contains(strings.ToLower(it.Mode), "async")
		if !sync {
			it.LimitSec = smNoSchedule
			if iv, ok := scheduleInterval(it.Schedule); ok {
				it.LimitSec = 2 * iv
			}
		}
		if strings.EqualFold(l["healthy"], "false") {
			it.Severity, it.Problem = "crit", "Unhealthy"
			it.Text = "ONTAP reports the relationship unhealthy"
			if r := l["unhealthy_reason"]; r != "" {
				it.Text += ": " + r
			}
			it.Text += "."
		}
		if it.LagSec != nil && it.LimitSec > 0 && *it.LagSec > it.LimitSec {
			lag := *it.LagSec
			sev := "warn"
			if lag > 2*it.LimitSec {
				sev = "crit"
			}
			if it.Severity == "ok" {
				it.Severity, it.Problem = sev, "Lag "+fmtDur(lag)
				it.Text = fmt.Sprintf("Lag %s is over twice the schedule (%s): updates are failing or take too long.", fmtDur(lag), schedText(it.Schedule))
			} else {
				it.Text += fmt.Sprintf(" Lag %s.", fmtDur(lag))
			}
		}
		if it.Severity == "ok" {
			it.Text = "Healthy."
		}
		add(&out.SnapMirror, it)
	}

	// Snapshot sprawl: PowerMax storage groups and ONTAP volumes. Only
	// problems are listed; the totals count every object checked.
	for k, n := range d.snaps {
		a, sg, _ := strings.Cut(k, "/")
		if n < snapCountWarn {
			out.Snapshots.Total++
			continue
		}
		it := ReplItem{Kind: "snapshots", Platform: "PowerMax", System: a, Object: sg, Snapshots: fp(n), Severity: "warn", Problem: fmtCount(n) + " snapshots"}
		it.Text = fmt.Sprintf("%s SnapVX snapshots on this group; PowerMax allows 256 per device. Expire the old ones.", fmtCount(n))
		if n >= pmaxSnapCrit {
			it.Severity = "crit"
		}
		add(&out.Snapshots, it)
	}
	for k, size := range d.volSize {
		n, hasN := d.volCount[k]
		used, hasU := d.volSnap[k]
		if !hasN && !hasU {
			continue
		}
		parts := strings.SplitN(k, "/", 3)
		it := ReplItem{Kind: "snapshots", Platform: "NetApp", System: parts[0], Object: parts[1] + ":" + parts[2], Severity: "ok"}
		if hasN {
			it.Snapshots = fp(n)
		}
		var why []string
		if hasN && n >= snapCountWarn {
			it.Severity, it.Problem = "warn", fmtCount(n)+" snapshots"
			if n >= ontapSnapCrit {
				it.Severity = "crit"
			}
			why = append(why, fmt.Sprintf("%s snapshots (ONTAP allows 1023 per volume)", fmtCount(n)))
		}
		if hasU && size > 0 {
			rsv := d.volReserve[k] / 100 * size
			switch {
			case rsv > 0:
				it.SnapPct = fp(math.Round(used / rsv * 100))
				if used > rsv {
					if it.Severity == "ok" {
						it.Severity, it.Problem = "warn", "Spills past reserve"
					}
					why = append(why, fmt.Sprintf("snapshots use %.0f%% of their %.0f%% reserve and spill into the volume's data space", *it.SnapPct, d.volReserve[k]))
				}
			default:
				it.SnapPct = fp(math.Round(used / size * 100))
				if used > snapNoReserve*size {
					if it.Severity == "ok" {
						it.Severity, it.Problem = "warn", fmt.Sprintf("Snapshots %.0f%% of volume", *it.SnapPct)
					}
					why = append(why, fmt.Sprintf("snapshots take %.0f%% of a volume without a snapshot reserve", *it.SnapPct))
				}
			}
		}
		if it.Severity == "ok" {
			out.Snapshots.Total++
			continue
		}
		it.Text = strings.ToUpper(why[0][:1]) + strings.Join(why, "; ")[1:] + ". Check the snapshot policy and delete old snapshots."
		add(&out.Snapshots, it)
	}

	sev := map[string]int{"crit": 0, "warn": 1, "ok": 2}
	kind := map[string]int{"srdf": 0, "snapmirror": 1, "snapshots": 2}
	lagOver := func(it ReplItem) float64 {
		if it.LagSec == nil || it.LimitSec == 0 {
			return 0
		}
		return *it.LagSec / it.LimitSec
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if sev[a.Severity] != sev[b.Severity] {
			return sev[a.Severity] < sev[b.Severity]
		}
		if kind[a.Kind] != kind[b.Kind] {
			return kind[a.Kind] < kind[b.Kind]
		}
		if la, lb := lagOver(a), lagOver(b); la != lb {
			return la > lb
		}
		if a.Snapshots != nil && b.Snapshots != nil && *a.Snapshots != *b.Snapshots {
			return *a.Snapshots > *b.Snapshots
		}
		if a.System != b.System {
			return a.System < b.System
		}
		return a.Object < b.Object
	})
	return out
}

var schedRe = regexp.MustCompile(`^(\d+)[-_]?(min|mins|minute|minutes|m|hour|hours|hr|h|day|days|d)`)

// scheduleInterval reads an ONTAP job schedule name ("5min", "hourly",
// "8hour", "daily", "weekly"); custom cron schedules are unknown.
func scheduleInterval(s string) (float64, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "hourly":
		return 3600, true
	case "daily":
		return 86400, true
	case "weekly":
		return 7 * 86400, true
	case "monthly":
		return 31 * 86400, true
	}
	m := schedRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	switch m[2][0] {
	case 'm':
		return n * 60, n > 0
	case 'h':
		return n * 3600, n > 0
	}
	return n * 86400, n > 0
}

func schedText(s string) string {
	if s == "" {
		return "no schedule, limit " + fmtDur(smNoSchedule/2)
	}
	return s
}

// fmtDur is a short duration: 45s, 12m, 3.5h, 2d.
func fmtDur(sec float64) string {
	switch {
	case sec < 120:
		return fmt.Sprintf("%.0fs", sec)
	case sec < 7200:
		return fmt.Sprintf("%.0fm", sec/60)
	case sec < 48*3600:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", sec/3600), ".0") + "h"
	}
	return fmt.Sprintf("%.0fd", sec/86400)
}

// fmtCount is a whole number with thousands separators: 1,284,096.
func fmtCount(v float64) string {
	s := strconv.FormatFloat(math.Round(math.Abs(v)), 'f', -1, 64)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if v < 0 {
		s = "-" + s
	}
	return s
}

// filterRepl is the replication list's filters and order: show ("all" or
// problems only), kind, text, array (the array or cluster) and sort ("",
// problems first as built; system, object, lag; "-" for descending). It
// returns the matching rows and, per system, the rows that match every
// filter but array.
func filterRepl(items []ReplItem, show, kind, text, array, sortBy string) ([]ReplItem, map[string]int) {
	text = strings.ToLower(strings.TrimSpace(text))
	rows := []ReplItem{}
	systems := map[string]int{}
	for _, it := range items {
		if show != "all" && it.Severity == "ok" {
			continue
		}
		if kind != "" && it.Kind != kind {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(it.System+" "+it.Object+" "+it.Source+" "+it.Remote+" "+it.Group+" "+it.State), text) {
			continue
		}
		systems[it.System]++
		if array != "" && it.System != array {
			continue
		}
		rows = append(rows, it)
	}
	desc := strings.HasPrefix(sortBy, "-")
	var less func(a, b *ReplItem) int
	switch strings.TrimPrefix(sortBy, "-") {
	case "system":
		less = func(a, b *ReplItem) int { return strings.Compare(a.System, b.System) }
	case "object":
		less = func(a, b *ReplItem) int { return strings.Compare(a.Object, b.Object) }
	case "lag":
		lag := func(x *ReplItem) float64 {
			if x.LagSec == nil {
				return -1
			}
			return *x.LagSec
		}
		less = func(a, b *ReplItem) int { return cmpFloat(lag(a), lag(b)) }
	}
	if less != nil {
		sort.SliceStable(rows, func(i, j int) bool {
			c := less(&rows[i], &rows[j])
			if desc {
				c = -c
			}
			return c < 0
		})
	}
	return rows, systems
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

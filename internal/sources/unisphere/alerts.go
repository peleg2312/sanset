package unisphere

// Unisphere alerts: "is anything broken on the box?" (docs/powermax-alerts.md).
//
// The only new Unisphere call of the gaps round, kept as light as it gets:
//
//	every cycle (5 min), per Unisphere server (not per array):
//	  GET /univmax/restapi/{ver}/system/alert?created_date_milliseconds=>{newest seen}
//	    -> {"alertId": [...]}, only the alerts created since the last list
//	  GET /univmax/restapi/{ver}/system/alert/{id}
//	    for new ids only, at most MaxAlertDetails a cycle (the rest next cycle)
//	every hour, per server:
//	  GET /univmax/restapi/{ver}/system/alert?acknowledged=false
//	    -> ids only (no detail): how many are open, and which known ones were
//	       acknowledged or cleared since (dropped from the open list)
//
// Filter names as PyU4V system.get_alert_ids sends them (created_date_milliseconds
// with a comparison prefix, acknowledged); the answer field names as
// get_alert_details returns them (alertId, array, severity, state, type,
// object, object_type, created_date_milliseconds, description, acknowledged).
// Check on site: a server that refuses the filter (400) is listed unfiltered
// (ids only) and new ids are found by difference; a server without the
// endpoint (404 and kin) is not asked again for an hour and its arrays show
// "alerts not read", never "no alert".

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Alert metrics. AlertMetric: one series per open alert (value = when it
// was raised, unix seconds), re-emitted every cycle while it is open.
// AlertsReadMetric: 1 per Unisphere server whose alert list answered (no
// series = not read). AlertsOpenMetric: open alerts the hourly count saw
// (some may not have their detail yet).
const (
	AlertMetric      = "sanset_powermax_alert"
	AlertsReadMetric = "sanset_powermax_alerts_read"
	AlertsOpenMetric = "sanset_powermax_alerts_open"
)

const (
	// MaxAlertDetails caps the detail calls of one cycle.
	MaxAlertDetails = 20
	// MaxOpenAlerts caps the open alerts kept (worst and newest kept).
	MaxOpenAlerts = 500
	// alertRecount is how often the open list is counted again.
	alertRecount = time.Hour
	// alertTextMax clips the description label.
	alertTextMax = 200
)

// Alert is one Unisphere alert.
type Alert struct {
	ID         string
	Array      string // "" for a server alert
	Severity   string // fatal, critical, major, minor, warning, information, normal (lower case)
	State      string // new, acknowledged, ... (lower case)
	Type       string // array, server, performance, ...
	Object     string // e.g. "FA-2D" or "SRP_1"
	ObjectType string // e.g. "Director", "SRP"
	Text       string
	Created    time.Time
	Acked      bool
}

// alertState is what the collector keeps between cycles.
type alertState struct {
	since    time.Time        // newest created time seen; zero before the first list
	open     map[string]Alert // id -> open alert with its detail
	pending  []string         // ids listed, detail not read yet
	seen     map[string]bool  // ids already listed (detailed or pending)
	countAt  time.Time        // last hourly open-list count
	openN    int
	haveN    bool
	read     bool // a list answered since start
	noFilter bool // the server refused the filter: list unfiltered, diff by id
}

func (c *Client) alertKey() string { return c.src.Name + "|alerts-missing" }

func (c *Client) alertBase() string {
	return "/univmax/restapi/" + url.PathEscape(c.apiVer()) + "/system/alert"
}

// AlertIDs lists alert ids with the given filters (nil: none).
func (c *Client) AlertIDs(ctx context.Context, filter url.Values) ([]string, error) {
	u := c.alertBase()
	if len(filter) > 0 {
		u += "?" + filter.Encode()
	}
	var raw json.RawMessage
	if err := c.http.GetJSON(ctx, u, &raw); err != nil {
		return nil, err
	}
	ids, ok := parseAlertIDs(raw)
	if !ok {
		return nil, errors.New("alert list: answer is not a list of alert ids")
	}
	return ids, nil
}

// AlertDetail reads one alert.
func (c *Client) AlertDetail(ctx context.Context, id string) (Alert, error) {
	var m map[string]any
	if err := c.http.GetJSON(ctx, c.alertBase()+"/"+url.PathEscape(id), &m); err != nil {
		return Alert{}, err
	}
	a, ok := parseAlert(m)
	if !ok {
		return Alert{}, errors.New("alert " + id + ": answer is not an alert")
	}
	if a.ID == "" {
		a.ID = id
	}
	return a, nil
}

// parseAlertIDs reads {"alertId": [...]} or any list of ids, or a list of
// alert objects carrying alertId. ok false when it is none of these.
func parseAlertIDs(raw json.RawMessage) ([]string, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	var list []any
	switch t := v.(type) {
	case []any:
		list = t
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		found := false
		for _, k := range keys {
			if l, ok := t[k].([]any); ok && (strings.Contains(strings.ToLower(k), "alert") || len(keys) == 1 || k == "resultList") {
				list, found = l, true
				break
			}
		}
		if !found {
			if n, ok := numOf(t["count"]); ok && n == 0 {
				return nil, true // {"count":0}: no alert
			}
			if _, ok := t["alertId"]; !ok && len(t) > 0 {
				return nil, false
			}
		}
	default:
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	for _, x := range list {
		id := ""
		switch t := x.(type) {
		case string:
			id = strings.TrimSpace(t)
		case float64:
			id = strconv.FormatInt(int64(t), 10)
		case map[string]any:
			id = field(t, "alertId", "alert_id", "id")
		}
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, true
}

// parseAlert reads one alert leniently. ok false without any alert field.
func parseAlert(m map[string]any) (Alert, bool) {
	if len(m) == 1 { // {"alert": {...}}
		for _, v := range m {
			if in, ok := v.(map[string]any); ok {
				m = in
			}
		}
	}
	a := Alert{
		ID:         field(m, "alertId", "alert_id", "id"),
		Array:      field(m, "array", "symmetrixId", "symmetrix_id", "array_id"),
		Severity:   strings.ToLower(field(m, "severity")),
		State:      strings.ToLower(field(m, "state")),
		Type:       strings.ToLower(field(m, "type")),
		Object:     field(m, "object"),
		ObjectType: field(m, "object_type", "objectType"),
		Text:       strings.Join(strings.Fields(field(m, "description", "message", "text")), " "),
	}
	if a.Severity == "" && a.Text == "" && a.ID == "" {
		return a, false
	}
	// The spellings other reads see: a serial without its leading zeros, a
	// director or port in lower case ("fa-2d", "fa-1d:04").
	if n := len(a.Array); n > 0 && n < 12 && strings.Trim(a.Array, "0123456789") == "" {
		a.Array = strings.Repeat("0", 12-n) + a.Array
	}
	if ot := strings.ToLower(a.ObjectType); strings.Contains(ot, "director") || strings.Contains(ot, "port") {
		a.Object = strings.ToUpper(a.Object)
		if strings.Contains(a.Object, ":") {
			a.Object = NormFEPort(a.Object, nil)
		}
	}
	if v, ok := fieldAny(m, "created_date_milliseconds", "createdDateMilliseconds", "created_date", "createdDate", "created"); ok {
		a.Created, _ = anyTime(v)
	}
	switch v, _ := fieldAny(m, "acknowledged"); t := v.(type) {
	case bool:
		a.Acked = t
	case string:
		l := strings.ToLower(strings.TrimSpace(t))
		a.Acked = l == "yes" || l == "true"
	}
	if a.State == "acknowledged" {
		a.Acked = true
	}
	return a, true
}

// AlertSevRank orders severities, worst first (unknown last).
func AlertSevRank(s string) int {
	switch strings.ToLower(s) {
	case "fatal":
		return 0
	case "critical":
		return 1
	case "major":
		return 2
	case "warning":
		return 3
	case "minor":
		return 4
	case "information", "info":
		return 5
	case "normal":
		return 6
	}
	return 7
}

// alertCycle runs this cycle's alert reads (skip: the server is busy, re-emit
// only) and returns the alert samples.
func (col *Collector) alertCycle(ctx context.Context, now time.Time, skip bool) []metrics.Sample {
	if col.alerts == nil {
		col.alerts = &alertState{open: map[string]Alert{}, seen: map[string]bool{}}
	}
	st := col.alerts
	c := col.c
	if !skip && ctx.Err() == nil && !c.learn.has(c.alertKey()) {
		col.readAlerts(ctx, now)
	}
	if c.learn.has(c.alertKey()) || !st.read {
		return nil // not read: no series, the UI says "alerts not read"
	}
	return alertSamples(c.src.Name, st, now)
}

func (col *Collector) readAlerts(ctx context.Context, now time.Time) {
	st, c := col.alerts, col.c
	name := c.src.Name
	cctx, cancel := perfCtx(ctx)
	defer cancel()
	recount := !st.read || now.Sub(st.countAt) >= alertRecount
	f := url.Values{}
	switch {
	case st.noFilter:
	case recount:
		f.Set("acknowledged", "false")
	default:
		f.Set("created_date_milliseconds", ">"+strconv.FormatInt(st.since.Add(-time.Second).UnixMilli(), 10))
	}
	ids, err := c.AlertIDs(cctx, f)
	if err != nil && len(f) > 0 && badReq(err) {
		// The filter refused: ids only, unfiltered (new ones by difference).
		st.noFilter = true
		ids, err = c.AlertIDs(cctx, nil)
	}
	if err != nil {
		if isMissingPath(err) {
			c.learn.set(c.alertKey(), nil)
			sources.Problem(config.TypeUnisphere, name, "alerts_not_here",
				"Unisphere alerts are not in this server's REST API ("+clipText(err.Error(), 120)+"): arrays show alerts as not read; asked again in an hour.")
			return
		}
		slog.Warn("unisphere alerts", "source", name, "err", err)
		return
	}
	st.read = true
	if recount || st.noFilter {
		// The whole open (or whole) list: drop the open alerts it no longer has.
		in := make(map[string]bool, len(ids))
		for _, id := range ids {
			in[id] = true
		}
		for id := range st.open {
			if !in[id] {
				delete(st.open, id)
			}
		}
		if recount && !st.noFilter {
			st.openN, st.haveN = len(ids), true
		}
		st.countAt = now
	}
	for _, id := range ids {
		if !st.seen[id] {
			st.seen[id] = true
			st.pending = append(st.pending, id)
		}
	}
	if st.since.IsZero() {
		st.since = now.Add(-time.Hour) // the server's clock may differ; seen ids are skipped
	}
	// Details for new ids only, capped.
	n := 0
	for len(st.pending) > 0 && n < MaxAlertDetails && cctx.Err() == nil {
		id := st.pending[0]
		st.pending = st.pending[1:]
		n++
		a, err := c.AlertDetail(cctx, id)
		if err != nil {
			if isMissingPath(err) {
				continue // gone between the list and the detail
			}
			st.pending = append(st.pending, id) // asked again next cycle
			slog.Warn("unisphere alert detail", "source", name, "id", id, "err", err)
			break
		}
		if a.Created.After(st.since) {
			st.since = a.Created
		}
		if a.Acked {
			continue
		}
		st.open[a.ID] = a
	}
	trimAlerts(st)
	if len(st.seen) > 4*MaxOpenAlerts+len(st.pending) {
		// Forget ids long gone; the created filter keeps old ones from coming back.
		keep := map[string]bool{}
		for id := range st.open {
			keep[id] = true
		}
		for _, id := range st.pending {
			keep[id] = true
		}
		st.seen = keep
	}
}

// trimAlerts keeps the MaxOpenAlerts worst and newest.
func trimAlerts(st *alertState) {
	if len(st.open) <= MaxOpenAlerts {
		return
	}
	all := make([]Alert, 0, len(st.open))
	for _, a := range st.open {
		all = append(all, a)
	}
	sortAlerts(all)
	for _, a := range all[MaxOpenAlerts:] {
		delete(st.open, a.ID)
	}
}

func sortAlerts(l []Alert) {
	sort.Slice(l, func(i, j int) bool {
		if ri, rj := AlertSevRank(l[i].Severity), AlertSevRank(l[j].Severity); ri != rj {
			return ri < rj
		}
		if !l[i].Created.Equal(l[j].Created) {
			return l[i].Created.After(l[j].Created)
		}
		return l[i].ID < l[j].ID
	})
}

// alertSamples: one series per open alert, the read flag and the open count.
func alertSamples(instance string, st *alertState, now time.Time) []metrics.Sample {
	out := []metrics.Sample{metrics.NewSample(AlertsReadMetric, 1, now, metrics.L("instance", instance))}
	if st.haveN {
		out = append(out, metrics.NewSample(AlertsOpenMetric, float64(st.openN), now, metrics.L("instance", instance)))
	}
	all := make([]Alert, 0, len(st.open))
	for _, a := range st.open {
		all = append(all, a)
	}
	sortAlerts(all)
	for _, a := range all {
		created := float64(0)
		if !a.Created.IsZero() {
			created = float64(a.Created.Unix())
		}
		out = append(out, metrics.NewSample(AlertMetric, created, now,
			metrics.L("instance", instance), metrics.L("array", a.Array), metrics.L("id", a.ID),
			metrics.L("severity", a.Severity), metrics.L("state", a.State), metrics.L("type", a.Type),
			metrics.L("object", a.Object), metrics.L("object_type", a.ObjectType), metrics.L("text", clipText(a.Text, alertTextMax))))
	}
	return out
}

package unisphere

// FPIN (Fabric Performance Impact Notification) events the array received,
// read from the REST API where it offers them (PowerMaxOS / Unisphere 10.5;
// docs/powermax-105.md). PowerMax logs FPINs since 10.1 (Unisphere alerts,
// SAN Health > FPIN, symsan list -fpin), but Dell's 10.1 paper says REST
// support comes "in a future release"; the 10.5 announcement says they are
// in the REST API now. The path and field names are ASSUMPTIONS, detected at
// run time: a server without them answers 404 and is asked again in an hour.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// FPINPaths are the paths tried, in order, under /univmax/rest/v1/systems/{id}/.
var FPINPaths = []string{"fabric-notifications", "fpin-events"}

// FPIN types, as stored in the type label.
const (
	FPINCongestion     = "congestion"
	FPINPeerCongestion = "peer-congestion"
	FPINLinkIntegrity  = "link-integrity"
	FPINDelivery       = "delivery"
	FPINOther          = "other"
)

// FPINMetric is the series: one sample per event time and port pair, value
// = how many notifications of that type the array logged at that time.
const FPINMetric = "sanset_powermax_fpin_events"

// FPINEvent is one notification (or several alike at one time, Count).
type FPINEvent struct {
	Time         time.Time
	Type         string // congestion, peer-congestion, link-integrity, delivery, other
	WWN          string // attached port: the end device the notice is about (host HBA or array port)
	DetectingWWN string // the switch port that detected it
	Port         string // the array port that received it (OR-4C:0), when named
	Severity     string // warning, alarm (congestion)
	Reason       string // credit stall, oversubscription, loss of signal, CRC ...
	Count        int
}

func (c *Client) fpinKey() string { return c.src.Name + "|fpin-missing" }

// FPINOn says whether FPIN events are asked now.
func (c *Client) FPINOn() bool {
	switch strings.ToLower(strings.TrimSpace(c.src.Unisphere.FPIN)) {
	case "off", "false", "no":
		return false
	case "on", "true", "yes":
		return !c.learn.has(c.fpinKey())
	}
	return c.is105() && !c.learn.has(c.fpinKey())
}

// FPINEvents reads one array's notifications of the last `hours` hours
// (0: the server's default, normally the newest). The path that answered
// is remembered; when none does, FPIN is off on this server for an hour.
func (c *Client) FPINEvents(ctx context.Context, array string, hours int) ([]FPINEvent, error) {
	paths := FPINPaths
	if e, ok := c.learn.get(c.src.Name + "|fpin-path"); ok && len(e.fields) == 1 {
		paths = e.fields
	}
	var lastErr error
	for _, p := range paths {
		u := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/" + p
		if hours > 0 {
			u += "?" + url.Values{"filter": {"time_range eq " + strconv.Itoa(hours)}}.Encode()
		}
		var raw json.RawMessage
		err := c.getList(ctx, u, &raw)
		if err != nil && hours > 0 && !isMissingPath(err) && badReq(err) {
			// The filter refused: read the list as it is (filtered here by time).
			err = c.getList(ctx, "/univmax/rest/v1/systems/"+url.PathEscape(array)+"/"+p, &raw)
		}
		if err == nil {
			evs, ok := parseFPIN(raw)
			if !ok {
				lastErr = fmt.Errorf("%s: answer is not a list of notifications", p)
				continue
			}
			c.learn.set(c.src.Name+"|fpin-path", []string{p})
			return evs, nil
		}
		lastErr = err
		if !isMissingPath(err) {
			return nil, err
		}
	}
	c.learn.set(c.fpinKey(), nil)
	sources.Problem(config.TypeUnisphere, c.src.Name, "fpin_not_here",
		"FPIN notifications are not in this Unisphere's REST API ("+clipText(lastErr.Error(), 120)+"): none read, asked again in an hour. Not an error: older releases have none.")
	return nil, errNotHere
}

func badReq(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code == http.StatusBadRequest
}

// parseFPIN reads a list of notifications leniently. ok is false when the
// answer is not a list at all.
func parseFPIN(raw json.RawMessage) ([]FPINEvent, bool) {
	var items []map[string]any
	if json.Unmarshal(raw, &items) != nil {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return nil, false
		}
		_, l, _, ok := listPage(raw)
		if !ok {
			return nil, false
		}
		for _, r := range l {
			var m map[string]any
			if json.Unmarshal(r, &m) == nil {
				items = append(items, m)
			}
		}
	}
	type key struct {
		t                   int64
		typ, wwn, det, port string
		sev, reason         string
	}
	agg := map[key]int{}
	for _, it := range items {
		ev, ok := fpinOf(it)
		if !ok {
			continue
		}
		agg[key{ev.Time.UnixMilli(), ev.Type, ev.WWN, ev.DetectingWWN, ev.Port, ev.Severity, ev.Reason}] += ev.Count
	}
	out := make([]FPINEvent, 0, len(agg))
	for k, n := range agg {
		out = append(out, FPINEvent{Time: time.UnixMilli(k.t).UTC(), Type: k.typ, WWN: k.wwn, DetectingWWN: k.det, Port: k.port, Severity: k.sev, Reason: k.reason, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.Before(out[j].Time)
		}
		return out[i].WWN+out[i].Type < out[j].WWN+out[j].Type
	})
	return out, true
}

// field reads the first present key (any case) as text.
func field(it map[string]any, keys ...string) string {
	for _, k := range keys {
		for ik, v := range it {
			if strings.EqualFold(ik, k) {
				if s := strings.TrimSpace(strOf(v)); s != "" {
					return s
				}
				if f, ok := v.(float64); ok {
					return strconv.FormatFloat(f, 'f', -1, 64)
				}
			}
		}
	}
	return ""
}

func fieldAny(it map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		for ik, v := range it {
			if strings.EqualFold(ik, k) && v != nil {
				return v, true
			}
		}
	}
	return nil, false
}

// fpinOf reads one notification. Without a time or a type word it is not one.
func fpinOf(it map[string]any) (FPINEvent, bool) {
	var ev FPINEvent
	tv, ok := fieldAny(it, "timestamp", "time", "event_time", "eventTime", "date", "last_seen", "lastSeen", "first_seen", "created")
	if !ok {
		return ev, false
	}
	if ev.Time, ok = anyTime(tv); !ok {
		return ev, false
	}
	ev.Type = FPINType(field(it, "type", "event_type", "eventType", "notification_type", "fpin_type", "fpinType", "descriptor", "descriptor_type", "event"))
	if ev.Type == "" {
		return ev, false
	}
	ev.WWN = wwpnValue(field(it, "attached_port_name", "attached_port_wwn", "attached_wwn", "attachedPortName", "attached_wwpn", "attached_port", "initiator", "initiator_wwn", "initiator_id", "end_device_wwn", "wwn", "wwpn"))
	ev.DetectingWWN = wwpnValue(field(it, "detecting_port_name", "detecting_port_wwn", "detecting_wwn", "detectingPortName", "detecting_wwpn", "detecting_port"))
	ev.Port = field(it, "array_port", "port_id", "portId", "director_port")
	if d := field(it, "director", "director_id", "directorId"); d != "" {
		p := field(it, "port", "port_number", "portNumber")
		switch {
		case p != "" && !strings.Contains(d, ":"):
			ev.Port = d + ":" + p
		case ev.Port == "":
			ev.Port = d
		}
	}
	if ev.Port == "" {
		if p := field(it, "port"); strings.Contains(p, "-") {
			ev.Port = p // "OR-4C:0"
		}
	}
	ev.Port = strings.ToUpper(ev.Port)
	ev.Severity = strings.ToLower(field(it, "severity", "level", "congestion_severity"))
	ev.Reason = strings.ToLower(field(it, "reason", "congestion_type", "event_modifier", "reason_code", "modifier"))
	ev.Count = 1
	if v, ok := fieldAny(it, "count", "event_count", "occurrences", "eventCount"); ok {
		if f, ok := numOf(v); ok && f >= 1 && f < 1e9 {
			ev.Count = int(f)
		}
	}
	return ev, true
}

// FPINType names a notification type in the words Dell and the FC standard
// use (Link Integrity, Delivery Disruption, Congestion, Peer Congestion).
func FPINType(s string) string {
	l := strings.ToLower(strings.TrimSpace(s))
	l = strings.NewReplacer("_", " ", "-", " ").Replace(l)
	switch {
	case l == "":
		return ""
	case strings.Contains(l, "peer"), l == "pn", l == "fpin pn":
		return FPINPeerCongestion
	case strings.Contains(l, "congest"), l == "cn", l == "fpin cn":
		return FPINCongestion
	case strings.Contains(l, "link"), strings.Contains(l, "integrity"), l == "li", l == "fpin li":
		return FPINLinkIntegrity
	case strings.Contains(l, "deliver"), l == "dn", l == "fpin dn":
		return FPINDelivery
	}
	return FPINOther
}

// fpinSamples are the events newer than after, at their own time.
func fpinSamples(instance, array string, evs []FPINEvent, after time.Time) ([]metrics.Sample, time.Time) {
	var out []metrics.Sample
	newest := after
	type k struct {
		t                   int64
		typ, wwn, det, port string
	}
	sum := map[k]int{}
	var order []k
	for _, e := range evs {
		if !e.Time.After(after) {
			continue
		}
		if e.Time.After(newest) {
			newest = e.Time
		}
		x := k{e.Time.UnixMilli(), e.Type, e.WWN, e.DetectingWWN, e.Port}
		if _, ok := sum[x]; !ok {
			order = append(order, x)
		}
		sum[x] += e.Count
	}
	for _, x := range order {
		out = append(out, metrics.NewSample(FPINMetric, float64(sum[x]), time.UnixMilli(x.t).UTC(),
			metrics.L("array", array), metrics.L("instance", instance), metrics.L("type", x.typ),
			metrics.L("wwn", x.wwn), metrics.L("detecting_wwn", x.det), metrics.L("port", x.port)))
	}
	return out, newest
}

// fpinHours is the time_range that covers the time since last (1-24 h).
func fpinHours(last, now time.Time) int {
	if last.IsZero() {
		return 1
	}
	gap := now.Sub(last)
	for _, h := range []int{1, 2, 4, 8, 12, 24} {
		if time.Duration(h)*time.Hour >= gap {
			return h
		}
	}
	return 24
}

// fpin reads one array's notifications since the last stored one. Best
// effort: an error is logged and the window stays for the next cycle.
func (col *Collector) fpin(ctx context.Context, a string, now time.Time, ends map[string]time.Time) (samples []metrics.Sample, read bool, err error) {
	if !col.c.FPINOn() || ctx.Err() != nil {
		return nil, false, nil
	}
	key := a + "/FPIN"
	cctx, cancel := perfCtx(ctx)
	defer cancel()
	evs, err := col.c.FPINEvents(cctx, a, fpinHours(col.lastEnd[key], now))
	if err == errNotHere {
		return nil, false, nil
	}
	if err != nil {
		slog.Warn("unisphere fpin", "source", col.c.src.Name, "array", a, "err", err)
		return nil, false, err
	}
	after := col.lastEnd[key]
	if after.IsZero() {
		after = now.Add(-time.Hour)
	}
	s, newest := fpinSamples(col.c.src.Name, a, evs, after)
	if newest.After(col.lastEnd[key]) && newest.After(after) {
		ends[key] = newest
	}
	return s, true, nil
}

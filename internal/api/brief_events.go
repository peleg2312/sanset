package api

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
)

// briefLogs is the brief's "From the logs": per host the QUEUE FULL and dead
// path counts, per switch port the port-monitor trips, link failures and
// credit loss, zone changes, and how many log patterns are new. Counted by
// SANset from syslog; nothing here comes from the model.
func briefLogs(in *briefIn, notes *[]string) []BriefItem {
	if in.logsErr != nil {
		*notes = append(*notes, "syslog events ("+shortErr(in.logsErr)+")")
		return nil
	}
	if in.logs == nil {
		return nil
	}
	evs := in.logs.Pick(events.Filter{Since: in.from})
	var out []BriefItem
	link := func(q url.Values) string { return "/events?" + q.Encode() }
	at := func(t time.Time) *time.Time { u := t.UTC(); return &u }

	type hostAcc struct {
		host           string
		qf, dead, lost int
		devs           map[string]bool
		first, last    time.Time
	}
	hosts := map[string]*hostAcc{}
	type portAcc struct {
		sw, port           string
		pmon, link, credit int
		first, last        time.Time
	}
	ports := map[string]*portAcc{}
	zones := 0
	var zoneLast time.Time
	for _, e := range evs { // newest first
		switch e.Kind {
		case events.KQueueFull, events.KPathDead, events.KRedundancy, events.KAPD, events.KPDL, events.KLostAccess:
			k := events.ShortHost(e.Host)
			h := hosts[k]
			if h == nil {
				h = &hostAcc{host: e.Host, devs: map[string]bool{}, last: e.Time}
				hosts[k] = h
			}
			h.first = e.Time
			switch e.Kind {
			case events.KQueueFull:
				h.qf++
				h.devs[e.NAA] = true
			case events.KPathDead, events.KRedundancy:
				h.dead++
			default:
				h.lost++
			}
		case events.KPMON, events.KLinkFail, events.KCreditLoss:
			k := events.ShortHost(e.Host) + " " + e.Port
			p := ports[k]
			if p == nil {
				p = &portAcc{sw: e.Host, port: e.Port, last: e.Time}
				ports[k] = p
			}
			p.first = e.Time
			switch e.Kind {
			case events.KPMON:
				p.pmon++
			case events.KLinkFail:
				p.link++
			default:
				p.credit++
			}
		case events.KZoneChange:
			if zones == 0 {
				zoneLast = e.Time
			}
			zones++
		}
	}
	hs := make([]*hostAcc, 0, len(hosts))
	for _, h := range hosts {
		hs = append(hs, h)
	}
	sort.Slice(hs, func(i, j int) bool {
		a, b := hs[i], hs[j]
		if (a.lost+a.dead > 0) != (b.lost+b.dead > 0) {
			return a.lost+a.dead > 0
		}
		if a.qf+a.dead+a.lost != b.qf+b.dead+b.lost {
			return a.qf+a.dead+a.lost > b.qf+b.dead+b.lost
		}
		return a.host < b.host
	})
	for _, h := range hs {
		var parts []string
		lvl := "warn"
		if h.lost > 0 {
			parts, lvl = append(parts, fmt.Sprintf("%d APD/PDL or lost-access", h.lost)), "crit"
		}
		if h.dead > 0 {
			parts, lvl = append(parts, briefN(h.dead, "dead-path event", "dead-path events")), "crit"
		}
		if h.qf > 0 {
			parts = append(parts, fmt.Sprintf("%d QUEUE FULL from %s", h.qf, briefN(len(h.devs), "device", "devices")))
		}
		out = append(out, BriefItem{Text: h.host + ": " + strings.Join(parts, ", "), Level: lvl, Link: link(url.Values{"host": {h.host}}),
			Start: at(h.first), End: at(h.last), Open: true})
	}
	ps := make([]*portAcc, 0, len(ports))
	for _, p := range ports {
		ps = append(ps, p)
	}
	sort.Slice(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.pmon+a.link+a.credit != b.pmon+b.link+b.credit {
			return a.pmon+a.link+a.credit > b.pmon+b.link+b.credit
		}
		return a.sw+a.port < b.sw+b.port
	})
	for _, p := range ps {
		var parts []string
		if p.pmon > 0 {
			parts = append(parts, briefN(p.pmon, "port-monitor trip", "port-monitor trips"))
		}
		if p.link > 0 {
			parts = append(parts, briefN(p.link, "link failure", "link failures"))
		}
		if p.credit > 0 {
			parts = append(parts, briefN(p.credit, "credit loss", "credit losses"))
		}
		out = append(out, BriefItem{Text: strings.TrimSpace(p.sw+" "+p.port) + ": " + strings.Join(parts, ", "), Level: "warn",
			Link: link(url.Values{"switch": {p.sw}, "port": {p.port}}), Start: at(p.first), End: at(p.last), Open: true})
	}
	if zones > 0 {
		out = append(out, BriefItem{Text: briefN(zones, "zone change", "zone changes") + " on the fabrics", Level: "info",
			Link: link(url.Values{"kind": {events.KZoneChange}, "since": {"24h"}}), Start: at(zoneLast), Open: true})
	}
	if len(out) > briefMaxRows {
		more := len(out) - briefMaxRows + 1
		out = append(out[:briefMaxRows-1], BriefItem{Text: fmt.Sprintf("and %d more on the Events page", more), Level: "info", Link: "/events"})
	}
	if p := in.patterns; p != nil && len(p.Patterns) > 0 {
		nw, sp := 0, 0
		for _, x := range p.Patterns {
			if x.Kind == "new" {
				nw++
			} else {
				sp++
			}
		}
		out = append(out, BriefItem{Text: fmt.Sprintf("%s, %s since yesterday", briefN(nw, "new log pattern", "new log patterns"), briefN(sp, "spiking", "spiking")),
			Level: "info", Link: "/events#patterns"})
	}
	return out
}

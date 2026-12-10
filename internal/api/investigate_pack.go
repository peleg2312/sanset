package api

// The investigation's context pack (docs/investigations.md, step 1): code
// only, no model. It resolves the objects and the window, then reads what
// SANset already knows about them for that window: their paths, the
// diagnosis (now) or their latency over the window (past), who is hurting
// them, what changed, incidents that overlap, odd ones out among peers and
// ONTAP events. Each answer is one piece of evidence (P1, P2...) with lines
// SANset writes itself. The rules tree turns the verdicts into hypotheses.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
	inv "github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	invMaxObjects  = 3
	invEvidenceMem = 16 << 10 // bytes of one answer kept while running (model and guardrail)
	invNowSlack    = 20 * time.Minute
)

// packer gathers the context pack of one investigation.
type packer struct {
	s     *Server
	in    *inv.Investigation
	note  func(string) // progress line
	elems map[string]bool
	now   time.Time
	loc   *time.Location
	// What the rules tree reads.
	diag  []*Diagnosis
	cont  []*contentionResp
	chg   int
	lat   []winLatency
	outl  []PeerOutlier
	isNow bool
}

func (p *packer) add(e inv.Evidence, v any) *inv.Evidence {
	e.ID = fmt.Sprintf("P%d", len(p.in.Evidence)+1)
	if v != nil && e.Text == "" {
		b, _ := json.Marshal(v)
		e.Text = cutUTF8(string(b), invEvidenceMem)
	}
	p.in.Evidence = append(p.in.Evidence, e)
	return &p.in.Evidence[len(p.in.Evidence)-1]
}

// get runs one SANset tool in-process and records it as evidence.
func (p *packer) get(ctx context.Context, title, tool string, targs map[string]any, link string, lines func(v any) []string) any {
	t0 := time.Now()
	// Uncapped: SANset's own rules read the answer, so the 48 KB cut meant for
	// a model must not drop hops (a long diagnosis lost its front-end hop and
	// the array was never "supported"). The stored text is cut below anyway.
	text, isErr, err := p.s.RunTool(context.WithValue(ctx, uncappedKey{}, true), tool, targs)
	e := inv.Evidence{Title: title, Tool: tool, Args: targs, Link: link, Ms: time.Since(t0).Milliseconds(), Text: cutUTF8(text, invEvidenceMem)}
	if err != nil || isErr {
		e.Error = text
		if err != nil {
			e.Error = cmpStr(text, err.Error())
		}
		p.add(e, nil)
		return nil
	}
	var v any
	// A stale-data note comes first; the JSON after it.
	if i := strings.IndexAny(text, "{["); i >= 0 {
		_ = json.Unmarshal([]byte(text[i:]), &v)
	}
	if lines != nil && v != nil {
		e.Lines = lines(v)
	}
	p.add(e, nil)
	return v
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func into[T any](v any) *T {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out T
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return &out
}

// clock is a time in the site's zone, with the zone named (a ticket writer
// and the evidence must not guess between UTC and local).
func (p *packer) clock(t time.Time) string { return t.In(p.loc).Format("Mon 02 Jan 15:04 MST") }

// build fills the investigation's window, objects and evidence.
func (p *packer) build(ctx context.Context) {
	in := p.in
	req := in.Request
	p.elems = map[string]bool{}
	// The input itself is evidence: the words, the incident, the window.
	if req.Text != "" {
		p.add(inv.Evidence{Title: "The complaint as written", Text: req.Text, Lines: []string{clipText(req.Text, 300)}}, nil)
	}
	var incWin *inv.Window
	if req.Incident != "" {
		p.note("Reading incident " + req.Incident)
		d, err := p.s.Incident(ctx, req.Incident)
		if err != nil || d == nil {
			msg := "no such incident"
			if err != nil {
				msg = err.Error()
			}
			p.add(inv.Evidence{Title: "Incident " + req.Incident, Tool: "incident", Error: msg}, nil)
		} else {
			end := p.now
			if d.End != nil {
				end = *d.End
			}
			w := inv.Window{From: d.Start.Add(-30 * time.Minute), To: end.Add(15 * time.Minute), Said: "the incident's span"}
			incWin = &w
			lines := []string{fmt.Sprintf("%s: %s, on %s, %s", d.ID, d.Name, d.Element, d.Severity),
				fmt.Sprintf("Started %s, %s", p.clock(d.Start), map[bool]string{true: "still open", false: "ended " + p.clock(end)}[d.Open]),
				fmt.Sprintf("Blast radius: %d VMs, %d hosts, %d OpenShift PVs", d.Blast.VMs, d.Blast.Hosts, d.Blast.PVs)}
			for _, m := range d.Members[:min(len(d.Members), 6)] {
				lines = append(lines, fmt.Sprintf("Signal %s (%s): %s", m.Title, m.Source, clipText(m.Detail, 160)))
			}
			p.add(inv.Evidence{Title: "Incident " + d.ID, Tool: "incident", Args: map[string]any{"id": d.ID}, Link: "/incidents/" + d.ID, Lines: lines}, d)
			in.Incidents = append(in.Incidents, d.ID)
			for _, e := range d.Path {
				p.elems[e] = true
			}
			if o, ok := objectOfElement(d.Element); ok {
				in.Objects = append(in.Objects, o)
			}
			// A VM in the blast radius gives the diagnosis a path to walk.
			if len(in.Objects) == 0 || in.Objects[0].Kind != "vm" {
				for _, name := range d.Blast.SampleVMs[:min(len(d.Blast.SampleVMs), 1)] {
					if o, ok := objectOfElement("vm:" + name); ok {
						in.Objects = append(in.Objects, o)
					}
				}
			}
		}
	}
	// The window: given, the incident's span, or read from the text.
	switch {
	case req.From != "" || req.To != "":
		w := inv.Window{Said: "as asked"}
		w.From, _ = time.Parse(time.RFC3339, req.From)
		w.To, _ = time.Parse(time.RFC3339, req.To)
		if w.From.IsZero() {
			w.From = cmpTime(w.To, p.now).Add(-inv.DefaultWindow)
		}
		in.Window = inv.Clamp(w, p.now)
	case incWin != nil:
		in.Window = inv.Clamp(*incWin, p.now)
	default:
		in.Window = inv.ParseWindow(req.Text, p.now, p.loc)
	}
	p.isNow = p.now.Sub(in.Window.To) < invNowSlack
	wl := []string{fmt.Sprintf("Window %s to %s (%s)", p.clock(in.Window.From), p.clock(in.Window.To), shortDur(in.Window.Duration().Round(time.Minute)))}
	if in.Window.Focus != nil {
		wl = append(wl, "Worst at "+p.clock(*in.Window.Focus))
	}
	if in.Window.Guessed {
		wl = append(wl, "No time in the request: the last 3 hours")
	} else if in.Window.Said != "" {
		wl = append(wl, "Read from: "+in.Window.Said)
	}
	p.add(inv.Evidence{Title: "Time window", Lines: wl}, nil)

	// Objects named in the request.
	if req.Kind != "" && req.Name != "" {
		in.Objects = append(in.Objects, p.s.namedObjects(ctx, req.Kind, req.Name, req.VC)...)
	}
	if req.Text != "" {
		p.note("Finding the objects the text names")
		in.Objects = append(in.Objects, p.s.objectsInText(ctx, req.Text)...)
	}
	in.Objects = uniqObjects(in.Objects, invMaxObjects)

	for _, o := range in.Objects {
		if ctx.Err() != nil {
			return
		}
		p.object(ctx, o)
	}
	p.estate(ctx)
	p.walkEvidence(ctx)
}

func cmpTime(a, b time.Time) time.Time {
	if !a.IsZero() {
		return a
	}
	return b
}

func uniqObjects(os []inv.Object, n int) []inv.Object {
	var out []inv.Object
	seen := map[string]bool{}
	for _, o := range os {
		k := o.Kind + "|" + o.VC + "|" + o.Name
		if seen[k] || o.Name == "" {
			continue
		}
		seen[k] = true
		out = append(out, o)
		if len(out) == n {
			break
		}
	}
	return out
}

// objectOfElement turns an incident element into an object to look at.
func objectOfElement(el string) (inv.Object, bool) {
	kind, key, ok := strings.Cut(el, ":")
	if !ok {
		return inv.Object{}, false
	}
	switch kind {
	case "vm", "host":
		vc, name, ok := strings.Cut(key, "/")
		if !ok {
			return inv.Object{Kind: kind, Name: key, Ref: el}, true
		}
		return inv.Object{Kind: kind, VC: vc, Name: name, Ref: el}, true
	case "lun":
		return inv.Object{Kind: "lun", Name: key, Ref: el, Link: "/luns/" + key}, true
	case "sg":
		return inv.Object{Kind: "sg", Name: key, Ref: el, Link: "/luns?group=" + url.QueryEscape(key)}, true
	case "switch":
		return inv.Object{Kind: "switch", Name: key, Ref: el, Link: "/fabric/" + key}, true
	case "array", "director", "port", "pfpool", "pfvol", "aggr", "navol":
		return inv.Object{Kind: kind, Name: key, Ref: el}, true
	}
	return inv.Object{}, false
}

var invStop = map[string]bool{"slow": true, "since": true, "worst": true, "with": true, "from": true, "that": true, "this": true,
	"have": true, "were": true, "what": true, "when": true, "they": true, "their": true, "about": true, "after": true, "before": true,
	"again": true, "users": true, "user": true, "app": true, "application": true, "ticket": true, "every": true, "night": true,
	"morning": true, "today": true, "yesterday": true, "monday": true, "tuesday": true, "wednesday": true, "thursday": true,
	"friday": true, "saturday": true, "sunday": true, "last": true, "hours": true, "minutes": true, "days": true, "week": true,
	"latency": true, "storage": true, "please": true, "check": true, "investigate": true, "between": true, "around": true,
	"there": true, "still": true, "complain": true, "complaint": true, "very": true, "being": true, "seems": true,
	"problem": true, "issue": true, "high": true, "timeouts": true, "timeout": true, "times": true, "batch": true, "jobs": true,
	"running": true, "server": true, "servers": true, "database": true, "down": true, "down.": true}

var reWord = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_.:/-]{2,}`)

// objectsInText finds the objects a ticket names: each word that is not a
// common word is searched (at most 8 searches); a name typed in full wins,
// else up to 2 VMs that start with it ("payroll" -> payroll-app01).
func (s *Server) objectsInText(ctx context.Context, text string) []inv.Object {
	var out []inv.Object
	searches := 0
	seen := map[string]bool{}
	for _, w := range reWord.FindAllString(text, -1) {
		w = strings.TrimRight(w, ".:/-")
		lw := strings.ToLower(w)
		if len(w) < 4 || invStop[lw] || seen[lw] || regexp.MustCompile(`^\d+(:\d+)?(am|pm|h)?$`).MatchString(lw) || reDateWord.MatchString(lw) {
			continue
		}
		seen[lw] = true
		if searches++; searches > 8 {
			break
		}
		v, err := s.get(ctx, "/api/search", url.Values{"q": {w}, "limit": {"20"}})
		if err != nil {
			continue
		}
		hits := into[struct {
			Hits []struct{ Kind, Ref, Name, Where string }
		}](v)
		if hits == nil {
			continue
		}
		var exact, prefix []inv.Object
		for _, h := range hits.Hits {
			o := hitObject(h.Kind, h.Ref, h.Name)
			if o.Kind == "" {
				continue
			}
			if strings.EqualFold(h.Name, w) || strings.EqualFold(strings.TrimPrefix(h.Name, "naa."), strings.TrimPrefix(lw, "naa.")) {
				exact = append(exact, o)
			} else if o.Kind == "vm" && strings.HasPrefix(strings.ToLower(h.Name), lw) {
				prefix = append(prefix, o)
			}
		}
		if len(exact) > 0 {
			// A name in two vCenters (or two arrays) is two objects: look at
			// each, never at one picked for the ticket.
			out = append(out, exact[:min(len(exact), invSameName)]...)
		} else {
			out = append(out, prefix[:min(len(prefix), 2)]...)
		}
	}
	return out
}

// invSameName caps how many objects of one shared name a ticket brings in.
const invSameName = 4

// namedObjects is the object a request names. A VM or host given without its
// vCenter that exists in several is each of them (never one picked for the
// caller); with a vCenter, or when search finds no more than one, the one.
func (s *Server) namedObjects(ctx context.Context, kind, name, vc string) []inv.Object {
	one := []inv.Object{{Kind: kind, Name: name, VC: vc}}
	if vc != "" || (kind != "vm" && kind != "host") {
		return one
	}
	v, err := s.get(ctx, "/api/search", url.Values{"q": {name}, "limit": {"20"}})
	if err != nil {
		return one
	}
	hits := into[struct {
		Hits []struct{ Kind, Ref, Name string }
	}](v)
	if hits == nil {
		return one
	}
	var out []inv.Object
	for _, h := range hits.Hits {
		if h.Kind == kind && strings.EqualFold(h.Name, name) {
			if o := hitObject(h.Kind, h.Ref, h.Name); o.Kind != "" {
				out = append(out, o)
			}
		}
	}
	if len(out) < 2 {
		return one
	}
	return out[:min(len(out), invSameName)]
}

var reDateWord = regexp.MustCompile(`^20\d\d-\d\d-\d\d`)

func hitObject(kind, ref, name string) inv.Object {
	switch kind {
	case "vm", "host":
		vc, _, _ := strings.Cut(ref, "/")
		return inv.Object{Kind: kind, VC: vc, Name: name, Ref: kind + ":" + ref}
	case "device", "lun":
		naa := strings.TrimPrefix(ref, "/luns/")
		return inv.Object{Kind: "lun", Name: naa, Ref: "lun:" + naa, Link: ref}
	case "sg":
		u, _ := url.Parse(ref)
		g := name
		if u != nil && u.Query().Get("group") != "" {
			g = u.Query().Get("group")
		}
		return inv.Object{Kind: "sg", Name: g, Ref: "sg:" + g, Link: ref}
	case "switch":
		return inv.Object{Kind: "switch", Name: name, Ref: "switch:" + name, Link: ref}
	}
	return inv.Object{}
}

// object adds the evidence for one object.
func (p *packer) object(ctx context.Context, o inv.Object) {
	w := p.in.Window
	end := w.To
	if w.Focus != nil {
		end = minTime(w.To, w.Focus.Add(30*time.Minute))
	}
	cwin := contWindow(minDur(w.Duration(), 12*time.Hour))
	endArg := ""
	if !p.isNow || w.Focus != nil {
		endArg = end.UTC().Format(time.RFC3339)
	}
	switch o.Kind {
	case "vm":
		p.note("Reading the path of " + o.Name)
		p.elems["vm:"+o.VC+"/"+o.Name] = true
		link := "/vms/" + url.PathEscape(o.VC) + "/" + url.PathEscape(o.Name)
		// The path read in full (the tool's answer is cut at 48 KB for a VM with many paths).
		var groups [][2]string
		t0 := time.Now()
		e := inv.Evidence{Title: "Storage path of " + o.Name, Tool: "vm", Args: map[string]any{"name": o.Name, "vcenter": o.VC}, Link: link}
		vc, name, err := p.s.resolve(ctx, "vm", o.VC, o.Name)
		var v any
		if err == nil {
			v, err = p.s.get(ctx, "/api/vms/"+url.PathEscape(vc)+"/"+url.PathEscape(name), nil)
		}
		e.Ms = time.Since(t0).Milliseconds()
		if d := into[topology.VMDetail](v); err == nil && d != nil {
			o.VC = d.VC
			e.Lines = p.vmPathLines(d)
			groups = vmGroups(d)
			e.Link = "/vms/" + url.PathEscape(d.VC) + "/" + url.PathEscape(d.Name)
			p.add(e, v)
		} else {
			if err != nil {
				e.Error = err.Error()
			}
			p.add(e, nil)
		}
		if p.isNow {
			p.note("Diagnosing " + o.Name + " now")
			dv := p.get(ctx, "Diagnosis of "+o.Name+" (now)", "diagnose_vm", map[string]any{"name": o.Name, "vcenter": o.VC}, link, diagLines)
			if dg := into[Diagnosis](dv); dg != nil {
				p.diag = append(p.diag, dg)
			}
		}
		p.note("Latency of " + o.Name + " over the window")
		p.latency(ctx, "vm", o.Name, "write latency of VM "+o.Name, "max(sanset_vm_write_latency_ms"+vmSel(o.VC, o.Name)+")", link)
		for _, g := range groups[:min(len(groups), 2)] {
			p.latency(ctx, "sg", g[1], "write response time of storage group "+g[1]+" on "+g[0],
				fmt.Sprintf("max(sanset_powermax_storage_group_write_response_time{array=%q,id=%q})", g[0], g[1]), "/luns?group="+url.QueryEscape(g[0]+"/"+g[1]))
		}
		p.note("Who is hurting " + o.Name)
		cv := p.get(ctx, "Who is hurting "+o.Name, "who_is_hurting", map[string]any{"kind": "vm", "name": o.Name, "vcenter": o.VC, "window": cwin, "end": endArg}, link, contLines)
		if c := into[contentionResp](cv); c != nil {
			p.cont = append(p.cont, c)
		}
		p.changes(ctx, o.Name, map[string]any{"vm": o.Name, "vcenter": o.VC})
	case "host":
		p.elems["host:"+o.VC+"/"+o.Name] = true
		p.get(ctx, "ESXi host "+o.Name, "host", map[string]any{"name": o.Name, "vcenter": o.VC}, "/hosts/"+url.PathEscape(o.VC)+"/"+url.PathEscape(o.Name), hostLines)
		p.changes(ctx, o.Name, map[string]any{"host": o.Name, "vcenter": o.VC})
	case "lun":
		naa := o.Name
		p.elems["lun:"+naa] = true
		lv := p.get(ctx, "LUN "+naa, "lun", map[string]any{"naa": naa}, "/luns/"+naa, nil)
		if m, ok := lv.(map[string]any); ok {
			p.in.Evidence[len(p.in.Evidence)-1].Lines = lunLines(m)
		}
		p.changes(ctx, naa, map[string]any{"naa": naa})
		if strings.HasPrefix(naa, "naa.600a0980") {
			p.events(ctx, map[string]any{"naa": naa})
		}
	case "sg":
		array, sg, ok := strings.Cut(o.Name, "/")
		if !ok {
			return
		}
		p.elems["sg:"+o.Name] = true
		p.latency(ctx, "sg", sg, "write response time of storage group "+sg+" on "+array,
			fmt.Sprintf("max(sanset_powermax_storage_group_write_response_time{array=%q,id=%q})", array, sg), "/luns?group="+url.QueryEscape(o.Name))
		cv := p.get(ctx, "Who is hurting "+sg, "who_is_hurting", map[string]any{"kind": "sg", "array": array, "sg": sg, "window": cwin, "end": endArg}, "/luns?group="+url.QueryEscape(o.Name), contLines)
		if c := into[contentionResp](cv); c != nil {
			p.cont = append(p.cont, c)
		}
		p.changes(ctx, sg, map[string]any{"query": sg})
	case "switch":
		p.elems["switch:"+o.Name] = true
		p.changes(ctx, o.Name, map[string]any{"switch": o.Name})
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func minDur(a, b time.Duration) time.Duration { return min(a, b) }

// contWindow is the contention window that covers d.
func contWindow(d time.Duration) string {
	for _, w := range []struct {
		s string
		d time.Duration
	}{{"1h", time.Hour}, {"3h", 3 * time.Hour}, {"6h", 6 * time.Hour}} {
		if d <= w.d {
			return w.s
		}
	}
	return "12h"
}

func vmSel(vc, name string) string {
	return fmt.Sprintf("{vc=%q,vm=%q}", vc, name)
}

func vmGroups(d *topology.VMDetail) [][2]string {
	var out [][2]string
	seen := map[[2]string]bool{}
	for _, p := range d.Paths {
		for _, g := range p.StorageGroups {
			k := [2]string{p.Array, g}
			if p.Array != "" && !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

func (p *packer) vmPathLines(d *topology.VMDetail) []string {
	lines := []string{fmt.Sprintf("%s (vCenter %s) runs on ESXi %s, cluster %s, datastore %s", d.Name, d.VC, d.Host, cmpStr(d.Cluster, "none"), cmpStr(d.Datastore, "none"))}
	p.elems["host:"+d.VC+"/"+d.Host] = true
	if d.Cluster != "" {
		p.elems["cluster:"+d.VC+"/"+d.Cluster] = true
	}
	arrays, groups, ports, fe := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, x := range d.Paths {
		if x.Array != "" {
			arrays[x.Platform+" "+x.Array] = true
			p.elems["array:"+x.Array] = true
		}
		for _, g := range x.StorageGroups {
			groups[g] = true
			p.elems["sg:"+x.Array+"/"+g] = true
		}
		if x.Switch != "" {
			ports["fabric "+x.Fabric+" "+x.Switch+" "+x.SwitchPort] = true
			p.elems["switch:"+x.Switch] = true
			p.elems["port:"+x.Switch+"/"+x.SwitchPort] = true
		}
		for _, t := range x.Targets {
			if t.FEPort != "" {
				fe[t.FEPort] = true
			}
		}
		if x.NAA != "" {
			p.elems["lun:"+x.NAA] = true
		}
	}
	add := func(label string, m map[string]bool) {
		if len(m) == 0 {
			return
		}
		k := sortedKeys(m)
		more := ""
		if len(k) > 8 {
			more = fmt.Sprintf(" and %d more", len(k)-8)
			k = k[:8]
		}
		lines = append(lines, label+": "+strings.Join(k, ", ")+more)
	}
	add("Arrays", arrays)
	add("Storage groups", groups)
	add("Host switch ports", ports)
	add("Array front-end ports", fe)
	lines = append(lines, fmt.Sprintf("%d paths", len(d.Paths)))
	return lines
}

func diagLines(v any) []string {
	d := into[Diagnosis](v)
	if d == nil {
		return nil
	}
	lines := []string{"Verdict: " + d.Verdict.Title}
	if d.Verdict.Detail != "" {
		lines = append(lines, d.Verdict.Detail)
	}
	for _, h := range d.Hops {
		if len(h.Items) == 0 && h.Status == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s. %s", h.Layer, cmpStr(h.Status, "not checked"), h.Why))
	}
	return lines
}

func contLines(v any) []string {
	c := into[contentionResp](v)
	if c == nil {
		return nil
	}
	lines := []string{fmt.Sprintf("%s (%s, window %s ending %s)", c.Title, c.Verdict, c.Window, c.End.In(time.Local).Format("2006-01-02 15:04 MST"))}
	if c.Detail != "" {
		lines = append(lines, c.Detail)
	}
	for _, x := range c.Suspects[:min(len(c.Suspects), 3)] {
		lines = append(lines, fmt.Sprintf("%s (%s) rose %s, correlation %.2f, %.0f min before", x.Name, x.Shared, riseText(x.Rise), x.Corr, x.LeadMin))
	}
	return lines
}

func hostLines(v any) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	var lines []string
	for _, k := range []string{"Name", "Cluster", "VC"} {
		if s, ok := m[k].(string); ok && s != "" {
			lines = append(lines, k+": "+s)
		}
	}
	if l, ok := m["VMs"].([]any); ok {
		lines = append(lines, fmt.Sprintf("%d VMs", len(l)))
	}
	if l, ok := m["HBAs"].([]any); ok {
		lines = append(lines, fmt.Sprintf("%d HBAs", len(l)))
	}
	return lines
}

func lunLines(m map[string]any) []string {
	var lines []string
	for _, k := range []string{"NAA", "Kind", "Array", "Device", "Platform", "Datastore"} {
		if s, ok := m[k].(string); ok && s != "" {
			lines = append(lines, k+": "+s)
		}
	}
	return lines
}

// changes adds what changed on the object's path inside the window.
func (p *packer) changes(ctx context.Context, name string, a map[string]any) {
	w := p.in.Window
	since := "1h"
	for _, s := range []struct {
		s string
		d time.Duration
	}{{"1h", time.Hour}, {"6h", 6 * time.Hour}, {"24h", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}, {"30d", 30 * 24 * time.Hour}} {
		since = s.s
		if p.now.Sub(w.From) <= s.d {
			break
		}
	}
	a["since"], a["limit"] = since, 100
	v := p.get(ctx, "What changed on the path of "+name, "recent_changes", a, historyLink(since, a), nil)
	pg := into[topology.ChangePage](v)
	if pg == nil {
		return
	}
	var lines []string
	n := 0
	for _, c := range pg.Rows {
		at, err := time.Parse(time.RFC3339, c.At)
		since, _ := time.Parse(time.RFC3339, c.Since)
		if err != nil || at.Before(w.From) || !since.IsZero() && since.After(w.To) {
			continue
		}
		n++
		if len(lines) < 10 {
			lines = append(lines, fmt.Sprintf("%s %s %s: %s", p.clock(at), c.Kind, c.Action, clipText(c.Detail, 200)))
		}
	}
	p.chg += n
	e := &p.in.Evidence[len(p.in.Evidence)-1]
	if n == 0 {
		e.Lines = []string{"No change on this path in the window"}
	} else {
		e.Lines = append([]string{nOf(n, "change", "changes") + " on this path in the window"}, lines...)
	}
}

// historyLink is What changed filtered as recent_changes was: the object's
// path (related=, as the VM, host and LUN pages link it) or the text.
// The page offers 24h at the shortest.
func historyLink(since string, a map[string]any) string {
	q := url.Values{}
	if since == "1h" || since == "6h" {
		since = "24h"
	}
	q.Set("since", since)
	str := func(k string) string { s, _ := a[k].(string); return s }
	switch {
	case str("vm") != "" && str("vcenter") != "":
		q.Set("related", "vm:"+str("vcenter")+"/"+str("vm"))
	case str("host") != "" && str("vcenter") != "":
		q.Set("related", "host:"+str("vcenter")+"/"+str("host"))
	case str("vm") != "" || str("host") != "":
		q.Set("q", str("vm")+str("host"))
	case str("naa") != "":
		q.Set("related", "lun:"+toolNAA(str("naa")))
	case str("switch") != "":
		q.Set("related", "switch:"+str("switch"))
	case str("query") != "":
		q.Set("q", str("query"))
	}
	return "/history?" + q.Encode()
}

// events adds ONTAP EMS events inside the window.
func (p *packer) events(ctx context.Context, a map[string]any) {
	a["since"] = "7d"
	if p.now.Sub(p.in.Window.From) <= 24*time.Hour {
		a["since"] = "24h"
	}
	v := p.get(ctx, "ONTAP events", "ontap_events", a, "/history?kind=ems", nil)
	m, _ := v.(map[string]any)
	items, _ := m["items"].([]any)
	var lines []string
	for _, it := range items {
		e, _ := it.(map[string]any)
		at, _ := time.Parse(time.RFC3339, fmt.Sprint(e["at"]))
		if at.Before(p.in.Window.From) || at.After(p.in.Window.To) {
			continue
		}
		lines = append(lines, p.clock(at)+" "+fmt.Sprint(e["text"]))
	}
	if len(lines) == 0 {
		lines = []string{"No ONTAP event in the window"}
	}
	p.in.Evidence[len(p.in.Evidence)-1].Lines = lines[:min(len(lines), 10)]
}

// estate adds what is not about one object: incidents overlapping the
// window, odd ones out (now), and estate-wide changes when no object was found.
func (p *packer) estate(ctx context.Context) {
	w := p.in.Window
	if list, err := p.s.IncidentList(ctx); err == nil && p.s.Incidents != nil {
		var lines []string
		var ids []string
		for _, x := range list {
			end := p.now
			if x.End != nil {
				end = *x.End
			}
			if end.Before(w.From) || x.Start.After(w.To) || slices.Contains(p.in.Incidents, x.ID) {
				continue
			}
			if len(p.elems) > 0 && !incTouches(x, p.elems) {
				continue
			}
			ids = append(ids, x.ID)
			if len(lines) < 8 {
				lines = append(lines, fmt.Sprintf("%s %s on %s, %s to %s, %d VMs", x.ID, x.Name(), x.Element, p.clock(x.Start),
					map[bool]string{true: "open", false: p.clock(end)}[x.End == nil], x.Blast.VMs))
			}
		}
		if len(lines) == 0 {
			lines = []string{"No incident overlaps the window on these objects"}
			if len(p.in.Incidents) > 0 { // the one under investigation is left out of this list
				lines = []string{"No other incident overlaps the window on these objects"}
			}
		}
		p.add(inv.Evidence{Title: "Incidents in the window", Tool: "list_incidents", Link: "/incidents", Lines: lines}, ids)
		p.in.Incidents = append(p.in.Incidents, ids[:min(len(ids), 5)]...)
	}
	if p.isNow {
		p.note("Odd ones out among peers")
		v := p.get(ctx, "Odd ones out among peers (now)", "peer_outliers", map[string]any{}, "/neighbours", nil)
		if o := into[outliersResp](v); o != nil {
			var lines []string
			e := &p.in.Evidence[len(p.in.Evidence)-1]
			for _, x := range o.Outliers {
				if len(p.elems) > 0 && !outlierTouches(x, p.elems) {
					continue
				}
				if len(p.elems) > 0 { // only odd ones on these objects' paths count for the rules
					p.outl = append(p.outl, x)
				}
				if len(lines) < 6 {
					lines = append(lines, x.What)
				}
				// The first odd one's page (its host, its switch port); with
				// none, the shared array resources under stress.
				if e.Link == "/neighbours" && x.Link != "" {
					e.Link = x.Link
				}
			}
			if len(lines) == 0 {
				lines = []string{"No odd one out on these objects' peers"}
			}
			e.Lines = lines
		}
	}
	if len(p.in.Objects) == 0 {
		p.note("What changed anywhere in the window")
		p.changes(ctx, "the estate", map[string]any{})
	}
}

func incTouches(x *incidents.Incident, elems map[string]bool) bool {
	if elems[x.Element] {
		return true
	}
	for _, m := range x.Members {
		for _, e := range m.Subjects {
			if elems[e] {
				return true
			}
		}
		for _, e := range m.Elements {
			// Only a specific shared part counts (host, port, group, director, pool), as incidents group.
			kind, _, _ := strings.Cut(e, ":")
			if elems[e] && slices.Contains([]string{"host", "port", "sg", "director", "cluster", "pfpool", "aggr", "lun", "ds", "vm", "srdf"}, kind) {
				return true
			}
		}
	}
	return false
}

func outlierTouches(o PeerOutlier, elems map[string]bool) bool {
	toks := map[string]bool{}
	for _, t := range strings.FieldsFunc(o.Member+" "+o.Group, func(r rune) bool { return r == ' ' || r == ',' || r == '(' || r == ')' }) {
		toks[t] = true
	}
	for e := range elems {
		kind, key, _ := strings.Cut(e, ":")
		if !slices.Contains([]string{"host", "sg", "director", "array", "pfpool", "aggr"}, kind) {
			continue
		}
		last := key[strings.LastIndex(key, "/")+1:]
		if toks[key] || len(last) > 3 && toks[last] {
			return true
		}
	}
	return false
}

// winLatency is one latency over the window against the same hours a week before.
type winLatency struct {
	Kind           string // vm | sg
	Name           string
	Avg, Peak      float64
	PeakAt         time.Time
	WeekBefore     float64 // average over the same hours 7 days earlier (NaN: none)
	Points, Before int
}

// latency adds one series' average and peak over the window, against the
// same hours a week earlier (two query_range calls).
func (p *packer) latency(ctx context.Context, kind, name, what, q, link string) {
	w := p.in.Window
	e := inv.Evidence{Title: "Over the window: " + what, Tool: "query_range", Args: map[string]any{"query": q,
		"from": w.From.UTC().Format(time.RFC3339), "to": w.To.UTC().Format(time.RFC3339)}, Link: link}
	if p.s.Metrics == nil {
		e.Error = "no metrics store"
		p.add(e, nil)
		return
	}
	step := max(5*time.Minute, (w.Duration() / 120).Truncate(time.Minute))
	t0 := time.Now()
	cur, err := p.s.Metrics.QueryRange(ctx, q, w.From, w.To, step)
	if err != nil {
		e.Error = err.Error()
		p.add(e, nil)
		return
	}
	prev, prevErr := p.s.Metrics.QueryRange(ctx, q, w.From.In(time.Local).AddDate(0, 0, -7), w.To.In(time.Local).AddDate(0, 0, -7), step)
	e.Ms = time.Since(t0).Milliseconds()
	l := winLatency{Kind: kind, Name: name, WeekBefore: math.NaN()}
	sum := 0.0
	for _, s := range cur {
		for _, pt := range s.Points {
			if math.IsNaN(pt[1]) {
				continue
			}
			l.Points++
			sum += pt[1]
			if pt[1] > l.Peak {
				l.Peak, l.PeakAt = pt[1], time.Unix(int64(pt[0]), 0)
			}
		}
	}
	bs := 0.0
	for _, s := range prev {
		for _, pt := range s.Points {
			if !math.IsNaN(pt[1]) {
				l.Before++
				bs += pt[1]
			}
		}
	}
	if l.Points == 0 {
		e.Lines = []string{"No samples in the window"}
		p.add(e, map[string]any{"points": 0})
		return
	}
	l.Avg = sum / float64(l.Points)
	e.Lines = []string{fmt.Sprintf("Average %.1f ms, peak %.1f ms at %s", l.Avg, l.Peak, p.clock(l.PeakAt))}
	out := map[string]any{"avg_ms": invRound1(l.Avg), "peak_ms": invRound1(l.Peak), "peak_at": l.PeakAt.UTC().Format(time.RFC3339), "points": l.Points}
	if prevErr != nil {
		e.Lines = append(e.Lines, "Same hours a week before: not readable ("+clip(prevErr.Error(), 80)+")")
		out["week_before_error"] = prevErr.Error()
	} else if l.Before > 0 {
		l.WeekBefore = bs / float64(l.Before)
		e.Lines = append(e.Lines, fmt.Sprintf("Same hours a week before: average %.1f ms (x%.1f now)", l.WeekBefore, l.Avg/math.Max(l.WeekBefore, 0.01)))
		out["week_before_avg_ms"] = invRound1(l.WeekBefore)
	}
	p.lat = append(p.lat, l)
	p.add(e, out)
}

func invRound1(v float64) float64 { return math.Round(v*10) / 10 }

// rulesTree turns SANset's verdicts into hypotheses, with no model. Every
// status comes from a rule; Why repeats the rule's own words and numbers.
func (p *packer) rulesTree() (hyps []inv.Hypothesis, lead, conf string) {
	ev := func(tool string) []string {
		var ids []string
		for _, e := range p.in.Evidence {
			if e.Tool == tool && e.Error == "" {
				ids = append(ids, e.ID)
			}
		}
		return ids
	}
	type area struct {
		set    bool
		status string
		why    []string
		kids   []inv.Hypothesis
		ev     []string
	}
	areas := map[string]*area{}
	get := func(a string) *area {
		if areas[a] == nil {
			areas[a] = &area{status: inv.Unknown}
		}
		return areas[a]
	}
	mark := func(a *area, st string) {
		// supported beats unknown beats ruled out
		rank := map[string]int{inv.RuledOut: 0, inv.Unknown: 1, inv.Supported: 2}
		if !a.set || rank[st] > rank[a.status] {
			a.status, a.set = st, true
		}
	}
	hopArea := map[string]string{"vm": "host", "host-mp": "host", "host-port": "fabric", "array-port": "fabric", "flows": "fabric",
		"fe": "array", "group": "array", "pool": "array", "pf-volume": "array", "pf-pool": "array", "pf-disk": "array",
		"na-lun": "array", "na-node": "array", "na-where": "array", "na-events": "array"}
	diagEv := ev("diagnose_vm")
	for _, d := range p.diag {
		for _, h := range d.Hops {
			a := hopArea[h.Key]
			if a == "" || h.Status == "" {
				continue
			}
			// cause: the verdict's hop; suspect: off normal, maybe a victim;
			// confirms: this hop shows the time is spent elsewhere (the cause's hop).
			st := inv.Unknown
			switch h.Status {
			case "cause":
				st = inv.Supported
			case "ok", "confirms":
				st = inv.RuledOut
			}
			ar := get(a)
			mark(ar, st)
			ar.ev = diagEv
			ar.kids = append(ar.kids, inv.Hypothesis{Area: a, Title: h.Layer, Status: st, Why: h.Why, Evidence: diagEv, By: "rules"})
			if h.Status == "confirms" {
				if ca := causeArea(d, hopArea); ca != "" && h.Why != "" {
					get(ca).why = append(get(ca).why, h.Layer+": "+h.Why)
				}
			} else if st != inv.RuledOut && h.Why != "" {
				ar.why = append(ar.why, h.Layer+": "+h.Why)
			}
		}
	}
	contEv := ev("who_is_hurting")
	for _, c := range p.cont {
		switch c.Verdict {
		case "self":
			w := get("workload")
			mark(w, inv.Supported)
			w.why, w.ev = append(w.why, c.Title), contEv
		case "contention":
			a := get("array")
			mark(a, inv.Supported)
			a.why, a.ev = append(a.why, c.Title), append(a.ev, contEv...)
			w := get("workload")
			mark(w, inv.RuledOut)
			w.why, w.ev = append(w.why, "Its own load stayed flat while latency rose: "+c.Title), contEv
		case "steady":
			w := get("workload")
			mark(w, inv.RuledOut)
			w.why, w.ev = append(w.why, c.Title), contEv
		}
	}
	latEv := ev("query_range")
	for _, l := range p.lat {
		if math.IsNaN(l.WeekBefore) || p.diag != nil {
			continue
		}
		up := l.Avg / math.Max(l.WeekBefore, 0.01)
		if l.Kind == "sg" {
			a := get("array")
			if up >= 2 && l.Avg >= lim().SlowMs {
				mark(a, inv.Supported)
				a.why = append(a.why, fmt.Sprintf("%s averaged %.1f ms in the window, x%.1f the same hours a week before", l.Name, l.Avg, up))
			} else if up < 1.3 {
				mark(a, inv.RuledOut)
				a.why = append(a.why, fmt.Sprintf("%s averaged %.1f ms, as the same hours a week before (%.1f ms)", l.Name, l.Avg, l.WeekBefore))
			}
			a.ev = append(a.ev, latEv...)
		}
	}
	chgEv := ev("recent_changes")
	c := get("change")
	c.set = true
	if p.chg > 0 {
		c.status = inv.Unknown
		c.why = []string{nOf(p.chg, "configuration change", "configuration changes") + " on the path in the window; SANset cannot tell from rules alone whether one caused it"}
	} else if len(chgEv) > 0 {
		c.status = inv.RuledOut
		c.why = []string{"No configuration change on the path in the window (SANset compares hourly snapshots)"}
	}
	c.ev = chgEv
	outEv := ev("peer_outliers")
	for _, o := range p.outl {
		a := map[string]string{"host-storage": "host", "hba-crc": "fabric", "hba-util": "host", "fe-port": "array", "sds": "array"}[o.Kind]
		if a == "" {
			continue
		}
		ar := get(a)
		mark(ar, inv.Supported)
		ar.why, ar.ev = append(ar.why, o.What), append(ar.ev, outEv...)
	}
	titles := map[string]string{"array": "The array side (front end, group, pool)", "fabric": "The fabric (switch ports, links)",
		"host": "The host side (ESXi, HBAs, queues)", "workload": "The workload itself (its own I/O rose)", "change": "A configuration change"}
	n := 0
	for _, a := range inv.Areas {
		ar := areas[a]
		if ar == nil {
			continue
		}
		n++
		id := fmt.Sprintf("H%d", n)
		why := strings.Join(ar.why, "; ")
		if why == "" {
			switch ar.status {
			case inv.RuledOut:
				why = "Every check here is within its limits."
			default:
				why = "SANset has no data that shows it either way."
			}
		}
		hyps = append(hyps, inv.Hypothesis{ID: id, Area: a, Title: titles[a], Status: ar.status, Why: why, Evidence: uniqStrings(ar.ev), By: "rules"})
		for i, k := range ar.kids {
			k.ID, k.Parent = fmt.Sprintf("%s.%d", id, i+1), id
			hyps = append(hyps, k)
		}
	}
	// The leading cause: the diagnosis verdict, else who is hurting it, else the incident.
	conf = "low"
	for _, d := range p.diag {
		if d.Verdict.State == "cause" {
			lead = d.Verdict.Title
			conf = "medium"
			break
		}
	}
	for _, c := range p.cont {
		if c.Verdict == "self" || c.Verdict == "contention" {
			if lead == "" {
				lead = c.Title
			}
		}
	}
	if lead == "" {
		for _, e := range p.in.Evidence {
			if e.Tool == "incident" && len(e.Lines) > 0 {
				lead = e.Lines[0]
				break
			}
		}
	}
	if lead == "" {
		lead = "SANset's rules found no cause in this window"
	}
	return hyps, lead, conf
}

func uniqStrings(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// causeArea is the area of the diagnosis' cause hop ("" when none).
func causeArea(d *Diagnosis, hopArea map[string]string) string {
	for _, h := range d.Hops {
		if h.Status == "cause" {
			return hopArea[h.Key]
		}
	}
	return ""
}

// nOf is "1 change", "3 changes".
func nOf(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprint(n, " ", many)
}

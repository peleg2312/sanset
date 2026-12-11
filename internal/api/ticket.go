package api

// Ticket hand-off (docs/tickets.md): an incident, a setup check (or one of
// its findings), a VM's slow verdict or an investigation as a ticket the
// site's ticket system takes: a title and a plain-text body from a template
// with {placeholders} (api.ticket, Settings > Tickets), and the same facts
// as JSON with a stable schema (sanset.ticket/v1). SANset calls no ticket
// system: the page copies it to the clipboard or downloads it.
//
// GET /api/ticket?kind=incident|check|vm|investigation&id=...[&object=...]
// MCP: make_ticket.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/incidents"
	inv "github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/topology"
)

// TicketSchema names the JSON shape; a breaking change gets a new version.
const TicketSchema = "sanset.ticket/v1"

const (
	defaultTicketTitle = "[SANset] {severity}: {title}"
	defaultTicketBody  = `{summary}

Where:
{where}

Since: {since}

Evidence:
{evidence}

Suggested next step:
{next}

Assigned to: {assignee}

In SANset:
{links}

From SANset ({kind} {id}), read-only, {created}.`
)

// TicketObject is one object the ticket is about, named in full: a VM or
// host by vCenter and name, a storage group by array and name.
type TicketObject struct {
	Kind string // vm | host | lun | sg | array | switch | port | ...
	Name string // full name: vc/name, array/sg, switch/port
	Text string // how people read it: "VM ora01 in vcsa-prod-01"
	Link string `json:",omitempty"` // SANset URL
}

// TicketLink is one link back to SANset.
type TicketLink struct {
	Label, URL string
}

// Ticket is one ticket, rendered (Title, Body) and as facts.
type Ticket struct {
	Schema   string
	Kind     string // incident | check | vm | investigation
	ID       string
	Title    string // rendered from api.ticket.title
	Body     string // rendered from api.ticket.template
	Subject  string // what it is about, SANset's own words (the {title} placeholder)
	Severity string // crit | warn | info
	State    string // open | closed | done | failed | ...
	Summary  string
	Since    *time.Time `json:",omitempty"`
	Where    []TicketObject
	Evidence []string
	Next     []string
	Links    []TicketLink
	Assignee string `json:",omitempty"`
	Created  time.Time
}

var ticketConf atomic.Pointer[config.Ticket]

// SetTicket applies api.ticket (config reload, Settings).
func SetTicket(t config.Ticket) { ticketConf.Store(&t) }

func ticketNow() config.Ticket {
	if p := ticketConf.Load(); p != nil {
		return *p
	}
	return config.Ticket{}
}

var reTicketVar = regexp.MustCompile(`\{[a-z_]+\}`)

// TicketPlaceholders are the names a template may use.
var TicketPlaceholders = []string{"title", "kind", "id", "severity", "state", "summary", "where", "since", "evidence", "next", "links", "link", "assignee", "created"}

// render fills a template; unknown {names} stay as written.
func (t *Ticket) render(tpl string) string {
	list := func(l []string) string {
		if len(l) == 0 {
			return "- none"
		}
		return "- " + strings.Join(l, "\n- ")
	}
	var where, links []string
	for _, o := range t.Where {
		where = append(where, o.Text)
	}
	for _, l := range t.Links {
		links = append(links, l.Label+": "+l.URL)
	}
	since := "not known"
	if t.Since != nil {
		since = t.Since.Local().Format("2006-01-02 15:04 MST")
	}
	link := ""
	if len(t.Links) > 0 {
		link = t.Links[0].URL
	}
	sevWord := map[string]string{"crit": "Critical", "warn": "Warning", "info": "Info"}
	vals := map[string]string{
		"title": t.Subject, "kind": t.Kind, "id": t.ID, "severity": cmp.Or(sevWord[t.Severity], t.Severity, "Info"), "state": t.State,
		"summary": t.Summary, "where": list(where), "since": since, "evidence": list(t.Evidence), "next": list(t.Next),
		"links": list(links), "link": link, "assignee": cmp.Or(t.Assignee, "nobody yet"), "created": t.Created.Local().Format("2006-01-02 15:04 MST"),
	}
	return reTicketVar.ReplaceAllStringFunc(tpl, func(m string) string {
		if v, ok := vals[m[1:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// finish renders the title and body and makes the links absolute.
func (t *Ticket) finish(base string) *Ticket {
	c := ticketNow()
	base = strings.TrimRight(cmp.Or(strings.TrimSpace(c.BaseURL), base), "/")
	for i := range t.Links {
		t.Links[i].URL = base + t.Links[i].URL
	}
	for i := range t.Where {
		if t.Where[i].Link != "" {
			t.Where[i].Link = base + t.Where[i].Link
		}
	}
	t.Schema = TicketSchema
	t.Title = strings.TrimSpace(t.render(cmp.Or(c.Title, defaultTicketTitle)))
	t.Body = strings.TrimSpace(t.render(cmp.Or(c.Template, defaultTicketBody))) + "\n"
	if t.Evidence == nil {
		t.Evidence = []string{}
	}
	if t.Next == nil {
		t.Next = []string{}
	}
	if t.Where == nil {
		t.Where = []TicketObject{}
	}
	return t
}

// requestBase is the address the browser used: scheme and host.
func requestBase(r *http.Request) string {
	if r == nil || r.Host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

var errTicketKind = errors.New("kind: want incident, check, vm or investigation")

func (s *Server) ticket(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	t, err := s.makeTicket(r.Context(), q.Get("kind"), q.Get("id"), q.Get("object"), requestBase(r))
	var nf ticketNotFound
	switch {
	case errors.As(err, &nf):
		writeErr(w, http.StatusNotFound, err)
		return
	case errors.Is(err, errTicketKind), errors.Is(err, errTicketID):
		writeErr(w, http.StatusBadRequest, err)
		return
	case err != nil:
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	switch q.Get("format") {
	case "text", "txt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write([]byte(t.Title + "\n\n" + t.Body))
	default:
		writeJSON(w, t)
	}
}

type ticketNotFound string

func (e ticketNotFound) Error() string { return string(e) }

var errTicketID = errors.New("id is required")

// makeTicket builds one ticket; base starts its links ("" = relative).
func (s *Server) makeTicket(ctx context.Context, kind, id, object, base string) (*Ticket, error) {
	if id == "" {
		return nil, errTicketID
	}
	var t *Ticket
	var err error
	switch kind {
	case "incident":
		t, err = s.incidentTicket(ctx, id)
	case "check":
		t, err = s.checkTicket(ctx, id, object)
	case "vm":
		t, err = s.vmTicket(ctx, id)
	case "investigation":
		t, err = s.investigationTicket(ctx, id)
	default:
		return nil, errTicketKind
	}
	if err != nil {
		return nil, err
	}
	t.Kind, t.Created = kind, time.Now()
	return t.finish(base), nil
}

// elemKinds words an incident element's kind ("sg:000197900412/SG_ORA").
var elemKinds = map[string][2]string{
	"vm": {"vm", "VM"}, "host": {"host", "ESXi host"}, "cluster": {"cluster", "ESXi cluster"}, "lun": {"lun", "LUN"}, "ds": {"datastore", "Datastore"},
	"sg": {"sg", "Storage group"}, "director": {"director", "FE director"}, "array": {"array", "Array"}, "port": {"port", "Switch port"},
	"switch": {"switch", "Switch"}, "fabric": {"fabric", "Fabric"}, "fi": {"fi", "Fabric interconnect"}, "pfvol": {"pf-volume", "PowerFlex volume"},
	"pfpool": {"pf-pool", "PowerFlex pool"}, "pfsystem": {"pf-system", "PowerFlex system"}, "navol": {"netapp-volume", "NetApp volume"},
	"aggr": {"aggregate", "NetApp aggregate"}, "ontap": {"ontap", "ONTAP cluster"}, "pv": {"pv", "OpenShift PV"}, "ocp": {"ocp", "OpenShift cluster"},
	"vcenter": {"vcenter", "vCenter"}, "source": {"source", "Source"}, "rdfg": {"rdf-group", "SRDF group"},
}

func esc(v string) string { return url.PathEscape(v) }

// elemObject is an incident element as a ticket object, with its page.
func elemObject(el string) TicketObject {
	k, v, ok := strings.Cut(el, ":")
	if !ok {
		return TicketObject{Kind: "other", Name: el, Text: el}
	}
	w, known := elemKinds[k]
	if !known {
		w = [2]string{k, k}
	}
	o := TicketObject{Kind: w[0], Name: v, Text: w[1] + " " + v}
	a, b, two := strings.Cut(v, "/")
	switch k {
	case "vm":
		o.Text, o.Link = fmt.Sprintf("VM %s in vCenter %s", b, a), vmLink(a, b)
	case "host":
		o.Text, o.Link = fmt.Sprintf("ESXi host %s in vCenter %s", b, a), "/hosts/"+esc(a)+"/"+esc(b)
	case "ds":
		o.Text = fmt.Sprintf("Datastore %s in vCenter %s", b, a)
	case "cluster":
		o.Text = fmt.Sprintf("ESXi cluster %s in vCenter %s", b, a)
	case "sg":
		o.Text, o.Link = fmt.Sprintf("Storage group %s on array %s", b, a), "/luns?group="+url.QueryEscape(v)
	case "director":
		o.Text, o.Link = fmt.Sprintf("FE director %s on array %s", b, a), "/arrays/"+esc(a)
	case "array":
		o.Link = "/arrays/" + esc(v)
	case "lun":
		o.Link = "/luns/" + esc(v)
	case "switch":
		o.Link = "/fabric/" + esc(v)
	case "port":
		if two {
			o.Text, o.Link = fmt.Sprintf("Switch port %s on %s", b, a), "/fabric/"+esc(a)
		}
	case "pfpool", "pfvol", "navol", "aggr", "pv":
		if two {
			o.Text = fmt.Sprintf("%s %s on %s", w[1], b, a)
		}
	}
	return o
}

func (s *Server) incidentTicket(ctx context.Context, id string) (*Ticket, error) {
	d, err := s.Incident(ctx, id)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, ticketNotFound(fmt.Sprintf("no incident %q", id))
	}
	return incidentTicketOf(d, s.causeAssignee(d.Incident)), nil
}

// incidentTicketOf is the ticket of one incident. Pure, for tests.
func incidentTicketOf(d *IncidentDetail, assignee string) *Ticket {
	in := d.Incident
	t := &Ticket{ID: in.ID, Subject: d.Name, Severity: cmp.Or(in.Severity, "warn"), State: "open", Assignee: assignee}
	start := in.Start
	t.Since = &start
	lasted := fmt.Sprintf("open for %s", durText(time.Duration(d.Minutes)*time.Minute))
	if !d.Open {
		t.State, lasted = "closed", fmt.Sprintf("closed after %s", durText(time.Duration(d.Minutes)*time.Minute))
	}
	t.Summary = fmt.Sprintf("Incident %s: %s. %d signal%s, %s.", in.ID, d.Name, len(in.Members)+in.Dropped, plural(len(in.Members)+in.Dropped), lasted)
	if b := in.Blast; b.VMs+b.Hosts+b.PVs > 0 {
		t.Summary += fmt.Sprintf(" Storage path of %d VMs, %d ESXi hosts and %d OpenShift PVs runs through it.", b.VMs, b.Hosts, b.PVs)
	}
	t.Where = append(t.Where, elemObject(in.Element))
	seen := map[string]bool{in.Element: true}
	for _, m := range in.Members {
		subj := m.Subjects
		if len(subj) == 0 {
			subj = []string{m.Element}
		}
		for _, el := range subj {
			if el != "" && !seen[el] && len(t.Where) < 12 {
				seen[el] = true
				t.Where = append(t.Where, elemObject(el))
			}
		}
	}
	for _, m := range in.Members {
		line := m.Title
		if m.Detail != "" {
			line += ": " + m.Detail
		}
		state := "still active"
		if m.End != nil {
			state = "ended " + m.End.Local().Format("15:04")
		}
		t.Evidence = append(t.Evidence, fmt.Sprintf("%s (%s, from %s, %s)", line, m.Source, m.Start.Local().Format("Jan 2 15:04"), state))
		if len(t.Evidence) == 10 {
			break
		}
	}
	if len(in.Blast.SampleVMs) > 0 {
		t.Evidence = append(t.Evidence, "VMs affected, for example: "+strings.Join(in.Blast.SampleVMs[:min(5, len(in.Blast.SampleVMs))], ", "))
	}
	t.Links = []TicketLink{{"Incident", "/incidents/" + esc(in.ID)}}
	for _, m := range in.Members {
		if m.Link != "" && len(t.Links) < 4 && !slices.ContainsFunc(t.Links, func(l TicketLink) bool { return l.URL == m.Link }) {
			t.Links = append(t.Links, TicketLink{m.Title, m.Link})
		}
	}
	if len(in.Members) > 0 {
		lead := in.Members[0]
		for _, m := range in.Members {
			if m.Source == incidents.SrcRootCause {
				lead = m
				break
			}
		}
		t.Next = []string{fmt.Sprintf("Look at the leading signal first: %s.", lead.Title)}
		if lead.Link != "" {
			t.Next = append(t.Next, "Its page in SANset shows the numbers behind it: "+lead.Link)
		}
	}
	t.Next = append(t.Next, "In SANset, Investigate on the incident page tests the likely causes (array, fabric, host, workload, change) with evidence.")
	return t
}

// causeAssignee is who the incident's leading root cause is assigned to (triage).
func (s *Server) causeAssignee(in *incidents.Incident) string {
	tx, _ := s.triageNow()
	for _, m := range in.Members {
		if k, ok := strings.CutPrefix(m.Key, "rc:"); ok {
			if st := tx.state(causeTriageKey(k), nil, time.Now()); st != nil && st.Assignee != "" {
				return st.Assignee
			}
		}
	}
	return ""
}

func (s *Server) checkTicket(ctx context.Context, id, object string) (*Ticket, error) {
	var chk *topology.Check
	for i := range topology.Checks {
		if topology.Checks[i].ID == id {
			chk = &topology.Checks[i]
		}
	}
	if chk == nil {
		return nil, ticketNotFound(fmt.Sprintf("no check %q", id))
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	all, err := s.findings(ref.Snap, id)
	if err != nil {
		return nil, err
	}
	rules, tx, now := s.checkIgnores(), func() *triageIdx { x, _ := s.triageNow(); return x }(), time.Now()
	var fs []topology.Finding
	var assignee string
	for _, f := range all {
		if object != "" && f.Object != object {
			continue
		}
		if object == "" && ignoredBy(rules, f) != nil {
			continue
		}
		fs = append(fs, f)
		if st := tx.state(findingKey(f.Check, f.Object), findingObjects(f), now); st != nil && st.Assignee != "" && assignee == "" {
			assignee = st.Assignee
		}
	}
	if object != "" && len(fs) == 0 {
		return nil, ticketNotFound(fmt.Sprintf("check %s has no finding on %q", id, object))
	}
	return checkTicketOf(*chk, fs, object, assignee), nil
}

// checkTicketOf is the ticket of a check's findings (one, when object is
// set). Pure, for tests.
func checkTicketOf(c topology.Check, fs []topology.Finding, object, assignee string) *Ticket {
	t := &Ticket{ID: c.ID, Subject: c.Title, Severity: c.Severity, State: "open", Assignee: assignee}
	if object != "" {
		t.ID, t.Subject = c.ID+"|"+object, c.Title+": "+object
	}
	if len(fs) == 0 {
		t.State = "fixed"
	}
	t.Summary = fmt.Sprintf("SAN health check %q: %d object%s. %s", c.Title, len(fs), plural(len(fs)), c.Why)
	var first *time.Time
	for i, f := range fs {
		if at, err := time.Parse(time.RFC3339, f.FirstSeen); err == nil && (first == nil || at.Before(*first)) {
			first = &at
		}
		if i < 20 {
			o := TicketObject{Kind: "object", Name: f.Object, Text: f.Object}
			for _, r := range f.Refs {
				if x := elemObject(r); x.Link != "" || strings.Contains(r, "/") {
					o = x
					o.Name = f.Object
					break
				}
			}
			t.Where = append(t.Where, o)
			t.Evidence = append(t.Evidence, fmt.Sprintf("%s: %s (first seen %s)", f.Object, f.Detail, siteStamp(f.FirstSeen)))
		}
	}
	if len(fs) > 20 {
		t.Evidence = append(t.Evidence, fmt.Sprintf("and %d more on the check's page", len(fs)-20))
	}
	t.Since = first
	if c.Fix != "" {
		t.Next = []string{c.Fix}
	}
	link := "/checks?open=" + url.QueryEscape(c.ID)
	if object != "" {
		link += "&fq=" + url.QueryEscape(object)
	}
	t.Links = []TicketLink{{"Setup check", link}}
	return t
}

func (s *Server) vmTicket(ctx context.Context, id string) (*Ticket, error) {
	vc, name := splitVMKey(id)
	if vc == "" || name == "" {
		return nil, errors.New("id: want vcenter/vm")
	}
	if s.Metrics == nil {
		return nil, errNoMetrics
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	d, err := s.cachedDiagnosis(ref.Snap, ref.SHA, vc, name)
	if errors.Is(err, errNotFound) {
		return nil, ticketNotFound(fmt.Sprintf("no VM %s in vCenter %s", name, vc))
	}
	if err != nil {
		return nil, err
	}
	return vmTicketOf(d), nil
}

// vmTicketOf is the ticket of one VM's slow verdict. Pure, for tests.
func vmTicketOf(d *Diagnosis) *Ticket {
	v := d.Verdict
	t := &Ticket{ID: vmKey(d.VC, d.Name), Subject: fmt.Sprintf("VM %s (%s): %s", d.Name, d.VC, cmp.Or(v.Title, "no verdict")), State: v.State, Severity: "info"}
	if v.State == "cause" {
		t.Severity = "warn"
		if d.VM.Slow {
			t.Severity = "crit"
		}
	}
	t.Summary = strings.TrimSpace(v.Title + ". " + v.Detail)
	if v.WhereText != "" {
		t.Summary += " " + v.WhereText
	}
	t.Where = []TicketObject{elemObject("vm:" + vmKey(d.VC, d.Name))}
	for _, h := range d.Hops {
		if h.Status != "cause" && h.Status != "suspect" {
			continue
		}
		for _, it := range h.Items {
			if it.Status != "bad" && it.Status != "warn" {
				continue
			}
			txt := h.Layer + " " + it.Name
			if it.Sub != "" {
				txt += " (" + it.Sub + ")"
			}
			if it.Fabric != "" {
				txt += ", fabric " + it.Fabric
			}
			t.Where = append(t.Where, TicketObject{Kind: h.Key, Name: it.Name, Text: txt, Link: it.Link})
			if len(t.Where) >= 10 {
				break
			}
		}
	}
	num := func(p *float64) string {
		if p == nil {
			return "–"
		}
		return ms(*p)
	}
	if d.VM.WriteNow != nil {
		t.Evidence = append(t.Evidence, fmt.Sprintf("VM write latency now %s, normal %s, worst 15 min of 24 h %s (slow: %g ms and %g× normal)", num(d.VM.WriteNow), num(d.VM.WriteNormal), num(d.VM.WritePeak), d.SlowMs, d.SlowRatio))
	}
	if d.VM.ReadNow != nil {
		t.Evidence = append(t.Evidence, fmt.Sprintf("VM read latency now %s, normal %s", num(d.VM.ReadNow), num(d.VM.ReadNormal)))
	}
	t.Evidence = append(t.Evidence, v.Evidence...)
	for _, a := range v.Also {
		t.Evidence = append(t.Evidence, "Also off normal: "+a)
	}
	if v.Confidence != "" {
		t.Evidence = append(t.Evidence, "Confidence: "+v.Confidence)
	}
	t.Next = v.Next
	t.Links = []TicketLink{{"VM", vmLink(d.VC, d.Name)}}
	return t
}

func (s *Server) investigationTicket(ctx context.Context, id string) (*Ticket, error) {
	x, err := s.Investigation(ctx, id)
	if err != nil {
		return nil, err
	}
	if x == nil {
		return nil, ticketNotFound(fmt.Sprintf("no investigation %q", id))
	}
	return investigationTicketOf(x), nil
}

// investigationTicketOf is the ticket of one investigation. Pure, for tests.
func investigationTicketOf(x *inv.Investigation) *Ticket {
	t := &Ticket{ID: x.ID, Subject: x.Title, State: x.State, Severity: "info"}
	if x.LeadingCause != "" {
		t.Severity = "warn"
		t.Subject = x.Title + ": " + x.LeadingCause
	}
	from := x.Window.From
	if !from.IsZero() {
		t.Since = &from
	}
	t.Summary = strings.TrimSpace(cmp.Or(x.Summary, x.LeadingCause, "Investigation "+x.State+"."))
	if x.Confidence != "" {
		t.Summary += " Confidence: " + x.Confidence + "."
	}
	for _, o := range x.Objects {
		txt := o.Kind + " " + o.Name
		if o.VC != "" {
			txt += " in vCenter " + o.VC
		}
		t.Where = append(t.Where, TicketObject{Kind: o.Kind, Name: cmp.Or(o.Ref, o.Name), Text: txt, Link: o.Link})
	}
	for _, h := range x.Hypotheses {
		if h.Status == inv.Supported {
			t.Evidence = append(t.Evidence, "Supported: "+h.Title+": "+h.Why)
		}
	}
	for _, h := range x.Hypotheses {
		if h.Status == inv.RuledOut {
			t.Evidence = append(t.Evidence, "Ruled out: "+h.Title+": "+h.Why)
		}
	}
	for _, e := range x.Evidence {
		for _, l := range e.Lines {
			if len(t.Evidence) >= 15 {
				break
			}
			t.Evidence = append(t.Evidence, e.ID+" "+e.Title+": "+l)
		}
	}
	for _, u := range x.Unknowns {
		t.Evidence = append(t.Evidence, "Not known: "+u)
	}
	t.Next = x.NextSteps
	t.Links = []TicketLink{{"Investigation", "/investigations/" + esc(x.ID)}}
	for _, i := range x.Incidents {
		t.Links = append(t.Links, TicketLink{"Incident " + i, "/incidents/" + esc(i)})
	}
	return t
}

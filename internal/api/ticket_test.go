package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/incidents"
	inv "github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestTicketTemplate(t *testing.T) {
	defer SetTicket(config.Ticket{})
	since := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	mk := func() *Ticket {
		return &Ticket{Kind: "incident", ID: "INC-1", Subject: "Busy FE directors on 412", Severity: "crit", State: "open", Summary: "Two directors over 80%.",
			Since: &since, Where: []TicketObject{elemObject("sg:000197900412/SG_ORA")}, Evidence: []string{"FA-1D 91% busy"},
			Next: []string{"Move SG_BATCH off FA-1D"}, Links: []TicketLink{{"Incident", "/incidents/INC-1"}}, Created: since}
	}
	tk := mk().finish("https://sanset.lab")
	if tk.Title != "[SANset] Critical: Busy FE directors on 412" || tk.Schema != TicketSchema {
		t.Errorf("title %q", tk.Title)
	}
	for _, want := range []string{"Two directors over 80%.", "- Storage group SG_ORA on array 000197900412", "- FA-1D 91% busy", "- Move SG_BATCH off FA-1D",
		"- Incident: https://sanset.lab/incidents/INC-1", "Assigned to: nobody yet", "From SANset (incident INC-1)"} {
		if !strings.Contains(tk.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, tk.Body)
		}
	}
	if tk.Where[0].Link != "https://sanset.lab/luns?group=000197900412%2FSG_ORA" {
		t.Errorf("where link %q", tk.Where[0].Link)
	}
	// The site's own format; base_url wins over the browser's address; unknown names stay.
	SetTicket(config.Ticket{Title: "SAN {id} {title}", Template: "Sev={severity}|{link}|{nope}|{where}", BaseURL: "https://sanset.example.local/"})
	tk = mk().finish("http://10.0.0.5:8081")
	if tk.Title != "SAN INC-1 Busy FE directors on 412" || tk.Body != "Sev=Critical|https://sanset.example.local/incidents/INC-1|{nope}|- Storage group SG_ORA on array 000197900412\n" {
		t.Errorf("custom: %q %q", tk.Title, tk.Body)
	}
	b, _ := json.Marshal(tk)
	for _, k := range []string{`"Schema":"sanset.ticket/v1"`, `"Kind":"incident"`, `"Where":[{"Kind":"sg","Name":"000197900412/SG_ORA"`, `"Evidence":["FA-1D 91% busy"]`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("json lacks %s: %s", k, b)
		}
	}
}

func TestElemObject(t *testing.T) {
	for _, c := range []struct{ el, text, link string }{
		{"vm:vc1/ora01", "VM ora01 in vCenter vc1", "/vms/vc1/ora01"},
		{"host:vc2/esx 01", "ESXi host esx 01 in vCenter vc2", "/hosts/vc2/esx%2001"},
		{"port:mds-a1/fc1/5", "Switch port fc1/5 on mds-a1", "/fabric/mds-a1"},
		{"array:000197900412", "Array 000197900412", "/arrays/000197900412"},
		{"weird", "weird", ""},
	} {
		if o := elemObject(c.el); o.Text != c.text || o.Link != c.link {
			t.Errorf("%s: %+v", c.el, o)
		}
	}
}

func TestTicketsOf(t *testing.T) {
	start := time.Now().Add(-40 * time.Minute)
	in := &incidents.Incident{ID: "INC-9", Title: "Busy FE directors", Element: "array:000197900412", Severity: "crit", Start: start,
		Members: []incidents.Signal{
			{Key: "grafana:x", Source: incidents.SrcGrafana, Title: "VMDiskLatencyHigh: ora01", Element: "vm:vc1/ora01", Start: start},
			{Key: "rc:director:000197900412", Source: incidents.SrcRootCause, Title: "Busy FE directors on 000197900412", Detail: "FA-1D 91%", Link: "/arrays/000197900412", Element: "array:000197900412", Start: start.Add(8 * time.Minute)},
		},
		Blast: incidents.Blast{VMs: 120, Hosts: 8, SampleVMs: []string{"vc1/ora01"}}}
	tk := incidentTicketOf(&IncidentDetail{Incident: in, Open: true, Minutes: 40, Name: in.Title}, "storage-team").finish("")
	if !strings.Contains(tk.Summary, "120 VMs") || len(tk.Where) != 2 || tk.Where[1].Text != "VM ora01 in vCenter vc1" || !strings.Contains(tk.Next[0], "Busy FE directors on 000197900412") ||
		tk.Assignee != "storage-team" || !strings.Contains(tk.Body, "FA-1D 91%") || tk.Since == nil {
		t.Errorf("incident: %+v", tk)
	}
	c := topology.Check{ID: "host_one_fabric", Title: "Host reaches one fabric only", Severity: "crit", Why: "Losing that fabric cuts the host off.", Fix: "Bring the other HBA back."}
	fs := []topology.Finding{{Check: c.ID, Object: "cl1/esx01", Detail: "logged in on fabric A only (2 HBAs)", FirstSeen: "2026-12-01T10:00:00Z", Refs: []string{"host:vc1/esx01"}}}
	tk = checkTicketOf(c, fs, "cl1/esx01", "").finish("")
	if tk.ID != "host_one_fabric|cl1/esx01" || tk.Where[0].Link != "/hosts/vc1/esx01" || tk.Where[0].Name != "cl1/esx01" || tk.Next[0] != c.Fix || tk.Since == nil {
		t.Errorf("check: %+v", tk)
	}
	d := &Diagnosis{VC: "vc1", Name: "ora01", SlowMs: 5, SlowRatio: 2, VM: DiagVM{WriteNow: f64(14), WriteNormal: f64(2), Slow: true},
		Verdict: Verdict{State: "cause", Title: "The array's front end is busy", Detail: "FA-1D at 91%.", Next: []string{"Check FA-1D"}, Evidence: []string{"FA-1D 91% busy"}},
		Hops:    []DiagHop{{Key: "fe", Layer: "FE director", Status: "cause", Items: []DiagItem{{Name: "FA-1D", Sub: "000197900412", Status: "bad", Link: "/arrays/000197900412"}}}}}
	tk = vmTicketOf(d).finish("")
	if tk.Severity != "crit" || tk.ID != "vc1/ora01" || len(tk.Where) != 2 || !strings.Contains(tk.Evidence[0], "now 14.0 ms, normal 2.0 ms") || tk.Next[0] != "Check FA-1D" {
		t.Errorf("vm: %+v", tk)
	}
	x := &inv.Investigation{ID: "INV-1", Title: "payroll slow", State: inv.Done, LeadingCause: "busy FE director", Window: inv.Window{From: start, To: time.Now()},
		Objects:    []inv.Object{{Kind: "vm", Name: "pay01", VC: "vc2", Link: "/vms/vc2/pay01"}},
		Hypotheses: []inv.Hypothesis{{Title: "Array front end", Status: inv.Supported, Why: "FA-1D 91%"}, {Title: "Fabric", Status: inv.RuledOut, Why: "no TxWait"}},
		NextSteps:  []string{"Spread SG_BATCH"}, Incidents: []string{"INC-9"}}
	tk = investigationTicketOf(x).finish("")
	if tk.Subject != "payroll slow: busy FE director" || tk.Where[0].Text != "vm pay01 in vCenter vc2" || len(tk.Evidence) != 2 || len(tk.Links) != 2 {
		t.Errorf("investigation: %+v", tk)
	}
}

func TestSetTicketSection(t *testing.T) {
	ov := &config.Overlay{}
	before := &config.Config{}
	what, err := setTicketSection(ov, json.RawMessage(`{"title":"`+defaultTicketTitle+`","template":"{summary}","base_url":"https://sanset.lab/"}`), false, before)
	if err != nil || ov.Ticket == nil || ov.Ticket.Title != "" || ov.Ticket.BaseURL != "https://sanset.lab" || !strings.Contains(what, "body") {
		t.Fatalf("%q %v %+v", what, err, ov.Ticket)
	}
	if _, err := setTicketSection(ov, json.RawMessage(`{"base_url":"ftp://x"}`), false, before); err == nil {
		t.Error("ftp base URL accepted")
	}
	if _, err := setTicketSection(ov, json.RawMessage(`{"color":"red"}`), false, before); err == nil {
		t.Error("unknown field accepted")
	}
	if what, _ := setTicketSection(ov, nil, true, before); ov.Ticket != nil || what == "" {
		t.Error("reset")
	}
}

// TestDemoTickets: tickets for a demo incident, check finding and slow VM
// over HTTP; unknown ids are 404, a bad kind 400.
func TestDemoTickets(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	srv, h := demoReportServer(t)
	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 || len(est.Slow) == 0 {
		t.Fatalf("estate: %d", code)
	}
	list, err := srv.IncidentList(t.Context())
	if err != nil || len(list) == 0 {
		t.Fatalf("incidents: %v", err)
	}
	var tk Ticket
	if code := get(t, h, "/api/ticket?kind=incident&id="+list[0].ID, &tk); code != 200 || tk.ID != list[0].ID || len(tk.Where) == 0 || !strings.Contains(tk.Body, "/incidents/"+list[0].ID) {
		t.Errorf("incident: %d %+v", code, tk)
	}
	ref, _ := srv.Snaps.Acquire()
	fs, err := ref.Snap.Findings(t.Context(), "")
	ref.Release()
	if err != nil || len(fs) == 0 {
		t.Fatalf("findings: %v", err)
	}
	f := fs[0]
	tk = Ticket{}
	if code := get(t, h, "/api/ticket?kind=check&id="+f.Check+"&object="+url.QueryEscape(f.Object), &tk); code != 200 || len(tk.Evidence) != 1 || !strings.Contains(tk.Evidence[0], f.Detail) {
		t.Errorf("check: %d %+v", code, tk)
	}
	if code := get(t, h, "/api/ticket?kind=check&id="+f.Check, &tk); code != 200 || len(tk.Where) == 0 {
		t.Errorf("whole check: %d", code)
	}
	v := est.Slow[0]
	tk = Ticket{}
	if code := get(t, h, "/api/ticket?kind=vm&id="+url.QueryEscape(v.VC+"/"+v.Name), &tk); code != 200 || tk.Where[0].Name != v.VC+"/"+v.Name || len(tk.Evidence) == 0 || len(tk.Next) == 0 {
		t.Errorf("vm: %d %+v", code, tk)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/ticket?kind=vm&format=text&id="+url.QueryEscape(v.VC+"/"+v.Name), nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "[SANset] ") || !strings.Contains(rec.Body.String(), "http://example.com/vms/") {
		t.Errorf("text: %d %s", rec.Code, rec.Body.String())
	}
	for path, want := range map[string]int{
		"/api/ticket?kind=incident&id=INC-none": 404, "/api/ticket?kind=vm&id=vcx/none": 404, "/api/ticket?kind=pizza&id=1": 400,
		"/api/ticket?kind=check&id=no_such": 404, "/api/ticket?kind=incident": 400, "/api/ticket?kind=investigation&id=x": 404,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d (%s)", path, rec.Code, want, rec.Body.String())
		}
	}
}

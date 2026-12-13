package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestIncidentsDemo: on the demo estate the planted busy front end becomes
// an incident on its array, a Grafana alert for one of its VMs joins it,
// and the webhook wants its token.
func TestIncidentsDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	store := &MemStore{}
	ic := &IncidentConf{Engine: &incidents.Engine{Store: store, Self: "api-0", ReadEvery: time.Nanosecond}, Tokens: []string{"s3cret"},
		Seed: e.IncidentHistory(time.Now())}
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Incidents: ic}
	h := srv.Handler()
	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 || len(est.Causes) == 0 {
		t.Fatalf("estate: %d", code)
	}
	if err := srv.incidentCycle(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var list incidentsResp
	if code := get(t, h, "/api/incidents?state=open", &list); code != 200 || list.Open == 0 {
		t.Fatalf("incidents: %d %+v", code, list)
	}
	// The demo's history: closed incidents on unis02's array, a host and a PowerFlex pool.
	var closed incidentsResp
	get(t, h, "/api/incidents?state=closed", &closed)
	kinds := map[string]int{}
	for _, r := range closed.Incidents {
		kinds[strings.SplitN(r.Element, ":", 2)[0]] = r.Signals
	}
	if kinds["array"] != 2 || kinds["host"] != 2 || kinds["pfpool"] != 2 {
		t.Errorf("demo history: %+v", closed.Incidents)
	}
	top := est.Causes[0] // the busy front end
	var lead *IncidentRow
	for i, r := range list.Incidents {
		// The cause's own incident: the array's planted Unisphere alert
		// (director FA-2D offline, started long before) is one of its own.
		if r.Sources["rootcause"] == 0 {
			continue
		}
		if strings.HasSuffix(r.Element, top.Array) || strings.HasPrefix(r.Element, "director:"+top.Array) {
			lead = &list.Incidents[i]
		}
	}
	if lead == nil || lead.VMs == 0 || lead.Hosts == 0 || lead.Severity != "crit" {
		t.Fatalf("no incident for %s: %+v", top.Key, list.Incidents)
	}

	// A Grafana alert on one of its slow VMs joins it.
	vc, name, _ := strings.Cut(top.VMs[0], "/")
	body := `{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"VMDiskLatency","vm":"` + name + `","vc":"` + vc + `"},` +
		`"annotations":{"summary":"disk latency high"},"startsAt":"` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339) + `","fingerprint":"f1"}]}`
	post := func(tok string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/alerts/grafana", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json") // as Grafana sends it
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := post(""); c != 401 {
		t.Fatalf("no token: %d", c)
	}
	if c := post("s3cret"); c != 200 {
		t.Fatalf("webhook: %d", c)
	}
	var d IncidentDetail
	if code := get(t, h, "/api/incidents/"+lead.ID, &d); code != 200 {
		t.Fatalf("detail: %d", code)
	}
	found := false
	for _, m := range d.Members {
		found = found || m.Key == "grafana:f1" && m.Element == "vm:"+top.VMs[0]
	}
	if !found {
		t.Fatalf("alert did not join %s: %+v", lead.ID, d.Members)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if b := rec.Body.String(); !strings.Contains(b, `sanset_incident_open{incident="`+lead.ID) || !strings.Contains(b, `sanset_incident_vm{incident="`+lead.ID) {
		t.Fatalf("metrics lack the incident")
	}
	if code := get(t, h, "/api/incidents/nope", nil); code != 404 {
		t.Fatalf("unknown id: %d", code)
	}
}

func TestAlertElements(t *testing.T) {
	s, err := topology.Open(fixtureDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	idx, err := s.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	vms, _, _ := idx.Blast([]string{"vcenter:" + idx.VMs[0].VC})
	v := vms[0]
	cases := []struct {
		labels map[string]string
		want   string
	}{
		{map[string]string{"vm": v.Name, "vc": v.VC}, "vm:" + v.VC + "/" + v.Name},
		{map[string]string{"host": v.Host, "vc": v.VC}, "host:" + v.VC + "/" + v.Host},
		{map[string]string{"vc": v.VC}, "vcenter:" + v.VC},
		{map[string]string{"alertname": "X", "array": "nope"}, ""},
	}
	for _, c := range cases {
		if got, _ := alertElements(c.labels, idx); got != c.want {
			t.Errorf("%v: got %q, want %q", c.labels, got, c.want)
		}
	}
}

// TestRemapAlertsAfterTopology: an alert that came before the topology is
// filed under its name; the next cycle maps it by its stored labels.
func TestRemapAlertsAfterTopology(t *testing.T) {
	s, err := topology.Open(fixtureDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	idx, err := s.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	vms, _, _ := idx.Blast([]string{"vcenter:" + idx.VMs[0].VC})
	v := vms[0]
	now := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	a := incidents.GrafanaAlert{Status: "firing", Labels: map[string]string{"alertname": "VMDiskLatencyHigh", "vm": v.Name, "vc": v.VC}, StartsAt: now, Fingerprint: "f1"}
	st := &incidents.State{}
	incidents.Apply(st, now, incidents.Observation{Alerts: []incidents.Signal{alertSignal(a, nil, now)}}, incidents.Params{})
	if st.Incidents[0].Element != "alert:VMDiskLatencyHigh" {
		t.Fatalf("before topology: %s", st.Incidents[0].Element)
	}
	re := remapAlerts(st, idx)
	if len(re) != 1 || re[0].Element != "vm:"+v.VC+"/"+v.Name {
		t.Fatalf("remap: %+v", re)
	}
	incidents.Apply(st, now.Add(2*time.Minute), incidents.Observation{Remap: re}, incidents.Params{})
	if len(st.Incidents) != 1 || st.Incidents[0].Element != "vm:"+v.VC+"/"+v.Name || remapAlerts(st, idx) != nil {
		t.Fatalf("after: %+v", st.Incidents[0])
	}
}

// TestIncidentStoreConflictRetries: a write between read and write (another
// replica's cycle or webhook) is a conflict the engine retries, not an
// error (the settings stores' conflict was reworded and no longer matched).
func TestIncidentStoreConflictRetries(t *testing.T) {
	if !incidents.IsConflict(ErrSettingsConflict) || !incidents.IsConflict(fmt.Errorf("saving: %w", ErrSettingsConflict)) {
		t.Fatal("ErrSettingsConflict is not a conflict for the incident engine")
	}
	fs := &FileStore{Path: filepath.Join(t.TempDir(), "incidents.state")}
	other := &FileStore{Path: fs.Path}
	e := &incidents.Engine{Store: fs, Self: "api-0"}
	calls := 0
	_, err := e.Update(context.Background(), func(st *incidents.State) (bool, error) {
		calls++
		if calls == 1 { // another replica writes meanwhile
			_, ver, _ := other.Read(context.Background())
			b, _ := incidents.Encode(&incidents.State{Owner: "api-1"})
			if _, err := other.Write(context.Background(), b, ver); err != nil {
				t.Fatal(err)
			}
		}
		st.Computed = time.Unix(1, 0)
		return true, nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("err %v after %d tries", err, calls)
	}
}

// TestWebhookAuthSchemes: Bearer in any case, basic auth and a bare token
// pass; a wrong scheme or token does not. Alert times are kept in UTC.
func TestWebhookAuthSchemes(t *testing.T) {
	ic := &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "api-0", ReadEvery: time.Nanosecond}, Tokens: []string{"s3cret"}}
	srv := &Server{Snaps: &Snapshots{}, Incidents: ic}
	h := srv.Handler()
	body := `{"alerts":[{"status":"firing","labels":{"alertname":"X"},"startsAt":"2026-12-08T09:18:00+02:00","fingerprint":"tz"}]}`
	for auth, want := range map[string]int{
		"Bearer s3cret": 200, "bearer s3cret": 200, "BEARER  s3cret ": 200, "s3cret": 200,
		"Basic " + base64.StdEncoding.EncodeToString([]byte("grafana:s3cret")): 200,
		"Token s3cret": 401, "Bearer nope": 401, "": 401,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/alerts/grafana", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%q: %d, want %d", auth, rec.Code, want)
		}
	}
	st, _ := ic.Engine.Get(context.Background())
	if len(st.Incidents) != 1 || st.Incidents[0].Start.Location() != time.UTC || !strings.HasPrefix(st.Incidents[0].ID, "INC-20261208-0718-") {
		t.Fatalf("%+v", st.Incidents)
	}
}

func TestSortIncidentRows(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	base := []IncidentRow{
		{ID: "a", Title: "Bravo", Element: "port:x", Start: t0.Add(2 * time.Hour), Minutes: 5, VMs: 1, Signals: 3},
		{ID: "b", Title: "alpha", Element: "sg:y", Start: t0, Minutes: 90, VMs: 10, Hosts: 2, Signals: 1},
		{ID: "c", Title: "Charlie", Element: "array:z", Start: t0.Add(time.Hour), Minutes: 30, PVs: 4, Signals: 3},
	}
	for _, tc := range []struct{ sort, want string }{
		{"", "abc"},
		{"nope", "abc"},
		{"start", "bca"},
		{"-start", "acb"},
		{"-minutes", "bca"},
		{"-blast", "bca"},
		{"-signals", "acb"},
		{"title", "bac"},
		{"where", "cab"},
	} {
		rows := slices.Clone(base)
		sortIncidentRows(rows, tc.sort)
		got := ""
		for _, r := range rows {
			got += r.ID
		}
		if got != tc.want {
			t.Errorf("sort %q: %s, want %s", tc.sort, got, tc.want)
		}
	}
}

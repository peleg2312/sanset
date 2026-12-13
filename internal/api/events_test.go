package api

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/events"
)

func sampleEvents() *events.Sample {
	return &events.Sample{E: events.SampleEstate{
		Hosts: []events.SampleHost{
			{Name: "esx-qf.corp.local", Devices: []string{"naa.60000970000197900123533030303141"}},
			{Name: "esx-dead", Devices: []string{"naa.60000970000197900123533030303142"}},
			{Name: "esx-03"}, {Name: "esx-04"},
		},
		Switches: []string{"mds-a1", "mds-b1"},
		Ports:    []string{"fc1/12", "fc1/2", "fc1/3", "fc1/4", "fc1/5", "fc1/6", "fc1/7", "fc1/8"},
		FIs:      []string{"fi-a"},
	}}
}

// labelModel labels every pattern it is given.
type labelModel struct{ fakeModel }

func (*labelModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	if tool.Name != "label_patterns" {
		return nil, errors.New("unexpected tool")
	}
	var items []any
	for i := 1; strings.Contains(prompt, "\n"+strconv.Itoa(i)+". ") || strings.HasPrefix(prompt, strconv.Itoa(i)+". "); i++ {
		items = append(items, map[string]any{"n": float64(i), "label": "label " + strconv.Itoa(i), "why": "because"})
	}
	return map[string]any{"items": items}, nil
}

func TestEventsEndpoints(t *testing.T) {
	off := (&Server{}).Handler()
	var r eventsResp
	if code := get(t, off, "/api/events", &r); code != 200 || r.Configured || r.Help == "" {
		t.Fatalf("off: %d %+v", code, r)
	}

	s := &Server{Events: sampleEvents()}
	h := s.Handler()
	if code := get(t, h, "/api/events?since=24h", &r); code != 200 || !r.Configured {
		t.Fatalf("%d %+v", code, r)
	}
	if r.Totals[events.KQueueFull] != 75 || r.Totals[events.KPMON] != 10 || len(r.Devices) < 3 || r.Devices[0].Host != "esx-dead" || r.Devices[2].Host != "esx-qf.corp.local" {
		t.Fatalf("totals %v devices %+v", r.Totals, r.Devices[:1])
	}
	if i := slices.IndexFunc(r.Ports, func(p events.PortRow) bool { return events.StallCount(p.Counts) == 0 }); events.StallCount(r.Ports[0].Counts) == 0 || i < 0 || r.Ports[i].Switch != "mds-a1" || r.Ports[i].Port != "fc1/12" {
		t.Fatalf("ports %+v", r.Ports)
	}
	if code := get(t, h, "/api/events?host=esx-qf&kind=queue-full&since=1h&limit=5", &r); code != 200 || r.RecentN != 15 || len(r.Recent) != 5 {
		t.Fatalf("filtered: %d recent %d/%d", code, len(r.Recent), r.RecentN)
	}
	if code := get(t, h, "/api/events?switch=mds-a1&kind=zone-change&since=7d", &r); code != 200 || r.Totals[events.KZoneChange] != 1 {
		t.Fatalf("zone changes 7d: %v", r.Totals)
	}
	if code := get(t, h, "/api/events?since=30d", nil); code != 400 {
		t.Fatalf("since 30d: %d", code)
	}

	var p patternsResp
	if code := get(t, h, "/api/events/patterns", &p); code != 200 || len(p.Patterns) == 0 || p.Model != "" {
		t.Fatalf("patterns: %d %+v", code, p)
	}
	for _, x := range p.Patterns {
		if x.Label != "" {
			t.Fatalf("label without a model: %+v", x)
		}
	}
	// With a model: labels, same numbers.
	s2 := &Server{Events: sampleEvents(), AI: NewAssistant(&labelModel{})}
	h2 := s2.Handler()
	var p2 patternsResp
	if code := get(t, h2, "/api/events/patterns", &p2); code != 200 || p2.Model != "fake" || len(p2.Patterns) != len(p.Patterns) {
		t.Fatalf("labelled: %d %+v", code, p2.Notes)
	}
	for i := range p2.Patterns {
		if p2.Patterns[i].Label == "" || p2.Patterns[i].Hits != p.Patterns[i].Hits {
			t.Fatalf("pattern %d: %+v vs %+v", i, p2.Patterns[i], p.Patterns[i])
		}
	}
}

// downStore fails every read.
type downStore struct{ n int }

func (d *downStore) Events(context.Context, time.Time, time.Time, int) ([]events.Line, error) {
	d.n++
	return nil, errors.New("connection refused")
}
func (d *downStore) Templates(context.Context, time.Time, time.Time, int) ([]events.Line, error) {
	return nil, errors.New("connection refused")
}

func TestEventsDownIsQuiet(t *testing.T) {
	st := &downStore{}
	h := (&Server{Events: st}).Handler()
	var r eventsResp
	for i := 0; i < 3; i++ {
		if code := get(t, h, "/api/events", &r); code != 200 || !strings.Contains(r.Error, "connection refused") && !strings.Contains(r.Error, "a minute ago") {
			t.Fatalf("%d %+v", code, r)
		}
	}
	if st.n != 1 {
		t.Fatalf("a down VictoriaLogs was asked %d times in a minute", st.n)
	}
	var p patternsResp
	if code := get(t, h, "/api/events/patterns", &p); code != 200 || p.Error == "" {
		t.Fatalf("patterns: %d %+v", code, p)
	}
}

func TestBriefLogs(t *testing.T) {
	now := time.Now()
	st := sampleEvents()
	st.Now = func() time.Time { return now }
	lines, _ := st.Events(context.Background(), now.Add(-24*time.Hour), now, 20000)
	in := &briefIn{from: now.Add(-12 * time.Hour), to: now, logs: events.Build(lines, now.Add(-24*time.Hour), now, 20000),
		patterns: &patternsResp{Patterns: []events.Pattern{{Kind: "new"}, {Kind: "spike"}}}}
	var notes []string
	items := briefLogs(in, &notes)
	var txt []string
	for _, it := range items {
		txt = append(txt, it.Level+" "+it.Text+" "+it.Link)
	}
	all := strings.Join(txt, "\n")
	for _, want := range []string{"crit esx-dead:", "esx-qf.corp.local: 75 QUEUE FULL from 1 device", "mds-a1 fc1/12: 10 port-monitor trips", "1 new log pattern, 1 spiking"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	b := &Brief{Logs: items}
	if md := b.Markdown(); !strings.Contains(md, "## From the logs") {
		t.Error("markdown has no logs section")
	}
	in2 := &briefIn{logsErr: errors.New("down")}
	if briefLogs(in2, &notes); len(notes) != 1 {
		t.Errorf("notes %v", notes)
	}
}

// Device rows carry the host page ref when the topology knows the host
// (syslog logs the FQDN or the short name, never the vCenter).
func TestEventsHostRef(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	st := &events.Sample{E: events.SampleEstate{
		Hosts: []events.SampleHost{
			{Name: "esx-qf.corp.local", Devices: []string{"naa.60000970000197900123533030303141"}},
			{Name: "ESX-A1.corp.local", Devices: []string{"naa.60000970000197900123533030303142"}},
		},
		Switches: []string{"mds-a1"}, Ports: []string{"fc1/12"}, FIs: []string{"fi-a"},
	}}
	h := (&Server{Events: st, Snaps: snaps}).Handler()
	var r eventsResp
	if code := get(t, h, "/api/events?since=24h", &r); code != 200 || len(r.Devices) == 0 {
		t.Fatalf("%d %+v", code, r)
	}
	seen := false
	for _, d := range r.Devices {
		switch events.ShortHost(d.Host) {
		case "esx-a1":
			seen = true
			if d.HostRef != "vc-a/esx-a1" {
				t.Errorf("%s: ref %q", d.Host, d.HostRef)
			}
		case "esx-qf":
			if d.HostRef != "" {
				t.Errorf("unknown host got ref %q", d.HostRef)
			}
		}
	}
	if !seen {
		t.Fatalf("no esx-a1 row: %+v", r.Devices)
	}
}

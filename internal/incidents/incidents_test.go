package incidents

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

// Paths of a small estate.
var (
	vmDB01 = []string{"vm:vc-a/db01", "host:vc-a/esx01", "cluster:vc-a/prod", "lun:naa.6000a", "sg:000197900123/SG_ORA",
		"director:000197900123/FA-1D", "array:000197900123", "port:mds-a1/fc1/1", "switch:mds-a1", "fabric:A", "vcenter:vc-a"}
	vmDB02 = []string{"vm:vc-a/db02", "host:vc-a/esx02", "cluster:vc-a/prod", "lun:naa.6000b", "sg:000197900123/SG_APP",
		"director:000197900123/FA-2D", "array:000197900123", "port:mds-a1/fc1/2", "switch:mds-a1", "fabric:A", "vcenter:vc-a"}
	vmWeb = []string{"vm:vc-b/web7", "host:vc-b/esx90", "cluster:vc-b/web", "lun:naa.6000c", "pfvol:pflex-01/v1", "pfpool:pflex-01/sp1",
		"pfsystem:pflex-01", "port:mds-a1/fc2/9", "switch:mds-a1", "fabric:A", "vcenter:vc-b"}
)

func vmAlert(key string, path []string, start int) Signal {
	return Signal{Key: key, Title: "VM latency high " + path[0], Element: path[0], Elements: path, Start: at(start), Severity: "warn"}
}

func director(start int) Signal {
	return Signal{Key: "rc:director:000197900123", Title: "busy FE directors on PowerMax 000197900123", Severity: "crit",
		Element: "director:000197900123/FA-1D", Subjects: []string{"director:000197900123/FA-1D", "array:000197900123"},
		Elements: []string{"array:000197900123"}, Start: at(start)}
}

func staleUnis(start int) Signal {
	return Signal{Key: "stale:unisphere/unis01", Title: "Unisphere unis01 stale", Element: "source:unisphere/unis01",
		Subjects: []string{"array:000197900123"}, Start: at(start)}
}

type step struct {
	min    int
	full   map[string][]Signal
	alerts []Signal
}

// chain: a director cause and a VM alert every 14 minutes, each within the
// start gap of the one before; the one at 98 minutes is past the cutoff.
func chain() []step {
	out := []step{{0, map[string][]Signal{SrcRootCause: {director(0)}}, nil}}
	for i := 1; i <= 7; i++ {
		p := vmDB02
		if i%2 == 1 {
			p = vmDB01
		}
		out = append(out, step{14 * i, map[string][]Signal{SrcRootCause: {director(0)}}, []Signal{vmAlert("g"+strconv.Itoa(i), p, 14*i)}})
	}
	return out
}

func TestGrouping(t *testing.T) {
	cases := []struct {
		name  string
		steps []step
		// want: per incident (in Sort order), element and member count; open
		want []string
	}{
		{"two VMs on one array, director cause: one incident on the director's array",
			[]step{
				{0, map[string][]Signal{SrcRootCause: {director(0)}}, nil},
				{3, nil, []Signal{vmAlert("g1", vmDB01, 3), vmAlert("g2", vmDB02, 4)}},
			},
			[]string{"open array:000197900123 3"}},
		{"unrelated VMs on one switch only: two incidents",
			[]step{{0, nil, []Signal{vmAlert("g1", vmDB01, 0), vmAlert("g3", vmWeb, 2)}}},
			[]string{"open vm:vc-b/web7 1", "open vm:vc-a/db01 1"}},
		{"two VMs in one ESXi cluster: named after the cluster",
			[]step{{0, nil, []Signal{vmAlert("g1", vmDB01, 0), vmAlert("g2", vmDB02, 5)}}},
			[]string{"open cluster:vc-a/prod 2"}},
		{"two host-side problems in one cluster: the cluster, not a storage group they share",
			[]step{{0, map[string][]Signal{SrcRootCause: {
				{Key: "rc:host:a", Element: "host:vc-a/esx01", Elements: vmDB01[1:], Above: []string{"cluster:vc-a/prod", "host:vc-a/esx01", "vcenter:vc-a"}},
				{Key: "rc:host:b", Element: "host:vc-a/esx02", Elements: append([]string{"sg:000197900123/SG_ORA"}, vmDB02[1:]...), Above: []string{"cluster:vc-a/prod", "host:vc-a/esx02", "vcenter:vc-a"}},
			}}, nil}},
			[]string{"open cluster:vc-a/prod 2"}},
		{"too far apart: start gap",
			[]step{{0, nil, []Signal{vmAlert("g1", vmDB01, 0)}}, {20, nil, []Signal{vmAlert("g2", vmDB02, 20)}}},
			[]string{"open vm:vc-a/db02 1", "open vm:vc-a/db01 1"}},
		{"stale Unisphere and busy director on its array: the array",
			[]step{{0, map[string][]Signal{SrcRootCause: {director(0)}, SrcStale: {staleUnis(4)}}, nil}},
			[]string{"open array:000197900123 2"}},
		{"cause ends, closes after quiet",
			[]step{
				{0, map[string][]Signal{SrcRootCause: {director(0)}}, nil},
				{10, map[string][]Signal{SrcRootCause: {}}, nil},
				{21, map[string][]Signal{SrcRootCause: {}}, nil},
			},
			[]string{"closed director:000197900123/FA-1D 1"}},
		{"flap within 15 minutes: same incident, reopened",
			[]step{
				{0, map[string][]Signal{SrcRootCause: {director(0)}}, nil},
				{10, map[string][]Signal{SrcRootCause: {}}, nil},
				{21, map[string][]Signal{SrcRootCause: {}}, nil},
				{24, map[string][]Signal{SrcRootCause: {director(24)}}, nil},
			},
			[]string{"open director:000197900123/FA-1D 1"}},
		{"after the merge cutoff: a new incident",
			chain(),
			[]string{"open array:000197900123 7", "open vm:vc-a/db01 1"}},
		{"source not read: its signals stay",
			[]step{
				{0, map[string][]Signal{SrcRootCause: {director(0)}}, nil},
				{30, map[string][]Signal{SrcStale: {}}, nil},
			},
			[]string{"open director:000197900123/FA-1D 1"}},
		{"resolved alert closes",
			[]step{
				{0, nil, []Signal{vmAlert("g1", vmDB01, 0)}},
				{5, nil, []Signal{func() Signal { s := vmAlert("g1", vmDB01, 0); e := at(5); s.End = &e; return s }()}},
				{16, nil, nil},
			},
			[]string{"closed vm:vc-a/db01 1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := &State{}
			for _, s := range c.steps {
				Apply(st, at(s.min), Observation{Full: s.full, Alerts: s.alerts}, Params{})
			}
			var got []string
			for _, in := range st.Incidents {
				o := "open"
				if !in.Open() {
					o = "closed"
				}
				got = append(got, strings.Join([]string{o, in.Element, itoa(len(in.Members))}, " "))
			}
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestDeterministicAndStableID(t *testing.T) {
	run := func() *State {
		st := &State{}
		Apply(st, at(0), Observation{Full: map[string][]Signal{SrcRootCause: {director(0)}}}, Params{})
		Apply(st, at(5), Observation{Alerts: []Signal{vmAlert("g2", vmDB02, 4), vmAlert("g1", vmDB01, 3)}}, Params{})
		return st
	}
	a, b := run(), run()
	ea, _ := Encode(a)
	eb, _ := Encode(b)
	if !bytes.Equal(ea, eb) {
		t.Fatal("two runs differ")
	}
	if id := a.Incidents[0].ID; !strings.HasPrefix(id, "INC-20261208-0700-") {
		t.Fatalf("id %s", id)
	}
	if got := a.Incidents[0].Title; got != "busy FE directors on PowerMax 000197900123 (+2 signals)" {
		t.Fatalf("title %q", got)
	}
}

func TestEncodeDecode(t *testing.T) {
	st := &State{Owner: "api-0"}
	Apply(st, at(0), Observation{Full: map[string][]Signal{SrcRootCause: {director(0)}}}, Params{})
	b, err := Encode(st)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(b)
	if err != nil || got.Owner != "api-0" || len(got.Incidents) != 1 || got.Incidents[0].Element != st.Incidents[0].Element {
		t.Fatalf("%v %+v", err, got)
	}
	if e, _ := Decode(nil); e == nil || len(e.Incidents) != 0 {
		t.Fatal("empty")
	}
}

func TestParseGrafana(t *testing.T) {
	msg := `{"receiver":"sanset","status":"firing","alerts":[
	 {"status":"firing","labels":{"alertname":"VMLatency","vm":"db01","vc":"vc-a","severity":"critical"},
	  "annotations":{"summary":"db01 write latency 40 ms"},"startsAt":"2026-12-08T07:03:00Z","endsAt":"0001-01-01T00:00:00Z","fingerprint":"ab12"},
	 {"status":"resolved","labels":{"alertname":"PortTxWait","instance":"mds-a1","port":"fc1/1"},
	  "annotations":{},"startsAt":"2026-12-08T06:00:00Z","endsAt":"2026-12-08T06:30:00Z"}]}`
	al, err := ParseGrafana(strings.NewReader(msg))
	if err != nil || len(al) != 2 {
		t.Fatal(err, al)
	}
	s := al[0].Signal(at(5))
	if s.Key != "grafana:ab12" || s.Severity != "crit" || s.Title != "VMLatency: db01 write latency 40 ms" || s.End != nil || !s.Start.Equal(at(3)) {
		t.Fatalf("%+v", s)
	}
	r := al[1].Signal(at(5))
	if r.End == nil || !strings.HasPrefix(r.Key, "grafana:") || r.Severity != "warn" {
		t.Fatalf("%+v", r)
	}
	if _, err := ParseGrafana(strings.NewReader(`{"foo":1}`)); err == nil {
		t.Fatal("want error")
	}
}

type memStore struct {
	mu   sync.Mutex
	data []byte
	ver  int
}

func (m *memStore) Read(context.Context) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data, itoa(m.ver), nil
}

func (m *memStore) Write(_ context.Context, d []byte, v string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v != itoa(m.ver) {
		return "", ErrConflict
	}
	m.data, m.ver = d, m.ver+1
	return itoa(m.ver), nil
}
func (m *memStore) Where() string { return "memory" }

func TestEngineLeaseAndUpdate(t *testing.T) {
	ms := &memStore{}
	a := &Engine{Store: ms, Self: "api-0"}
	b := &Engine{Store: ms, Self: "api-1"}
	ctx := context.Background()
	_, err := a.Update(ctx, func(st *State) (bool, error) {
		if !a.Mine(st, at(0)) {
			t.Fatal("free lease")
		}
		a.Claim(st, at(0))
		Apply(st, at(0), Observation{Full: map[string][]Signal{SrcRootCause: {director(0)}}}, Params{})
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := b.Get(ctx)
	if b.Mine(st, at(1)) || !b.Mine(st, at(6)) {
		t.Fatal("lease")
	}
	// b's webhook adds an alert while a holds the lease.
	_, err = b.Update(ctx, func(st *State) (bool, error) {
		Apply(st, at(2), Observation{Alerts: []Signal{vmAlert("g1", vmDB01, 2)}}, Params{})
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _ = a.Update(ctx, func(*State) (bool, error) { return false, nil })
	if len(st.Incidents) != 1 || len(st.Incidents[0].Members) != 2 {
		t.Fatalf("%+v", st.Incidents)
	}
	var w bytes.Buffer
	WritePrometheus(&w, st, true, 0)
	if !strings.Contains(w.String(), `sanset_incident_open{incident="INC-20261208-0700-`) || !strings.Contains(w.String(), "sanset_incidents_open 1") {
		t.Fatal(w.String())
	}
}

func TestTrimAndPrune(t *testing.T) {
	st := &State{}
	var sigs []Signal
	for i := 0; i < 10; i++ {
		s := vmAlert("x"+itoa(i), vmDB01, 0)
		sigs = append(sigs, s)
	}
	p := Params{MembersMax: 4}
	Apply(st, at(0), Observation{Full: map[string][]Signal{SrcOffNormal: sigs}}, p)
	Apply(st, at(1), Observation{Full: map[string][]Signal{SrcOffNormal: sigs[:2]}}, p)
	in := st.Incidents[0]
	if len(in.Members) != 4 || in.Dropped != 6 {
		t.Fatalf("members %d dropped %d", len(in.Members), in.Dropped)
	}
	Apply(st, at(20), Observation{Full: map[string][]Signal{SrcOffNormal: {}}}, p)
	Apply(st, at(31), Observation{Full: map[string][]Signal{SrcOffNormal: {}}}, p)
	if in.Open() {
		t.Fatal("should close")
	}
	Apply(st, at(20+31*24*60), Observation{}, p)
	if len(st.Incidents) != 0 {
		t.Fatal("not pruned")
	}
}

func TestElementLabels(t *testing.T) {
	for el, want := range map[string]string{
		"sg:000197900123/SG_ORA": "array=000197900123 sg=SG_ORA",
		"port:mds-a1/fc1/1":      "switch=mds-a1 port=fc1/1",
		"host:vc-a/esx01":        "vc=vc-a host=esx01",
		"navol:ntap/svm1/vol/x":  "cluster=ntap svm=svm1 volume=vol/x",
		"source:unisphere/u1":    "",
	} {
		var got []string
		for _, l := range ElementLabels(el) {
			got = append(got, l[0]+"="+l[1])
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %v", el, got)
		}
	}
}

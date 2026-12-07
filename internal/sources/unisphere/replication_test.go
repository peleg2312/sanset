package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// fakeReplication serves testdata/replication for array 000120000001.
func fakeReplication(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("non-GET %s %s", r.Method, r.URL.Path)
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/univmax/restapi/101/replication/symmetrix/000120000001/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		name := strings.NewReplacer("storagegroup/", "sg_", "/", "_").Replace(rest)
		if rest == "storagegroup" {
			name = "storagegroup"
		}
		b, err := os.ReadFile("testdata/replication/" + name + ".json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
}

func TestReplication(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	srv := fakeReplication(t)
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := c.Replication(context.Background(), "101", "000120000001", Replication{}, MaxRepSGs)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Groups) != 2 || rep.Groups[0].RemoteArray != "000120000002" || rep.Groups[0].Devices != 48 || rep.Groups[0].Mode != "Synchronous" || rep.Groups[0].Async {
		t.Errorf("groups %+v", rep.Groups)
	}
	if g := rep.Groups[1]; !g.Async || g.RemoteNumber != 21 || !rep.HasAsync() {
		t.Errorf("async group %+v", g)
	}
	if len(rep.SRDF) != 2 {
		t.Fatalf("srdf %+v", rep.SRDF)
	}
	ora, app := rep.SRDF[0], rep.SRDF[1]
	if ora.SG != "SG_ORA" || ora.State != "Synchronized" || ora.Type != "R1" || ora.RemoteArray != "000120000002" {
		t.Errorf("SG_ORA %+v", ora)
	}
	if app.State != "Suspended" || app.Tracks != 81920 || !app.HaveTracks || app.RemoteArray != "000120000003" {
		t.Errorf("SG_APP %+v (worst state of Consistent+Suspended is Suspended)", app)
	}
	snaps := map[string]int{}
	for _, s := range rep.Snaps {
		snaps[s.SG] = s.Snapshots
	}
	if snaps["SG_ORA"] != 2 || snaps["SG_APP"] != 0 || snaps["SG_SNAPONLY"] != 230 {
		t.Errorf("snapshots %v", snaps)
	}
	if rep.Failed != 0 {
		t.Errorf("%d failed", rep.Failed)
	}

	// Two SGs per read: SG_ORA and SG_APP, then SG_SNAPONLY and SG_ORA; the
	// group not read keeps its last state.
	r1, _ := c.Replication(context.Background(), "101", "000120000001", Replication{}, 2)
	if len(r1.SRDF) != 2 || len(r1.Snaps) != 2 || r1.Next != 2 {
		t.Errorf("first rotation %+v", r1)
	}
	r2, _ := c.Replication(context.Background(), "101", "000120000001", r1, 2)
	if len(r2.SRDF) != 2 || len(r2.Snaps) != 3 || r2.Next != 1 {
		t.Errorf("second rotation %+v", r2)
	}

	now := time.Unix(1765087560, 0)
	got := map[string]int{}
	for _, s := range repSamples("u4p", "000120000001", rep, now) {
		got[s.Name]++
		if !s.Time.Equal(now) {
			t.Errorf("state sample at %v", s.Time)
		}
	}
	if got["sanset_powermax_rdf_group_devices"] != 2 || got["sanset_powermax_srdf_state"] != 2 || got["sanset_powermax_srdf_invalid_tracks"] != 2 || got["sanset_powermax_sg_snapshots"] != 3 {
		t.Errorf("samples %v", got)
	}
}

func TestStateRank(t *testing.T) {
	tests := []struct {
		states []string
		worst  string
		rank   int
	}{
		{[]string{"Synchronized"}, "Synchronized", 0},
		{[]string{"Consistent"}, "Consistent", 0},
		{[]string{"ActiveActive", "ActiveBias"}, "ActiveActive", 0},
		{[]string{"Synchronized", "SyncInProg"}, "SyncInProg", 1},
		{[]string{"Consistent", "Suspended", "SyncInProg"}, "Suspended", 2},
		{[]string{"Failed Over"}, "Failed Over", 2},
		{[]string{"TransIdle"}, "TransIdle", 2},
		{[]string{"Partitioned"}, "Partitioned", 2},
	}
	for _, tc := range tests {
		w := WorstState(tc.states)
		if w != tc.worst || StateRank(w) != tc.rank {
			t.Errorf("%v: %s (%d), want %s (%d)", tc.states, w, StateRank(w), tc.worst, tc.rank)
		}
	}
}

func TestRDFALag(t *testing.T) {
	b, err := os.ReadFile("testdata/replication/perf_RDFA.json")
	if err != nil {
		t.Fatal(err)
	}
	var m CategoryMetrics
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	s, newest := rdfaSamples("u4p", "000120000001", m, time.Time{})
	if len(s) != 1 || s[0].Value != 25 || !newest.Equal(time.UnixMilli(1765087500000)) || !s[0].Time.Equal(newest) {
		t.Fatalf("lag %+v", s)
	}
	if s, _ := rdfaSamples("u4p", "a", m, newest); len(s) != 0 {
		t.Errorf("same interval again: %+v", s)
	}
	tests := []struct {
		row  string
		want float64
		ok   bool
	}{
		{`{"TimeSinceLastSwitch":5,"DurationOfLastCycle":20}`, 25, true},
		{`{"AvgCycleTime":30}`, 60, true},
		{`{"DurationOfLastCycle":12}`, 24, true},
		{`{"HostIOs":5}`, 0, false},
	}
	for _, tc := range tests {
		var row map[string]json.RawMessage
		json.Unmarshal([]byte(tc.row), &row)
		if v, ok := rdfaLag(row); v != tc.want || ok != tc.ok {
			t.Errorf("%s: %v %v", tc.row, v, ok)
		}
	}
}

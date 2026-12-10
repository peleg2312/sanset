package memory

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

type memStore struct {
	mu   sync.Mutex
	data []byte
	ver  int
}

func (m *memStore) Read(context.Context) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data, string(rune('0' + m.ver%10)), nil
}

func (m *memStore) Write(_ context.Context, d []byte, v string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v != string(rune('0'+m.ver%10)) {
		return "", incidents.ErrConflict
	}
	m.data = d
	m.ver++
	return string(rune('0' + m.ver%10)), nil
}
func (m *memStore) Where() string { return "memory" }

var t0 = time.Date(2026, 11, 2, 9, 15, 0, 0, time.UTC)

func dirSig(arr, dir string, hour int) Signature {
	return Signature{Causes: []string{"rc:director"}, Kinds: []string{"array", "director"},
		Objects: []string{"array:" + arr, "director:" + arr + "/" + dir}, Metrics: []string{"fe_busy:up", "dur:medium"},
		Platforms: []string{"powermax"}, Hour: hour}.normalized()
}

func TestSimilarityRanking(t *testing.T) {
	q := dirSig("0123", "FA-1D", 9)
	recs := []*Record{
		{ID: "same-dir", Start: t0, Sig: dirSig("0123", "FA-1D", 10)},
		{ID: "same-array-other-dir", Start: t0, Sig: dirSig("0123", "FA-2D", 9)},
		{ID: "other-array", Start: t0, Sig: dirSig("0456", "FA-1D", 9)},
		{ID: "pool", Start: t0, Sig: Signature{Causes: []string{"rc:pool"}, Kinds: []string{"pfpool", "pfsystem"},
			Objects: []string{"pfpool:pf1/p1"}, Metrics: []string{"pf_latency:up", "dur:long"}, Platforms: []string{"powerflex"}, Hour: 9}},
		{ID: "self", Start: t0, Sig: q},
	}
	ms := Similar(recs, q, "self", false, 10)
	var got []string
	for _, m := range ms {
		got = append(got, m.Record.ID)
	}
	want := []string{"same-dir", "same-array-other-dir", "other-array"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order %v, want %v", got, want)
	}
	if !ms[0].SameObject || ms[2].SameObject {
		t.Errorf("SameObject: %+v", ms)
	}
}

func TestSimilarity(t *testing.T) {
	d := dirSig("0123", "FA-1D", 9)
	cases := []struct {
		name     string
		a, b     Signature
		subset   bool
		min, max float64
	}{
		{"identical", d, d, false, 1, 1},
		{"empty", Signature{Hour: -1}, Signature{Hour: -1}, false, 0, 0},
		{"different cause", d, Signature{Causes: []string{"rc:host"}, Kinds: []string{"host"}, Objects: []string{"host:vc/h1"}, Hour: 2}, false, 0, 0.01},
		{"text does not matter, structure does", d, dirSig("0123", "FA-1D", 9), false, 1, 1},
		// A VM's whole path as a query: its many objects do not dilute the score.
		{"vm path subset", Signature{Causes: []string{"rc:director", "diag:pmax-fe-director"}, Kinds: []string{"vm", "host", "port", "switch", "array", "director", "sg"},
			Objects: []string{"host:vc/h1", "port:sw/fc1/1", "switch:sw", "sg:0123/SG", "array:0123", "director:0123/FA-1D"}, Metrics: []string{"fe_busy:up"}, Hour: -1},
			d, true, 0.6, 0.95},
	}
	for _, c := range cases {
		got := Similarity(c.a, c.b, c.subset)
		if got < c.min || got > c.max {
			t.Errorf("%s: %.3f not in [%.2f, %.2f]", c.name, got, c.min, c.max)
		}
	}
}

func TestCauseCode(t *testing.T) {
	cases := map[string]incidents.Signal{
		"rc:director":          {Key: "rc:director:0123"},
		"rc:fabric:slow-drain": {Key: "rc:fabric:slow-drain"},
		"rc:host":              {Key: "rc:host:vc/h1"},
		"off:sg":               {Key: "off:sg:0123/SG"},
		"check:zone-single":    {Key: "check:zone-single:sw/zone1"},
		"stale:unisphere":      {Key: "stale:unisphere/unis02"},
		"alert:PowerMaxBusy":   {Key: "grafana:abc", Labels: map[string]string{"alertname": "PowerMaxBusy"}},
	}
	for want, s := range cases {
		if got := CauseCode(s); got != want {
			t.Errorf("%s: got %s", s.Key, got)
		}
	}
}

func TestFromIncidentAndSummary(t *testing.T) {
	end := t0.Add(40 * time.Minute)
	in := &incidents.Incident{ID: "INC-1", Title: "Busy FE", Element: "director:0123/FA-1D", Start: t0, End: &end,
		Shared: []string{"array:0123", "director:0123/FA-1D", "fabric:A"},
		Members: []incidents.Signal{{Key: "rc:director:0123", Source: "rootcause", Element: "director:0123/FA-1D",
			Subjects: []string{"director:0123/FA-1D", "array:0123"}}}}
	r := FromIncident(in, time.UTC)
	if r.Minutes != 40 || r.Sig.Hour != 9 || strings.Join(r.Sig.Causes, ",") != "rc:director" {
		t.Fatalf("record %+v", r)
	}
	if strings.Join(r.Sig.Objects, ",") != "array:0123,director:0123/FA-1D" {
		t.Errorf("objects %v (fabric is too broad)", r.Sig.Objects)
	}
	if strings.Join(r.Sig.Metrics, ",") != "dur:medium,fe_busy:up" {
		t.Errorf("metrics %v", r.Sig.Metrics)
	}
	past := []*Record{
		{ID: "INC-a", Start: t0.AddDate(0, 0, -30), Sig: r.Sig, Confirmed: "yes", Fix: "Rebalanced ports across directors."},
		{ID: "INC-b", Start: t0.AddDate(0, 0, -10), Sig: r.Sig, Confirmed: "yes", Fix: "rebalanced ports across directors"},
		{ID: "INC-c", Start: t0.AddDate(0, 0, -5), Sig: r.Sig},
	}
	sb := Summarize(Similar(past, r.Sig, "INC-1", false, 5), r.Sig)
	want := "Seen before: 3 times on this director, fixed by rebalanced ports across directors (2026-10-23, INC-b)"
	if sb == nil || sb.Text != want {
		t.Fatalf("summary %q\nwant    %q", sb.Text, want)
	}
}

func TestRunbooks(t *testing.T) {
	s := dirSig("0123", "FA-1D", 9)
	recs := []*Record{
		{ID: "A", Start: t0, Sig: s, Confirmed: "yes", Fix: "Rebalance ports across directors", Minutes: 30, Links: []string{"INC0042"}},
		{ID: "B", Start: t0.Add(-48 * time.Hour), Sig: s, Confirmed: "yes", Fix: "rebalanced the ports across directors", Minutes: 50},
		{ID: "C", Start: t0, Sig: s, Confirmed: "no", Fix: "Rebalance ports across directors"},   // not confirmed
		{ID: "D", Start: t0, Sig: s, Confirmed: "yes", Fix: "Replaced SFP on switch port fc1/4"}, // another fix, alone
	}
	rbs := Runbooks(recs)
	if len(rbs) != 1 || len(rbs[0].Records) != 2 {
		t.Fatalf("runbooks %+v", rbs)
	}
	md := Template(rbs[0], t0)
	for _, want := range []string{"# Runbook: busy FE directors: Rebalance ports across directors", "## Symptoms", "## Checks in SANset", "## Fix", "## Rollback", "| A |", "INC0042", "`fe_busy:up`"} {
		if !strings.Contains(md, want) {
			t.Errorf("template lacks %q:\n%s", want, md)
		}
	}
	if FileName(rbs[0]) != "busy-fe-directors-rebalance-ports-across-directors.md" {
		t.Errorf("file name %s", FileName(rbs[0]))
	}
	if got := WithHeader(rbs[0], "## Symptoms\nx", "m1", t0); !strings.Contains(got, "model (m1)") || !strings.Contains(got, "| B |") {
		t.Errorf("with header:\n%s", got)
	}
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	e := &Engine{Store: &memStore{}, ReadEvery: time.Nanosecond, Now: func() time.Time { return t0 }}
	rec := Record{ID: "INC-1", Title: "x", Start: t0, Sig: dirSig("0123", "FA-1D", 9)}
	if err := e.Record(ctx, rec, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Close(ctx, "INC-1", nil, CloseOut{Confirmed: "yes", Fix: "rebalance", Links: []string{"INC0042"}}, "gilad"); err != nil {
		t.Fatal(err)
	}
	// SANset recording again (the incident updated) keeps the human fields.
	rec.Title = "y"
	if err := e.Record(ctx, rec, "sanset"); err != nil {
		t.Fatal(err)
	}
	st, _ := e.Get(ctx)
	r := st.Find("INC-1")
	if r.Title != "y" || r.Fix != "rebalance" || r.ClosedBy != "gilad" || len(r.Links) != 1 {
		t.Fatalf("record %+v", r)
	}
	if _, err := e.Close(ctx, "INC-1", nil, CloseOut{Confirmed: "maybe"}, "gilad"); err == nil {
		t.Error("bad confirmed accepted")
	}
	if _, err := e.Close(ctx, "INC-1", nil, CloseOut{Links: []string{"javascript://x"}}, "gilad"); err == nil {
		t.Error("bad link accepted")
	}
	n, err := e.AddNote(ctx, NoteIn{Object: "array:0123", Text: "FA-1D shares ports with backup"}, "dana")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []NoteIn{{Object: "nope", Text: "x"}, {Object: "array:0123", Text: " "}, {Object: "array:0123", Text: strings.Repeat("x", MaxNoteText+1)}} {
		if _, err := e.AddNote(ctx, bad, "dana"); err == nil {
			t.Errorf("note %q accepted", bad.Object)
		}
	}
	if err := e.DeleteNote(ctx, n.ID, "gilad", false); err != ErrNotYours {
		t.Errorf("delete by other: %v", err)
	}
	if err := e.DeleteNote(ctx, n.ID, "DANA", false); err != nil {
		t.Errorf("delete by author: %v", err)
	}
	st, _ = e.Get(ctx)
	if len(st.Notes) != 0 {
		t.Error("note kept")
	}
	var actions []string
	for _, a := range st.Audit {
		actions = append(actions, a.By+":"+a.Action)
	}
	if strings.Join(actions, ",") != "sanset:record,gilad:closeout,sanset:record,dana:note,DANA:note-delete" {
		t.Errorf("audit %v", actions)
	}
}

func TestCaps(t *testing.T) {
	st := &State{}
	for i := 0; i < MaxRecords+50; i++ {
		st.Records = append(st.Records, &Record{ID: string(rune(i)), Start: t0.Add(time.Duration(i) * time.Minute)})
	}
	st.Records[0].Fix = "kept: closed out" // the oldest, but closed out
	st.prune()
	if len(st.Records) != MaxRecords || st.Find(string(rune(0))) == nil {
		t.Fatalf("prune: %d records, closed-out kept: %v", len(st.Records), st.Find(string(rune(0))) != nil)
	}
}

func TestKindWord(t *testing.T) {
	for in, want := range map[string]string{
		"fi:ucs-14/A": "FI", "sg:0123/SG_A": "storage group", "aggr:ntap-03/aggr1": "aggregate", "director:0123/FA-1D": "director", "pfpool:pflex-03/SP": "pool",
	} {
		if got := kindWord(in); got != want {
			t.Errorf("kindWord(%q) = %q, want %q", in, got, want)
		}
	}
}

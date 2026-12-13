package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// fakeK8s is a ConfigMap API with resourceVersion checks, like the real one.
type fakeK8s struct {
	mu   sync.Mutex
	rv   int
	cms  map[string]teamCMObj
	puts int
	errs int // 409s answered
}

func (f *fakeK8s) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	const pre = "/api/v1/namespaces/ns/configmaps"
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, pre), "/")
	var in teamCMObj
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
	}
	switch r.Method {
	case http.MethodGet:
		cm, ok := f.cms[name]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(cm)
		return
	case http.MethodPost:
		if _, ok := f.cms[in.Metadata.Name]; ok {
			f.errs++
			http.Error(w, "exists", http.StatusConflict)
			return
		}
		name = in.Metadata.Name
	case http.MethodPut:
		cur, ok := f.cms[name]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if cur.Metadata.ResourceVersion != in.Metadata.ResourceVersion {
			f.errs++
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		f.puts++
	}
	f.rv++
	in.Metadata.ResourceVersion = strconv.Itoa(f.rv)
	f.cms[name] = in
	_ = json.NewEncoder(w).Encode(in)
}

func fakeTeamCMs(url string) []SettingsStore {
	out := make([]SettingsStore, teamShards)
	for i := range out {
		out[i] = &TeamConfigMap{CM: &ConfigMapStore{APIServer: url, Namespace: "ns", Name: teamShardName("sanset", i), Key: teamCMKey,
			Token: func() (string, error) { return "t", nil }, Client: http.DefaultClient}}
	}
	return out
}

func memShards() []SettingsStore {
	out := make([]SettingsStore, teamShards)
	for i := range out {
		out[i] = &MemStore{}
	}
	return out
}

// teamServer is one api replica with the overlay in ov and the team store in shards.
func teamServer(t *testing.T, ov SettingsStore, base *config.Config, shards []SettingsStore) *Server {
	t.Helper()
	s := &Server{}
	s.Settings = &SettingsConf{Demo: true, Store: ov, Base: func() (*config.Config, error) { return base, nil }}
	s.Team = s.NewTeamStore(shards, config.TeamStore{})
	return s
}

func postT(t *testing.T, s *Server, in triageReq) int {
	t.Helper()
	b, _ := json.Marshal(in)
	w := httptest.NewRecorder()
	s.postTriage(w, httptest.NewRequest(http.MethodPost, "/api/triage", strings.NewReader(string(b))))
	return w.Code
}

func overlayWith(t *testing.T, tr config.Triage) *MemStore {
	t.Helper()
	data, err := config.MarshalOverlay(&config.Overlay{Triage: &tr})
	if err != nil {
		t.Fatal(err)
	}
	m := &MemStore{}
	if _, err := m.Write(context.Background(), data, hashVersion(nil)); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTeamStoreMove(t *testing.T) {
	t.Cleanup(func() { SetThresholds(config.DefaultThresholds) }) // ApplyConfig of a bare config below
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour).Format(time.RFC3339)
	old := config.Triage{
		Marks: []config.TriageMark{
			{Key: "check:host_single_hba|vc1/esx1", Ack: true, AckBy: "ana", At: at},
			{Key: "cause:pool:pf1/p1", Assignee: "storage", At: at},
			{Key: "check:zone|z1", SnoozeUntil: now.Add(48 * time.Hour).Format(time.RFC3339), At: at},
		},
		Windows: []config.MaintWindow{{ID: "w1", Object: "mds-b1", From: at, To: now.Add(time.Hour).Format(time.RFC3339), At: at}},
		Audit:   []config.TriageEvent{{At: at, User: "ana", Key: "check:host_single_hba|vc1/esx1", What: "acknowledged"}},
	}
	ov := overlayWith(t, old)
	shards := memShards()
	s := teamServer(t, ov, &config.Config{}, shards)
	s.StartTeam(context.Background(), false)
	if !s.Team.Ready() {
		t.Fatalf("not ready: %+v", s.Team.Usage())
	}
	_, got := s.triageNow()
	if len(got.Marks) != 3 || len(got.Windows) != 1 || len(got.Audit) != 1 {
		t.Fatalf("after the move: %+v", got)
	}
	// the overlay's triage section is cleared
	data, _, _ := ov.Read(context.Background())
	if o, _ := config.ParseOverlay(data); o.Triage != nil {
		t.Fatalf("overlay still has triage: %s", data)
	}
	u := s.Team.Usage()
	if u.Moved == nil || u.Moved.From != "settings overlay" || u.Moved.Marks != 3 || u.Moved.Cleared == "" || u.Marks != 3 {
		t.Fatalf("usage %+v moved %+v", u, u.Moved)
	}
	// Idempotent: a second start (another replica) changes nothing.
	vers := s.Team.vers
	s2 := teamServer(t, ov, &config.Config{}, shards)
	s2.StartTeam(context.Background(), false)
	if s2.Team.vers != vers {
		t.Fatalf("second move wrote: %v -> %v", vers, s2.Team.vers)
	}
	// The overlay and config.yaml no longer drive it.
	s.ApplyConfig(&config.Config{})
	if _, got := s.triageNow(); len(got.Marks) != 3 {
		t.Fatalf("config reload replaced team state: %+v", got.Marks)
	}
	// An old pod (mid-roll) saves to the overlay after the move: taken in, cleared again.
	late := old
	late.Marks = append(append([]config.TriageMark(nil), old.Marks...), config.TriageMark{Key: "cause:x", Ack: true, At: now.Format(time.RFC3339)})
	data, _ = config.MarshalOverlay(&config.Overlay{Triage: &late})
	_, ver, _ := ov.Read(context.Background())
	if _, err := ov.Write(context.Background(), data, ver); err != nil {
		t.Fatal(err)
	}
	if err := s.Team.Move(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if tr := s.Team.Triage(); len(tr.Marks) != 4 {
		t.Fatalf("late overlay write not taken in: %+v", tr.Marks)
	}
	data, _, _ = ov.Read(context.Background())
	if o, _ := config.ParseOverlay(data); o.Triage != nil {
		t.Fatalf("overlay not cleared again")
	}
	// Writes go to the team store, not the overlay.
	if c := postT(t, s, triageReq{Action: "ack", Key: "check:a|b"}); c != 200 {
		t.Fatalf("post: %d", c)
	}
	data, _, _ = ov.Read(context.Background())
	if o, _ := config.ParseOverlay(data); o.Triage != nil {
		t.Fatalf("post wrote the overlay")
	}
	if _, got := s.triageNow(); len(got.Marks) != 5 {
		t.Fatalf("post not seen: %d marks", len(got.Marks))
	}
}

func TestTeamStoreMoveFromConfigAndEmpty(t *testing.T) {
	base := &config.Config{}
	base.API.Triage = config.Triage{Marks: []config.TriageMark{{Key: "cause:a", Ack: true, At: time.Now().UTC().Format(time.RFC3339)}}}
	s := teamServer(t, &MemStore{}, base, memShards())
	s.StartTeam(context.Background(), false)
	if u := s.Team.Usage(); !u.Ready || u.Marks != 1 || u.Moved.From != "config.yaml" {
		t.Fatalf("%+v %+v", u, u.Moved)
	}
	s = teamServer(t, &MemStore{}, &config.Config{}, memShards())
	s.StartTeam(context.Background(), false)
	if u := s.Team.Usage(); !u.Ready || u.Marks != 0 || u.Moved.From != "nothing to move" {
		t.Fatalf("%+v %+v", u, u.Moved)
	}
}

// Three replicas on one Kubernetes API: they move at once, then save
// changes at once, often to the same shard; nothing is lost.
func TestTeamStoreConcurrency(t *testing.T) {
	k := &fakeK8s{cms: map[string]teamCMObj{}}
	srv := httptest.NewServer(k)
	defer srv.Close()
	old := config.Triage{Marks: []config.TriageMark{{Key: "cause:old", Ack: true, At: time.Now().UTC().Format(time.RFC3339)}}}
	ov := overlayWith(t, old)
	reps := make([]*Server, 3)
	var wg sync.WaitGroup
	for i := range reps {
		reps[i] = teamServer(t, ov, &config.Config{}, fakeTeamCMs(srv.URL))
	}
	for _, s := range reps {
		wg.Add(1)
		go func() { defer wg.Done(); s.StartTeam(context.Background(), false) }()
	}
	wg.Wait()
	for i, s := range reps {
		if !s.Team.Ready() {
			t.Fatalf("replica %d not ready: %s", i, s.Team.Usage().Error)
		}
	}
	const per = 40
	codes := make(chan int, 3*per)
	for r, s := range reps {
		for j := range per {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// keys spread over the shards; windows all go to shard 0
				if j%10 == 0 {
					codes <- postT(t, s, triageReq{Action: "window", ID: fmt.Sprintf("w%d-%d", r, j), Object: "mds-a1", From: "2027-01-01T00:00:00Z", To: "2027-01-01T04:00:00Z"})
					return
				}
				codes <- postT(t, s, triageReq{Action: "assign", Key: fmt.Sprintf("check:c|obj-%d-%d", r, j), Assignee: "team"})
			}()
		}
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Fatalf("a save failed: %d", c)
		}
	}
	if _, err := reps[0].Team.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	tr := reps[0].Team.Triage()
	if want := 3*per - 3*per/10 + 1; len(tr.Marks) != want || len(tr.Windows) != 3*per/10 {
		t.Fatalf("%d marks %d windows, want %d %d", len(tr.Marks), len(tr.Windows), want, 3*per/10)
	}
	if k.errs == 0 {
		t.Log("no conflict happened (the run was too orderly)")
	}
	if len(k.cms) != teamShards {
		t.Fatalf("%d ConfigMaps", len(k.cms))
	}
	t.Logf("%d PUTs, %d conflicts retried", k.puts, k.errs)
}

func TestTeamCompact(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	ago := func(d int) string { return now.AddDate(0, 0, -d).Format(time.RFC3339) }
	ts := &TeamStore{KeepDays: 30, IdleDays: 90}
	cases := []struct {
		name string
		d    teamDoc
		keep []string // mark keys or window ids left
	}{
		{"ended window kept 30 days", teamDoc{Windows: []config.MaintWindow{
			{ID: "old", Object: "x", From: ago(41), To: ago(40)}, {ID: "recent", Object: "x", From: ago(11), To: ago(10)}}}, []string{"recent"}},
		{"gone check mark dropped after keep days", teamDoc{Marks: []config.TriageMark{
			{Key: "check:a|1", Ack: true, At: ago(100)}, {Key: "check:a|2", Ack: true, At: ago(100)}, {Key: "check:a|3", Ack: true, At: ago(100)}},
			Gone: map[string]string{"check:a|1": ago(31), "check:a|2": ago(5), "check:gone|nomark": ago(40)}}, []string{"check:a|2", "check:a|3"}},
		{"idle cause marks", teamDoc{Marks: []config.TriageMark{
			{Key: "cause:idle", Ack: true, At: ago(91)}, {Key: "cause:fresh", Ack: true, At: ago(10)},
			{Key: "cause:snoozed", SnoozeUntil: now.AddDate(0, 0, 5).Format(time.RFC3339), At: ago(200)}}}, []string{"cause:fresh", "cause:snoozed"}},
		{"expired snooze only: mark goes", teamDoc{Marks: []config.TriageMark{
			{Key: "check:b|1", SnoozeUntil: ago(8), At: ago(8)}, {Key: "check:b|2", SnoozeUntil: ago(3), At: ago(8)}}}, []string{"check:b|2"}},
	}
	for _, c := range cases {
		d := c.d
		ts.compactDoc(&d, now)
		var got []string
		for _, m := range d.Marks {
			got = append(got, m.Key)
		}
		for _, w := range d.Windows {
			got = append(got, w.ID)
		}
		if strings.Join(got, ",") != strings.Join(c.keep, ",") {
			t.Errorf("%s: kept %v, want %v", c.name, got, c.keep)
		}
		if _, ok := d.Gone["check:gone|nomark"]; ok {
			t.Errorf("%s: gone entry without a mark kept", c.name)
		}
	}
	// audit: keep days and the per-shard cap
	d := teamDoc{}
	for i := range 1500 {
		d.Audit = append(d.Audit, config.TriageEvent{At: now.Add(time.Duration(i-1500) * time.Minute).Format(time.RFC3339), Key: "k"})
	}
	d.Audit = append([]config.TriageEvent{{At: ago(40), Key: "old"}}, d.Audit...)
	ts.compactDoc(&d, now)
	if len(d.Audit) != maxTeamAuditShard || d.Audit[0].Key == "old" {
		t.Errorf("audit %d lines", len(d.Audit))
	}
}

// Compact marks setup-check marks whose finding is gone and drops them
// keep_days later; one that comes back is open again.
func TestTeamCloseGone(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	ts := &TeamStore{Shards: memShards(), KeepDays: 30, IdleDays: 90}
	keys := []string{"check:c1|here", "check:c1|gone", "check:notrun|x", "cause:k"}
	for _, k := range keys {
		_ = ts.update(context.Background(), teamShardOf(k), now, func(d *teamDoc) (bool, error) {
			d.Marks = append(d.Marks, config.TriageMark{Key: k, Ack: true, At: now.Format(time.RFC3339)})
			return true, nil
		})
	}
	present := map[string]bool{"check:c1|here": true}
	ts.Open = func(context.Context) (map[string]bool, map[string]bool, bool) {
		return map[string]bool{"c1": true}, present, true
	}
	if err := ts.Compact(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if u := ts.Usage(); u.Gone != 1 || u.Marks != 4 {
		t.Fatalf("after close: %+v", u)
	}
	if err := ts.Compact(context.Background(), now.AddDate(0, 0, 31)); err != nil {
		t.Fatal(err)
	}
	tr := ts.Triage()
	if len(tr.Marks) != 3 {
		t.Fatalf("gone mark not dropped: %+v", tr.Marks)
	}
	// back again: no longer gone
	present["check:c1|gone"] = true
	ts2 := &TeamStore{Shards: ts.Shards, Open: ts.Open}
	_ = ts2.Compact(context.Background(), now)
	if u := ts2.Usage(); u.Gone != 0 {
		t.Fatalf("gone after it came back: %+v", u)
	}
}

// 20,000 marks, the 3,000-mark overlay limit times six, fit with room.
func TestTeamStore20kMarks(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var tr config.Triage
	for i := range 20000 {
		m := config.TriageMark{Key: fmt.Sprintf("check:host_single_hba|vc%02d/esx-%05d.dc1.example.local", i%14, i), Ack: true, AckBy: "user" + strconv.Itoa(i%40),
			AckAt: now.Format(time.RFC3339), Note: "HBA replacement ordered, SR 7712" + strconv.Itoa(i), Assignee: "compute team", By: "user" + strconv.Itoa(i%40), At: now.Format(time.RFC3339)}
		if i%3 == 0 {
			m.SnoozeUntil = now.Add(240 * time.Hour).Format(time.RFC3339)
		}
		tr.Marks = append(tr.Marks, m)
		tr.Audit = append(tr.Audit, config.TriageEvent{At: now.Format(time.RFC3339), User: m.By, Key: m.Key, What: "acknowledged: " + m.Note})
	}
	ts := &TeamStore{Shards: memShards()}
	ts.Legacy = func(context.Context) (config.Triage, bool, error) { return tr, true, nil }
	t0 := time.Now()
	if err := ts.Move(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	u := ts.Usage()
	if u.Marks != 20000 {
		t.Fatalf("%d marks", u.Marks)
	}
	if u.Fullest >= 50 {
		t.Fatalf("fullest shard %d%% with 20k marks", u.Fullest)
	}
	t.Logf("20k marks: %d KiB in all, fullest shard %d%%, moved in %v", u.Bytes>>10, u.Fullest, time.Since(t0).Round(time.Millisecond))
	// the index over 20k marks stays quick
	t1 := time.Now()
	x := newTriageIdx(ts.Triage())
	if x.state(tr.Marks[123].Key, nil, now) == nil {
		t.Fatal("mark not found")
	}
	if d := time.Since(t1); d > 500*time.Millisecond {
		t.Fatalf("index took %v", d)
	}
}

func TestTeamShardEncode(t *testing.T) {
	d := &teamDoc{Shard: 3, Marks: []config.TriageMark{{Key: "cause:a", Ack: true}}}
	b, err := encodeTeam(d)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeTeam(b, 3)
	if err != nil || len(got.Marks) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
	// hand-written JSON and empty
	if got, err := decodeTeam([]byte(`{"marks":[{"key":"cause:b","ack":true}]}`), 1); err != nil || got.Marks[0].Key != "cause:b" {
		t.Fatalf("%v %+v", err, got)
	}
	if _, err := decodeTeam([]byte(`{"format":9}`), 1); err == nil {
		t.Fatal("a newer format must not be read")
	}
	if got, _ := decodeTeam(nil, 2); got == nil || got.Shard != 2 {
		t.Fatal("empty shard")
	}
}

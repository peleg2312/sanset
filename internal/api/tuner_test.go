package api

import (
	"context"
	"math"
	"math/rand"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/topology"
)

// spike is one firing on object obj: samples every 5 minutes from at,
// the last of them at peak, the rest just over the limit.
type spike struct {
	obj   string
	at    float64 // hours from 0
	n     int     // samples
	peak  float64
	label string // noise | real:<case> | ""
}

// tunerFixture turns spikes into series and verdicts (each verdict covers
// its spike only).
func tunerFixture(cur float64, sp []spike) ([]tunerSeries, []tunerVerdict) {
	by := map[string]*tunerSeries{}
	var order []string
	var ev []tunerVerdict
	for _, s := range sp {
		x := by[s.obj]
		if x == nil {
			x = &tunerSeries{Labels: map[string]string{"id": s.obj}, Names: []string{"obj:" + s.obj}}
			by[s.obj] = x
			order = append(order, s.obj)
		}
		t0 := s.at * 3600
		for i := 0; i < s.n; i++ {
			v := cur + 0.2
			if i == s.n-1 {
				v = s.peak
			}
			x.Points = append(x.Points, [2]float64{t0 + float64(i)*300, v})
		}
		t1 := t0 + float64(s.n-1)*300
		switch {
		case s.label == "noise":
			ev = append(ev, tunerVerdict{From: t0, To: t1, Match: []string{"obj:" + s.obj}, Why: "snoozed"})
		case strings.HasPrefix(s.label, "real:"):
			ev = append(ev, tunerVerdict{Real: true, From: t0, To: t1, Match: []string{"obj:" + s.obj}, Case: s.label[5:], Why: "confirmed"})
		}
	}
	var out []tunerSeries
	for _, o := range order {
		out = append(out, *by[o])
	}
	return out, ev
}

func TestTunerSearch(t *testing.T) {
	night := func(day int, peak float64, label string) spike {
		return spike{obj: "FA-1D", at: float64(day*24 + 1), n: 2, peak: peak, label: label}
	}
	realAt := func(day int, peak float64, id string) spike {
		return spike{obj: "FA-1D", at: float64(day*24 + 10), n: 8, peak: peak, label: "real:" + id}
	}
	noisy := []spike{night(1, 81, "noise"), night(2, 82.5, "noise"), night(3, 84, "noise"), night(4, 86.9, "noise"), night(5, 85, ""),
		realAt(6, 93.8, "INC-1"), realAt(15, 95.5, "INC-2"), realAt(23, 95.9, "INC-3")}
	cases := []struct {
		name         string
		sp           []spike
		minV, minC   int
		hi           float64
		status       string
		want         float64 // proposed
		fires, cases int     // at the proposal
	}{
		// The nightly peaks all stop at 87 (the step above 86.9); the three incidents still fire.
		{"drops all noise, keeps the three incidents", noisy, 3, 1, 100, "proposal", 87, 3, 3},
		// A confirmed case at 83 sits among the noise: only what is under it may go.
		{"a confirmed case among the noise bounds it", []spike{night(1, 81, "noise"), night(2, 82, "noise"), night(3, 84, "noise"),
			night(4, 86, "noise"), realAt(6, 83, "INC-9")}, 3, 1, 100, "proposal", 83, 3, 1},
		// The confirmed case is the lowest firing: any change loses it.
		{"lowest firing confirmed: no change", []spike{night(1, 85, "noise"), night(2, 86, "noise"), realAt(6, 80.5, "INC-9")}, 2, 1, 100, "no-change", 0, 0, 0},
		{"not enough verdicts", []spike{night(1, 81, "noise"), night(2, 82, ""), night(3, 83, ""), realAt(6, 95, "INC-1")}, 5, 1, 100, "few-verdicts", 0, 0, 0},
		{"no confirmed case: no guess", []spike{night(1, 81, "noise"), night(2, 82, "noise"), night(3, 83, "noise")}, 2, 1, 100, "no-confirmed", 0, 0, 0},
		{"no noise: keep", []spike{realAt(6, 95, "INC-1"), realAt(8, 91, "INC-2")}, 2, 1, 100, "no-noise", 0, 0, 0},
		{"never fired", nil, 2, 1, 100, "never", 0, 0, 0},
		// The highest valid value caps the search (warning below bad).
		{"capped by the valid range", noisy, 3, 1, 85, "proposal", 85, 5, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ser, ev := tunerFixture(80, tc.sp)
			res := tunerSearch(ser, ev, tunerParams{Current: 80, Step: 1, Hi: tc.hi, MinVerdicts: tc.minV, MinConfirmed: tc.minC, StepDur: 5 * time.Minute})
			if res.Status != tc.status {
				t.Fatalf("status %s, want %s (now %+v grid %+v)", res.Status, tc.status, res.Now, res.Grid)
			}
			if tc.status != "proposal" {
				if res.Proposed != nil {
					t.Fatalf("proposed %v without a proposal", *res.Proposed)
				}
				return
			}
			if *res.Proposed != tc.want || res.At.Fires != tc.fires || res.At.Cases != tc.cases || res.At.Cases != res.Now.Cases {
				t.Errorf("proposed %v (fires %d, cases %d of %d), want %v (%d, %d)", *res.Proposed, res.At.Fires, res.At.Cases, res.Now.Cases, tc.want, tc.fires, tc.cases)
			}
		})
	}
}

// TestTunerSearchNeverLosesAndIsMinimal: on random estates, a proposal
// catches every confirmed case caught today, and no value between today's
// and the proposal (every step) does as well; no value up to the cap drops
// more noise while keeping every case.
func TestTunerSearchNeverLosesAndIsMinimal(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	proposals := 0
	for round := 0; round < 300; round++ {
		var sp []spike
		for i := 0; i < 4+rng.Intn(30); i++ {
			l := []string{"noise", "noise", "noise", "", "real:C" + string(rune('a'+rng.Intn(6)))}[rng.Intn(5)]
			sp = append(sp, spike{obj: string(rune('A' + rng.Intn(4))), at: float64(i*7) + rng.Float64()*3, n: 1 + rng.Intn(6),
				peak: 80.5 + math.Round(rng.Float64()*190)/10, label: l})
		}
		ser, ev := tunerFixture(80, sp)
		p := tunerParams{Current: 80, Step: 0.5, Hi: 100, MinVerdicts: 2, MinConfirmed: 1, StepDur: 5 * time.Minute}
		res := tunerSearch(ser, ev, p)
		if res.Status != "proposal" {
			continue
		}
		proposals++
		x := newTunerIdx(ev)
		_, at := tunerEval(ser, x, *res.Proposed, p.StepDur, nil)
		for c := range res.Cases {
			if _, ok := at[c]; !ok {
				t.Fatalf("round %d: proposal %v loses confirmed case %s", round, *res.Proposed, c)
			}
		}
		for v := p.Current + p.Step; v <= p.Hi; v += p.Step {
			st, cs := tunerEval(ser, x, v, p.StepDur, nil)
			keeps := true
			for c := range res.Cases {
				if _, ok := cs[c]; !ok {
					keeps = false
				}
			}
			if !keeps || st.Fires >= res.Now.Fires {
				continue
			}
			if st.Noise < res.At.Noise {
				t.Fatalf("round %d: %v drops more noise (%d left) than the proposal %v (%d left)", round, v, st.Noise, *res.Proposed, res.At.Noise)
			}
			if v < *res.Proposed-1e-9 && st.Noise == res.At.Noise {
				t.Fatalf("round %d: %v does as well as the proposal %v with a smaller change", round, v, *res.Proposed)
			}
		}
	}
	if proposals < 20 {
		t.Fatalf("only %d proposals in 300 rounds: the test checks too little", proposals)
	}
}

func TestTunerVerdicts(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	r := tunerRuleOf("dir_busy_bad")
	tr := config.Triage{Audit: []config.TriageEvent{
		{At: "2026-12-09T08:00:00Z", User: "dana", Key: "cause:director:0001", What: "snoozed until 2026-12-09T21:59:59Z: backup window"},
		{At: "2026-12-08T08:00:00Z", User: "yossi", Key: "cause:director:0001", What: "acknowledged: nightly backup, expected"},
		{At: "2026-12-07T08:00:00Z", User: "yossi", Key: "cause:director:0001", What: "acknowledged: on it, opened SR 1234"}, // working on it: not noise
		{At: "2026-12-07T08:00:00Z", User: "yossi", Key: "cause:pool:pf/a", What: "snoozed until 2026-12-08T00:00:00Z"},      // another rule
	}}
	recs := []*memory.Record{
		{ID: "INC-1", Start: now.Add(-48 * time.Hour), End: now.Add(-47 * time.Hour), Confirmed: memory.ConfirmYes, Fix: "moved initiators",
			Sig: memory.Signature{Causes: []string{"rc:director"}, Objects: []string{"array:0001", "director:0001/FA-1D"}}},
		{ID: "INC-2", Start: now.Add(-30 * time.Hour), Minutes: 20, Confirmed: memory.ConfirmNo, Sig: memory.Signature{Causes: []string{"rc:director"}, Objects: []string{"array:0001"}}},
		{ID: "INC-3", Start: now.Add(-20 * time.Hour), Fix: "rebooted", Sig: memory.Signature{Causes: []string{"rc:director"}, Objects: []string{"array:0002"}}},
		{ID: "INC-4", Start: now.Add(-20 * time.Hour), Sig: memory.Signature{Causes: []string{"rc:director"}, Objects: []string{"array:0002"}}}, // nothing said
		{ID: "INC-5", Start: now.Add(-20 * time.Hour), Confirmed: memory.ConfirmYes, Sig: memory.Signature{Causes: []string{"rc:pool"}}},        // another rule
	}
	ev := tunerVerdicts(r, tr, recs, now)
	var noise, real int
	for _, v := range ev {
		if v.Real {
			real++
		} else {
			noise++
		}
	}
	if noise != 3 || real != 2 {
		t.Fatalf("noise %d real %d, want 3 and 2: %+v", noise, real, ev)
	}
	// The snooze covers the night before it and the rest of that day.
	sn := ev[0]
	if sn.From != float64(time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC).Unix()) || sn.To != float64(time.Date(2026, 12, 9, 21, 59, 59, 0, time.UTC).Unix()) {
		t.Errorf("snooze span %v-%v", time.Unix(int64(sn.From), 0).UTC(), time.Unix(int64(sn.To), 0).UTC())
	}
	// A director firing on array 0001 during INC-1 is real even when also snoozed.
	x := newTunerIdx(append(ev, tunerVerdict{From: 0, To: 1e12, Match: []string{"cause:director:0001"}}))
	names := r.names(map[string]string{"array": "0001", "id": "FA-1D"})
	cs := map[string]float64{}
	at := float64(now.Add(-47*time.Hour - 30*time.Minute).Unix())
	if k, _ := x.verdict(names, replaySpan{First: at, Last: at, Peak: 90}, cs); k != "real" || cs["INC-1"] != 90 {
		t.Errorf("verdict %q cases %v", k, cs)
	}
}

// TestTunerDemoEstate: the demo plants a noisy director (nightly backup
// peaks, snoozed) and three confirmed overloads; the tuner proposes a limit
// between them that keeps all three, an admin rejects it (remembered) and
// accepts it (written as the threshold, with history).
func TestTunerDemoEstate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	defer SetThresholds(config.DefaultThresholds)
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	if _, _, ok := e.TunerDirector(); !ok {
		t.Fatal("the demo has no quiet director to plant")
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, NoBaselines: true})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	base := &config.Config{}
	base.API.Thresholds = config.DefaultThresholds
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL},
		Incidents: &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "demo", ReadEvery: time.Nanosecond}, Seed: e.IncidentHistory(time.Now())},
		Memory:    &MemoryConf{Engine: &memory.Engine{Store: &MemStore{}, ReadEvery: time.Nanosecond}, Seed: e.MemoryWithTuner()}}
	srv.Settings = &SettingsConf{Demo: true, Store: &MemStore{}, Base: func() (*config.Config, error) { return base, nil }}
	if t0, err := snaps.Get(); err == nil {
		fs, _ := t0.Findings(context.Background(), "")
		srv.SetTriage(demo.Triage(e, fs, time.Now()))
	}
	if err := srv.incidentCycle(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	get := func() tunerResp {
		var v tunerResp
		for i := 0; i < 600; i++ {
			if code := do(t, srv, "GET", "/api/tuner", "", &v); code != 200 {
				t.Fatalf("GET /api/tuner: %d", code)
			}
			if !v.Running && v.At != nil {
				return v
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("the tuner did not finish in a minute")
		return v
	}
	v := get()
	var dir *TunerRule
	for i := range v.Rules {
		if v.Rules[i].Rule == "dir_busy_bad" {
			dir = &v.Rules[i]
		}
	}
	if dir == nil || dir.Status != "proposal" || dir.Proposed == nil {
		t.Fatalf("no proposal for dir_busy_bad: %+v", v.Rules)
	}
	// Nightly peaks top out at 86.9 %, the overloads start at 93.8 %.
	if *dir.Proposed != 87 || dir.Now.Cases != 3 || dir.At.Cases != 3 || dir.Now.Noise < 15 || dir.At.Fires >= dir.Now.Fires {
		t.Fatalf("proposal %v: now %+v at %+v", *dir.Proposed, dir.Now, dir.At)
	}
	for _, c := range dir.Cases {
		if !c.Caught {
			t.Errorf("case %s lost", c.ID)
		}
	}
	if !strings.Contains(dir.Why, "still catches all 3 confirmed incidents") {
		t.Errorf("why: %s", dir.Why)
	}
	t.Log(dir.Why)
	// Reject: remembered, shown as rejected.
	body := `{"Rule":"dir_busy_bad","Value":87,"From":80,"Note":"backups move next month"}`
	var after tunerResp
	if code := do(t, srv, "POST", "/api/tuner/reject", body, &after); code != 200 {
		t.Fatalf("reject: %d", code)
	}
	if len(after.Decisions) != 1 || after.Decisions[0].Action != config.TunerRejected {
		t.Fatalf("decisions %+v", after.Decisions)
	}
	for _, r := range after.Rules {
		if r.Rule == "dir_busy_bad" && (r.Status != "rejected" || r.Decision == nil) {
			t.Errorf("after reject: %s %+v", r.Status, r.Decision)
		}
	}
	// A stale proposal is refused.
	if code := do(t, srv, "POST", "/api/tuner/accept", `{"Rule":"dir_busy_bad","Value":90,"From":80}`, nil); code != 409 {
		t.Errorf("accept of a value never proposed: %d, want 409", code)
	}
	// Accept: the threshold changes, with history.
	if code := do(t, srv, "POST", "/api/tuner/accept", strings.Replace(body, "backups move next month", "ok", 1), &after); code != 200 {
		t.Fatalf("accept: %d", code)
	}
	if lim().DirBusyBad != 87 {
		t.Errorf("dir_busy_bad in effect %v, want 87", lim().DirBusyBad)
	}
	_, ov, _, err := srv.readSettings(context.Background())
	if err != nil || ov.Thresholds == nil || ov.Thresholds.DirBusyBad != 87 || ov.Tuner == nil || len(*ov.Tuner) != 2 {
		t.Fatalf("overlay: %v %+v", err, ov)
	}
	if h := ov.History[len(ov.History)-1].What; !strings.Contains(h, "dir_busy_bad 80→87") || !strings.Contains(h, "rule tuner") {
		t.Errorf("history: %s", h)
	}
	// MCP: read only, the same answer.
	out, err := srv.tunerTool(context.Background(), "dir_busy_bad")
	if err != nil || len(out.(*tunerResp).Rules) != 1 {
		t.Fatalf("tool: %v %+v", err, out)
	}
}

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// Diagnosis accuracy against planted ground truth (docs/diagnosis-accuracy.md).
//
// TestDiagAccuracy builds the demo estate at site scale, diagnoses every
// scenario VM (one per cause, plus the combined, side-effect and decoy cases
// of internal/demo/cases_combo.go) and a fixed seeded sample of 2,000 other
// VMs, and scores the verdicts. -update rewrites docs/diagnosis-accuracy.md.
//
// TestDiagAccuracyLive scores a running stack against sansim's ground truth
// (`sansim -truth`): scripts/diag-accuracy.sh.

// accTruth is what one VM should get. Healthy: nothing planted and not slow
// (any cause is a false blame). Unknown: slow for reasons the truth does not
// name (only reported).
type accTruth struct {
	VC, VM            string
	Cause             string   // "" for a sample VM; "clean" for a fast scenario VM
	Also, SideEffects []string `json:",omitempty"`
	Decoys            []string `json:",omitempty"`
	Healthy           bool     `json:",omitempty"`
	Combo             bool     `json:",omitempty"`
}

// accScore is the scorer's tally.
type accScore struct {
	scen, scenOK, combo, comboOK int
	also, alsoOK                 int
	side, sideOK, sideBlamed     int
	decoy, decoyBlamed, decoyOut int
	extra                        int // scenario hypotheses (cause or contributor) the truth does not name
	healthy, healthyBlamed       int
	unknown                      int
	conf                         map[string][2]int // confidence -> scenario verdicts, correct
	misses, blames               []string
	unknownCases                 map[string]int
}

func (s *accScore) add(tr accTruth, v Verdict) {
	if s.conf == nil {
		s.conf, s.unknownCases = map[string][2]int{}, map[string]int{}
	}
	blamed := func(code string) bool { // the case, or a cause or contributor hypothesis
		if v.Case == code {
			return true
		}
		for _, h := range v.Hypotheses {
			if h.Case == code && (h.Role == "cause" || h.Role == "contributor") {
				return true
			}
		}
		return false
	}
	switch {
	case tr.Cause != "":
		s.scen++
		got := v.Case
		if tr.Cause == "clean" {
			got = v.State
		}
		ok := got == tr.Cause
		if ok {
			s.scenOK++
		} else {
			s.misses = append(s.misses, fmt.Sprintf("%s: %s, want %s", tr.VM, got, tr.Cause))
		}
		if tr.Combo {
			s.combo++
			if ok {
				s.comboOK++
			}
		}
		c := v.Confidence
		if c == "" {
			c = "(none)"
		}
		n := s.conf[c]
		n[0]++
		if ok {
			n[1]++
		}
		s.conf[c] = n
		named := map[string]bool{tr.Cause: true}
		for _, a := range tr.Also {
			named[a] = true
			s.also++
			if slices.ContainsFunc(v.Hypotheses, func(h Hypothesis) bool { return h.Case == a && h.Role == "contributor" }) {
				s.alsoOK++
			} else {
				s.misses = append(s.misses, fmt.Sprintf("%s: %s not a contributor", tr.VM, a))
			}
		}
		for _, x := range tr.SideEffects {
			named[x] = true
			s.side++
			if v.Case == x {
				s.sideBlamed++
				s.misses = append(s.misses, fmt.Sprintf("%s: side effect %s given as the cause", tr.VM, x))
			} else if slices.ContainsFunc(v.Hypotheses, func(h Hypothesis) bool { return h.Case == x && h.Role == "side-effect" }) {
				s.sideOK++
			} else {
				s.misses = append(s.misses, fmt.Sprintf("%s: %s not listed as a side effect", tr.VM, x))
			}
		}
		for _, d := range tr.Decoys {
			s.decoy++
			if blamed(d) {
				s.decoyBlamed++
				s.blames = append(s.blames, fmt.Sprintf("%s: decoy %s blamed", tr.VM, d))
			} else if slices.ContainsFunc(v.RuledOut, func(r string) bool { return strings.Contains(r, d) }) {
				s.decoyOut++
			}
		}
		for _, h := range v.Hypotheses {
			if (h.Role == "cause" || h.Role == "contributor") && !named[h.Case] {
				s.extra++
				s.blames = append(s.blames, fmt.Sprintf("%s: %s %s not planted", tr.VM, h.Role, h.Case))
			}
		}
	case tr.Healthy:
		s.healthy++
		if v.State == "cause" || slices.ContainsFunc(v.Hypotheses, func(h Hypothesis) bool { return h.Role == "cause" || h.Role == "contributor" }) {
			s.healthyBlamed++
			s.blames = append(s.blames, fmt.Sprintf("%s (healthy): %s", tr.VM, v.Case))
		}
	default:
		s.unknown++
		k := v.Case
		if k == "" {
			k = v.State
		}
		s.unknownCases[k]++
	}
}

func accPct(n, d int) string {
	if d == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%% (%d/%d)", 100*float64(n)/float64(d), n, d)
}

// table is the report in Markdown.
func (s *accScore) table(title string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### %s\n\n| Metric | Value |\n|---|---|\n", title)
	row := func(k, v string) { fmt.Fprintf(&b, "| %s | %s |\n", k, v) }
	row("Primary accuracy, all scenarios (case == planted cause)", accPct(s.scenOK, s.scen))
	row("Primary accuracy, combined cases", accPct(s.comboOK, s.combo))
	row("Contributor recall (Also listed as contributor)", accPct(s.alsoOK, s.also))
	row("Side-effect accuracy (listed as side-effect, not the case)", accPct(s.sideOK, s.side))
	row("Side effects given as the case", fmt.Sprint(s.sideBlamed))
	row("Decoys blamed (case or contributor)", fmt.Sprintf("%d of %d", s.decoyBlamed, s.decoy))
	row("Decoys named in RuledOut", fmt.Sprintf("%d of %d", s.decoyOut, s.decoy))
	row("Extra blames on scenario VMs (cause/contributor not planted)", fmt.Sprint(s.extra))
	row("False blames on healthy sample VMs", fmt.Sprintf("%d of %d", s.healthyBlamed, s.healthy))
	row("Sample VMs slow for unplanted reasons (not scored)", fmt.Sprint(s.unknown))
	b.WriteString("\nConfidence calibration (scenario verdicts):\n\n| Confidence | Correct |\n|---|---|\n")
	ks := make([]string, 0, len(s.conf))
	for k := range s.conf {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		fmt.Fprintf(&b, "| %s | %s |\n", k, accPct(s.conf[k][1], s.conf[k][0]))
	}
	if len(s.unknownCases) > 0 {
		b.WriteString("\nUnscored slow sample VMs by verdict: ")
		ks = ks[:0]
		for k := range s.unknownCases {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for i, k := range ks {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s %d", k, s.unknownCases[k])
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Thresholds, set from the first green run (docs/diagnosis-accuracy.md).
const (
	accMaxHealthyBlames = 0 // of the 2,000 sample: a fast VM with nothing planted never gets a cause
)

func (s *accScore) check(t *testing.T) {
	t.Helper()
	for _, m := range s.misses {
		t.Log("miss: " + m)
	}
	for _, m := range s.blames {
		t.Log("blame: " + m)
	}
	if s.scenOK != s.scen {
		t.Errorf("primary accuracy %s, want 100%%", accPct(s.scenOK, s.scen))
	}
	if s.alsoOK != s.also {
		t.Errorf("contributor recall %s, want 100%%", accPct(s.alsoOK, s.also))
	}
	if s.sideOK != s.side || s.sideBlamed > 0 {
		t.Errorf("side-effect accuracy %s, %d given as the case", accPct(s.sideOK, s.side), s.sideBlamed)
	}
	if s.decoyBlamed > 0 {
		t.Errorf("%d decoys blamed", s.decoyBlamed)
	}
	if s.healthyBlamed > accMaxHealthyBlames {
		t.Errorf("%d healthy sample VMs blamed, max %d", s.healthyBlamed, accMaxHealthyBlames)
	}
}

// accRun diagnoses every truth row with workers at once.
func accRun(t *testing.T, rows []accTruth, workers int, diag func(vc, vm string) (Verdict, error)) *accScore {
	out := make([]Verdict, len(rows))
	var wg sync.WaitGroup
	ch := make(chan int)
	var mu sync.Mutex
	var errs []string
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				v, err := diag(rows[i].VC, rows[i].VM)
				if err != nil {
					mu.Lock()
					errs = append(errs, fmt.Sprintf("%s/%s: %v", rows[i].VC, rows[i].VM, err))
					mu.Unlock()
				}
				out[i] = v
			}
		}()
	}
	for i := range rows {
		ch <- i
	}
	close(ch)
	wg.Wait()
	for _, e := range errs {
		t.Error(e)
	}
	s := &accScore{}
	for i, tr := range rows {
		s.add(tr, out[i])
	}
	return s
}

func TestDiagAccuracy(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the demo estate at site scale")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Events: demo.Events(e)}).Handler()

	var rows []accTruth
	scen := map[string]bool{}
	for _, sc := range e.Scenarios {
		scen[sc.VC+"/"+sc.VM] = true
		rows = append(rows, accTruth{VC: sc.VC, VM: sc.VM, Cause: sc.Cause, Also: sc.Also, SideEffects: sc.SideEffects,
			Decoys: sc.Decoys, Combo: strings.HasPrefix(sc.VM, "app-combo-")})
	}
	// A fixed sample of the other VMs: healthy when nothing makes them slow.
	r := rand.New(rand.NewPCG(20261210, 1))
	idx := r.Perm(len(e.VMs))
	for _, i := range idx {
		if len(rows) >= len(e.Scenarios)+2000 {
			break
		}
		v := e.VMs[i]
		if scen[v.VC+"/"+v.Name] {
			continue
		}
		rows = append(rows, accTruth{VC: v.VC, VM: v.Name, Healthy: v.Hot == 0})
	}
	start := time.Now()
	s := accRun(t, rows, 4, func(vc, name string) (Verdict, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/vms/"+vc+"/"+name+"/diagnosis", nil))
		var d Diagnosis
		if rec.Code != 200 {
			return d.Verdict, fmt.Errorf("status %d", rec.Code)
		}
		err := json.Unmarshal(rec.Body.Bytes(), &d)
		return d.Verdict, err
	})
	t.Logf("%d diagnoses in %s", len(rows), time.Since(start).Round(time.Second))
	rep := s.table(fmt.Sprintf("Demo estate, site scale: %d scenarios (%d combined), %d sample VMs", s.scen, s.combo, s.healthy+s.unknown))
	t.Log("\n" + rep)
	if *updateCauses {
		writeAccuracyDoc(t, rep)
	}
	s.check(t)
}

// writeAccuracyDoc replaces the generated part of docs/diagnosis-accuracy.md.
func writeAccuracyDoc(t *testing.T, rep string) {
	const p, mark = "../../docs/diagnosis-accuracy.md", "<!-- generated by TestDiagAccuracy -update -->\n"
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(b), mark)
	if err := os.WriteFile(p, []byte(head+mark+"\n"+rep), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDiagAccuracyLive scores a running stack against sansim's ground truth:
//
//	SANSET_ACC_API=http://127.0.0.1:18405 SANSET_ACC_TRUTH=/tmp/truth.json go test ./internal/api -run TestDiagAccuracyLive -v
//
// The truth file is `sansim -truth` output (a JSON list of accTruth rows).
// SANSET_ACC_WORKERS: requests at once (default 2: the stack may be shared).
func TestDiagAccuracyLive(t *testing.T) {
	base, tf := os.Getenv("SANSET_ACC_API"), os.Getenv("SANSET_ACC_TRUTH")
	if base == "" || tf == "" {
		t.Skip("SANSET_ACC_API and SANSET_ACC_TRUTH not set (scripts/diag-accuracy.sh)")
	}
	b, err := os.ReadFile(tf)
	if err != nil {
		t.Fatal(err)
	}
	var rows []accTruth
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	workers := 2
	fmt.Sscan(os.Getenv("SANSET_ACC_WORKERS"), &workers)
	cl := &http.Client{Timeout: 2 * time.Minute}
	s := accRun(t, rows, workers, func(vc, name string) (Verdict, error) {
		var d Diagnosis
		resp, err := cl.Get(base + "/api/vms/" + url.PathEscape(vc) + "/" + url.PathEscape(name) + "/diagnosis")
		if err != nil {
			return d.Verdict, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return d.Verdict, fmt.Errorf("status %d", resp.StatusCode)
		}
		err = json.NewDecoder(resp.Body).Decode(&d)
		return d.Verdict, err
	})
	t.Log("\n" + s.table(fmt.Sprintf("sansim stack %s: %d planted VMs, %d sample VMs", base, s.scen, s.healthy+s.unknown)))
	s.check(t)
}

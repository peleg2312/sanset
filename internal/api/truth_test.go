package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

// TestDiagnosisTruth compares SANset's "Why is it slow" verdicts and Home's
// root causes with what sansim planted (sim.PlantedCauses), against a
// running sansim stack (docs/simulation.md, "Diagnosis accuracy"):
//
//	SANSET_TRUTH_API=http://127.0.0.1:18105 SANSET_TRUTH_SCALE=full SANSET_TRUTH_DAY=bad \
//	  go test ./internal/api/ -run TestDiagnosisTruth -v -timeout 60m
//
// It prints recall per planted cause and precision per cause code, and fails
// when a class's recall or a code's precision falls under SANSET_TRUTH_MIN
// (default 0.8), or a healthy VM gets a cause. SANSET_TRUTH_SAMPLE caps the
// VMs asked per class (default: all slow VMs, 300 healthy ones);
// SANSET_TRUTH_WORKERS the requests at once (default 1: the stack may be shared).
// Skipped without SANSET_TRUTH_API.
func TestDiagnosisTruth(t *testing.T) {
	base := os.Getenv("SANSET_TRUTH_API")
	if base == "" {
		t.Skip("SANSET_TRUTH_API not set: needs a running sansim stack")
	}
	scale := sim.Small
	if os.Getenv("SANSET_TRUTH_SCALE") == "full" {
		scale = sim.Full
	}
	e := sim.New(scale, 1)
	if os.Getenv("SANSET_TRUTH_DAY") != "normal" {
		e.MakeBadDay()
	}
	truth := e.PlantedCauses()
	minOK := 0.8
	if v, err := strconv.ParseFloat(os.Getenv("SANSET_TRUTH_MIN"), 64); err == nil {
		minOK = v
	}
	sample, _ := strconv.Atoi(os.Getenv("SANSET_TRUTH_SAMPLE"))
	if m := time.Now().Minute(); m < 5 || m >= 20 {
		t.Logf("minute %d: a bad-day outage (aria-1 20-34, Unisphere 2 40-59) or its refill skews the results; run at minutes 5-19", m)
	}
	rep := truthReport(t, base, truth, sample)
	t.Log("\n" + rep.String())
	for _, c := range rep.classes() {
		r := rep.byClass[c]
		if c != "healthy" && r.n >= 5 && r.recall() < minOK {
			t.Errorf("planted %s: recall %.2f < %.2f", c, r.recall(), minOK)
		}
	}
	for code, p := range rep.byCode {
		if p.n >= 5 && p.precision() < minOK {
			t.Errorf("verdict %s: precision %.2f < %.2f", code, p.precision(), minOK)
		}
	}
	if h := rep.byClass["healthy"]; h != nil && h.n-h.ok > 0 {
		t.Errorf("%d of %d healthy VMs got a cause: %v", h.n-h.ok, h.n, h.wrongTop())
	}
}

type truthClass struct {
	n, ok, homeN, homeOK int
	wrong                map[string]int
	homeWrong            map[string]int
	examples             []string
}

func (c *truthClass) recall() float64 {
	if c.n == 0 {
		return 1
	}
	return float64(c.ok) / float64(c.n)
}

func (c *truthClass) wrongTop() string {
	type kv struct {
		k string
		n int
	}
	var xs []kv
	for k, n := range c.wrong {
		xs = append(xs, kv{k, n})
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i].n > xs[j].n || xs[i].n == xs[j].n && xs[i].k < xs[j].k })
	var b []string
	for _, x := range xs[:min(len(xs), 4)] {
		b = append(b, fmt.Sprintf("%s %d", x.k, x.n))
	}
	return strings.Join(b, ", ")
}

type truthCode struct{ n, ok int }

func (c *truthCode) precision() float64 {
	if c.n == 0 {
		return 1
	}
	return float64(c.ok) / float64(c.n)
}

type truthRep struct {
	byClass map[string]*truthClass
	byCode  map[string]*truthCode
	homeRow map[string][2]int // Home cause kind -> VMs, slow VMs placed
}

func (r *truthRep) classes() []string {
	var cs []string
	for c := range r.byClass {
		cs = append(cs, c)
	}
	sort.Strings(cs)
	return cs
}

func (r *truthRep) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-14s %6s %8s %10s  %s\n", "planted", "VMs", "recall", "home", "wrong verdicts (top)")
	for _, c := range r.classes() {
		x := r.byClass[c]
		home := "-"
		if x.homeN > 0 {
			home = fmt.Sprintf("%d/%d", x.homeOK, x.homeN)
		}
		fmt.Fprintf(&b, "%-14s %6d %8.2f %10s  %s\n", c, x.n, x.recall(), home, x.wrongTop())
		if len(x.homeWrong) > 0 {
			fmt.Fprintf(&b, "%-14s home wrong: %v\n", "", x.homeWrong)
		}
		for _, ex := range x.examples {
			fmt.Fprintf(&b, "%-14s e.g. %s\n", "", ex)
		}
	}
	var codes []string
	for c := range r.byCode {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	fmt.Fprintf(&b, "\n%-22s %6s %9s\n", "verdict", "named", "precision")
	for _, c := range codes {
		fmt.Fprintf(&b, "%-22s %6d %9.2f\n", c, r.byCode[c].n, r.byCode[c].precision())
	}
	return b.String()
}

// truthReport asks the stack for every slow VM's diagnosis (and a sample of
// healthy ones) and for Home's root causes, and scores them.
func truthReport(t *testing.T, base string, truth map[string]sim.Planted, sample int) *truthRep {
	cl := &http.Client{Timeout: 2 * time.Minute}
	getJSON := func(path string, out any) error {
		resp, err := cl.Get(base + path)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
	keys := make([]string, 0, len(truth))
	for k := range truth {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	byClass := map[string][]string{}
	for _, k := range keys {
		c := truth[k].Class
		if !truth[k].Slow {
			c = "healthy"
		}
		byClass[c] = append(byClass[c], k)
	}
	var ask []string
	for c, ks := range byClass {
		lim := sample
		if c == "healthy" && lim == 0 {
			lim = 300
		}
		if lim <= 0 || len(ks) <= lim {
			ask = append(ask, ks...)
			continue
		}
		for i := 0; i < lim; i++ { // spread over the estate
			ask = append(ask, ks[i*len(ks)/lim])
		}
	}
	rep := &truthRep{byClass: map[string]*truthClass{}, byCode: map[string]*truthCode{}, homeRow: map[string][2]int{}}
	var mu sync.Mutex
	jobs := make(chan string)
	var wg sync.WaitGroup
	workers, _ := strconv.Atoi(os.Getenv("SANSET_TRUTH_WORKERS"))
	done := 0
	for w := 0; w < max(workers, 1); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				vc, name, _ := strings.Cut(k, "/")
				var d Diagnosis
				err := getJSON("/api/vms/"+url.PathEscape(vc)+"/"+url.PathEscape(name)+"/diagnosis", &d)
				p := truth[k]
				c := p.Class
				if !p.Slow {
					c = "healthy"
				}
				got := d.Verdict.Case
				if err != nil {
					got = "error"
				} else if got == "" {
					got = "(" + d.Verdict.State + ")"
				}
				mu.Lock()
				if done++; done%200 == 0 {
					t.Logf("%d of %d asked", done, len(ask))
				}
				x := rep.byClass[c]
				if x == nil {
					x = &truthClass{wrong: map[string]int{}, homeWrong: map[string]int{}}
					rep.byClass[c] = x
				}
				x.n++
				ok := slices.Contains(p.Want, got) || !p.Slow && d.Verdict.State != "cause"
				if ok {
					x.ok++
				} else {
					x.wrong[got]++
					if len(x.examples) < 3 {
						x.examples = append(x.examples, k+": "+got+": "+d.Verdict.Title)
					}
				}
				if d.Verdict.State == "cause" && got != "error" {
					pc := rep.byCode[got]
					if pc == nil {
						pc = &truthCode{}
						rep.byCode[got] = pc
					}
					pc.n++
					if ok {
						pc.ok++
					}
				}
				mu.Unlock()
			}
		}()
	}
	for _, k := range ask {
		jobs <- k
	}
	close(jobs)
	wg.Wait()

	// Home: the slow VMs it lists, each with its cause key ("kind:...").
	var est Estate
	if err := getJSON("/api/estate", &est); err != nil {
		t.Logf("estate: %v", err)
		return rep
	}
	for _, v := range est.Slow {
		p, ok := truth[v.VC+"/"+v.Name]
		if !ok {
			continue
		}
		c := p.Class
		if !p.Slow {
			c = "healthy"
		}
		x := rep.byClass[c]
		if x == nil {
			x = &truthClass{wrong: map[string]int{}, homeWrong: map[string]int{}}
			rep.byClass[c] = x
		}
		kind, _, _ := strings.Cut(v.Cause, ":")
		x.homeN++
		if slices.Contains(p.Home, kind) {
			x.homeOK++
		} else {
			x.homeWrong[cmpOr(kind, "(none)")]++
		}
	}
	return rep
}

func cmpOr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

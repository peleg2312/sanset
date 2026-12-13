package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// fpFake answers the loader's reads: every family has two objects, and
// "avg_over_time(...[1h])" (hourly) or "[240m]" (blocks) give fixed values
// at every step. It counts reads and remembers their ranges.
type fpFake struct {
	reads  int
	ranges []string
}

func (f *fpFake) QueryRange(_ context.Context, q string, start, end time.Time, step time.Duration) ([]metrics.Series, error) {
	f.reads++
	f.ranges = append(f.ranges, fmt.Sprintf("%s %d..%d/%v", q[:min(len(q), 60)], start.Unix(), end.Unix(), step))
	var lab []map[string]string
	switch {
	case strings.Contains(q, "storage_group") || strings.Contains(q, "sanset_powermax_sg_"):
		lab = []map[string]string{{"array": "000197900001", "id": "SG_A", "sg": "SG_A"}, {"array": "000197900001", "id": "SG_B", "sg": "SG_B"}}
	case strings.Contains(q, "sanset_vm_"):
		lab = []map[string]string{{"vc": "vc1", "vm": "web01"}, {"vc": "vc2", "vm": "web01"}}
	default:
		return nil, nil
	}
	if strings.HasPrefix(q, "count by") {
		var out []metrics.Series
		for _, l := range lab {
			out = append(out, metrics.Series{Labels: l, Points: [][2]float64{{float64(end.Unix()), 1}}})
		}
		return out, nil
	}
	val := map[string]float64{"host_reads": 600, "host_writes": 400, "mb_read": 600 * 16.0 / 1024, "mb_written": 400 * 8.0 / 1024,
		"host_mbs": (600*16 + 400*8) / 1024.0, "percent_random_io": 70, "unreducible": 30, "reducible": 70,
		"vm_read_iops": 100, "vm_write_iops": 300, "read_kbps": 100 * 32, "write_kbps": 300 * 4}
	v := 0.0
	for k, x := range val {
		if strings.Contains(q, k) && (k != "reducible" || !strings.Contains(q, "unreducible")) {
			v = x
		}
	}
	var out []metrics.Series
	for _, l := range lab {
		s := metrics.Series{Labels: l}
		for t := start; !t.After(end); t = t.Add(step) {
			s.Points = append(s.Points, [2]float64{float64(t.Unix()), v})
		}
		out = append(out, s)
	}
	return out, nil
}

// The loader fills hours and blocks with the right values, per object
// (names repeat across vCenters), then reads only what is new.
func TestFingerprintFill(t *testing.T) {
	f := &fpFake{}
	vc := &VMClient{Direct: f}
	st := fingerprint.NewStore()
	now := time.Date(2026, 12, 8, 14, 20, 0, 0, time.UTC)
	kinds := map[string]bool{"sg": true, "vm": true}
	fs, err := FingerprintFill(context.Background(), vc, st, now, kinds)
	if err != nil {
		t.Fatal(err)
	}
	// A cold start reads one week per run.
	if fs.Hours["sg"] != 7*24 || fs.Blocks["vm"] != 7*6 {
		t.Fatalf("cold start read %+v", fs)
	}
	for i := 0; i < 5; i++ {
		if _, err := FingerprintFill(context.Background(), vc, st, now, kinds); err != nil {
			t.Fatal(err)
		}
	}
	h := fingerprint.HourOf(now)
	if st.Through["sg"] != h || st.Through["vm/b"] != h/4 {
		t.Fatalf("through %v, want hour %d", st.Through, h)
	}
	a := st.Get(fingerprint.Key{Kind: "sg", System: "000197900001", ID: "SG_A"})
	v1 := st.Get(fingerprint.Key{Kind: "vm", System: "vc1", ID: "web01"})
	v2 := st.Get(fingerprint.Key{Kind: "vm", System: "vc2", ID: "web01"})
	if a == nil || v1 == nil || v2 == nil {
		t.Fatalf("objects: %d", st.Len())
	}
	b := h/4 - 1
	check := func(name string, got, want, tol float64) {
		if got != got || got < want-tol || got > want+tol {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	check("sg iops", a.Hour(h-1), 1000, 40)
	check("sg iops 5 weeks back", a.Hour(h-fingerprint.Hours+1), 1000, 40)
	check("sg write share", a.BlockAt(fingerprint.BWFrac, b), 0.4, 0.01)
	check("sg read size", a.BlockAt(fingerprint.BRSz, b), 4, 0.05)  // 16 KB
	check("sg write size", a.BlockAt(fingerprint.BWSz, b), 3, 0.05) // 8 KB
	check("sg random", a.BlockAt(fingerprint.BRand, b), 0.7, 0.01)
	check("sg unreducible", a.BlockAt(fingerprint.BUnred, b), 0.3, 0.01)
	check("vm write share", v2.BlockAt(fingerprint.BWFrac, b), 0.75, 0.01)
	check("vm read size", v2.BlockAt(fingerprint.BRSz, b), 5, 0.05) // 32 KB
	// An hour later: one step per read, no system listing.
	f.reads, f.ranges = 0, nil
	fs, err = FingerprintFill(context.Background(), vc, st, now.Add(time.Hour), kinds)
	if err != nil {
		t.Fatal(err)
	}
	if fs.Hours["sg"] != 1 || fs.Blocks["sg"] != 0 && fs.Blocks["sg"] != 1 {
		t.Errorf("incremental: %+v", fs)
	}
	for _, r := range f.ranges {
		if strings.HasPrefix(r, "count by") {
			t.Errorf("incremental read listed systems: %s", r)
		}
	}
	if f.reads > 14 {
		t.Errorf("%d reads for one new hour", f.reads)
	}
}

// Demo estate: the fake collector serves the real engine's report; the page
// lists the planted cases with words, and an object's detail has its parts.
func TestDemoFingerprints(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	defer col.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{Direct: dm}, CollectorURL: col.URL}
	h := srv.Handler()
	t0 := time.Now()
	var list fpListResp
	if code := get(t, h, "/api/fingerprints?limit=50", &list); code != 200 {
		t.Fatalf("list: %d", code)
	}
	t.Logf("first answer %v: %d objects, %d changed, %d types, run %d ms", time.Since(t0), list.Objects, list.Changed, len(list.Types), list.RunMs)
	planted := dm.FingerprintPlanted()
	found := map[string]bool{}
	fps := 0
	for _, r := range list.Rows {
		k := fingerprint.Key{Kind: r.Kind, System: r.System, ID: r.ID}
		if p := planted[k]; p != "" {
			found[p] = true
			if len(r.Explain) == 0 {
				t.Errorf("%s: no words", p)
			}
		} else {
			fps++
		}
	}
	for _, p := range fingerprint.Plants {
		if !found[p] {
			t.Errorf("planted %s not listed: %+v", p, list.Rows)
		}
	}
	if fps > list.Objects/200+1 {
		t.Errorf("%d unplanted objects flagged of %d", fps, list.Objects)
	}
	if len(list.Types) < 3 || list.Objects < 1000 {
		t.Errorf("types %d objects %d", len(list.Types), list.Objects)
	}
	// Ransomware first by impact, and it says unreducible.
	if r := list.Rows[0]; planted[fingerprint.Key{Kind: r.Kind, System: r.System, ID: r.ID}] != fingerprint.PlantRansomware ||
		!strings.Contains(strings.Join(r.Explain, " "), "unreducible") {
		t.Errorf("first row: %+v", r)
	}
	// Kind filter.
	var sgs fpListResp
	get(t, h, "/api/fingerprints?kind=sg", &sgs)
	for _, r := range sgs.Rows {
		if r.Kind != "sg" {
			t.Errorf("kind=sg gave %s", r.Kind)
		}
	}
	if code := get(t, h, "/api/fingerprints?kind=disk", &sgs); code != 400 {
		t.Errorf("bad kind: %d", code)
	}
	// Detail of a planted LUN (its id holds slashes).
	for k, p := range planted {
		if p != fingerprint.PlantQuiet {
			continue
		}
		var d fingerprint.Detail
		path := "/api/fingerprints/" + k.Kind + "/" + url.PathEscape(k.System) + "/" + k.ID
		if code := get(t, h, path, &d); code != 200 {
			t.Fatalf("detail %s: %d", path, code)
		}
		if d.Status != fingerprint.StatusChanged || len(d.Profile) != 168 || len(d.BaseProf) != 168 || len(d.Features) < 5 ||
			len(d.Changes) == 0 || len(d.LooksLike) == 0 || len(d.Days) != 7 {
			t.Errorf("detail: %+v", d)
		}
	}
	if code := get(t, h, "/api/fingerprints/sg/nope/nope", nil); code != 404 {
		t.Errorf("unknown object: %d", code)
	}
	// The MCP tool says the same in words.
	ans, err := srv.workloadChanges(context.Background(), "", 5)
	if err != nil || !strings.Contains(fmt.Sprint(ans), "unreducible") {
		t.Errorf("workload_changes: %v %v", err, ans)
	}
}

package grafana

import (
	"bytes"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var update = flag.Bool("update", false, "write deploy/grafana from this package")

const dir = "../../deploy/grafana"

// TestFilesUpToDate fails when deploy/grafana differs from the code.
func TestFilesUpToDate(t *testing.T) {
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		p := filepath.Join(dir, name)
		if *update {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is out of date: run go test ./internal/grafana -update", p)
		}
	}
	for _, sub := range []string{"dashboards", "dashboards-victoriametrics", "alerts"} {
		ents, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range ents {
			if _, ok := files[sub+"/"+e.Name()]; !ok {
				t.Errorf("%s/%s is not generated any more: delete it", sub, e.Name())
			}
		}
	}
}

// TestFilesParse checks the outputs are valid JSON/YAML with unique ids.
func TestFilesParse(t *testing.T) {
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	uids := map[string]bool{}
	for name, b := range files {
		var v any
		if strings.HasSuffix(name, ".json") {
			err = json.Unmarshal(b, &v)
			var d struct {
				UID    string
				Panels []struct {
					ID      int
					GridPos struct{ X, W int }
					Targets []struct{ RefID string }
				}
			}
			_ = json.Unmarshal(b, &d)
			if uids[d.UID] {
				t.Errorf("%s: duplicate dashboard uid %s", name, d.UID)
			}
			uids[d.UID] = true
			ids := map[int]bool{}
			for _, p := range d.Panels {
				if ids[p.ID] {
					t.Errorf("%s: duplicate panel id %d", name, p.ID)
				}
				ids[p.ID] = true
				if p.GridPos.X+p.GridPos.W > 24 {
					t.Errorf("%s: panel %d wider than the dashboard", name, p.ID)
				}
			}
		} else {
			err = yaml.Unmarshal(b, &v)
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	ru := map[string]bool{}
	for _, r := range Rules() {
		if ru[uid(r.Name)] {
			t.Errorf("duplicate rule uid %s", uid(r.Name))
		}
		ru[uid(r.Name)] = true
	}
}

// exprs returns every query in the pack.
func exprs() []string {
	var out []string
	for _, r := range Rules() {
		out = append(out, r.Expr())
	}
	for _, d := range Dashboards() {
		for _, p := range d.Panels {
			for _, t := range p.Targets {
				out = append(out, t.Expr)
			}
		}
		for _, v := range d.Vars {
			out = append(out, v.Query)
		}
	}
	return out
}

// TestQueriesUseRealMetrics catches a misspelt series name: every sanset_*
// name a query uses must appear in SANset's own code.
func TestQueriesUseRealMetrics(t *testing.T) {
	var src bytes.Buffer
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "grafana") {
			return err
		}
		b, err := os.ReadFile(p)
		src.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	harvest := map[string]bool{"lun_avg_write_latency": true, "lun_avg_read_latency": true, "lun_average_write_latency": true, "lun_average_read_latency": true}
	name := regexp.MustCompile(`\b[a-z][a-z0-9_]*\b`)
	seen := map[string]bool{}
	for _, e := range exprs() {
		if strings.Count(e, "(") != strings.Count(e, ")") || strings.Count(e, "{") != strings.Count(e, "}") {
			t.Errorf("unbalanced: %s", e)
		}
		for _, n := range name.FindAllString(e, -1) {
			if strings.HasPrefix(n, "sanset_") || strings.HasPrefix(n, "lun_") {
				seen[n] = true
			}
		}
	}
	var names []string
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !harvest[n] && !bytes.Contains(src.Bytes(), []byte(`"`+n)) {
			t.Errorf("%s is not a metric SANset writes", n)
		}
	}
}

// TestHarvestPanelsUseHarvestSource: a site Harvest writes to its own
// database, so panels on Harvest's series read the "harvest" data source
// variable and every other panel reads SANset's.
func TestHarvestPanelsUseHarvestSource(t *testing.T) {
	for _, d := range Dashboards() {
		for _, p := range d.Panels {
			harvest := false
			for _, tg := range p.Targets {
				if strings.Contains(tg.Expr, "lun_") {
					harvest = true
				}
			}
			if p.Type == "row" {
				continue
			}
			if got := p.Datasource["uid"] == "${harvest}"; got != harvest {
				t.Errorf("%s/%s: harvest data source %v, want %v", d.UID, p.Title, got, harvest)
			}
		}
		b, _ := json.Marshal(d.json())
		if hasVar := strings.Contains(string(b), `"name":"harvest"`); hasVar != d.usesHarvest() {
			t.Errorf("%s: harvest variable %v, panels use it %v", d.UID, hasVar, d.usesHarvest())
		}
	}
}

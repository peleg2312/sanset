package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// Every route registered on the mux has a line in routes_doc.go, and every
// line names a route that exists.
func TestEveryRouteDocumented(t *testing.T) {
	routes := routePatterns(t)
	if len(routeDocs) != len(routeDocList) {
		t.Errorf("routes_doc.go names a route twice (%d lines, %d routes)", len(routeDocList), len(routeDocs))
	}
	have := map[string]bool{}
	for _, p := range routes {
		have[p] = true
		d, ok := routeDocs[p]
		if !ok {
			t.Errorf("%s has no entry in routes_doc.go (add one line: Sum, Query)", p)
			continue
		}
		if strings.TrimSpace(d.Sum) == "" {
			t.Errorf("%s: empty Sum in routes_doc.go", p)
		}
		for _, x := range []any{d.Body, d.Resp} {
			if x != nil && reflect.TypeOf(x).Kind() != reflect.Pointer {
				t.Errorf("%s: Body and Resp are (*T)(nil), got %T", p, x)
			}
		}
	}
	for p := range routeDocs {
		if !have[p] {
			t.Errorf("routes_doc.go: %s is not a route any more", p)
		}
	}
}

func TestOpenAPIServed(t *testing.T) {
	h := walkServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/openapi.json", nil))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var doc struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]map[string]struct {
			Summary    string `json:"summary"`
			Parameters []struct {
				Name, In string
			} `json:"parameters"`
			Responses map[string]struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi %q", doc.OpenAPI)
	}
	gets := 0
	for _, ops := range doc.Paths {
		if _, ok := ops["get"]; ok {
			gets++
		}
	}
	if gets < 150 {
		t.Errorf("%d GET routes documented, want 150+", gets)
	}
	vms := doc.Paths["/api/vms"]["get"]
	var names []string
	for _, p := range vms.Parameters {
		names = append(names, p.Name)
	}
	for _, want := range []string{"q", "vc", "sort", "limit", "offset"} {
		if !slices.Contains(names, want) {
			t.Errorf("/api/vms: no %q parameter in %v", want, names)
		}
	}
	vm := doc.Paths["/api/vms/{vc}/{name}/diagnosis"]["get"]
	if len(vm.Parameters) < 2 || vm.Parameters[0].In != "path" {
		t.Errorf("diagnosis path parameters: %+v", vm.Parameters)
	}
	if ref, _ := vm.Responses["200"].Content["application/json"].Schema["$ref"].(string); ref != "#/components/schemas/Diagnosis" {
		t.Errorf("diagnosis answer from the Go type: %q", ref)
	}
	// Every $ref resolves.
	var refs func(v any)
	refs = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if r, ok := x["$ref"].(string); ok {
				if _, ok := doc.Components.Schemas[strings.TrimPrefix(r, "#/components/schemas/")]; !ok {
					t.Errorf("dangling %s", r)
				}
			}
			for _, e := range x {
				refs(e)
			}
		case []any:
			for _, e := range x {
				refs(e)
			}
		}
	}
	var all any
	json.Unmarshal(rec.Body.Bytes(), &all)
	refs(all)
	if n := rec.Body.Len(); n > 4<<20 {
		t.Errorf("openapi.json is %d bytes", n)
	}
	// Sign-in routes are left out when sign-in is off here.
	if _, ok := doc.Paths["/api/login"]; ok {
		t.Error("/api/login listed without sign-in")
	}
}

func TestSchemaFromTypes(t *testing.T) {
	type inner struct {
		A int `json:"a"`
	}
	type outer struct {
		inner
		Name  string
		Skip  string   `json:"-"`
		Opt   *float64 `json:",omitempty"`
		List  []inner
		ByKey map[string]bool
		priv  int
		Raw   json.RawMessage
	}
	g := &schemaGen{comps: map[string]any{}, names: map[reflect.Type]string{}}
	sc := g.of(reflect.TypeOf(outer{}))
	ref, _ := sc["$ref"].(string)
	o, _ := g.comps[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
	props, _ := o["properties"].(map[string]any)
	var keys []string
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"ByKey", "List", "Name", "Opt", "Raw", "a"}; !slices.Equal(keys, want) {
		t.Errorf("properties %v, want %v", keys, want)
	}
	if props["Opt"].(map[string]any)["type"] != "number" {
		t.Errorf("Opt: %v", props["Opt"])
	}
}

// TestAPIDocShapes captures the answer shape of each GET route without a Go
// type in routes_doc.go from a small demo estate, into apidoc_shapes.json.
// Run after adding routes: APIDOC_UPDATE=1 go test ./internal/api/ -run TestAPIDocShapes
func TestAPIDocShapes(t *testing.T) {
	if os.Getenv("APIDOC_UPDATE") == "" {
		t.Skip("APIDOC_UPDATE=1 rewrites apidoc_shapes.json")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 60, VMs: 600})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	defer col.Close()
	s, _ := settingsServer(t, "everyone")
	s.Snaps = &Snapshots{}
	if err := s.Snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	s.Metrics, s.CollectorURL = &VMClient{URL: vm.URL}, col.URL
	s.Plans = &PlanBook{Store: &MemStore{}}
	s.Views = &ViewBook{Store: &MemStore{}, Seed: func() []SavedView {
		var out []SavedView
		for _, v := range e.SampleViews() {
			out = append(out, SavedView{ID: v.ID, Name: v.Name, Path: v.Path, Query: v.Query, By: v.By})
		}
		return out
	}}
	h := s.Handler()
	// Real names for the path slots.
	vals := map[string]string{"kind": "sg", "section": "thresholds", "sheet": "vms.csv", "id": "1"}
	var vms struct{ Rows []struct{ VC, Name string } }
	get(t, h, "/api/vms?limit=1", &vms)
	if len(vms.Rows) > 0 {
		vals["vc"], vals["name"] = vms.Rows[0].VC, vms.Rows[0].Name
	}
	var luns struct{ Rows []struct{ NAA string } }
	get(t, h, "/api/luns?limit=1", &luns)
	if len(luns.Rows) > 0 {
		vals["naa"] = luns.Rows[0].NAA
	}
	var fab struct {
		Switches []struct{ Name string }
		FIs      []struct{ Domain, Side string }
	}
	get(t, h, "/api/fabric", &fab)
	if len(fab.Switches) > 0 {
		vals["switch"] = fab.Switches[0].Name
	}
	if len(fab.FIs) > 0 {
		vals["domain"], vals["side"] = fab.FIs[0].Domain, fab.FIs[0].Side
	}
	out := map[string]any{}
	var pats []string
	for p, d := range routeDocs {
		if strings.HasPrefix(p, "GET /api/") && d.Resp == nil && !strings.Contains(p, "export") && p != "GET /api/openapi.json" {
			pats = append(pats, p)
		}
	}
	sort.Strings(pats)
	for _, p := range pats {
		path := strings.TrimPrefix(p, "GET ")
		target := fillPath(path, func(n string) string { return vals[n] })
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", target, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Logf("%s: %d, no shape", target, rec.Code)
			continue
		}
		var v any
		if json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			continue
		}
		out[p] = map[string]any{"Schema": shapeOf(v, 0), "Example": trimExample(v, 0)}
	}
	b, _ := json.MarshalIndent(out, "", " ")
	if err := os.WriteFile("apidoc_shapes.json", append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d shapes, %d bytes", len(out), len(b))
}

// shapeOf infers a schema from a decoded JSON value.
func shapeOf(v any, depth int) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		if depth >= 5 {
			return map[string]any{"type": "object"}
		}
		props := map[string]any{}
		for k, e := range x {
			props[k] = shapeOf(e, depth+1)
		}
		return map[string]any{"type": "object", "properties": props}
	case []any:
		if len(x) == 0 || depth >= 5 {
			return map[string]any{"type": "array"}
		}
		return map[string]any{"type": "array", "items": shapeOf(x[0], depth+1)}
	case string:
		return map[string]any{"type": "string"}
	case float64:
		return map[string]any{"type": "number"}
	case bool:
		return map[string]any{"type": "boolean"}
	}
	return map[string]any{}
}

// trimExample keeps a small example: one item per list, short strings, 3 levels.
func trimExample(v any, depth int) any {
	switch x := v.(type) {
	case map[string]any:
		if depth >= 3 {
			return map[string]any{}
		}
		out := map[string]any{}
		for k, e := range x {
			out[k] = trimExample(e, depth+1)
		}
		return out
	case []any:
		if len(x) == 0 || depth >= 3 {
			return []any{}
		}
		return []any{trimExample(x[0], depth+1)}
	case string:
		if r := []rune(x); len(r) > 60 {
			return string(r[:60]) + "…"
		}
	}
	return v
}

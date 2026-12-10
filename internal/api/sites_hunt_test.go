package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/peleg2312/sanset/internal/analysis"
)

var huntNames = map[string]string{"A1": "maof", "A2": "fn", "vc1": "maof", "vc2": "fn", "mds-1": "maof", "mds-2": "fn"}

func TestOffAtSite(t *testing.T) {
	all := []OffNormal{{Kind: "sg", System: "A1", ID: "x"}, {Kind: "sg", System: "A2", ID: "y"}, {Kind: "sg", System: "A2", ID: "z"}, {Kind: "vm", System: "unknown", ID: "q"}}
	var out insightsResp
	keep := offAtSite(&out, all, "fn", huntNames)
	if len(keep) != 3 || out.OffNormalTotal != 3 || out.OffNormalByKind["sg"] != 2 || len(out.OffNormal) != 3 {
		t.Errorf("fn: %d kept, total %d, kinds %v", len(keep), out.OffNormalTotal, out.OffNormalByKind)
	}
	if len(all) != 4 {
		t.Error("the cached list was changed")
	}
}

func TestExamplesAt(t *testing.T) {
	ex := []WhatIfExample{
		{Title: "a", Req: WhatIfReq{Objects: []string{"A1/SG_X"}}},
		{Title: "b", Req: WhatIfReq{Objects: []string{"A2/SG_Y"}}},
		{Title: "c", Req: WhatIfReq{Action: "new"}},
		{Title: "d", Req: WhatIfReq{Objects: []string{"vm:foo"}, Target: "A1"}},
	}
	var got string
	for _, e := range examplesAt(ex, "maof", huntNames) {
		got += e.Title
	}
	if got != "acd" {
		t.Errorf("maof examples %q", got)
	}
}

func TestRestrictIndex(t *testing.T) {
	b := analysis.NewAttrBuilder()
	for _, k := range []string{"vc1/a", "vc1/b", "vc2/c"} {
		id := b.Item(k)
		b.Add(id, "array", "A1")
		if k == "vc2/c" {
			b.Add(id, "array", "A2")
		}
	}
	ix := b.Build()
	r := ix.Restrict(func(k string) bool { return k[:3] == "vc1" })
	if len(r.Items) != 2 || r.ItemID("vc2/c") != -1 || r.ItemID("vc1/b") != 1 {
		t.Fatalf("items %v", r.Items)
	}
	for v, val := range r.Values {
		if (val == "A1" && r.Count[v] != 2) || (val == "A2" && r.Count[v] != 0) {
			t.Errorf("%s count %d", val, r.Count[v])
		}
	}
	if len(ix.Items) != 3 || ix.Count[0] != 3 {
		t.Error("the full index was changed")
	}
}

// An Ask run at a picked site reads every list through its site filter; an
// explicit site= in a tool call wins.
func TestToolGetAddsSite(t *testing.T) {
	var seen []string
	s := &Server{routes: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	})}
	ctx := context.WithValue(context.Background(), askSiteKey{}, "fn")
	q := url.Values{"limit": {"5"}}
	s.get(ctx, "/api/vms", q)
	s.get(ctx, "/api/vms", url.Values{"site": {"maof"}})
	s.get(context.Background(), "/api/vms", nil)
	if seen[0] != "limit=5&site=fn" || seen[1] != "site=maof" || seen[2] != "" {
		t.Errorf("queries %q", seen)
	}
	if q.Get("site") != "" {
		t.Error("the caller's query was changed")
	}
}

func TestFreshnessAtSiteNoCovers(t *testing.T) {
	f := &freshnessResp{Sources: []SourceAge{
		{Type: "mds", Name: "mds-1", Stale: true, Note: "mds-1 late"}, {Type: "mds", Name: "mds-2", Stale: true}, {Type: "ocp", Name: "ocp-x"},
	}, StaleCount: 2}
	g := f.atSite("maof", huntNames)
	if len(g.Sources) != 2 || g.StaleCount != 1 || g.note([]string{"mds"}) == "" {
		t.Errorf("sources %+v count %d", g.Sources, g.StaleCount)
	}
}

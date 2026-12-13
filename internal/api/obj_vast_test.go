package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/vast"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestObjVastPages: a VAST volume's "Mapped to" rows carry the host's NQN and
// its ESXi host (vast_maps holds the host name), and an OpenShift block PV on
// VAST links its cluster and volume to their object pages.
func TestObjVastPages(t *testing.T) {
	const nguid = "d1112233445566778899aabbccddeeff"
	e, err := kuparashit.Parse([]byte(`{"vc":"vc-a",
 "esx":{"esx0081":{"pwwns":["20:00:00:25:b5:00:00:01"],"luns":["eui.`+nguid+`"],"cluster":"CL"}},
 "vms":{"app1":{"hostname":"esx0081","datastore":"VAST-DS","naas":[]}},
 "ds":{"VAST-DS":{"naa":"eui.`+nguid+`","size":1000}}}`), "vc-a")
	if err != nil {
		t.Fatal(err)
	}
	inv := &vast.Inventory{Name: "vast-01", Cluster: "vast-01", Mapping: "blockmappings",
		Hosts: []vast.Host{{ID: "h1", Name: "esx0081", NQN: "nqn.2014-08.com.vmware:nvme:esx0081"}, {ID: "h9", Name: "ocp-worker-1"}},
		Volumes: []vast.Volume{
			{ID: "1", Name: "CL-006-esx-01", NGUID: nguid, SizeBytes: 1000, Hosts: []string{"h1"}},
			{ID: "7", Name: "pvc-blk", NGUID: "d7000000000000000000000000000007", Hosts: []string{"h9"}},
		}}
	oc := &ocp.Inventory{Cluster: "ocp-2", Collected: time.Now(), PVs: []ocp.PV{
		{Name: "pvc-blk", Claim: "ns1/data", Driver: "block.csi.vastdata.com", Handle: "pvc-blk@vast-01", Phase: "Bound",
			VAST: &ocp.VASTRef{Kind: "block", Cluster: "vast-01", Volume: "pvc-blk", NGUID: "d7000000000000000000000000000007"}},
	}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, []*kuparashit.Export{e}, topology.Inputs{VAST: []*vast.Inventory{inv}, OpenShift: []*ocp.Inventory{oc}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	get := func(u string) ObjPage {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", u, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", u, rec.Code, rec.Body.String())
		}
		var p ObjPage
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	p := get("/api/obj/vast-volume?cluster=vast-01&volume=CL-006-esx-01")
	var mapped *ObjTable
	for i := range p.Tables {
		if p.Tables[i].Key == "hosts" {
			mapped = &p.Tables[i]
		}
	}
	if mapped == nil || len(mapped.Rows) != 1 {
		t.Fatalf("Mapped to: %+v", mapped)
	}
	c := mapped.Rows[0].Cells
	if c[1].Text != "nqn.2014-08.com.vmware:nvme:esx0081" || c[2].Text != "esx0081" || c[2].Href == "" {
		t.Errorf("Mapped to row: %+v", c)
	}

	p = get("/api/obj/ocp-pvc?cluster=ocp-2&pv=pvc-blk")
	want := map[string]string{"VAST cluster": "/o/vast-cluster?cluster=vast-01", "VAST block": "/o/vast-volume?cluster=vast-01&volume=pvc-blk"}
	for _, f := range p.Facts {
		if w, ok := want[f.Label]; ok {
			if f.Href != w {
				t.Errorf("%s: href %q, want %q", f.Label, f.Href, w)
			}
			delete(want, f.Label)
		}
	}
	if len(want) > 0 {
		t.Errorf("facts missing: %v in %+v", want, p.Facts)
	}
}

// TestObjVerdictOneStop: a line that already ends in a full stop gets no second one.
func TestObjVerdictOneStop(t *testing.T) {
	v := objVerdictFrom(&ObjPage{Problems: []ObjLine{{Tone: "warn", Text: "SG_A is running 3 ms on average; its Diamond service level expects about 0.6 ms."}}})
	if !strings.HasSuffix(v.Title, "0.6 ms.") || strings.HasSuffix(v.Title, "..") {
		t.Errorf("title %q", v.Title)
	}
}

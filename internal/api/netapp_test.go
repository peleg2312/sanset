package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// NetApp is as visible as PowerMax: the VM path names the cluster, SVM,
// volume and LUN; the device page reads the LUN's latency from Harvest; the
// health scores count every cluster Harvest reports; capacity lists the
// aggregates; search finds NetApp objects and opens the right page.
func TestDemoNetApp(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full) // the NetApp cases need site scale
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()

	l := e.NALuns[0]
	naa := ontap.NAAPrefix + l.Serial
	var d topology.LUNDetail
	if code := get(t, h, "/api/luns/"+naa, &d); code != 200 || d.NetApp == nil || d.NetApp.Cluster != l.Cluster || d.NetApp.LUN != l.LUN || d.System != l.Cluster {
		t.Fatalf("lun %s: %d %+v %+v", naa, code, d.LUNRow, d.NetApp)
	}
	var dh DeviceHealth
	if code := get(t, h, "/api/luns/"+naa+"/health", &dh); code != 200 || len(dh.Volumes) != 1 || dh.Volumes[0].Now == nil || dh.Volumes[0].System != l.Cluster {
		t.Errorf("device health: %d %+v", code, dh.Volumes)
	}
	if len(d.VMRefs) == 0 {
		t.Fatalf("no VM on %s", naa)
	}
	vc, name, _ := strings.Cut(d.VMRefs[0], "/")
	var v topology.VMDetail
	get(t, h, "/api/vms/"+vc+"/"+name, &v)
	found, lifs := false, 0
	for _, p := range v.Paths {
		if p.NAA == naa {
			found = p.NetApp != nil && p.NetApp.Volume == l.Volume && p.NetApp.SVM == l.SVM
			// Its array ports are the cluster's FC LIFs Harvest lists, logged in to an MDS port.
			for _, tg := range p.Targets {
				if tg.Cluster != l.Cluster || tg.LIF == "" || tg.Switch == "" || tg.Vendor != "netapp" {
					t.Errorf("NetApp target %+v", tg)
				}
				lifs++
			}
		}
	}
	if lifs == 0 {
		t.Errorf("VM %s path reaches no FC LIF for %s", d.VMRefs[0], naa)
	}
	if !found {
		t.Errorf("VM %s path has no NetApp hop for %s", d.VMRefs[0], naa)
	}

	var hs healthResp
	if code := get(t, h, "/api/health/scores?kind=netapp&limit=100", &hs); code != 200 {
		t.Fatalf("health scores: %d", code)
	}
	for _, k := range hs.Kinds {
		if k.Kind == hkNetApp && k.Total != len(e.Inputs.ONTAP.Clusters()) {
			var names []string
			for _, o := range hs.Scores {
				names = append(names, o.Name)
			}
			t.Errorf("health counts %d NetApp clusters %v, Harvest reports %v", k.Total, names, e.Inputs.ONTAP.Clusters())
		}
	}

	var capr capacityResp
	get(t, h, "/api/capacity?window=30d", &capr)
	n := 0
	for _, p := range capr.Pools {
		if p.Platform == "ontap" && p.Total > 0 {
			n++
		}
	}
	if n == 0 || len(capr.NoData) != 0 {
		t.Errorf("capacity: %d ONTAP aggregates, no data %v", n, capr.NoData)
	}

	var sr struct{ Hits []topology.Hit }
	get(t, h, "/api/search?q="+url.QueryEscape(l.LUN), &sr)
	hit := false
	for _, x := range sr.Hits {
		hit = hit || x.Kind == "ontap_lun" && x.Ref == "/luns/"+naa && strings.Contains(x.Where, l.Cluster)
	}
	if !hit {
		t.Errorf("search %s: %+v", l.LUN, sr.Hits)
	}
	var luns struct{ Total int }
	if get(t, h, "/api/luns?array="+l.Cluster, &luns); luns.Total == 0 {
		t.Errorf("no LUNs on NetApp cluster %s", l.Cluster)
	}
}

// Capacity says which platform has no pool numbers instead of hiding it.
func TestCapacityNoData(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 1, Hosts: 32, VMs: 200})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	// A store with no aggregate metrics: Harvest's Aggregate template is off.
	dm := &demo.Metrics{E: e}
	vm := httptest.NewServer(dropMetric(dm, "aggr_space"))
	defer vm.Close()
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	var capr capacityResp
	if code := get(t, srv.Handler(), "/api/capacity", &capr); code != 200 {
		t.Fatalf("capacity: %d", code)
	}
	if !strings.Contains(strings.Join(capr.NoData, "; "), "NetApp: no data from Harvest") {
		t.Errorf("no data %v", capr.NoData)
	}
}

// dropMetric answers queries about metric with an empty result, the rest from h.
func dropMetric(h http.Handler, metric string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.FormValue("query"), metric) {
			w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
			return
		}
		h.ServeHTTP(w, r)
	})
}

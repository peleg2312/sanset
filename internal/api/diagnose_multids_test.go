package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// A VM homed on PowerMax with a data disk on a NetApp datastore: the
// diagnosis checks the NetApp LUN too. Before, only the home datastore's
// device and RDMs were looked up, so the NetApp side was never checked.
func TestDiagnosisSecondDatastorePlatform(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	const pm = "naa.60000970000120000001533030304101"
	na := hexSerialNAA("4c4c6f2b4a5d2f6b6a733031") // 24 hex
	for _, tc := range []struct {
		name string
		d    topology.VMDetail
	}{
		{"datastores", topology.VMDetail{Name: "vm1", DatastoreNAA: pm, Datastores: []topology.VMDatastore{{Name: "PM", Home: true, NAAs: []string{pm}}, {Name: "NA", NAAs: []string{na}}}}},
		{"paths only", topology.VMDetail{Name: "vm1", DatastoreNAA: pm, Paths: []topology.PathRow{{NAA: pm, Via: "datastore"}, {NAA: na, Via: "datastore"}, {NAA: na, Via: "datastore"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &queries{s: s, ctx: context.Background(), sem: make(chan struct{}, 4)}
			p := s.platformQueries(q, nil, &tc.d)
			q.wg.Wait()
			if len(p.serials) != 1 || p.serials[0] != "4c4c6f2b4a5d2f6b6a733031" {
				t.Errorf("NetApp serials %v, want the data disk's", p.serials)
			}
		})
	}
}

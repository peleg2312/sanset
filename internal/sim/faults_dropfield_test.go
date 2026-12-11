package sim

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/probe"
)

// drop-field: unisphere-1's StorageGroup answers lack WriteResponseTime and
// the collector's field watch calls it missing, with the VM page affected.
func TestDropFieldFault(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultDropField); err != nil {
		t.Fatal(err)
	}
	path := "/univmax/rest/v1/systems/" + e.ArrayIDs[0] + "/performance-categories/StorageGroup"
	r := httptest.NewRequest("GET", path, nil)
	r.SetBasicAuth("sim", "x")
	rec := httptest.NewRecorder()
	e.Unisphere(0).ServeHTTP(rec, r)
	w := probe.NewFieldWatch(config.Source{Type: config.TypeUnisphere, Name: "unisphere-1", Unisphere: config.UnisphereOptions{Categories: []string{"StorageGroup"}}}, "")
	w.Begin(time.Now())
	w.Observe(httpx.Response{Path: path, Status: rec.Code, Body: rec.Body.Bytes()})
	var wrt, rrt probe.FieldState
	for _, s := range w.End(true) {
		switch s.Field {
		case "StorageGroup WriteResponseTime":
			wrt = s
		case "StorageGroup ReadResponseTime":
			rrt = s
		}
	}
	if wrt.Status != probe.Missing || len(probe.MainOf(wrt.Pages)) == 0 {
		t.Errorf("WriteResponseTime %+v", wrt)
	}
	if rrt.Status != probe.Found {
		t.Errorf("ReadResponseTime %+v (answer %d %.200s)", rrt, rec.Code, rec.Body.String())
	}
}

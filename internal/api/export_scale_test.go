package api

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestExportScaleManual times the export on the full demo estate (36k VMs):
// SANSET_SCALE=1 go test ./internal/api -run ExportScale -v. Not in CI.
// Measured 2026-12-08 (4 shared cores): 4.7 s, 4 MB file.
func TestExportScaleManual(t *testing.T) {
	if os.Getenv("SANSET_SCALE") == "" {
		t.Skip()
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	snaps.LoadFile(db)
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: "http://metrics.demo", Direct: &demo.Metrics{E: e}}}
	h := srv.Handler()
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/export/estate.xlsx", nil))
	runtime.ReadMemStats(&m1)
	t.Logf("code %d, %d MB, %v, alloc total %d MB, heap now %d MB", rec.Code, rec.Body.Len()>>20, time.Since(t0), (m1.TotalAlloc-m0.TotalAlloc)>>20, m1.HeapAlloc>>20)
	if p := os.Getenv("SANSET_EXPORT_OUT"); p != "" {
		os.WriteFile(p, rec.Body.Bytes(), 0o644)
	}
}

// TestListCSVScaleManual times the list CSVs on the full demo estate:
// SANSET_SCALE=1 go test ./internal/api -run ListCSVScale -v. Not in CI.
func TestListCSVScaleManual(t *testing.T) {
	if os.Getenv("SANSET_SCALE") == "" {
		t.Skip()
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	snaps.LoadFile(db)
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: "http://metrics.demo", Direct: &demo.Metrics{E: e}}}
	h := srv.Handler()
	for _, p := range []string{"/api/luns", "/api/luns?sort=-size", "/api/vms", "/api/vms?sort=-lat", "/api/hosts", "/api/fabric/devices"} {
		runtime.GC()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		t0 := time.Now()
		rec := httptest.NewRecorder()
		sep := "?"
		if strings.Contains(p, "?") {
			sep = "&"
		}
		h.ServeHTTP(rec, httptest.NewRequest("GET", p+sep+"format=csv", nil))
		runtime.ReadMemStats(&m1)
		t.Logf("%s: code %d, rows %s, %d MB, %v, alloc total %d MB", p, rec.Code, rec.Header().Get("X-SANset-Rows"), rec.Body.Len()>>20, time.Since(t0), (m1.TotalAlloc-m0.TotalAlloc)>>20)
	}
}

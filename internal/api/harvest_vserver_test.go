package api

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

// realVM starts the VictoriaMetrics binary the full-scale script caches
// (SANSET_VM_BIN overrides); the test is skipped where there is none.
func realVM(t *testing.T, port int) string {
	bin := os.Getenv("SANSET_VM_BIN")
	if bin == "" {
		bin = os.Getenv("HOME") + "/.cache/sanset-fullscale/bin/victoria-metrics-v1.158.0"
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skip("no VictoriaMetrics binary (SANSET_VM_BIN)")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command(bin, "-storageDataPath="+t.TempDir(), "-httpListenAddr="+addr, "-retentionPeriod=1d", "-search.latencyOffset=0s", "-loggerLevel=ERROR")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for i := 0; i < 100; i++ {
		if r, err := http.Get("http://" + addr + "/health"); err == nil {
			r.Body.Close()
			return "http://" + addr
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("VictoriaMetrics did not start")
	return ""
}

// pushHarvest scrapes the fake exporter of cluster idx into VictoriaMetrics.
func pushHarvest(t *testing.T, vm string, e *sim.Estate, idx int) {
	srv := httptest.NewServer(e.Harvest(idx))
	defer srv.Close()
	r, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	resp, err := http.Post(vm+"/api/v1/import/prometheus", "text/plain", strings.NewReader(string(body)))
	if err != nil || resp.StatusCode/100 != 2 {
		t.Fatalf("push: %v %v", err, resp)
	}
	resp.Body.Close()
	if _, err := http.Post(vm+"/internal/force_flush", "text/plain", nil); err != nil {
		t.Fatal(err)
	}
}

// TestHarvestVserverQueries: with the sim fault harvest-vserver (every Harvest
// series names the SVM "vserver"), the NetApp reads the pages use give the
// same keyed answers as with "svm", against a real VictoriaMetrics.
func TestHarvestVserverQueries(t *testing.T) {
	if testing.Short() {
		t.Skip("starts VictoriaMetrics")
	}
	answers := func(mode string, port int) map[string]map[string]float64 {
		vm := realVM(t, port)
		e := sim.New(sim.Small, 1)
		if mode != "" {
			if err := e.SetFaults(mode); err != nil {
				t.Fatal(err)
			}
		}
		pushHarvest(t, vm, e, 0)
		time.Sleep(1100 * time.Millisecond)
		s := &Server{Metrics: &VMClient{URL: vm}}
		ctx := context.Background()
		cl := "ntap-01"
		vol, svm, lun := "vol_san_0000", "svm_san1", "lun_0000_0"
		qs := map[string]string{
			"iops-by-volume": "sum by (cluster, svm, volume) (" + naLUNOnce("avg_over_time", "lun_total_ops", "", "15m") + ")",
			"lat-by-volume":  `max by (cluster, svm, volume) (avg_over_time(lun_avg_write_latency[15m]))`,
			"volume-size":    `max by (cluster, svm, volume) (last_over_time(volume_size[2h]))`,
			"lun-exact":      "max(avg_over_time(lun_avg_write_latency" + naExactSel(cl, svm, `volume="`+vol+`"`, `lun="`+lun+`"`) + "[15m]))",
			"labels-by-lun":  "max by (" + naLUNBy + ") (last_over_time(lun_labels[2h]))",
		}
		out := map[string]map[string]float64{}
		for name, q := range qs {
			var err error
			out[name], err = s.instant(ctx, q, func(l map[string]string) string {
				return fmt.Sprintf("%s/%s/%s/%s", l["cluster"], l["svm"], l["volume"], l["lun"])
			})
			if err != nil {
				t.Fatalf("%s %s: %v", mode, name, err)
			}
		}
		return out
	}
	clean, renamed := answers("", 20520), answers(sim.FaultHarvestVserver, 20521)
	for name, want := range clean {
		got := renamed[name]
		if len(want) == 0 {
			t.Errorf("%s: the clean estate gave no data", name)
		}
		if len(got) != len(want) {
			t.Errorf("%s: with vserver %d rows, with svm %d", name, len(got), len(want))
		}
		for k, v := range want {
			if g, ok := got[k]; !ok || math.Abs(g-v) > 1e-6*math.Max(1, math.Abs(v)) {
				t.Errorf("%s %s: vserver %v (present %v), svm %v", name, k, g, ok, v)
			}
		}
	}
}

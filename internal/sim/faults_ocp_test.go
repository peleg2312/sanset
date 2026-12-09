package sim

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// ocpScale has two clusters with more PVs than one list page.
func ocpScale() Scale {
	s := Small
	s.OCPClusters, s.PVsPerOCP = 2, 1200
	return s
}

func ocpCollector(t *testing.T, e *Estate, idx int) (*ocp.Collector, *httptest.Server) {
	t.Helper()
	t.Setenv("SIM_PW", "x")
	srv := httptest.NewServer(e.OpenShift(idx))
	t.Cleanup(srv.Close)
	c, err := ocp.New(config.Source{Name: "ocp-" + string(rune('1'+idx)), Type: config.TypeOCP, URL: srv.URL, PasswordEnv: "SIM_PW",
		Budget: config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}, OCP: config.OCPOptions{ThanosURL: srv.URL}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ocp.NewCollector(c, t.TempDir()), srv
}

// Each OpenShift mode changes the fake's answer.
func TestOCPFaultAnswers(t *testing.T) {
	get := func(e *Estate, idx int, path string) (int, string) {
		w := httptest.NewRecorder()
		e.OpenShift(idx).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	for _, tc := range []struct {
		mode, path string
		idx        int
		want       string
	}{
		{FaultOCPQuantities, "/api/v1/persistentvolumes?limit=500", 0, `"N/A"`},
		{FaultOCPContinueExpired, "/api/v1/persistentvolumes?limit=500&continue=500", 0, `"continue":"500!"`},
		{FaultOCPContinueIgnored, "/api/v1/persistentvolumes?limit=500&continue=500", 1, `"name":"pvc-1-00000"`},
		{FaultOCPPodsForbidden, "/api/v1/pods?limit=500", 0, `"code":403`},
		{FaultOCPFCWWID, "/api/v1/persistentvolumes?limit=500", 0, `"wwids":["`},
		{FaultOCPThanosNaN, "/api/v1/query?query=kubelet_volume_stats_used_bytes", 0, `"NaN"`},
	} {
		e := New(ocpScale(), 1)
		_, before := get(e, tc.idx, tc.path)
		if err := e.SetFaults(tc.mode); err != nil {
			t.Fatal(err)
		}
		_, after := get(e, tc.idx, tc.path)
		if strings.Contains(before, tc.want) || !strings.Contains(after, tc.want) {
			t.Errorf("%s: %q not only in the faulted answer", tc.mode, tc.want)
		}
	}
}

// The real collector against every OpenShift mode at once: the PVs of both
// clusters are read, sizes and static FC devices resolve, the 403 on pods
// keeps the PVs and the last pod links, a list that ignores continue stops
// at once (the cluster keeps its last good inventory), NaN is left out.
func TestOCPFaultsCollector(t *testing.T) {
	e := New(ocpScale(), 1)
	col0, _ := ocpCollector(t, e, 0)
	now := time.Now()
	r, err := col0.Cycle(context.Background(), now)
	if err != nil || r.Inventory == nil {
		t.Fatal(err)
	}
	podsBefore := 0
	for _, pv := range r.Inventory.PVs {
		podsBefore += len(pv.Pods)
	}
	if err := e.SetFaults(strings.Join([]string{FaultOCPQuantities, FaultOCPContinueExpired, FaultOCPContinueIgnored,
		FaultOCPPodsForbidden, FaultOCPFCWWID, FaultOCPThanosNaN}, ",")); err != nil {
		t.Fatal(err)
	}
	r, err = col0.Cycle(context.Background(), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("cluster 0: %v", err)
	}
	inv := r.Inventory
	if inv == nil || len(inv.PVs) != 1200 {
		t.Fatalf("cluster 0 PVs: %+v", inv)
	}
	pods, fc, fcNAA, sized := 0, 0, 0, 0
	for _, pv := range inv.PVs {
		pods += len(pv.Pods)
		if pv.Driver == "fc" {
			fc++
			var p int
			fmt.Sscanf(pv.Name, "pvc-0-%d", &p)
			if d := e.ocpDev[0][p]; d != nil && pv.NAA == d.NAA {
				fcNAA++
			} else if (p/9)%7 != 6 {
				t.Errorf("%s: NAA %q, want %q", pv.Name, pv.NAA, d.NAA)
			}
		}
		if pv.SizeBytes >= 100<<30 {
			sized++
		}
	}
	if pods != podsBefore || pods == 0 {
		t.Errorf("pods %d after 403, want the last read's %d", pods, podsBefore)
	}
	if fc == 0 || fcNAA == fc || fcNAA < fc*5/7 {
		t.Errorf("static FC PVs %d, %d with a device NAA", fc, fcNAA)
	}
	if sized != 1199 {
		t.Errorf("%d PVs sized, want 1199 (one N/A)", sized)
	}
	joined := strings.Join(inv.Problems, "\n")
	for _, want := range []string{"cannot read (\"N/A\")", "pods cannot be listed", "continue token expired", "WWID SANset cannot read"} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems lack %q:\n%s", want, joined)
		}
	}
	for _, s := range r.Perf {
		if s.Value != s.Value || s.Value > 1e300 {
			t.Errorf("non-finite PVC sample %+v", s)
		}
	}

	col1, _ := ocpCollector(t, e, 1)
	t0 := time.Now()
	if _, err := col1.Cycle(context.Background(), now); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("continue ignored: err %v", err)
	}
	if time.Since(t0) > 5*time.Second {
		t.Errorf("continue ignored took %s", time.Since(t0))
	}
}

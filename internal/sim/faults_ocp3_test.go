package sim

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// The real collector against the round 2 modes, four clusters: the
// unreachable one, the one with an expired token and the one with RBAC
// missing each say why in plain words; APF 429s are waited out; the site's
// handle forms resolve; Thanos down or partial does not fail the cycle.
func TestOCPFaults2Collector(t *testing.T) {
	s := ocpScale()
	s.OCPClusters, s.PVsPerOCP = 4, 600
	e := New(s, 1)
	if err := e.SetFaults(strings.Join([]string{FaultOCPUnreachable, FaultOCPTokenExpired, FaultOCPRBAC,
		FaultOCPHandles, FaultOCPFailed, FaultOCPThanosDown, FaultOCPThanosPartial}, ",")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cycle := func(idx int) (ocp.Result, error) {
		col, _ := ocpCollector(t, e, idx)
		return col.Cycle(context.Background(), now)
	}
	// ocp-1: read, with handles of every form; its Thanos is down.
	r, err := cycle(0)
	if err != nil || r.Inventory == nil {
		t.Fatalf("ocp-1: %v", err)
	}
	var metro, renamed, unknownArr, pfBare, tridentNoProto, tridentNoName, nfs, failed int
	for _, pv := range r.Inventory.PVs {
		var p int
		if _, err := fmtSscan(pv.Name, &p); err != nil {
			continue
		}
		switch {
		case pv.RemoteNAA != "":
			metro++
		case pv.Driver == "csi-pmax-site.example.local" && pv.NAA != "":
			renamed++
		case strings.Contains(pv.Handle, UnknownPowerMax) && pv.NAA != "":
			unknownArr++
		case ocpBackend(p) == "pflex" && pv.PFVolume != "" && pv.PFSystem == "":
			pfBare++
		case ocpBackend(p) == "trident" && p%20 == 3 && pv.Protocol == "block":
			tridentNoProto++
		case ocpBackend(p) == "trident" && p%20 == 13 && strings.HasPrefix(pv.ONTAPVolume, "trident_pvc_"):
			tridentNoName++
		case pv.Driver == "nfs.csi.k8s.io":
			nfs++
		}
		if pv.Phase == "Failed" && len(pv.Pods) > 0 {
			t.Errorf("Failed PV %s has pods", pv.Name)
		}
		if pv.Phase == "Failed" {
			failed++
		}
	}
	for what, n := range map[string]int{"metro": metro, "renamed driver": renamed, "unknown array": unknownArr, "pflex bare/name": pfBare,
		"trident no protocol": tridentNoProto, "trident no internalName": tridentNoName, "nfs": nfs, "failed": failed} {
		if n == 0 {
			t.Errorf("no %s PV resolved", what)
		}
	}
	if !strings.Contains(r.Pull.Warn, "PVC fullness not read") {
		t.Errorf("ocp-1 warn %q", r.Pull.Warn)
	}
	// ocp-2 unreachable, ocp-3 token expired: failed, no progress, a reason.
	for idx, want := range map[int]string{1: "", 2: "refused the user name or password (HTTP 401"} {
		r, err := cycle(idx)
		if err == nil || r.Pull.Progress != 0 {
			t.Errorf("ocp-%d: err %v progress %v", idx+1, err, r.Pull.Progress)
		}
		if why := httpx.Why(err); !strings.Contains(why, want) || why == "" {
			t.Errorf("ocp-%d reason %q", idx+1, why)
		}
	}
	// ocp-4: RBAC: PVs kept, pods and classes refused, said so; Thanos partial.
	r, err = cycle(3)
	if err != nil || r.Inventory == nil || len(r.Inventory.PVs) != 600 {
		t.Fatalf("ocp-4: %v", err)
	}
	if !strings.Contains(r.Pull.Warn, "pods cannot be listed") || !strings.Contains(r.Pull.Warn, "PVC fullness partial") {
		t.Errorf("ocp-4 warn %q", r.Pull.Warn)
	}
	if !strings.Contains(strings.Join(r.Inventory.Problems, ";"), "storage classes cannot be listed (the account is signed in but has no permission for this (HTTP 403") {
		t.Errorf("ocp-4 problems %q", r.Inventory.Problems)
	}
}

// API Priority and Fairness: one list call in three answers 429 with
// Retry-After: 1; the collector waits and reads every PV, no call storm.
func TestOCPFaultAPF(t *testing.T) {
	s := ocpScale()
	s.OCPClusters, s.PVsPerOCP = 1, 1200
	e := New(s, 1)
	e.SetFaults(FaultOCPAPF)
	col, _ := ocpCollector(t, e, 0)
	before := ocpAPFCalls.Load()
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil || r.Inventory == nil || len(r.Inventory.PVs) != 1200 {
		t.Fatalf("err %v", err)
	}
	// 1 class + 3 PV + 3 pod pages + 1 node list (hourly, PR 320), plus one
	// retry per 429: at most ~12 calls; plus the two node-exporter Thanos
	// queries (node paths hourly, node latency every cycle; kb causes round 2).
	if n := ocpAPFCalls.Load() - before; n > 13 || r.Pull.Calls > 15 {
		t.Errorf("%d calls (%d counted by the fake)", r.Pull.Calls, n)
	}
}

// fmtSscan reads PV p's index from its name "pvc-<cluster>-<p>".
func fmtSscan(name string, p *int) (int, error) {
	_, rest, _ := strings.Cut(strings.TrimPrefix(name, "pvc-"), "-")
	return fmt.Sscanf(rest, "%d", p)
}

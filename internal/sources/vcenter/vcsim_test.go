package vcenter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vmware/govmomi/simulator"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// The client against govmomi's vcsim, a faithful vCenter: session,
// container view, paged WaitForUpdatesEx, performance setup and QueryPerf
// all parse, and the inventory file is a kuparashit export the loader reads.
func TestAgainstVCSim(t *testing.T) {
	m := simulator.VPX()
	m.Datacenter, m.Cluster, m.Host, m.ClusterHost, m.Machine = 1, 2, 1, 3, 4
	if err := m.Create(); err != nil {
		t.Fatal(err)
	}
	defer m.Remove()
	srv := m.Service.NewServer()
	defer srv.Close()

	t.Setenv("VCSIM_PW", "pass")
	src := config.Source{Name: "vcsim", Type: config.TypeVCenter, URL: srv.URL.Scheme + "://" + srv.URL.Host, Username: "user", PasswordEnv: "VCSIM_PW",
		InsecureSkipVerify: true, Interval: config.Duration{Duration: 5 * time.Minute}}
	cl, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.iv.lightPage = 3 // force paging
	col.iv.heavyPage = 1
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	r, err := col.Cycle(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inv := col.Inventory()
	if inv == nil {
		t.Fatal("no inventory")
	}
	wantVMs := 2*4 + 1*4 // VMs on cluster hosts + standalone
	if len(inv.VMs) < wantVMs/2 || len(inv.Hosts) != 2*3+1 {
		t.Errorf("inventory: %d VMs, %d hosts", len(inv.VMs), len(inv.Hosts))
	}
	if len(inv.DS) == 0 || len(inv.Compute) == 0 {
		t.Errorf("datastores %d, compute %d", len(inv.DS), len(inv.Compute))
	}
	for _, v := range inv.VMs {
		if v.Name == "" || v.Host == "" || len(v.Disks) == 0 {
			t.Errorf("vm %+v", v)
		}
		break
	}
	if !r.ExportWritten {
		t.Error("no inventory file written")
	}
	ex, err := (&kuparashit.Loader{}).Load(col.Dir)
	if err != nil || len(ex) != 1 {
		t.Fatalf("export: %v %v", ex, err)
	}
	if len(ex[0].VMs) != len(inv.VMs) || len(ex[0].ESX) != len(inv.Hosts) {
		t.Errorf("export %d VMs %d hosts", len(ex[0].VMs), len(ex[0].ESX))
	}
	if _, err := os.Stat(filepath.Join(col.Dir, kuparashit.DirectDir, "direct-vcsim.json")); err != nil {
		t.Error(err)
	}
	if r.Pull.Objects == 0 {
		t.Error("no performance answer parsed") // vcsim's samples are old: no bucket, but the answer parses
	}
	ps := col.ps
	if ps == nil || len(ps.ids) == 0 {
		t.Fatalf("perf setup %+v", ps)
	}
	t.Logf("calls %d, bytes %d, samples %d, counters %d missing %v limit %d (%s)", r.Pull.Calls, r.Pull.Bytes, len(r.Samples), len(ps.ids), ps.missing, ps.maxMetrics, ps.limitRaw)

	// The second cycle reads only changes: one WaitForUpdatesEx per collector.
	calls := cl.rt.MethodCalls("WaitForUpdatesEx")
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := cl.rt.MethodCalls("WaitForUpdatesEx") - calls; n != 2 {
		t.Errorf("incremental cycle: %d WaitForUpdatesEx, want 2", n)
	}
	if cl.Logins() != 1 {
		t.Errorf("%d logins", cl.Logins())
	}
}

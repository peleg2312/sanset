package vcenter

import (
	"context"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func simSource(t testing.TB, name, url string) config.Source {
	t.Setenv("SIM_VC_PW", "x")
	return config.Source{Name: name, Type: config.TypeVCenter, URL: url, Username: "sanset-ro", PasswordEnv: "SIM_VC_PW",
		InsecureSkipVerify: true, Interval: config.Duration{Duration: 5 * time.Minute},
		Budget: config.Budget{MaxSessions: 3, MaxCallsPerSecond: 50}}
}

func byName(ss []metrics.Sample, name string) []metrics.Sample {
	var out []metrics.Sample
	for _, s := range ss {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

func label(s metrics.Sample, k string) string {
	for _, l := range s.Labels {
		if l.Name == k {
			return l.Value
		}
	}
	return ""
}

func TestCycleAgainstFake(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	now := time.Now()
	r, err := col.Cycle(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	var hosts, vms int
	for _, h := range e.Hosts {
		if h.VC == "vc01" {
			hosts++
		}
	}
	for _, v := range e.VMs {
		if v.VC == "vc01" {
			vms++
		}
	}
	inv := col.Inventory()
	if len(inv.Hosts) != hosts || len(inv.VMs) != vms {
		t.Fatalf("inventory %d hosts %d VMs, estate %d %d", len(inv.Hosts), len(inv.VMs), hosts, vms)
	}
	if col.VC() != "vc01.corp.local" {
		t.Errorf("vc %q (from VirtualCenter.FQDN, the URL is an IP)", col.VC())
	}
	lat := byName(r.Samples, "sanset_vm_read_latency_ms")
	peak := byName(r.Samples, "sanset_vm_read_latency_peak_ms")
	if len(lat) < vms*9/10 || len(peak) != len(lat) {
		t.Errorf("%d latency samples, %d peaks, %d VMs", len(lat), len(peak), vms)
	}
	for _, s := range lat {
		if label(s, "moid") == "" || label(s, "vc") != "vc01.corp.local" || s.Time.Truncate(Step) != s.Time {
			t.Errorf("sample %+v", s)
			break
		}
	}
	if len(byName(r.Samples, "sanset_vm_cpu_ready_pct")) == 0 {
		t.Error("no cpu ready samples")
	}
	// Only what SANset reads is stored: per-disk series are off by default
	// (the live view shows disks), VM memory, host CPU/memory usage and HBA
	// outstanding I/Os are not asked in the cycle. VM CPU usage is (the VM
	// page's CPU chart).
	if len(byName(r.Samples, "sanset_vm_cpu_usage_pct")) == 0 {
		t.Error("no VM cpu usage samples (the VM page's CPU chart)")
	}
	for _, n := range []string{"sanset_vm_disk_read_latency_ms", "sanset_vm_mem_active_mb", "sanset_esx_cpu_usage_pct", "sanset_esx_hba_outstanding_io"} {
		if k := len(byName(r.Samples, n)); k > 0 {
			t.Errorf("%d %s samples: not used anywhere, should not be read", k, n)
		}
	}
	hba := byName(r.Samples, "sanset_esx_hba_read_latency_ms")
	// One sample per FC HBA per complete 5-minute bucket: a run that
	// crosses a 5-minute boundary (slow under -race) gets two buckets.
	if len(hba) == 0 || len(hba)%(2*hosts) != 0 {
		t.Errorf("%d HBA samples for %d hosts (2 FC HBAs each; vmhba0 is no FC HBA)", len(hba), hosts)
	}
	if len(byName(r.Samples, "sanset_esx_lun_device_latency_ms")) == 0 {
		t.Error("no per-LUN DAVG")
	}
	if n := len(byName(r.State, "sanset_esx_paths")); n != hosts {
		t.Errorf("paths for %d hosts", n)
	}
	// Disk IOPS limits (StorageIOAllocation): the sim limits a stable share.
	want := 0
	for _, v := range e.VMs {
		if v.VC != "vc01" {
			continue
		}
		for slot := 0; slot < 1+len(v.DataDS)+len(v.RDMs); slot++ {
			if sim.DiskIOPSLimit(v.Name, slot) > 0 {
				want++
			}
		}
	}
	lims := byName(r.State, "sanset_vm_disk_iops_limit")
	t.Logf("%d limited disks", want)
	cnt := byName(r.State, "sanset_vm_disk_iops_limits")
	if len(lims) != want || len(cnt) != 1 || cnt[0].Value != float64(want) || label(cnt[0], "vc") != "vc01.corp.local" {
		t.Errorf("%d disk limit series, count %v, want %d", len(lims), cnt, want)
	}
	for _, s := range lims {
		if label(s, "disk") == "" || label(s, "vm") == "" || (label(s, "datastore") == "" && label(s, "naa") == "") || s.Value <= 0 {
			t.Errorf("disk limit %+v", s)
		}
	}
	// The planted host with dead paths (vc01 only).
	down := sim.New(sim.Small, 1).MPBadHosts()["mp_paths_down"]
	dead := byName(r.State, "sanset_esx_path_state")
	if strings.HasPrefix(down, "vc01/") && len(dead) == 0 {
		t.Errorf("no dead path series for %s", down)
	}
	for _, s := range dead {
		if label(s, "state") != "dead" || label(s, "target_wwpn") == "" {
			t.Errorf("path state %+v", s)
		}
	}
	// The export: hosts with real paths.
	ex, err := (&kuparashit.Loader{}).Load(col.Dir)
	if err != nil || len(ex) != 1 {
		t.Fatal(ex, err)
	}
	withITs := 0
	for _, h := range ex[0].ESX {
		if len(h.ITs) > 0 && len(h.PWWNs) == 2 {
			withITs++
		}
	}
	if withITs != hosts {
		t.Errorf("%d of %d hosts with fc_paths", withITs, hosts)
	}

	// Next cycle: only changes (none) and the new window.
	c0 := cl.Stats().Calls
	w0 := cl.rt.MethodCalls("WaitForUpdatesEx")
	r2, err := col.Cycle(ctx, now.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if n := cl.rt.MethodCalls("WaitForUpdatesEx") - w0; n != 2 {
		t.Errorf("%d WaitForUpdatesEx", n)
	}
	t.Logf("first cycle %d calls, %d bytes; second %d calls (%d perf)", r.Pull.Calls, r.Pull.Bytes, cl.Stats().Calls-c0, cl.rt.MethodCalls("QueryPerf"))
	if cl.Logins() != 1 {
		t.Errorf("%d logins", cl.Logins())
	}
	_ = r2
}

// A session that vCenter forgot (restart, expiry) is opened again once,
// and the inventory is read in full again.
func TestSessionLost(t *testing.T) {
	e := sim.New(sim.Small, 1)
	h := e.VCenter(1)
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, _ := New(simSource(t, "vc-b", srv.URL), nil)
	col := NewCollector(cl)
	ctx := context.Background()
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	cl.mu.Lock()
	cl.sc.Client.Jar, _ = cookiejar.New(nil) // the session cookie is gone: NotAuthenticated
	cl.mu.Unlock()
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if cl.Logins() != 2 {
		t.Errorf("%d logins, want 2", cl.Logins())
	}
	if col.Inventory() == nil || len(col.Inventory().VMs) == 0 {
		t.Error("inventory lost")
	}
}

func TestLive(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	ctx := context.Background()
	defer col.Close(ctx)
	if _, err := col.Live(ctx, "anything", time.Now()); err != ErrNoVM {
		t.Fatalf("before the first inventory: %v, want ErrNoVM", err)
	}
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var vm *VM
	for _, v := range col.Inventory().VMs {
		if v.Power == "poweredOn" && len(v.Disks) > 1 && (vm == nil || v.MOID < vm.MOID) {
			vm = v
		}
	}
	if vm == nil {
		t.Fatal("no powered-on multi-disk VM in the fake")
	}
	before := cl.Stats().Calls
	lv, err := col.Live(ctx, strings.ToUpper(vm.Name), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n := cl.Stats().Calls - before; n != 1 {
		t.Errorf("live read took %d calls, want 1", n)
	}
	if lv.VM != vm.Name || lv.Host == "" || len(lv.Disks) < 2 || len(lv.Points) < 10 {
		t.Fatalf("live %+v", lv)
	}
	d := lv.Disks[0]
	if d.Datastore == "" || len(d.Points) < 10 || d.Points[0].ReadMs == nil || d.Points[0].ReadIOPS == nil {
		t.Errorf("disk %+v", d)
	}
	if p := lv.Points[len(lv.Points)-1]; p.CPUReadyPct == nil || p.MemConMB == nil {
		t.Errorf("last point %+v", p)
	}
}

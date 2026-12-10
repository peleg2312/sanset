package vcenter_test

import (
	"context"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

func simSource(t *testing.T, url, vc string) config.Source {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: " + vc + ", type: vcenter, url: \"" + url + "\", username: ro, password_file: " + pw + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Sources[0]
}

// TestSimVCenterMatchesKuparashitAndAria reads one fake vCenter directly
// and compares the export with the kuparashit one and the VM numbers with
// the Aria fake's.
func TestSimVCenterMatchesKuparashitAndAria(t *testing.T) {
	e := sim.New(sim.Small, 1)
	vc := e.VCenterNames()[0]
	srv := httptest.NewServer(e.VCenter(vc))
	defer srv.Close()
	src := simSource(t, srv.URL, vc)
	cl, err := vcenter.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	col := vcenter.NewCollector(cl, dir)
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if !r.Wrote {
		t.Fatal("no export written")
	}
	// The export reads like kuparashit's.
	kupDir := t.TempDir()
	if err := e.WriteExports(kupDir); err != nil {
		t.Fatal(err)
	}
	direct, err := kuparashit.LoadDir(dir)
	if err != nil || len(direct) != 1 {
		t.Fatalf("direct export: %v %d", err, len(direct))
	}
	var kup *kuparashit.Export
	all, _ := kuparashit.LoadDir(kupDir)
	for _, x := range all {
		if x.VC == vc {
			kup = x
		}
	}
	d := direct[0]
	if len(d.ESX) != len(kup.ESX) || len(d.VMs) != len(kup.VMs) || len(d.DS) != len(kup.DS) {
		t.Fatalf("counts: direct %d/%d/%d kuparashit %d/%d/%d", len(d.ESX), len(d.VMs), len(d.DS), len(kup.ESX), len(kup.VMs), len(kup.DS))
	}
	for name, h := range kup.ESX {
		dh, ok := d.ESX[name]
		if !ok {
			t.Fatalf("host %s missing", name)
		}
		if dh.Cluster != h.Cluster || strings.Join(sorted(dh.PWWNs), ",") != strings.Join(sorted(h.PWWNs), ",") || strings.Join(sorted(dh.LUNs), ",") != strings.Join(sorted(h.LUNs), ",") {
			t.Fatalf("host %s: direct %v %v %d LUNs, kuparashit %v %v %d LUNs", name, dh.Cluster, dh.PWWNs, len(dh.LUNs), h.Cluster, h.PWWNs, len(h.LUNs))
		}
		if len(dh.MP) == 0 {
			t.Fatalf("host %s has no multipath records", name)
		}
	}
	for name, v := range kup.VMs {
		dv := d.VMs[name]
		if dv.Hostname != v.Hostname || strings.Join(sorted(dv.NAAs), ",") != strings.Join(sorted(v.NAAs), ",") {
			t.Fatalf("VM %s: direct %s %v, kuparashit %s %v", name, dv.Hostname, dv.NAAs, v.Hostname, v.NAAs)
		}
		if dv.Datastore != v.Datastore {
			t.Fatalf("VM %s home: direct %q kuparashit %q", name, dv.Datastore, v.Datastore)
		}
	}
	for name, x := range kup.DS {
		dx := d.DS[name]
		if dx.NAA != x.NAA || dx.Cluster != x.Cluster || strings.Join(dx.Extents, ",") != strings.Join(x.Extents, ",") {
			t.Fatalf("datastore %s: direct %q %q %v, kuparashit %q %q %v", name, dx.NAA, dx.Cluster, dx.Extents, x.NAA, x.Cluster, x.Extents)
		}
	}
	// VM numbers: every powered-on VM has a 5-minute point equal to Aria's.
	byVM := map[string]map[string]float64{}
	var stamp time.Time
	for _, s := range r.Samples {
		if !strings.HasPrefix(s.Name, "sanset_vm_") {
			continue
		}
		vm := ""
		for _, l := range s.Labels {
			if l.Name == "vm" {
				vm = l.Value
			}
		}
		if s.Time.After(stamp) {
			stamp = s.Time
		}
		if byVM[vm] == nil {
			byVM[vm] = map[string]float64{}
		}
		byVM[vm][s.Name+"@"+s.Time.Format(time.RFC3339)] = s.Value
	}
	if len(byVM) != len(kup.VMs) {
		t.Fatalf("numbers for %d VMs, want %d", len(byVM), len(kup.VMs))
	}
	ariaVal := func(v *sim.VM, key string, at time.Time) float64 {
		return sim.AriaValue(e, v, key, at)
	}
	checked := 0
	for _, v := range e.VMs {
		if v.VC != vc {
			continue
		}
		for m, key := range map[string]string{"sanset_vm_read_latency_ms": "virtualDisk|totalReadLatency_average", "sanset_vm_write_iops": "virtualDisk|numberWriteAveraged_average"} {
			got, ok := byVM[v.Name][m+"@"+stamp.Format(time.RFC3339)]
			if !ok {
				t.Fatalf("%s: no %s at %s", v.Name, m, stamp)
			}
			if want := ariaVal(v, key, stamp); math.Abs(got-want) > 0.011 {
				t.Fatalf("%s %s = %v, Aria %v", v.Name, m, got, want)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("nothing compared")
	}
	// HBA and per-LUN numbers of hosts.
	hba, lun := 0, 0
	for _, s := range r.Samples {
		switch s.Name {
		case "sanset_esx_hba_read_latency_ms":
			hba++
		case "sanset_esx_lun_device_latency_ms":
			lun++
		}
	}
	if hba == 0 || lun == 0 {
		t.Fatalf("host numbers: %d HBA, %d LUN samples", hba, lun)
	}
	// A second cycle 5 minutes later reads no inventory and stays light.
	c0 := cl.Stats()
	r2, err := col.Cycle(context.Background(), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if n := cl.Stats().Calls - c0.Calls; n > 10 {
		t.Fatalf("a numbers-only cycle took %d calls", n)
	}
	if cl.Logins() != 1 {
		t.Fatalf("%d logins, want 1 (session kept)", cl.Logins())
	}
	_ = r2
}

func sorted(l []string) []string {
	o := append([]string(nil), l...)
	sort.Strings(o)
	return o
}

// Host storage detail that does not fit the time box is read later, a few
// hosts at a time; the path WWPNs and LUNs are there from the start.
func TestDetailTimeBoxCatchesUp(t *testing.T) {
	e := sim.New(sim.Small, 1)
	vc := e.VCenterNames()[0]
	srv := httptest.NewServer(e.VCenter(vc))
	defer srv.Close()
	cl, err := vcenter.New(simSource(t, srv.URL, vc), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	inv, err := cl.ReadInventory(ctx, vc, 500, nil, now, now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inv.Detailed != 0 || inv.DetailPending != len(inv.Hosts) {
		t.Fatalf("detail read %d, pending %d, want 0 and %d", inv.Detailed, inv.DetailPending, len(inv.Hosts))
	}
	x := inv.Export()
	for name, h := range x.ESX {
		if len(h.PWWNs) == 0 || len(h.LUNs) == 0 {
			t.Fatalf("%s: no pWWNs or LUNs before the detail: %+v", name, h)
		}
		break
	}
	if err := cl.ReadDetail(ctx, inv, now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if inv.DetailPending != 0 || inv.Detailed != len(inv.Hosts) {
		t.Fatalf("after catch-up: read %d, pending %d", inv.Detailed, inv.DetailPending)
	}
	// The next hourly read keeps it: nothing to read again.
	inv2, err := cl.ReadInventory(ctx, vc, 500, inv, now.Add(time.Hour), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if inv2.Detailed != 0 || inv2.DetailPending != 0 {
		t.Fatalf("hour later: read %d, pending %d, want 0 and 0", inv2.Detailed, inv2.DetailPending)
	}
}

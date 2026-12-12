package vcenter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// The events read against govmomi's vcsim: the QueryEvents filter (types,
// time window, maxCount) is one vCenter accepts and its answer parses. The
// simulator is changed with its own model API (a reconfigure and a
// migration posted as events); SANset's own client only reads.
func TestEventsAgainstVCSim(t *testing.T) {
	m := simulator.VPX()
	m.Datacenter, m.Cluster, m.Host, m.ClusterHost, m.Machine = 1, 1, 0, 2, 2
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
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Change the simulator (its own map, not through SANset's client).
	vmo := m.Map().Any("VirtualMachine").(*simulator.VirtualMachine)
	sctx := m.Service.Context
	// waitTask waits for a simulator task to end: its tasks run in their
	// own goroutine, and a second task on the same VM while the first still
	// runs writes the VM's disk layout from two goroutines (a data race).
	waitTask := func(ref types.ManagedObjectReference) {
		t.Helper()
		task, _ := sctx.Map.Get(ref).(*simulator.Task)
		if task == nil {
			t.Fatalf("no task %v", ref)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var st types.TaskInfoState
			sctx.Map.WithLock(sctx, ref, func() { st = task.Info.State })
			if st == types.TaskInfoStateSuccess || st == types.TaskInfoStateError {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("task %v still %s", ref, st)
			}
		}
	}
	lim := int64(1500)
	var task types.ManagedObjectReference
	sctx.Map.WithLock(sctx, vmo.Reference(), func() {
		task = vmo.ReconfigVMTask(sctx, &types.ReconfigVM_Task{This: vmo.Self, Spec: types.VirtualMachineConfigSpec{CpuAllocation: &types.ResourceAllocationInfo{Limit: &lim}}}).(*methods.ReconfigVM_TaskBody).Res.Returnval
	})
	waitTask(task)
	var other types.ManagedObjectReference
	for _, h := range m.Map().All("HostSystem") {
		if h.Reference() != *vmo.Runtime.Host {
			other = h.Reference()
			break
		}
	}
	if other.Value != "" {
		sctx.Map.WithLock(sctx, vmo.Reference(), func() {
			task = vmo.RelocateVMTask(sctx, &types.RelocateVM_Task{This: vmo.Self, Spec: types.VirtualMachineRelocateSpec{Host: &other}}).(*methods.RelocateVM_TaskBody).Res.Returnval
		})
		waitTask(task)
	}
	time.Sleep(200 * time.Millisecond) // the simulator's tasks post their events

	r, err := col.Cycle(ctx, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Pull.Warn, "events") {
		t.Fatalf("warn: %s", r.Pull.Warn)
	}
	if n := cl.rt.MethodCalls("QueryEvents"); n != 2 {
		t.Errorf("%d QueryEvents, want one per cycle", n)
	}
	f, err := vcevents.Load(col.Dir, "vcsim")
	if err != nil || f == nil {
		t.Fatal(f, err)
	}
	var reconf, moved bool
	for _, e := range f.Events {
		t.Logf("%s %s %s", e.At.Format(time.RFC3339), e.VM, e.Text())
		if e.VM != vmo.Name {
			continue
		}
		switch e.Kind {
		case vcevents.KindReconfigure:
			reconf = strings.Contains(e.Text(), "CPU limit") && strings.Contains(e.Text(), "1500 MHz")
		case vcevents.KindVMotion:
			moved = e.FromHost != ""
		}
	}
	if !reconf {
		t.Error("no CPU limit reconfiguration read")
	}
	if other.Value != "" && !moved {
		t.Error("no migration read")
	}
}

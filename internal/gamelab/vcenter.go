package gamelab

// vCenter lab executor over the vSphere API (SOAP, govmomi). ESXi changes
// go through vCenter only: never esxcli, never SSH or a host's own API.
//
// Every operation opens a session (SessionManager.Login), does its work and
// logs out (SessionManager.Logout), so nothing is left open between a
// game's apply and its undo.
//
// vSphere facts used (vSphere Web Services API reference):
//   - HostSystem.config.storageDevice: scsiLun[] (key, canonicalName) and
//     multipathInfo.lun[] (id, lun = the scsiLun key, policy.policy).
//   - HostStorageSystem.SetMultipathLunPolicy(lunId = multipathInfo.lun[].id,
//     policy = HostMultipathInfoLogicalUnitPolicy{policy}).
//   - VirtualDisk.storageIOAllocation.limit (IOPS, -1 = unlimited) and
//     VirtualMachine.config.cpuAllocation.limit (MHz, -1 = unlimited),
//     changed with ReconfigVM_Task (a disk is an "edit" deviceChange).

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/httpx"
)

func init() {
	executors[VCenter] = func(sys System) (Executor, error) {
		u, err := url.Parse(strings.TrimRight(sys.URL, "/") + "/sdk")
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("gamelab: vCenter %s: bad url %q", sys.Name, sys.URL)
		}
		if _, err := httpx.TLSConfig(sys.CAFile, sys.TLSServerName, sys.Insecure, false); err != nil {
			return nil, err
		}
		return &vcExec{sys: sys, u: u}, nil
	}
}

type vcExec struct {
	sys System
	u   *url.URL
}

func (e *vcExec) Preview(a Action) (Preview, error) {
	if err := validate(a, e.sys); err != nil {
		return Preview{}, err
	}
	p := a.Params
	switch a.Kind {
	case "vc-lun-psp":
		return Preview{Target: fmt.Sprintf("device %s on host %s (vCenter %s)", p["naa"], p["host"], e.sys.Name),
			Calls: []string{fmt.Sprintf("HostStorageSystem.SetMultipathLunPolicy(%s, %s) on host %s", p["naa"], p["policy"], p["host"])},
			Undo:  []string{fmt.Sprintf("HostStorageSystem.SetMultipathLunPolicy(%s, <policy before>) on host %s", p["naa"], p["host"])}}, nil
	case "vc-disk-iops":
		return Preview{Target: fmt.Sprintf("%s of VM %s (vCenter %s)", p["disk"], p["vm"], e.sys.Name),
			Calls: []string{fmt.Sprintf("VirtualMachine.ReconfigVM_Task(%s: edit %q storageIOAllocation.limit=%s) and wait", p["vm"], p["disk"], p["iops"])},
			Undo:  []string{fmt.Sprintf("VirtualMachine.ReconfigVM_Task(%s: edit %q storageIOAllocation.limit=<before>) and wait", p["vm"], p["disk"])}}, nil
	case "vc-cpu-limit":
		return Preview{Target: fmt.Sprintf("VM %s (vCenter %s)", p["vm"], e.sys.Name),
			Calls: []string{fmt.Sprintf("VirtualMachine.ReconfigVM_Task(%s: cpuAllocation.limit=%s) and wait", p["vm"], p["mhz"])},
			Undo:  []string{fmt.Sprintf("VirtualMachine.ReconfigVM_Task(%s: cpuAllocation.limit=<before>) and wait", p["vm"])}}, nil
	}
	return Preview{}, fmt.Errorf("gamelab: %s is not a vCenter action", a.Kind)
}

// key is the State key of each kind's one value.
func vcKey(kind string) string {
	switch kind {
	case "vc-lun-psp":
		return "policy"
	case "vc-disk-iops":
		return "iops"
	}
	return "mhz"
}

func (e *vcExec) Read(ctx context.Context, a Action) (State, error) {
	if err := validate(a, e.sys); err != nil {
		return nil, err
	}
	var v string
	err := e.session(ctx, func(c *vim25.Client) error {
		var err error
		v, err = e.read(ctx, c, a)
		return err
	})
	if err != nil {
		return nil, err
	}
	return State{vcKey(a.Kind): v}, nil
}

func (e *vcExec) Apply(ctx context.Context, a Action, _ State) error {
	if err := validate(a, e.sys); err != nil {
		return err
	}
	val := a.Params[vcKey(a.Kind)]
	return e.session(ctx, func(c *vim25.Client) error { return e.set(ctx, c, a, val) })
}

func (e *vcExec) Undo(ctx context.Context, a Action, b State) error {
	if err := validate(a, e.sys); err != nil {
		return err
	}
	re := reLimit
	if a.Kind == "vc-lun-psp" {
		re = reAnyPSP
	}
	old, err := before(b, vcKey(a.Kind), re)
	if err != nil {
		return err
	}
	return e.session(ctx, func(c *vim25.Client) error {
		cur, err := e.read(ctx, c, a)
		if err != nil || cur == old {
			return err
		}
		return e.set(ctx, c, a, old)
	})
}

func (e *vcExec) Same(ctx context.Context, a Action, b State) (bool, string, error) {
	now, err := e.Read(ctx, a)
	if err != nil {
		return false, "", err
	}
	k := vcKey(a.Kind)
	if now[k] != b[k] {
		return false, fmt.Sprintf("%s: before %q, now %q", k, b[k], now[k]), nil
	}
	return true, "", nil
}

// session logs in, runs fn and logs out.
func (e *vcExec) session(ctx context.Context, fn func(c *vim25.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, jobTimeout+callTimeout)
	defer cancel()
	rt, err := httpx.NewTransport(httpx.Options{CAFile: e.sys.CAFile, TLSServerName: e.sys.TLSServerName,
		InsecureSkipVerify: e.sys.Insecure, ResponseHeaderTimeout: callTimeout})
	if err != nil {
		return err
	}
	sc := soap.NewClient(e.u, e.sys.Insecure)
	sc.Client.Transport = rt
	sc.Client.Timeout = callTimeout
	sc.UserAgent = "sanset gamelab"
	c, err := vim25.NewClient(ctx, sc)
	if err != nil {
		return fmt.Errorf("gamelab: vCenter %s: %v", e.sys.Name, err)
	}
	if t := c.ServiceContent.About.ApiType; t != "VirtualCenter" { // ESXi changes go through vCenter only, never a host
		return fmt.Errorf("gamelab: %s is %q, not a vCenter: lab mode changes ESXi only through vCenter", e.sys.Name, t)
	}
	sm := c.ServiceContent.SessionManager
	if sm == nil {
		return fmt.Errorf("gamelab: vCenter %s: no session manager", e.sys.Name)
	}
	if _, err := methods.Login(ctx, c, &types.Login{This: *sm, UserName: e.sys.Username, Password: e.sys.Password}); err != nil {
		return fmt.Errorf("gamelab: vCenter %s: login as %q: %v", e.sys.Name, e.sys.Username, err)
	}
	defer func() {
		lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
		defer lcancel()
		_, _ = methods.Logout(lctx, c, &types.Logout{This: *sm})
	}()
	return fn(c)
}

// find is the one managed object of type typ named name.
func (e *vcExec) find(ctx context.Context, c *vim25.Client, typ, name string) (types.ManagedObjectReference, error) {
	m := view.NewManager(c)
	v, err := m.CreateContainerView(ctx, c.ServiceContent.RootFolder, []string{typ}, true)
	if err != nil {
		return types.ManagedObjectReference{}, err
	}
	defer func() { _ = v.Destroy(context.WithoutCancel(ctx)) }()
	refs, err := v.Find(ctx, []string{typ}, property.Match{"name": name})
	if err != nil {
		return types.ManagedObjectReference{}, err
	}
	switch len(refs) {
	case 0:
		return types.ManagedObjectReference{}, fmt.Errorf("gamelab: vCenter %s: no %s named %q", e.sys.Name, typ, name)
	case 1:
		return refs[0], nil
	}
	return types.ManagedObjectReference{}, fmt.Errorf("gamelab: vCenter %s: %d objects of type %s named %q", e.sys.Name, len(refs), typ, name)
}

// lunPath is the host's storage system and the device's multipath LU.
func (e *vcExec) lunPath(ctx context.Context, c *vim25.Client, host, naa string) (types.ManagedObjectReference, *types.HostMultipathInfoLogicalUnit, error) {
	var none types.ManagedObjectReference
	ref, err := e.find(ctx, c, "HostSystem", host)
	if err != nil {
		return none, nil, err
	}
	var h mo.HostSystem
	if err := property.DefaultCollector(c).RetrieveOne(ctx, ref, []string{"config.storageDevice", "configManager.storageSystem"}, &h); err != nil {
		return none, nil, err
	}
	if h.Config == nil || h.Config.StorageDevice == nil || h.Config.StorageDevice.MultipathInfo == nil || h.ConfigManager.StorageSystem == nil {
		return none, nil, fmt.Errorf("gamelab: vCenter %s: host %s has no storage device information", e.sys.Name, host)
	}
	key := ""
	for _, l := range h.Config.StorageDevice.ScsiLun {
		if sl := l.GetScsiLun(); strings.EqualFold(sl.CanonicalName, naa) {
			key = sl.Key
		}
	}
	if key == "" {
		return none, nil, fmt.Errorf("gamelab: vCenter %s: host %s has no device %s", e.sys.Name, host, naa)
	}
	for i, lu := range h.Config.StorageDevice.MultipathInfo.Lun {
		if lu.Lun == key {
			return *h.ConfigManager.StorageSystem, &h.Config.StorageDevice.MultipathInfo.Lun[i], nil
		}
	}
	return none, nil, fmt.Errorf("gamelab: vCenter %s: host %s has no multipath information for %s", e.sys.Name, host, naa)
}

// vmConfig is the VM's reference, its disk by label (when disk != "") and CPU allocation.
func (e *vcExec) vmConfig(ctx context.Context, c *vim25.Client, name, disk string) (types.ManagedObjectReference, *types.VirtualDisk, *types.ResourceAllocationInfo, error) {
	var none types.ManagedObjectReference
	ref, err := e.find(ctx, c, "VirtualMachine", name)
	if err != nil {
		return none, nil, nil, err
	}
	var vm mo.VirtualMachine
	if err := property.DefaultCollector(c).RetrieveOne(ctx, ref, []string{"config.hardware.device", "config.cpuAllocation"}, &vm); err != nil {
		return none, nil, nil, err
	}
	if vm.Config == nil {
		return none, nil, nil, fmt.Errorf("gamelab: vCenter %s: VM %s has no config", e.sys.Name, name)
	}
	if disk == "" {
		return ref, nil, vm.Config.CpuAllocation, nil
	}
	for _, d := range vm.Config.Hardware.Device {
		if vd, ok := d.(*types.VirtualDisk); ok && vd.DeviceInfo != nil && vd.DeviceInfo.GetDescription().Label == disk {
			return ref, vd, vm.Config.CpuAllocation, nil
		}
	}
	return none, nil, nil, fmt.Errorf("gamelab: vCenter %s: VM %s has no %q", e.sys.Name, name, disk)
}

func limitText(l *int64) string {
	if l == nil {
		return "-1"
	}
	return strconv.FormatInt(*l, 10)
}

func (e *vcExec) read(ctx context.Context, c *vim25.Client, a Action) (string, error) {
	p := a.Params
	switch a.Kind {
	case "vc-lun-psp":
		_, lu, err := e.lunPath(ctx, c, p["host"], p["naa"])
		if err != nil {
			return "", err
		}
		if lu.Policy == nil {
			return "", fmt.Errorf("gamelab: vCenter %s: %s on %s has no path policy", e.sys.Name, p["naa"], p["host"])
		}
		return lu.Policy.GetHostMultipathInfoLogicalUnitPolicy().Policy, nil
	case "vc-disk-iops":
		_, d, _, err := e.vmConfig(ctx, c, p["vm"], p["disk"])
		if err != nil {
			return "", err
		}
		if d.StorageIOAllocation == nil {
			return "-1", nil
		}
		return limitText(d.StorageIOAllocation.Limit), nil
	case "vc-cpu-limit":
		_, _, cpu, err := e.vmConfig(ctx, c, p["vm"], "")
		if err != nil {
			return "", err
		}
		if cpu == nil {
			return "-1", nil
		}
		return limitText(cpu.Limit), nil
	}
	return "", fmt.Errorf("gamelab: %s is not a vCenter action", a.Kind)
}

func (e *vcExec) set(ctx context.Context, c *vim25.Client, a Action, val string) error {
	p := a.Params
	switch a.Kind {
	case "vc-lun-psp":
		ss, lu, err := e.lunPath(ctx, c, p["host"], p["naa"])
		if err != nil {
			return err
		}
		_, err = methods.SetMultipathLunPolicy(ctx, c, &types.SetMultipathLunPolicy{This: ss, LunId: lu.Id,
			Policy: &types.HostMultipathInfoLogicalUnitPolicy{Policy: val}})
		if err != nil {
			return fmt.Errorf("gamelab: vCenter %s: SetMultipathLunPolicy(%s, %s) on %s: %v", e.sys.Name, p["naa"], val, p["host"], err)
		}
		return nil
	case "vc-disk-iops", "vc-cpu-limit":
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil || n < -1 {
			return fmt.Errorf("gamelab: %s: bad limit %q", a.Kind, val)
		}
		ref, d, _, err := e.vmConfig(ctx, c, p["vm"], p["disk"])
		if err != nil {
			return err
		}
		var spec types.VirtualMachineConfigSpec
		if a.Kind == "vc-cpu-limit" {
			spec.CpuAllocation = &types.ResourceAllocationInfo{Limit: &n}
		} else {
			if d.StorageIOAllocation == nil {
				d.StorageIOAllocation = &types.StorageIOAllocationInfo{}
			}
			d.StorageIOAllocation.Limit = &n
			spec.DeviceChange = []types.BaseVirtualDeviceConfigSpec{&types.VirtualDeviceConfigSpec{
				Operation: types.VirtualDeviceConfigSpecOperationEdit, Device: d}}
		}
		task, err := object.NewVirtualMachine(c, ref).Reconfigure(ctx, spec)
		if err != nil {
			return fmt.Errorf("gamelab: vCenter %s: ReconfigVM_Task(%s): %v", e.sys.Name, p["vm"], err)
		}
		wctx, cancel := context.WithTimeout(ctx, jobTimeout)
		defer cancel()
		if err := task.Wait(wctx); err != nil {
			return fmt.Errorf("gamelab: vCenter %s: ReconfigVM_Task(%s): %v", e.sys.Name, p["vm"], err)
		}
		return nil
	}
	return fmt.Errorf("gamelab: %s is not a vCenter action", a.Kind)
}

// Test logs in and out with the lab account and reads what the server is:
// the Settings > Game lab connection test.
func (e *vcExec) Test(ctx context.Context) (string, error) {
	var out string
	err := e.session(ctx, func(c *vim25.Client) error {
		a := c.ServiceContent.About
		out = fmt.Sprintf("%s (%s), signed in as %s", a.FullName, a.ApiType, e.sys.Username)
		return nil
	})
	return out, err
}

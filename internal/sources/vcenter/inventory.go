package vcenter

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unique"

	"github.com/vmware/govmomi/fault"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/types"
)

// The inventory: one container view over the whole vCenter and two
// property collectors of this session on it, one for the light properties
// of every object and one for the heavy storage properties of the hosts
// (HBAs, LUNs, multipath table: up to a few MB per host). The first
// WaitForUpdatesEx of each returns everything in pages (MaxObjectUpdates);
// every later one, with the version token, returns only what changed since:
// nothing at all on a quiet vCenter. A new session (expiry, vCenter
// restart) or a lost version builds the view and collectors again; once a
// week the same collectors are asked from the empty version (everything
// again, 0 setup calls).

// Property lists: only what SANset shows.
var (
	vmProps = []string{"name", "runtime.host", "runtime.powerState", "config.uuid", "config.instanceUuid", "config.template",
		"config.hardware.device", "config.files.vmPathName", "summary.config.numCpu", "summary.config.memorySizeMB",
		// CPU limit and reservation: a VM held back by its own CPU limit (high ready, host not busy). Same
		// PropertyCollector call (WaitForUpdatesEx); changes come as updates like the rest.
		"config.cpuAllocation"}
	hostProps = []string{"name", "parent", "runtime.connectionState", "runtime.inMaintenanceMode",
		"config.product.version", "config.product.build"}
	hostHeavyProps = []string{"config.storageDevice.hostBusAdapter", "config.storageDevice.scsiLun", "config.storageDevice.multipathInfo"}
	dsProps        = []string{"name", "parent", "summary.capacity", "summary.freeSpace", "summary.uncommitted", "summary.type", "summary.url", "info"}
	viewTypes      = []string{"VirtualMachine", "HostSystem", "Datastore", "ComputeResource", "StoragePod", "Datacenter"}
)

// hostNVMeProp is asked too when the vCenter's API is 7.0 or later (the
// property is 7.0+; an older vCenter would refuse the whole filter).
const hostNVMeProp = "config.storageDevice.nvmeTopology"

// Defaults of the hidden tuning (config: vcenter.*).
const (
	lightPage = 1000 // objects per WaitForUpdatesEx answer, light properties
	heavyPage = 20   // hosts per answer, storage properties
	// The full re-read sends every host's storage tables again (the
	// heaviest thing SANset asks); WaitForUpdatesEx already brings every
	// change, so it is only a weekly safety net (was daily until 2026-12-12).
	fullEvery = 7 * 24 * time.Hour
)

// Disk is one virtual disk of a VM.
type Disk struct {
	Key       int32
	Instance  string // the performance instance: scsi0:1, nvme0:0, sata0:0, ide0:0
	Datastore string // moid
	File      string
	RDM       string // the device of a raw device mapping (naa...), "" otherwise
	LunUUID   string
	CapKB     int64
	// RVTools-style facts from the same config.hardware.device (no extra
	// read): thin | thick-lazy | thick-eager (flat disks; "" otherwise),
	// RDM compatibility (physical | virtual), the disk's sharing
	// (sharingNone | sharingMultiWriter), its controller's bus sharing
	// (noSharing | virtualSharing | physicalSharing) and the disk mode.
	Provision, RDMMode, Sharing, BusSharing, Mode string
	IOPSLimit                                     int64  // StorageIOAllocation.Limit; 0 = unlimited (vCenter sends -1 or nothing)
	Shares                                        string // StorageIOAllocation.Shares.Level: low, normal, high, custom; "" if not sent
	// SnapDepth: the snapshot delta disks under it (backing parents), from
	// the same config.hardware.device answer (vmconf.go).
	SnapDepth int
}

// VM is one virtual machine.
type VM struct {
	MOID, Name, Host, Power   string
	label                     string // the name the export and metrics give it ("name (moid)" for a repeated name); set by the cycle
	UUID, InstanceUUID        string
	Template                  bool
	NumCPU                    int32
	MemMB                     int32
	HomeDS                    string // datastore name of the .vmx
	Disks                     []Disk
	controllers               map[int32]string
	devicesSeen, configMissed bool

	// CPULimitMHz and CPUReservMHz (config.cpuAllocation): 0 when none (no limit is vSphere's -1).
	CPULimitMHz, CPUReservMHz int64
}

// HBA is one FC adapter of a host.
type HBA struct {
	Key, Device, Model, Driver string
	PWWN, NWWN                 string
}

// LUN is one SCSI device of a host.
type LUN struct {
	Key, Canonical, UUID string
	Capacity             int64
	QueueDepth           int32
}

// Path is one ESXi path of a device. A full-scale estate has ~5M paths and
// a host only a few dozen (state, adapter, target) combinations, so those
// are one shared PathEnds per host (Path is 32 bytes, not 88: ~300 MB less).
// Never nil in a Path the inventory made; read-only once made.
type Path struct {
	Name string
	*PathEnds
	// Working: ESXi sends I/O down this path now ("Active (I/O)"). With
	// ALUA only the optimized paths of the device are working; on an
	// active/active array every active path is.
	Working bool
}

// PathEnds is what many paths of a host share: state, HBA and array port.
type PathEnds struct {
	State, Adapter         string
	TargetWWPN, TargetWWNN string
	// Target is ESXi's target number T of the path's runtime name
	// (vmhba2:C0:T1:L5), read from the path's key or name; -1 when neither
	// carries one. T is numbered per HBA, one per array port it reaches, so
	// a log line's vmhbaN:C:T:L names exactly one array port (and the
	// shared ends stay a few per host).
	Target int32
}

// MPLun is one device's multipathing.
type MPLun struct {
	LUNKey, ID   string
	Policy, SATP string
	Paths        []Path
}

// Host is one ESXi host.
type Host struct {
	MOID, Name, Parent, Conn string
	label                    string // the host name the topology uses (kuparashit's spelling), set by the cycle
	Maintenance              bool
	Version, Build           string
	HBAs                     []HBA
	LUNs                     []LUN
	MP                       []MPLun
	// NVMe: the NVMe-oF controllers the host is connected to (nvmeTopology, vSphere 7.0+).
	NVMe        []NVMeCtrl
	storageRead bool
}

// NVMeCtrl is one connected NVMe controller and the namespaces it serves.
type NVMeCtrl struct {
	Adapter   string // the adapter's key (key-vim.host.TcpHba-vmhba65) or device
	Transport string // HostNvmeTransportType: fibreChannel, tcp, rdma, pcie, loopback
	SubNQN    string
	Name      string // "<subnqn>#<vmhba>#<address>" on NVMe-oF
	Number    int32
	NS        []NVMeNS
}

// NVMeNS is one namespace of a controller: the device ESXi lists and its id.
type NVMeNS struct {
	Name string // eui.*, uuid.* (the device's canonical name)
	ID   int32
}

// Datastore is one datastore.
type Datastore struct {
	MOID, Name, Parent, Type, URL string
	Capacity, Free                int64
	Extents                       []string // VMFS devices, head first
	NAS                           string   // NFS remote host:path

	// Uncommitted: summary.uncommitted, what thin disks may still grow by
	// (nil = vCenter gave none). Provisioned = Capacity - Free + Uncommitted.
	Uncommitted *int64
	// From info (VMFS only): VMFS major version, UNMAP priority (none | low
	// | medium | high) and granularity (KB); 0/"" = not given.
	VMFSMajor     int32
	VMFSVersion   string
	UnmapPriority string
	UnmapGranKB   int32
}

// Inventory is the vCenter's objects as last read.
type Inventory struct {
	VMs     map[string]*VM
	Hosts   map[string]*Host
	DS      map[string]*Datastore
	Compute map[string]string // moid -> name (clusters and standalone hosts)
	Cluster map[string]bool   // moid -> is a cluster
	Pods    map[string]string // datastore cluster moid -> name
	DCs     map[string]string
	At      time.Time // last change applied
	FullAt  time.Time // last full read
	// pathNames: keep each path's runtime name (only per-path I/O,
	// vcenter.path_luns, needs it; millions of paths at site scale).
	pathNames bool
}

func newInventory() *Inventory {
	return &Inventory{VMs: map[string]*VM{}, Hosts: map[string]*Host{}, DS: map[string]*Datastore{},
		Compute: map[string]string{}, Cluster: map[string]bool{}, Pods: map[string]string{}, DCs: map[string]string{}}
}

// inventory keeps the session objects and the version tokens.
type inventory struct {
	c          *Client
	gen        int
	view       types.ManagedObjectReference
	pcs        [2]types.ManagedObjectReference // light, heavy
	ver        [2]string
	inv        *Inventory // complete; nil before the first full read
	next       *Inventory // a full read in progress
	nextDone   [2]bool
	lightPage  int
	heavyPage  int
	fullEvery  time.Duration
	changes    int // object updates applied since the last export
	lastUpdate int // objects in the last WaitForUpdatesEx round
}

func filterSpec(view types.ManagedObjectReference, sets []types.PropertySpec) types.PropertyFilterSpec {
	return types.PropertyFilterSpec{
		ObjectSet: []types.ObjectSpec{{Obj: view, Skip: types.NewBool(true),
			SelectSet: []types.BaseSelectionSpec{&types.TraversalSpec{Type: "ContainerView", Path: "view", Skip: types.NewBool(false)}}}},
		PropSet: sets,
	}
}

// begin creates the view and the two collectors of this session.
func (iv *inventory) begin(ctx context.Context, v *vim25.Client, gen int) error {
	sc := v.ServiceContent
	if sc.ViewManager == nil {
		return fmt.Errorf("vCenter has no view manager (API %s)", sc.About.ApiVersion)
	}
	cv, err := methods.CreateContainerView(ctx, v, &types.CreateContainerView{This: *sc.ViewManager, Container: sc.RootFolder, Type: viewTypes, Recursive: true})
	if err != nil {
		return fmt.Errorf("container view: %w", err)
	}
	iv.view = cv.Returnval
	light := []types.PropertySpec{
		{Type: "VirtualMachine", PathSet: vmProps},
		{Type: "HostSystem", PathSet: hostProps},
		{Type: "Datastore", PathSet: dsProps},
		{Type: "ComputeResource", PathSet: []string{"name"}},
		{Type: "StoragePod", PathSet: []string{"name"}},
		{Type: "Datacenter", PathSet: []string{"name"}},
	}
	heavy := []types.PropertySpec{{Type: "HostSystem", PathSet: hostHeavyProps}}
	if apiAtLeast(sc.About.ApiVersion, 7) {
		heavy[0].PathSet = append(append([]string(nil), hostHeavyProps...), hostNVMeProp)
	}
	for i, set := range [][]types.PropertySpec{light, heavy} {
		pc, err := methods.CreatePropertyCollector(ctx, v, &types.CreatePropertyCollector{This: sc.PropertyCollector})
		if err != nil {
			return fmt.Errorf("property collector: %w", err)
		}
		iv.pcs[i] = pc.Returnval
		if _, err := methods.CreateFilter(ctx, v, &types.CreateFilter{This: pc.Returnval, Spec: filterSpec(iv.view, set)}); err != nil {
			return fmt.Errorf("filter: %w", err)
		}
		iv.ver[i] = ""
	}
	iv.gen = gen
	iv.next = newInventory()
	iv.next.pathNames = iv.c.src.VCenter.PathLUNs > 0
	iv.nextDone = [2]bool{}
	return nil
}

// Sync brings the inventory up to date: the changes since the last call,
// or a full read on a new session, a lost version or once a day. It
// returns the inventory (nil until the first full read completes) and
// whether anything changed.
func (iv *inventory) Sync(ctx context.Context, now time.Time) (*Inventory, bool, error) {
	changed := false
	err := iv.c.Call(ctx, func(ctx context.Context, v *vim25.Client, gen int) error {
		if iv.gen != gen || iv.pcs[0].Value == "" {
			if err := iv.begin(ctx, v, gen); err != nil {
				iv.pcs = [2]types.ManagedObjectReference{}
				return err
			}
		} else if iv.next == nil && iv.inv != nil && now.Sub(iv.inv.FullAt) >= iv.fullEvery {
			// The daily full read (catches anything an update missed): the
			// same collectors asked from the initial (empty) version answer
			// everything again, no new view, collector or filter.
			iv.ver = [2]string{}
			iv.next = newInventory()
			iv.next.pathNames = iv.c.src.VCenter.PathLUNs > 0
			iv.nextDone = [2]bool{}
		}
		for i := range iv.pcs {
			n, err := iv.drain(ctx, v, i, now)
			if err != nil {
				if fault.Is(err, &types.ManagedObjectNotFound{}) || fault.Is(err, &types.InvalidCollectorVersion{}) {
					iv.pcs = [2]types.ManagedObjectReference{} // read everything again next time
				}
				return err
			}
			changed = changed || n > 0
		}
		if iv.next != nil && iv.nextDone[0] && iv.nextDone[1] {
			iv.next.FullAt, iv.next.At = now, now
			iv.inv, iv.next = iv.next, nil
			changed = true
		}
		return nil
	})
	if changed && iv.inv != nil {
		iv.inv.At = now
	}
	return iv.inv, changed, err
}

// drain asks collector i for its updates until none are left.
func (iv *inventory) drain(ctx context.Context, v *vim25.Client, i int, now time.Time) (int, error) {
	page := iv.lightPage
	if i == 1 {
		page = iv.heavyPage
	}
	target := iv.inv
	if iv.next != nil { // a full read runs: everything goes into the new one
		target = iv.next
	}
	total := 0
	for rounds := 0; rounds < 10000; rounds++ {
		res, err := methods.WaitForUpdatesEx(ctx, v, &types.WaitForUpdatesEx{This: iv.pcs[i], Version: iv.ver[i],
			Options: &types.WaitOptions{MaxWaitSeconds: types.NewInt32(0), MaxObjectUpdates: int32(page)}})
		if err != nil {
			return total, err
		}
		us := res.Returnval
		if us == nil {
			break
		}
		iv.ver[i] = us.Version
		for _, f := range us.FilterSet {
			for _, ou := range f.ObjectSet {
				target.apply(ou)
				total++
			}
		}
		if us.Truncated == nil || !*us.Truncated {
			break
		}
	}
	if iv.next != nil {
		iv.nextDone[i] = true
	}
	iv.changes += total
	return total, nil
}

// apply one object update.
func (inv *Inventory) apply(ou types.ObjectUpdate) {
	id := ou.Obj.Value
	if ou.Kind == types.ObjectUpdateKindLeave {
		switch ou.Obj.Type {
		case "VirtualMachine":
			delete(inv.VMs, id)
		case "HostSystem":
			delete(inv.Hosts, id)
		case "Datastore":
			delete(inv.DS, id)
		case "StoragePod":
			delete(inv.Pods, id)
		case "Datacenter":
			delete(inv.DCs, id)
		default:
			delete(inv.Compute, id)
		}
		return
	}
	switch ou.Obj.Type {
	case "VirtualMachine":
		vm := inv.VMs[id]
		if vm == nil {
			vm = &VM{MOID: id}
			inv.VMs[id] = vm
		}
		for _, c := range ou.ChangeSet {
			vm.set(c)
		}
	case "HostSystem":
		h := inv.Hosts[id]
		if h == nil {
			h = &Host{MOID: id}
			inv.Hosts[id] = h
		}
		for _, c := range ou.ChangeSet {
			h.set(c, inv.pathNames)
		}
	case "Datastore":
		d := inv.DS[id]
		if d == nil {
			d = &Datastore{MOID: id}
			inv.DS[id] = d
		}
		for _, c := range ou.ChangeSet {
			d.set(c)
		}
	case "StoragePod", "Datacenter":
		for _, c := range ou.ChangeSet {
			if c.Name == "name" {
				if s, ok := c.Val.(string); ok {
					if ou.Obj.Type == "StoragePod" {
						inv.Pods[id] = s
					} else {
						inv.DCs[id] = s
					}
				}
			}
		}
	default: // ComputeResource, ClusterComputeResource
		for _, c := range ou.ChangeSet {
			if c.Name == "name" {
				if s, ok := c.Val.(string); ok {
					inv.Compute[id] = s
					inv.Cluster[id] = ou.Obj.Type == "ClusterComputeResource"
				}
			}
		}
	}
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func moid(v any) string {
	switch x := v.(type) {
	case types.ManagedObjectReference:
		return x.Value
	case *types.ManagedObjectReference:
		if x != nil {
			return x.Value
		}
	}
	return ""
}

func boolOf(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case *bool:
		return x != nil && *x
	}
	return false
}

func intOf(v any) int64 {
	switch x := v.(type) {
	case int32:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

func (vm *VM) set(c types.PropertyChange) {
	del := c.Op == types.PropertyChangeOpRemove || c.Op == types.PropertyChangeOpIndirectRemove
	switch c.Name {
	case "name":
		vm.Name = str(c.Val)
	case "runtime.host":
		vm.Host = moid(c.Val)
	case "runtime.powerState":
		vm.Power = str(c.Val)
	case "config.uuid":
		vm.UUID = str(c.Val)
	case "config.instanceUuid":
		vm.InstanceUUID = str(c.Val)
	case "config.template":
		vm.Template = boolOf(c.Val)
	case "config.files.vmPathName":
		vm.HomeDS = dsOfPath(str(c.Val))
	case "summary.config.numCpu":
		vm.NumCPU = int32(intOf(c.Val))
	case "summary.config.memorySizeMB":
		vm.MemMB = int32(intOf(c.Val))
	case "config.cpuAllocation":
		vm.CPULimitMHz, vm.CPUReservMHz = 0, 0
		if del {
			return
		}
		switch a := c.Val.(type) {
		case types.ResourceAllocationInfo:
			vm.CPULimitMHz, vm.CPUReservMHz = allocMHz(a.Limit), allocMHz(a.Reservation)
		case *types.ResourceAllocationInfo:
			if a != nil {
				vm.CPULimitMHz, vm.CPUReservMHz = allocMHz(a.Limit), allocMHz(a.Reservation)
			}
		}
	case "config.hardware.device":
		vm.Disks, vm.devicesSeen = nil, true
		if del {
			return
		}
		var devs []types.BaseVirtualDevice
		switch x := c.Val.(type) {
		case types.ArrayOfVirtualDevice:
			devs = x.VirtualDevice
		case []types.BaseVirtualDevice:
			devs = x
		}
		vm.setDevices(devs)
	}
}

// dsOfPath is the datastore name of "[ds1] vm/vm.vmx".
func dsOfPath(p string) string {
	if strings.HasPrefix(p, "[") {
		if i := strings.IndexByte(p, ']'); i > 0 {
			return p[1:i]
		}
	}
	return ""
}

func (vm *VM) setDevices(devs []types.BaseVirtualDevice) {
	ctl := map[int32]string{}
	bus := map[int32]string{}
	for _, d := range devs {
		var prefix string
		switch d.(type) {
		case types.BaseVirtualSCSIController:
			prefix = "scsi"
		case *types.VirtualNVMEController:
			prefix = "nvme"
		case *types.VirtualAHCIController, types.BaseVirtualSATAController:
			prefix = "sata"
		case *types.VirtualIDEController:
			prefix = "ide"
		default:
			continue
		}
		if bc, ok := d.(types.BaseVirtualController); ok {
			c := bc.GetVirtualController()
			ctl[c.Key] = fmt.Sprintf("%s%d", prefix, c.BusNumber)
		}
		if sc, ok := d.(types.BaseVirtualSCSIController); ok {
			bus[sc.GetVirtualSCSIController().Key] = string(sc.GetVirtualSCSIController().SharedBus)
		}
	}
	for _, d := range devs {
		disk, ok := d.(*types.VirtualDisk)
		if !ok {
			continue
		}
		x := Disk{Key: disk.Key, CapKB: disk.CapacityInKB}
		if disk.UnitNumber != nil {
			if p, ok := ctl[disk.ControllerKey]; ok {
				x.Instance = fmt.Sprintf("%s:%d", p, *disk.UnitNumber)
			}
		}
		if fb, ok := disk.Backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
			b := fb.GetVirtualDeviceFileBackingInfo()
			x.File = b.FileName
			if b.Datastore != nil {
				x.Datastore = b.Datastore.Value
			}
		}
		if r, ok := disk.Backing.(*types.VirtualDiskRawDiskMappingVer1BackingInfo); ok {
			x.LunUUID = r.LunUuid
			x.RDM = deviceOf(r.DeviceName)
		}
		x.diskFacts(disk, bus)
		x.IOPSLimit, x.Shares = ioAllocation(disk.StorageIOAllocation)
		x.SnapDepth = diskDepth(disk)
		vm.Disks = append(vm.Disks, x)
	}
	sort.Slice(vm.Disks, func(i, j int) bool { return vm.Disks[i].Key < vm.Disks[j].Key })
}

// ioAllocation is a disk's IOPS limit (0 = unlimited: vCenter sends -1 or
// leaves it out) and its shares level.
func ioAllocation(a *types.StorageIOAllocationInfo) (int64, string) {
	if a == nil {
		return 0, ""
	}
	var lim int64
	if a.Limit != nil && *a.Limit > 0 {
		lim = *a.Limit
	}
	var sh string
	if a.Shares != nil {
		sh = string(a.Shares.Level)
	}
	return lim, sh
}

// deviceOf is the device name of "/vmfs/devices/disks/naa.6000..." (or a vml id).
func deviceOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	return p
}

func (h *Host) set(c types.PropertyChange, pathNames bool) {
	switch c.Name {
	case "name":
		h.Name = str(c.Val)
	case "parent":
		h.Parent = moid(c.Val)
	case "runtime.connectionState":
		h.Conn = str(c.Val)
	case "runtime.inMaintenanceMode":
		h.Maintenance = boolOf(c.Val)
	case "config.product.version":
		h.Version = str(c.Val)
	case "config.product.build":
		h.Build = str(c.Val)
	case "config.storageDevice.hostBusAdapter":
		h.HBAs, h.storageRead = nil, true
		var list []types.BaseHostHostBusAdapter
		switch x := c.Val.(type) {
		case types.ArrayOfHostHostBusAdapter:
			list = x.HostHostBusAdapter
		case []types.BaseHostHostBusAdapter:
			list = x
		}
		for _, a := range list {
			fc, ok := a.(*types.HostFibreChannelHba)
			if !ok {
				if fcoe, ok2 := a.(*types.HostFibreChannelOverEthernetHba); ok2 {
					fc, ok = &fcoe.HostFibreChannelHba, true
				}
			}
			if !ok || fc.PortWorldWideName == 0 {
				continue
			}
			h.HBAs = append(h.HBAs, HBA{Key: fc.Key, Device: fc.Device, Model: fc.Model, Driver: fc.Driver,
				PWWN: WWN(fc.PortWorldWideName), NWWN: WWN(fc.NodeWorldWideName)})
		}
	case "config.storageDevice.scsiLun":
		h.LUNs, h.storageRead = nil, true
		var list []types.BaseScsiLun
		switch x := c.Val.(type) {
		case types.ArrayOfScsiLun:
			list = x.ScsiLun
		case []types.BaseScsiLun:
			list = x
		}
		for _, l := range list {
			s := l.GetScsiLun()
			if s.LunType != "" && s.LunType != "disk" {
				continue // controllers, enclosures, CD-ROMs
			}
			// Interned: a shared device has the same key, name and UUID on
			// every host of its cluster (~1M LUN rows at full scale).
			x := LUN{Key: intern(s.Key), Canonical: intern(s.CanonicalName), UUID: intern(s.Uuid)}
			if s.QueueDepth != 0 {
				x.QueueDepth = s.QueueDepth
			}
			if d, ok := l.(*types.HostScsiDisk); ok {
				x.Capacity = d.Capacity.Block * int64(d.Capacity.BlockSize)
			}
			h.LUNs = append(h.LUNs, x)
		}
	case hostNVMeProp:
		h.NVMe, h.storageRead = nil, true
		var t *types.HostNvmeTopology
		switch x := c.Val.(type) {
		case types.HostNvmeTopology:
			t = &x
		case *types.HostNvmeTopology:
			t = x
		}
		if t == nil {
			return
		}
		for _, a := range t.Adapter {
			for _, k := range a.ConnectedController {
				x := NVMeCtrl{Adapter: k.AssociatedAdapter, Transport: k.TransportType, SubNQN: k.Subnqn, Name: k.Name, Number: k.ControllerNumber}
				if x.Adapter == "" {
					x.Adapter = a.Adapter
				}
				for _, n := range k.AttachedNamespace {
					x.NS = append(x.NS, NVMeNS{Name: n.Name, ID: n.Id})
				}
				h.NVMe = append(h.NVMe, x)
			}
		}
	case "config.storageDevice.multipathInfo":
		h.MP, h.storageRead = nil, true
		var mi *types.HostMultipathInfo
		switch x := c.Val.(type) {
		case types.HostMultipathInfo:
			mi = &x
		case *types.HostMultipathInfo:
			mi = x
		}
		if mi == nil {
			return
		}
		// A host has thousands of paths over a few HBAs, targets, policies
		// and states, and a shared device the same key and ID on every host
		// of its cluster: one copy of each string in the process (the
		// decoded answer is dropped, so the inventory holds a few MB per
		// host less).
		wwns := map[int64]string{}
		wwn := func(n int64) string {
			if x, ok := wwns[n]; ok {
				return x
			}
			x := intern(WWN(n))
			wwns[n] = x
			return x
		}
		ends := map[PathEnds]*PathEnds{}
		endsOf := func(e PathEnds) *PathEnds {
			if x, ok := ends[e]; ok {
				return x
			}
			x := &e
			ends[e] = x
			return x
		}
		h.MP = make([]MPLun, 0, len(mi.Lun))
		for _, l := range mi.Lun {
			m := MPLun{LUNKey: intern(l.Lun), ID: intern(l.Id), Paths: make([]Path, 0, len(l.Path))}
			if l.Policy != nil {
				m.Policy = intern(l.Policy.GetHostMultipathInfoLogicalUnitPolicy().Policy)
			}
			if l.StorageArrayTypePolicy != nil {
				m.SATP = intern(l.StorageArrayTypePolicy.Policy)
			}
			for _, p := range l.Path {
				e := PathEnds{State: intern(pathState(p.PathState, p.State)), Adapter: intern(p.Adapter), Target: targetNumber(p.Key, p.Name)}
				if t, ok := p.Transport.(*types.HostFibreChannelTargetTransport); ok {
					e.TargetWWPN, e.TargetWWNN = wwn(t.PortWorldWideName), wwn(t.NodeWorldWideName)
				}
				x := Path{PathEnds: endsOf(e), Working: p.IsWorkingPath != nil && *p.IsWorkingPath}
				_, tcp := p.Transport.(*types.HostTcpTargetTransport)
				if pathNames || tcp { // NVMe/TCP: the name carries the target address (nvme.go)
					x.Name = p.Name
				}
				m.Paths = append(m.Paths, x)
			}
			h.MP = append(h.MP, m)
		}
	}
}

// targetNumber is T of the first "vmhbaN:C<c>:T<t>:L<l>" in the path's key
// ("key-vim.host.MultipathInfo.Path-vmhba2:C0:T1:L5") or name (older ESXi
// names paths by their runtime name; newer by fc.<wwnn>:<wwpn>-...); -1
// when neither has one. No extra property: both come with multipathInfo.
func targetNumber(key, name string) int32 {
	for _, s := range [2]string{key, name} {
		i := strings.Index(s, "vmhba")
		for i >= 0 {
			if t, ok := ctlTarget(s[i:]); ok {
				return t
			}
			j := strings.Index(s[i+5:], "vmhba")
			if j < 0 {
				break
			}
			i += 5 + j
		}
	}
	return -1
}

// ctlTarget reads T from "vmhbaN:C<c>:T<t>:L<l>" at the start of s.
func ctlTarget(s string) (int32, bool) {
	s = s[5:]
	num := func(pre byte) (int64, bool) {
		if len(s) == 0 || s[0] != pre {
			return 0, false
		}
		s = s[1:]
		n := 0
		for n < len(s) && s[n] >= '0' && s[n] <= '9' {
			n++
		}
		if n == 0 || n > 6 {
			return 0, false
		}
		v, err := strconv.ParseInt(s[:n], 10, 32)
		s = s[n:]
		if len(s) > 0 && s[0] == ':' {
			s = s[1:]
		}
		return v, err == nil
	}
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	if n == 0 || n >= len(s) || s[n] != ':' {
		return 0, false
	}
	s = s[n+1:]
	if _, ok := num('C'); !ok {
		return 0, false
	}
	t, ok := num('T')
	if !ok {
		return 0, false
	}
	if _, ok := num('L'); !ok {
		return 0, false
	}
	return int32(t), true
}

// intern returns the process's one copy of s (package unique): the
// inventories of 14 vCenters repeat device keys, UUIDs and WWNs per host.
func intern(s string) string {
	if s == "" {
		return ""
	}
	return unique.Make(s).Value()
}

// pathState is ESXi's path state in SANset's words: active, standby, dead, off.
func pathState(pathState, state string) string {
	s := strings.ToLower(pathState)
	if s == "" {
		s = strings.ToLower(state)
	}
	switch s {
	case "active", "standby", "dead":
		return s
	case "disabled", "off":
		return "off"
	case "unknown", "":
		return "dead"
	}
	return s
}

func (d *Datastore) set(c types.PropertyChange) {
	switch c.Name {
	case "name":
		d.Name = str(c.Val)
	case "parent":
		d.Parent = moid(c.Val)
	case "summary.capacity":
		d.Capacity = intOf(c.Val)
	case "summary.freeSpace":
		d.Free = intOf(c.Val)
	case "summary.uncommitted":
		d.Uncommitted = nil
		if c.Val != nil {
			n := intOf(c.Val)
			d.Uncommitted = &n
		}
	case "summary.type":
		d.Type = str(c.Val)
	case "summary.url":
		d.URL = str(c.Val)
	case "info":
		d.Extents, d.NAS = nil, ""
		// A real vCenter's answer decodes to the struct itself
		// (types.VmfsDatastoreInfo), not a pointer: v1.1.2 read only the
		// pointer, so every VMFS datastore had no extents and its
		// ds:///vmfs/volumes/ URL went out as the device.
		var vmfs *types.VmfsDatastoreInfo
		var nas *types.NasDatastoreInfo
		switch x := c.Val.(type) {
		case types.VmfsDatastoreInfo:
			vmfs = &x
		case *types.VmfsDatastoreInfo:
			vmfs = x
		case types.NasDatastoreInfo:
			nas = &x
		case *types.NasDatastoreInfo:
			nas = x
		}
		if vmfs != nil {
			d.vmfsFacts(vmfs)
			if vmfs.Vmfs != nil {
				for _, e := range vmfs.Vmfs.Extent {
					d.Extents = append(d.Extents, e.DiskName)
				}
			}
		}
		if nas != nil && nas.Nas != nil {
			d.NAS = nas.Nas.RemoteHost + ":" + nas.Nas.RemotePath
		}
	}
}

// WWN writes a 64-bit world wide name as aa:bb:cc:dd:ee:ff:00:11.
func WWN(n int64) string {
	if n == 0 {
		return ""
	}
	u := uint64(n)
	var b strings.Builder
	for i := 7; i >= 0; i-- {
		if i < 7 {
			b.WriteByte(':')
		}
		fmt.Fprintf(&b, "%02x", byte(u>>(8*uint(i))))
	}
	return b.String()
}

// apiAtLeast says an API version string ("8.0.3.0") is at least major.
func apiAtLeast(v string, major int) bool {
	m, _, _ := strings.Cut(strings.TrimSpace(v), ".")
	n, err := strconv.Atoi(m)
	return err == nil && n >= major
}

// allocMHz is a vSphere allocation value (limit or reservation): nil and -1
// (unlimited) read as 0.
func allocMHz(v *int64) int64 {
	if v == nil || *v < 0 {
		return 0
	}
	return *v
}

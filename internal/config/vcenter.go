package config

import "fmt"

// VCenterOptions tune a vcenter source: one vCenter read directly over its
// vSphere API with a read-only user (docs/vendor/vcenter.md).
type VCenterOptions struct {
	// Name is the vCenter's name in SANset (the "vc" label, the topology's
	// vCenter, the kuparashit export's "vc"). Empty: the source name.
	Name string `yaml:"name,omitempty"`
	// Inventory: read hosts, VMs and datastores every inventory interval and
	// write them as this vCenter's export for the topology. Default true.
	Inventory *bool `yaml:"inventory,omitempty"`
	// Perf: read VM and ESXi performance every interval. Default true.
	Perf *bool `yaml:"perf,omitempty"`
	// PreferPerf: when Aria also reports this vCenter, which one writes its
	// VM and host numbers: "direct" (default; Aria then skips this vCenter)
	// or "aria" (this source reads numbers only while Aria has none for it).
	PreferPerf string `yaml:"prefer_perf,omitempty"`
	// PreferInventory: when kuparashit also exports this vCenter, which
	// export the topology uses: "direct" (default) or "kuparashit". The other
	// one is used while the preferred one is missing or older than a day.
	PreferInventory string `yaml:"prefer_inventory,omitempty"`
	// InventoryEvery: how often hosts, VMs and datastores are read. Default 1h.
	InventoryEvery Duration `yaml:"inventory_every,omitempty"`
	// VMBatch: VMs per performance query (default 100); HostBatch: hosts
	// per query (default 20). Smaller answers, more calls.
	VMBatch   int `yaml:"vm_batch,omitempty"`
	HostBatch int `yaml:"host_batch,omitempty"`
	// HostLUNs caps the per-LUN latency series per host (the LUNs its VMs
	// use first). Default 32; -1 = none.
	HostLUNs int `yaml:"host_luns,omitempty"`
	// Extra: VM CPU, memory and network numbers next to disk. Default true.
	Extra *bool `yaml:"extra,omitempty"`
	// PageSize: objects per property read page (maxObjects). Default 500.
	PageSize int `yaml:"page_size,omitempty"`
}

// Prefer values.
const (
	PreferDirect     = "direct"
	PreferAria       = "aria"
	PreferKuparashit = "kuparashit"
)

func on(b *bool) bool { return b == nil || *b }

// InventoryOn says whether the inventory is read (default on).
func (v VCenterOptions) InventoryOn() bool { return on(v.Inventory) }

// PerfOn says whether performance is read (default on).
func (v VCenterOptions) PerfOn() bool { return on(v.Perf) }

// ExtraOn says whether VM CPU, memory and network are read (default on).
func (v VCenterOptions) ExtraOn() bool { return on(v.Extra) }

func (v *VCenterOptions) defaults() {
	if v.PreferPerf == "" {
		v.PreferPerf = PreferDirect
	}
	if v.PreferInventory == "" {
		v.PreferInventory = PreferDirect
	}
	if v.InventoryEvery.Duration == 0 {
		v.InventoryEvery.Duration = 60 * 60e9
	}
	if v.VMBatch == 0 {
		v.VMBatch = 100
	}
	if v.HostBatch == 0 {
		v.HostBatch = 20
	}
	if v.HostLUNs == 0 {
		v.HostLUNs = 32
	}
	if v.PageSize == 0 {
		v.PageSize = 500
	}
}

func (v VCenterOptions) check(at string) []error {
	var errs []error
	if p := v.PreferPerf; p != PreferDirect && p != PreferAria {
		errs = append(errs, fmt.Errorf("%s: vcenter.prefer_perf must be direct or aria", at))
	}
	if p := v.PreferInventory; p != PreferDirect && p != PreferKuparashit {
		errs = append(errs, fmt.Errorf("%s: vcenter.prefer_inventory must be direct or kuparashit", at))
	}
	if v.VMBatch < 1 || v.VMBatch > 1000 || v.HostBatch < 1 || v.HostBatch > 500 {
		errs = append(errs, fmt.Errorf("%s: vcenter.vm_batch must be 1-1000 and host_batch 1-500", at))
	}
	if v.InventoryEvery.Duration < 5*60e9 {
		errs = append(errs, fmt.Errorf("%s: vcenter.inventory_every below 5m", at))
	}
	return errs
}

// VCName is the vCenter's name in SANset: vcenter.name, else the source name.
func (s Source) VCName() string {
	if s.VCenter.Name != "" {
		return s.VCenter.Name
	}
	return s.Name
}

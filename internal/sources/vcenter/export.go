package vcenter

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// The inventory in kuparashit's export format ({vc, esx, vms, ds}), so the
// topology works with no kuparashit at all and is richer next to it (every
// datastore and RDM of a VM, HBA WWPNs, real paths). Optional fields beyond
// kuparashit's own: fc_paths and multipath "it" (kuparashit/itpaths.go),
// hbas, build.

type expHBA struct {
	WWPN   string `json:"wwpn"`
	Name   string `json:"name,omitempty"`
	Model  string `json:"model,omitempty"`
	Driver string `json:"driver,omitempty"`
}

type expMP struct {
	NAA        string `json:"naa"`
	PSP        string `json:"psp,omitempty"`
	SATP       string `json:"satp,omitempty"`
	QueueDepth int32  `json:"queue_depth,omitempty"`
	Paths      int    `json:"paths"`
	Active     int    `json:"active"`
	Standby    int    `json:"standby"`
	Dead       int    `json:"dead"`
	IT         string `json:"it,omitempty"`
}

type expHost struct {
	PWWNs   []string             `json:"pwwns"`
	LUNs    []string             `json:"luns"`
	Cluster string               `json:"cluster"`
	URL     string               `json:"url,omitempty"`
	VC      string               `json:"vc"`
	Build   string               `json:"build,omitempty"`
	Down    string               `json:"down,omitempty"` // "maintenance", "disconnected" or "notResponding"; "" = in service
	HBAs    []expHBA             `json:"hbas,omitempty"`
	FCPaths []kuparashit.ITNexus `json:"fc_paths,omitempty"`
	MP      []expMP              `json:"multipath,omitempty"`
	NVMe    []expNVMe            `json:"nvme,omitempty"`
}

// expNVMe is one NVMe controller in kuparashit's nvme form (kuparashit/nvme.go).
type expNVMe struct {
	Adapter    string      `json:"adapter"`
	Transport  string      `json:"transport,omitempty"`
	SubNQN     string      `json:"subnqn"`
	Name       string      `json:"name,omitempty"`
	Number     int32       `json:"number"`
	Address    string      `json:"address,omitempty"`
	HostWWPN   string      `json:"host_wwpn,omitempty"`
	Namespaces []expNVMeNS `json:"namespaces"`
}

type expNVMeNS struct {
	Device string `json:"device"`
	NSID   int32  `json:"nsid"`
	ANA    string `json:"ana,omitempty"`
}

type expVM struct {
	Hostname   string   `json:"hostname"`
	Datastores []string `json:"datastores"`
	NAAs       []string `json:"naas"`
	URL        string   `json:"url,omitempty"`
	// VDisks: each virtual disk with its facts (kuparashit/vsphere.go).
	VDisks []kuparashit.VDisk `json:"vdisks,omitempty"`
}

type expDS struct {
	NAA     any    `json:"naa"`
	Cluster string `json:"cluster"`
	Size    int64  `json:"size"`
	URL     string `json:"url,omitempty"`
	// vSphere's own space and VMFS facts (kuparashit/vsphere.go).
	Free        *int64 `json:"free,omitempty"`
	Uncommitted *int64 `json:"uncommitted,omitempty"`
	VMFSVersion string `json:"vmfs_version,omitempty"`
	VMFSMajor   int32  `json:"vmfs_major,omitempty"`
	Unmap       string `json:"unmap_priority,omitempty"`
	UnmapGranKB int32  `json:"unmap_granularity_kb,omitempty"`
}

type expDoc struct {
	VC  string             `json:"vc"`
	ESX map[string]expHost `json:"esx"`
	VMs map[string]expVM   `json:"vms"`
	DS  map[string]expDS   `json:"ds"`
}

// sanDevice: a device a SAN path leads to (not a local mpx. disk).
func sanDevice(n string) bool {
	l := strings.ToLower(n)
	return strings.HasPrefix(l, "naa.") || strings.HasPrefix(l, "eui.") || strings.HasPrefix(l, "t10.") || strings.HasPrefix(l, "uuid.")
}

// Export writes inv as one kuparashit export of vCenter vc. base is the
// vCenter's address (for the vSphere Client links), uuid its instance UUID.
func Export(inv *Inventory, vc, base, uuid string) ([]byte, error) {
	doc := expDoc{VC: vc, ESX: map[string]expHost{}, VMs: map[string]expVM{}, DS: map[string]expDS{}}
	link := func(kind, id, page string) string {
		if base == "" || uuid == "" {
			return ""
		}
		return strings.TrimRight(base, "/") + "/ui/app/" + page + "/urn:vmomi:" + kind + ":" + id + ":" + url.PathEscape(uuid) + "/summary"
	}
	hostName := map[string]string{}
	lunByUUID := map[string]string{} // ScsiLun uuid -> device, any host
	for _, h := range inv.Hosts {
		if h.Name == "" {
			continue
		}
		hostName[h.MOID] = h.Name
		x := expHost{VC: vc, URL: link("HostSystem", h.MOID, "host;nav=h"), PWWNs: []string{}, LUNs: []string{}}
		if inv.Cluster[h.Parent] {
			x.Cluster = inv.Compute[h.Parent]
		}
		if h.Version != "" {
			x.Build = h.Version
			if h.Build != "" {
				x.Build += "-" + h.Build
			}
		}
		switch {
		case h.Conn == "disconnected" || h.Conn == "notResponding":
			x.Down = h.Conn
		case h.Maintenance:
			x.Down = "maintenance"
		}
		byKey := map[string]LUN{}
		for _, l := range h.LUNs {
			byKey[l.Key] = l
			if l.UUID != "" && sanDevice(l.Canonical) {
				lunByUUID[l.UUID] = l.Canonical
			}
			if sanDevice(l.Canonical) {
				x.LUNs = append(x.LUNs, l.Canonical)
			}
		}
		hbaOf := map[string]HBA{}
		for _, a := range h.HBAs {
			hbaOf[a.Key] = a
			x.PWWNs = append(x.PWWNs, a.PWWN)
			x.HBAs = append(x.HBAs, expHBA{WWPN: a.PWWN, Name: a.Device, Model: a.Model, Driver: a.Driver})
		}
		itIdx := map[[2]string]int{}
		for _, m := range h.MP {
			l, ok := byKey[m.LUNKey]
			if !ok || !sanDevice(l.Canonical) {
				continue
			}
			r := expMP{NAA: l.Canonical, PSP: m.Policy, SATP: m.SATP, QueueDepth: l.QueueDepth, Paths: len(m.Paths)}
			var its []kuparashit.ITPath
			for _, p := range m.Paths {
				switch p.State {
				case "active":
					r.Active++
				case "standby":
					r.Standby++
				default:
					r.Dead++
				}
				a, ok := hbaOf[p.Adapter]
				if !ok || p.TargetWWPN == "" {
					continue
				}
				k := [2]string{a.PWWN, p.TargetWWPN}
				i, ok := itIdx[k]
				if !ok {
					i = len(x.FCPaths)
					itIdx[k] = i
					x.FCPaths = append(x.FCPaths, kuparashit.ITNexus{HBA: a.Device, HBAWWPN: a.PWWN, TargetWWPN: p.TargetWWPN, TargetWWNN: p.TargetWWNN})
				}
				n := &x.FCPaths[i]
				if n.Target == nil && p.Target >= 0 {
					t := int(p.Target) // ESXi's T of this HBA-to-array-port pair (the same on every device)
					n.Target = &t
				}
				switch p.State {
				case "active":
					n.Active++
				case "standby":
					n.Standby++
				default:
					n.Dead++
				}
				its = append(its, kuparashit.ITPath{Index: i, State: p.State})
			}
			r.IT = kuparashit.EncodeIT(its)
			x.MP = append(x.MP, r)
		}
		x.NVMe = exportNVMe(h, byKey)
		for _, c := range x.NVMe { // a namespace scsiLun did not list is still a device the host sees
			for _, n := range c.Namespaces {
				if !contains(x.LUNs, n.Device) {
					x.LUNs = append(x.LUNs, n.Device)
				}
			}
		}
		sort.Strings(x.LUNs)
		doc.ESX[h.Name] = x
	}
	vmNames, dsName := inv.exportNames()
	dsIDs := make([]string, 0, len(inv.DS))
	for id := range inv.DS {
		dsIDs = append(dsIDs, id)
	}
	sort.Strings(dsIDs)
	for _, id := range dsIDs {
		d := inv.DS[id]
		if d.Name == "" {
			continue
		}
		name := dsName[d.MOID]
		x := expDS{Cluster: inv.Pods[d.Parent], Size: d.Capacity, URL: link("Datastore", d.MOID, "datastore;nav=s")}
		x.facts(d)
		switch {
		case len(d.Extents) == 1:
			x.NAA = d.Extents[0]
		case len(d.Extents) > 1:
			x.NAA = d.Extents
		case d.NAS != "":
			x.NAA = "nfs://" + d.NAS
		case d.URL != "":
			x.NAA = d.URL // ds:///vmfs/volumes/vsan:... : not a SAN device
		default:
			x.NAA = ""
		}
		doc.DS[name] = x
	}
	// vCenter allows one VM name in several folders: the export is keyed by
	// name, so a repeat would overwrite the other VM (and which one survived
	// depended on map order), losing its disks and RDMs. Visit in moid order;
	// a repeated name is kept as "name (moid)".
	vmIDs := make([]string, 0, len(inv.VMs))
	for id := range inv.VMs {
		vmIDs = append(vmIDs, id)
	}
	sort.Strings(vmIDs)
	for _, id := range vmIDs {
		v := inv.VMs[id]
		if v.Name == "" {
			continue
		}
		name := vmNames[v.MOID]
		x := expVM{Hostname: hostName[v.Host], Datastores: []string{}, NAAs: []string{}, URL: link("VirtualMachine", v.MOID, "vm;nav=v")}
		add := func(n string) {
			if n != "" && !contains(x.Datastores, n) {
				x.Datastores = append(x.Datastores, n)
			}
		}
		add(v.HomeDS)
		for _, d := range v.Disks {
			if d.RDM != "" || d.LunUUID != "" {
				dev := d.RDM
				if !sanDevice(dev) {
					dev = lunByUUID[d.LunUUID]
				}
				if dev != "" && !contains(x.NAAs, dev) {
					x.NAAs = append(x.NAAs, dev)
				}
			}
			add(dsName[d.Datastore])
			x.VDisks = append(x.VDisks, vdiskOf(d, dsName[d.Datastore], lunByUUID))
		}
		doc.VMs[name] = x
	}
	return json.Marshal(doc)
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// exportNVMe writes the host's NVMe-oF controllers. The vSphere API gives
// no ANA state and no target address on the controller: the address comes
// from the controller's name ("<nqn>#<vmhba>#<address>"), the state from
// the device's multipath paths through the controller's adapter (FC: the
// path to the controller's array port; TCP: the path whose name holds the
// address, else the one state all of the adapter's paths share). active is
// read as optimized, standby as non-optimized, dead or off as inaccessible
// (docs/nvme-paths.md: ESXi's HPP shows "active unoptimized" as active on
// some releases, so non-optimized may read as optimized).
func exportNVMe(h *Host, byKey map[string]LUN) []expNVMe {
	if len(h.NVMe) == 0 {
		return nil
	}
	wwpnOf := map[string]string{} // adapter key and device -> FC WWPN
	for _, a := range h.HBAs {
		wwpnOf[a.Key], wwpnOf[a.Device] = a.PWWN, a.PWWN
	}
	paths := map[string][]Path{} // device -> its paths
	for _, m := range h.MP {
		if l, ok := byKey[m.LUNKey]; ok {
			paths[l.Canonical] = m.Paths
		}
	}
	out := make([]expNVMe, 0, len(h.NVMe))
	for _, c := range h.NVMe {
		dev := c.Adapter
		if i := strings.LastIndexByte(dev, '-'); i >= 0 && strings.HasPrefix(dev, "key-") {
			dev = dev[i+1:]
		}
		x := expNVMe{Adapter: dev, Transport: kuparashit.NormTransport(c.Transport), SubNQN: c.SubNQN, Name: c.Name, Number: c.Number}
		if nqn, ad, addr, ok := kuparashit.SplitCtrlName(c.Name); ok {
			x.Address = addr
			if x.SubNQN == "" {
				x.SubNQN = nqn
			}
			if dev == "" {
				x.Adapter = ad
			}
		}
		if x.Transport == "fc" {
			x.HostWWPN = firstStr(wwpnOf[c.Adapter], wwpnOf[x.Adapter])
		}
		target := ""
		if x.Transport == "fc" {
			if i := strings.Index(strings.ToLower(x.Address), "pn-"); i >= 0 {
				target = kuparashit.NormWWPN(strings.TrimPrefix(strings.ToLower(x.Address[i+3:]), "0x"))
			} else if _, p, ok := strings.Cut(x.Address, ":"); ok {
				target = kuparashit.NormWWPN(strings.TrimPrefix(strings.ToLower(p), "0x"))
			}
		}
		for _, n := range c.NS {
			ns := expNVMeNS{Device: n.Name, NSID: n.ID}
			var all []string
			exact, found := "", false
			for _, p := range paths[n.Name] {
				if p.Adapter != c.Adapter && !strings.HasSuffix(p.Adapter, "-"+x.Adapter) {
					continue
				}
				all = append(all, p.State)
				if target != "" && p.TargetWWPN == target || x.Transport != "fc" && x.Address != "" && strings.Contains(p.Name, x.Address) {
					exact, found = p.State, true
					break
				}
			}
			switch {
			case found:
				ns.ANA = kuparashit.NormANA(exact)
			case len(all) > 0 && allSame(all):
				ns.ANA = kuparashit.NormANA(all[0])
			}
			x.Namespaces = append(x.Namespaces, ns)
		}
		out = append(out, x)
	}
	return out
}

func allSame(s []string) bool {
	for _, x := range s[1:] {
		if x != s[0] {
			return false
		}
	}
	return true
}

func firstStr(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// exportNames are the names the export (so the topology) gives each VM and
// datastore, by moid: the vCenter name, or "name (moid)" for the later of
// two with one name (visited in moid order). Metric labels must use the
// same names, or a renamed VM's numbers land on its namesake.
func (inv *Inventory) exportNames() (vm, ds map[string]string) {
	vm, ds = map[string]string{}, map[string]string{}
	pick := func(ids []string, name func(string) (string, string), out map[string]string) {
		sort.Strings(ids)
		seen := map[string]bool{}
		for _, id := range ids {
			n, moid := name(id)
			if n == "" {
				continue
			}
			if seen[n] {
				n += " (" + moid + ")"
			}
			seen[n] = true
			out[moid] = n
		}
	}
	ids := make([]string, 0, len(inv.DS))
	for id := range inv.DS {
		ids = append(ids, id)
	}
	pick(ids, func(id string) (string, string) { d := inv.DS[id]; return d.Name, d.MOID }, ds)
	ids = make([]string, 0, len(inv.VMs))
	for id := range inv.VMs {
		ids = append(ids, id)
	}
	pick(ids, func(id string) (string, string) { v := inv.VMs[id]; return v.Name, v.MOID }, vm)
	return vm, ds
}

// pick is the export name of a moid, else the plain name.
func pick(m map[string]string, moid, name string) string {
	if n := m[moid]; n != "" && moid != "" {
		return n
	}
	return name
}

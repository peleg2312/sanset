package vcenter

import (
	"context"
	"encoding/xml"
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Property paths read per object type (docs/vendor/vcenter.md). Every
// inventory read asks the light ones; the storage detail of a host (its
// HBAs, LUN details and multipathing policies: the big answer) is read only
// when its LUNs or HBAs changed, or once a day.
var (
	hostPaths = []string{"name", "parent", "runtime.connectionState", "runtime.inMaintenanceMode",
		"summary.config.product.version", "summary.config.product.build", "config.multipathState"}
	hostDetailPaths = []string{"config.storageDevice.hostBusAdapter", "config.storageDevice.scsiLun", "config.storageDevice.multipathInfo"}
	vmPaths         = []string{"name", "runtime.host", "runtime.powerState", "config.template", "config.hardware.numCPU",
		"config.hardware.device", "summary.config.vmPathName", "datastore"}
	dsPaths   = []string{"name", "parent", "summary.type", "summary.capacity", "summary.url", "info"}
	namePaths = []string{"name"}
)

// DetailEvery is how often a host's storage detail is read even when nothing changed.
const DetailEvery = 24 * time.Hour

// hostPage: hosts per property page (their multipath state is the biggest
// per-object answer); detailPage: hosts per storage detail page.
const (
	hostPage   = 25
	detailPage = 5
)

// Path is one path of a LUN on a host.
type Path struct {
	HBA    string `json:"hba,omitempty"`    // host HBA WWPN (aa:bb:..), "" when not FC
	Target string `json:"target,omitempty"` // array port WWPN
	State  string `json:"state"`            // active, standby, disabled, dead, unknown
}

// LUNDetail is what the daily storage detail says about one LUN on one host.
type LUNDetail struct {
	PSP, SATP  string
	QueueDepth int
	UUID       string
}

// HBA is one FC host bus adapter.
type HBA struct {
	Device, WWPN, WWNN, Model, Driver, Status string
}

// Host is one ESXi host.
type Host struct {
	Ref, Name, Parent, State string
	Maintenance              bool
	Version, Build           string
	HBAs                     []HBA
	Paths                    map[string][]*Path // naa -> paths (shared, never changed in place)
	LUNs                     map[string]LUNDetail
	DetailAt                 time.Time
	detailKey                string // naa and HBA set the detail was read for
}

// Disk is one virtual disk.
type Disk struct {
	Key, Label string
	DS         string // datastore ref
	RDM        string // naa of a raw device mapping
	Bytes      int64
}

// VM is one virtual machine.
type VM struct {
	Ref, Name, Host, Power string
	Template               bool
	CPUs                   int
	Home                   string   // home datastore name ([ds] path)
	DS                     []string // datastore refs
	Disks                  []Disk
}

// Datastore is one datastore.
type Datastore struct {
	Ref, Name, Parent, Type string
	Capacity, Free          int64
	Extents                 []string // naa ids, head first
	URL                     string   // nfs://host/path for NAS
}

// Inventory is one vCenter read.
type Inventory struct {
	VC       string
	About    About
	Read     time.Time
	Hosts    []*Host
	VMs      []*VM
	DS       []*Datastore
	Names    map[string]string // cluster, compute resource and storage pod ref -> name
	Clusters map[string]bool   // refs of ClusterComputeResource (not standalone)
	DupVMs   int               // VMs left out of the export: same name as another
	Detailed int               // hosts whose storage detail was read this time
	// DetailPending: hosts whose storage detail is still to read (the time
	// box ran out); later cycles read them a few at a time.
	DetailPending int
	Problems      []string
	hostByRef     map[string]*Host
	dsByRef       map[string]*Datastore
}

// HostOf is a host by its ref, nil when unknown.
func (inv *Inventory) HostOf(ref string) *Host { return inv.hostByRef[ref] }

// DSOf is a datastore by its ref, nil when unknown.
func (inv *Inventory) DSOf(ref string) *Datastore { return inv.dsByRef[ref] }

func (inv *Inventory) index() {
	inv.hostByRef = make(map[string]*Host, len(inv.Hosts))
	for _, h := range inv.Hosts {
		inv.hostByRef[h.Ref] = h
	}
	inv.dsByRef = make(map[string]*Datastore, len(inv.DS))
	for _, d := range inv.DS {
		inv.dsByRef[d.Ref] = d
	}
}

// ReadInventory reads the vCenter's hosts, VMs, datastores and the names
// of clusters and datastore clusters. prev (may be nil) carries each host's
// storage detail: it is read again only for hosts whose LUNs or HBAs
// changed, or after DetailEvery.
// vmPage: VMs per property page (config.hardware.device is a few KB a VM).
const vmPage = 200

// detailGate: host storage detail reads at once in this process, across
// every vCenter source: theirs are the big answers (~350 KB a host).
var detailGate = make(chan struct{}, 4)

// gate waits for a detail slot until the time given (zero: ctx only); ok
// false when none came free.
func gate(ctx context.Context, until time.Time) (release func(), ok bool) {
	var wait <-chan time.Time
	if !until.IsZero() {
		t := time.NewTimer(max(time.Until(until), 0))
		defer t.Stop()
		wait = t.C
	}
	select {
	case detailGate <- struct{}{}:
		return func() { <-detailGate }, true
	case <-ctx.Done():
	case <-wait:
	}
	return func() {}, false
}

// ReadInventory reads hosts, datastores and VMs, then the storage detail of
// the hosts that need it until detailUntil (zero: no limit); the rest is
// left in DetailPending for ReadDetail.
func (c *Client) ReadInventory(ctx context.Context, vc string, pageSize int, prev *Inventory, now, detailUntil time.Time) (*Inventory, error) {
	sc, err := c.Content(ctx)
	if err != nil {
		return nil, err
	}
	inv := &Inventory{VC: vc, About: sc.About, Read: now, Names: map[string]string{}, Clusters: map[string]bool{}}
	for _, t := range []string{"ClusterComputeResource", "ComputeResource", "StoragePod"} {
		err := c.Retrieve(ctx, t, namePaths, pageSize, func(objs []Object) error {
			for i := range objs {
				inv.Names[objs[i].Obj.Value] = objs[i].Str("name")
				if t == "ClusterComputeResource" {
					inv.Clusters[objs[i].Obj.Value] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("%s names: %w", t, err)
		}
	}
	in := newInterner()
	err = c.Retrieve(ctx, "HostSystem", hostPaths, min(pageSize, hostPage), func(objs []Object) error {
		for i := range objs {
			inv.Hosts = append(inv.Hosts, parseHost(&objs[i], in))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hosts: %w", err)
	}
	err = c.Retrieve(ctx, "Datastore", dsPaths, pageSize, func(objs []Object) error {
		for i := range objs {
			inv.DS = append(inv.DS, parseDS(&objs[i]))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("datastores: %w", err)
	}
	err = c.Retrieve(ctx, "VirtualMachine", vmPaths, min(pageSize, vmPage), func(objs []Object) error {
		for i := range objs {
			inv.VMs = append(inv.VMs, parseVM(&objs[i]))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("VMs: %w", err)
	}
	sort.Slice(inv.Hosts, func(i, j int) bool { return inv.Hosts[i].Name < inv.Hosts[j].Name })
	sort.Slice(inv.VMs, func(i, j int) bool { return inv.VMs[i].Name < inv.VMs[j].Name })
	sort.Slice(inv.DS, func(i, j int) bool { return inv.DS[i].Name < inv.DS[j].Name })
	inv.index()
	if err := c.readDetail(ctx, inv, prev, now, detailUntil); err != nil {
		inv.Problems = append(inv.Problems, "host storage detail (HBAs, LUN policies) not read: "+err.Error()+"; the last read is kept")
	}
	inv.resolveRDMs()
	return inv, nil
}

// detailKey is the set of a host's devices and HBA WWPNs (from its path
// names): a change asks for its storage detail again.
func (h *Host) pathKey() string {
	naas := make([]string, 0, len(h.Paths))
	hbas := map[string]bool{}
	for n, ps := range h.Paths {
		naas = append(naas, n)
		for _, p := range ps {
			hbas[p.HBA] = true
		}
	}
	sort.Strings(naas)
	for w := range hbas {
		naas = append(naas, "hba:"+w)
	}
	sort.Strings(naas)
	return strings.Join(naas, ",")
}

// ReadDetail reads the storage detail of the hosts still pending in inv,
// until the time given; inv is changed in place.
func (c *Client) ReadDetail(ctx context.Context, inv *Inventory, now, until time.Time) error {
	if inv.DetailPending == 0 {
		return nil
	}
	inv.Detailed = 0
	return c.readDetail(ctx, inv, inv, now, until)
}

func (c *Client) readDetail(ctx context.Context, inv *Inventory, prev *Inventory, now, until time.Time) error {
	inv.DetailPending = 0
	var need []Object
	for _, h := range inv.Hosts {
		key := h.pathKey()
		var old *Host
		if prev != nil {
			old = prev.HostOf(h.Ref)
		}
		if old != nil && !old.DetailAt.IsZero() && old.detailKey == key && now.Sub(old.DetailAt) < DetailEvery {
			h.HBAs, h.LUNs, h.DetailAt, h.detailKey = old.HBAs, old.LUNs, old.DetailAt, old.detailKey
			continue
		}
		if h.State != "" && h.State != "connected" {
			if old != nil { // a disconnected host answers nothing: keep its last
				h.HBAs, h.LUNs, h.DetailAt, h.detailKey = old.HBAs, old.LUNs, old.DetailAt, old.detailKey
			}
			continue
		}
		need = append(need, Object{Obj: Ref{Type: "HostSystem", Value: h.Ref}})
		h.detailKey = key
	}
	release, ok := func() {}, true
	if len(need) > 0 {
		release, ok = gate(ctx, until)
	}
	defer release()
	for i := 0; i < len(need); i += detailPage {
		if !ok || (!until.IsZero() && time.Now().After(until)) {
			// Out of time: the rest keep their last detail (if any) and
			// are read by later cycles.
			for _, o := range need[i:] {
				h := inv.HostOf(o.Obj.Value)
				h.detailKey = ""
				if prev != nil && prev != inv {
					if old := prev.HostOf(h.Ref); old != nil {
						h.HBAs, h.LUNs, h.DetailAt = old.HBAs, old.LUNs, old.DetailAt
					}
				}
			}
			inv.DetailPending = len(need) - i
			return nil
		}
		objs, err := c.RetrieveObjects(ctx, need[i:min(len(need), i+detailPage)], hostDetailPaths)
		if err != nil {
			// keep the last detail for the hosts not read
			for _, o := range need[i:] {
				h := inv.HostOf(o.Obj.Value)
				h.detailKey = "" // read again by a later cycle
				if prev != nil && prev != inv {
					if old := prev.HostOf(h.Ref); old != nil {
						h.HBAs, h.LUNs, h.DetailAt = old.HBAs, old.LUNs, old.DetailAt
					}
				}
			}
			inv.DetailPending = len(need) - i
			return err
		}
		for j := range objs {
			if h := inv.HostOf(objs[j].Obj.Value); h != nil {
				parseDetail(h, &objs[j])
				h.DetailAt = now
				inv.Detailed++
			}
		}
	}
	return nil
}

// RetrieveObjects reads properties of the given objects (no view).
func (c *Client) RetrieveObjects(ctx context.Context, objs []Object, paths []string) ([]Object, error) {
	if len(objs) == 0 {
		return nil, nil
	}
	var out []Object
	err := c.authed(ctx, func() error {
		out = out[:0]
		c.mu.Lock()
		sc := c.sc
		c.mu.Unlock()
		var b strings.Builder
		b.WriteString(sc.PropertyCollector.xml("_this"))
		b.WriteString("<specSet><propSet><type>" + objs[0].Obj.Type + "</type><all>false</all>")
		for _, p := range paths {
			b.WriteString("<pathSet>" + p + "</pathSet>")
		}
		b.WriteString("</propSet>")
		for _, o := range objs {
			b.WriteString("<objectSet>" + o.Obj.xml("obj") + "<skip>false</skip></objectSet>")
		}
		b.WriteString("</specSet><options></options>")
		var r retrieveResult
		if err := c.call(ctx, "RetrievePropertiesEx", b.String(), &r); err != nil {
			return err
		}
		out = append(out, r.R.Objects...)
		for r.R.Token != "" {
			tok := r.R.Token
			r = retrieveResult{}
			if err := c.call(ctx, "ContinueRetrievePropertiesEx", sc.PropertyCollector.xml("_this")+"<token>"+html.EscapeString(tok)+"</token>", &r); err != nil {
				return err
			}
			out = append(out, r.R.Objects...)
		}
		return nil
	})
	return out, err
}

func unmarshalVal(v []byte, out any) error {
	return xml.Unmarshal(append(append([]byte("<v>"), v...), "</v>"...), out)
}

// interner keeps one copy of each repeated string and path end: a vCenter
// has ~270k paths over a few hundred HBA, target and state combinations.
type interner struct {
	str   map[string]string
	paths map[Path]*Path
}

func newInterner() *interner {
	return &interner{str: map[string]string{}, paths: map[Path]*Path{}}
}

func (in *interner) s(v string) string {
	if v == "" || in == nil {
		return v
	}
	if x, ok := in.str[v]; ok {
		return x
	}
	v = strings.Clone(v)
	in.str[v] = v
	return v
}

func (in *interner) path(hba, target, state string) *Path {
	k := Path{HBA: hba, Target: target, State: state}
	if in == nil {
		return &k
	}
	if p, ok := in.paths[k]; ok {
		return p
	}
	p := &Path{HBA: in.s(hba), Target: in.s(target), State: in.s(state)}
	in.paths[*p] = p
	return p
}

func parseHost(o *Object, in *interner) *Host {
	h := &Host{Ref: o.Obj.Value, Name: o.Str("name"), State: o.Str("runtime.connectionState"),
		Maintenance: o.Str("runtime.inMaintenanceMode") == "true",
		Version:     o.Str("summary.config.product.version"), Build: o.Str("summary.config.product.build"),
		Paths: map[string][]*Path{}}
	h.Parent = o.RefOf("parent").Value
	var ms struct {
		Path []struct {
			Name  string `xml:"name"`
			State string `xml:"pathState"`
		} `xml:"path"`
	}
	if v := o.Get("config.multipathState"); v != nil && unmarshalVal(v, &ms) == nil {
		for _, x := range ms.Path {
			naa, hba, tgt := ParsePathName(x.Name)
			if naa == "" {
				continue
			}
			// A host has ~1,400 paths over a few HBAs, targets and states:
			// one copy of each string (14 vCenters hold ~3.8M paths).
			naa = in.s(naa)
			h.Paths[naa] = append(h.Paths[naa], in.path(hba, tgt, strings.ToLower(x.State)))
		}
	}
	return h
}

// ParsePathName reads a runtime path name: for FC
// "fc.<hba wwnn>:<hba wwpn>-fc.<target wwnn>:<target wwpn>-naa.<id>"; for
// other transports the device is still the part after the last "-".
func ParsePathName(name string) (naa, hba, target string) {
	name = strings.TrimSpace(name)
	i := -1
	for _, p := range []string{"-naa.", "-eui.", "-t10.", "-nvme."} {
		if j := strings.LastIndex(strings.ToLower(name), p); j > i {
			i = j
		}
	}
	dev := name
	if i >= 0 {
		dev = name[i+1:]
		name = name[:i]
	} else if j := strings.LastIndex(name, "-"); j >= 0 {
		dev, name = name[j+1:], name[:j]
	}
	if d := strings.ToLower(dev); !strings.HasPrefix(d, "naa.") && !strings.HasPrefix(d, "eui.") && !strings.HasPrefix(d, "t10.") && !strings.HasPrefix(d, "nvme.") {
		return "", "", ""
	}
	naa = kuparashit.NormNAA(dev)
	if !strings.HasPrefix(naa, "naa.") && !strings.HasPrefix(naa, "eui.") && !strings.HasPrefix(naa, "t10.") {
		return "", "", ""
	}
	l := strings.ToLower(name)
	if strings.HasPrefix(l, "fc.") {
		parts := strings.SplitN(name, "-fc.", 2)
		hba = fcPort(strings.TrimPrefix(parts[0], "fc."))
		if len(parts) == 2 {
			target = fcPort(parts[1])
		}
	}
	return naa, hba, target
}

// fcPort is the port WWPN of "<wwnn>:<wwpn>", as aa:bb:...
func fcPort(s string) string {
	_, p, ok := strings.Cut(s, ":")
	if !ok {
		p = s
	}
	return kuparashit.NormWWPN(p)
}

// WWN writes a vSphere long WWN (decimal, maybe negative) as aa:bb:...
func WWN(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var u uint64
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		u = uint64(n)
	} else if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		u = n
	} else {
		return kuparashit.NormWWPN(s)
	}
	if u == 0 {
		return ""
	}
	h := fmt.Sprintf("%016x", u)
	var b strings.Builder
	for i := 0; i < 16; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

type xsiTyped struct {
	Type string `xml:"type,attr"`
}

func parseDetail(h *Host, o *Object) {
	var hbas struct {
		A []struct {
			xsiTyped
			Device string `xml:"device"`
			Model  string `xml:"model"`
			Driver string `xml:"driver"`
			Status string `xml:"status"`
			WWPN   string `xml:"portWorldWideName"`
			WWNN   string `xml:"nodeWorldWideName"`
		} `xml:"HostHostBusAdapter"`
	}
	h.HBAs = nil
	if v := o.Get("config.storageDevice.hostBusAdapter"); v != nil && unmarshalVal(v, &hbas) == nil {
		for _, a := range hbas.A {
			if a.WWPN == "" { // not FC (local controller, iSCSI)
				continue
			}
			h.HBAs = append(h.HBAs, HBA{Device: a.Device, WWPN: WWN(a.WWPN), WWNN: WWN(a.WWNN), Model: strings.TrimSpace(a.Model), Driver: a.Driver, Status: a.Status})
		}
	}
	var luns struct {
		L []struct {
			Key        string `xml:"key"`
			Canonical  string `xml:"canonicalName"`
			UUID       string `xml:"uuid"`
			QueueDepth int    `xml:"queueDepth"`
		} `xml:"ScsiLun"`
	}
	byKey := map[string]string{}
	h.LUNs = map[string]LUNDetail{}
	if v := o.Get("config.storageDevice.scsiLun"); v != nil && unmarshalVal(v, &luns) == nil {
		for _, l := range luns.L {
			n := kuparashit.NormNAA(l.Canonical)
			if n == "" {
				continue
			}
			byKey[l.Key] = n
			h.LUNs[n] = LUNDetail{QueueDepth: l.QueueDepth, UUID: strings.ToLower(l.UUID)}
		}
	}
	var mp struct {
		L []struct {
			ID     string `xml:"id"`
			Lun    string `xml:"lun"`
			Policy struct {
				P string `xml:"policy"`
			} `xml:"policy"`
			SATP struct {
				P string `xml:"policy"`
			} `xml:"storageArrayTypePolicy"`
		} `xml:"lun"`
	}
	if v := o.Get("config.storageDevice.multipathInfo"); v != nil && unmarshalVal(v, &mp) == nil {
		for _, l := range mp.L {
			n := byKey[l.Lun]
			if n == "" {
				continue
			}
			d := h.LUNs[n]
			d.PSP, d.SATP = l.Policy.P, l.SATP.P
			h.LUNs[n] = d
		}
	}
}

func parseDS(o *Object) *Datastore {
	d := &Datastore{Ref: o.Obj.Value, Name: o.Str("name"), Type: strings.ToUpper(o.Str("summary.type")), URL: o.Str("summary.url")}
	d.Capacity, _ = strconv.ParseInt(o.Str("summary.capacity"), 10, 64)
	if p := o.RefOf("parent"); p.Type == "StoragePod" {
		d.Parent = p.Value
	}
	var info struct {
		Vmfs struct {
			Extent []struct {
				Disk string `xml:"diskName"`
			} `xml:"extent"`
		} `xml:"vmfs"`
		Nas struct {
			Host string `xml:"remoteHost"`
			Path string `xml:"remotePath"`
		} `xml:"nas"`
		FreeSpace int64 `xml:"freeSpace"`
	}
	if v := o.Get("info"); v != nil && unmarshalVal(v, &info) == nil {
		for _, e := range info.Vmfs.Extent {
			if n := kuparashit.NormNAA(e.Disk); n != "" {
				d.Extents = append(d.Extents, n)
			}
		}
		if info.Nas.Host != "" {
			d.URL = "nfs://" + info.Nas.Host + info.Nas.Path
		}
		d.Free = info.FreeSpace
	}
	return d
}

func parseVM(o *Object) *VM {
	v := &VM{Ref: o.Obj.Value, Name: o.Str("name"), Host: o.Str("runtime.host"), Power: o.Str("runtime.powerState"),
		Template: o.Str("config.template") == "true"}
	v.CPUs, _ = strconv.Atoi(o.Str("config.hardware.numCPU"))
	if p := o.Str("summary.config.vmPathName"); strings.HasPrefix(p, "[") {
		if i := strings.Index(p, "]"); i > 0 {
			v.Home = p[1:i]
		}
	}
	var ds struct {
		R []string `xml:"ManagedObjectReference"`
	}
	if unmarshalVal(o.Get("datastore"), &ds) == nil {
		for _, r := range ds.R {
			v.DS = append(v.DS, strings.TrimSpace(r))
		}
	}
	var devs struct {
		D []struct {
			xsiTyped
			Key  string `xml:"key"`
			Info struct {
				Label string `xml:"label"`
			} `xml:"deviceInfo"`
			Capacity int64 `xml:"capacityInBytes"`
			Backing  struct {
				xsiTyped
				FileName   string `xml:"fileName"`
				Datastore  string `xml:"datastore"`
				LunUUID    string `xml:"lunUuid"`
				DeviceName string `xml:"deviceName"`
			} `xml:"backing"`
		} `xml:"VirtualDevice"`
	}
	if raw := o.Get("config.hardware.device"); raw != nil && unmarshalVal(raw, &devs) == nil {
		for _, d := range devs.D {
			if !strings.HasSuffix(d.Type, "VirtualDisk") {
				continue
			}
			k := Disk{Key: d.Key, Label: d.Info.Label, DS: strings.TrimSpace(d.Backing.Datastore), Bytes: d.Capacity}
			if strings.Contains(d.Backing.Type, "RawDiskMapping") {
				k.RDM = rdmNAA(d.Backing.DeviceName, d.Backing.LunUUID)
			}
			v.Disks = append(v.Disks, k)
		}
	}
	return v
}

// rdmNAA reads an RDM's device: its deviceName (/vmfs/devices/disks/naa.X
// or vml.X) or its lunUuid (the vml id without "vml.").
func rdmNAA(dev, uuid string) string {
	for _, s := range []string{dev, "vml." + strings.TrimSpace(uuid)} {
		if i := strings.LastIndex(s, "/"); i >= 0 {
			s = s[i+1:]
		}
		if n := kuparashit.NormNAA(s); strings.HasPrefix(n, "naa.") || strings.HasPrefix(n, "eui.") || strings.HasPrefix(n, "t10.") {
			return n
		}
	}
	if u := strings.ToLower(strings.TrimSpace(uuid)); u != "" {
		return "uuid:" + u // resolved by the hosts' LUN uuids (resolveRDMs)
	}
	return ""
}

// resolveRDMs maps RDMs known only by lunUuid to the device the hosts list
// with that uuid.
func (inv *Inventory) resolveRDMs() {
	byUUID := map[string]string{}
	for _, h := range inv.Hosts {
		for n, d := range h.LUNs {
			if d.UUID != "" {
				byUUID[d.UUID] = n
			}
		}
	}
	for _, v := range inv.VMs {
		for i, d := range v.Disks {
			if u, ok := strings.CutPrefix(d.RDM, "uuid:"); ok {
				v.Disks[i].RDM = byUUID[u]
			}
		}
	}
}

// LUNsOf is every device a host sees (paths, else its LUN details).
func (h *Host) LUNsOf() []string {
	seen := map[string]bool{}
	for n := range h.Paths {
		seen[n] = true
	}
	for n := range h.LUNs {
		if strings.HasPrefix(n, "naa.") || strings.HasPrefix(n, "eui.") {
			seen[n] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

package kuparashit

// Real ESXi paths and exports written by a direct vCenter source
// (internal/sources/vcenter, docs/vcenter.md).
//
// A vCenter source writes one export per vCenter in the same format into
// <kuparashit dir>/vcenter/, with two optional additions kuparashit itself
// does not send:
//
//	"fc_paths": [{"hba": "vmhba2", "hba_wwpn": "..", "target_wwpn": "..", "target_wwnn": "..",
//	              "target": 1, "active": 120, "standby": 0, "dead": 0}, ...]
//	"multipath": [{"naa": "naa.6000..", "psp": "VMW_PSP_RR", ..., "it": "0A1A2A3A"}, ...]
//
// fc_paths are the host's initiator-target pairs (HBA port to array port),
// each with how many LUN paths through it are in each state; "it" lists a
// device's paths as indexes into fc_paths with a state letter (A active, S
// standby, D dead, O off). So the VM path view can show the array ports a
// host really uses for a LUN, and their state, at a few bytes per LUN.
//
// When kuparashit also exports the same vCenter, the two are read as one
// (MergeDirect): kuparashit's hosts, VMs and datastores stay as they are and
// the direct export only fills what kuparashit lacks (HBA WWPNs, multipath
// records, real paths, every datastore and RDM of a VM it names). Hosts and
// VMs only the direct export has are added too, so a host kuparashit has not
// caught up with is not missing; names are matched in any case and by the
// first DNS label, so nothing is counted twice.

import (
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// DirectDir is the sub-folder of the kuparashit folder where direct vCenter
// sources write their exports. kuparashit's own sync never looks into it.
const DirectDir = "vcenter"

// ITNexus is one host FC path pair: an HBA port and an array port, with the
// number of device paths through it in each state.
type ITNexus struct {
	HBA        string `json:"hba,omitempty"` // vmhba2
	HBAWWPN    string `json:"hba_wwpn"`
	TargetWWPN string `json:"target_wwpn"`
	TargetWWNN string `json:"target_wwnn,omitempty"`
	// Target is ESXi's target number T of this pair on its HBA (the T of
	// vmhba2:C0:T1:L5), nil when the export does not say.
	Target  *int `json:"target,omitempty"`
	Active  int  `json:"active"`
	Standby int  `json:"standby"`
	Dead    int  `json:"dead"`
}

// ITPath is one device path: an index into Host.ITs and its state.
type ITPath struct {
	Index int
	State string // active, standby, dead, off
}

var stateLetter = map[string]byte{"active": 'A', "standby": 'S', "dead": 'D', "off": 'O'}
var letterState = map[byte]string{'A': "active", 'S': "standby", 'D': "dead", 'O': "off"}

// EncodeIT writes a device's paths as the "it" string ("0A1A2S").
func EncodeIT(paths []ITPath) string {
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(strconv.Itoa(p.Index))
		c, ok := stateLetter[p.State]
		if !ok {
			c = 'O'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// DecodeIT reads an "it" string; entries it cannot read are skipped.
func DecodeIT(s string) []ITPath {
	var out []ITPath
	n, digits := 0, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			n, digits = n*10+int(c-'0'), true
		default:
			if st, ok := letterState[c]; ok && digits {
				out = append(out, ITPath{Index: n, State: st})
			}
			n, digits = 0, false
		}
	}
	return out
}

var (
	itTab = []string{""}
	itIdx = map[string]uint32{"": 0}
)

// WithIT returns p with its "it" paths set (interned; most hosts share a few).
func (p PathInfo) WithIT(s string) PathInfo {
	s = strings.TrimSpace(s)
	if s == "" {
		return p
	}
	internMu.Lock()
	i, ok := itIdx[s]
	if !ok {
		i = uint32(len(itTab))
		itTab = append(itTab, s)
		itIdx[s] = i
	}
	internMu.Unlock()
	p.it = i
	return p
}

// IT is the device's "it" string, "" when not given.
func (p PathInfo) IT() string {
	internMu.Lock()
	defer internMu.Unlock()
	if int(p.it) < len(itTab) {
		return itTab[p.it]
	}
	return ""
}

func parseITs(b json.RawMessage) []ITNexus {
	var raw []map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	out := make([]ITNexus, 0, len(raw))
	for _, m := range raw {
		f := make(map[string]json.RawMessage, len(m))
		for k, v := range m {
			f[normKey(k)] = v
		}
		it := ITNexus{HBA: strOf(f["hba"]), HBAWWPN: NormWWPN(strOf(f["hbawwpn"])), TargetWWPN: NormWWPN(strOf(f["targetwwpn"])),
			TargetWWNN: NormWWPN(strOf(f["targetwwnn"]))}
		it.Active, it.Standby, it.Dead = max(firstInt(f, []string{"active"}), 0), max(firstInt(f, []string{"standby"}), 0), max(firstInt(f, []string{"dead"}), 0)
		if t := firstInt(f, []string{"target", "targetnumber", "targetno", "t"}); t >= 0 {
			it.Target = &t // kuparashit's own export may carry it too, under any of these keys
		}
		out = append(out, it) // kept even when unreadable: the indexes stay aligned
	}
	return out
}

// IsDirect says whether an export file was written by a direct vCenter
// source (it lies in DirectDir).
func IsDirect(file string) bool {
	return filepath.Base(filepath.Dir(file)) == DirectDir
}

// MergeDirect reads each direct vCenter export together with kuparashit's
// export of the same vCenter (see the package comment of this file). A
// direct export with no kuparashit counterpart stands as it is. The inputs
// are not changed.
func MergeDirect(exports []*Export) []*Export {
	kup := map[string]int{}
	short := map[string]int{} // first DNS label -> index, -1 when two vCenters share it
	var direct []*Export
	out := make([]*Export, 0, len(exports))
	for _, e := range exports {
		if IsDirect(e.File) {
			direct = append(direct, e)
			continue
		}
		if !e.Unread {
			kup[strings.ToLower(e.VC)] = len(out)
			if sh := vcLabel(e.VC); sh != "" {
				if _, dup := short[sh]; dup {
					short[sh] = -1
				} else {
					short[sh] = len(out)
				}
			}
		}
		out = append(out, e)
	}
	dshort := map[string]int{} // first label -> number of direct vCenters
	for _, d := range direct {
		dshort[vcLabel(d.VC)]++
	}
	for _, d := range direct {
		i, ok := kup[strings.ToLower(d.VC)]
		if !ok && dshort[vcLabel(d.VC)] == 1 {
			// "vc01" and "vc01.corp.local" name one vCenter (not for IPs, and
			// not when two kuparashit vCenters share the short name).
			if sh := vcLabel(d.VC); sh != "" {
				// one side must be the bare label: vc01.siteA and vc01.siteB are two vCenters
				if j, found := short[sh]; found && j >= 0 && (!strings.Contains(strings.TrimSpace(d.VC), ".") || !strings.Contains(strings.TrimSpace(out[j].VC), ".")) {
					i, ok = j, true
				}
			}
		}
		if !ok {
			out = append(out, d)
			continue
		}
		if d.Unread {
			continue // kuparashit has the vCenter: nothing lost
		}
		out[i] = supplement(out[i], d)
	}
	return out
}

// vcLabel is the first DNS label of a vCenter name, "" for an IP address.
func vcLabel(vc string) string {
	f := strings.ToLower(strings.TrimSpace(vc))
	if net.ParseIP(f) != nil {
		return ""
	}
	sh, _, _ := strings.Cut(f, ".")
	return sh
}

// supplement is k with what d adds.
func supplement(k, d *Export) *Export {
	m := k.clone()
	m.Hash = k.Hash + "+" + d.Hash
	hostOf := nameIndex(m.ESX, true)
	for name, dh := range d.ESX {
		kn, ok := hostOf.find(name)
		if !ok {
			m.ESX[name] = dh
			continue
		}
		m.ESX[kn] = mergeHost(m.ESX[kn], dh)
	}
	dsOf := nameIndex(m.DS, false)
	dsName := func(n string) string {
		if k, ok := dsOf.find(n); ok {
			return k
		}
		return n
	}
	for name, dd := range d.DS {
		if _, ok := dsOf.find(name); !ok {
			m.DS[name] = dd
		}
	}
	vmOf := nameIndex(m.VMs, false)
	for name, dv := range d.VMs {
		kn, ok := vmOf.find(name)
		if !ok {
			if h, ok := hostOf.find(dv.Hostname); ok {
				dv.Hostname = h
			}
			if dv.Datastore != "" {
				dv.Datastore = dsName(dv.Datastore)
			}
			if len(dv.Datastores) > 0 {
				dv.Datastores = slices.Clone(dv.Datastores)
				for i, n := range dv.Datastores {
					dv.Datastores[i] = dsName(n)
				}
			}
			m.VMs[name] = dv
			continue
		}
		v := m.VMs[kn]
		all := slices.Clone(v.AllDatastores())
		for _, n := range dv.AllDatastores() {
			if n = dsName(n); !slices.Contains(all, n) {
				all = append(all, n)
			}
		}
		if len(all) > 1 {
			v.Datastores = all
			if v.Datastore == "" {
				v.Datastore = all[0]
			}
		}
		naas := slices.Clone([]string(v.NAAs))
		for _, n := range dv.NAAs {
			if !slices.Contains(naas, n) {
				naas = append(naas, n)
			}
		}
		v.NAAs = naas
		if v.Hostname == "" {
			v.Hostname = dv.Hostname
		}
		m.VMs[kn] = v
	}
	return m
}

// mergeHost fills k's gaps from d (the direct vCenter read of the same host).
func mergeHost(k, d Host) Host {
	if len(k.PWWNs) == 0 {
		k.PWWNs = d.PWWNs
	}
	if k.Cluster == "" {
		k.Cluster = d.Cluster
	}
	if k.Build == "" {
		k.Build = d.Build
	}
	if k.URL == "" {
		k.URL = d.URL
	}
	if len(k.HBAs) == 0 {
		k.HBAs = d.HBAs
	}
	k.ITs = d.ITs
	if len(k.NVMe) == 0 {
		k.NVMe = d.NVMe
	}
	byNAA := make(map[string]PathInfo, len(d.LUNs))
	for i, n := range d.LUNs {
		if p := d.PathOf(i); p.Known() {
			byNAA[n] = p
		}
	}
	luns := slices.Clone([]string(k.LUNs))
	seen := make(map[string]bool, len(luns))
	for _, n := range luns {
		seen[n] = true
	}
	for _, n := range d.LUNs {
		if !seen[n] {
			seen[n] = true
			luns = append(luns, n)
		}
	}
	mp := make([]PathInfo, len(luns))
	any := false
	for i, n := range luns {
		kp := PathInfo{}
		if i < len(k.LUNs) {
			kp = k.PathOf(i)
		}
		mp[i] = mergePath(kp, byNAA[n])
		any = any || mp[i].Known()
	}
	k.LUNs = luns
	if any {
		k.MP = mp
	} else {
		k.MP = nil
	}
	return k
}

// mergePath is the direct record d (live from vCenter) with the fields it
// lacks taken from kuparashit's k (vCenter has no round robin IOPS limit).
func mergePath(k, d PathInfo) PathInfo {
	switch {
	case !d.Known():
		return k
	case !k.Known():
		return d
	}
	if d.psp == 0 {
		d.psp = k.psp
	}
	if d.satp == 0 {
		d.satp = k.satp
	}
	if d.RRIOPS < 0 {
		d.RRIOPS = k.RRIOPS
	}
	if d.QueueDepth < 0 {
		d.QueueDepth = k.QueueDepth
	}
	return d
}

package kuparashit

// NVMe-oF paths of an ESXi host (docs/nvme-paths.md).
//
// An export may carry, per host, the NVMe controllers the host is connected
// to and the namespaces each one serves (esxcli nvme controller list,
// esxcli nvme namespace list, esxcli storage hpp path list; a direct vCenter
// source writes it from config.storageDevice.nvmeTopology):
//
//	"nvme": [{"adapter": "vmhba65", "transport": "tcp",
//	          "subnqn": "nqn.1988-11.com.dell:powermax:00:000120000005",
//	          "name": "nqn...#vmhba65#10.10.5.21:4420", "number": 259,
//	          "address": "10.10.5.21:4420", "host_wwpn": "",
//	          "namespaces": [{"device": "eui.0302...", "nsid": 12, "ana": "optimized"}]}]
//
// Key names are a guess until the site probe: every key is matched in any
// case and with or without "_" ("subNQN", "sub_nqn"), and the common
// alternatives are tried (nvmeKeys below). ESXi's own controller name
// "<subsystem NQN>#<adapter>#<transport address>" fills a missing NQN,
// adapter or address. A namespace may be a plain device id string.

import (
	"encoding/json"
	"strings"
)

// NVMeCtrl is one NVMe controller an ESXi host is connected to.
type NVMeCtrl struct {
	Adapter   string // vmhba65
	Transport string // fc, tcp, rdma or "" (not known)
	SubNQN    string // the subsystem's NQN
	Name      string // ESXi's controller name
	Number    int    // ESXi's controller number; -1 not given
	// Address: NVMe/TCP and RDMA "ip:port"; NVMe/FC the array port WWPN.
	Address string
	// HostWWPN: NVMe/FC, the adapter's own WWPN (the same HBA port as its SCSI vmhba on nfnic and lpfc).
	HostWWPN   string
	Namespaces []NVMeNS
}

// NVMeNS is one namespace a controller serves: the device ESXi lists, its
// namespace id and the ANA state of the path through this controller.
type NVMeNS struct {
	Device string // eui.*, uuid.* or naa.* as ESXi lists it (NormNAA)
	NSID   int    // -1 not given
	ANA    string // ANA* or ""
}

// ANA states as SANset names them.
const (
	ANAOptimized    = "optimized"
	ANANonOptimized = "non-optimized"
	ANAInaccessible = "inaccessible"
	ANALost         = "persistent-loss"
	ANAChange       = "change"
)

var (
	nvmeContainerKeys = []string{"nvme", "nvmecontrollers", "nvmectrls", "controllers", "nvmeof"}
	nvmeAdapterKeys   = []string{"adapter", "hba", "vmhba", "adaptername", "associatedadapter"}
	nvmeTransportKeys = []string{"transport", "transporttype", "trtype", "type"}
	nvmeNQNKeys       = []string{"subnqn", "subsystemnqn", "nqn", "subsystem", "targetnqn"}
	nvmeNameKeys      = []string{"name", "controller", "controllername"}
	nvmeNumberKeys    = []string{"number", "controllernumber", "cntlid", "controllerid"}
	nvmeAddrKeys      = []string{"address", "transportaddress", "traddr", "targetaddress", "target", "targetwwpn", "ip"}
	nvmeHostWWPNKeys  = []string{"hostwwpn", "hbawwpn", "wwpn", "adapterwwpn", "initiatorwwpn"}
	nvmeNSKeys        = []string{"namespaces", "ns", "attachednamespace", "attachednamespaces", "devices"}
	nvmeDevKeys       = []string{"device", "devicename", "naa", "eui", "nguid", "name", "uid"}
	nvmeNSIDKeys      = []string{"nsid", "namespaceid", "id"}
	nvmeANAKeys       = []string{"ana", "anastate", "anagrpstate", "pathconfig", "pathstate", "state"}
)

// NormANA reads an ANA state as ESXi, ONTAP or a script prints it: AO,
// ANO, "active unoptimized", "ANA_GRP_state=AO", "Optimized" ... "" when
// it is none of them.
func NormANA(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.Index(s, "ana_grp_state="); i >= 0 {
		s = s[i+len("ana_grp_state="):]
		if j := strings.IndexAny(s, ",} "); j >= 0 {
			s = s[:j]
		}
	}
	s = strings.NewReplacer("_", "-", " ", "-").Replace(s)
	switch s {
	case "ao", "optimized", "active-optimized", "active", "on":
		return ANAOptimized
	case "ano", "non-optimized", "nonoptimized", "unoptimized", "active-unoptimized", "active-non-optimized", "standby":
		return ANANonOptimized
	case "inaccessible", "ia", "dead", "off", "disabled", "unavailable":
		return ANAInaccessible
	case "pl", "persistent-loss", "permanently-lost":
		return ANALost
	case "change", "ana-change", "transitioning":
		return ANAChange
	}
	return ""
}

// NormTransport reads an NVMe transport: fc, tcp, rdma or "".
func NormTransport(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "tcp"):
		return "tcp"
	case strings.Contains(s, "rdma"), strings.Contains(s, "roce"):
		return "rdma"
	case strings.Contains(s, "fc"), strings.Contains(s, "fibre"):
		return "fc"
	}
	return ""
}

// SplitCtrlName reads ESXi's NVMe-oF controller name
// "<subsystem NQN>#<adapter>#<transport address>" (an FC address is
// "<wwnn>:<wwpn>" in some form). ok false when it is not that form.
func SplitCtrlName(name string) (nqn, adapter, addr string, ok bool) {
	p := strings.Split(name, "#")
	if len(p) != 3 || !strings.HasPrefix(strings.ToLower(p[0]), "nqn.") {
		return "", "", "", false
	}
	return p[0], p[1], p[2], true
}

// fcTarget reads the array port WWPN of an FC controller address:
// "nn-0x2000...:pn-0x2001...", "0x2000...:0x2001...", "2000...:2001..." or a
// plain WWPN. "" when it holds none.
func fcTarget(addr string) string {
	a := strings.ToLower(strings.TrimSpace(addr))
	if i := strings.Index(a, "pn-"); i >= 0 {
		a = a[i+3:]
	} else if n, p, ok := strings.Cut(a, ":"); ok && len(strings.TrimPrefix(n, "0x")) == 16 && len(strings.TrimPrefix(p, "0x")) == 16 {
		a = p
	}
	a = strings.TrimPrefix(a, "0x")
	if w := NormWWPN(a); len(w) == 23 {
		return w
	}
	return ""
}

// parseNVMe reads a host's nvme records (list or map key -> record).
func parseNVMe(b json.RawMessage) []NVMeCtrl {
	var out []NVMeCtrl
	records(b, func(key string, f map[string]json.RawMessage) {
		c := NVMeCtrl{Adapter: firstStr(f, nvmeAdapterKeys), Transport: NormTransport(firstStr(f, nvmeTransportKeys)),
			SubNQN: firstStr(f, nvmeNQNKeys), Name: firstStr(f, nvmeNameKeys), Number: firstInt(f, nvmeNumberKeys),
			Address: firstStr(f, nvmeAddrKeys), HostWWPN: NormWWPN(firstStr(f, nvmeHostWWPNKeys))}
		if c.Name == "" && strings.Contains(key, "#") {
			c.Name = key
		}
		if nqn, ad, addr, ok := SplitCtrlName(c.Name); ok {
			c.SubNQN, c.Adapter, c.Address = firstNonEmpty(c.SubNQN, nqn), firstNonEmpty(c.Adapter, ad), firstNonEmpty(c.Address, addr)
		}
		if c.Adapter == "" && strings.HasPrefix(strings.ToLower(key), "vmhba") {
			c.Adapter = key
		}
		if !strings.HasPrefix(strings.ToLower(c.SubNQN), "nqn.") {
			c.SubNQN = "" // a subsystem name, not an NQN: not kept as one
		}
		if c.Transport == "" {
			switch { // from the address: a WWPN pair is FC, ip:port TCP
			case fcTarget(c.Address) != "" && strings.Count(c.Address, ".") == 0:
				c.Transport = "fc"
			case strings.Contains(c.Address, "."), strings.Count(c.Address, ":") > 2 && strings.Contains(c.Address, "["):
				c.Transport = "tcp"
			}
		}
		if c.Transport == "fc" {
			if w := fcTarget(c.Address); w != "" {
				c.Address = w
			}
		}
		if c.HostWWPN != "" && len(c.HostWWPN) != 23 {
			c.HostWWPN = ""
		}
		ana := NormANA(firstStr(f, nvmeANAKeys))
		for _, k := range nvmeNSKeys {
			v, ok := f[k]
			if !ok {
				continue
			}
			var list []json.RawMessage
			if json.Unmarshal(v, &list) == nil {
				for _, x := range list {
					if s := strOf(x); s != "" {
						c.Namespaces = append(c.Namespaces, NVMeNS{Device: NormNAA(s), NSID: -1, ANA: ana})
						continue
					}
					g := fields(x)
					if g == nil {
						continue
					}
					d := firstStr(g, nvmeDevKeys)
					if d == "" {
						continue
					}
					a := NormANA(firstStr(g, nvmeANAKeys))
					if a == "" {
						a = ana
					}
					c.Namespaces = append(c.Namespaces, NVMeNS{Device: NormNAA(d), NSID: firstInt(g, nvmeNSIDKeys), ANA: a})
				}
			}
			break
		}
		if c.SubNQN == "" && c.Adapter == "" && len(c.Namespaces) == 0 {
			return
		}
		out = append(out, c)
	})
	return out
}

// nvmeDevices are the namespace devices of a host's controllers, each once.
func nvmeDevices(cs []NVMeCtrl) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range cs {
		for _, n := range c.Namespaces {
			if n.Device != "" && !seen[n.Device] {
				seen[n.Device] = true
				out = append(out, n.Device)
			}
		}
	}
	return out
}

// NVMeSummary counts what an export's nvme records carry, for the probe.
func NVMeSummary(e *Export) (hosts, ctrls, tcp, fc, nss, ana int) {
	for _, h := range e.ESX {
		if len(h.NVMe) == 0 {
			continue
		}
		hosts++
		for _, c := range h.NVMe {
			ctrls++
			switch c.Transport {
			case "tcp":
				tcp++
			case "fc":
				fc++
			}
			for _, n := range c.Namespaces {
				nss++
				if n.ANA != "" {
					ana++
				}
			}
		}
	}
	return
}

package vcenter

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/atomicfile"
)

// The export is the kuparashit layout (internal/sources/kuparashit), so the
// topology reads a vCenter read directly the same way, plus what kuparashit
// lacks: every LUN's path counts by state (active, standby, dead), and each HBA.

type expMP struct {
	NAA        string `json:"naa"`
	PSP        string `json:"psp,omitempty"`
	SATP       string `json:"satp,omitempty"`
	QueueDepth *int   `json:"queue_depth,omitempty"`
	Paths      int    `json:"paths"`
	Active     int    `json:"active"`
	Standby    int    `json:"standby"`
	Dead       int    `json:"dead"`
}

type expHBA struct {
	WWPN   string `json:"wwpn"`
	Device string `json:"device,omitempty"`
	Model  string `json:"model,omitempty"`
	Driver string `json:"driver,omitempty"`
	Status string `json:"status,omitempty"`
}

type expHost struct {
	PWWNs     []string `json:"pwwns"`
	LUNs      []string `json:"luns"`
	Cluster   string   `json:"cluster"`
	FI        string   `json:"fi"`
	URL       string   `json:"url"`
	VC        string   `json:"vc"`
	Build     string   `json:"build,omitempty"`
	HBADriver string   `json:"hba_driver,omitempty"`
	MP        []expMP  `json:"multipath,omitempty"`
	HBAs      []expHBA `json:"hbas,omitempty"`
	State     string   `json:"connection_state,omitempty"`
}

type expVM struct {
	Hostname   string   `json:"hostname"`
	Datastores []string `json:"datastores"`
	NAAs       any      `json:"naas"`
	URL        string   `json:"url"`
	Power      string   `json:"power_state,omitempty"`
}

type expDS struct {
	NAA     any    `json:"naa"`
	Cluster string `json:"cluster"`
	Size    int64  `json:"size"`
	URL     string `json:"url"`
}

// Export is the vCenter in the kuparashit export layout.
type Export struct {
	VC     string             `json:"vc"`
	Source string             `json:"source"` // "vcenter": read directly
	ESX    map[string]expHost `json:"esx"`
	VMs    map[string]expVM   `json:"vms"`
	DS     map[string]expDS   `json:"ds"`
}

// Export builds the kuparashit-layout export of an inventory.
func (inv *Inventory) Export() *Export {
	x := &Export{VC: inv.VC, Source: "vcenter", ESX: map[string]expHost{}, VMs: map[string]expVM{}, DS: map[string]expDS{}}
	base := "vcenter://" + inv.VC
	for _, h := range inv.Hosts {
		e := expHost{Cluster: inv.clusterOf(h), URL: base + "/host/" + h.Ref, VC: inv.VC, State: h.State}
		if h.Version != "" {
			e.Build = h.Version + "-" + h.Build
		}
		seen := map[string]bool{}
		for _, a := range h.HBAs {
			if a.WWPN != "" && !seen[a.WWPN] {
				seen[a.WWPN] = true
				e.PWWNs = append(e.PWWNs, a.WWPN)
				e.HBAs = append(e.HBAs, expHBA{WWPN: a.WWPN, Device: a.Device, Model: a.Model, Driver: a.Driver, Status: a.Status})
			}
			if e.HBADriver == "" {
				e.HBADriver = a.Driver
			}
		}
		for _, ps := range h.Paths { // HBAs seen in path names when the detail is not read yet
			for _, p := range ps {
				if p.HBA != "" && !seen[p.HBA] {
					seen[p.HBA] = true
					e.PWWNs = append(e.PWWNs, p.HBA)
				}
			}
		}
		sort.Strings(e.PWWNs)
		e.LUNs = h.LUNsOf()
		for _, n := range e.LUNs {
			d, hasD := h.LUNs[n]
			ps := h.Paths[n]
			if len(ps) == 0 && !hasD {
				continue
			}
			m := expMP{NAA: n, Paths: len(ps), PSP: d.PSP, SATP: d.SATP}
			if hasD && d.QueueDepth > 0 {
				q := d.QueueDepth
				m.QueueDepth = &q
			}
			for _, p := range ps {
				switch {
				case strings.HasPrefix(p.State, "active"):
					m.Active++
				case p.State == "standby":
					m.Standby++
				case p.State == "dead", p.State == "disabled", p.State == "permanentdeviceloss":
					m.Dead++
				}
			}
			e.MP = append(e.MP, m)
		}
		x.ESX[h.Name] = e
	}
	for _, d := range inv.DS {
		e := expDS{Cluster: inv.Names[d.Parent], Size: d.Capacity, URL: base + "/ds/" + d.Ref}
		switch {
		case len(d.Extents) == 1:
			e.NAA = d.Extents[0]
		case len(d.Extents) > 1:
			e.NAA = d.Extents
		case strings.HasPrefix(d.URL, "nfs://"):
			e.NAA = d.URL
		case d.Type == "VSAN":
			e.NAA = "vsan:" + d.URL
		case d.Type == "VVOL":
			e.NAA = "vvol:" + d.URL
		case d.Type == "NFS" || d.Type == "NFS41":
			e.NAA = "nfs://" + d.Name
		default:
			e.NAA = ""
		}
		x.DS[d.Name] = e
	}
	inv.DupVMs = 0
	for _, v := range inv.VMs {
		if _, dup := x.VMs[v.Name]; dup {
			inv.DupVMs++
			continue
		}
		e := expVM{URL: base + "/vm/" + v.Ref, Power: v.Power}
		if h := inv.HostOf(v.Host); h != nil {
			e.Hostname = h.Name
		}
		if v.Home != "" {
			e.Datastores = append(e.Datastores, v.Home)
		}
		for _, r := range v.DS {
			if d := inv.DSOf(r); d != nil && d.Name != v.Home {
				e.Datastores = append(e.Datastores, d.Name)
			}
		}
		var rdms []string
		for _, k := range v.Disks {
			if k.RDM != "" {
				rdms = append(rdms, k.RDM)
			}
		}
		if len(rdms) > 0 {
			e.NAAs = rdms
		} else {
			e.NAAs = "not found"
		}
		x.VMs[v.Name] = e
	}
	return x
}

func (inv *Inventory) clusterOf(h *Host) string {
	if inv.Clusters[h.Parent] {
		return inv.Names[h.Parent]
	}
	return "" // a standalone host
}

// FileName is the export's file name in the exports folder.
func FileName(vc string) string {
	return strings.NewReplacer("/", "_", "\\", "_").Replace(vc) + ".json"
}

// WriteExport writes the export to dir/<vc>.json atomically when it
// changed; it returns whether it wrote.
func WriteExport(dir string, x *Export) (bool, error) {
	b, err := json.Marshal(x)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	f := filepath.Join(dir, FileName(x.VC))
	if same(f, b) {
		return false, nil
	}
	if err := atomicfile.WriteFile(f, b, 0o644); err != nil {
		return false, fmt.Errorf("vcenter export %s: %w", f, err)
	}
	return true, nil
}

// same says whether file f holds exactly b, without reading it whole.
func same(f string, b []byte) bool {
	fh, err := os.Open(f)
	if err != nil {
		return false
	}
	defer fh.Close()
	if st, err := fh.Stat(); err != nil || st.Size() != int64(len(b)) {
		return false
	}
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		return false
	}
	return bytes.Equal(h.Sum(nil), sha256Of(b))
}

func sha256Of(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

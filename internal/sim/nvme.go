package sim

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// NetApp NVMe namespaces (NVMe/FC): ESXi lists each as an eui.<hex> device
// and Harvest's Namespace object (conf/rest/9.12.0/namespace.yaml) as
// namespace_labels{path, svm, volume, uuid, node, nsid, subsystem}. How ONTAP
// builds the NGUID from the namespace is not documented, so the sim gives
// ESXi the plain UUID as hex for the first namespace of a cluster and the
// RFC 4122 byte-swapped one for the second: SANset must link both.

// SimNS is one namespace.
type SimNS struct {
	Cluster          int
	Name, UUID, Node string
	NSID             int
	Subsystem        string
	Size             int64
	Swapped          bool // ESXi shows the byte-swapped UUID
}

// EUI is the device id ESXi lists for the namespace.
func (n SimNS) EUI() string {
	h := strings.ReplaceAll(n.UUID, "-", "")
	if n.Swapped {
		b, _ := hex.DecodeString(h)
		for _, r := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
			for i, j := r[0], r[1]-1; i < j; i, j = i+1, j-1 {
				b[i], b[j] = b[j], b[i]
			}
		}
		h = hex.EncodeToString(b)
	}
	return "eui." + h
}

func (e *Estate) addNetAppNamespaces(cl string, c int, vc string, clusterLUNs map[string][]string) {
	ci := e.naClusters[cl]
	if len(ci) == 0 {
		return
	}
	for d := 0; d < 2; d++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("sansim-ns/%d/%d", c, d)))
		u := append([]byte(nil), sum[:16]...)
		u[0], u[3] = u[0]|0xe0, u[3]|0xe0 // the id never starts like an NAA (6...), in either byte order
		ns := SimNS{Cluster: ci[0], Name: fmt.Sprintf("ns_%s_%d", cl, d+1), NSID: d + 1, Subsystem: "ss_" + cl, Size: 2 << 40, Swapped: d == 1,
			UUID: fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])}
		ns.Node = ONTAPName(ns.Cluster) + "-01"
		e.NetAppNS = append(e.NetAppNS, ns)
		e.DS[vc] = append(e.DS[vc], dsInfo{Name: fmt.Sprintf("%s-NV%02d", cl, d+1), NAA: ns.EUI(), Cluster: "DSC-" + cl + "-NA", Size: ns.Size})
		clusterLUNs[cl] = append(clusterLUNs[cl], ns.EUI())
	}
}

func (e *Estate) namespacesOf(idx int) []SimNS {
	var out []SimNS
	for _, n := range e.NetAppNS {
		if n.Cluster == idx {
			out = append(out, n)
		}
	}
	return out
}

// namespaceLines writes the namespace_* series of ONTAP cluster idx.
func (e *Estate) namespaceLines(idx int, vols []SimVol, line func(string, map[string]string, float64)) {
	for _, v := range vols {
		for _, n := range v.NS {
			l := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name, "path": "/vol/" + v.Name + "/" + n.Name,
				"uuid": n.UUID, "node": n.Node, "nsid": fmt.Sprint(n.NSID), "subsystem": n.Subsystem, "os_type": "vmware", "state": "online", "is_read_only": "false"}
			line("namespace_size", l, float64(n.Size))
			line("namespace_size_used", l, float64(n.Size/3))
			line("namespace_labels", l, 1)
		}
	}
}

package demo

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// PFVolInfo is one PowerFlex volume and its latency, for the fake metrics.
type PFVolInfo struct {
	System, Name, Pool string
	Base, Hot          float64 // normal and extra write latency now, ms
	IOPS               float64
}

// NANamespace is one Trident ontap-san volume: an NVMe namespace (Path set)
// or an iSCSI LUN (LUN set) in a FlexVol of its own, for Harvest's fake metrics.
type NANamespace struct {
	Cluster, SVM, Volume, Path, LUN, Subsystem string
	Base, Hot, IOPS                            float64
	Size                                       int64 // the PV's size: Trident sizes the FlexVol to it
}

// Node and Aggr: where a Trident FlexVol of the demo sits (Harvest
// volume_labels; the aggregate the capacity numbers count it on).
func (n NANamespace) Node() string { return n.Cluster + "-01" }
func (n NANamespace) Aggr() string { return "aggr1_01" }

// OCPClusters are the demo OpenShift clusters (source names).
var OCPClusters = []string{"ocp-prod-01", "ocp-prod-02", "ocp-dev-01", "ocp-edge-01"}

// PFSystems are the demo PowerFlex systems (source names); OpenShift uses them.
var PFSystems = []string{"pflex-dc1", "pflex-dc2"}

// ocpApp is one kind of stateful workload: how its claims are named and sized.
type ocpApp struct {
	app, claim string // claim printf: app, ordinal
	gib        int64
	replicas   int
	nfs        bool // ReadWriteMany on NFS (Trident), mounted by several pods
}

var ocpApps = []ocpApp{
	{"kafka", "data-%s-%d", 500, 3, false},
	{"zookeeper", "datadir-%s-%d", 20, 3, false},
	{"postgres", "pgdata-%s-%d", 200, 2, false},
	{"elasticsearch", "elasticsearch-data-%s-es-data-%d", 1024, 3, false},
	{"prometheus", "prometheus-k8s-db-%s-%d", 250, 2, false},
	{"redis", "redis-data-%s-%d", 20, 3, false},
	{"mongodb", "datadir-%s-%d", 300, 3, false},
	{"minio", "export-%s-%d", 2048, 4, false},
	{"registry", "%s-storage-%d", 2048, 1, true},
	{"jenkins", "%s-home-%d", 100, 1, false},
	{"shared-files", "%s-%d", 500, 1, true},
}

var ocpTeams = []string{"payments", "billing", "orders", "crm", "search", "logging", "monitoring", "data-platform", "ml-training",
	"identity", "messaging", "catalog", "reporting", "devtools", "inventory", "fraud", "notifications", "gis", "hr-portal", "archive"}

// openShift adds the OpenShift clusters, their PVs on PowerMax (CSI),
// PowerFlex (CSI) and NFS (Trident, no block device), and the PowerFlex
// systems behind them. Each cluster holds about 3,100 PVs at site scale.
// newDev and group are Build's: devices land in per-cluster storage groups.
func (e *Estate) openShift(sc Scale, newDev func(array, sg string, size int64, name string) string, group func(array, name string) *GroupInfo) {
	perCluster := max(40, 3100*sc.VMs/Full.VMs)
	pf := make([]*powerflex.Inventory, len(PFSystems))
	for i, n := range PFSystems {
		pf[i] = &powerflex.Inventory{Name: n, System: n, SystemID: fmt.Sprintf("7b2f7c3a%08x", 0xd1+i), Version: SourceVersion("powerflex", n), Collected: time.Now(),
			Pools: []powerflex.Pool{{ID: fmt.Sprintf("p%d", i), Name: "pool-ssd-01"}}}
	}
	pfSeq := 0
	for ci, cl := range OCPClusters {
		inv := &ocp.Inventory{Cluster: cl, Collected: time.Now()}
		prod := strings.Contains(cl, "prod")
		// Two arrays per cluster, from the end of the list (the Oracle array stays out of it).
		arrays := []string{e.Arrays[len(e.Arrays)-1-2*ci], e.Arrays[len(e.Arrays)-2-2*ci]}
		sgName := "SG_OCP_" + strings.ToUpper(strings.ReplaceAll(strings.TrimPrefix(cl, "ocp-"), "-", ""))
		for _, a := range arrays {
			group(a, sgName)
		}
		sys := pf[ci%len(pf)]
		var workers []string
		for w := 1; w <= 24; w++ {
			id := fmt.Sprintf("%s-sdc-%02d", cl, w)
			name := fmt.Sprintf("%s-worker-%02d", cl, w)
			workers = append(workers, id)
			sys.SDCs = append(sys.SDCs, powerflex.SDC{ID: id, Name: name, IP: fmt.Sprintf("10.%d.40.%d", 60+ci, 10+w), OS: "Linux", State: "Connected", Version: sdcVersion(sys.Name)})
			// The node itself (the OpenShift collector's node list): its SDC is
			// matched to it by name and address (topology ocpNodeIndex).
			inv.Nodes = append(inv.Nodes, ocp.Node{Name: name, Addrs: []string{fmt.Sprintf("10.%d.40.%d", 60+ci, 10+w)}})
		}
		n := 0
		for k := 0; n < perCluster; k++ {
			team := ocpTeams[k%len(ocpTeams)]
			env := []string{"prod", "stg", "int"}[(k/len(ocpTeams))%3]
			if !prod {
				env = []string{"dev", "test", "qa"}[(k/len(ocpTeams))%3]
			}
			ns := team + "-" + env
			if k >= 3*len(ocpTeams) {
				ns = fmt.Sprintf("%s-%s-%d", team, env, k/(3*len(ocpTeams))+1)
			}
			for ai, app := range ocpApps {
				if frac(cl+ns+app.app) > 0.55 { // not every namespace runs every app
					continue
				}
				inst := app.app
				if ai%3 == 0 {
					inst = app.app + "-" + team
				}
				reps := app.replicas
				if app.replicas > 1 && frac(cl+ns+app.app+"r") < 0.3 {
					reps += 2 // scaled out
				}
				for r := 0; r < reps && n < perCluster; r++ {
					n++
					key := fmt.Sprintf("%s/%s/%s/%d", cl, ns, inst, r)
					gib := app.gib
					if !prod {
						gib /= 4
					}
					size := (gib * int64(2+h32(cl+ns+inst)%3) / 3) << 30 // sizes differ per team
					pv := ocp.PV{Name: fmt.Sprintf("pvc-%08x-%04x-%04x-%04x-%012x", h32(key), h32(key+"a")&0xffff, h32(key+"b")&0xffff, h32(key+"e")&0xffff, uint64(h32(key+"c"))<<16|uint64(h32(key+"d")&0xffff)),
						Claim: ns + "/" + fmt.Sprintf(app.claim, inst, r), SizeBytes: size, Phase: "Bound"}
					pod := fmt.Sprintf("%s/%s-%d", ns, inst, r)
					pv.Pods = []string{pod}
					pick := frac(key + "be")
					pmax := 0.68
					if !prod {
						pmax = 0.4
					}
					if strings.Contains(cl, "edge") {
						pmax = 0.1
					}
					switch {
					case app.nfs:
						pv.Driver, pv.StorageClass = "csi.trident.netapp.io", "ontap-nas"
						pv.Handle = fmt.Sprintf("pvc-%08x", h32(key))
						pv.ONTAPVolume, pv.Protocol = fmt.Sprintf("trident_pvc_%08x", h32(key)), "file"
						pv.Pods = []string{pod, fmt.Sprintf("%s/%s-web-%d", ns, inst, r+1), fmt.Sprintf("%s/%s-web-%d", ns, inst, r+2)}
					case pick < pmax:
						a := arrays[int(h32(key+"ar"))%len(arrays)]
						pv.Driver, pv.StorageClass = "csi-powermax.dellemc.com", []string{"powermax-gold", "powermax-bronze"}[int(h32(key+"sc")%2)]
						pv.NAA = newDev(a, sgName, size, "csi-"+pv.Name[:12])
						devID := ""
						if b, err := hex.DecodeString(pv.NAA[len(pv.NAA)-10:]); err == nil { // the NAA ends in the device id's characters (pmaxNAA)
							devID = string(b)
						}
						pv.Handle = fmt.Sprintf("csi-%s-pmax-%s-%s-%s", strings.ReplaceAll(cl, "-", ""), pv.Name[4:12], a, devID)
						if frac(key+"gone") > 0.9993 {
							// Created after the last Unisphere sync: no device yet.
							pv.NAA = fmt.Sprintf("naa.60000970000%s5399%010x", a[len(a)-7:], h32(key))
						}
					case !strings.Contains(cl, "edge") && frac(key+"nv") < 0.4:
						// Trident ontap-san: one FlexVol per PV, an NVMe namespace in it
						// (sanType nvme), or a LUN for the older iSCSI class.
						vol := "trident_" + strings.ReplaceAll(pv.Name, "-", "_")
						pv.Driver, pv.Handle, pv.ONTAPVolume, pv.Protocol = "csi.trident.netapp.io", pv.Name, vol, "block"
						base := 0.25 + 0.35*frac(vol)
						hot := 0.0
						// An aggregate on ntap-ocp-02 is behind a busy disk shelf: some of ocp-prod-02's namespaces are slow.
						if cl == "ocp-prod-02" && frac(key+"agg") < 0.18 {
							hot = 3.2 + 2*frac(key+"ah")
						}
						ns := NANamespace{Cluster: []string{"ntap-ocp-01", "ntap-ocp-02"}[ci%2], SVM: "svm_" + strings.ReplaceAll(cl, "-", "_"), Volume: vol,
							Base: base, Hot: hot, IOPS: 80 + 4000*frac(key+"io"), Subsystem: fmt.Sprintf("%s-worker-%02d", cl, 1+h32(key+"w")%24), Size: size}
						if frac(key+"iscsi") < 0.12 {
							pv.StorageClass, ns.LUN = "ontap-san", "lun0"
						} else {
							pv.StorageClass, ns.Path = "ontap-san-nvme", "/vol/"+vol+"/namespace0"
						}
						e.NANamespaces = append(e.NANamespaces, ns)
					default:
						pfSeq++
						vid := fmt.Sprintf("4a1b%04x%08x", ci, pfSeq)
						pv.Driver, pv.StorageClass = "csi-vxflexos.dellemc.com", "powerflex-ssd"
						pv.Handle = sys.SystemID + "-" + vid
						pv.PFSystem, pv.PFVolume = sys.SystemID, vid
						vol := powerflex.Volume{ID: vid, Name: "k8s-" + pv.Name[4:14], SizeInKb: size >> 10, PoolID: sys.Pools[0].ID, VolumeType: "ThinProvisioned",
							SDCs: []string{workers[int(h32(key+"w"))%len(workers)]}}
						base := 0.5 + 0.9*frac(vol.Name)
						hot := 0.0
						// A rebuild on pflex-dc2 slows the edge cluster's volumes.
						if strings.Contains(cl, "edge") && frac(key+"rb") < 0.35 {
							hot = 4.5 + 3*frac(key+"rh")
						}
						e.PFVols = append(e.PFVols, PFVolInfo{System: sys.System, Name: vol.Name, Pool: sys.Pools[0].Name, Base: base, Hot: hot, IOPS: 50 + 2500*frac(key+"io")})
						sys.Volumes = append(sys.Volumes, vol)
					}
					// Released or left without a pod: what the reclaim list should find.
					switch x := frac(key + "ph"); {
					case x < 0.02 && !app.nfs:
						pv.Phase, pv.Pods = "Released", nil
					case x < 0.025 && !app.nfs:
						pv.Phase, pv.Claim, pv.Pods = "Available", "", nil
					case x < 0.07:
						pv.Pods = nil // scaled to zero
					}
					inv.PVs = append(inv.PVs, pv)
				}
			}
		}
		inv.Pods = n
		e.Inputs.OpenShift = append(e.Inputs.OpenShift, inv)
	}
	e.Inputs.PowerFlex = append(e.Inputs.PowerFlex, pf...)
	// Fault: a restore into the second cluster bound a PowerFlex volume the
	// first cluster still uses. Two owners write to it.
	if invs := e.Inputs.OpenShift; len(invs) >= 2 {
		for _, pv := range invs[0].PVs {
			if pv.PFVolume != "" && pv.Phase == "Bound" {
				pv.Name, pv.Claim, pv.Pods = "pvc-restore-"+pv.Name[4:12], "restore/"+strings.SplitN(pv.Claim, "/", 2)[1], nil
				invs[1].PVs = append(invs[1].PVs, pv)
				break
			}
		}
	}
}

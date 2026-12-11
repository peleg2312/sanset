package sim

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// The fake Harvest serves namespace_labels and the LIFs' current node, the
// inventory reads them, and each namespace's candidate ids include the
// eui.* id the fake ESXi lists (plain UUID for one, byte-swapped for the other).
func TestNVMeNamespacesFromHarvest(t *testing.T) {
	e := New(Small, 1)
	if len(e.NetAppNS) == 0 {
		t.Skip("no NetApp datastores in this estate")
	}
	got := map[string]ontap.Namespace{}
	var lifs []ontap.LIF
	for idx := 0; idx < e.Scale.ONTAPClusters; idx++ {
		inv, err := ontap.FromHarvest(context.Background(), newBodyVM(t, harvestBody(t, e, idx)), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range inv.Namespaces {
			got[n.UUID] = n
		}
		lifs = append(lifs, inv.LIFs...)
	}
	forms := map[string]int{}
	for _, ns := range e.NetAppNS {
		n, ok := got[ns.UUID]
		if !ok || n.Name != ns.Name || n.Node != ns.Node || n.Volume != "vol_nvme_00" || n.SizeBytes != ns.Size {
			t.Errorf("namespace %+v read as %+v", ns, n)
			continue
		}
		for _, f := range n.Forms() {
			if "eui."+f.Hex == ns.EUI() {
				forms[f.Form]++
			}
		}
	}
	if forms["uuid"] == 0 || forms["uuid byte-swapped"] == 0 {
		t.Errorf("forms matched: %v", forms)
	}
	moved := 0
	for _, l := range lifs {
		if l.CurrentNode() != l.HomeNode {
			moved++
			if l.Cluster != "ntap-01" || !strings.HasSuffix(l.Name, "b1") {
				t.Errorf("unexpected moved LIF %+v", l)
			}
		}
	}
	if moved != 1 {
		t.Errorf("%d LIFs away from home, want 1", moved)
	}
}

// The fake Harvest serves namespace perf series (RestPerf names), and with
// ontap-namespace-names the other spellings (average_*, total_ops).
func TestNamespacePerfSeries(t *testing.T) {
	e := New(Small, 1)
	if len(e.NetAppNS) == 0 {
		t.Skip("no NetApp datastores in this estate")
	}
	b := harvestBody(t, e, 0)
	for _, w := range []string{"namespace_avg_write_latency{", "namespace_avg_read_latency{", "namespace_read_ops{", "namespace_write_ops{", "namespace_read_data{", "namespace_write_data{", `path="/vol/vol_nvme_00/`} {
		if !strings.Contains(b, w) {
			t.Errorf("no %s", w)
		}
	}
	if strings.Contains(b, "namespace_total_ops{") || strings.Contains(b, "namespace_average_") {
		t.Error("stock names carry the other spelling")
	}
	f := New(Small, 1)
	if err := f.SetFaults(FaultNamespaceNames); err != nil {
		t.Fatal(err)
	}
	b = harvestBody(t, f, 0)
	if !strings.Contains(b, "namespace_average_write_latency{") || !strings.Contains(b, "namespace_total_ops{") || strings.Contains(b, "namespace_avg_write_latency{") {
		t.Error("fault spelling missing")
	}
}

// The fake ESXi export lists NVMe controllers under esxcli-like keys: the
// parser reads them (FC address from the controller name, ANA spellings),
// and the NVMe/TCP cluster's PowerMax datastores are eui.<NGUID>.
func TestNVMePathsExport(t *testing.T) {
	sc := Small
	sc.Hosts, sc.VMs = 96, 600 // 12 clusters: cluster 3 is NVMe/TCP, 5 NetApp
	e := New(sc, 1)
	if len(e.NVMeTCP) == 0 || len(e.NetAppNS) == 0 {
		t.Fatalf("tcp devices %d, namespaces %d", len(e.NVMeTCP), len(e.NetAppNS))
	}
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	exs, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tcp, fc, ana := 0, 0, map[string]int{}
	for _, x := range exs {
		for _, h := range x.ESX {
			for _, c := range h.NVMe {
				switch c.Transport {
				case "tcp":
					tcp++
					if c.Address == "" || c.SubNQN == "" {
						t.Errorf("tcp ctrl %+v", c)
					}
				case "fc":
					fc++
					if len(c.Address) != 23 || c.HostWWPN == "" {
						t.Errorf("fc ctrl %+v", c)
					}
				}
				for _, n := range c.Namespaces {
					ana[n.ANA]++
					if !slices.Contains(h.LUNs, n.Device) {
						t.Errorf("namespace %s not in the host's devices", n.Device)
					}
				}
			}
		}
	}
	if len(e.NVMeTCP) > 0 && (tcp == 0 || ana[kuparashit.ANAInaccessible] == 0) {
		t.Errorf("tcp %d, ana %v", tcp, ana)
	}
	if len(e.NetAppNS) > 0 && (fc == 0 || ana[kuparashit.ANANonOptimized] == 0 || ana[kuparashit.ANAOptimized] == 0) {
		t.Errorf("fc %d, ana %v", fc, ana)
	}
}

package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// A PowerMax serial written short in a CSI handle is looked up among the
// arrays read: one array that ends with it links the PV; none or several
// leave it unlinked with a line that says so (never padded with zeros).
func TestShortSerialInHandle(t *testing.T) {
	ex := []*kuparashit.Export{{VC: "vc-a", ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}}
	arr := func(a string) unisphere.ArrayInventory {
		return unisphere.ArrayInventory{Array: a, Volumes: []unisphere.Volume{{ID: "00001", NAA: ocp.PowerMaxNAA(a, "00001"), SizeBytes: 1 << 30, SGs: []string{"SG_OCP"}}}}
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{arr("000120000001"), arr("000120010001"), arr("000197900123")}}
	pv := func(name, handle string) ocp.PV {
		p := ocp.PV{Name: name, Claim: "ns/" + name, Driver: "csi-powermax.dellemc.com", Handle: handle, Phase: "Bound"}
		ocp.Resolve(&p, nil)
		return p
	}
	inv := &ocp.Inventory{Cluster: "ocp-a", Collected: time.Now(), PVs: []ocp.PV{
		pv("full", "csi-x-000197900123-00001"),
		pv("last6", "csi-x-900123-00001"),
		pv("nozeros", "csi-x-197900123-1"),
		pv("ambiguous", "csi-x-0001-00001"),
		pv("unknown", "csi-x-7777-00001"),
		pv("metro", "csi-x-197900123:20000001-00001:00001"),
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}, OpenShift: []*ocp.Inventory{inv}, OCPExpected: []string{"ocp-a"}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, _, err := s.ListPVs(context.Background(), PVFilter{}, Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"full": "", "last6": "", "nozeros": "", "metro": "",
		"ambiguous": "fits more than one array", "unknown": "no array SANset reads ends with it"}
	n := 0
	for _, r := range rows {
		w, ok := want[r.PV]
		if !ok {
			continue
		}
		n++
		if r.Linked != (w == "") {
			t.Errorf("%s: linked %v, why %q", r.PV, r.Linked, r.Why)
		}
		if w != "" && !strings.Contains(r.Why, w) && !strings.Contains(r.Why, "short and fits no single array") {
			t.Errorf("%s: why %q, want %q", r.PV, r.Why, w)
		}
	}
	if n != len(want) {
		t.Errorf("%d PVs listed, want %d", n, len(want))
	}
}

func TestTransportOf(t *testing.T) {
	na := &NALUN{Cluster: "c1", SVM: "svm1"}
	ig := igroupView{listed: map[igKey]bool{{"c1", "svm1"}: true}, fc: map[igKey]map[string]bool{{"c1", "svm1"}: {"10:00:00:00:00:00:00:01": true}}}
	for _, c := range []struct {
		name string
		r    PathRow
		ig   igroupView
		want string
	}{
		{"powermax", PathRow{Platform: "powermax", WWPN: "a"}, igroupView{}, TransportFC},
		{"powerflex", PathRow{Platform: "powerflex"}, igroupView{}, TransportIP},
		{"netapp in an FC igroup", PathRow{Platform: "netapp", NetApp: na, WWPN: "10:00:00:00:00:00:00:01"}, ig, TransportFC},
		{"netapp HBA in no FC igroup", PathRow{Platform: "netapp", NetApp: na, WWPN: "10:00:00:00:00:00:00:02"}, ig, TransportIP},
		{"netapp zoned to its LIFs, no igroups read", PathRow{Platform: "netapp", NetApp: na, WWPN: "a", Targets: []Target{{WWPN: "t"}}}, igroupView{}, TransportFC},
		{"netapp zoned to PowerMax only, no igroups", PathRow{Platform: "netapp", NetApp: na, WWPN: "a", otherZoned: true}, igroupView{}, TransportUnknown},
		{"netapp not zoned at all", PathRow{Platform: "netapp", NetApp: na, WWPN: "a"}, igroupView{}, TransportFC},
		{"eui no record", PathRow{NAA: "eui.0123", WWPN: "a"}, igroupView{}, TransportUnknown},
		{"naa no record", PathRow{NAA: "naa.6000", WWPN: "a"}, igroupView{}, TransportFC},
	} {
		got, why := transportOf(&c.r, c.ig)
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		if got == TransportUnknown && !strings.Contains(why, WhyUnknownPath) {
			t.Errorf("%s: why %q", c.name, why)
		}
	}
}

// Rows that are not FC fold to one per VM, host and device with no WWPN, no
// fabric hop and no ports; a device some HBA does carry keeps only that HBA.
func TestAddTransportFolds(t *testing.T) {
	na := &NALUN{Cluster: "c1", SVM: "svm1"}
	rows := []PathRow{
		{VM: "v", Host: "h", WWPN: "a", NAA: "eui.1", Fabric: "A", Targets: []Target{{WWPN: "t"}}},
		{VM: "v", Host: "h", WWPN: "b", NAA: "eui.1", Fabric: "B", HostSeesLUN: true},
		{VM: "v", Host: "h", WWPN: "a", NAA: "naa.2", Platform: "powermax", Fabric: "A"},
		{VM: "v", Host: "h", WWPN: "a", NAA: "naa.3", Platform: "netapp", NetApp: na, otherZoned: true},
	}
	out := foldTransport(rows, igroupView{})
	if len(out) != 3 {
		t.Fatalf("%+v", out)
	}
	if o := out[0]; o.WWPN != "" || o.Fabric != "" || len(o.Targets) != 0 || o.Transport != TransportUnknown || !o.HostSeesLUN {
		t.Errorf("eui row: %+v", o)
	}
	if out[1].Transport != TransportFC || out[1].WWPN != "a" {
		t.Errorf("powermax row: %+v", out[1])
	}
	if out[2].Transport != TransportUnknown || out[2].WWPN != "" {
		t.Errorf("netapp row: %+v", out[2])
	}
}

// Harvest's igroup protocol sets the transport: a host HBA in an FC igroup
// of the LUN's SVM is FC, one in none is not (read back through the snapshot).
func TestIgroupTransportFromSnapshot(t *testing.T) {
	ex := []*kuparashit.Export{{VC: "vc-a", ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}}
	on := &ontap.Inventory{Collected: time.Now(), Igroups: []ontap.Igroup{
		{Cluster: "c1", SVM: "svm1", Name: "esx01_fc", Protocol: "fcp", Initiators: []string{"10:00:00:00:00:00:00:01"}},
		{Cluster: "c1", SVM: "svm1", Name: "esx02_iscsi", Protocol: "iscsi", Initiators: []string{"iqn.1998-01.com.vmware:esx02"}},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{ONTAP: on}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	na := &NALUN{Cluster: "c1", SVM: "svm1"}
	rows := []PathRow{
		{Platform: "netapp", NetApp: na, WWPN: "10:00:00:00:00:00:00:01"},
		{Platform: "netapp", NetApp: na, WWPN: "10:00:00:00:00:00:00:02"},
		{Platform: "netapp", NetApp: &NALUN{Cluster: "c2", SVM: "svm1"}, WWPN: "10:00:00:00:00:00:00:02", Targets: []Target{{WWPN: "t"}}},
	}
	ig := s.igroups(context.Background(), rows)
	var got []string
	for i := range rows {
		tr, _ := transportOf(&rows[i], ig)
		got = append(got, tr)
	}
	if strings.Join(got, ",") != "fc,ip,fc" { // cluster c2: no igroups read, zoned to its LIFs
		t.Errorf("transports %v", got)
	}
}

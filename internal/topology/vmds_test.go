package topology

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// roadmap #19: a VM's data disk on a second datastore. When the export lists
// every datastore of a VM, the device gets paths and counts exactly. When it
// lists one per VM, counts per datastore are a floor and never safe.
func TestVMSecondDatastore(t *testing.T) {
	const (
		home  = "naa.60000970000120000001533030304101"
		data  = "naa.60000970000120000001533030304102"
		empty = "naa.60000970000120000001533030304103"
	)
	exp := func(vc string, vms map[string]kuparashit.VM) *kuparashit.Export {
		return &kuparashit.Export{VC: vc,
			ESX: map[string]kuparashit.Host{"esx1": {PWWNs: []string{"20:00:00:25:b5:00:00:01"}, LUNs: []string{home, data, empty}, Cluster: "CL", VC: vc}},
			VMs: vms,
			DS: map[string]kuparashit.Datastore{
				"DS-HOME": {NAA: home, Size: 1 << 40}, "DS-DATA": {NAA: data, Size: 1 << 40}, "DS-EMPTY": {NAA: empty, Size: 1 << 40},
			}}
	}
	for _, tc := range []struct {
		name  string
		vms   map[string]kuparashit.VM
		multi bool
		// on the DS-DATA device
		paths      int // VMs with a path
		reason     string
		note       bool
		emptyWords string // reclaim detail for DS-EMPTY
	}{
		{name: "all datastores listed",
			vms: map[string]kuparashit.VM{
				"db1":  {Hostname: "esx1", Datastore: "DS-HOME", Datastores: []string{"DS-HOME", "DS-DATA"}},
				"app1": {Hostname: "esx1", Datastore: "DS-HOME"},
			},
			multi: true, paths: 1, reason: "used by 1 VMs", emptyWords: "no VM disk here"},
		{name: "one datastore per VM",
			vms: map[string]kuparashit.VM{
				"db1":  {Hostname: "esx1", Datastore: "DS-HOME"},
				"app1": {Hostname: "esx1", Datastore: "DS-DATA"},
			},
			paths: 1, reason: "VMs homed here: 1. VMs with only a second disk here are not in the export: check first.", note: true, emptyWords: "no VM homed here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := exp("vc-a", tc.vms)
			if e.MultiDatastore() != tc.multi {
				t.Fatalf("MultiDatastore %v, want %v", e.MultiDatastore(), tc.multi)
			}
			path := filepath.Join(t.TempDir(), "topology.db")
			if _, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{}); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			d, err := s.LUN(ctx, data)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.VMRefs) != tc.paths {
				t.Errorf("VMs with a path %v, want %d", d.VMRefs, tc.paths)
			}
			if d.Delete.Verdict == "safe_to_unmask" || !strings.Contains(d.Delete.Reason, tc.reason) {
				t.Errorf("delete check %s: %q, want %q", d.Delete.Verdict, d.Delete.Reason, tc.reason)
			}
			if (d.VMCountNote != "") != tc.note {
				t.Errorf("VMCountNote %q", d.VMCountNote)
			}
			// db1's home device still has its path; the home is the vms row.
			var homeDS string
			if err := s.db.QueryRow(`SELECT d.name FROM vms v JOIN datastores d ON d.id = v.datastore_id WHERE v.name = 'db1'`).Scan(&homeDS); err != nil || homeDS != "DS-HOME" {
				t.Errorf("db1 home %q %v", homeDS, err)
			}
			rc, err := s.Reclaim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, it := range rc.Items {
				if it.Safe && it.Kind == "datastore" {
					t.Errorf("datastore %s marked safe", it.Name)
				}
				if it.Kind == "datastore" && it.Name == "DS-DATA" {
					t.Errorf("DS-DATA has a VM disk but is a reclaim candidate: %+v", it)
				}
				if it.Kind == "datastore" && it.Name == "DS-EMPTY" {
					found = true
					if !strings.Contains(it.Detail, tc.emptyWords) {
						t.Errorf("DS-EMPTY detail %q, want %q", it.Detail, tc.emptyWords)
					}
				}
			}
			if !found {
				t.Error("DS-EMPTY not a reclaim candidate")
			}
		})
	}
}

// Datastores that are not one SAN device: a VMFS spanning two extents and
// NFS/vSAN datastores (no device). Read through Parse, as on site.
func TestSpannedAndNonSANDatastores(t *testing.T) {
	const p = "naa.600009700001200000015330303042"
	head, ext, solo, empty1, empty2 := p+"01", p+"02", p+"03", p+"04", p+"05"
	mk := func(vc, nfsNAA string) *kuparashit.Export {
		e, err := kuparashit.Parse([]byte(`{"vc":"`+vc+`",
 "esx":{"esx1":{"pwwns":["20:00:00:25:b5:00:00:01"],"luns":["`+head+`","`+ext+`","`+solo+`","`+empty1+`","`+empty2+`"],"cluster":"CL"}},
 "vms":{
  "db1":  {"hostname":"esx1","datastore":["DS-SOLO","DS-SPAN","NFS-1"],"naas":"not found"},
  "web1": {"hostname":"esx1","datastore":"NFS-1","naas":"not found"},
  "vs1":  {"hostname":"esx1","datastore":"VSAN","naas":"not found"}},
 "ds":{
  "DS-SPAN":  {"naa":["`+head+`","`+ext+`"],"size":2000},
  "DS-SOLO":  {"naa":"`+solo+`","size":1000},
  "DS-E2":    {"naa":["`+empty1+`","`+empty2+`"],"size":3000},
  "NFS-1":    {"naa":"`+nfsNAA+`","size":500},
  "NFS-IDLE": {"naa":"`+nfsNAA+`","size":400},
  "VSAN":     {"naa":"vsan:52a1b2c3","size":9000}}}`), vc)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, []*kuparashit.Export{mk("vc-a", "not found"), mk("vc-b", "10.0.0.5:/vol/nfs1")}, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	issues, _, err := s.IssuesOf(ctx, 1000, "path_host_blind", "datastore_without_naa")
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		if is.Kind == "path_host_blind" || (is.Kind == "datastore_without_naa" && is.Object != "NFS-1" && is.Object != "NFS-IDLE") {
			t.Errorf("issue %+v", is)
		}
		if is.Kind == "datastore_without_naa" && is.VC == "vc-b" {
			t.Errorf("an NFS export path is not a missing naa: %+v", is)
		}
	}
	var fake int
	_ = s.db.QueryRow(`SELECT count(*) FROM luns WHERE naa NOT LIKE 'naa.6%'`).Scan(&fake)
	if fake != 0 {
		t.Errorf("%d LUNs that are no device (NFS/vSAN)", fake)
	}
	// The second extent backs DS-SPAN: in use, with db1's path.
	d, err := s.LUN(ctx, ext)
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "datastore" || len(d.DatastoreRefs) != 2 || len(d.VMRefs) != 2 || d.Delete.Verdict != "in_use" || !strings.Contains(d.Delete.Reason, "DS-SPAN") {
		t.Errorf("extent: kind %s ds %v vms %v %s %q", d.Kind, d.DatastoreRefs, d.VMRefs, d.Delete.Verdict, d.Delete.Reason)
	}
	// db1: three datastores (home first), PowerMax disks on 3 devices, NFS with none.
	vm, err := s.VM(ctx, "vc-a", "db1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range vm.Datastores {
		got = append(got, fmt.Sprintf("%s:%v:%d:%s", x.Name, x.Home, len(x.NAAs), x.NotSAN))
	}
	if want := "DS-SOLO:true:1:,DS-SPAN:false:2:,NFS-1:false:0:"; strings.Join(got, ",") != want {
		t.Errorf("db1 datastores %s, want %s", strings.Join(got, ","), want)
	}
	if vm.Datastores[1].NAAs[0] != head {
		t.Errorf("DS-SPAN head first: %v", vm.Datastores[1].NAAs)
	}
	devs := map[string]bool{}
	for _, r := range vm.Paths {
		devs[r.NAA] = true
	}
	if len(devs) != 3 || !devs[ext] {
		t.Errorf("db1 path devices %v, want solo, head and extent", devs)
	}
	// Reclaim: the idle NFS datastores are not SAN; the idle span is one item that names both devices.
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var nfs, span int
	for _, it := range rc.Items {
		switch {
		case it.Name == "NFS-1" || it.Name == "VSAN":
			t.Errorf("%s has VMs: %+v", it.Name, it)
		case it.Name == "NFS-IDLE" && it.Where == "vc-b":
			nfs++
			if !strings.Contains(it.Detail, "not on a SAN device") || strings.Contains(it.Reason, "then unmask") {
				t.Errorf("NFS reclaim %q %q", it.Detail, it.Reason)
			}
		case strings.Contains(it.Name, "DS-E2"):
			span++
			if !strings.Contains(it.Reason, "spans 2 devices") {
				t.Errorf("span reclaim %q", it.Reason)
			}
		case it.Ref == empty2:
			t.Errorf("an extent listed on its own: %+v", it)
		}
	}
	if nfs != 1 || span != 1 {
		t.Errorf("reclaim: %d idle NFS (vc-b), %d spans; want 1 and 1", nfs, span)
	}
}

// "Datastore not seen by every host of the cluster" covers a VM's data disk
// datastore and every extent, not only its home datastore's head device.
func TestClusterPartialSecondDatastore(t *testing.T) {
	const p = "naa.600009700001200000015330303043"
	home, data, ext := p+"01", p+"02", p+"03"
	e := &kuparashit.Export{VC: "vc-a",
		ESX: map[string]kuparashit.Host{
			"esx1": {PWWNs: []string{"20:00:00:25:b5:00:00:01"}, LUNs: []string{home, data, ext}, Cluster: "CL"},
			"esx2": {PWWNs: []string{"20:00:00:25:b5:00:00:02"}, LUNs: []string{home, data}, Cluster: "CL"}, // misses the extent
		},
		VMs: map[string]kuparashit.VM{"db1": {Hostname: "esx1", Datastore: "DS-HOME", Datastores: []string{"DS-HOME", "DS-DATA"}}},
		DS: map[string]kuparashit.Datastore{
			"DS-HOME": {NAA: home},
			"DS-DATA": {NAA: data, Extents: []string{data, ext}},
		}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fs, err := s.Findings(context.Background(), "cluster_datastore_partial")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].Object != "vc-a/CL/DS-DATA" || !strings.Contains(strings.Join(fs[0].Refs, " "), ext) || !strings.Contains(fs[0].Detail, "esx2") {
		t.Errorf("findings %+v", fs)
	}
}

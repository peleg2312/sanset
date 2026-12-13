package ocp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestHelpers(t *testing.T) {
	if got := PowerMaxNAA("000120000001", "00001"); got != "naa.60000970000120000001533030303031" {
		t.Errorf("naa %s", got)
	}
	if got := PowerMaxNAA("000197900704", "0017c"); got != "naa.60000970000197900704533030313743" {
		t.Errorf("naa %s (device id is upper-case ASCII)", got)
	}
	if got := WWIDToNAA("360000970000120000001533030303032"); got != "naa.60000970000120000001533030303032" {
		t.Errorf("wwid %s", got)
	}
	for q, want := range map[string]int64{"100Gi": 100 << 30, "50G": 50e9, "1Ti": 1 << 40, "512": 512, "x": 0} {
		if got := parseQuantity(q); got != want {
			t.Errorf("%s: %d want %d", q, got, want)
		}
	}
}

func fakeAPI(t *testing.T, empty ...*atomic.Bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(empty) > 0 && empty[0].Load() && r.URL.Path == "/api/v1/persistentvolumes" {
			w.Write([]byte(`{"items":[]}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer sa-token" || r.Method != http.MethodGet {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/api/v1/persistentvolumes" && r.URL.Query().Get("limit") == "1" { // the liveness check
			w.Write([]byte(`{"metadata":{"continue":"x","remainingItemCount":7},"items":[{"metadata":{"name":"pvc-a"}}]}`))
			return
		}
		if r.URL.Path != "/version" && r.URL.Query().Get("limit") != "500" {
			t.Errorf("unpaged list %s", r.URL)
		}
		if r.URL.Path == "/api/v1/pods" && r.URL.Query().Get("fieldSelector") != PodFieldSelector {
			t.Errorf("pods listed with finished ones %s", r.URL)
		}
		f := map[string]string{"/api/v1/persistentvolumes": "pvs-1.json", "/api/v1/pods": "pods.json", "/version": ""}[r.URL.Path]
		if r.URL.Path == "/api/v1/persistentvolumes" && r.URL.Query().Get("continue") == "page2" {
			f = "pvs-2.json"
		}
		if r.URL.Path == "/apis/storage.k8s.io/v1/storageclasses" {
			w.Write([]byte(`{"items":[{"metadata":{"name":"ontap-san-nvme"},"provisioner":"csi.trident.netapp.io","parameters":{"backendType":"ontap-san"}}]}`))
			return
		}
		if f == "" {
			w.Write([]byte(`{"gitVersion":"v1.31.6"}`))
			return
		}
		b, _ := os.ReadFile(filepath.Join("testdata", f))
		w.Write(b)
	}))
}

func source(t *testing.T, url string) config.Source {
	tok := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tok, []byte("sa-token\n"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: ocp-prod, type: openshift, url: https://api.ocp, password_file: " + tok + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Sources[0]
	s.URL = url
	return s
}

func TestCycle(t *testing.T) {
	srv := fakeAPI(t)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	dir := t.TempDir()
	col := NewCollector(c, dir)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inv := r.Inventory
	if inv == nil || len(inv.PVs) != 8 || inv.Pods != 5 {
		t.Fatalf("inventory %+v", inv)
	}
	by := map[string]PV{}
	for _, pv := range inv.PVs {
		by[pv.Name] = pv
	}
	if p := by["pvc-pmax-1"]; p.NAA != "naa.60000970000120000001533030303031" || p.Claim != "billing/db-data" || strings.Join(p.Pods, ",") != "billing/db-0" || p.SizeBytes != 100<<30 {
		t.Errorf("pmax %+v", p)
	}
	if p := by["pvc-pflex-1"]; p.PFSystem != "7b2f7c3a3fa1e00f" || p.PFVolume != "4a1b3c2d00000006" || strings.Join(p.Pods, ",") != "web/web-1" {
		t.Errorf("pflex %+v (finished pods and other namespaces must not count)", p)
	}
	if p := by["pvc-pflex-old2"]; len(p.Pods) != 0 {
		t.Errorf("released PV with the same claim got the pods: %+v", p)
	}
	if p := by["pvc-scratch"]; strings.Join(p.Pods, ",") != "billing/eph-0" {
		t.Errorf("generic ephemeral volume pod not linked: %+v", p)
	}
	if p := by["pvc-pflex-old"]; p.PFSystem != "" || p.PFVolume != "ecdbd5bd0000000a" {
		t.Errorf("old pflex handle %+v", p)
	}
	if p := by["pv-static-fc"]; p.NAA != "naa.60000970000120000001533030303032" {
		t.Errorf("fc %+v", p)
	}
	if p := by["pvc-nfs-1"]; p.NAA != "" || p.PFVolume != "" || p.ONTAPVolume != "trident_pvc_1234" || p.Protocol != "file" {
		t.Errorf("trident nfs %+v", p)
	}
	if p := by["pvc-nvme-1"]; p.ONTAPVolume != "trident_pvc_5f2e9c1a_7b3d_4e8f_9a01_23456789abcd" || p.Protocol != "block" || p.NAA != "" {
		t.Errorf("trident nvme %+v", p)
	}
	if saved, _ := LoadDir(dir); len(saved) != 1 {
		t.Error("not saved")
	}
	if r.Pull.Calls != 5 {
		t.Errorf("calls %d, want 5 (storage classes, two PV pages, one pod page, nodes)", r.Pull.Calls)
	}
	// Five minutes later: counts, and one call (one PV) to see the cluster
	// answers and the PV count is the same.
	r, err = col.Cycle(context.Background(), time.Now().Add(5*time.Minute))
	if err != nil || r.Pull.Calls != 1 || len(r.State) == 0 || r.Inventory != nil {
		t.Errorf("second cycle: calls %d state %d err %v", r.Pull.Calls, len(r.State), err)
	}
}

func TestProbe(t *testing.T) {
	srv := fakeAPI(t)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if r.Err != "" || r.Version != "v1.31.6" || r.Notes["driver csi-powermax.dellemc.com"] != "1 PVs, 1 resolved to a device" {
		t.Errorf("%+v", r)
	}
}

// An expired continue token (410 Gone) restarts the list once, without
// counting the first page twice.
func TestListRestartsOnGone(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	gone := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone && r.URL.Query().Get("continue") == "page2" {
			gone = false
			http.Error(w, `{"kind":"Status","code":410,"reason":"Expired"}`, http.StatusGone)
			return
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	r, err := NewCollector(c, t.TempDir()).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Inventory.PVs) != 8 {
		t.Fatalf("%d PVs after restart, want 8", len(r.Inventory.PVs))
	}
}

func proxyTo(base string, w http.ResponseWriter, r *http.Request) {
	req, _ := http.NewRequest(r.Method, base+r.URL.RequestURI(), nil)
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

// 0 PVs keeps the last good inventory (in memory and saved) until it repeats
// three reads in a row.
func TestZeroPVsKeepLastGood(t *testing.T) {
	var empty atomic.Bool
	srv := fakeAPI(t, &empty)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	dir := t.TempDir()
	now := time.Now()
	if _, err := NewCollector(c, dir).Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, dir) // restart: only the saved file is known
	empty.Store(true)
	for i := 1; i <= 3; i++ {
		now = now.Add(5 * time.Minute)
		r, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		saved, _ := LoadDir(dir)
		want := 8
		if i == 3 {
			want = 0
		}
		if r.Pull.Objects != want || len(saved[0].PVs) != want {
			t.Fatalf("read %d: objects %d saved %d, want %d", i, r.Pull.Objects, len(saved[0].PVs), want)
		}
	}
}

// Handles as csi-powermax and csi-powerflex write them (their parseCsiID /
// getSystemIDFromCsiVolumeID): SRDF Metro and replicated PowerMax volumes
// carry "array:remote-dev:remote"; a PowerFlex system may be named.
func TestResolveHandles(t *testing.T) {
	for _, tc := range []struct {
		driver, handle            string
		naa, remote, pfSys, pfVol string
	}{
		{"csi-powermax.dellemc.com", "csi-ocp1-pmax-9e954fcdfa-000120000001-00001", "naa.60000970000120000001533030303031", "", "", ""},
		{"csi-powermax.dellemc.com", "csi-CSM-csivol-ec3aee840e-000120001688-007B1", "naa.60000970000120001688533030374231", "", "", ""},
		// Metro / SRDF: local array and device first.
		{"csi-powermax.dellemc.com", "csi-ocp1-pmax-9e954fcdfa-000120000001:000120000002-0012A:0034B", "naa.60000970000120000001533030313241", "naa.60000970000120000002533030333442", "", ""},
		// Local handle with no remote device yet.
		{"csi-powermax.dellemc.com", "csi-ocp1-pmax-9e954fcdfa-000120000001:000120000002-0012A:", "naa.60000970000120000001533030313241", "", "", ""},
		// File system (NFS) handles have no device.
		{"csi-powermax.dellemc.com", "csi-ABC-pmax-448c258b72-ns1-nsx-000120000549-649112ce-742b-b93a-abcd-026048200208", "", "", "", ""},
		{"csi-vxflexos.dellemc.com", "7b2f7c3a3fa1e00f-4a1b3c2d00000006", "", "", "7b2f7c3a3fa1e00f", "4a1b3c2d00000006"},
		{"csi-vxflexos.dellemc.com", "ECDBD5BD0000000A", "", "", "", "ecdbd5bd0000000a"},
		// System named in the driver secret: matched by volume id alone.
		{"csi-vxflexos.dellemc.com", "pflex-prod-01-4a1b3c2d00000006", "", "", "", "4a1b3c2d00000006"},
		// NFS on PowerFlex: "system/fs id", no block volume.
		{"csi-vxflexos.dellemc.com", "7b2f7c3a3fa1e00f/64a3f9e0-1c2b-4d5e-8f90-123456789abc", "", "", "", ""},
	} {
		pv := PV{Driver: tc.driver, Handle: tc.handle}
		Resolve(&pv, nil)
		if pv.NAA != tc.naa || pv.RemoteNAA != tc.remote || pv.PFSystem != tc.pfSys || pv.PFVolume != tc.pfVol {
			t.Errorf("%s: got naa %q remote %q pf %q/%q, want %q %q %q/%q", tc.handle, pv.NAA, pv.RemoteNAA, pv.PFSystem, pv.PFVolume, tc.naa, tc.remote, tc.pfSys, tc.pfVol)
		}
	}
}

// A Linux SCSI WWID for an NAA 5 (16 hex) device is "3" + 16 hex = 17
// characters; it was rejected as no device.
func TestWWIDToNAANaa5(t *testing.T) {
	for _, in := range []string{"35000c500a1b2c3d4", "scsi-35000c500a1b2c3d4", "35000C500A1B2C3D4", "naa.5000c500a1b2c3d4", "5000c500a1b2c3d4"} {
		if got := WWIDToNAA(in); got != "naa.5000c500a1b2c3d4" {
			t.Errorf("%q: %q", in, got)
		}
	}
}

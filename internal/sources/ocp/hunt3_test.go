package ocp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Volume handles and attributes as the site's drivers write them.
func TestResolveSiteHandles(t *testing.T) {
	const naa1 = "naa.60000970000120000001533030303031"
	const naa2 = "naa.60000970000120000002533030303041" // device 0000A on array ...002
	san := pvHints{class: storageClass{Parameters: map[string]string{"backendType": "ontap-san"}}}
	nas := pvHints{class: storageClass{Parameters: map[string]string{"backendType": "ontap-nas"}}}
	for _, tc := range []struct {
		name, driver, handle string
		attrs                map[string]string
		h                    pvHints
		naa, remote          string
		pfSys, pfVol         string
		ontap, proto         string
		unresolved           string
	}{
		{name: "powermax", driver: "csi-powermax.dellemc.com", handle: "csi-ocp1-pmax-9e954fcdfa-000120000001-00001", naa: naa1},
		{name: "powermax lower-case device", driver: "csi-powermax.dellemc.com", handle: "csi-ocp1-pmax-db-000120000002-0000a", naa: naa2},
		{name: "powermax metro", driver: "csi-powermax.dellemc.com", handle: "csi-ocp1-pmax-db-000120000001:000120000002-00001:0000A", naa: naa1, remote: naa2},
		{name: "powermax metro no remote dev", driver: "csi-powermax.dellemc.com", handle: "csi-ocp1-pmax-db-000120000001:000120000002-00001:", naa: naa1},
		{name: "powermax driver alias", driver: "powermax.emc.dell.com", handle: "csi-k8s-x-000120000001-00001", naa: naa1},
		{name: "powermax renamed driver", driver: "csi-pmax-prod.example.local", handle: "csi-k8s-x-000120000001-00001", naa: naa1},
		{name: "powermax nfs (no device)", driver: "csi-powermax.dellemc.com", handle: "nfs-fs1-000120000001-6512a3f0b1c2", unresolved: "PowerMax"},
		{name: "powerflex system id", driver: "csi-vxflexos.dellemc.com", handle: "7B2F7C3A3FA1E00F-4A1B3C2D00000006", pfSys: "7b2f7c3a3fa1e00f", pfVol: "4a1b3c2d00000006"},
		{name: "powerflex system name", driver: "csi-vxflexos.dellemc.com", handle: "pflex-dc1-a-4a1b3c2d00000006", pfVol: "4a1b3c2d00000006"},
		{name: "powerflex bare id", driver: "csi-vxflexos.dellemc.com", handle: "4a1b3c2d00000006", pfVol: "4a1b3c2d00000006"},
		{name: "powerflex new driver name", driver: "csi-powerflex.dellemc.com", handle: "7b2f7c3a3fa1e00f-4a1b3c2d00000006", pfSys: "7b2f7c3a3fa1e00f", pfVol: "4a1b3c2d00000006"},
		{name: "powerflex nfs", driver: "csi-vxflexos.dellemc.com", handle: "7b2f7c3a3fa1e00f/64d1f0aa-1111/nfs"},
		{name: "powerflex garbage", driver: "csi-vxflexos.dellemc.com", handle: "vol-1", unresolved: "PowerFlex"},
		{name: "trident nvme", driver: "csi.trident.netapp.io", handle: "pvc-1", attrs: map[string]string{"internalName": "trident_pvc_1", "protocol": "block"}, ontap: "trident_pvc_1", proto: "block"},
		{name: "trident protocol upper", driver: "csi.trident.netapp.io", handle: "pvc-1", attrs: map[string]string{"internalName": "trident_pvc_1", "protocol": "Block"}, ontap: "trident_pvc_1", proto: "block"},
		{name: "trident no protocol, san class", driver: "csi.trident.netapp.io", handle: "pvc-1", attrs: map[string]string{"internalName": "trident_pvc_1"}, h: san, ontap: "trident_pvc_1", proto: "block"},
		{name: "trident no protocol, nas class", driver: "csi.trident.netapp.io", handle: "pvc-1", attrs: map[string]string{"internalName": "trident_pvc_1"}, h: nas, ontap: "trident_pvc_1", proto: "file"},
		{name: "trident no protocol, raw block", driver: "csi.trident.netapp.io", handle: "pvc-1", attrs: map[string]string{"internalName": "trident_pvc_1"}, h: pvHints{volumeMode: "Block"}, ontap: "trident_pvc_1", proto: "block"},
		{name: "trident no protocol, nfs mount", driver: "csi.trident.netapp.io", handle: "pvc-1", attrs: map[string]string{"internalName": "trident_pvc_1"}, h: pvHints{nfs: true, fsType: "ext4"}, ontap: "trident_pvc_1", proto: "file"},
		{name: "trident no attributes", driver: "csi.trident.netapp.io", handle: "pvc-5f2e9c1a-7b3d", h: san, ontap: "trident_pvc_5f2e9c1a_7b3d", proto: "block"},
		{name: "trident custom prefix", driver: "csi.trident.netapp.io", handle: "pvc-5f2e", h: pvHints{class: storageClass{Parameters: map[string]string{"backendType": "ontap-san", "storagePrefix": "ocp1_"}}}, ontap: "ocp1_pvc_5f2e", proto: "block"},
		{name: "trident no name at all", driver: "csi.trident.netapp.io", handle: "import-1", h: san, proto: "block", unresolved: "Trident SAN"},
		{name: "nfs csi", driver: "nfs.csi.k8s.io", handle: "nas01#/export#pv1"},
	} {
		pv := PV{Name: "pv", Driver: tc.driver, Handle: tc.handle}
		kind := resolve(&pv, tc.attrs, tc.h)
		if pv.NAA != tc.naa || pv.RemoteNAA != tc.remote || pv.PFSystem != tc.pfSys || pv.PFVolume != tc.pfVol ||
			pv.ONTAPVolume != tc.ontap || pv.Protocol != tc.proto || kind != tc.unresolved {
			t.Errorf("%s: %+v unresolved %q", tc.name, pv, kind)
		}
	}
}

// A Released PV whose claim is gone keeps no pod: a pod naming that claim
// waits for a new PV.
func TestReleasedPVGetsNoPods(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/persistentvolumes":
			fmt.Fprint(w, `{"items":[
{"metadata":{"name":"pv-old"},"spec":{"claimRef":{"namespace":"a","name":"data"},"csi":{"driver":"csi-powermax.dellemc.com","volumeHandle":"csi-x-000120000001-00001"}},"status":{"phase":"Released"}},
{"metadata":{"name":"pv-failed"},"spec":{"claimRef":{"namespace":"a","name":"logs"}},"status":{"phase":"Failed"}}]}`)
		case "/api/v1/pods":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"p","namespace":"a"},"spec":{"volumes":[{"name":"v","persistentVolumeClaim":{"claimName":"data"}},{"name":"w","persistentVolumeClaim":{"claimName":"logs"}}]},"status":{"phase":"Pending"}}]}`)
		default:
			fmt.Fprint(w, `{"items":[]}`)
		}
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	inv, err := c.ReadInventory(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, pv := range inv.PVs {
		if len(pv.Pods) > 0 {
			t.Errorf("%s (%s) got pods %v", pv.Name, pv.Phase, pv.Pods)
		}
	}
}

// Every continue token expires again and again: the list goes on with
// the fresh token MaxExpired times, starts over once, then stops. Never a
// call per page up to MaxPages.
func TestListGoneStormBounded(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/v1/persistentvolumes" {
			fmt.Fprint(w, `{"items":[]}`)
			return
		}
		if c := r.URL.Query().Get("continue"); c != "" {
			w.WriteHeader(http.StatusGone)
			fmt.Fprintf(w, `{"kind":"Status","metadata":{"continue":"%s-x"},"reason":"Expired","code":410}`, c)
			return
		}
		fmt.Fprint(w, `{"metadata":{"continue":"t"},"items":[{"metadata":{"name":"pv-a"}}]}`)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	_, err := c.ReadInventory(context.Background(), time.Now())
	if err == nil || calls.Load() > 1+MaxExpired+4 {
		t.Errorf("err %v after %d calls", err, calls.Load())
	}
}

// API Priority and Fairness: a 429 with Retry-After is waited out, then
// the same page is asked again once (no retry storm).
func TestListHonoursRetryAfter(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	var busy, pv atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/persistentvolumes" && r.URL.Query().Get("continue") == "page2" {
			if pv.Add(1) == 1 {
				busy.Add(1)
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"kind":"Status","message":"Too many requests, please try again later.","reason":"TooManyRequests","code":429}`)
				return
			}
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	t0 := time.Now()
	inv, err := c.ReadInventory(context.Background(), time.Now())
	if err != nil || len(inv.PVs) != 8 {
		t.Fatalf("err %v", err)
	}
	if d := time.Since(t0); d < 900*time.Millisecond || pv.Load() != 2 || busy.Load() != 1 {
		t.Errorf("took %v, page 2 asked %d times", d, pv.Load())
	}
}

// Between hourly reads one small call shows a cluster gone or a token
// expired at once: the cycle fails with no progress, the inventory stays.
func TestCycleLivenessFailsWithReason(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	var deny atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if deny.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"kind":"Status","message":"Unauthorized","reason":"Unauthorized","code":401}`)
			return
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	deny.Store(true)
	r, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
	if err == nil || r.Pull.OK || r.Pull.Progress != 0 || r.Pull.Objects != 8 || col.inv == nil {
		t.Errorf("token expired: err %v pull %+v", err, r.Pull)
	}
}

// A PV count that changed (liveness check) reads the inventory again after
// RecheckAfter, not at the hour.
func TestCycleRereadsOnCountChange(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	var more atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if more.Load() && r.URL.Query().Get("limit") == "1" {
			fmt.Fprint(w, `{"metadata":{"continue":"x","remainingItemCount":9},"items":[{}]}`)
			return
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	col.Cycle(context.Background(), now)
	more.Store(true)
	if r, _ := col.Cycle(context.Background(), now.Add(5*time.Minute)); r.Pull.Calls != 1 {
		t.Errorf("re-read before RecheckAfter: %d calls", r.Pull.Calls)
	}
	if r, _ := col.Cycle(context.Background(), now.Add(RecheckAfter)); r.Pull.Calls < 4 {
		t.Errorf("count changed, no re-read: %d calls", r.Pull.Calls)
	}
}

// Thanos down or partial: the inventory cycle is fine and its Warn says why.
func TestCyclePVCWarn(t *testing.T) {
	srv := fakeAPI(t)
	defer srv.Close()
	mode := "partial"
	th := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "down":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "timeout":
			fmt.Fprint(w, `{"status":"error","errorType":"timeout","error":"query timed out in expression evaluation"}`)
		default:
			fmt.Fprint(w, `{"status":"success","warnings":["No StoreAPIs matched for this query"],"data":{"resultType":"vector","result":[{"metric":{"namespace":"a","persistentvolumeclaim":"b"},"value":[1700000000,"10"]}]}}`)
		}
	}))
	defer th.Close()
	src := source(t, srv.URL)
	src.OCP.ThanosURL = th.URL
	src.Budget.Retries = new(int)
	c, _ := New(src, nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil || len(r.Perf) != 2 || !strings.Contains(r.Pull.Warn, "partly") {
		t.Errorf("partial: err %v perf %d warn %q", err, len(r.Perf), r.Pull.Warn)
	}
	for i, m := range []string{"down", "timeout"} {
		mode = m
		r, err = col.Cycle(context.Background(), now.Add(time.Duration(i+1)*PVCStatsEvery))
		if err != nil || !r.Pull.OK || !strings.Contains(r.Pull.Warn, "PVC fullness not read") {
			t.Errorf("%s: err %v warn %q", m, err, r.Pull.Warn)
		}
	}
	if !strings.Contains(col.pvcErr, "timed out") {
		t.Errorf("timeout reason %q", col.pvcErr)
	}
}

// A damaged saved file loses that cluster only, never the whole load.
func TestLoadDirSkipsDamaged(t *testing.T) {
	dir := t.TempDir()
	(&Inventory{Cluster: "good"}).Save(dir)
	os.WriteFile(filepath.Join(dir, "ocp-bad.json"), []byte(`{"cluster":"bad","pvs":[`), 0o600)
	os.WriteFile(filepath.Join(dir, "ocp-empty.json"), nil, 0o600)
	got, err := LoadDir(dir)
	if err != nil || len(got) != 1 || got[0].Cluster != "good" {
		t.Errorf("%v %v", got, err)
	}
}

// The probe says why in plain words when the token is refused.
func TestProbeSaysWhy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			fmt.Fprint(w, `{"gitVersion":"v1.29.8"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"kind":"Status","message":"persistentvolumes is forbidden: User \"system:serviceaccount:sanset:reader\" cannot list resource \"persistentvolumes\"","reason":"Forbidden","code":403}`)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if r.Err == "" || !strings.Contains(r.Notes["why"], "403") || !strings.Contains(r.Notes["why"], "cannot list resource") {
		t.Errorf("why %q err %q", r.Notes["why"], r.Err)
	}
}

// One Thanos for several clusters: the selector narrows both queries.
func TestPVCQuerySelectorTrim(t *testing.T) {
	if q := PVCQuery("sanset_pvc_used_bytes", ""); q != PVCQueries["sanset_pvc_used_bytes"] {
		t.Errorf("no selector: %s", q)
	}
	for _, sel := range []string{`cluster="ocp-1"`, ` {cluster="ocp-1"} `} {
		if q := PVCQuery("sanset_pvc_capacity_bytes", sel); q != strings.Replace(PVCQueries["sanset_pvc_capacity_bytes"], "_bytes)", `_bytes{cluster="ocp-1"})`, 1) {
			t.Errorf("%q: %s", sel, q)
		}
	}
}

// Pods refused at the hourly read: every cycle until the next read says so,
// not only the read's own cycle.
func TestPodsWarnLastsTheHour(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/pods" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind":"Status","message":"pods is forbidden","code":403}`)
			return
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	for i := range 2 {
		r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
		if err != nil || !strings.Contains(r.Pull.Warn, "pods cannot be listed (the account is signed in but has no permission for this (HTTP 403)") {
			t.Errorf("cycle %d: err %v warn %q", i, err, r.Pull.Warn)
		}
	}
}

// Pods refused on the first read ever: the inventory says its pods are
// unread (the page must not call every claim unused).
func TestPodsNeverReadMarked(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/pods" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	dir := t.TempDir()
	r, err := NewCollector(c, dir).Cycle(context.Background(), time.Now())
	if err != nil || r.Inventory == nil || !r.Inventory.PodsUnread {
		t.Fatalf("err %v inv %+v", err, r.Inventory)
	}
	if saved, _ := LoadDir(dir); len(saved) != 1 || !saved[0].PodsUnread {
		t.Error("PodsUnread not saved")
	}
}

// ontap-san-economy: internalName is the LUN name inside a shared FlexVol,
// so it is kept as ONTAPLUN and not as the FlexVol.
func TestResolveTridentEconomy(t *testing.T) {
	eco := pvHints{class: storageClass{Parameters: map[string]string{"backendType": "ontap-san-economy"}}}
	pv := PV{Name: "pv", Driver: "csi.trident.netapp.io", Handle: "pvc-1"}
	if kind := resolve(&pv, map[string]string{"internalName": "trident_lun_pool_x_ABC:trident_pvc_1"}, eco); kind != "" ||
		pv.ONTAPVolume != "" || pv.ONTAPLUN != "trident_lun_pool_x_ABC:trident_pvc_1" || pv.Protocol != "block" {
		t.Errorf("economy %+v kind %q", pv, kind)
	}
	pv = PV{Name: "pv", Driver: "csi.trident.netapp.io", Handle: "pvc-1"}
	if kind := resolve(&pv, nil, eco); kind != "Trident SAN" || pv.ONTAPLUN != "" {
		t.Errorf("economy without name %+v kind %q", pv, kind)
	}
}

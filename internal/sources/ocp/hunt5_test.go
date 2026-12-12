package ocp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A node list that fails once (503) must not drop the nodes of the last
// good read: the inventory hash would flip twice and every PowerFlex SDC
// would be unmatched for an hour. A refused list (403) is still empty.
func TestNodesKeptOnTransientFailure(t *testing.T) {
	var nodeCode atomic.Int32
	nodeCode.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/nodes" {
			if c := int(nodeCode.Load()); c != 200 {
				w.WriteHeader(c)
				fmt.Fprint(w, `{"kind":"Status","code":`+fmt.Sprint(c)+`}`)
				return
			}
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"w1"},"status":{"addresses":[{"type":"InternalIP","address":"10.0.0.1"}]}}]}`)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	}))
	defer srv.Close()
	src := source(t, srv.URL)
	src.Budget.Retries = new(int)
	c, _ := New(src, nil)
	now := time.Now()
	inv, err := c.ReadInventory(context.Background(), now)
	if err != nil || len(inv.Nodes) != 1 {
		t.Fatalf("first read: %v %+v", err, inv.Nodes)
	}
	c.nodesAt = now.Add(-2 * time.Hour) // the hour is up
	nodeCode.Store(503)
	inv, _ = c.ReadInventory(context.Background(), now)
	if len(inv.Nodes) != 1 {
		t.Errorf("a 503 on the node list dropped the nodes: %+v", inv.Nodes)
	}
	// Failing for longer than the keep time: the old nodes are not trusted forever.
	c.nodesAt = now.Add(-nodesKeepFor - time.Minute)
	inv, _ = c.ReadInventory(context.Background(), now)
	if len(inv.Nodes) != 0 {
		t.Errorf("nodes kept past %v of failures: %+v", nodesKeepFor, inv.Nodes)
	}
	// Forbidden: the cluster says no; the nodes are empty from then on.
	nodeCode.Store(200)
	c.nodesAt = now.Add(-2 * time.Hour)
	if inv, _ = c.ReadInventory(context.Background(), now); len(inv.Nodes) != 1 {
		t.Fatalf("recovered list: %+v", inv.Nodes)
	}
	c.nodesAt = now.Add(-2 * time.Hour)
	nodeCode.Store(403)
	inv, _ = c.ReadInventory(context.Background(), now)
	if len(inv.Nodes) != 0 {
		t.Errorf("403 kept nodes: %+v", inv.Nodes)
	}
}

// A kind of PV whose last volume was deleted reads 0, it does not vanish.
func TestPVCountKindsStayAtZero(t *testing.T) {
	var gone atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/persistentvolumes" && !gone.Load() && r.URL.Query().Get("limit") == "500" {
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"a"},"spec":{"csi":{"driver":"csi-powermax.dellemc.com","volumeHandle":"csi-x-000120000001-00001"}},"status":{"phase":"Bound"}},
{"metadata":{"name":"b"},"spec":{"csi":{"driver":"other","volumeHandle":"x"}},"status":{"phase":"Bound"}}]}`)
			return
		}
		if r.URL.Path == "/api/v1/persistentvolumes" && r.URL.Query().Get("limit") == "500" {
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"b"},"spec":{"csi":{"driver":"other","volumeHandle":"x"}},"status":{"phase":"Bound"}}]}`)
			return
		}
		if r.URL.Path == "/api/v1/persistentvolumes" { // liveness: count changed
			fmt.Fprint(w, `{"metadata":{"remainingItemCount":0},"items":[{"metadata":{"name":"b"}}]}`)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, "")
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	val := func(r Result, kind string) float64 {
		for _, s := range r.State {
			for _, l := range s.Labels {
				if l.Name == "device" && l.Value == kind {
					return s.Value
				}
			}
		}
		return -1
	}
	if val(r, "san_lun") != 1 {
		t.Fatalf("san_lun %v", val(r, "san_lun"))
	}
	gone.Store(true)
	r, err = col.Cycle(context.Background(), now.Add(RecheckAfter+time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if v := val(r, "san_lun"); v != 0 {
		t.Errorf("san_lun after its last PV went: %v, want 0", v)
	}
}

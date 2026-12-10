package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

func TestFaultMDSNPV(t *testing.T) {
	e := New(Small, 1)
	last := Small.Switches - 1
	if b := mdsAsk(t, e.MDS(last), "cli_show", "show flogi database"); !bytes.Contains(b, []byte(`"200"`)) {
		t.Fatalf("default FLOGI answer: %s", b)
	}
	e = New(Small, 1)
	if err := e.SetFaults(FaultMDSNPV); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"cli_show", "cli_show_ascii"} {
		if b := mdsAsk(t, e.MDS(last), typ, "show flogi database"); !bytes.Contains(b, []byte("Invalid command")) {
			t.Errorf("%s FLOGI not refused: %s", typ, b)
		}
	}
	if b := mdsAsk(t, e.MDS(0), "cli_show", "show flogi database"); bytes.Contains(b, []byte("Invalid command")) {
		t.Error("NPV mode hit another switch")
	}
	// The collector keeps the NPV switch: ports saved, no failed cycle.
	srv := httptest.NewServer(e.MDS(last))
	defer srv.Close()
	r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("NPV switch failed the cycle: %v", err)
	}
	if r.Inventory == nil || len(r.Inventory.Ports) == 0 || len(r.Inventory.Logins) != 0 {
		t.Fatalf("inventory %+v", r.Inventory)
	}
	if r.Inventory.FlogiState != mds.FlogiNPV || r.Inventory.FlogiWhy == "" {
		t.Fatalf("FlogiState %q why %q, want npv", r.Inventory.FlogiState, r.Inventory.FlogiWhy)
	}
}

func TestMDSFlogiStateRead(t *testing.T) {
	e := New(Small, 1)
	srv := httptest.NewServer(e.MDS(0))
	defer srv.Close()
	r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
	if err != nil || r.Inventory == nil || r.Inventory.FlogiState != mds.FlogiRead || r.Inventory.FlogiWhy != "" {
		t.Fatalf("err %v inventory %+v", err, r.Inventory)
	}
}

func TestFaultMDSCounterWindows(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSCounterWindows); err != nil {
		t.Fatal(err)
	}
	if b := mdsAsk(t, e.MDS(2), "cli_show", "show interface counters detailed"); !bytes.Contains(b, []byte("tx_wait_unavailable_1s")) {
		t.Fatal("no windowed TxWait figures in the answer")
	}
	srv := httptest.NewServer(e.MDS(2))
	defer srv.Close()
	r, _ := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
	n := 0
	for _, s := range r.Samples {
		if s.Name == "sanset_mds_port_txwait_total" {
			n++
		}
	}
	if n == 0 {
		t.Fatal("no TxWait series")
	}
	// The TxWait totals are the same as without the percentages next to them.
	b1 := mdsAsk(t, e.MDS(2), "cli_show", "show interface counters detailed")
	for name, f := range mds.ParseInterfaces(decodeBody(t, b1)) {
		v1, _ := f.Counters()
		bare := &mds.Iface{Port: f.Port, Fields: map[string]any{}}
		for k, v := range f.Fields {
			if !strings.Contains(k, "_unavailable_") {
				bare.Fields[k] = v
			}
		}
		v0, _ := bare.Counters()
		for _, m := range []string{"sanset_mds_port_txwait_total", "sanset_mds_port_rxwait_total"} {
			if v1[m] != v0[m] {
				t.Fatalf("%s: %s %v, want %v (percentages added in)", name, m, v1[m], v0[m])
			}
		}
	}
}

func TestFaultMDSPSUAbsent(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSPSUAbsent); err != nil {
		t.Fatal(err)
	}
	b := mdsAsk(t, e.MDS(0), "cli_show", "show environment")
	if !bytes.Contains(b, []byte("Absent")) || !bytes.Contains(b, []byte("N/A")) {
		t.Fatalf("no empty PSU bay or sensor without reading: %s", b)
	}
	_, power, temps := mds.ParseEnvironment(decodeBody(t, b))
	for _, p := range power {
		if !p.OK {
			t.Errorf("empty bay read as a fault: %+v", p)
		}
	}
	for _, x := range temps {
		if x.Celsius == 0 {
			t.Errorf("sensor without reading read as 0 degrees: %+v", x)
		}
	}
}

func TestFaultMDSFlowsLarge(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSFlowsLarge); err != nil {
		t.Fatal(err)
	}
	both := "show analytics query 'select port from fc-scsi.scsi_initiator_it_flow' ;show analytics query 'select port from fc-scsi.scsi_target_it_flow'"
	if b := mdsAsk(t, e.MDS(0), "cli_show_ascii", both); !bytes.Contains(b, []byte("too large")) {
		t.Fatalf("joined flow queries not refused: %s", b)
	}
	// The collector reads each side alone and still gets flows.
	srv := httptest.NewServer(e.MDS(0))
	defer srv.Close()
	col := mdsCollector(t, srv.URL)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil && strings.Contains(err.Error(), "too large") {
		t.Fatalf("cycle failed on the large flow answer: %v", err)
	}
	if r.Inventory == nil || len(r.Inventory.AnalyticsPorts) == 0 {
		t.Skip("switch 0 has no analytics ports in this estate")
	}
	n := 0
	for _, s := range r.Samples {
		if s.Name == "sanset_mds_flow_read_ios_total" {
			n++
		}
	}
	if n == 0 {
		t.Fatal("no flow series with mds-flows-large")
	}
}

// decodeBody returns the body of a one-command NX-API JSON answer.
func decodeBody(t *testing.T, b []byte) any {
	t.Helper()
	var a struct {
		API struct {
			Outputs struct {
				Output struct {
					Body any `json:"body"`
				} `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	return a.API.Outputs.Output.Body
}

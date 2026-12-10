package sim

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// mdsBody asks switch 0 one command and returns its decoded body.
func mdsBody(t *testing.T, e *Estate, cmd string) any {
	t.Helper()
	var r struct {
		InsAPI struct {
			Outputs struct {
				Output struct {
					Body any `json:"body"`
				} `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	if err := json.Unmarshal(mdsAsk(t, e.MDS(0), "cli_show", cmd), &r); err != nil {
		t.Fatal(err)
	}
	return r.InsAPI.Outputs.Output.Body
}

func TestFaultMDSCounters(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSCounters); err != nil {
		t.Fatal(err)
	}
	// Percentages and a unicast group next to the tick count: TxWait is the
	// ROW_total tx_wait_cnt alone.
	det := mdsBody(t, e, "show interface counters detailed")
	rows, _ := dig(det, "TABLE_interface", "ROW_interface").([]any)
	if len(rows) == 0 {
		t.Fatal("no counters detailed rows")
	}
	ifs := mds.ParseInterfaces(det)
	for _, x := range rows {
		row := x.(map[string]any)
		tot := dig(row, "TABLE_total", "ROW_total").(map[string]any)
		if tot["tx_wait_pct_1s"] == nil {
			t.Fatal("fault did not plant the percentage fields")
		}
		f := ifs[row["interface"].(string)]
		vals, keys := f.Counters()
		if want := tot["tx_wait_cnt"].(float64); vals["sanset_mds_port_txwait_total"] != want {
			t.Fatalf("%s TxWait %v from %s, want the tick count %v", row["interface"], vals["sanset_mds_port_txwait_total"], keys["sanset_mds_port_txwait_total"], want)
		}
		if want := tot["rx_wait_cnt"].(float64); vals["sanset_mds_port_rxwait_total"] != want {
			t.Fatalf("%s RxWait %v, want %v", row["interface"], vals["sanset_mds_port_rxwait_total"], want)
		}
	}

	// A cycle: port-channels without a speed still get a utilisation, the
	// port with a bare 32 is 32 Gbps, nothing over 1, nothing NaN or negative.
	srv := httptest.NewServer(e.MDS(0))
	r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
	srv.Close()
	if err != nil {
		t.Fatal(err)
	}
	util := map[string]float64{}
	for _, s := range r.Samples {
		if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) || s.Value < 0 {
			t.Errorf("%s %v = %v", s.Name, s.Labels, s.Value)
		}
		if s.Name == "sanset_mds_port_utilization_ratio" {
			for _, l := range s.Labels {
				if l.Name == "port" {
					util[l.Value] = s.Value
				}
			}
		}
	}
	pcs := 0
	for p, u := range util {
		if u > 1 {
			t.Errorf("%s utilisation %v over 1", p, u)
		}
		if strings.HasPrefix(p, "port-channel") {
			pcs++
		}
	}
	if pcs != islPortChannels {
		t.Errorf("%d port-channels with a utilisation, want %d (speed from their members)", pcs, islPortChannels)
	}
	first := dig(mdsBody(t, e, "show interface"), "TABLE_interface", "ROW_interface").([]any)[0].(map[string]any)
	if first["oper_speed"] != 32.0 {
		t.Fatalf("first port speed %v, want the bare number 32", first["oper_speed"])
	}
	if u, ok := util[first["interface"].(string)]; first["state"] == "up" && (!ok || u > 0.2) {
		t.Errorf("first port (bare 32) utilisation %v %v: read as Mbps?", u, ok)
	}

	// After a reset ("clear counters", reload) the counters start again from 0.
	base := first["rx_bytes"].(float64)
	e.started = time.Now().Add(-MDSCounterResetEvery - 5*time.Minute)
	after := dig(mdsBody(t, e, "show interface"), "TABLE_interface", "ROW_interface").([]any)[0].(map[string]any)["rx_bytes"].(float64)
	if after <= 0 || after > base/1000 {
		t.Errorf("rx_bytes %v after the reset, %v before: want a small restarted count", after, base)
	}
}

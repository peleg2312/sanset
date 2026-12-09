package mds

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countAsks wraps a fake switch and counts the calls that carry cmd.
func countAsks(h http.Handler, cmd string, n *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := readBody(r)
		if strings.Contains(string(b), cmd) {
			n.Add(1)
		}
		h.ServeHTTP(w, r)
	})
}

func readBody(r *http.Request) ([]byte, error) {
	var raw json.RawMessage
	err := json.NewDecoder(r.Body).Decode(&raw)
	r.Body = io.NopCloser(strings.NewReader(string(raw)))
	return raw, err
}

// An NPV-mode MDS has no FLOGI database and no zoning: the switch refuses
// both. Its ports must still reach the topology, the cycle must not fail
// every hour, and the inventory commands must not be asked every cycle.
func TestCycleNPVSwitch(t *testing.T) {
	fs := &fakeSwitch{t: t, fail: map[string]bool{cmdFLOGI: true, cmdZoneset: true, cmdAliases: true}}
	var flogi atomic.Int32
	srv := httptest.NewServer(countAsks(fs, cmdFLOGI, &flogi))
	defer srv.Close()
	src := testSource(t, srv.URL)
	// The 6-hourly health read asks "show flogi database" too (login count),
	// in a cycle of its own: off here, the test counts inventory reads.
	src.MDS.Health = new(bool)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	col := NewCollector(c, dir)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatalf("NPV switch failed the cycle: %v", err)
	}
	if r.Inventory == nil || len(r.Inventory.Ports) == 0 || len(r.Inventory.Logins) != 0 {
		t.Fatalf("inventory %+v: want ports and no logins", r.Inventory)
	}
	if _, err := os.Stat(filepath.Join(dir, "mds-mds-a1.json")); err != nil {
		t.Errorf("NPV switch inventory not saved: %v", err)
	}
	if !strings.Contains(col.flogiNote, "NPV") {
		t.Errorf("probe note %q", col.flogiNote)
	}
	asked := flogi.Load()
	for k := 1; k <= 3; k++ {
		if _, err := col.Cycle(context.Background(), now.Add(time.Duration(k)*5*time.Minute)); err != nil {
			t.Errorf("cycle %d: %v", k, err)
		}
	}
	if flogi.Load() != asked {
		t.Errorf("FLOGI asked %d more times in the next 15 minutes, want 0 (whole inventory re-read every cycle)", flogi.Load()-asked)
	}
	// Refused for good: asked again with the hourly inventory, not after 15 minutes.
	col.Cycle(context.Background(), now.Add(time.Hour))
	if flogi.Load() != asked+1 {
		t.Errorf("FLOGI asked %d times at the next hour, want 1", flogi.Load()-asked)
	}
}

// A FLOGI read that fails after a restart keeps the logins of the saved
// file (it must never be overwritten with none), and is tried again 15
// minutes later, not every cycle.
func TestCycleFLOGIFailKeepsSavedLogins(t *testing.T) {
	fs := &fakeSwitch{t: t}
	var flogi atomic.Int32
	srv := httptest.NewServer(countAsks(fs, cmdFLOGI, &flogi))
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r, err := NewCollector(c, dir).Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := len(r.Inventory.Logins)
	if want == 0 {
		t.Fatal("fixture has no logins")
	}
	// Restart (or leader change): a new collector, and FLOGI now times out / fails.
	fs.fail = map[string]bool{cmdFLOGI: true}
	col := NewCollector(c, dir)
	r, err = col.Cycle(context.Background(), now.Add(time.Hour))
	if err == nil {
		t.Error("a failed FLOGI read on a switch with known logins must still show as a problem")
	}
	if r.Inventory != nil && len(r.Inventory.Logins) != want {
		t.Errorf("%d logins in the new inventory, want the %d saved ones", len(r.Inventory.Logins), want)
	}
	invs, _ := LoadDir(dir)
	if len(invs) != 1 || len(invs[0].Logins) != want {
		t.Fatalf("saved file lost its logins: %+v", invs)
	}
	asked := flogi.Load()
	col.Cycle(context.Background(), now.Add(time.Hour+5*time.Minute))
	if flogi.Load() != asked {
		t.Error("FLOGI asked again 5 minutes later")
	}
	fs.fail = nil
	r, err = col.Cycle(context.Background(), now.Add(time.Hour+15*time.Minute))
	if flogi.Load() == asked {
		t.Error("FLOGI not asked again 15 minutes later")
	}
	if err != nil || col.flogiNote != "" {
		t.Errorf("after the retry: err %v note %q", err, col.flogiNote)
	}
}

// "show interface counters detailed" prints next to the TxWait and RxWait
// totals the percentage of the last 1s/1m/1h/72h without credits. Added into
// the total, those make it go down and up again (a false counter reset: a
// burst of TxWait on the fabric page).
func TestCountersLeaveOutWindowFigures(t *testing.T) {
	f := &Iface{Port: Port{Name: "fc1/1"}, Fields: map[string]any{
		"txwait": "4000", "tx_wait_unavailable_1s": "3", "tx_wait_unavailable_1m": "2", "tx_wait_unavailable_1hr": "1", "tx_wait_unavailable_72hr": "1",
		"rxwait": 1500.0, "rx_wait_not_available_1s": 7.0, "rxwait_72h": 9.0,
		"tx_credit_loss": 1.0, "rx_credit_loss": 1.0, "credit_loss_avg": 5.0,
		"timeout_discards": 7.0, "timeout_discards_peak": 70.0,
		"tx_b2b_credit_transitions_to_zero": 12.0,
	}}
	vals, matched := f.Counters()
	for m, want := range map[string]float64{
		"sanset_mds_port_txwait_total": 4000, "sanset_mds_port_rxwait_total": 1500, "sanset_mds_port_credit_loss_total": 2,
		"sanset_mds_port_timeout_discards_total": 7, "sanset_mds_port_tx_credit_zero_total": 12,
	} {
		if vals[m] != want {
			t.Errorf("%s = %v (from %q), want %v", m, vals[m], matched[m], want)
		}
	}
}

// A 9706/9710 lists its empty PSU bays as "Absent" and sensors without a
// reading as "N/A": neither is a fault, nor 0 degrees.
func TestEnvironmentAbsentPSUAndNoReading(t *testing.T) {
	var body any
	json.Unmarshal([]byte(`{"powersup":{"TABLE_psinfo":{"ROW_psinfo":[
	  {"psnum":"1","psmodel":"DS-CAC97-3KW","ps_status":"Ok"},
	  {"psnum":"2","psmodel":"DS-CAC97-3KW","ps_status":"Fail/Shutdown"},
	  {"psnum":"3","psmodel":"------------","ps_status":"Absent"},
	  {"psnum":"4","psmodel":"------------","ps_status":"absent"}]}},
	 "TABLE_tempinfo":{"ROW_tempinfo":[
	  {"tempmod":"1","sensor":"Inlet","majthres":"85","minthres":"75","curtemp":"27","alarmstatus":"Ok"},
	  {"tempmod":"6","sensor":"Outlet","majthres":"85","minthres":"75","curtemp":"N/A","alarmstatus":"--"}]}}`), &body)
	_, power, temps := ParseEnvironment(body)
	if len(power) != 2 || !power[0].OK || power[1].OK {
		t.Errorf("power %+v: want PSU 1 ok, PSU 2 failed, empty bays left out", power)
	}
	if len(temps) != 1 || temps[0].Celsius != 27 {
		t.Errorf("temps %+v: want only the sensor with a reading", temps)
	}
}

// Both analytics flow queries joined are too large for one NX-API reply on
// a busy host-facing switch: each side is read alone instead of no flows
// (and a failed cycle) every 5 minutes.
func TestReadFlowsSplitsTooLarge(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := readBody(r)
		if strings.Contains(string(b), "it_flow") && strings.Contains(string(b), " ;") {
			http.Error(w, "Response size too large", http.StatusRequestEntityTooLarge)
			return
		}
		fs.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	flows, _, err := NewCollector(c, "").readFlows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sides := map[string]int{}
	for _, f := range flows {
		sides[f.Side]++
	}
	if sides["initiator"] == 0 || sides["target"] == 0 {
		t.Errorf("flows per side %v, want both", sides)
	}
}

package mds

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The printed zoneset reads to the same zones as its JSON.
func TestParseZonesText(t *testing.T) {
	var body any
	json.Unmarshal([]byte(readTestdata(t, "zoneset.json")), &body)
	want := ParseZones(body)
	got := ParseZonesText(readTestdata(t, "zoneset.txt"))
	if len(got) != len(want) {
		t.Fatalf("%d zones, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		w, g := want[i], got[i]
		w.FCIDs, g.FCIDs = nil, nil
		if fmt.Sprintf("%v %v %v %v %d %v", w.Name, w.Zoneset, w.VSAN, w.Members, w.Unresolved, w.Refs) !=
			fmt.Sprintf("%v %v %v %v %d %v", g.Name, g.Zoneset, g.VSAN, g.Members, g.Unresolved, g.Refs) {
			t.Errorf("zone %d:\n text %+v\n json %+v", i, g, w)
		}
	}
}

func TestParseOpticsText(t *testing.T) {
	got := ParseOpticsText(readTestdata(t, "transceiver_details.txt"))
	if len(got) != 2 {
		t.Fatalf("%d optics, want 2 (fc1/3 absent, fc1/5 N/A): %v", len(got), got)
	}
	a := got["fc1/1"]
	if a.RxDBm != -3.05 || a.TxDBm != -2.31 || a.TempC != 38.25 || a.RxWarnLo != -11 || a.RxAlarmLo != -15 || a.TxWarnLo != -7.2 || a.TxAlarmLo != -11.2 {
		t.Errorf("fc1/1 %+v", a)
	}
	if a.TempWarnHi != 70 {
		t.Errorf("fc1/1 temperature warning %v, want 70", a.TempWarnHi)
	}
	// A low-warning flag ("-") between the value and the thresholds is not a number.
	if b := got["fc1/2"]; b.RxDBm != -10.42 || b.RxWarnLo != -11 || math.IsNaN(b.TempC) {
		t.Errorf("fc1/2 %+v", b)
	}
}

func TestLockChecksRealOutput(t *testing.T) {
	// JSON with the pending session database sizes real NX-OS prints: no lock.
	body := map[string]any{"TABLE_zone_status": map[string]any{"ROW_zone_status": map[string]any{
		"vsan_id": "10", "session": "none", "pending_session_db_size": "0 bytes",
		"full_db_copy_size": "n/a", "active_db_copy_size": "0 bytes", "session_full_db_size": 120,
		"block_count": "4", "single_session": "unsupported", "status": "Activation completed at 10:12:01 UTC Dec  1 2026"}}}
	h := ParseHealth([]Output{{Cmd: "show zone status", Body: body}, {Cmd: "show cfs lock"}}, time.Now())
	site := map[string]any{"TABLE_zone_status": map[string]any{"ROW_zone_status": []any{
		map[string]any{"vsan": "1", "session": "none", "single-session": "unsupported"},
		map[string]any{"vsan": "4", "session": "none", "single-session": "unsupported"}}}}
	if hs := ParseHealth([]Output{{Cmd: "show zone status", Body: site}}, time.Now()); hs.Values["zone_locks"] != 0 {
		t.Errorf("NX-OS 9.4 single-session read as a lock: %q", hs.Details["zone"])
	}
	if h.Values["zone_locks"] != 0 {
		t.Errorf("zone locks %v (%s)", h.Values["zone_locks"], h.Details["zone"])
	}
	if st, why := checkState(t, h, "locks"); st != "pass" {
		t.Errorf("locks %s: %s", st, why)
	}
	// Printed forms.
	h = ParseHealth([]Output{{Cmd: "show zone status", Body: readTestdata(t, "zone_status.txt")},
		{Cmd: "show cfs lock", Body: readTestdata(t, "cfs_lock.txt")}}, time.Now())
	if h.Values["zone_locks"] != 1 || h.Details["zone"] != "VSAN 20 (cli [netops1])" {
		t.Errorf("zone text: %v %q", h.Values["zone_locks"], h.Details["zone"])
	}
	if h.Values["cfs_locks"] != 1 || h.Details["cfs"] != "device-alias by admin" {
		t.Errorf("cfs text: %v %q", h.Values["cfs_locks"], h.Details["cfs"])
	}
	h = ParseHealth([]Output{{Cmd: "show cfs lock", Body: ""}}, time.Now())
	if h.Values["cfs_locks"] != 0 {
		t.Errorf("empty cfs text: %v", h.Values["cfs_locks"])
	}
}

func checkState(t *testing.T, h *Health, name string) (string, string) {
	t.Helper()
	for _, c := range Judge(h.Values, h.Details) {
		if c.Name == name {
			return c.State, c.Reason
		}
	}
	t.Fatalf("no check %s", name)
	return "", ""
}

// A release with no JSON for the zoneset, the optics and the lock commands:
// each is read as printed text, and nothing is marked refused.
func TestNoJSONReadsText(t *testing.T) {
	fs := &fakeSwitch{t: t, noJSON: map[string]bool{cmdZoneset: true, OpticsCommand: true, "show cfs lock": true, "show zone status": true}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Inventory == nil || !r.Inventory.ZonesRead || len(r.Inventory.Zones) != 3 {
		t.Fatalf("zones from text: %+v", r.Inventory)
	}
	untilHealth(t, col, now)
	if col.health == nil || col.health.Values["zone_locks"] != 1 || col.health.Values["cfs_locks"] != 1 {
		t.Fatalf("health from text: %+v", col.health)
	}
	if len(col.optics) != 2 || !col.opticsOff.IsZero() {
		t.Fatalf("optics from text: %v off %v", col.optics, col.opticsOff)
	}
}

// Printed health tables, as NX-OS 8.4 to 9.4 print them.
func TestHealthText(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	outs := []Output{
		{Cmd: "show system resources", Body: "Load average:   1 minute: 0.40\nCPU states  :   3.12% user,   2.04% kernel,   94.84% idle\nMemory usage:   16331300K total,   8165650K used,   8165650K free\nCurrent memory status: OK\n"},
		{Cmd: "show system internal flash", Body: "Mount-on                  1K-blocks      Used   Available   Use%  Filesystem\n/dev/shm 409600 50000 359600 13 none\n/bootflash                  4000000   3000000     1000000     75  /dev/sda4\n"},
		{Cmd: "show cores", Body: "VDC  Module  Instance  Process-name     PID       Date(Year-Month-Day Time)\n---  ------  --------  ---------------  --------  -------------------------\n1    5       1         fcdomain         4521      2026-12-07 10:00:00\n"},
		{Cmd: "show module", Body: "Mod  Ports  Module-Type                         Model              Status\n---  -----  ----------------------------------- ------------------ ----------\n1    48     4/8/16/32 Gbps Advanced FC Module   DS-X9648-1536K9    ok\n2    48     4/8/16/32 Gbps Advanced FC Module   DS-X9648-1536K9    failure\n5    0      Supervisor Module-4                 DS-X97-SF4-K9      active *\n\nMod  Sw           Hw     World-Wide-Name(s) (WWN)\n---  -----------  ------ --------------------------------------------------\n1    9.4(2a)      1.1    20:01:00:de:fb:00:00:00 to 20:30:00:de:fb:00:00:00\n5    9.4(2a)      1.0    --\n"},
		{Cmd: "show process creditmon credit-loss-events", Body: "        Credit Loss Events: YES\n        ----------------------------------------------------\n        Event   Interface   Timestamp\n        Count\n        ----------------------------------------------------\n        2       fc1/7       1. Tue Dec  8 10:11:12 2026\n                            2. Mon Nov  2 10:11:12 2026\n"},
		{Cmd: "show version", Body: "Kernel uptime is 3 day(s), 4 hour(s), 10 minute(s), 3 second(s)\n\nLast reset at 562017 usecs after Sun Dec  6 07:49:00 2026\n\n  Reason: Reset Requested by CLI command reload\n"},
	}
	h := ParseHealth(outs, now)
	for k, want := range map[string]float64{"cpu_used_pct": 5.2, "mem_used_pct": 50, "bootflash_free_pct": 25, "cores": 1, "cores_7d": 1,
		"modules_bad": 1, "module_versions": 1, "credit_loss_7d": 1, "uptime_seconds": 3*86400 + 4*3600 + 600 + 3} {
		if h.Values[k] != want {
			t.Errorf("%s = %v, want %v", k, h.Values[k], want)
		}
	}
	if h.Details["creditloss"] != "fc1/7 (1)" || h.Details["uptime"] == "" {
		t.Errorf("details %v", h.Details)
	}
	for _, c := range Judge(h.Values, h.Details) {
		if c.State == "unknown" && c.Name != "fcns" && c.Name != "locks" {
			t.Errorf("%s unknown", c.Name)
		}
	}
}

// The printed FLOGI and name-server tables read like their JSON.
func TestFLOGIAndFCNSText(t *testing.T) {
	var body any
	json.Unmarshal([]byte(readTestdata(t, "flogi.json")), &body)
	if a, b := fmt.Sprint(ParseFLOGI(body)), fmt.Sprint(ParseFLOGIText(readTestdata(t, "flogi.txt"))); a != b {
		t.Errorf("flogi text\n %s\njson\n %s", b, a)
	}
	if n := parseFCNSText(readTestdata(t, "fcns_local.txt"), &keySet{}); n[10] != 3 {
		t.Errorf("fcns text %v", n)
	}
}

// A FLOGI database and name server too large for one JSON reply, whose
// chunk mode fails: read as text in one call each, no chunk session.
func TestLargeFLOGIReadAsText(t *testing.T) {
	fs := &fakeSwitch{t: t, bigJSON: map[string]bool{cmdFLOGI: true, "show fcns database local": true}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	r, err := col.Cycle(context.Background(), time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if r.Inventory == nil || len(r.Inventory.Logins) != 3 || fs.chunks.Load() != 0 {
		t.Fatalf("logins %v, %d chunk asks", r.Inventory, fs.chunks.Load())
	}
	untilHealth(t, col, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	if col.health == nil || col.health.Values["fcns_local"] != 3 || col.health.Values["fcns_mismatch"] != 0 {
		t.Errorf("health fcns %v", col.health)
	}
}

// A joined call that times out is split, one command per call, and the
// switch stays split; nothing is asked twice the same way.
func TestSlowJoinedCall(t *testing.T) {
	fs := &fakeSwitch{t: t, slowJoined: 1500 * time.Millisecond}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.AnswerTimeout.Duration = 300 * time.Millisecond
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Slow() || r.Inventory == nil || len(r.Inventory.Logins) != 3 || len(r.Inventory.Zones) != 3 || len(r.Samples) == 0 {
		t.Fatalf("slow %v inventory %v samples %d", c.Slow(), r.Inventory, len(r.Samples))
	}
	untilHealth(t, col, now)
	if col.health == nil || len(col.health.Refused) != 0 {
		t.Errorf("health %+v", col.health)
	}
}

// untilHealth runs the cycles after the first (at now) until health is read:
// it gets a cycle of its own after the inventory and the optics.
func untilHealth(t *testing.T, col *Collector, now time.Time) {
	t.Helper()
	for k := 1; k <= 3 && col.health == nil; k++ {
		if _, err := col.Cycle(context.Background(), now.Add(time.Duration(k)*5*time.Minute)); err != nil {
			t.Fatalf("cycle +%dm: %v", 5*k, err)
		}
	}
}

// An analytics answer with a line before its JSON, or text only.
func TestAnalyticsTextAround(t *testing.T) {
	ports, err := ParsePorts("Total number of rows\n{\"values\": {\"1\": {\"port\": \"fc1/1\"}}}\n")
	if err != nil || len(ports) != 1 {
		t.Errorf("%v %v", ports, err)
	}
	if ports, err := ParsePorts("Table is empty"); err != nil || len(ports) != 0 {
		t.Errorf("%v %v", ports, err)
	}
}

func TestAnalyticsHardening(t *testing.T) {
	lun := map[string]string{"0001-0000-0000-0000": "1", "0x0001000000000000": "1", "4005-0000-0000-0000": "5", "0000-0000-0000-0000": "0", "7": "7", "": "", "c001-0000-0000-0000": "c001-0000-0000-0000"}
	for in, want := range lun {
		if got := NormLUN(in); got != want {
			t.Errorf("NormLUN(%q) = %q, want %q", in, got, want)
		}
	}
	if AvgMs(100, 0) != nil || *AvgMs(3000, 2) != 1.5 {
		t.Error("AvgMs")
	}
	for _, c := range []struct {
		name, text string
		err, rows  bool
	}{
		{"empty", "Table is empty", false, false},
		{"error text", "% Query timed out, retry later", true, false},
		{"no time columns", `{"values":{"1":{"port":"fc1/1","initiator_id":"0x010000","target_id":"0x010100","total_read_io_count":"5"}}}`, true, false},
		{"ok", `{"values":{"1":{"port":"fc1/1","initiator_id":"0x010000","target_id":"0x010100","total_read_io_time":"1","total_write_io_time":"1","total_read_io_initiation_time":"1","total_write_io_initiation_time":"1"}}}`, false, true},
	} {
		fl, err := ParseFlows(c.text, "initiator")
		if (err != nil) != c.err || (len(fl) > 0) != c.rows {
			t.Errorf("%s: %v %v", c.name, fl, err)
		}
	}
	c := &Client{}
	for _, bad := range []string{"fc1/1' clear", "x"} {
		if _, err := c.ReadITL(context.Background(), "initiator", bad, 10, "0x010000"); err == nil {
			t.Errorf("port %q accepted", bad)
		}
	}
	if _, err := c.ReadITL(context.Background(), "initiator", "fc1/1", 10, "0x01' clear"); err == nil {
		t.Error("initiator accepted")
	}
}

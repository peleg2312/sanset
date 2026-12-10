package mds

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"context"

	"github.com/peleg2312/sanset/internal/config"
)

func body(t *testing.T, name string) any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParseFLOGI(t *testing.T) {
	got := ParseFLOGI(body(t, "flogi.json"))
	if len(got) != 3 {
		t.Fatalf("got %d logins", len(got))
	}
	if got[0].WWPN != "20:00:00:25:b5:a0:00:01" || got[0].Port != "fc1/1" || got[0].VSAN != 10 || got[0].FCID != "0x010000" {
		t.Errorf("first login %+v (WWPN must be lower case)", got[0])
	}
	// A single row arrives as an object, not an array.
	one := ParseFLOGI(map[string]any{"TABLE_flogi_entry": map[string]any{"ROW_flogi_entry": map[string]any{"interface": "fc1/9", "vsan": "20", "port_name": "10:00:00:00:c9:00:00:01"}}})
	if len(one) != 1 || one[0].VSAN != 20 {
		t.Errorf("single row: %+v", one)
	}
}

func TestParseZones(t *testing.T) {
	z := ParseZones(body(t, "zoneset.json"))
	if len(z) != 3 {
		t.Fatalf("got %d zones: %+v", len(z), z)
	}
	if z[0].Name != "alias_only" || len(z[0].Members) != 0 || z[0].Unresolved != 1 || len(z[0].Refs) != 1 || z[0].Refs[0].Alias != "unknown_host" {
		t.Errorf("alias zone %+v", z[0])
	}
	// Interface members: the wwn field is the switch WWN, not a member.
	i := z[1]
	if i.Name != "by_interface" || strings.Join(i.Members, ",") != "50:00:09:73:00:00:00:01" || i.Unresolved != 2 {
		t.Fatalf("interface zone %+v", i)
	}
	want := []MemberRef{{Port: "fc1/2", SWWN: "20:00:00:2a:6a:fd:04:a0", FCID: "0x010100"}, {Port: "port-channel2", SWWN: "20:00:00:2a:6a:fd:04:b0"}}
	if fmt.Sprint(i.Refs) != fmt.Sprint(want) {
		t.Errorf("interface refs %+v, want %+v", i.Refs, want)
	}
	e := z[2]
	if e.Zoneset != "ZS_FAB_A" || e.VSAN != 10 || strings.Join(e.Members, ",") != "20:00:00:25:b5:a0:00:01,50:00:09:73:00:00:00:01" {
		t.Errorf("zone %+v", e)
	}
	// "show zone active" calls the zone "name"; one zone, one member: objects, not arrays.
	za := ParseZones(map[string]any{"TABLE_zone_active": map[string]any{"ROW_zone_active": map[string]any{"name": "zone2", "vsan": 1.0,
		"TABLE_zone_member": map[string]any{"ROW_zone_member": map[string]any{"type": "pwwn", "wwn": "21:00:00:E0:8B:00:00:01", "online_fcid": "0xda0020"}}}}})
	if len(za) != 1 || za[0].Name != "zone2" || za[0].VSAN != 1 || strings.Join(za[0].Members, ",") != "21:00:00:e0:8b:00:00:01" {
		t.Errorf("show zone active layout: %+v", za)
	}
}

func TestParseDeviceAliasesAndSwitchWWN(t *testing.T) {
	a := ParseDeviceAliases(body(t, "device_alias.json"))
	if len(a) != 2 || a["unknown_host"] != "20:00:00:25:b5:a0:00:09" {
		t.Errorf("aliases %v", a)
	}
	one := ParseDeviceAliases(map[string]any{"TABLE_device_alias_database": map[string]any{"ROW_device_alias_database": map[string]any{"dev_alias_name": "x", "pwwn": "10:00:00:00:c9:00:00:01"}}})
	if one["x"] != "10:00:00:00:c9:00:00:01" {
		t.Errorf("single alias row %v", one)
	}
	for in, want := range map[string]string{
		"Switch WWN is 20:00:00:2A:6A:FD:04:A0\n": "20:00:00:2a:6a:fd:04:a0",
		"switch wwn is 20:00:54:7f:ee:aa:bb:cc":   "20:00:54:7f:ee:aa:bb:cc",
		"% Invalid command":                       "",
	} {
		if got := ParseSwitchWWN(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestInterfacesAndCounters(t *testing.T) {
	ifs := ParseInterfaces(body(t, "show_interface.json"), body(t, "counters_detailed.json"))
	if len(ifs) != 4 { // fc1/1-3 and port-channel10; mgmt0 and the bare member ref are skipped
		t.Fatalf("got %d interfaces: %v", len(ifs), sortedNames(ifs))
	}
	f := ifs["fc1/1"]
	if f.Port.VSAN != 10 || f.Port.State != "up" || f.Port.Speed != "32 Gbps" || f.Port.PortWWN != "20:01:00:3a:9c:00:00:01" {
		t.Errorf("port %+v", f.Port)
	}
	v, m := f.Counters()
	want := map[string]float64{
		"sanset_mds_port_crc_errors_total":       3,
		"sanset_mds_port_rx_bytes_total":         2000000,
		"sanset_mds_port_txwait_total":           4000,
		"sanset_mds_port_rxwait_total":           1500,
		"sanset_mds_port_credit_loss_total":      2, // tx + rx
		"sanset_mds_port_timeout_discards_total": 7,
		"sanset_mds_port_tx_credit_zero_total":   12,
		"sanset_mds_port_rx_bytes_per_second":    1e9,
	}
	for k, w := range want {
		if v[k] != w {
			t.Errorf("%s = %v, want %v", k, v[k], w)
		}
	}
	if m["sanset_mds_port_txwait_total"] != "tx_wait_cnt" {
		t.Errorf("txwait matched %q (the percent key must not count)", m["sanset_mds_port_txwait_total"])
	}
	if !ifs["port-channel10"].Port.Up() || ifs["fc1/3"].Port.Up() {
		t.Error("up/down wrong")
	}
	if ifs["port-channel10"].Fields["interface"] != "port-channel10" {
		t.Error("member row leaked into port-channel fields")
	}
}

func TestSpeedBits(t *testing.T) {
	for in, want := range map[string]float64{"32 Gbps": 32e9, "16G": 16e9, "8000": 8e9, "auto": 0, "": 0} {
		if got := (Port{Speed: in}).SpeedBits(); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestSafeShow(t *testing.T) {
	for cmd, ok := range map[string]bool{
		"show interface":             true,
		"show flogi database":        true,
		"conf t":                     false,
		"show version ; reload":      false,
		"show run | tee bootflash:x": false,
		"show tech > bootflash:x":    false,
		"show version\nconfigure":    false,
		"show analytics query 'select port from fc-scsi.logical_port'":                       true,
		"show analytics query 'select all from fc-scsi.scsi_initiator_it_flow' clear":        false,
		"show analytics query 'select all from fc-scsi.scsi_initiator_it_flow' differential": false,
	} {
		if config.SafeShow(cmd) != ok {
			t.Errorf("%q: want %v", cmd, ok)
		}
	}
}

// fakeSwitch answers ins_api cli_show requests from the fixtures.
type fakeSwitch struct {
	calls atomic.Int32
	t     *testing.T
	fail  map[string]bool
	// recentCore: when set, the fcdomain core in cores.json is dated this day,
	// so tests that run on the wall clock keep one core "from the last 7 days".
	recentCore time.Time
	// breaks: a command that, joined with others, ends the answer early (some releases).
	breaks string
	// big: commands whose answer is too large for one reply (HTTP 413 for
	// the whole call); they answer only in chunk mode. chunks counts chunk asks.
	big    map[string]bool
	chunks atomic.Int32
	// noJSON: commands this release prints only as text (cli_show answers
	// 501 "Structured output unsupported"); cli_show_ascii reads testdata/*.txt.
	noJSON map[string]bool
	// bigJSON: too large for one JSON reply (501), chunk mode fails on it
	// (site: "show flogi database" chunk 50); its printed form fits.
	bigJSON map[string]bool
	// slowJoined: a call of more than one command waits this long first.
	slowJoined time.Duration
	// override: testdata file per command, in place of the default one.
	override map[string]string
	// overrideRaw: cmd -> raw JSON body answered instead of its fixture.
	overrideRaw map[string]string
	// noText: cmd -> its printed form (cli_show_ascii) is empty.
	noText map[string]bool
	// slowCmd: a call that has this command waits until the client gives up.
	slowCmd string
	// slowEach: every call but the counters waits this long first.
	slowEach time.Duration
	// asked counts the JSON and text asks per command.
	askedMu sync.Mutex
	asked   map[string]int
}

// textFiles: the printed form of commands that have one in testdata.
var textFiles = map[string]string{
	cmdIVR:        "ivr_zoneset.txt",
	OpticsCommand: "transceiver_details.txt", "show cfs lock": "cfs_lock.txt", "show zone status": "zone_status.txt",
	"show zoneset active": "zoneset.txt", "show flogi database": "flogi.txt", "show fcns database local": "fcns_local.txt",
	"show interface": "show_interface.txt",
	cmdAliases:       "device_alias.txt", cmdPortChannel: "port_channel_database.txt", cmdTopology: "topology.txt",
}

func (f *fakeSwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	if r.Method != http.MethodPost || r.URL.Path != "/ins" {
		f.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
	}
	var req insRequest
	b, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(b, &req); err != nil {
		f.t.Fatal(err)
	}
	ascii := req.API.Type == "cli_show_ascii"
	if f.slowJoined > 0 && strings.Contains(req.API.Input, " ;") {
		select {
		case <-time.After(f.slowJoined):
		case <-r.Context().Done():
			return
		}
	}
	f.askedMu.Lock()
	if f.asked == nil {
		f.asked = map[string]int{}
	}
	for _, cmd := range strings.Split(req.API.Input, " ;") {
		f.asked[req.API.Type+" "+cmd]++
	}
	f.askedMu.Unlock()
	if f.slowEach > 0 && !strings.HasPrefix(req.API.Input, "show interface") {
		select {
		case <-time.After(f.slowEach):
		case <-r.Context().Done():
			return
		}
	}
	if f.slowCmd != "" && strings.Contains(req.API.Input, f.slowCmd) {
		<-r.Context().Done()
		return
	}
	if req.API.Chunk == "1" {
		if f.bigJSON[req.API.Input] {
			http.Error(w, "chunk session lost", http.StatusInternalServerError)
			return
		}
		f.serveChunk(w, req.API)
		return
	}
	for _, cmd := range strings.Split(req.API.Input, " ;") {
		if f.big[cmd] {
			http.Error(w, "Response size too large", http.StatusRequestEntityTooLarge)
			return
		}
	}
	if req.API.Type != "cli_show" && !ascii {
		f.t.Errorf("type %q: only cli_show and cli_show_ascii may be sent", req.API.Type)
	}
	files := map[string]string{
		"show interface": "show_interface.json", "show interface counters detailed": "counters_detailed.json",
		"show flogi database": "flogi.json", "show zoneset active": "zoneset.json", "show version": "show_version.json", "show clock": "show_clock.json",
		queryPorts: "analytics_ports.txt", flowQuery("initiator"): "it_flow_initiator.txt", flowQuery("target"): "it_flow_target.txt",
		ITLQuery("initiator", "fc1/1", 10, "0x010000"): "itl_flow.txt",
		OpticsCommand:           "transceiver_details.json",
		"show system resources": "system_resources.json", "show system internal flash": "system_internal_flash.json",
		"show cores": "cores.json", "show cfs lock": "cfs_lock.json", "show zone status": "zone_status.json",
		"show fcns database local": "fcns_local.json", "show module": "module.json",
		"show process creditmon credit-loss-events": "creditmon.json",
		RunningConfigCommand:                        "running_config.txt",
		"show device-alias database":                "device_alias.json", "show wwn switch": "wwn_switch.txt",
		cmdPortChannel: "port_channel_database.json",
		cmdTopology:    "topology.json", "show inventory": "inventory.json", "show environment": "environment.json",
		"show license usage": "license_usage.json", "show vsan": "vsan.json",
	}
	for k, v := range f.override {
		files[k] = v
	}
	var outs []map[string]any
	cmds := strings.Split(req.API.Input, " ;")
	for _, cmd := range cmds {
		if cmd == f.breaks {
			if len(cmds) > 1 {
				break
			}
			outs = append(outs, map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": ""})
			continue
		}
		if f.fail[cmd] {
			outs = append(outs, map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": ""})
			continue
		}
		if f.bigJSON[cmd] && !ascii {
			outs = append(outs, map[string]any{"code": "501", "msg": "JSON not supported due to large amount of output", "input": cmd, "body": ""})
			continue
		}
		if f.noJSON[cmd] && !ascii {
			outs = append(outs, map[string]any{"code": "501", "msg": "Structured output unsupported", "input": cmd, "body": ""})
			continue
		}
		if cmd == cmdIVR && files[cmd] == "" { // no "feature ivr": the CLI does not know the command
			outs = append(outs, map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": ""})
			continue
		}
		if o, ok := f.overrideRaw[cmd]; ok && !ascii {
			outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": json.RawMessage(o)})
			continue
		}
		if ascii && f.noText[cmd] {
			outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": ""})
			continue
		}
		file := files[cmd]
		if file == "" && (strings.Contains(cmd, "_itl_flow") || strings.Contains(cmd, "_itn_flow")) {
			file = "itl_read_full.txt" // the periodic ITL read (itl.go), any field set
		}
		if tf := textFiles[cmd]; ascii && tf != "" {
			file = tf
		}
		raw, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			f.t.Fatalf("no fixture for %q", cmd)
		}
		if file == "cores.json" && !f.recentCore.IsZero() {
			raw = []byte(strings.Replace(string(raw), "2026-12-03 04:11:52", f.recentCore.UTC().Format("2006-01-02 15:04:05"), 1))
		}
		if ascii {
			outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": string(raw)})
			continue
		}
		outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": json.RawMessage(raw)})
	}
	var out any = outs
	if len(outs) == 1 {
		out = outs[0]
	}
	json.NewEncoder(w).Encode(map[string]any{"ins_api": map[string]any{"type": "cli_show", "version": "1.0", "sid": "eoc", "outputs": map[string]any{"output": out}}})
}

func testSource(t *testing.T, url string) config.Source {
	t.Helper()
	// The refused-login hold is process-wide (one per user and password):
	// one test's 401 must not hold the next test's login.
	t.Cleanup(ResetLoginHolds)
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x\n"), 0o600)
	cfg, err := config.Parse([]byte(`
sources:
  - name: mds-a1
    type: mds
    url: https://mds-a1.example:8443
    username: sanset-ro
    password_file: ` + pw + `
    mds: {fabric: A}
`))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Sources[0]
	s.URL = url
	return s
}

func TestCycle(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	col := NewCollector(c, dir)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	started := time.Now()

	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	// Counters and inventory, the switch WWN (once), the hourly analytics check, the flows.
	// Not the optics, health, hardware or config copy: each is slow on a real
	// switch and gets a later cycle of its own (one extra read per cycle).
	if fs.calls.Load() != 4 {
		t.Errorf("first cycle made %d calls, want 4", fs.calls.Load())
	}
	if r.Inventory.SwitchWWN != "20:00:00:2a:6a:fd:04:a0" || r.Inventory.Aliases["unknown_host"] != "20:00:00:25:b5:a0:00:09" {
		t.Errorf("switch wwn %q aliases %v", r.Inventory.SwitchWWN, r.Inventory.Aliases)
	}
	r1 := r
	// +5 min optics, +10 health, +15 hardware, +20 config copy.
	var rs []Result
	for k := 1; k <= 4; k++ {
		c0 := fs.calls.Load()
		x, err := col.Cycle(context.Background(), now.Add(time.Duration(k)*5*time.Minute))
		if err != nil || x.Pull.Progress != 1 {
			t.Fatalf("cycle +%dm: err %v progress %v", 5*k, err, x.Pull.Progress)
		}
		if k != 2 && fs.calls.Load()-c0 != 3 { // counters, flows, the one extra read
			t.Errorf("cycle +%dm: %d calls, want 3", 5*k, fs.calls.Load()-c0)
		}
		rs = append(rs, x)
	}
	hs, err := LoadConfigs(dir)
	if err != nil || len(hs) != 1 || len(hs[0].Copies) != 1 || hs[0].Fabric != "A" {
		t.Fatalf("config copy: %v %v", hs, err)
	}
	if txt := hs[0].Copies[0].Text; strings.Contains(txt, "nmsRO") || strings.Contains(txt, "$5$") || strings.Contains(txt, "!Time") || !strings.Contains(txt, "zone name z_esx01_hba0") {
		t.Errorf("config copy not cleaned:\n%s", txt)
	}
	// Once a day: due again only tomorrow, in this switch's slot.
	col.cfgTried = time.Time{}
	if col.configDue(now.Add(5 * time.Minute)) {
		t.Error("config copy due twice the same day")
	}
	tomorrow := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	if col.configDue(tomorrow.Add(30*time.Minute)) || !col.configDue(tomorrow.Add(3*time.Hour)) {
		t.Error("config copy slot")
	}
	r = r1
	if strings.Join(r.Inventory.AnalyticsPorts, ",") != "fc1/1,fc1/2" {
		t.Errorf("analytics ports %v", r.Inventory.AnalyticsPorts)
	}
	flows := map[string]float64{}
	for _, s := range r.Samples {
		if strings.HasPrefix(s.Name, "sanset_mds_flow_") {
			l := map[string]string{}
			for _, x := range s.Labels {
				l[x.Name] = x.Value
			}
			flows[s.Name+"/"+l["side"]+"/"+l["initiator"]] = s.Value
		}
	}
	// Time-metric-based counts, FCIDs padded to six digits.
	if flows["sanset_mds_flow_read_ios_total/initiator/0x010000"] != 1000 || flows["sanset_mds_flow_read_time_us_total/initiator/0x010001"] != 4000 ||
		flows["sanset_mds_flow_write_time_us_total/target/0x010000"] != 1100000 || len(flows) != 18 {
		t.Errorf("flow samples %v", flows)
	}
	if r.Inventory == nil || len(r.Inventory.Logins) != 3 || len(r.Inventory.Zones) != 3 || len(r.Inventory.Ports) != 4 || r.Inventory.Fabric != "A" {
		t.Fatalf("inventory %+v", r.Inventory)
	}
	saved, err := LoadDir(dir)
	if err != nil || len(saved) != 1 || saved[0].Hash() != col.inv.Hash() {
		t.Fatalf("saved inventory: %v %v", saved, err)
	}
	var util float64
	for _, s := range r.Samples {
		if s.Name == "sanset_mds_port_utilization_ratio" && s.Labels[2].Value == "fc1/1" {
			util = s.Value
		}
		// Stamped with the time the switch answered, not the cycle's tick.
		if s.Time.Before(started) || s.Time.After(time.Now()) {
			t.Fatalf("sample time %v, want the answer time (after %v)", s.Time, started)
		}
	}
	if util != 0.3125 { // 1 GB/s of the 3.2 GB/s a 32G FC link carries
		t.Errorf("fc1/1 utilisation %v, want 0.3125", util)
	}

	// The hardware read (+15 min) changes the inventory only by its hardware.
	if r := rs[2]; r.Inventory == nil || r.Inventory.Hardware == nil {
		t.Fatalf("hardware cycle: inv %v", r.Inventory)
	}
	r = rs[2]
	rx := map[string]float64{}
	// Optics read at +5 min are still sent at +15 min (state, every cycle).
	for _, s := range r.State {
		if s.Name == "sanset_mds_sfp_rx_power_dbm" {
			rx[s.Labels[2].Value] = s.Value
		}
	}
	if len(rx) != 3 || rx["fc1/2"] != -10.42 {
		t.Errorf("optics state %v", rx)
	}
	if pid, _, _ := r.Inventory.Hardware.Model(); pid != "DS-C9706" || len(r.Inventory.ISLs) != 1 || r.Inventory.ISLs[0].PeerName != "mds-a2" {
		t.Errorf("hardware %+v isls %+v", r.Inventory.Hardware, r.Inventory.ISLs)
	}
	// Twenty-five minutes: nothing changed.
	r, err = col.Cycle(context.Background(), now.Add(25*time.Minute))
	if err != nil || r.Inventory != nil {
		t.Fatalf("third cycle: inv %v err %v", r.Inventory, err)
	}

	// An hour later the zoneset read fails: FLOGI is refreshed, the old zones are kept.
	// "show version" failing (an older release) is not an error.
	fs.fail = map[string]bool{"show zoneset active": true, "show version": true}
	r, err = col.Cycle(context.Background(), now.Add(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "zoneset") || strings.Contains(err.Error(), "version") {
		t.Errorf("want zoneset error, got %v", err)
	}
	if len(col.inv.Zones) != 3 {
		t.Errorf("zones dropped after failed read: %d", len(col.inv.Zones))
	}
	if len(r.Samples) == 0 {
		t.Error("counters lost because the zoneset failed")
	}
}

func TestProbe(t *testing.T) {
	// Probe reads the wall clock: keep the fixture's fcdomain core within the last 7 days.
	fs := &fakeSwitch{t: t, recentCore: time.Now().Add(-24 * time.Hour)}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if r.Err != "" {
		t.Fatal(r.Err)
	}
	if r.Version != "9.4(2a)" || r.Calls != 9 || r.Notes["flogi logins"] != "3" || !strings.HasPrefix(r.Notes["hardware"], "chassis DS-C9706") || !strings.Contains(r.Notes["isl peers"], "mds-a2") {
		t.Errorf("report %+v", r)
	}
	if !strings.HasPrefix(r.Notes["health check cores"], "fail: ") || !strings.Contains(r.Notes["health: show zone status"], "session") {
		t.Errorf("health notes %q %q", r.Notes["health check cores"], r.Notes["health: show zone status"])
	}
	if r.Notes["sanset_mds_port_txwait_total"] != "tx_wait_cnt" {
		t.Errorf("txwait note %q", r.Notes["sanset_mds_port_txwait_total"])
	}
}

func TestNXOSVersionKeys(t *testing.T) {
	for body, want := range map[string]string{
		`{"nxos_ver_str": "9.4(1)", "kickstart_ver_str": "9.4(1)"}`:  "9.4(1)",
		`{"sys_ver_str": "8.4(2c)", "kickstart_ver_str": "8.4(2c)"}`: "8.4(2c)", // 8.x MDS
		`{"kickstart_ver_str": "8.4(1a)"}`:                           "8.4(1a)",
	} {
		var v any
		json.Unmarshal([]byte(body), &v)
		if got := nxosVersion(v); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

// Above 1 MB of output NX-API answers in XML; the parsers must see the same tree.
func TestShowXMLAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		w.Write([]byte(`<?xml version="1.0"?>
<ins_api><type>cli_show</type><version>1.0</version><sid>eoc</sid><outputs>
 <output><body><TABLE_flogi_entry>
   <ROW_flogi_entry><interface>fc1/1</interface><vsan>10</vsan><fcid>0x010000</fcid><port_name>20:00:00:25:b5:aa:00:01</port_name><node_name>20:00:00:25:b5:00:00:01</node_name></ROW_flogi_entry>
   <ROW_flogi_entry><interface>fc1/2</interface><vsan>10</vsan><fcid>0x010100</fcid><port_name>20:00:00:25:b5:aa:00:02</port_name><node_name>20:00:00:25:b5:00:00:02</node_name></ROW_flogi_entry>
 </TABLE_flogi_entry></body><input>show flogi database</input><msg>Success</msg><code>200</code></output>
 <output><body/><input>show zoneset active</input><msg>Input CLI command error</msg><code>400</code></output>
</outputs></ins_api>`))
	}))
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	outs, err := c.Show(context.Background(), "show flogi database", "show zoneset active")
	if err != nil {
		t.Fatal(err)
	}
	if l := ParseFLOGI(outs[0].Body); len(l) != 2 || l[1].Port != "fc1/2" || l[1].VSAN != 10 {
		t.Errorf("flogi from XML: %+v", l)
	}
	if outs[1].Err == nil {
		t.Error("400 output not reported")
	}
}

// The nxapi_auth cookie replaces basic auth until it expires (401), then one re-login.
func TestSessionCookie(t *testing.T) {
	var basic, cookie, expired atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); ok {
			basic.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "nxapi_auth", Value: fmt.Sprintf("s%d", basic.Load())})
		} else if c, err := r.Cookie("nxapi_auth"); err == nil {
			if expired.Load() == 1 && c.Value == "s1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			cookie.Add(1)
		} else {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"ins_api":{"outputs":{"output":{"code":"200","msg":"Success","body":{"nxos_ver_str":"9.4(1)"}}}}}`))
	}))
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	for i := 0; i < 3; i++ {
		if _, err := c.Show(context.Background(), "show version"); err != nil {
			t.Fatal(err)
		}
	}
	if basic.Load() != 1 || cookie.Load() != 2 {
		t.Errorf("basic %d cookie %d, want 1 login then cookie", basic.Load(), cookie.Load())
	}
	expired.Store(1)
	if _, err := c.Show(context.Background(), "show version"); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if basic.Load() != 2 {
		t.Errorf("no re-login after expiry: %d", basic.Load())
	}
}

func TestTooManyCommands(t *testing.T) {
	c := &Client{jar: &sessionJar{}}
	cmds := make([]string, 11)
	for i := range cmds {
		cmds[i] = "show version"
	}
	if _, err := c.Show(context.Background(), cmds...); err == nil {
		t.Error("11 commands accepted")
	}
}

// A switch without SAN Analytics answers the port query with a CLI error:
// no flows, no error, and the reason is kept for the flows page.
func TestNoAnalytics(t *testing.T) {
	fs := &fakeSwitch{t: t, fail: map[string]bool{queryPorts: true}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	r, err := NewCollector(c, "").Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Inventory.AnalyticsPorts) != 0 || !strings.Contains(r.Inventory.AnalyticsNote, "query refused") || fs.calls.Load() != 3 { // counters+inventory, switch wwn, analytics check (optics and health wait for later cycles)
		t.Errorf("inventory %+v calls %d", r.Inventory, fs.calls.Load())
	}
}

func TestReadITL(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	rows, err := c.ReadITL(context.Background(), "initiator", "fc1/1", 10, "0x10000")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1].LUN != "2" || rows[1].WriteLatencyMs() != 1000000.0/300/1000 || rows[1].WriteMaxUs != 60000 {
		t.Errorf("itl %+v", rows)
	}
}

func TestParseOptics(t *testing.T) {
	got := ParseOptics(body(t, "transceiver_details.json"))
	if len(got) != 3 {
		t.Fatalf("ports %v", got)
	}
	a := got["fc1/1"]
	if a.RxDBm != -3.05 || a.TxDBm != -2.31 || a.TempC != 38.25 || a.RxWarnLo != -11 || a.RxAlarmLo != -15 || a.TxWarnLo != -7.2 || a.TxAlarmLo != -11.2 {
		t.Errorf("fc1/1 %+v", a)
	}
	if b := got["fc1/2"]; b.RxDBm != -10.42 || b.RxWarnLo != -11 || b.TempC != 41 {
		t.Errorf("fc1/2 (strings with units) %+v", b)
	}
	// Multi-lane: the weakest lane counts, "N/A" is skipped, no thresholds.
	if c := got["fc1/4"]; c.RxDBm != -6.7 || c.TxDBm != -1.2 || c.TempC != 45 || !math.IsNaN(c.RxWarnLo) {
		t.Errorf("fc1/4 lanes %+v", c)
	}
	n := len(OpticSamples("mds-a1", "A", got, time.Unix(0, 0)))
	// fc1/1 also reports its high temperature warning (8 series).
	if a.TempWarnHi != 70 || !math.IsNaN(got["fc1/4"].TempWarnHi) {
		t.Errorf("temperature warning: fc1/1 %v fc1/4 %v", a.TempWarnHi, got["fc1/4"].TempWarnHi)
	}
	if n != 8+7+3 {
		t.Errorf("%d samples, want 18", n)
	}
}

func TestOpticField(t *testing.T) {
	for k, want := range map[string]string{
		"rx_pwr": "rx", "tx_pwr": "tx", "rx_pwr_warn_lo": "rxwarnlo", "rx_pwr_alrm_lo": "rxalarmlo",
		"tx_pwr_warn_hi": "", "rx_pwr_flag": "", "temperature": "temp", "temp_warn_lo": "",
		"temp_warn_hi": "tempwarnhi", "temp_alrm_hi": "",
		"RxPower": "rx", "rx_power_low_warning": "rxwarnlo", "current": "", "voltage": "",
	} {
		if got := opticField(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

// A release that refuses the optics command is asked again a day later, not hourly.
func TestOpticsRefused(t *testing.T) {
	fs := &fakeSwitch{t: t, fail: map[string]bool{OpticsCommand: true}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatalf("refused optics is not an error: %v", err)
	}
	// The next cycle without the inventory asks once as JSON, once as text.
	n := fs.calls.Load()
	if _, err := col.Cycle(context.Background(), now.Add(5*time.Minute)); err != nil {
		t.Fatalf("refused optics is not an error: %v", err)
	}
	if col.opticsOff.IsZero() {
		t.Fatal("optics not marked refused")
	}
	n = fs.calls.Load()
	// Health and hardware have their own reads: not counted here.
	col.healthTried, col.hwTried = now.Add(25*time.Minute), now.Add(25*time.Minute)
	// The ITL read is its own extra read: not counted here.
	col.itl = &ITLState{tried: now.Add(25 * time.Minute)}
	col.Cycle(context.Background(), now.Add(30*time.Minute)) // counters, flows; no optics
	if fs.calls.Load()-n != 2 {
		t.Errorf("optics asked again within a day: %d calls", fs.calls.Load()-n)
	}
}

// A switch that rejects one inventory command in a joined call (the answer
// stops early) still gives counters, FLOGI and its version: the commands are
// re-run apart, and only the rejected one is lost.
func TestRejectedCommandSplit(t *testing.T) {
	for _, tc := range []struct {
		breaks     string
		wantLogins int
		wantErr    string
	}{
		{"show zoneset active", 3, "zoneset"},
		{"show flogi database", 0, "flogi"},
	} {
		fs := &fakeSwitch{t: t, breaks: tc.breaks}
		srv := httptest.NewServer(fs)
		src := testSource(t, srv.URL)
		src.Budget.MaxCallsPerSecond = 1000
		c, _ := New(src, nil)
		col := NewCollector(c, t.TempDir())
		r, err := col.Cycle(context.Background(), time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err %v", tc.breaks, err)
		}
		var counters int
		for _, s := range r.Samples {
			if strings.HasPrefix(s.Name, "sanset_mds_port_") {
				counters++
			}
		}
		if counters == 0 {
			t.Errorf("%s: counters lost", tc.breaks)
		}
		// Counters came back: a good cycle for last success (fresh, not
		// "failing: never succeeded"), the error still returned as partial.
		if !r.Pull.OK {
			t.Errorf("%s: counters read but the pull is not OK", tc.breaks)
		}
		got := 0
		if col.inv != nil {
			got = len(col.inv.Logins)
		}
		if got != tc.wantLogins {
			t.Errorf("%s: logins %d, want %d", tc.breaks, got, tc.wantLogins)
		}
	}
}

// TestParseZonesFCID: members zoned by fcid, and a logged-in device-alias
// shown with its fcid, keep the fcid for the topology build to resolve.
func TestParseZonesFCID(t *testing.T) {
	z := ParseZones(map[string]any{"TABLE_zoneset": map[string]any{"ROW_zoneset": map[string]any{"zoneset_name": "ZS", "zoneset_vsan_id": 10,
		"TABLE_zone": map[string]any{"ROW_zone": map[string]any{"zone_name": "z1", "TABLE_zone_member": map[string]any{"ROW_zone_member": []any{
			map[string]any{"type": "fcid", "fcid": "0x10020"},
			map[string]any{"type": "device-alias", "dev_alias": "esx01_hba0", "fcid": "0x010001"},
			map[string]any{"type": "device-alias", "dev_alias": "gone"},
			map[string]any{"type": "pwwn", "wwn": "50:00:09:73:00:00:00:01", "fcid": "0x020000"},
		}}}}}}})
	if len(z) != 1 {
		t.Fatalf("zones %+v", z)
	}
	want := []MemberRef{{Alias: "esx01_hba0", FCID: "0x010001"}, {Alias: "gone"}, {FCID: "0x010020"}}
	if z[0].Unresolved != 3 || fmt.Sprint(z[0].Refs) != fmt.Sprint(want) || len(z[0].Members) != 1 {
		t.Errorf("zone %+v", z[0])
	}
}

// serveChunk answers chunk mode like NX-API: the command's XML output,
// escaped, in three pieces; the sid of each answer asks for the next one.
func (f *fakeSwitch) serveChunk(w http.ResponseWriter, api insAPI) {
	f.chunks.Add(1)
	if api.OutputFormat != "xml" || strings.Contains(api.Input, ";") {
		http.Error(w, "Chunking allows only XML output", http.StatusNotImplemented)
		return
	}
	files := map[string]string{"show zoneset active": "zoneset.json", "show interface": "show_interface.json"}
	raw, err := os.ReadFile(filepath.Join("testdata", files[api.Input]))
	if err != nil {
		f.t.Fatalf("no chunk fixture for %q", api.Input)
	}
	var v any
	json.Unmarshal(raw, &v)
	var doc bytes.Buffer
	doc.WriteString(`<?xml version="1.0" encoding="ISO-8859-1"?><nf:rpc-reply xmlns:nf="urn:ietf:params:xml:ns:netconf:base:1.0" xmlns="http://www.cisco.com/nxos:1.0:zone"><nf:data><show><__readonly__>`)
	toXML(&doc, "", v)
	doc.WriteString(`</__readonly__></show></nf:data></nf:rpc-reply>`)
	full := doc.String()
	n := 0
	if api.SID != "1" {
		n, _ = strconv.Atoi(strings.TrimPrefix(api.SID, "s"))
	}
	size := len(full)/3 + 1
	piece := full[min(n*size, len(full)):min((n+1)*size, len(full))]
	sid := "s" + strconv.Itoa(n+1)
	if (n+1)*size >= len(full) {
		sid = "eoc"
	}
	var esc bytes.Buffer
	xml.EscapeText(&esc, []byte(piece))
	fmt.Fprintf(w, `<?xml version="1.0"?><ins_api><type>cli_show</type><version>1.0</version><sid>%s</sid><outputs><output><body>%s</body><code>200</code><msg>Success</msg></output></outputs></ins_api>`, sid, esc.String())
}

func toXML(b *bytes.Buffer, name string, v any) {
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			toXML(b, name, x)
		}
	case map[string]any:
		if name != "" {
			b.WriteString("<" + name + ">")
		}
		for _, k := range sortedKeys(t) {
			toXML(b, k, t[k])
		}
		if name != "" {
			b.WriteString("</" + name + ">")
		}
	default:
		b.WriteString("<" + name + ">")
		xml.EscapeText(b, []byte(str(v)))
		b.WriteString("</" + name + ">")
	}
}

// A zoneset too large for one NX-API reply (413 above 10 MB of XML) is read
// alone in chunk mode; the counters and the rest of the inventory still come.
func TestZonesetChunked(t *testing.T) {
	fs := &fakeSwitch{t: t, big: map[string]bool{"show zoneset active": true}}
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
	if fs.chunks.Load() != 3 {
		t.Errorf("%d chunk asks, want 3", fs.chunks.Load())
	}
	inv := r.Inventory
	if inv == nil || !inv.ZonesRead || len(inv.Zones) != 3 || len(inv.Logins) != 3 || len(inv.Aliases) != 2 {
		t.Fatalf("inventory %+v", inv)
	}
	if z := inv.Zones[2]; z.Name != "esx01_hba0__pmax1_fa1" || strings.Join(z.Members, ",") != "20:00:00:25:b5:a0:00:01,50:00:09:73:00:00:00:01" {
		t.Errorf("chunked zone %+v", z)
	}
	if len(r.Samples) == 0 {
		t.Error("no counters")
	}

	// Counters themselves too large: each counter command alone, chunked if need be.
	fs2 := &fakeSwitch{t: t, big: map[string]bool{"show interface": true}}
	srv2 := httptest.NewServer(fs2)
	defer srv2.Close()
	src2 := testSource(t, srv2.URL)
	src2.Budget.MaxCallsPerSecond = 1000
	c2, _ := New(src2, nil)
	col2 := NewCollector(c2, "")
	col2.inv, col2.invAt = &Inventory{}, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) // inventory fresh: counters only
	r2, err := col2.Cycle(context.Background(), time.Date(2026, 12, 7, 10, 5, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var rx int
	for _, s := range r2.Samples {
		if s.Name == "sanset_mds_port_rx_bytes_total" {
			rx++
		}
	}
	if rx == 0 || fs2.chunks.Load() == 0 {
		t.Errorf("counters through chunk mode: %d rx samples, %d chunk asks", rx, fs2.chunks.Load())
	}
}

func TestDecodeChunkJSON(t *testing.T) {
	piece, sid, err := decodeChunk([]byte(`{"ins_api":{"sid":"eoc","outputs":{"output":{"code":"200","msg":"Success","body":"{\"a\": 1}"}}}}`))
	if err != nil || sid != "eoc" || piece != `{"a": 1}` {
		t.Errorf("%q %q %v", piece, sid, err)
	}
	if _, _, err := decodeChunk([]byte(`<ins_api><sid>eoc</sid><outputs><output><body/><code>400</code><msg>Chunking allowed only to one command</msg></output></outputs></ins_api>`)); err == nil {
		t.Error("400 chunk accepted")
	}
}

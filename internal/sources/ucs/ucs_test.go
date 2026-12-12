package ucs

import (
	"context"
	"encoding/xml"
	"fmt"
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

type fakeUCSM struct {
	t       *testing.T
	dir     string // testdata subdir: "" for UCS Manager, "central"
	logouts atomic.Int32
	methods []string
	classes []string
	bodies  []string
}

func (f *fakeUCSM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var req struct {
		XMLName  xml.Name
		InName   string `xml:"inName,attr"`
		Password string `xml:"inPassword,attr"`
		Cookie   string `xml:"cookie,attr"`
		ClassID  string `xml:"classId,attr"`
	}
	if err := xml.Unmarshal(b, &req); err != nil {
		f.t.Fatalf("bad xml %q: %v", b, err)
	}
	f.methods = append(f.methods, req.XMLName.Local)
	f.bodies = append(f.bodies, string(b))
	if req.ClassID != "" {
		f.classes = append(f.classes, req.ClassID)
	}
	switch req.XMLName.Local {
	case "aaaLogin":
		if req.InName != "sanset-ro" || req.Password != `p&w"<x` {
			w.Write([]byte(`<aaaLogin response="yes" errorCode="551" errorDescr="Authorization required"/>`))
			return
		}
		w.Write([]byte(`<aaaLogin response="yes" outCookie="c1" outVersion="4.2(3d)"/>`))
	case "aaaLogout":
		f.logouts.Add(1)
		w.Write([]byte(`<aaaLogout response="yes" outStatus="success"/>`))
	case "configResolveClass":
		if req.Cookie != "c1" {
			w.Write([]byte(`<configResolveClass response="yes" errorCode="552" errorDescr="Authorization required"/>`))
			return
		}
		raw, err := os.ReadFile(filepath.Join("testdata", f.dir, req.ClassID+".xml"))
		if err != nil { // a class this server does not serve
			w.Write([]byte(`<configResolveClass response="yes" errorCode="103" errorDescr="unknown class"/>`))
			return
		}
		w.Write(raw)
	default:
		f.t.Errorf("write method sent: %s", req.XMLName.Local)
	}
}

func source(t *testing.T, url string) config.Source { return sourceMode(t, url, "manager") }

func sourceMode(t *testing.T, url, mode string) config.Source {
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("p&w\"<x\n"), 0o600) // must be escaped in the XML attribute
	cfg, err := config.Parse([]byte("sources:\n  - {name: ucs-dc1, type: ucs, url: https://ucsm, username: sanset-ro, password_file: " + pw + ", ucs: {mode: " + mode + "}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Sources[0]
	s.URL = url + "/"
	s.URL = strings.TrimRight(s.URL, "/")
	s.Budget.MaxCallsPerSecond = 1000
	return s
}

func TestCycle(t *testing.T) {
	f := &fakeUCSM{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	dir := t.TempDir()
	col := NewCollector(c, dir)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Changed) != 1 {
		t.Fatalf("changed %+v", r.Changed)
	}
	inv := r.Changed[0]
	if c.path != "/nuova" {
		t.Errorf("endpoint %s", c.path)
	}
	if len(inv.VHBAs) != 2 || inv.Version != "4.2(3d)" || len(inv.Uplinks) != 2 {
		t.Fatalf("inventory %+v", inv)
	}
	v := inv.VHBAs[0]
	if v.WWPN != "20:00:00:25:b5:aa:00:01" || v.FI != "A" || v.Profile != "esx-a1" || v.Server != "sys/chassis-1/blade-1" {
		t.Errorf("vhba %+v", v)
	}
	if inv.Uplinks[0].Port != "1/1" || inv.Uplinks[1].State != "down" || inv.Uplinks[0].PortChannel != "10" || inv.Uplinks[1].PortChannel != "" {
		t.Errorf("uplinks %+v", inv.Uplinks)
	}
	if f.logouts.Load() != 1 {
		t.Error("session not closed")
	}
	// fcErrStats is not in this fixture: asked at central-mgr and at the four other data managers once (classes.go).
	if strings.Join(f.classes, ",") != "lsServer,vnicFc,fcPIo,fabricFcSanPcEp,fabricFcSanPc,dcxVc,etherSwitchIntFIo,etherServerIntFIo,adaptorHostFcIf,fcStats,fcErrStats,faultInst,etherErrStats,etherTxStats,adaptorVnicStats" {
		t.Errorf("classes %v", f.classes)
	}
	if u := inv.Uplinks[0]; u.Speed != 32 || u.MaxSpeed != 32 || u.Xcvr != "sfp" {
		t.Errorf("uplink speed %+v", u)
	}
	if len(inv.PortChannels) != 1 || inv.PortChannels[0] != (PortChannel{FI: "A", ID: "10", Name: "san-pc-a", State: "up", Speed: 32}) {
		t.Errorf("port-channels %+v", inv.PortChannels)
	}
	if !inv.Circuits || inv.VHBAs[0].Pinned != "pc-10" || inv.VHBAs[1].Pinned != "1/1" {
		t.Errorf("pinning %+v", inv.VHBAs)
	}
	// The vHBA's VSAN from the circuit already read (vnet); none given: 0, not known.
	if inv.VHBAs[0].VSAN != 10 || inv.VHBAs[0].VSANFrom != "dcxVc vnet" || inv.VHBAs[1].VSAN != 0 {
		t.Errorf("vsan %+v", inv.VHBAs)
	}
	if saved, _ := LoadDir(dir); len(saved) != 1 {
		t.Error("not saved")
	}
	got := map[string]int{}
	for _, s := range r.State {
		got[s.Name]++
		if s.Name == "sanset_ucs_fc_port_rx_bytes_total" && s.Value != 1e6 {
			t.Errorf("rx bytes %v", s.Value)
		}
	}
	for name, n := range map[string]int{"sanset_ucs_fc_port_rx_bytes_total": 2, "sanset_ucs_fc_port_crc_errors_total": 1, "sanset_ucs_fault": 1,
		"sanset_ucs_stats_available": 1, "sanset_ucs_fc_uplink_up": 2, "sanset_ucs_fc_uplink_speed_gbps": 1, "sanset_ucs_san_pc_up": 1, "sanset_ucs_vhbas_pinned": 2} {
		if got[name] != n {
			t.Errorf("%s: %d samples, want %d", name, got[name], n)
		}
	}
	// Five minutes later: only the live read (counters and faults), one session.
	f.classes, f.methods = nil, nil
	if _, err := col.Cycle(context.Background(), time.Now().Add(5*time.Minute)); err != nil || strings.Join(f.classes, ",") != "fcStats,fcErrStats,faultInst,etherErrStats,etherTxStats,adaptorVnicStats" {
		t.Errorf("second cycle: %v %v", err, f.classes)
	}
	if f.logouts.Load() != 2 {
		t.Error("second session not closed")
	}
	if !strings.Contains(f.bodies[len(f.bodies)-5], `<inFilter><wcard class="faultInst" property="dn" value="(switch-fc|fabric/san)/"/></inFilter>`) {
		t.Errorf("fault filter %s", f.bodies[len(f.bodies)-5])
	}
}

func TestLiveHelpers(t *testing.T) {
	now := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	if got := ucsTime("2026-12-08T21:55:00.000", now); !got.Equal(now.Add(-5 * time.Minute)) {
		t.Errorf("time %v", got)
	}
	if got := ucsTime("2026-12-08T19:55:00.000", now); !got.Equal(now) { // FI clock in another zone
		t.Errorf("skewed time %v", got)
	}
	for dn, want := range map[string]string{
		"sys/switch-A/slot-1/switch-fc/port-3/stats":                               "A 1/3",
		"compute/sys-1008/switch-B/slot-1/switch-fc/aggr-port-33/port-2/err-stats": "B 1/33/2",
		"compute/sys-1008/fabric/san/B/pc-20/stats":                                "B pc-20",
		"sys/switch-A/slot-1/switch-ether/port-3/stats":                            "",
	} {
		fi, port, ok := portOf(dn)
		got := ""
		if ok {
			got = fi + " " + port
		}
		if got != want {
			t.Errorf("%s: %q want %q", dn, got, want)
		}
	}
	for _, tc := range [][4]string{{"0", "0", "10", "pc-10"}, {"1", "0", "25", "1/25"}, {"1", "33", "2", "1/33/2"}, {"1", "0", "0", ""}} {
		if got := borderPort(tc[0], tc[1], tc[2]); got != tc[3] {
			t.Errorf("border %v: %q", tc, got)
		}
	}
	if gbps("32gbps") != 32 || gbps("auto") != 0 || gbps("16") != 16 {
		t.Error("gbps")
	}
}

func TestOnlyReadMethods(t *testing.T) {
	c := &Client{}
	if _, err := c.call(context.Background(), "configConfMo", nil); err == nil {
		t.Fatal("configConfMo was allowed")
	}
}

func TestLoginError(t *testing.T) {
	srv := httptest.NewServer(&fakeUCSM{t: t})
	defer srv.Close()
	s := source(t, srv.URL)
	s.Username = "wrong"
	c, _ := New(s, nil)
	if _, err := c.Login(context.Background()); err == nil || !strings.Contains(err.Error(), "551") {
		t.Errorf("err %v", err)
	}
}

func TestCentral(t *testing.T) {
	f := &fakeUCSM{t: t, dir: "central"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	if c.path != "/xmlIM/central-mgr" {
		t.Errorf("endpoint %s", c.path)
	}
	dir := t.TempDir()
	// A domain that has since left Central: its file must go.
	os.WriteFile(filepath.Join(dir, "ucs-ucs-dc1--gone.json"), []byte(`{"domain":"gone"}`), 0o644)
	col := NewCollector(c, dir)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.classes, ",") != "computeSystem,extpolClient,adaptorHostFcIf,fcPIo,fabricFcSanPcEp,fabricFcSanPc,dcxVc,etherSwitchIntFIo,etherServerIntFIo,fcStats,fcErrStats,fcErrStats,fcErrStats,fcErrStats,fcErrStats,faultInst"+
		// Central keeps no statistics: etherErrStats is asked at every data manager once (then remembered absent for an hour); the other two counter classes are not asked.
		",etherErrStats,etherErrStats,etherErrStats,etherErrStats,etherErrStats" || f.logouts.Load() != 1 {
		t.Errorf("classes %v", f.classes)
	}
	if len(r.Changed) != 3 {
		t.Fatalf("domains %d", len(r.Changed))
	}
	byName := map[string]*Inventory{}
	for _, inv := range r.Changed {
		byName[inv.Domain] = inv
	}
	d1 := byName["ucs-dc1"]
	if d1 == nil || len(d1.VHBAs) != 2 || len(d1.Uplinks) != 2 || d1.Source != "ucs-dc1" {
		t.Fatalf("dc1 %+v", d1)
	}
	if v := d1.VHBAs[0]; v.WWPN != "20:00:00:25:b5:aa:00:01" || v.FI != "A" || v.Profile != "esx-a1" || v.Name != "fc0" || v.Server != "chassis-1/blade-1" {
		t.Errorf("vhba %+v", v)
	}
	if u := d1.Uplinks[1]; u.FI != "B" || u.Port != "1/1" || u.State != "down" {
		t.Errorf("uplink %+v", u)
	}
	d2 := byName["ucs-dc2"]
	if d2 == nil || len(d2.VHBAs) != 1 || d2.VHBAs[0].Profile != "db-01" || d2.VHBAs[0].Server != "rack-unit-4" || d2.Uplinks[0].Port != "2/3" || d2.Uplinks[0].PortChannel != "20" {
		t.Errorf("dc2 %+v", d2)
	}
	if d2.VHBAs[0].Pinned != "pc-20" || !d2.Circuits || d1.Circuits || len(d2.PortChannels) != 1 || d2.PortChannels[0].Speed != 16 {
		t.Errorf("dc2 pinning %+v", d2)
	}
	if d3 := byName["sys-1010"]; d3 == nil || len(d3.VHBAs) != 1 {
		t.Errorf("unnamed domain %+v", byName)
	}
	saved, _ := LoadDir(dir)
	if len(saved) != 3 {
		t.Errorf("saved %d files", len(saved))
	}
	got := map[string]int{}
	for _, s := range r.State {
		got[s.Name]++
		if s.Name == "sanset_ucs_stats_available" && s.Value != 0 {
			t.Error("Central has no stats")
		}
	}
	if r.Pull.Objects != 4 || got["sanset_ucs_vhbas"] != 6 || got["sanset_ucs_fault"] != 1 || got["sanset_ucs_fc_port_rx_bytes_total"] != 0 {
		t.Errorf("objects %d state %v", r.Pull.Objects, got)
	}
	// Five minutes later: faults only, fcStats is not asked again until the hourly read.
	f.classes = nil
	if _, err := col.Cycle(context.Background(), time.Now().Add(5*time.Minute)); err != nil || strings.Join(f.classes, ",") != "faultInst" {
		t.Errorf("5 min: %v %v", err, f.classes)
	}
	// Next hour, same content: nothing changes.
	r, err = col.Cycle(context.Background(), time.Now().Add(time.Hour))
	if err != nil || len(r.Changed) != 0 {
		t.Errorf("second hour: %v %d", err, len(r.Changed))
	}
}

func TestModeValidated(t *testing.T) {
	_, err := config.Parse([]byte("sources:\n  - {name: u, type: ucs, url: https://u, username: x, password_file: /x, ucs: {mode: centrl}}\n"))
	if err == nil || !strings.Contains(err.Error(), "ucs.mode") {
		t.Errorf("err %v", err)
	}
}

// A domain with 0 vHBAs, or missing from one computeSystem read, keeps its
// last good inventory and file until that repeats three reads in a row.
func TestCentralGuard(t *testing.T) {
	c, _ := New(sourceMode(t, "https://central", "central"), nil)
	dir := t.TempDir()
	dom := func(name string, n int) *Inventory {
		inv := &Inventory{Domain: name, Source: c.src.Name}
		for i := range n {
			inv.VHBAs = append(inv.VHBAs, VHBA{WWPN: fmt.Sprintf("20:00:00:25:b5:aa:00:%02x", i), FI: "A"})
		}
		return inv
	}
	col := NewCollector(c, dir)
	var r Result
	if err := col.save(col.guardRead([]*Inventory{dom("d1", 4), dom("d2", 4)}), &r); err != nil {
		t.Fatal(err)
	}
	col = NewCollector(c, dir) // restart: only the files are known
	steps := []struct {
		read          []*Inventory
		d1, d2, files int // vHBAs served per domain (-1 = absent), files on disk
	}{
		{[]*Inventory{dom("d1", 0)}, 4, 4, 2},
		{[]*Inventory{dom("d1", 0)}, 4, 4, 2},
		{[]*Inventory{dom("d1", 0)}, 0, -1, 1}, // third read in a row: believed
		{[]*Inventory{dom("d1", 3), dom("d2", 2)}, 3, 2, 2},
	}
	for i, s := range steps {
		got := col.guardRead(s.read)
		if err := col.save(got, &r); err != nil {
			t.Fatal(err)
		}
		n := map[string]int{"d1": -1, "d2": -1}
		for _, inv := range got {
			n[inv.Domain] = len(inv.VHBAs)
		}
		files, _ := filepath.Glob(filepath.Join(dir, "ucs-*.json"))
		if n["d1"] != s.d1 || n["d2"] != s.d2 || len(files) != s.files {
			t.Fatalf("step %d: d1 %d d2 %d files %d, want %d %d %d", i, n["d1"], n["d2"], len(files), s.d1, s.d2, s.files)
		}
	}
}

func TestUplinkFilter(t *testing.T) {
	for _, tc := range []struct {
		attrs map[string]string
		ok    bool
		port  string
	}{
		{map[string]string{"dn": "sys/switch-A/slot-1/switch-fc/port-1", "operState": "up"}, true, "1/1"},
		{map[string]string{"dn": "sys/switch-B/slot-1/switch-fc/port-2", "adminState": "enabled", "ifRole": "network", "operState": "link-down"}, true, "1/2"},
		{map[string]string{"dn": "compute/sys-1008/switch-A/slot-1/switch-fc/aggr-port-33/port-2", "ifRole": "network", "operState": "up"}, true, "1/33/2"},
		{map[string]string{"dn": "sys/switch-A/slot-1/switch-fc/port-3", "adminState": "disabled", "operState": "admin-down"}, false, ""},
		{map[string]string{"dn": "sys/switch-A/slot-1/switch-fc/port-4", "ifRole": "storage", "operState": "up"}, false, ""},
		{map[string]string{"dn": "sys/switch-A/slot-1/switch-fc/port-5", "operState": "sfp-not-present"}, false, ""},
		{map[string]string{"dn": "sys/switch-A/slot-1/switch-ether/port-5", "operState": "up"}, false, ""},
	} {
		var m mo
		for k, v := range tc.attrs {
			m.Attrs = append(m.Attrs, xml.Attr{Name: xml.Name{Local: k}, Value: v})
		}
		u, ok := uplink(m)
		if ok != tc.ok || (ok && u.Port != tc.port) {
			t.Errorf("%v: got %+v %v", tc.attrs, u, ok)
		}
	}
}

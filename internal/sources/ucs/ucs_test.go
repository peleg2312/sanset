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
		if err != nil {
			f.t.Fatalf("class %s", req.ClassID)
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
	if strings.Join(f.methods, ",") != "aaaLogin,configResolveClass,configResolveClass,configResolveClass,configResolveClass,aaaLogout" {
		t.Errorf("methods %v", f.methods)
	}
	if saved, _ := LoadDir(dir); len(saved) != 1 {
		t.Error("not saved")
	}
	// Five minutes later: no calls.
	f.methods = nil
	if _, err := col.Cycle(context.Background(), time.Now().Add(5*time.Minute)); err != nil || len(f.methods) != 0 {
		t.Errorf("second cycle: %v %v", err, f.methods)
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
	if strings.Join(f.methods, ",") != "aaaLogin,configResolveClass,configResolveClass,configResolveClass,configResolveClass,aaaLogout" {
		t.Errorf("methods %v", f.methods)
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
	if d3 := byName["sys-1010"]; d3 == nil || len(d3.VHBAs) != 1 {
		t.Errorf("unnamed domain %+v", byName)
	}
	saved, _ := LoadDir(dir)
	if len(saved) != 3 {
		t.Errorf("saved %d files", len(saved))
	}
	if r.Pull.Objects != 4 || len(r.State) != 12 {
		t.Errorf("objects %d state %d", r.Pull.Objects, len(r.State))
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

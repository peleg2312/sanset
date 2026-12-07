package ucs

import (
	"context"
	"encoding/xml"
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
		raw, err := os.ReadFile(filepath.Join("testdata", req.ClassID+".xml"))
		if err != nil {
			f.t.Fatalf("class %s", req.ClassID)
		}
		w.Write(raw)
	default:
		f.t.Errorf("write method sent: %s", req.XMLName.Local)
	}
}

func source(t *testing.T, url string) config.Source {
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("p&w\"<x\n"), 0o600) // must be escaped in the XML attribute
	cfg, err := config.Parse([]byte("sources:\n  - {name: ucs-dc1, type: ucs, url: https://ucsm, username: sanset-ro, password_file: " + pw + "}\n"))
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
	inv := r.Inventory
	if inv == nil || len(inv.VHBAs) != 2 || inv.Version != "4.2(3d)" || len(inv.Uplinks) != 2 {
		t.Fatalf("inventory %+v", inv)
	}
	v := inv.VHBAs[0]
	if v.WWPN != "20:00:00:25:b5:aa:00:01" || v.FI != "A" || v.Profile != "esx-a1" || v.Server != "sys/chassis-1/blade-1" {
		t.Errorf("vhba %+v", v)
	}
	if inv.Uplinks[0].Port != "1/1" || inv.Uplinks[1].State != "down" {
		t.Errorf("uplinks %+v", inv.Uplinks)
	}
	if f.logouts.Load() != 1 {
		t.Error("session not closed")
	}
	if strings.Join(f.methods, ",") != "aaaLogin,configResolveClass,configResolveClass,configResolveClass,aaaLogout" {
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

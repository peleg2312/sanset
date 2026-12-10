package ucs

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// pathSite puts a per-path answer in front of siteUCS: what[path][class]
// replaces the answer ("404", "html", or an XML answer); the rest goes to f.
type pathSite struct {
	f     *siteUCS
	mu    sync.Mutex
	what  map[string]map[string]string
	hits  map[string]int // path|class
	logon map[string]string
}

func (p *pathSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	class := ""
	if i := strings.Index(body, `classId="`); i >= 0 {
		class = body[i+9:]
		class = class[:strings.Index(class, `"`)]
	}
	if strings.Contains(body, "<aaaLogin") {
		if a, ok := p.logon[r.URL.Path]; ok {
			if a == "404" {
				w.WriteHeader(404)
				return
			}
		}
	}
	p.mu.Lock()
	if p.hits == nil {
		p.hits = map[string]int{}
	}
	p.hits[r.URL.Path+"|"+class]++
	a, ok := p.what[r.URL.Path][class]
	p.mu.Unlock()
	if ok {
		switch a {
		case "404":
			w.WriteHeader(404)
		case "html":
			io.WriteString(w, "<html>sign in</html>")
		default:
			io.WriteString(w, a)
		}
		return
	}
	r.Body = io.NopCloser(strings.NewReader(body))
	p.f.ServeHTTP(w, r)
}

const unknownClass = `<configResolveClass response="yes" errorCode="103" errorDescr="unknown class"/>`

func runPathSite(t *testing.T, p *pathSite, cycles int) (*Collector, []Result) {
	t.Helper()
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, t.TempDir())
	var rs []Result
	now := time.Now()
	for i := 0; i < cycles; i++ {
		r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Hour+time.Duration(i)*time.Second))
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		rs = append(rs, r)
	}
	return col, rs
}

// A class central-mgr does not have is asked of resource-mgr (the ucscsdk
// dme argument), and the endpoint that answered is remembered.
func TestClassFoundOnOtherDME(t *testing.T) {
	for name, miss := range map[string]string{"error 103": unknownClass, "404": "404", "web page": "html"} {
		t.Run(name, func(t *testing.T) {
			p := &pathSite{f: &siteUCS{t: t}, what: map[string]map[string]string{"/xmlIM/central-mgr": {"fcPIo": miss}}}
			col, _ := runPathSite(t, p, 2)
			ups := 0
			for _, inv := range col.invs {
				ups += len(inv.Uplinks)
			}
			if ups == 0 {
				t.Fatal("no uplinks: fcPIo was not read from resource-mgr")
			}
			if p.hits["/xmlIM/central-mgr|fcPIo"] != 1 || p.hits["/xmlIM/resource-mgr|fcPIo"] < 2 {
				t.Errorf("hits %v: want central-mgr once (then remembered), resource-mgr every read", p.hits)
			}
		})
	}
}

// A class no endpoint has is optional: the source reads, says so once, and
// the next reads do not ask again this hour.
func TestClassAbsentEverywhereRemembered(t *testing.T) {
	var what = map[string]map[string]string{}
	for _, path := range append([]string{"/xmlIM/central-mgr"}, centralDMEs...) {
		what[path] = map[string]string{"dcxVc": unknownClass, "fabricFcSanPc": "404"}
	}
	p := &pathSite{f: &siteUCS{t: t}, what: what}
	col, _ := runPathSite(t, p, 3)
	n := 0
	for path := range what {
		n += p.hits[path+"|dcxVc"]
	}
	if n != 1+len(centralDMEs) {
		t.Errorf("dcxVc asked %d times in 3 reads, want %d (every endpoint once, then remembered)", n, 1+len(centralDMEs))
	}
	if len(col.invs) == 0 || len(col.invs[0].VHBAs) == 0 {
		t.Errorf("source did not read: %+v", col.invs)
	}
	found := false
	for _, l := range col.c.Issues() {
		found = found || strings.Contains(l, "is not on this UCS version")
	}
	if !found {
		t.Errorf("no plain line for the absent class: %v", col.c.Issues())
	}
}

// fcPIo missing on this release: the FC uplink port config names the ports.
func TestUplinksFromSanEp(t *testing.T) {
	what := map[string]map[string]string{}
	for _, path := range append([]string{"/xmlIM/central-mgr"}, centralDMEs...) {
		what[path] = map[string]string{"fcPIo": unknownClass}
	}
	what["/xmlIM/central-mgr"]["fabricFcSanEp"] = answerOf("fabricFcSanEp",
		`<fabricFcSanEp dn="compute/sys-1008/fabric/san/A/phys-switch-A-slot-1-port-1" switchId="A" slotId="1" portId="1" aggrPortId="0" adminState="enabled" ifRole="network" operState="up"/>`+
			`<fabricFcSanEp dn="compute/sys-1008/fabric/san/B/phys-switch-B-slot-1-port-1" switchId="B" slotId="1" portId="1" adminState="disabled" operState="admin-down"/>`)
	p := &pathSite{f: &siteUCS{t: t}, what: what}
	col, _ := runPathSite(t, p, 1)
	d := byDomain(col.invs)["ucs-dc1"]
	if d == nil || len(d.Uplinks) != 1 || d.Uplinks[0].FI != "A" || d.Uplinks[0].Port != "1/1" || d.Uplinks[0].State != "up" {
		t.Fatalf("uplinks %+v", d)
	}
}

// A configured endpoint that is not there falls back to the mode's own.
func TestLoginEndpointFallback(t *testing.T) {
	p := &pathSite{f: &siteUCS{t: t}, logon: map[string]string{"/xmlIM/bogus": "404"}}
	srv := httptest.NewServer(p)
	defer srv.Close()
	src := sourceMode(t, srv.URL, "central")
	src.UCS.Endpoint = "/xmlIM/bogus"
	c, _ := New(src, nil)
	s, err := c.Login(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.Close(context.Background())
	if c.path != "/xmlIM/central-mgr" {
		t.Errorf("path %q", c.path)
	}
}

func TestNotHere(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&APIError{Method: "configResolveClass", Code: "103", Descr: "unknown class"}, true},
		{&APIError{Method: "configResolveClass", Code: "100", Descr: "XML PARSING ERROR: classId 'fcFoo' is not valid"}, true},
		{&APIError{Method: "configResolveClass", Code: "1", Descr: "query result too large"}, false},
		{&APIError{Method: "configResolveClass", Code: "552", Descr: "Authorization required"}, false},
		{ErrNotUCS, true},
	} {
		if got := notHere(tc.err); got != tc.want {
			t.Errorf("%v: %v", tc.err, got)
		}
	}
}

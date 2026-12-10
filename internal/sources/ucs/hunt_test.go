package ucs

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// siteUCS is a UCS Central (testdata/central) that behaves like a real
// site: per-class answers can be replaced, cookies expire, sessions are
// counted.
type siteUCS struct {
	t        *testing.T
	mu       sync.Mutex
	override map[string]string // classId -> whole answer
	// expireAfter: the first cookie stops working after this many reads (0: never).
	expireAfter int
	loginErr    string // aaaLogin answer after the first login, if set
	logins      int
	open        map[string]int // cookie -> reads done; present while logged in
	classes     []string
	refreshes   int
	// before runs (unlocked) before a request is answered: method or class.
	before func(what string)
	// loginAnswer, when set, replaces the aaaLogin answer (a session is
	// still opened on the server, as when the answer is lost).
	loginAnswer string
}

func (f *siteUCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var req struct {
		XMLName xml.Name
		Cookie  string `xml:"cookie,attr"`
		InC     string `xml:"inCookie,attr"`
		ClassID string `xml:"classId,attr"`
	}
	if err := xml.Unmarshal(b, &req); err != nil {
		f.t.Fatalf("bad xml %q: %v", b, err)
	}
	if f.before != nil {
		w := req.XMLName.Local
		if req.ClassID != "" {
			w = req.ClassID
		}
		f.before(w)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open == nil {
		f.open = map[string]int{}
	}
	switch req.XMLName.Local {
	case "aaaLogin":
		if f.logins > 0 && f.loginErr != "" {
			w.Write([]byte(f.loginErr))
			return
		}
		f.logins++
		c := "c" + strconv.Itoa(f.logins)
		f.open[c] = 0
		if f.loginAnswer != "" {
			w.Write([]byte(f.loginAnswer))
			return
		}
		w.Write([]byte(`<aaaLogin response="yes" outCookie="` + c + `" outVersion="2.0(1q)" outRefreshPeriod="600"/>`))
	case "aaaRefresh":
		n, ok := f.open[req.InC]
		if !ok {
			w.Write([]byte(`<aaaRefresh response="yes" errorCode="552" errorDescr="Authorization required"/>`))
			return
		}
		f.refreshes++
		delete(f.open, req.InC)
		c := req.InC + "r"
		f.open[c] = n
		w.Write([]byte(`<aaaRefresh response="yes" outCookie="` + c + `" outRefreshPeriod="600"/>`))
	case "aaaLogout":
		delete(f.open, req.InC)
		w.Write([]byte(`<aaaLogout response="yes" outStatus="success"/>`))
	case "configResolveClass":
		n, ok := f.open[req.Cookie]
		if ok && req.Cookie == "c1" && f.expireAfter > 0 && n >= f.expireAfter {
			delete(f.open, "c1") // timed out on the server
			ok = false
		}
		if !ok {
			w.Write([]byte(`<configResolveClass response="yes" errorCode="552" errorDescr="Authorization required"/>`))
			return
		}
		f.open[req.Cookie] = n + 1
		f.classes = append(f.classes, req.ClassID)
		if a, ok := f.override[req.ClassID]; ok {
			w.Write([]byte(a))
			return
		}
		raw, err := os.ReadFile(filepath.Join("testdata", "central", req.ClassID+".xml"))
		if err != nil {
			w.Write([]byte(`<configResolveClass response="yes" errorCode="103" errorDescr="unknown class"/>`))
			return
		}
		w.Write(raw)
	}
}

func answerOf(class, rows string) string {
	return `<configResolveClass response="yes" classId="` + class + `"><outConfigs>` + rows + `</outConfigs></configResolveClass>`
}

func centralCycle(t *testing.T, f *siteUCS, dir string) (*Collector, Result, error) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, dir)
	r, err := col.Cycle(context.Background(), time.Now())
	return col, r, err
}

func byDomain(invs []*Inventory) map[string]*Inventory {
	m := map[string]*Inventory{}
	for _, inv := range invs {
		m[inv.Domain] = inv
	}
	return m
}

func TestUsableWWPN(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		bad  bool
	}{
		{"20:00:00:25:B5:AA:00:01", "20:00:00:25:b5:aa:00:01", false},
		{"20000025B5AA0001", "20:00:00:25:b5:aa:00:01", false},
		{"0x20000025b5aa0001", "20:00:00:25:b5:aa:00:01", false},
		{"20-00-00-25-b5-aa-00-01", "20:00:00:25:b5:aa:00:01", false},
		{" 20:00:00:25:b5:aa:00:01 ", "20:00:00:25:b5:aa:00:01", false},
		{"00:00:00:00:00:00:00:00", "", false}, // unassigned vHBA
		{"0", "", false},
		{"", "", false},
		{"derived", "", false},
		{"N/A", "", true},
		{"not-applicable", "", true},
		{"20:00:00:25:b5:aa:00", "", true},
		{"zz:00:00:25:b5:aa:00:01", "", true},
	} {
		w, bad := usableWWPN(tc.in)
		if w != tc.want || bad != tc.bad {
			t.Errorf("%q: got %q %v, want %q %v", tc.in, w, bad, tc.want, tc.bad)
		}
	}
}

// The cookie times out after two reads of the hourly read: SANset logs in
// once more, finishes the read, and leaves no session open.
func TestSessionExpiredRelogin(t *testing.T) {
	f := &siteUCS{t: t, expireAfter: 2}
	col, r, err := centralCycle(t, f, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 || len(f.open) != 0 {
		t.Errorf("logins %d, sessions left open %v", f.logins, f.open)
	}
	if len(r.Changed) != 3 || len(byDomain(r.Changed)["ucs-dc1"].Uplinks) != 2 {
		t.Errorf("inventory %+v", r.Changed)
	}
	if is := col.c.Issues(); len(is) != 1 || !strings.Contains(is[0], "logged in again once") {
		t.Errorf("issues %v", is)
	}
	// A server that refuses the new login too: the read fails, one extra
	// login only, nothing left open.
	f2 := &siteUCS{t: t, expireAfter: 1, loginErr: `<aaaLogin response="yes" errorCode="572" errorDescr="User reached maximum session limit"/>`}
	if _, _, err := centralCycle(t, f2, t.TempDir()); err == nil || !strings.Contains(err.Error(), "552") {
		t.Errorf("err %v", err)
	}
	if len(f2.open) != 0 {
		t.Errorf("open %v", f2.open)
	}
}

func TestSessionExpiredKinds(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&APIError{"configResolveClass", "552", "Authorization required"}, true},
		{&APIError{"configResolveClass", "1", "invalid cookie"}, true},
		{&APIError{"configResolveClass", "572", "User reached maximum session limit"}, false},
		{&APIError{"configResolveClass", "103", "unknown class"}, false},
		{&APIError{"aaaLogin", "552", "Authorization required"}, false},
		{io.EOF, false},
	} {
		if got := sessionExpired(tc.err); got != tc.want {
			t.Errorf("%v: %v", tc.err, got)
		}
	}
}

// Central answers adaptorHostFcIf with nothing (or refuses it): the vHBAs
// come from the service profiles; an unassociated profile is left out.
func TestCentralProfilesFallback(t *testing.T) {
	ls := answerOf("lsServer", `
<lsServer dn="org-root/org-ESX/ls-esx-a1" name="esx-a1" pnDn="compute/sys-1008/chassis-1/blade-1" assocState="associated"/>
<lsServer dn="compute/sys-1009/org-root/ls-db-01" name="db-01" pnDn="sys/rack-unit-4" assocState="associated"/>
<lsServer dn="org-root/org-ESX/ls-spare" name="spare" pnDn="" assocState="unassociated"/>`)
	vn := answerOf("vnicFc", `
<vnicFc dn="org-root/org-ESX/ls-esx-a1/fc-fc0" name="fc0" addr="20:00:00:25:B5:AA:00:01" switchId="A"/>
<vnicFc dn="org-root/org-ESX/ls-esx-a1/fc-fc1" name="fc1" addr="20:00:00:25:B5:AA:00:03" switchId="b"/>
<vnicFc dn="compute/sys-1009/org-root/ls-db-01/fc-vhba-a" name="vhba-a" addr="20:00:00:25:b5:bb:00:01" switchId="A"/>
<vnicFc dn="org-root/org-ESX/ls-spare/fc-fc0" name="fc0" addr="20:00:00:25:b5:ee:00:01" switchId="A"/>`)
	for name, adaptors := range map[string]string{
		"empty":   answerOf("adaptorHostFcIf", ""),
		"refused": `<configResolveClass response="yes" errorCode="103" errorDescr="unknown class"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &siteUCS{t: t, override: map[string]string{"adaptorHostFcIf": adaptors, "lsServer": ls, "vnicFc": vn}}
			col, r, err := centralCycle(t, f, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			d := byDomain(r.Changed)
			d1, d2 := d["ucs-dc1"], d["ucs-dc2"]
			if d1 == nil || len(d1.VHBAs) != 2 || d1.VHBAs[1].FI != "B" || d1.VHBAs[0].Server != "chassis-1/blade-1" || d1.VHBAs[0].Profile != "esx-a1" || d1.VHBAs[0].Name != "fc0" {
				t.Fatalf("dc1 %+v", d1)
			}
			if d2 == nil || len(d2.VHBAs) != 1 || d2.VHBAs[0].Server != "rack-unit-4" {
				t.Errorf("dc2 %+v", d2)
			}
			is := strings.Join(col.c.Issues(), "\n")
			if !strings.Contains(is, "3 vHBAs read from service profiles") || !strings.Contains(is, `1 vHBAs of service profiles not associated with a server ("org-root/org-ESX/ls-spare"): left out`) {
				t.Errorf("issues %s", is)
			}
		})
	}
	// Both refused: the read fails as before (the last good files stay).
	f := &siteUCS{t: t, override: map[string]string{"adaptorHostFcIf": `<configResolveClass response="yes" errorCode="103" errorDescr="x"/>`,
		"lsServer": `<configResolveClass response="yes" errorCode="103" errorDescr="x"/>`}}
	if _, _, err := centralCycle(t, f, t.TempDir()); err == nil {
		t.Error("want error")
	}
}

// One refused best-effort class (an error answer in a 200) no longer fails
// the hourly read or empties uplinks, port-channels and pinning: the last
// good ones are kept.
func TestClassRefusedKept(t *testing.T) {
	dir := t.TempDir()
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, dir)
	now := time.Now()
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	before := byDomain(col.invs)["ucs-dc2"]
	if len(before.Uplinks) != 1 || before.Uplinks[0].PortChannel != "20" || len(before.PortChannels) != 1 || before.VHBAs[0].Pinned != "pc-20" {
		t.Fatalf("first read %+v", before)
	}
	refused := `<configResolveClass response="yes" errorCode="1" errorDescr="query result too large"/>`
	f.override = map[string]string{"fcPIo": refused, "fabricFcSanPc": refused, "dcxVc": refused, "fabricFcSanPcEp": refused}
	r, err := col.Cycle(context.Background(), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Changed) != 0 {
		t.Errorf("changed %d domains on a refused class", len(r.Changed))
	}
	after := byDomain(col.invs)["ucs-dc2"]
	if len(after.Uplinks) != 1 || after.Uplinks[0].PortChannel != "20" || len(after.PortChannels) != 1 || !after.Circuits || after.VHBAs[0].Pinned != "pc-20" {
		t.Errorf("kept %+v", after)
	}
	if is := strings.Join(c.Issues(), "\n"); !strings.Contains(is, "fcPIo refused") {
		t.Errorf("issues %s", is)
	}
	// Only the port-channel members refused: membership kept on fresh uplinks.
	f.override = map[string]string{"fabricFcSanPcEp": refused}
	if _, err := col.Cycle(context.Background(), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if u := byDomain(col.invs)["ucs-dc2"].Uplinks; len(u) != 1 || u[0].PortChannel != "20" {
		t.Errorf("members %+v", u)
	}
}

// WWPNs in odd forms, "N/A", lower-case FI letters in attributes and dns.
func TestCentralOddValues(t *testing.T) {
	f := &siteUCS{t: t, override: map[string]string{
		"adaptorHostFcIf": answerOf("adaptorHostFcIf", `
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-1/adaptor-1/host-fc-1" wwn="20000025B5AA0001" switchId="a" vnicDn="org-root/ls-esx-a1/fc-fc0"/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-1/adaptor-1/host-fc-2" wwn="0x20000025b5aa0003" switchId="B" vnicDn="org-root/ls-esx-a1/fc-fc1"/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-2/adaptor-1/host-fc-1" wwn="N/A" switchId="A" vnicDn="org-root/ls-esx-a2/fc-fc0"/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-2/adaptor-1/host-fc-2" wwn="N/A" switchId="B" vnicDn="org-root/ls-esx-a2/fc-fc1"/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-3/adaptor-1/host-fc-1" wwn="00:00:00:00:00:00:00:00" switchId="A" vnicDn=""/>
<adaptorHostFcIf dn="compute/sys-1008/chassis-1/blade-4/adaptor-1/host-fc-1" wwn="20:00:00:25:b5:aa:00:09" switchId="NONE" vnicDn=""/>
<adaptorHostFcIf dn="compute/sys-1009/rack-unit-4/adaptor-1/host-fc-1" wwn="20:00:00:25:b5:bb:00:01" switchId="A" vnicDn="org-root/ls-db-01/fc-vhba-a"/>`),
		"fcPIo": answerOf("fcPIo", `<fcPIo dn="compute/sys-1008/switch-a/slot-1/switch-fc/port-1" operState="up"/>`),
	}}
	col, r, err := centralCycle(t, f, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d1 := byDomain(r.Changed)["ucs-dc1"]
	// "N/A" with no vnicFc/vnicFcIf to read it from: kept, keyed by profile, name, FI.
	if len(d1.VHBAs) != 4 || d1.VHBAs[0].WWPN != "20:00:00:25:b5:aa:00:01" || d1.VHBAs[0].FI != "A" || d1.VHBAs[1].WWPN != "20:00:00:25:b5:aa:00:03" ||
		d1.VHBAs[2].WWPN != "" || d1.VHBAs[2].Profile != "esx-a2" || d1.VHBAs[2].Name != "fc0" || d1.VHBAs[2].FI != "A" ||
		d1.VHBAs[3].WWPN != "" || d1.VHBAs[3].Name != "fc1" || d1.VHBAs[3].FI != "B" {
		t.Errorf("vhbas %+v", d1.VHBAs)
	}
	if len(d1.Uplinks) != 1 || d1.Uplinks[0].FI != "A" {
		t.Errorf("uplinks %+v", d1.Uplinks)
	}
	is := strings.Join(col.c.Issues(), "\n")
	if !strings.Contains(is, `2 vHBAs have no readable WWPN in any UCS class (e.g. esx-a2/fc0 on FI A)`) || !strings.Contains(is, `1 vHBAs not on fabric interconnect A or B (switchId) ("NONE")`) {
		t.Errorf("issues %s", is)
	}
	if fi, port, ok := portOf("compute/sys-1/fabric/san/b/pc-20/stats"); !ok || fi != "B" || port != "pc-20" {
		t.Errorf("portOf %s %s", fi, port)
	}
}

func TestUCSTimeZones(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		now  time.Time
		want time.Time
	}{
		{"2026-12-09T09:55:00.000", now, now.Add(-5 * time.Minute)},
		{"2026-12-09T09:55:00.000Z", now, now.Add(-5 * time.Minute)},
		{"2026-12-09T11:55:00.000+02:00", now, now.Add(-5 * time.Minute)},
		{"2026-12-09T11:55:00.000", now, now},                        // FI local time, 2 h off: not trusted
		{"2026-12-09T09:42:00.000", now, now.Add(-18 * time.Minute)}, // 15-min stats reporting + drift: kept
		{"2026-12-09T09:30:00.000", now, now},                        // 30 min off (half-hour zone): not trusted
		{"never", now, now},
		{"2026-12-01T08:00:00.000Z", time.Time{}, time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}, // fault created
	} {
		if got := ucsTime(tc.in, tc.now); !got.Equal(tc.want) {
			t.Errorf("%q: %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestDupWWPNs(t *testing.T) {
	a := &Inventory{Domain: "dc1", VHBAs: []VHBA{{WWPN: "20:00:00:25:b5:00:00:01"}, {WWPN: "20:00:00:25:b5:00:00:02"}}}
	b := &Inventory{Domain: "dc2", VHBAs: []VHBA{{WWPN: "20:00:00:25:b5:00:00:01"}}}
	if got := dupWWPNs([]*Inventory{a, b}); !strings.HasPrefix(got, "1 WWPNs (e.g. 20:00:00:25:b5:00:00:01 in dc1, dc2)") {
		t.Errorf("%q", got)
	}
	if got := dupWWPNs([]*Inventory{a}); got != "" {
		t.Errorf("%q", got)
	}
}

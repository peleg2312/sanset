package ucs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every answer that is not UCS XML is an error with a reason, never "0
// objects": proxy sign-in pages answer 200 too.
func TestAnswerNotUCS(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		objects          int
		code             string
	}{
		{"ok", answerOf("computeSystem", `<computeSystem dn="compute/sys-1" id="1"/><computeSystem dn="compute/sys-2" id="2"/>`), "", 2, ""},
		{"ok with prolog", `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + answerOf("computeSystem", ""), "", 0, ""},
		{"error attr", `<configResolveClass response="yes" errorCode="552" errorDescr="Authorization required"/>`, "", 0, "552"},
		{"error root", `<error cookie="" response="yes" errorCode="103" invocationResult="unidentified-fail" errorDescr="unknown class"/>`, "", 0, "103"},
		{"error root no code", `<error response="yes" errorDescr="x"/>`, "", 0, "error"},
		{"xhtml sign-in page", `<html><head><title>Sign in</title></head><body>proxy</body></html>`, "HTML page", 0, ""},
		{"html5 page", "<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><title>Login</title></head></html>", "HTML page", 0, ""},
		{"other root", `<aaaLogin response="yes" outCookie="x"/>`, "root <aaaLogin>", 0, ""},
		{"empty", "", "empty answer", 0, ""},
		{"text", "Service Unavailable", "no XML element", 0, ""},
		{"cut mid objects", `<configResolveClass response="yes"><outConfigs><computeSystem dn="compute/sys-1" id="1"/><computeSy`, "cut or broken after 1 objects", 0, ""},
		{"cut after objects", `<configResolveClass response="yes"><outConfigs><computeSystem dn="compute/sys-1" id="1"/>`, "after 1 objects", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a answer
			err := (&answerReader{method: "configResolveClass", out: &a}).DecodeStream(strings.NewReader(tc.body))
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(a.OutConfigs.Items) != tc.objects || a.ErrorCode != tc.code {
				t.Errorf("objects %d code %q", len(a.OutConfigs.Items), a.ErrorCode)
			}
		})
	}
}

// A proxy page or a broken answer for computeSystem fails the hourly read
// with a clear reason, keeps nothing open, and does not touch the files.
func TestCentralNotUCSAnswerFails(t *testing.T) {
	for name, ans := range map[string]string{
		"html":       `<html><body>Please sign in</body></html>`,
		"no domains": answerOf("computeSystem", ""),
		"error root": `<error response="yes" errorCode="1" errorDescr="internal error"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &siteUCS{t: t, override: map[string]string{"computeSystem": ans}}
			_, r, err := centralCycle(t, f, t.TempDir())
			if err == nil || r.Pull.OK {
				t.Fatalf("want an error, got %v", err)
			}
			if len(f.open) != 0 {
				t.Errorf("sessions left open %v", f.open)
			}
			if name == "no domains" && !errors.Is(err, ErrNoDomains) {
				t.Errorf("err %v", err)
			}
		})
	}
}

// Many cycles, with failures of every kind: every session opened is
// logged out.
func TestLogoutAlways(t *testing.T) {
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	bad := []map[string]string{
		nil,
		{"computeSystem": `<html/>`},
		{"adaptorHostFcIf": `<configResolveClass response="yes" errorCode="1" errorDescr="x"/>`, "lsServer": `<error errorCode="1" errorDescr="x"/>`},
		{"faultInst": `<configResolveClass response="yes"><outConfigs><faultInst`},
		{"computeSystem": answerOf("computeSystem", "")},
	}
	for i := 0; i < 20; i++ {
		f.mu.Lock()
		f.override = bad[i%len(bad)]
		f.mu.Unlock()
		col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Hour))
	}
	// Cancelled mid-read (leader lost, shutdown): still logged out.
	ctx, cancel := context.WithCancel(context.Background())
	f.mu.Lock()
	f.override = nil
	f.mu.Unlock()
	f.before = func(w string) {
		if w == "adaptorHostFcIf" {
			cancel()
		}
	}
	if _, err := col.Cycle(ctx, now.Add(30*time.Hour)); err == nil {
		t.Error("cancelled cycle: want an error")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logins != 21 || len(f.open) != 0 {
		t.Errorf("logins %d, open %v", f.logins, f.open)
	}
}

// A session older than its refresh period less a minute is refreshed
// before the next call, so a slow hourly read or probe keeps its cookie.
func TestRefreshBeforeExpiry(t *testing.T) {
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	t0 := time.Now()
	defer func() { clock = time.Now }()
	clock = func() time.Time { return t0 }
	s, err := c.Login(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.refresh != 600*time.Second {
		t.Fatalf("refresh %v", s.refresh)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		at        time.Duration
		refreshes int
	}{{0, 0}, {500 * time.Second, 0}, {541 * time.Second, 1}, {900 * time.Second, 1}, {1090 * time.Second, 2}} {
		clock = func() time.Time { return t0.Add(tc.at) }
		if _, err := s.Resolve(ctx, "computeSystem"); err != nil {
			t.Fatal(err)
		}
		if s.Refreshes != tc.refreshes || f.refreshes != tc.refreshes {
			t.Errorf("at %v: refreshes %d (server %d), want %d", tc.at, s.Refreshes, f.refreshes, tc.refreshes)
		}
	}
	s.Close(ctx)
	s.Close(ctx) // twice is once
	if len(f.open) != 0 || f.logins != 1 {
		t.Errorf("open %v logins %d", f.open, f.logins)
	}
}

// Login errors carry a plain reason; the session cap is never answered
// with another login.
func TestLoginErrorHints(t *testing.T) {
	for _, tc := range []struct{ answer, want string }{
		{`<aaaLogin response="yes" errorCode="572" errorDescr="User reached maximum session limit"/>`, "32 per user"},
		{`<aaaLogin cookie="" response="yes" errorCode="551" invocationResult="unidentified-fail" errorDescr="Authentication failed"/>`, "wrong user name or password"},
		{`<aaaLogin response="yes"/>`, "no cookie"},
		{`<html><body>sign in</body></html>`, "HTML page"},
	} {
		f := &siteUCS{t: t, loginAnswer: tc.answer}
		_, _, err := centralCycle(t, f, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.answer, err, tc.want)
		}
		if f.logins != 1 {
			t.Errorf("%s: logins %d", tc.answer, f.logins)
		}
	}
}

// A Central that does not answer aaaLogin in time is not asked again in
// the same cycle: a repeated login whose first try reached Central leaves
// a session SANset has no cookie for.
func TestLoginTimeoutNotRetried(t *testing.T) {
	old := AnswerWait
	AnswerWait = 100 * time.Millisecond
	defer func() { AnswerWait = old }()
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(string(b), "<aaaLogin") {
			logins.Add(1)
			time.Sleep(300 * time.Millisecond)
		}
		w.Write([]byte(`<aaaLogin response="yes" outCookie="x"/>`))
	}))
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	_, err := c.Login(context.Background())
	if err == nil || logins.Load() != 1 {
		t.Fatalf("err %v, logins %d", err, logins.Load())
	}
	if is := strings.Join(c.Issues(), "\n"); !strings.Contains(is, "not tried again") {
		t.Errorf("issues %s", is)
	}
}

const lostDC2 = `<extpolClient dn="extpol/reg/clients/client-1008" id="1008" name="ucs-dc1" operState="registered" suspendState="off" connectionState="connected"/>
<extpolClient dn="extpol/reg/clients/client-1009" id="1009" name="ucs-dc2" operState="lost-visibility" suspendState="off" connectionState="lost-connectivity"/>
<extpolClient dn="extpol/reg/clients/client-1010" id="1010" name="" operState="registered" suspendState="on" connectionState="connected"/>`

// A domain Central lost sight of keeps its last good FI data, marked
// stale, for as long as that lasts (not three hours), and comes back when
// Central sees it again.
func TestDomainLostVisibility(t *testing.T) {
	dir := t.TempDir()
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, dir)
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	before := byDomain(r.Changed)["ucs-dc2"]
	if before == nil || len(before.VHBAs) == 0 || before.Stale {
		t.Fatalf("dc2 %+v", before)
	}
	// Central lost dc2: it still lists it but answers nothing for it.
	f.mu.Lock()
	f.override = map[string]string{"extpolClient": answerOf("extpolClient", lostDC2), "adaptorHostFcIf": answerOf("adaptorHostFcIf", ""),
		"lsServer": answerOf("lsServer", ""), "vnicFc": answerOf("vnicFc", "")}
	f.mu.Unlock()
	for i := 1; i <= 5; i++ {
		r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		d := byDomain(col.invs)["ucs-dc2"]
		if d == nil || !d.Stale || len(d.VHBAs) != len(before.VHBAs) || !strings.Contains(d.StaleReason, "lost-visibility") || !d.StaleSince.Equal(now.Add(time.Hour)) {
			t.Fatalf("read %d: dc2 %+v", i, d)
		}
		if d3 := byDomain(col.invs)["sys-1010"]; d3 == nil || !d3.Stale || !strings.Contains(d3.StaleReason, "suspended") {
			t.Fatalf("read %d: sys-1010 %+v", i, d3)
		}
		found := false
		for _, s := range r.State {
			if s.Name == "sanset_ucs_domain_stale" && len(s.Labels) >= 1 && s.Labels[0].Value == "ucs-dc2" && s.Value == 1 {
				found = true
			}
		}
		if !found {
			t.Fatalf("read %d: no stale metric", i)
		}
	}
	// Seen again.
	f.mu.Lock()
	f.override = nil
	f.mu.Unlock()
	if _, err := col.Cycle(context.Background(), now.Add(7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if d := byDomain(col.invs)["ucs-dc2"]; d == nil || d.Stale || len(d.VHBAs) != len(before.VHBAs) {
		t.Fatalf("dc2 back %+v", d)
	}
	saved, _ := LoadDir(dir)
	for _, inv := range saved {
		if inv.Stale {
			t.Errorf("saved %s still stale", inv.Domain)
		}
	}
}

// The shrink guard counts each domain on its own: a healthy domain no
// longer resets the count of a shrunk one.
func TestGuardPerDomain(t *testing.T) {
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	// dc1 (sys-1008) loses all its vHBAs for good; dc2 stays as it was.
	full := readTestdata(t, "adaptorHostFcIf")
	var keep []string
	for _, l := range strings.Split(full, "\n") {
		if !strings.Contains(l, "compute/sys-1008/") {
			keep = append(keep, l)
		}
	}
	f.mu.Lock()
	f.override = map[string]string{"adaptorHostFcIf": strings.Join(keep, "\n")}
	f.mu.Unlock()
	var n []int
	for i := 1; i <= 3; i++ {
		if _, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		n = append(n, len(byDomain(col.invs)["ucs-dc1"].VHBAs))
	}
	if n[0] == 0 || n[1] == 0 || n[2] != 0 {
		t.Errorf("dc1 vHBAs per read %v, want kept twice then 0", n)
	}
}

// A domain renamed in Central is not kept under its old name for three
// hours (its vHBAs would be in two domains).
func TestDomainRenamed(t *testing.T) {
	f := &siteUCS{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(sourceMode(t, srv.URL, "central"), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.override = map[string]string{"computeSystem": strings.Replace(readTestdata(t, "computeSystem"), `name="ucs-dc2"`, `name="ucs-dc2-new"`, 1)}
	f.mu.Unlock()
	if _, err := col.Cycle(context.Background(), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	d := byDomain(col.invs)
	if d["ucs-dc2"] != nil || d["ucs-dc2-new"] == nil || len(col.invs) != 3 {
		t.Errorf("domains %v", d)
	}
}

// Duplicate names go to the lowest numeric id, whatever the text order.
func TestDuplicateNamesNumericOrder(t *testing.T) {
	f := &siteUCS{t: t, override: map[string]string{"computeSystem": answerOf("computeSystem",
		`<computeSystem dn="compute/sys-1010" id="1010" name="ucs-dc1"/><computeSystem dn="compute/sys-999" id="999" name="ucs-dc1"/>`)}}
	col, _, err := centralCycle(t, f, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := byDomain(col.invs)
	if d["ucs-dc1"] == nil || d["ucs-dc1"].SysID != "999" || d["ucs-dc1 sys-1010"] == nil {
		t.Errorf("domains %v", d)
	}
}

func readTestdata(t *testing.T, class string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/central/" + class + ".xml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

package sim

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// ucsAnswer posts one XML API request to the fake Central.
func ucsAnswer(e *Estate, body string) string {
	r := httptest.NewRequest("POST", "/xmlIM/central-mgr", strings.NewReader(body))
	w := httptest.NewRecorder()
	e.UCSCentral().ServeHTTP(w, r)
	return w.Body.String()
}

// ucsCollector runs the real UCS collector against the fake Central.
func ucsCollector(t *testing.T, e *Estate) *ucs.Collector {
	t.Helper()
	return ucsCollectorFor(t, e.UCSCentral())
}

func ucsCollectorFor(t *testing.T, h http.Handler) *ucs.Collector {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: central, type: ucs, url: https://central, username: ro, password_file: " + pw + ", ucs: {mode: central}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	src := cfg.Sources[0]
	src.URL = srv.URL
	src.Budget.MaxCallsPerSecond = 1000
	c, err := ucs.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ucs.NewCollector(c, t.TempDir())
}

func ucsVHBAs(r ucs.Result) (n int, wwpns map[string]bool) {
	wwpns = map[string]bool{}
	for _, inv := range r.Changed {
		for _, v := range inv.VHBAs {
			n++
			wwpns[v.WWPN] = true
		}
	}
	return n, wwpns
}

func TestUCSSiteFaults(t *testing.T) {
	clean := New(Small, 1)
	clean.SetFaults("")
	base, err := ucsCollector(t, clean).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := ucsVHBAs(base)
	if want == 0 {
		t.Fatal("no vHBAs in the clean estate")
	}

	t.Run(FaultUCSSessionExpiry, func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultUCSSessionExpiry)
		if a := ucsAnswer(e, `<aaaLogin inName="x" inPassword="y"/>`); !strings.Contains(a, `outCookie="sim-cookie-1"`) {
			t.Fatalf("login %s", a)
		}
		for i := 0; i < 3; i++ {
			a := ucsAnswer(e, `<configResolveClass cookie="sim-cookie-1" classId="computeSystem"/>`)
			if expired := strings.Contains(a, `errorCode="552"`); expired != (i == 2) {
				t.Fatalf("read %d: %s", i, a[:min(len(a), 120)])
			}
		}
		r, err := ucsCollector(t, New(Small, 1).with(FaultUCSSessionExpiry)).Cycle(context.Background(), time.Now())
		if n, _ := ucsVHBAs(r); err != nil || n != want {
			t.Errorf("collector: %v, %d vHBAs, want %d", err, n, want)
		}
	})

	t.Run(FaultUCSOddWWPNs, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSOddWWPNs)
		a := ucsAnswer(e, `<configResolveClass cookie="c" classId="adaptorHostFcIf"/>`)
		if !strings.Contains(a, `wwn="N/A"`) || !strings.Contains(a, `wwn="0x`) || !strings.Contains(a, `switchId="a"`) {
			t.Fatalf("answer not changed: %s", a[:min(len(a), 300)])
		}
		col := ucsCollector(t, e)
		r, err := col.Cycle(context.Background(), time.Now())
		n, ws := ucsVHBAs(r)
		if err != nil || n != want {
			t.Fatalf("collector: %v, %d vHBAs, want all %d (forms read from vnicFc/vnicFcIf, rest keyed by profile)", err, n, want)
		}
		keyless, from := 0, map[string]int{}
		for _, inv := range r.Changed {
			for _, v := range inv.VHBAs {
				switch {
				case v.WWPN == "":
					keyless++
					if v.Profile == "" || v.Name == "" || (v.FI != "A" && v.FI != "B") {
						t.Errorf("keyless vHBA not keyed: %+v", v)
					}
				case len(v.WWPN) != 23 || v.WWPN != strings.ToLower(v.WWPN):
					t.Errorf("wwpn %q", v.WWPN)
				}
				from[v.WWPNFrom]++
			}
		}
		// every 21st vHBA is unreadable everywhere; the other 7th and 11th are
		// recovered from vnicFc addr or vnicFcIf initiator.
		if keyless != want/21 || keyless == 0 {
			t.Errorf("%d keyless vHBAs of %d, want %d", keyless, want, want/21)
		}
		if from["vnicFc addr"] == 0 || from["vnicFcIf initiator"] == 0 {
			t.Errorf("recovered from %v", from)
		}
		if ws["n/a"] || ws["derived"] {
			t.Errorf("placeholder kept as a WWPN: %v", ws)
		}
		is := strings.Join(ucsIssues(col), "\n")
		if !strings.Contains(is, "have no readable WWPN in any UCS class") || !strings.Contains(is, "read from vnicFc, vnicFcIf or adaptorHostFcIf instead") {
			t.Errorf("issues %s", is)
		}
	})

	t.Run(FaultUCSClassError, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSClassError)
		col := ucsCollector(t, e)
		now := time.Now()
		if _, err := col.Cycle(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		// Second hourly read: fcPIo and the port-channel classes refused.
		r, err := col.Cycle(context.Background(), now.Add(time.Hour))
		if err != nil || len(r.Changed) != 0 {
			t.Errorf("second read: %v, %d domains changed", err, len(r.Changed))
		}
		if a := ucsAnswer(e, `<configResolveClass cookie="c" classId="fcPIo"/>`); !strings.Contains(a, "errorCode") {
			t.Errorf("fcPIo %s", a)
		}
		up := 0
		for _, s := range r.State {
			if s.Name == "sanset_ucs_fc_uplink_up" {
				up++
			}
		}
		if up == 0 {
			t.Error("uplinks emptied by a refused fcPIo")
		}
	})

	t.Run(FaultUCSNoAdaptors, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSNoAdaptors)
		if a := ucsAnswer(e, `<configResolveClass cookie="c" classId="adaptorHostFcIf"/>`); strings.Contains(a, "<adaptorHostFcIf ") {
			t.Fatalf("adaptors answered")
		}
		col := ucsCollector(t, e)
		r, err := col.Cycle(context.Background(), time.Now())
		if n, _ := ucsVHBAs(r); err != nil || n != want {
			t.Errorf("collector: %v, %d vHBAs, want %d", err, n, want)
		}
		if is := strings.Join(ucsIssues(col), "\n"); !strings.Contains(is, "read from service profiles") || !strings.Contains(is, "not associated") {
			t.Errorf("issues %s", is)
		}
	})

	t.Run(FaultUCSZonedTimes, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSZonedTimes)
		a := ucsAnswer(e, `<configResolveClass cookie="c" classId="fcStats"/>`)
		if !strings.Contains(a, `Z"`) {
			t.Fatalf("fcStats %s", a[:min(len(a), 200)])
		}
		r, err := ucsCollector(t, e).Cycle(context.Background(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, s := range r.State {
			if s.Name != "sanset_ucs_fc_port_rx_bytes_total" {
				continue
			}
			n++
			if !s.Time.Equal(s.Time.Truncate(time.Minute)) { // the sim's timeCollected is on the minute
				t.Fatalf("counter stamped with read time, not timeCollected: %v", s.Time)
			}
		}
		if n == 0 {
			t.Error("no counters")
		}
	})
}

// with turns on fault modes and returns the estate.
func (e *Estate) with(modes ...string) *Estate {
	if err := e.SetFaults(strings.Join(modes, ",")); err != nil {
		panic(err)
	}
	return e
}

func ucsIssues(col *ucs.Collector) []string { return col.Client().Issues() }

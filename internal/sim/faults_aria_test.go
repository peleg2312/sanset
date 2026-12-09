package sim

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/aria"
)

func ariaCall(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

// Each aria-* mode changes the fake's answer.
func TestAriaFaultModes(t *testing.T) {
	now := time.Now()
	query := func(ids ...string) string {
		b, _ := json.Marshal(map[string]any{"resourceId": ids, "statKey": []string{"virtualDisk|totalReadLatency_average"},
			"begin": now.Add(-time.Hour).UnixMilli(), "end": now.UnixMilli()})
		return string(b)
	}
	list := func(h http.Handler) map[string]any {
		var out map[string]any
		json.Unmarshal(ariaCall(h, "GET", "/suite-api/api/resources?resourceKind=VirtualMachine&page=0&pageSize=1000", "").Body.Bytes(), &out)
		return out
	}
	e := New(Small, 1)
	first := AriaID(e.VMs[0])
	normal := ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query(first, AriaID(e.VMs[1]))).Body.String()
	if strings.Contains(normal, `"NaN"`) || strings.Contains(normal, "null") {
		t.Fatalf("normal answer already odd: %.200s", normal)
	}
	n := len(list(e.Aria(0))["resourceList"].([]any))

	t.Run("aria-odd-values", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaOddValues)
		ids := []string{AriaID(e.VMs[0]), AriaID(e.VMs[1]), AriaID(e.VMs[2])}
		body := ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query(ids...)).Body.String()
		if !strings.Contains(body, `"NaN"`) || !strings.Contains(body, "null") || !strings.Contains(body, `"Infinity"`) {
			t.Errorf("no odd values: %.300s", body)
		}
	})
	t.Run("aria-vanished", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaVanished)
		l := list(e.Aria(0))["resourceList"].([]any)
		if len(l) != n+1 {
			t.Fatalf("%d listed, want %d (one deleted VM more)", len(l), n+1)
		}
		ghost := l[len(l)-1].(map[string]any)["identifier"].(string)
		if w := ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query(first, ghost)); w.Code != 404 {
			t.Errorf("batch with the deleted VM: %d", w.Code)
		}
		if w := ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query(first)); w.Code != 200 {
			t.Errorf("batch without it: %d", w.Code)
		}
	})
	t.Run("aria-token-expiry", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaTokenExpiry)
		h := e.Aria(0)
		ariaCall(h, "POST", "/suite-api/api/auth/token/acquire", "{}")
		codes := []int{}
		for range 3 {
			codes = append(codes, ariaCall(h, "POST", "/suite-api/api/resources/stats/query", query(first)).Code)
		}
		ariaCall(h, "POST", "/suite-api/api/auth/token/acquire", "{}")
		codes = append(codes, ariaCall(h, "POST", "/suite-api/api/resources/stats/query", query(first)).Code)
		if want := []int{200, 200, 401, 200}; !equalInts(codes, want) {
			t.Errorf("codes %v, want %v", codes, want)
		}
	})
	t.Run("aria-paging", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaPaging)
		p := list(e.Aria(0))
		if _, ok := p["pageInfo"].(map[string]any)["totalCount"]; ok {
			t.Error("totalCount still sent")
		}
		if got := len(p["resourceList"].([]any)); got != min(100, n) {
			t.Errorf("%d on the page, want %d", got, min(100, n))
		}
	})
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The real Aria collector against all four modes at once: the cycle
// succeeds, every real VM is listed, the deleted one is left out, odd
// values are left out, and the token is renewed mid-cycle.
func TestAriaFaultsCollector(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(strings.Join([]string{FaultAriaOddValues, FaultAriaVanished, FaultAriaTokenExpiry, FaultAriaPaging}, ",")); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Aria(0))
	defer srv.Close()
	t.Setenv("SIM_PW", "x")
	src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Aria = config.AriaOptions{BatchSize: 50, PageSize: 1000, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	c, err := aria.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := aria.NewCollector(c)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := col.Cycle(ctx, time.Now())
	if err != nil || !r.Pull.OK {
		t.Fatalf("cycle failed: %v", err)
	}
	vms := 0
	for _, v := range e.VMs {
		n := 0
		for _, ch := range v.VC[2:] {
			n = n*10 + int(ch-'0')
		}
		if n%e.Scale.Arias == 0 {
			vms++
		}
	}
	if len(r.State) == 0 || r.State[0].Value != float64(vms+1) {
		t.Errorf("listed %v, want %d (all VMs and the deleted one, through capped pages with no totalCount)", r.State[0].Value, vms+1)
	}
	if c.Relogins() == 0 {
		t.Error("the token was never renewed")
	}
	if r.Pull.Objects < vms-src.Aria.BatchSize {
		t.Errorf("%d VMs with numbers of %d: one deleted VM must cost at most half a batch", r.Pull.Objects, vms)
	}
	// sanset probe says each in a plain line.
	pc, _ := aria.New(src, nil)
	rep := pc.Probe(ctx, time.Now())
	var lines []string
	for _, ch := range rep.Checks {
		lines = append(lines, ch.Detail)
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{"values SANset cannot read", "refused by the stats query", "logged in again", "no pageInfo.totalCount"} {
		if !strings.Contains(all, want) {
			t.Errorf("probe lines miss %q:\n%s", want, all)
		}
	}
	if rep.Err != "" {
		t.Errorf("probe failed: %s", rep.Err)
	}
	for _, s := range r.Samples {
		if s.Value != s.Value || s.Time.Before(time.Now().Add(-time.Hour)) {
			t.Fatalf("bad sample %+v", s)
		}
	}
}

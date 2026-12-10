package sim

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/aria"
)

// aria-not-existing, aria-powered-off and aria-unknown-key change the fake's
// answers, and the real collector handles them: deleted VMs left out (not
// asked), silent VMs re-fetched once only, the unknown key reported.
func TestAriaStateFaultModes(t *testing.T) {
	now := time.Now()
	query := func(keys []string, ids ...string) string {
		b, _ := json.Marshal(map[string]any{"resourceId": ids, "statKey": keys,
			"begin": now.Add(-time.Hour).UnixMilli(), "end": now.UnixMilli()})
		return string(b)
	}
	list := func(e *Estate) []any {
		var out map[string]any
		json.Unmarshal(ariaCall(e.Aria(0), "GET", "/suite-api/api/resources?resourceKind=VirtualMachine&page=0&pageSize=100000", "").Body.Bytes(), &out)
		return out["resourceList"].([]any)
	}
	n := len(list(New(Small, 1)))

	t.Run("aria-not-existing", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaNotExisting)
		l := list(e)
		if len(l) != n+3 {
			t.Fatalf("%d listed, want %d", len(l), n+3)
		}
		last := l[len(l)-1].(map[string]any)
		st := last["resourceStatusStates"].([]any)[0].(map[string]any)["resourceState"]
		if st != "NOT_EXISTING" {
			t.Errorf("deleted VM state %v", st)
		}
		body := ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query([]string{"cpu|readyPct"}, last["identifier"].(string))).Body.String()
		if strings.Contains(body, "resourceId") {
			t.Errorf("deleted VM has numbers: %.200s", body)
		}
	})
	t.Run("aria-powered-off", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaPoweredOff)
		var ids []string
		for _, v := range e.VMs {
			ids = append(ids, AriaID(v))
		}
		var out struct{ Values []any }
		json.Unmarshal(ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query([]string{"cpu|readyPct"}, ids...)).Body.Bytes(), &out)
		if len(out.Values) == 0 || len(out.Values) == len(ids) {
			t.Errorf("%d of %d VMs answered, want some left out", len(out.Values), len(ids))
		}
	})
	t.Run("aria-unknown-key", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(FaultAriaUnknownKey)
		body := ariaCall(e.Aria(0), "POST", "/suite-api/api/resources/stats/query", query([]string{"cpu|readyPct", ariaUnknownKey}, AriaID(e.VMs[0]))).Body.String()
		if strings.Contains(body, ariaUnknownKey) || !strings.Contains(body, "cpu|readyPct") {
			t.Errorf("answer %.300s", body)
		}
	})

	t.Run("collector", func(t *testing.T) {
		e := New(Small, 1)
		e.SetFaults(strings.Join([]string{FaultAriaNotExisting, FaultAriaPoweredOff, FaultAriaUnknownKey}, ","))
		srv := newCountingServer(e.Aria(0))
		defer srv.Close()
		t.Setenv("SIM_PW", "x")
		src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
		src.Interval.Duration = 5 * time.Minute
		src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		src.Aria = config.AriaOptions{BatchSize: 1000, PageSize: 1000, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
		off := false // counts the VM stats queries; the hosts' own query is in faults_aria_hosts_test.go
		src.Aria.Hosts = &off
		c, _ := aria.New(src, nil)
		col := aria.NewCollector(c)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var calls []int64
		for i := range 2 {
			srv.queries.Store(0)
			r, err := col.Cycle(ctx, now.Add(time.Duration(i)*5*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			r.Commit()
			calls = append(calls, srv.queries.Load())
			if r.State[0].Value != float64(n) {
				t.Errorf("listed %v, want %d (deleted VMs left out)", r.State[0].Value, n)
			}
			for _, s := range r.Samples {
				if s.Name == aria.MetricName(ariaUnknownKey) {
					t.Fatal("unknown key has samples")
				}
			}
		}
		if calls[0] != 2 || calls[1] != 1 {
			t.Errorf("stats queries per cycle %v, want [2 1]: silent VMs re-fetched once, not every cycle", calls)
		}
		rep := c.Probe(ctx, now)
		all := ""
		for _, ch := range rep.Checks {
			all += ch.Detail + "\n"
		}
		for _, want := range []string{"NOT_EXISTING", `stat key virtualDisk|vDiskOIO: no samples on this Aria`} {
			if !strings.Contains(all, want) {
				t.Errorf("probe lines miss %q:\n%s", want, all)
			}
		}
	})
}

type countingServer struct {
	*httptest.Server
	queries atomic.Int64
}

// newCountingServer serves h and counts its stats queries.
func newCountingServer(h http.Handler) *countingServer {
	cs := &countingServer{}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stats/query") {
			cs.queries.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	return cs
}

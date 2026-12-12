package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

func TestFillState(t *testing.T) {
	cases := []struct {
		bytes, limit int64
		want         string
	}{
		{0, ConfigMapLimit, "ok"},
		{ConfigMapLimit * 74 / 100, ConfigMapLimit, "ok"},
		{ConfigMapLimit * 75 / 100, ConfigMapLimit, "warn"},
		{ConfigMapLimit * 94 / 100, ConfigMapLimit, "warn"},
		{ConfigMapLimit * 96 / 100, ConfigMapLimit, "crit"},
		{5 << 20, 0, "ok"}, // a file: no ConfigMap limit
	}
	for _, c := range cases {
		if _, got := FillState(c.bytes, c.limit); got != c.want {
			t.Errorf("FillState(%d, %d) = %s, want %s", c.bytes, c.limit, got, c.want)
		}
	}
}

func TestVolumeState(t *testing.T) {
	const gb = int64(1) << 30
	cases := []struct {
		name              string
		free, total, topo int64
		want              string
	}{
		{"plenty", 100 * gb, 200 * gb, 3 * gb, "ok"},
		{"exactly 15%", 30 * gb, 200 * gb, 3 * gb, "ok"},
		{"under 15%", 29 * gb, 200 * gb, 3 * gb, "warn"},
		{"under twice topology", 50 * gb, 200 * gb, 26 * gb, "warn"},
		{"twice topology exactly", 52 * gb, 200 * gb, 26 * gb, "ok"},
		{"no topology yet", 40 * gb, 200 * gb, 0, "ok"},
		{"not known", 0, 0, 0, "unknown"},
	}
	for _, c := range cases {
		if _, got, _ := VolumeState(c.free, c.total, c.topo); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestLeaderLine(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	tr := func(ago time.Duration) sched.Transition {
		return sched.Transition{At: now.Add(-ago), Reason: sched.ReasonAcquired}
	}
	lease := func(holder string, ts ...sched.Transition) *CollectorSelf {
		return &CollectorSelf{Election: true, Leases: []sched.LeaseStatus{{Lease: "sanset-collector", Holder: holder, Since: now.Add(-time.Hour), Transitions: ts}}}
	}
	cases := []struct {
		name string
		self *CollectorSelf
		err  error
		want string
	}{
		{"steady", lease("pod-a", tr(5*time.Hour)), nil, "ok"},
		{"two changes in the hour", lease("pod-a", tr(time.Minute), tr(10*time.Minute)), nil, "ok"},
		{"flapping", lease("pod-a", tr(time.Minute), tr(10*time.Minute), tr(50*time.Minute)), nil, "warn"},
		{"no holder", lease(""), nil, "warn"},
		{"election off", &CollectorSelf{}, nil, "unknown"},
		{"collector down", nil, errors.New("connection refused"), "unknown"},
	}
	for _, c := range cases {
		if got := leaderLine(c.self, c.err, now); got.State != c.want {
			t.Errorf("%s: %+v, want %s", c.name, got, c.want)
		}
	}
}

func TestStoresLine(t *testing.T) {
	cases := []struct {
		name string
		rows []StoreFill
		want string
	}{
		{"none", nil, "unknown"},
		{"all fine", []StoreFill{{What: "a", Pct: 10, State: "ok", Limit: 1}, {What: "b", Pct: 40, State: "ok", Limit: 1}}, "ok"},
		{"one at 80%", []StoreFill{{What: "a", Pct: 80, State: "warn", Limit: 1}, {What: "b", State: "unknown"}}, "warn"},
		{"one critical", []StoreFill{{What: "a", Pct: 97, State: "crit", Limit: 1}}, "warn"},
		{"none readable", []StoreFill{{State: "unknown"}}, "unknown"},
	}
	for _, c := range cases {
		if got := storesLine(c.rows); got.State != c.want {
			t.Errorf("%s: %+v, want %s", c.name, got, c.want)
		}
	}
}

// fakeCM is one ConfigMap behind a tiny API server (GET and PUT).
func fakeCM(t *testing.T, data map[string]string) *ConfigMapStore {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var cm configMap
			json.NewDecoder(r.Body).Decode(&cm)
			for k := range data {
				delete(data, k)
			}
			for k, v := range cm.Data {
				data[k] = v
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"resourceVersion": "1"}, "data": data})
	}))
	t.Cleanup(srv.Close)
	return &ConfigMapStore{APIServer: srv.URL, Namespace: "sanset", Name: "sanset-plans", Key: "plans.json",
		Token: func() (string, error) { return "t", nil }, Client: srv.Client()}
}

// A write that would take the ConfigMap past what it holds is refused with
// a clear message; other keys count too.
func TestConfigMapWriteRefusedWhenFull(t *testing.T) {
	ctx := context.Background()
	other := strings.Repeat("x", 600<<10)
	data := map[string]string{"plans.json": "", "other": other}
	c := fakeCM(t, data)
	_, v, _ := c.Read(ctx)
	if _, err := c.Write(ctx, []byte(strings.Repeat("y", 100<<10)), v); err != nil {
		t.Fatalf("small write refused: %v", err)
	}
	_, v, _ = c.Read(ctx)
	_, err := c.Write(ctx, []byte(strings.Repeat("z", 450<<10)), v)
	var full *ConfigMapFullError
	if !errors.As(err, &full) || !strings.Contains(err.Error(), "ConfigMap sanset/sanset-plans") || !strings.Contains(err.Error(), "not saved") {
		t.Fatalf("want ConfigMapFullError, got %v", err)
	}
	if len(data["plans.json"]) != 100<<10 {
		t.Fatalf("refused write changed the ConfigMap")
	}
	b, limit, err := c.fill(ctx)
	if err != nil || limit != ConfigMapLimit || b != cmDataBytes(data) {
		t.Fatalf("fill = %d of %d, %v", b, limit, err)
	}
}

// The strip with the in-memory stores of the browser demo and no collector.
func TestSelfHealthDemoStores(t *testing.T) {
	big := &MemStore{}
	big.Write(context.Background(), []byte(strings.Repeat("v", 800<<10)), hashVersion(nil))
	shared := &MemStore{}
	s := &Server{Settings: &SettingsConf{Store: &MemStore{}}, Views: &ViewBook{Store: big},
		Plans: &PlanBook{Store: shared}, Games: &GameBook{Store: shared}}
	h := s.selfHealth(context.Background())
	if h.Leader.State != "unknown" || h.Volumes.State != "unknown" {
		t.Errorf("leader %+v volumes %+v: want not known without a collector or snapshot dir", h.Leader, h.Volumes)
	}
	if h.Stores.State != "warn" || !strings.Contains(h.Stores.Text, "Team views") {
		t.Errorf("stores %+v: want warn naming Team views", h.Stores)
	}
	mem := 0
	joined := false
	for _, f := range h.Fill {
		if f.Where == shared.Where() {
			mem++
		}
		joined = joined || f.What == "Change plans, Game days"
	}
	if mem != 3 {
		t.Fatalf("want 3 rows in memory (settings, views, plans+games), got %+v", h.Fill)
	}
	if !joined {
		t.Errorf("one store under two names not joined: %+v", h.Fill)
	}
}

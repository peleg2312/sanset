package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// failNormals answers every query except the 28-day normals.
type failNormals struct{}

func (failNormals) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	if strings.Contains(q, "[28d]") {
		return nil, errors.New("vm timeout")
	}
	return []metrics.Series{{Labels: map[string]string{"array": "A1", "id": "sg1"}, Points: [][2]float64{{1, 4}}}}, nil
}

// A failed 28-day normal read marks the answer partial (so it is not cached) and
// says so on the row, instead of silently showing no normal.
func TestGroupStatsNormalUnreadable(t *testing.T) {
	s := &Server{Metrics: &metrics.VMClient{Direct: failNormals{}}}
	out, err := s.loadGroupStats(context.Background(), []string{"A1/sg1"})
	if !errors.Is(err, errPartialStats) {
		t.Fatalf("err %v, want errPartialStats", err)
	}
	st := out["A1/sg1"]
	if !st.NormalUnreadable || st.WriteNormal != nil || st.Write == nil {
		t.Errorf("stat %+v", st)
	}
}

func TestAtSiteFiltersStaleVCs(t *testing.T) {
	f := &freshnessResp{Sources: []SourceAge{{Type: "kuparashit", Name: "k", StaleVCs: []string{"vc1", "vc2"}}}}
	g := f.atSite("one", map[string]string{"vc1": "one", "vc2": "two"})
	if got := g.Sources[0].StaleVCs; len(got) != 1 || got[0] != "vc1" {
		t.Errorf("StaleVCs %v", got)
	}
	if len(f.Sources[0].StaleVCs) != 2 {
		t.Error("cached answer changed")
	}
}

func TestSiteStamp(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("IST", 2*3600)
	if got := siteStamp("2026-12-10T08:00:00Z"); got != "2026-12-10 10:00:00 IST" {
		t.Errorf("got %q", got)
	}
	if got := siteStamp("yesterday"); got != "yesterday" {
		t.Errorf("got %q", got)
	}
}

func TestMdLine(t *testing.T) {
	if got := mdLine("vm\n- evil | x\r\ny"); got != `vm - evil \| x y` {
		t.Errorf("got %q", got)
	}
}

// A write to another key of the ConfigMap changes its resourceVersion; a Settings save must
// not conflict for that, only for a change of its own key.
func TestConfigMapStoreOtherKeyNoConflict(t *testing.T) {
	data := map[string]string{"settings": "a", "state": "1"}
	rv := 1
	bump := func() { rv++ }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			bump()
			data["settings"] = "b"
		}
		w.Write([]byte(`{"metadata":{"resourceVersion":"` + string(rune('0'+rv)) + `"},"data":{"settings":"` + data["settings"] + `","state":"` + data["state"] + `"}}`))
	}))
	defer srv.Close()
	c := &ConfigMapStore{APIServer: srv.URL, Namespace: "n", Name: "cm", Key: "settings",
		Token: func() (string, error) { return "t", nil }, Client: srv.Client()}
	ctx := context.Background()
	_, v, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bump() // incident state written meanwhile
	data["state"] = "2"
	if _, err := c.Write(ctx, []byte("b"), v); err != nil {
		t.Fatalf("other key's write conflicted: %v", err)
	}
	data["settings"] = "changed elsewhere"
	if _, err := c.Write(ctx, []byte("c"), v); !errors.Is(err, ErrSettingsConflict) {
		t.Errorf("own key changed: err %v", err)
	}
}

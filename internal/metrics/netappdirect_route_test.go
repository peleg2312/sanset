package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// With Harvest in its own database (Settings > Metrics) and NetApp read
// directly, the first refresh's Harvest queries went through the Harvest
// route back into queryNetAppSplit, which called RefreshNetAppDirect again
// and waited on the lock its caller held, for ever (v1.1.4 at a site).
func TestNetAppDirectRefreshThroughHarvestRoute(t *testing.T) {
	f := &feedFake{}
	serve := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			ser, _ := f.QueryRange(r.Context(), r.Form.Get("query"), time.Time{}, time.Time{}, 0)
			res := []any{}
			for _, s := range ser {
				res = append(res, map[string]any{"metric": s.Labels, "values": [][2]any{{1, "1"}}})
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": res}})
		}))
	}
	mainSrv, harvestSrv := serve(), serve()
	defer mainSrv.Close()
	defer harvestSrv.Close()
	main, harvest := &VMClient{URL: mainSrv.URL}, &VMClient{URL: harvestSrv.URL}
	c := &VMClient{URL: mainSrv.URL, Routes: &Routes{}}
	c.Routes.Set(main, harvest)
	naDirect.Store(nil)
	SetNetAppDirect(true) // on, not read yet: the first query waits for the split
	defer SetNetAppDirect(false)
	done := make(chan error, 1)
	go func() {
		_, err := c.QueryRange(context.Background(), `sum by (cluster) (lun_total_ops)`, time.Unix(1, 0), time.Unix(1, 0), time.Minute)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first NetApp query never returned (refresh waits on itself)")
	}
	if st := naDirect.Load(); st == nil || !st.read {
		t.Fatal("the split was not read")
	}
}

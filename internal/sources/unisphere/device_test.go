package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDeviceLatency(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	end := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != pathVolumeMetrics {
			http.Error(w, "no", 404)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"expirationTime":1,"count":2,"maxPageSize":1000,"id":"x","resultList":{"from":1,"to":2,"result":[
 {"timestamp":1796644500000,"ResponseTime":1.5,"ReadResponseTime":0.9,"WriteResponseTime":2.1,"IoRate":350,"HostMBs":12},
 {"timestamp":1796644200000,"ResponseTime":0.8,"IoRate":300}]}}`))
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	pts, err := c.DeviceLatency(context.Background(), "000120000001", "0012A", end, 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 || !pts[0].Time.Before(pts[1].Time) || pts[1].Values["WriteResponseTime"] != 2.1 {
		t.Errorf("points %+v", pts)
	}
	// One device, window capped at Unisphere's 60 minutes.
	if got["volumeStartRange"] != "0012A" || got["volumeEndRange"] != "0012A" || got["systemId"] != "000120000001" ||
		got["endDate"].(float64)-got["startDate"].(float64) != float64(time.Hour.Milliseconds()) {
		t.Errorf("request %v", got)
	}
}

package sim

import (
	"bytes"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

func TestGrafanaAlertsBadDay(t *testing.T) {
	e := New(Small, 1)
	now := time.Date(2026, 12, 8, 7, 20, 0, 0, time.UTC)
	al, err := incidents.ParseGrafana(bytes.NewReader(e.GrafanaAlerts(now)))
	if err != nil || len(al) != 0 {
		t.Fatalf("normal day: %v %d alerts", err, len(al))
	}
	e.MakeBadDay()
	al, err = incidents.ParseGrafana(bytes.NewReader(e.GrafanaAlerts(now)))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]int{}
	for _, a := range al {
		names[a.Labels["alertname"]]++
		if s := a.Signal(now); s.End != nil || s.Start.Hour() != 7 {
			t.Errorf("%+v", s)
		}
	}
	if names["SanStorageGroupLatency"] == 0 || names["PowerMaxFEDirectorBusy"] == 0 || names["VMDiskLatencyHigh"] == 0 {
		t.Errorf("bad day alerts: %v", names)
	}
	again, _ := incidents.ParseGrafana(bytes.NewReader(e.GrafanaAlerts(now.Add(5 * time.Minute))))
	if again[0].Key() != al[0].Key() {
		t.Error("fingerprints change between posts")
	}
}

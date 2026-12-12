package demo

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

// The demo collector's /status/self decodes as the api reads it (api.CollectorSelf).
func TestDemoSelfStatus(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	b, _ := json.Marshal(selfStatus(float64(now.Unix())))
	var got struct {
		Election bool                `json:"election"`
		Leases   []sched.LeaseStatus `json:"leases"`
	}
	if err := json.Unmarshal(b, &got); err != nil || !got.Election || len(got.Leases) != 1 {
		t.Fatalf("%s: %v", b, err)
	}
	l := got.Leases[0]
	if l.Holder == "" || !l.Leading || len(l.Transitions) == 0 || !l.Since.Equal(l.Transitions[0].At) || l.Since.After(now) {
		t.Fatalf("implausible lease %+v", l)
	}
}

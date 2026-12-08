package sim

import (
	"context"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/events"
)

func TestSyslogSample(t *testing.T) {
	e := New(Small, 1)
	st := e.Syslog()
	now := time.Now()
	lines, _ := st.Events(context.Background(), now.Add(-24*time.Hour), now, 20000)
	set := events.Build(lines, now.Add(-24*time.Hour), now, 20000)
	devs := events.Devices(set.Pick(events.Filter{Kinds: []string{events.KQueueFull}}))
	if len(devs) == 0 || devs[0].Host != e.Hosts[0].Name || devs[0].NAA != e.Hosts[0].LUNs[0] {
		t.Fatalf("QUEUE FULL host: %+v", devs)
	}
	ports := events.Ports(set.Pick(events.Filter{Kinds: []string{events.KPMON}}))
	if len(ports) == 0 || ports[0].Port != "fc1/12" {
		t.Fatalf("PMON trip: %+v", ports)
	}
	if b := events.RFC3164(lines[0]); len(b) < 20 || b[0] != '<' {
		t.Fatalf("rfc3164 %q", b)
	}
}

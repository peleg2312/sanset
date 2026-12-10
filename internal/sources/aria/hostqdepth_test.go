package aria

import (
	"strings"
	"testing"
	"time"
)

func TestHostQueueDepth(t *testing.T) {
	const naa = "naa.60000970000197900123533030303431"
	for _, c := range []struct {
		name  string
		stats []string
		on    bool
		want  bool // queue depth key asked and kept
	}{
		{"listed, hourly cycle", []string{"disk:" + naa + "|deviceLatency_average", "disk:" + naa + "|maxQueueDepth_average"}, true, true},
		{"listed, other cycle", []string{"disk:" + naa + "|maxQueueDepth_average"}, false, false},
		{"other spelling", []string{"Disk:" + naa + "|MaxQueueDepth_average"}, true, true},
		{"not listed (Aria default policy)", []string{"disk:" + naa + "|deviceLatency_average"}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := learnHostKeys(nil, c.stats)
			k.depthOn = c.on
			rows := []hostRow{{Resource: Resource{ID: "h-1"}, vc: "vc01", host: "esx01", luns: []string{naa}}}
			keys := k.statKeysFor(rows, []int{0})
			asked := false
			for _, x := range keys {
				asked = asked || strings.HasSuffix(strings.ToLower(x), "|maxqueuedepth_average")
			}
			if asked != c.want {
				t.Fatalf("asked %t, want %t: %v", asked, c.want, keys)
			}
			ts := time.UnixMilli(1765087500000)
			in := []Sample{{ResourceID: "h-1", Key: k.depth.of(naa), Time: ts, Value: 32}, {ResourceID: "h-1", Key: "disk:" + naa + "|deviceLatency_average", Time: ts, Value: 1.2}}
			if k.depth.stat == "" {
				in = in[1:]
			}
			out, _, disk := k.hostSamples(rows, map[string]int{"h-1": 0}, in, "aria-1")
			h := &hostCol{}
			out = h.takeDepth(out)
			for _, s := range out {
				if s.Name == depthMetric {
					t.Errorf("queue depth left among the 5-minute samples")
				}
			}
			if disk != 1 {
				t.Errorf("disk samples %d, want 1", disk)
			}
			st := h.depthState(ts.Add(time.Hour), "aria-1")
			if got := len(st) == 1 && st[0].Value == 32 && labelOf(st[0], "naa") == naa; got != (k.depth.stat != "") {
				t.Errorf("kept %v (key %q)", st, k.depth.stat)
			}
		})
	}
	h := &hostCol{}
	now := time.Now()
	if !h.depthDue(now) {
		t.Error("first cycle must ask")
	}
	h.depthAt = now
	if h.depthDue(now.Add(5*time.Minute)) || !h.depthDue(now.Add(time.Hour)) {
		t.Error("asked more often than hourly")
	}
}

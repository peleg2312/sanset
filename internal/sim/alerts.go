package sim

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// GrafanaAlerts is what the site's Grafana would post to SANset's webhook
// (docs/incidents.md) on a bad day: storage group latency on hot groups,
// front-end director alerts on the busy arrays, disk latency on a few VMs of
// the busy arrays and HBA errors on a few hosts. Nothing on a
// normal day. Fingerprints are stable, so a repeat updates the same alerts.
// sansim -alerts posts it every 5 minutes.
func (e *Estate) GrafanaAlerts(now time.Time) []byte {
	type alert struct {
		Status      string            `json:"status"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		StartsAt    string            `json:"startsAt"`
		EndsAt      string            `json:"endsAt"`
		Fingerprint string            `json:"fingerprint"`
	}
	out := []alert{}
	// Bad since the top of the hour: alerts started then.
	start := now.Truncate(time.Hour).Add(5 * time.Minute).UTC().Format(time.RFC3339)
	add := func(name, sev, summary string, labels map[string]string) {
		l := map[string]string{"alertname": name, "severity": sev, "team": "san"}
		for k, v := range labels {
			l[k] = v
		}
		out = append(out, alert{Status: "firing", Labels: l, Annotations: map[string]string{"summary": summary}, StartsAt: start,
			EndsAt: "0001-01-01T00:00:00Z", Fingerprint: fmt.Sprintf("%016x", h64(fmt.Sprint(name, labels)))})
	}
	if e.Bad.On {
		for a := range e.ArrayIDs {
			arr := e.ArrayIDs[a]
			var hot []string
			for sg := range e.HotSGs[a] {
				hot = append(hot, sg)
			}
			sort.Strings(hot)
			for _, sg := range hot[:min(len(hot), 2)] {
				add("SanStorageGroupLatency", "warning", sg+" write latency high", map[string]string{"array": arr, "sg": sg})
			}
			if e.busyArray(a) {
				add("PowerMaxFEDirectorBusy", "critical", "front-end directors over 85% busy on "+arr, map[string]string{"array": arr, "director": "FA-1D"})
				n := 0
				for _, v := range e.VMs {
					if v.Array == a && n < 3 {
						add("VMDiskLatencyHigh", "warning", v.Name+" disk latency over 20 ms", map[string]string{"vm": v.Name, "vc": v.VC})
						n++
					}
				}
			}
		}
		n := 0
		for _, h := range e.Hosts {
			if n == 3 {
				break
			}
			if fnvIdx("hbaerr"+h.VC+h.Name, 200) == 0 {
				add("EsxiHBAErrors", "warning", "HBA errors on "+h.Name, map[string]string{"host": h.Name, "vc": h.VC})
				n++
			}
		}
	}
	b, _ := json.Marshal(map[string]any{"receiver": "sanset", "status": "firing", "alerts": out})
	return b
}

func h64(s string) uint64 {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

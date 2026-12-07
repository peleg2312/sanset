package demo

import (
	"sort"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// switchHealth is each demo switch's last health read (docs/switch-health.md):
// read on the last 6-hour boundary, mostly clean, with one problem planted
// per kind: a recent core file on the first fabric A switch, a zone change
// session left open on the first fabric B switch, low bootflash, credit loss
// and a recent reload elsewhere.
func (e *Estate) switchHealth(now time.Time) []metrics.Sample {
	names := make([]string, 0, len(e.fab))
	for n := range e.fab {
		names = append(names, n)
	}
	sort.Strings(names)
	var a, b []string
	for _, n := range names {
		if e.fab[n].Fabric == "B" {
			b = append(b, n)
		} else {
			a = append(a, n)
		}
	}
	at := now.Truncate(6 * time.Hour)
	var out []metrics.Sample
	for _, n := range names {
		inv := e.fab[n]
		logins := float64(len(inv.Logins))
		h := &mds.Health{At: at, Details: map[string]string{}, Values: map[string]float64{
			"read_at": float64(at.Unix()), "cpu_used_pct": float64(int(8 + 25*frac(n+"cpu"))), "mem_used_pct": float64(int(48 + 18*frac(n+"mem"))),
			"mem_status": 0, "bootflash_free_pct": float64(int(38 + 30*frac(n+"flash"))), "cores": 0, "cores_7d": 0, "cfs_locks": 0, "zone_locks": 0,
			"fcns_local": logins, "flogi": logins, "fcns_mismatch": 0, "module_versions": 1, "modules_bad": 0, "credit_loss_7d": 0,
			"uptime_seconds": float64(int(150+250*frac(n+"up"))) * 86400,
		}}
		h.Values["bootflash_free_mb"] = float64(int(h.Values["bootflash_free_pct"] * 38.1))
		h.Details["uptime"] = "Reset due to upgrade"
		switch {
		case len(a) > 0 && n == a[0]:
			h.Values["cores"], h.Values["cores_7d"] = 1, 1
			h.Details["cores"] = "fcdomain " + at.Add(-50*time.Hour).Format("2006-01-02")
		case len(b) > 0 && n == b[0]:
			h.Values["zone_locks"] = 1
			h.Details["zone"] = "VSAN 20 (cli [netops1])"
		case len(a) > 1 && n == a[1]:
			h.Values["bootflash_free_pct"], h.Values["bootflash_free_mb"] = 14, 533
		case len(b) > 2 && n == b[2]:
			h.Values["credit_loss_7d"] = 4
			h.Details["creditloss"] = "fc1/7 (3), fc1/12 (1)"
		case len(b) > 1 && n == b[1]:
			h.Values["uptime_seconds"] = 3*86400 + 4*3600
			h.Details["uptime"] = "Reset Requested by CLI command reload (" + at.Add(-76*time.Hour).Format("2006-01-02 15:04") + ")"
		}
		out = append(out, mds.HealthSamples(n, inv.Fabric, h)...)
	}
	return out
}

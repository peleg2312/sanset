package sim

import (
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// runningConfig answers "show running-config" (cli_show_ascii) for switch i:
// the switch's zones (at most 500) and a config that changes slightly each
// UTC day (a port shut, zone members, a port-monitor threshold). Switch 3
// strays from the port-monitor policy of the others (golden compare).
func (e *Estate) runningConfig(i int, name, fabric string, vsan int, zoneset any, now int64) string {
	zones := mds.ParseZones(zoneset)
	if len(zones) > 500 {
		zones = zones[:500]
	}
	cfg := mds.SampleConfig(mds.SampleSpec{Switch: name, Fabric: fabric, Index: i, VSAN: vsan, Ports: 48,
		Zones: zones, Day: int(now / 86400), Drift: i == 3})
	return e.mdsSiteConfig(i, slowDrainConfig(i, cfg)) // faults_mds_site.go
}

// slowDrainConfig gives the switches different slow-drain protection
// (docs/slow-drain-protection.md), by position in each fabric: DIRL and
// FPIN, FPIN only, the sample's portguard flap, nothing. With -mds-releases
// mixed, some of them run releases without FPIN or DIRL (8.2, 8.4).
func slowDrainConfig(i int, cfg string) string {
	lvl := []string{"dirl+fpin", "fpin", "flap", "none"}[i%4]
	return mds.SampleProtect(cfg, lvl, i%4 == 0)
}

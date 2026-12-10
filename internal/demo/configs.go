package demo

import (
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Switch config backups for the demo (docs/config-backup.md): a week of
// daily running-config copies per switch. Two switches change (mds-a-01 and
// mds-b-02: a port shut, zone members, a port-monitor threshold, a feature
// off for a day); the others stay the same. mds-b-03 strays from the
// fabric's port-monitor policy, so the golden rule and its twin compare
// show a difference.
const configDays = 8

var configChanging = map[string]bool{"mds-a-01": true, "mds-b-02": true}

func (e *Estate) configs(now time.Time) {
	midnight := now.UTC().Truncate(24 * time.Hour)
	for i, inv := range e.Inputs.Fabric {
		vsan := 10
		if inv.Fabric == "B" {
			vsan = 20
		}
		zones := inv.Zones
		if len(zones) > 40 {
			zones = zones[:40]
		}
		h := &mds.ConfigHistory{Switch: inv.Switch, Fabric: inv.Fabric}
		for k := configDays - 1; k >= 0; k-- {
			at := midnight.Add(-time.Duration(k)*24*time.Hour + time.Hour + time.Duration(i*7)*time.Minute)
			if at.After(now) {
				continue
			}
			day := int(midnight.Unix()/86400) - configDays // the same config every day...
			if configChanging[inv.Switch] {
				day = int(at.Unix() / 86400) // ...but on these two
			}
			text := mds.CleanConfig(mds.SampleConfig(mds.SampleSpec{Switch: inv.Switch, Fabric: inv.Fabric, Index: i % 6,
				VSAN: vsan, Ports: 48, Zones: zones, Day: day, Drift: inv.Switch == "mds-b-03"}))
			text = sampleProtect(inv.Switch, text) // slow-drain protection per switch (slowdrain.go)
			h.Copies = append(h.Copies, &mds.ConfigCopy{Switch: inv.Switch, Fabric: inv.Fabric, At: at, Text: text})
		}
		e.Inputs.Configs = append(e.Inputs.Configs, h)
	}
}

package sim

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// sansim's running configs carry port-monitor policies with a few gaps per
// fabric (docs/port-monitor.md); the audit finds each where it was put.
func TestSimPortMonitorGaps(t *testing.T) {
	sc := Small
	sc.Switches = 12 // the site's 12: 6 per fabric, so every gap position exists
	e := New(sc, 1)
	configs, fabrics := map[string]string{}, map[string]string{}
	for i := 0; i < e.Scale.Switches; i++ {
		name, fabric := e.SwitchName(i)
		vsan := map[string]int{"A": 10, "B": 20}[fabric]
		configs[name] = mds.CleanConfig(e.runningConfig(i, name, fabric, vsan, nil, 20000*86400))
		fabrics[name] = fabric
	}
	res := mds.AuditPortMonitor(configs, fabrics, mds.NewPMonReference(config.PortMonitor{}), func(s string) string { return mds.TwinOf(s, fabrics) })
	got := map[string]map[string]bool{}
	for _, s := range res {
		got[s.Switch] = map[string]bool{}
		for _, f := range s.Findings {
			got[s.Switch][f.Kind] = true
		}
	}
	for sw, kind := range map[string]string{"mds-a02": mds.PMonNoPolicy, "mds-a05": mds.PMonSlowportOff, "mds-b03": mds.PMonPortguardDown,
		"mds-b06": mds.PMonMissing, "mds-a04": mds.PMonLooser} {
		if !got[sw][kind] {
			t.Errorf("%s: no %s (%v)", sw, kind, got[sw])
		}
	}
	if got["mds-a01"][mds.PMonNoPolicy] || got["mds-a01"][mds.PMonPortguardDown] {
		t.Errorf("mds-a01 should be clean: %v", got["mds-a01"])
	}
}

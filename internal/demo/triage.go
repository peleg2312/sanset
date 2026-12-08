package demo

import (
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Triage is the demo's findings lifecycle (docs/triage.md): a few
// acknowledged, assigned and snoozed findings and root causes, one
// maintenance window on now and one planned, and an audit trail.
func Triage(e *Estate, findings []topology.Finding, now time.Time) config.Triage {
	at := func(d time.Duration) string { return now.Add(d).UTC().Truncate(time.Minute).Format(time.RFC3339) }
	var t config.Triage
	audit := func(ago time.Duration, user, key, what string) {
		t.Audit = append(t.Audit, config.TriageEvent{At: at(-ago), User: user, Key: key, What: what})
	}
	// The first finding of a few checks, one state each.
	picks := []struct {
		check string
		mark  func(*config.TriageMark) string
	}{
		{"host_single_hba", func(m *config.TriageMark) string {
			m.Ack, m.AckBy, m.AckAt, m.Note = true, "dana", at(-26*time.Hour), "second HBA ordered, change CHG0041"
			m.Assignee = "compute team"
			return "acknowledged: second HBA ordered, change CHG0041; assigned to compute team"
		}},
		{"hba_one_target", func(m *config.TriageMark) string {
			m.Assignee = "SAN team (yossi)"
			return "assigned to SAN team (yossi)"
		}},
		{"zone_multi_initiator", func(m *config.TriageMark) string {
			m.SnoozeUntil, m.Note = at(14*24*time.Hour), "zones split in the January window"
			return "snoozed until " + m.SnoozeUntil + ": zones split in the January window"
		}},
		{"cluster_datastore_partial", func(m *config.TriageMark) string {
			m.Ack, m.AckBy, m.AckAt = true, "gilad", at(-3*time.Hour)
			return "acknowledged"
		}},
	}
	ago := 30 * time.Hour
	for _, p := range picks {
		for _, f := range findings {
			if f.Check != p.check {
				continue
			}
			m := config.TriageMark{Key: "check:" + f.Check + "|" + f.Object, By: "dana", At: at(-ago)}
			what := p.mark(&m)
			if m.AckBy != "" {
				m.By = m.AckBy
			}
			t.Marks = append(t.Marks, m)
			audit(ago, m.By, m.Key, what)
			ago -= 5 * time.Hour
			break
		}
	}
	// A root cause on Home: the rebuilding PowerFlex pool, acknowledged and assigned.
	if len(e.PFPools) > 0 {
		p := e.PFPools[0]
		key := "cause:pool:" + p.System + "/" + p.Name
		t.Marks = append(t.Marks, config.TriageMark{Key: key, Ack: true, AckBy: "yossi", AckAt: at(-40 * time.Minute),
			Note: "Dell SR 1928374, disk replaced, rebuild running", Assignee: "storage team", By: "yossi", At: at(-40 * time.Minute)})
		audit(40*time.Minute, "yossi", key, "acknowledged: Dell SR 1928374, disk replaced, rebuild running; assigned to storage team")
	}
	// Maintenance: one switch now (firmware upgrade), one array tomorrow night.
	if len(e.MDS) > 1 {
		sw := e.MDS[len(e.MDS)-1]
		t.Windows = append(t.Windows, config.MaintWindow{ID: "demo1", Object: sw, From: at(-1 * time.Hour), To: at(3 * time.Hour),
			Reason: "NX-OS 9.4(2) upgrade, CHG0042", By: "yossi", At: at(-20 * time.Hour)})
		audit(20*time.Hour, "yossi", "window:demo1", "maintenance "+sw+": NX-OS 9.4(2) upgrade, CHG0042")
	}
	if len(e.Arrays) > 2 {
		arr := e.Arrays[2]
		t.Windows = append(t.Windows, config.MaintWindow{ID: "demo2", Object: arr, From: at(30 * time.Hour), To: at(34 * time.Hour),
			Reason: "PowerMax code upgrade", By: "dana", At: at(-2 * time.Hour)})
		audit(2*time.Hour, "dana", "window:demo2", "maintenance "+arr+": PowerMax code upgrade")
	}
	return t
}

// Expiries are the demo's licences and contracts (docs/expiry.md).
func Expiries(now time.Time) []config.Expiry {
	d := func(days int) string { return now.AddDate(0, 0, days).Format("2006-01-02") }
	return []config.Expiry{
		{Name: "PowerMax ProSupport (24 arrays)", Kind: "support", Ends: d(52), Note: "contract 77-4410, renew through procurement"},
		{Name: "ONTAP SnapMirror licence, ontap-dr", Kind: "licence", Ends: d(5)},
		{Name: "Cisco MDS Smart Net", Kind: "support", Ends: d(240)},
	}
}

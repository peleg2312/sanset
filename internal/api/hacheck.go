package api

// ONTAP HA pairs that cannot take over (docs/checks.md, na_ha_no_takeover):
// Harvest's Health template (Rest default.yaml, Health plugin) exports
// health_ha_alerts{node, partner, takeover_possible="false",
// state_description} = 1 only while storage failover cannot take a node
// over (HA interconnect down, NVRAM log not synchronized, failover off).
// It lands in the same VictoriaMetrics as every other Harvest series, so
// this reads it like them: no call to any source. No series = every pair
// can take over, or Harvest's Health template is not polled (SANset's own
// Harvest config does not list it; a site's stock Harvest does).

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

const haCheckID = "na_ha_no_takeover"

var haCheck = topology.Check{
	ID: haCheckID, Area: "storage", Severity: "crit",
	Title: "NetApp HA pair cannot take over: if the node fails, its LUNs go offline",
	Why: "ONTAP says storage failover cannot take this node over (HA interconnect down, NVRAM log not synchronized, " +
		"or failover off). A panic, reboot or upgrade of the node then leaves its aggregates and LUNs with no owner. " +
		"Read from Harvest's Health template (health_ha_alerts); with that template off nothing is found.",
	Fix: "storage failover show -instance on the cluster; fix the HA interconnect or NVRAM sync (NetApp KB \"Takeover not possible " +
		"resolution guide\"). Do not patch, reboot or upgrade either node until it says takeover is possible.",
}

// haAlert is one node whose partner cannot take it over.
type haAlert struct {
	Cluster, Node, Partner, Why string
}

// haAlertQuery: the alerts present in the last 30 minutes.
const haAlertQuery = `max by (cluster, node, partner, state_description) (last_over_time(health_ha_alerts{takeover_possible="false"}[30m]))`

func (s *Server) loadHAAlerts(ctx context.Context) ([]haAlert, error) {
	if s.Metrics == nil {
		return nil, nil
	}
	now := time.Now()
	ser, err := s.Metrics.QueryRange(ctx, haAlertQuery, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	return haAlertsOf(ser), nil
}

// haAlertsOf: one alert per cluster and node (the first reason), sorted.
func haAlertsOf(ser []Series) []haAlert {
	var out []haAlert
	seen := map[string]bool{}
	for _, x := range ser {
		l := x.Labels
		if len(x.Points) == 0 || l["node"] == "" || seen[l["cluster"]+"/"+l["node"]] {
			continue
		}
		seen[l["cluster"]+"/"+l["node"]] = true
		out = append(out, haAlert{Cluster: l["cluster"], Node: l["node"], Partner: l["partner"], Why: l["state_description"]})
	}
	slices.SortFunc(out, func(a, b haAlert) int { return cmp.Or(cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.Node, b.Node)) })
	return out
}

func (s *Server) haAlertsCached(ctx context.Context) []haAlert {
	v, err := s.haAlertCache.get("ha", func() ([]haAlert, error) {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.loadHAAlerts(c)
	})
	if err != nil {
		return nil
	}
	return v
}

// haFinding: "cluster/node", what ONTAP says, the cluster as its ref.
func haFinding(a haAlert) topology.Finding {
	d := "NetApp node " + a.Node + " cannot be taken over"
	if a.Partner != "" {
		d += " by " + a.Partner
	}
	if a.Why != "" {
		d += " (" + a.Why + ")"
	}
	d += ": if " + a.Node + " fails, its LUNs go offline"
	return topology.Finding{Check: haCheckID, Object: a.Cluster + "/" + a.Node, Detail: d, Refs: []string{"ontap:" + a.Cluster}}
}

// withHACheck adds the HA row to the checks answer (a copy).
func (s *Server) withHACheck(ctx context.Context, in *checksResp, now time.Time) *checksResp {
	if s.Metrics == nil {
		return in
	}
	out := *in
	out.Checks = slices.Clone(in.Checks)
	row := checkRow{CheckResult: topology.CheckResult{Check: haCheck, Ran: true}}
	rules := s.checkIgnores()
	x, _ := s.triageNow()
	for _, a := range s.haAlertsCached(ctx) {
		f := haFinding(a)
		row.Findings++
		switch st := x.state(findingKey(f.Check, f.Object), findingObjects(f), now); {
		case ignoredBy(rules, f) != nil:
			row.Ignored++
		case st.Muted():
			row.Muted++
		default:
			row.Open++
			if st.Acked() {
				row.Acked++
			}
		}
	}
	out.Checks = append(out.Checks, row)
	out.Open += row.Open
	out.Ignored += row.Ignored
	out.Muted += row.Muted
	out.Acked += row.Acked
	if row.Open > 0 {
		out.Failing++
	} else {
		out.Passing++
	}
	return &out
}

// haFindings pages the HA check's findings like any check's.
func (s *Server) haFindings(r *http.Request) (any, error) {
	var all []topology.Finding
	for _, a := range s.haAlertsCached(r.Context()) {
		all = append(all, haFinding(a))
	}
	rows := s.filterFindings(r, all)
	p := page(r)
	total := len(rows)
	lo := min(p.Offset, total)
	hi := min(lo+p.Limit, total)
	return list(rows[lo:hi], total), nil
}

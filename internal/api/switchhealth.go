package api

// Switch health (docs/switch-health.md): the TAC-style checks each MDS
// collector reads every few hours with plain show commands (CPU, memory,
// bootflash, core files, CFS and zone locks, FCNS vs FLOGI, module software,
// credit loss, uptime). The collector stores values and details as state
// series; this judges them with the same rules (mds.Judge).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// SwitchHealth is one switch's checks.
type SwitchHealth struct {
	Switch, Fabric string
	State          string    // worst check: fail | warn | pass | unknown (not read yet)
	ReadAt         time.Time // zero = not read yet
	Checks         []mds.Check
	// Why: for a switch not read yet, why (a failed or still running read,
	// from the collector's problem health_unread in the last hour).
	Why string `json:",omitempty"`
}

type switchHealthResp struct {
	Switches                 []SwitchHealth // worst first
	Fail, Warn, Pass, Unread int            // switches by worst state
	FailChecks, WarnChecks   int
	Errors                   []string
	At                       time.Time
}

func (s *Server) switchHealth(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	sha, _ := s.Snaps.Info()
	v, err := s.shCache.get(sha, func() (*switchHealthResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadSwitchHealth(ctx, t)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if sw := r.URL.Query().Get("switch"); sw != "" {
		c := *v
		c.Switches = []SwitchHealth{}
		for _, x := range v.Switches {
			if x.Switch == sw {
				c.Switches = append(c.Switches, x)
			}
		}
		v = &c
	}
	writeJSON(w, v)
}

func (s *Server) loadSwitchHealth(ctx context.Context, t *topology.Snapshot) (*switchHealthResp, error) {
	sws, err := t.Switches(ctx)
	if err != nil {
		return nil, err
	}
	// State series, re-emitted every 5 minutes between the reads.
	var vals, dets, whys, loss map[string]float64
	var e [3]error
	parallel(
		func() {
			// The port counters /congestion reads (24 h): one credit-loss
			// source per port and window on every page (WP8 F135).
			loss, _ = s.instant(ctx, "max by (instance, port) ("+counterInc("sanset_mds_port_credit_loss_total", "", "24h")+")",
				func(l map[string]string) string { return l["instance"] + "\x00" + l["port"] })
		},
		func() {
			vals, e[0] = s.instant(ctx, "max by (instance, fabric, key) (last_over_time(sanset_mds_health_value[1h]))",
				func(l map[string]string) string { return l["instance"] + "\x00" + l["fabric"] + "\x00" + l["key"] })
		},
		func() {
			dets, e[1] = s.instant(ctx, "max by (instance, check, detail) (last_over_time(sanset_mds_health_detail[1h]))",
				func(l map[string]string) string { return l["instance"] + "\x00" + l["check"] + "\x00" + l["detail"] })
		},
		func() {
			whys, e[2] = s.instant(ctx, `max by (instance, detail) (last_over_time(sanset_source_problem_detail{source="mds",kind="`+mds.HealthUnreadKind+`"}[1h]))`,
				func(l map[string]string) string { return l["instance"] + "\x00" + l["detail"] })
		},
	)
	fabric := map[string]string{}
	for _, sw := range sws {
		fabric[sw.Name] = sw.Fabric
	}
	v := map[string]map[string]float64{}
	for k, x := range vals {
		p := strings.SplitN(k, "\x00", 3)
		if v[p[0]] == nil {
			v[p[0]] = map[string]float64{}
		}
		v[p[0]][p[2]] = x
		if fabric[p[0]] == "" {
			fabric[p[0]] = p[1]
		}
	}
	d := map[string]map[string]string{}
	for k, x := range dets {
		p := strings.SplitN(k, "\x00", 3)
		// A detail from an older read is still re-emitted for a while: keep
		// only the ones from the switch's last read.
		if at, ok := v[p[0]]["read_at"]; !ok || x < at {
			continue
		}
		if d[p[0]] == nil {
			d[p[0]] = map[string]string{}
		}
		d[p[0]][p[1]] = p[2]
	}
	out := judgeSwitches(fabric, v, d)
	portCreditLoss(out, loss)
	healthWhy(out, whys)
	for i, err := range e {
		if err != nil {
			out.Errors = append(out.Errors, []string{"health values", "health details", "health read problems"}[i]+": "+err.Error())
		}
	}
	return out, nil
}

// healthWhy gives each switch not read yet the newest reason its health read
// failed or is still running (problems keyed instance NUL detail, value =
// unix time). Pure, for tests.
func healthWhy(out *switchHealthResp, whys map[string]float64) {
	newest := map[string]float64{}
	why := map[string]string{}
	for k, at := range whys {
		p := strings.SplitN(k, "\x00", 2)
		if len(p) == 2 && at >= newest[p[0]] {
			newest[p[0]], why[p[0]] = at, p[1]
		}
	}
	for i := range out.Switches {
		if out.Switches[i].ReadAt.IsZero() {
			out.Switches[i].Why = why[out.Switches[i].Switch]
		}
	}
}

// judgeSwitches builds the answer from values and details per switch. Pure, for tests.
func judgeSwitches(fabric map[string]string, v map[string]map[string]float64, d map[string]map[string]string) *switchHealthResp {
	out := &switchHealthResp{Switches: []SwitchHealth{}, At: time.Now().UTC()}
	rank := map[string]int{"fail": 0, "warn": 1, "unknown": 2, "pass": 3}
	for name, fab := range fabric {
		sh := SwitchHealth{Switch: name, Fabric: fab, State: "unknown", Checks: []mds.Check{}}
		vals := v[name]
		if at, ok := vals["read_at"]; ok {
			sh.ReadAt = time.Unix(int64(at), 0).UTC()
			sh.Checks = mds.Judge(vals, d[name])
			sh.State = "pass"
			for _, c := range sh.Checks {
				switch c.State {
				case "fail":
					out.FailChecks++
				case "warn":
					out.WarnChecks++
				}
				if c.State != "unknown" && rank[c.State] < rank[sh.State] {
					sh.State = c.State
				}
			}
		}
		switch sh.State {
		case "fail":
			out.Fail++
		case "warn":
			out.Warn++
		case "pass":
			out.Pass++
		default:
			out.Unread++
		}
		out.Switches = append(out.Switches, sh)
	}
	sort.Slice(out.Switches, func(i, j int) bool {
		a, b := out.Switches[i], out.Switches[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		return a.Switch < b.Switch
	})
	return out
}

// portCreditLoss adds the port counters' credit losses of the last 24 h (the
// numbers /congestion shows) to each switch's credit-loss check: creditmon's
// 7-day event list can be empty while the counters count losses, and the
// pages then disagreed (pass here, 3 losses there). A passing check turns
// warn and names the ports; the counts are made again. Pure, for tests.
func portCreditLoss(out *switchHealthResp, loss map[string]float64) {
	by := map[string][]string{}
	n := map[string]float64{}
	for k, v := range loss {
		if v < 1 {
			continue
		}
		sw, port, _ := strings.Cut(k, "\x00")
		by[sw] = append(by[sw], fmt.Sprintf("%s %.0f", port, v))
		n[sw] += v
	}
	if len(by) == 0 {
		return
	}
	for i := range out.Switches {
		sh := &out.Switches[i]
		ports := by[sh.Switch]
		if len(ports) == 0 {
			continue
		}
		sort.Strings(ports)
		for j := range sh.Checks {
			c := &sh.Checks[j]
			if c.Name != "creditloss" || c.State == "fail" || c.State == "unknown" {
				continue
			}
			if len(ports) > 4 {
				ports = append(ports[:4], fmt.Sprintf("+%d more", len(ports)-4))
			}
			// The switch log saying "No credit loss in 7 days." beside 6 losses in the counters read as a contradiction.
			lead := c.Reason + " Port counters show"
			if c.State == "pass" {
				lead = "None in the switch log for 7 days, but port counters show"
			}
			c.Reason = strings.TrimSpace(lead + fmt.Sprintf(" %.0f credit losses in 24 h (%s), as on Congestion.", n[sh.Switch], strings.Join(ports, ", ")))
			c.State = "warn"
		}
	}
	recountHealth(out)
}

// recountHealth sets each switch's worst state and the totals from its checks.
func recountHealth(out *switchHealthResp) {
	rank := map[string]int{"fail": 0, "warn": 1, "unknown": 2, "pass": 3}
	out.Fail, out.Warn, out.Pass, out.Unread, out.FailChecks, out.WarnChecks = 0, 0, 0, 0, 0, 0
	for i := range out.Switches {
		sh := &out.Switches[i]
		if !sh.ReadAt.IsZero() {
			sh.State = "pass"
			for _, c := range sh.Checks {
				switch c.State {
				case "fail":
					out.FailChecks++
				case "warn":
					out.WarnChecks++
				}
				if c.State != "unknown" && rank[c.State] < rank[sh.State] {
					sh.State = c.State
				}
			}
		}
		switch sh.State {
		case "fail":
			out.Fail++
		case "warn":
			out.Warn++
		case "pass":
			out.Pass++
		default:
			out.Unread++
		}
	}
	sort.SliceStable(out.Switches, func(i, j int) bool {
		a, b := out.Switches[i], out.Switches[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		return a.Switch < b.Switch
	})
}

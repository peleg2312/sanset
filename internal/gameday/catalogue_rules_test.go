package gameday

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// The catalogue rules of review package C (docs/gamedays.md "Catalogue
// rules"). A scenario that does not keep one yet is on its platform's
// pending list (pending_*_test.go, one file per platform agent): it only
// logs; any other fails, and a pending scenario that keeps the rule fails
// until it is taken off the list.
const (
	rulePeak     = "peak"     // every sanset_vm_{read,write}_latency_ms rule has its _peak_ms rule
	ruleHeadroom = "headroom" // node_cpu_busy over 90 comes with headroom_cpu_current_utilization >= 90
	ruleSums     = "sums"     // sg-device / pool-volume: the device (volume) rules add up to no more than the group (pool) rule
	ruleLiteral  = "literal"  // no literal object id in Fix or Explain (use {{vars}})
	ruleRoot     = "root"     // a Root, or a NoRoot reason
	ruleTicket   = "ticket"   // the Fix repeats no telling word of the ticket (TicketWords)
)

// pending lists the rules a scenario does not keep yet, from the three platform files.
func pending(id string) []string {
	var out []string
	for _, m := range []map[string][]string{pendingNetApp, pendingDell, pendingHostFabric} {
		out = append(out, m[id]...)
	}
	return out
}

// objectIDs are literal object names a Fix or Explain must not carry: the
// game fills {{vars}} from the player's own VM, and a fixed name (port 0e,
// FA-1D, fc4/38, vmhba2, an array serial) is either wrong for that VM or the answer.
var objectIDs = []*regexp.Regexp{
	regexp.MustCompile(`\b0[a-h]\b`),                      // NetApp FC port
	regexp.MustCompile(`\bFA-\d+[A-Z]\b`),                 // PowerMax director
	regexp.MustCompile(`\bfc\d+/\d+\b`),                   // MDS port
	regexp.MustCompile(`\bvmhba\d+\b`),                    // ESXi HBA
	regexp.MustCompile(`\bnaa\.[0-9a-f]{6,}`),             // device
	regexp.MustCompile(`\b\d{12}\b`),                      // PowerMax array serial
	regexp.MustCompile(`\b(ntap|mds|esx|ucs)-[a-z0-9]+-`), // host, switch, cluster names
	regexp.MustCompile(`\b(SG|SP|DS)_[A-Z0-9_]+`),         // storage group, pool, datastore
	regexp.MustCompile(`\b(aggr|vol|lif|ds)_[a-z0-9_]+`),  // aggregate, volume, LIF, datastore
	regexp.MustCompile(`\bport-channel\s?\d+`),            // a port-channel number
}

// literalID returns the first literal object id in s ("" when none).
func literalID(s string) string {
	s = regexp.MustCompile(`\{\{[a-z0-9_]+\}\}`).ReplaceAllString(s, "")
	for _, re := range objectIDs {
		if m := re.FindString(s); m != "" {
			return m
		}
	}
	return ""
}

func ruleValues(sc Scenario, metric string) (sum, top float64, n int) {
	for _, r := range sc.Sim {
		if r.Metric != metric || r.Factor != 0 || r.Drop {
			continue
		}
		sum += r.Value
		top = max(top, r.Value)
		n++
	}
	return sum, top, n
}

// catalogueBreaks lists the rules sc breaks, each with a note.
func catalogueBreaks(sc Scenario) map[string]string {
	out := map[string]string{}
	metrics := map[string]bool{}
	for _, r := range sc.Sim {
		metrics[r.Metric] = true
	}
	for _, d := range []string{"read", "write"} {
		if metrics["sanset_vm_"+d+"_latency_ms"] && !metrics["sanset_vm_"+d+"_latency_peak_ms"] {
			out[rulePeak] = "sanset_vm_" + d + "_latency_ms without sanset_vm_" + d + "_latency_peak_ms (use vmSlow, vmSlowW, vmSlowR)"
		}
	}
	if _, busy, n := ruleValues(sc, "node_cpu_busy"); n > 0 && busy > 90 {
		if _, used, m := ruleValues(sc, "headroom_cpu_current_utilization"); m == 0 || used < 90 {
			out[ruleHeadroom] = fmt.Sprintf("node_cpu_busy %.0f with headroom used %.0f", busy, used)
		}
	}
	if sc.Root != nil {
		var pairs [][2]string
		switch sc.Root.Kind {
		case "sg-device":
			pairs = [][2]string{{"sanset_powermax_device_io_rate", "sanset_powermax_storage_group_host_ios"}, {"sanset_powermax_device_host_mbs", "sanset_powermax_storage_group_host_mbs"}}
		case "pool-volume":
			pairs = [][2]string{{"sanset_powerflex_volume_read_iops", "sanset_powerflex_pool_read_iops"}, {"sanset_powerflex_volume_write_iops", "sanset_powerflex_pool_write_iops"}}
		}
		for _, p := range pairs {
			devs, _, n := ruleValues(sc, p[0])
			_, grp, m := ruleValues(sc, p[1])
			if n > 0 && (m == 0 || grp < devs) {
				out[ruleSums] = fmt.Sprintf("%s rules add up to %.0f, %s rule %.0f (%d rules)", p[0], devs, p[1], grp, m)
			}
		}
	}
	for what, txt := range map[string]string{"fix": sc.Fix, "explain": sc.Explain} {
		if id := literalID(txt); id != "" {
			out[ruleLiteral] = what + " names " + id
		}
	}
	if w := RepeatsTicket(sc.Story, sc.Fix); w != "" {
		out[ruleTicket] = "the fix repeats the ticket's " + strconv.Quote(w)
	}
	if sc.Root == nil && strings.TrimSpace(sc.NoRoot) == "" {
		out[ruleRoot] = "neither Root nor NoRoot"
	}
	if sc.Root != nil {
		if _, ok := RootKindOf(sc.Root.Kind); !ok {
			out[ruleRoot] = "unknown root kind " + sc.Root.Kind
		}
	}
	return out
}

func TestCatalogueRules(t *testing.T) {
	ids := map[string]bool{}
	for _, sc := range All() {
		ids[sc.ID] = true
		breaks := catalogueBreaks(sc)
		pend := pending(sc.ID)
		for _, rule := range []string{rulePeak, ruleHeadroom, ruleSums, ruleLiteral, ruleRoot, ruleTicket} {
			note, broken := breaks[rule]
			switch {
			case broken && slices.Contains(pend, rule):
				t.Logf("%s: %s pending: %s", sc.ID, rule, note)
			case broken:
				t.Errorf("%s breaks %s: %s", sc.ID, rule, note)
			case slices.Contains(pend, rule):
				t.Errorf("%s keeps %s now: take it off its pending list", sc.ID, rule)
			}
		}
	}
	for _, m := range []map[string][]string{pendingNetApp, pendingDell, pendingHostFabric} {
		for id := range m {
			if !ids[id] {
				t.Errorf("pending list names %s, no such scenario", id)
			}
		}
	}
}

func TestCatalogueRuleChecks(t *testing.T) {
	for _, c := range []struct {
		s, want string
	}{
		{"Replace the optic on port 0e of the node", "0e"},
		{"Replace the optic on port {{root_port}}", ""},
		{"FA-1D is busy", "FA-1D"},
		{"move it off fc4/38", "fc4/38"},
		{"vmhba2 is slow", "vmhba2"},
		{"array 000197900634", "000197900634"},
		{"Give the busy LUN its own QoS policy", ""},
		{"set the queue depth to 64 on {{host}}", ""},
		{"pool SP_ESX", "SP_ESX"},
	} {
		if got := literalID(c.s); got != c.want {
			t.Errorf("literalID(%q) = %q, want %q", c.s, got, c.want)
		}
	}
	sc := Scenario{Sim: append(vmSlowW(10), Rule{Metric: "sanset_vm_read_latency_ms", Value: 5}, Rule{Metric: "node_cpu_busy", Value: 95}),
		Root: &Root{Kind: "pool-volume"}}
	sc.Sim = append(sc.Sim, rootLoad(100, 3000, 16)...)
	b := catalogueBreaks(sc)
	if b[rulePeak] == "" || b[ruleHeadroom] == "" || b[ruleSums] != "" || b[ruleRoot] != "" {
		t.Errorf("%v", b)
	}
	sc.Sim = append(sc.Sim, Rule{Metric: "sanset_powerflex_volume_write_iops", Value: 30000}, Rule{Metric: "sanset_powerflex_pool_write_iops", Value: 9000})
	if catalogueBreaks(sc)[ruleSums] == "" {
		t.Error("a volume above its pool passes")
	}
	if w := RepeatsTicket(`"Since the network maintenance window on {{host}}, saving is slow."`, "Check what the maintenance changed"); w != "maintenance" {
		t.Errorf("ticket word %q", w)
	}
	if w := RepeatsTicket(`"{{vm}} is slow on the storage array."`, "Move it to another storage array"); w != "" {
		t.Errorf("common word %q", w)
	}
}

// The catalogue helpers keep the levels consistent.
func TestCatalogueHelpers(t *testing.T) {
	vars := map[string]string{"vm": "g", "vc": "vc1", "host": "esx1", "naa": "naa.1", "root": "lun7", "root_vm": "b", "root_vc": "vc1", "root_host": "esx2",
		"root_na_cluster": "c1", "root_na_volume": "v1", "root_na_lun": "lun7", "root_na_node": "n1"}
	rules := FillRules(rootLoad(1000, 3000, 4), vars)
	val := map[string]float64{}
	for _, r := range rules {
		if strings.HasPrefix(r.Metric, "sanset_powermax") || strings.HasPrefix(r.Metric, "sanset_powerflex") {
			t.Errorf("a PowerMax or PowerFlex rule on a NetApp root: %s", r.Metric)
		}
		if !r.Plus {
			t.Errorf("%s is not Plus", r.Metric)
		}
		val[r.Metric] = r.Value
	}
	if val["lun_read_ops"]+val["lun_write_ops"] != val["lun_total_ops"] || val["volume_total_ops"] != val["lun_total_ops"] || val["node_total_ops"] != 4000 {
		t.Errorf("ops: %v", val)
	}
	if val["lun_write_data"]/val["lun_write_ops"] != 4*1024 || val["sanset_vm_write_kbps"]/val["sanset_vm_write_iops"] != 4 || val["sanset_esx_hba_write_iops"] != 1500 {
		t.Errorf("sizes: %v", val)
	}
	// a list read of VMs (vm=~"a|b") sees the root VM's rise, a one-VM read too
	start := time.Unix(1_000_000, 0)
	o := &Overlay{Start: start, Rules: FillRules(slices.Concat(rootLoad(1000, 3000, 4), vmSlowW(20), rootVMIOPS(500, 50)), vars)}
	at := start.Add(time.Minute)
	ser := []metrics.Series{{Labels: map[string]string{"vm": "a", "vc": "vc1"}, Points: [][2]float64{{float64(at.Unix()), 10}}},
		{Labels: map[string]string{"vm": "b", "vc": "vc1"}, Points: [][2]float64{{float64(at.Unix()), 10}}}}
	got := o.Apply(`max by (vc, vm) (last_over_time(sanset_vm_read_iops{vm=~"a|b"}[15m]))`, ser, at, at, time.Minute)
	if got[0].Points[0][1] != 10 || got[1].Points[0][1] != 50 {
		t.Errorf("list read: %v (rootVMIOPS sets 50 after rootLoad)", got)
	}
	one := o.Apply(`max(last_over_time(sanset_vm_write_latency_peak_ms{vm="g"}[15m]))`, []metrics.Series{{Points: [][2]float64{{float64(at.Unix()), 1}}}}, at, at, time.Minute)
	if one[0].Points[0][1] != 32 {
		t.Errorf("vmSlowW peak: %v", one)
	}
	if d := FillRules([]Rule{davg(17)}, vars); len(d) != 1 || d[0].Labels["naa"] != "naa.1" || d[0].Labels["host"] != "esx1" || d[0].Metric != "sanset_esx_lun_device_latency_ms" {
		t.Errorf("davg: %+v", d)
	}
	peers := FillRules(rootAndPeers("disk_busy", "disk", map[string]string{"cluster": "c1"}, 93, 30), map[string]string{"root": "1.10.3", "root_peer_1": "1.10.4", "root_peer_2": "1.10.5"})
	if len(peers) != 3 || peers[0].Labels["disk"] != "1.10.3" || peers[0].Value != 93 || peers[2].Value != 30 || !peers[1].Add {
		t.Errorf("rootAndPeers: %+v", peers)
	}
}

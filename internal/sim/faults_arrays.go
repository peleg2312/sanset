package sim

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// Array state faults (internal/api/diagnose_arrays.go, docs/diagnosis.md):
// the state a slow VM's array is in, not how busy it is. Each changes only
// what the source reports about one object, so the diagnosis and the
// na_ha_no_takeover check see it the way they would on site:
//
//	ontap-takeover             ntap-01's node -02 taken over by -01 (ontap-rest /api/cluster/nodes state
//	                           taken_over, so node_labels{state}); Harvest health_ha_alerts{takeover_possible="false"} on -01
//	ontap-aggr-full            ntap-01's aggr1_01 at 93 % used (Harvest aggr_space_total; ontap-rest reads the same lines)
//	unisphere-srp-full         the first array's SRP_1 at 96 % of usable (srp_capacity usable_used_tb)
//	powerflex-sdc-disconnected the first ESXi SDC of PowerFlex system 1 mdmConnectionState Disconnected
//
// The state alone slows nothing in the fake: combine with a bad day
// (-day bad) or the combo fault for VMs that are slow there.
const (
	FaultArrTakeover    = "ontap-takeover"
	FaultArrAggrFull    = "ontap-aggr-full"
	FaultArrSRPFull     = "unisphere-srp-full"
	FaultArrSDCDisconn  = "powerflex-sdc-disconnected"
	arrSimAggrFull      = 0.93
	arrSimSRPFull       = 0.96
	arrSimTakeoverAlive = "-01" // the node left running (suffix of the cluster name)
	arrSimTakeoverDown  = "-02"
)

func init() {
	FaultModes = append(FaultModes, FaultArrTakeover, FaultArrAggrFull, FaultArrSRPFull, FaultArrSDCDisconn)
}

// simNodeState: ontap-rest's node state for node n of cluster idx.
func (e *Estate) simNodeState(idx int, cl, n string) string {
	if idx == 0 && e.Fault(FaultArrTakeover) && n == cl+arrSimTakeoverDown {
		return "taken_over"
	}
	return "up"
}

// harvestArrBody: Harvest cluster idx's exporter body with the array state
// faults: aggr1_01's size cut to put it at 93 % used, and the HA alert of
// the node left running.
func (e *Estate) harvestArrBody(idx int, body []byte) []byte {
	if idx != 0 || !e.Fault(FaultArrAggrFull) && !e.Fault(FaultArrTakeover) {
		return body
	}
	lines := strings.SplitAfter(string(body), "\n")
	if e.Fault(FaultArrAggrFull) {
		const aggr = `aggr="aggr1_01"`
		used := map[string]float64{} // labels -> used bytes
		for _, l := range lines {
			if rest, ok := strings.CutPrefix(l, "aggr_space_used{"); ok && strings.Contains(rest, aggr) {
				if i := strings.LastIndex(rest, "} "); i > 0 {
					used[rest[:i]], _ = strconv.ParseFloat(strings.TrimSpace(rest[i+2:]), 64)
				}
			}
		}
		for j, l := range lines {
			if rest, ok := strings.CutPrefix(l, "aggr_space_total{"); ok && strings.Contains(rest, aggr) {
				if i := strings.LastIndex(rest, "} "); i > 0 && used[rest[:i]] > 0 {
					lines[j] = "aggr_space_total{" + rest[:i] + "} " + strconv.FormatFloat(used[rest[:i]]/arrSimAggrFull, 'f', 0, 64) + "\n"
				}
			}
		}
	}
	if e.Fault(FaultArrTakeover) {
		cl := ONTAPName(idx)
		l := map[string]string{"datacenter": "sim", "cluster": cl, "node": cl + arrSimTakeoverAlive, "partner": cl + arrSimTakeoverDown,
			"takeover_possible": "false", "state_description": "Takeover is not possible: partner " + cl + arrSimTakeoverDown + " is taken over"}
		keys := make([]string, 0, len(l))
		for k := range l {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("health_ha_alerts{")
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(k + "=" + strconv.Quote(l[k]))
		}
		b.WriteString("} 1\n")
		lines = append(lines, b.String())
	}
	return []byte(strings.Join(lines, ""))
}

// simSRPFullJSON answers SRP_1 of array a (index) at 96 % of usable when
// the unisphere-srp-full fault is on; false: not this array or fault.
func (e *Estate) simSRPFullJSON(w http.ResponseWriter, a int, tb float64) bool {
	if a != 0 || !e.Fault(FaultArrSRPFull) {
		return false
	}
	writeJSON(w, map[string]any{"srpId": "SRP_1", "srp_capacity": map[string]any{"usable_used_tb": tb * 0.8 * arrSimSRPFull, "usable_total_tb": tb * 0.8, "subscribed_total_tb": tb}})
	return true
}

// simSDCState: the mdmConnectionState of ESXi SDC i of PowerFlex system idx.
func (e *Estate) simSDCState(idx, i int) string {
	if idx == 0 && i == 0 && e.Fault(FaultArrSDCDisconn) {
		return "Disconnected"
	}
	return "Connected"
}

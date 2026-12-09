package sim

import (
	"fmt"
	"strings"
)

// MDS fault modes, round 2 (docs/simulation.md): more of what real switches
// do that the default fake does not.
const (
	// FaultMDSNPV: the last switch runs in NPV mode: it refuses "show flogi
	// database", "show zoneset active", "show device-alias database" and
	// "show fcns database local" (JSON and text). In the sim no core switch
	// carries its servers' logins, so its hosts show "not logged in".
	FaultMDSNPV = "mds-npv"
	// FaultMDSCounterWindows: "show interface counters detailed" also
	// prints the percentage of the last 1s/1m/1h/72h without credits next
	// to the TxWait and RxWait totals (tx_wait_unavailable_1s ...), changing
	// every 5 minutes.
	FaultMDSCounterWindows = "mds-counter-windows"
	// FaultMDSPSUAbsent: "show environment" lists power supply bays 3 and 4
	// as "Absent" (empty) and one sensor with no reading ("N/A").
	FaultMDSPSUAbsent = "mds-psu-absent"
	// FaultMDSFlowsLarge: a call that joins both SAN Analytics flow queries
	// is too large for one NX-API reply (HTTP 413); each alone answers.
	FaultMDSFlowsLarge = "mds-flows-large"
)

func init() {
	FaultModes = append(FaultModes, FaultMDSNPV, FaultMDSCounterWindows, FaultMDSPSUAbsent, FaultMDSFlowsLarge)
}

// mdsNPVRefuses: the commands an NPV-mode switch has no answer for.
var mdsNPVRefuses = map[string]bool{
	"show flogi database": true, "show zoneset active": true, "show device-alias database": true, "show fcns database local": true,
}

// mdsFaultNPV answers cmd as a refused command when switch i is in NPV mode.
func (e *Estate) mdsFaultNPV(i int, cmd string) (map[string]any, bool) {
	if !e.Fault(FaultMDSNPV) || i != e.Scale.Switches-1 || !mdsNPVRefuses[strings.TrimSpace(cmd)] {
		return nil, false
	}
	return map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": "", "clierror": "% Invalid command at '^' marker.\n"}, true
}

// mdsFaultCounterRow adds the windowed percentages to one counters-detailed row.
func (e *Estate) mdsFaultCounterRow(row any, sw, port string, now int64) {
	if !e.Fault(FaultMDSCounterWindows) {
		return
	}
	tot, _ := dig(row, "TABLE_total", "ROW_total").(map[string]any)
	if tot == nil {
		return
	}
	for k, w := range []string{"1s", "1m", "1hr", "72hr"} {
		pct := int64(100 * noise(fmt.Sprint(sw, port, w), now/300+int64(k)))
		tot["tx_wait_unavailable_"+w] = fmt.Sprint(pct)
		tot["rx_wait_unavailable_"+w] = fmt.Sprint(pct / 2)
	}
}

// mdsFaultEnv empties PSU bays 3 and 4 and takes one sensor's reading away.
func (e *Estate) mdsFaultEnv(cmd string, body any) any {
	if !e.Fault(FaultMDSPSUAbsent) || cmd != "show environment" {
		return body
	}
	if ps, _ := dig(body, "powersup", "TABLE_psinfo", "ROW_psinfo").([]any); ps != nil {
		for _, x := range ps {
			if m, _ := x.(map[string]any); m != nil && (m["psnum"] == "3" || m["psnum"] == "4") {
				m["psmodel"], m["ps_status"], m["watts"], m["amps"] = "------------", "Absent", "0.00", "0.00"
			}
		}
	}
	if ts, _ := dig(body, "TABLE_tempinfo", "ROW_tempinfo").([]any); len(ts) > 0 {
		if m, _ := ts[len(ts)-1].(map[string]any); m != nil {
			m["curtemp"], m["alarmstatus"] = "N/A", "--"
		}
	}
	return body
}

// mdsFaultFlowsLarge: a text call joining both analytics flow queries is too large.
func (e *Estate) mdsFaultFlowsLarge(ascii bool, cmds []string) bool {
	if !e.Fault(FaultMDSFlowsLarge) || !ascii || len(cmds) < 2 {
		return false
	}
	n := 0
	for _, c := range cmds {
		if strings.Contains(c, "_it_flow") {
			n++
		}
	}
	return n > 1
}

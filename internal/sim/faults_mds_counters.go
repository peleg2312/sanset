package sim

import (
	"strings"
	"time"
)

// FaultMDSCounters makes switch 0 (mds-a01) answer its counters the way a
// real switch can, for what the numbers MEAN (docs/simulation.md):
//   - every MDSCounterResetEvery after sansim starts its cumulative counters
//     start again from 0, as after "clear counters" or a reload;
//   - its port-channels report no operating speed (as in Cisco's NX-API
//     reference), and its first port gives oper_speed as the JSON number 32
//     (Gbps, no unit);
//   - "show interface counters detailed" also carries percentage and window
//     fields next to the tick counts (tx_wait_pct_1s, rx_wait_1m,
//     tx_wait_unavbl_72hr) and a unicast group repeating tx_wait_cnt.
//
// SANset must keep TxWait the tick count alone, read the first port as
// 32 Gbps, give each port-channel the sum of its members' speeds, and never
// emit a negative step, a NaN or a utilisation above 1.
const FaultMDSCounters = "mds-counters"

// MDSCounterResetEvery is how often the counters of FaultMDSCounters restart.
var MDSCounterResetEvery = 20 * time.Minute

func init() { FaultModes = append(FaultModes, FaultMDSCounters) }

// mdsCounterResetAt is the unix time switch 0's counters last restarted
// from 0 (0: not yet).
func (e *Estate) mdsCounterResetAt(now int64) int64 {
	since := time.Unix(now, 0).Sub(e.started)
	if since < MDSCounterResetEvery {
		return 0
	}
	return e.started.Add(since.Truncate(MDSCounterResetEvery)).Unix()
}

// mdsCounterCumulative: the fields that count up from the last reset.
func mdsCounterCumulative(k string) bool {
	switch k {
	case "rx_frames", "tx_frames", "rx_bytes", "tx_bytes", "rx_invalid_crc", "rx_error_frames", "tx_error_frames",
		"rx_discard_frames", "tx_discard_frames", "tx_wait_cnt", "rx_wait_cnt", "tx_credit_loss", "rx_credit_loss",
		"timeout_discards", "tx_b2b_credit_transitions_to_zero":
		return true
	}
	return false
}

// mdsCounterFault rewrites switch i's JSON answer to cmd for FaultMDSCounters.
// The fake's counters grow with the unix time, so a counter restarted at R
// reads v*(now-R)/now: from 0 at R, at the same rate as before.
func (e *Estate) mdsCounterFault(i int, cmd string, body any, now int64) any {
	if i != 0 || !e.Fault(FaultMDSCounters) {
		return body
	}
	rows, _ := dig(body, "TABLE_interface", "ROW_interface").([]any)
	if rows == nil {
		return body
	}
	scale := 1.0
	if r := e.mdsCounterResetAt(now); r > 0 && now > 0 {
		scale = float64(now-r) / float64(now)
	}
	rescale := func(m map[string]any) {
		for k, v := range m {
			if !mdsCounterCumulative(k) {
				continue
			}
			switch x := v.(type) {
			case int64:
				m[k] = int64(float64(x) * scale)
			case int:
				m[k] = int(float64(x) * scale)
			case float64:
				m[k] = x * scale
			}
		}
	}
	for n, x := range rows {
		row, _ := x.(map[string]any)
		if row == nil {
			continue
		}
		switch cmd {
		case "show interface":
			rescale(row)
			name, _ := row["interface"].(string)
			if strings.HasPrefix(name, "port-channel") {
				delete(row, "oper_speed")
			} else if n == 0 {
				row["oper_speed"] = 32
			}
		case "show interface counters detailed":
			tot, _ := dig(row, "TABLE_total", "ROW_total").(map[string]any)
			if tot == nil {
				continue
			}
			rescale(tot)
			tot["tx_wait_pct_1s"], tot["rx_wait_1m"], tot["tx_wait_unavbl_72hr"] = 37, 12, "5%"
			row["TABLE_unicast"] = map[string]any{"ROW_unicast": map[string]any{"tx_wait_cnt": 7, "rx_bytes": 3}}
		}
	}
	return body
}

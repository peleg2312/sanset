package sim

import (
	"fmt"
	"strconv"
	"sync"
)

// Host and fabric depth of the slow-VM diagnosis (api diagnose_hostfab.go).
// Served normal everywhere: every host LUN's queue depth
// (disk:<naa>|maxQueueDepth_average = 64). FaultHostFab plants one of each
// new cause's raw data:
//   - host-lun-qdepth: HostFabQDepthHost's first LUN at queue depth 16 with
//     QAVG and KAVG at 6 ms;
//   - host-lun-one: HostFabSlowLUNHost's first LUN at 40 ms DAVG, its other LUNs normal;
//   - fab-rxwait-host: RxWait on the first FI uplink port of the first switch
//     (about 20% of the time);
//   - fab-noisy-neighbour: HostFabNoisyHost's flows at 30 times their IOPS.
//
// host-hba-one is always on (AriaSlowHBA); fi-pc-imbalance uses the uneven
// port-channel (UnevenPortChannel).
const FaultHostFab = "hostfab"

func init() { FaultModes = append(FaultModes, FaultHostFab) }

const lunQueueDepth = 64

// HostFabQDepthHost, HostFabSlowLUNHost and HostFabNoisyHost are the hosts
// the fault plants on (indexes in e.Hosts, apart from AriaSlowHBA's).
func (e *Estate) HostFabQDepthHost() int  { return len(e.Hosts) / 3 }
func (e *Estate) HostFabSlowLUNHost() int { return len(e.Hosts) / 3 * 2 }
func (e *Estate) HostFabNoisyHost() int   { return 0 }

// hostFabDisk changes one host disk stat's base value under the fault.
func (e *Estate) hostFabDisk(i int, naa, stat string, base float64) float64 {
	if !e.Fault(FaultHostFab) || len(e.Hosts[i].LUNs) == 0 || naa != e.Hosts[i].LUNs[0] {
		return base
	}
	switch {
	case i == e.HostFabQDepthHost() && stat == "maxQueueDepth_average":
		return 16
	case i == e.HostFabQDepthHost() && (stat == "queueLatency_average" || stat == "kernelLatency_average"):
		return 6
	case i == e.HostFabSlowLUNHost() && (stat == "deviceLatency_average" || stat == "totalLatency_average"):
		return 40
	}
	return base
}

// hostFabRxWait sets RxWait on the planted FI uplink port.
func (e *Estate) hostFabRxWait(row any, sw int, port swPort, now int64) {
	if !e.Fault(FaultHostFab) || sw != 0 || port.fi == 0 || port.virt {
		return
	}
	first := ""
	for _, p := range e.switchPorts(0) {
		if p.fi > 0 && !p.virt {
			first = p.name
			break
		}
	}
	if port.name != first {
		return
	}
	if tot, _ := dig(row, "TABLE_total", "ROW_total").(map[string]any); tot != nil {
		tot["rx_wait_cnt"] = fmt.Sprint(int64(float64(now) * 80000)) // 2.5 µs ticks: 20% of every second
	}
}

// flowWeight scales a flow's IOPS: the noisy host's at 30 times.
func (e *Estate) flowWeight(h *Host) float64 {
	if e.Fault(FaultHostFab) && len(e.Hosts) > 0 && h == e.Hosts[e.HostFabNoisyHost()] {
		return 30
	}
	return 1
}

// Fabric path causes (api diagnose_fabpath.go), one fault mode each:
//   - fab-timeout-drops: timeout discards (about 120 an hour) on the second
//     FI uplink port of the first switch, with no TxWait;
//   - fab-path-aborts: FabPathAbortsHost's first fabric A path has aborted
//     and failed I/Os (about 1 in 10,000), its other paths none;
//   - fab-write-host-delay: on FabWriteDelayHost's fabric A paths the host
//     takes 4.5 ms to send write data after XFER_RDY (the write completion
//     time 5 ms longer), the array's own wait normal.
const (
	FaultFabTimeoutDrops   = "fab-timeout-drops"
	FaultFabPathAborts     = "fab-path-aborts"
	FaultFabWriteHostDelay = "fab-write-host-delay"
)

func init() {
	FaultModes = append(FaultModes, FaultFabTimeoutDrops, FaultFabPathAborts, FaultFabWriteHostDelay)
}

// fabPathHosts are the hosts the path faults plant on: from the 13th host on,
// the first two whose fabric A HBA logs in on a switch with SAN Analytics,
// whose storage group is not hot, and that are not the degraded path's host.
func (e *Estate) fabPathHosts() [2]string {
	if v, ok := fabPathHostsOf.Load(e); ok {
		return v.([2]string)
	}
	var out [2]string
	at := e.logins()
	half := max(e.Scale.Switches/2, 1)
	n := 0
	for i := 12; i < len(e.Hosts) && n < 2; i++ {
		h := e.Hosts[i]
		if e.HotSGs[h.Array]["SG_"+h.Cluster] || h.Name == e.DegradedPathHost() {
			continue
		}
		if p, ok := at[h.HBA[0]]; ok && p.sw%half < AnalyticsSwitches && p.sw < half {
			out[n] = h.Name
			n++
		}
	}
	fabPathHostsOf.Store(e, out)
	return out
}

var fabPathHostsOf sync.Map // *Estate -> [2]host name

// FabPathAbortsHost and FabWriteDelayHost name the planted hosts.
func (e *Estate) FabPathAbortsHost() string { return e.fabPathHosts()[0] }
func (e *Estate) FabWriteDelayHost() string { return e.fabPathHosts()[1] }

// fabPathFlow marks a new flow of host h in fabric f under the path faults.
func (e *Estate) fabPathFlow(fl *simFlow, h *Host, f int, second bool) {
	if f != 0 {
		return
	}
	if !second && e.Fault(FaultFabPathAborts) && h.Name == e.FabPathAbortsHost() {
		fl.aborts = true
	}
	if e.Fault(FaultFabWriteHostDelay) && h.Name == e.FabWriteDelayHost() {
		fl.wdelay = true
	}
}

// fabPathRow changes an analytics row of a marked flow: aborts and failures
// against its I/O count, the write data delay and the longer write time.
func fabPathRow(row map[string]any, f simFlow) {
	n := func(k string) float64 {
		s, _ := row[k].(string)
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
	if f.aborts {
		r, w := n("total_read_io_count"), n("total_write_io_count")
		row["read_io_aborts"], row["write_io_aborts"] = fmt.Sprint(int64(r*1e-4)), fmt.Sprint(int64(w*1e-4))
		row["read_io_failures"] = fmt.Sprint(int64(r * 2e-5))
	}
	if f.wdelay {
		row["total_write_io_host_delay_time"] = fmt.Sprint(int64(n("total_write_io_sequences_count") * 4.5 * 1000))
		row["total_write_io_time"] = fmt.Sprint(int64(n("total_write_io_time") + n("total_time_metric_based_write_io_count")*5*1000))
	}
}

// fabTimeoutDrops sets timeout discards on the planted FI uplink port.
func (e *Estate) fabTimeoutDrops(row any, sw int, port swPort, now int64) {
	if !e.Fault(FaultFabTimeoutDrops) || sw != 0 || port.fi == 0 || port.virt {
		return
	}
	k := 0
	want := ""
	for _, p := range e.switchPorts(0) {
		if p.fi > 0 && !p.virt {
			if k == 1 {
				want = p.name
				break
			}
			k++
		}
	}
	if port.name != want {
		return
	}
	if tot, _ := dig(row, "TABLE_total", "ROW_total").(map[string]any); tot != nil {
		tot["timeout_discards"] = fmt.Sprint(now / 30) // 120 an hour
	}
}

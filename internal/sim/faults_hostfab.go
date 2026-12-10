package sim

import "fmt"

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

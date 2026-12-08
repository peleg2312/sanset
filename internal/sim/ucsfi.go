package sim

import (
	"bytes"
	"fmt"
	"time"
)

// UCS fabric interconnect uplinks (docs/ucs.md). Each FI has fiUplinks FC
// uplinks in one SAN port-channel (10 on A, 20 on B). Their pWWNs log in on
// MDS ports (NPV), so the MDS end of each uplink is polled too.

const fiUplinks = 4

// FIUplinkWWPN is the pWWN of uplink p (1-based) of FI side of domain d.
func FIUplinkWWPN(d int, side string, p int) string {
	return fmt.Sprintf("20:%02x:00:de:fb:%02x:00:%02x", p, d, map[string]int{"A": 1, "B": 2}[side])
}

// fiDown: the planted down uplink (ucs-fi): ucs-01 FI-B, the last uplink.
func (e *Estate) fiDown(d int, side string, p int) bool {
	return e.Fault(FaultUCSFI) && d == 0 && side == "B" && p == fiUplinks
}

// fiRate is an uplink's traffic in bytes per second, each way: about 15%
// of 32 Gbps; the planted busy FI (ucs-fi: ucs-02 FI-A) about 92%.
func (e *Estate) fiRate(d int, side string) float64 {
	if e.Fault(FaultUCSFI) && d == 1 && side == "A" {
		return 3.68e9
	}
	return 6e8
}

// fiCRC: CRC errors per second on an uplink (ucs-fi: ucs-03 FI-B 1/2).
func (e *Estate) fiCRC(d int, side string, p int) float64 {
	if e.Fault(FaultUCSFI) && d == 2 && side == "B" && p == 2 {
		return 0.2
	}
	return 0
}

// fiMDSCRC is the extra CRC count at the MDS end of an FI uplink.
func (e *Estate) fiMDSCRC(wwpn string, now int64) int64 {
	if e.Fault(FaultUCSFI) && e.Scale.UCSDomains > 2 && wwpn == FIUplinkWWPN(2, "B", 2) {
		return int64(float64(now-e.started.Unix()) * 0.2)
	}
	return 0
}

// fiStats answers fcStats or fcErrStats: cumulative counters per uplink
// and per port-channel (the sum of its members), collected each minute.
func (e *Estate) fiStats(b *bytes.Buffer, class string, now time.Time) {
	t := float64(now.Unix() - now.Unix()%60)
	since := t - float64(e.started.Unix())
	if since < 0 {
		since = 0
	}
	at := now.Truncate(time.Minute).UTC().Format("2006-01-02T15:04:05.000")
	for d := 0; d < e.Scale.UCSDomains; d++ {
		for i, side := range []string{"A", "B"} {
			var pcRx, pcCRC float64
			for p := 1; p <= fiUplinks+1; p++ {
				dn := fmt.Sprintf("compute/sys-%d/switch-%s/slot-1/switch-fc/port-%d", 1001+d, side, p)
				rx, crc := pcRx, pcCRC
				if p <= fiUplinks {
					rate := e.fiRate(d, side)
					if e.fiDown(d, side, p) {
						rate = 0
					}
					rx = rate * t * (1 + 0.02*noise(dn, 0))
					crc = e.fiCRC(d, side, p) * since
					pcRx, pcCRC = pcRx+rx, pcCRC+crc
				} else {
					dn = fmt.Sprintf("compute/sys-%d/fabric/san/%s/pc-%d", 1001+d, side, 10*(i+1))
				}
				if class == "fcStats" {
					fmt.Fprintf(b, `<fcStats dn="%s/stats" bytesRx="%.0f" bytesTx="%.0f" packetsRx="%.0f" packetsTx="%.0f" timeCollected="%s"/>`,
						dn, rx, rx*0.9, rx/2048, rx*0.9/2048, at)
				} else {
					fmt.Fprintf(b, `<fcErrStats dn="%s/err-stats" crcRx="%.0f" discardRx="0" discardTx="0" linkFailures="0" signalLosses="0" syncLosses="0" rx="%.0f" tx="0" timeCollected="%s"/>`,
						dn, crc, crc, at)
				}
			}
		}
	}
}

package sim

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The blade side of the UCS paths (docs/ucs.md, "Server ports, IOMs and
// VIC"): each chassis of a domain has IOM 1 (to FI-A) and IOM 2 (to FI-B),
// each with iomLinks fabric ports cabled to FI server ports; each blade has
// one IOM host port per IOM and its VIC carries host-fc-1 (fabric A) and
// host-fc-2 (fabric B). UCS Central (and Manager) answer the states
// (etherSwitchIntFIo, etherServerIntFIo) and, unless ucs-no-stats, the
// counters (etherErrStats, etherTxStats, adaptorVnicStats).

const iomLinks = 4

// FaultUCSServerLink: the first host's blade (ucs-01) loses frames on its
// fabric-A side: CRC errors on its IOM 1 host port and receive errors on
// its VIC's host-fc-1, at about 0.5 a second; the FI server ports stay
// clean. The MDS sees nothing (the "one HBA slow" game day).
const FaultUCSServerLink = "ucs-server-link"

// ucsChassis lists the chassis numbers of domain d and its blades' hosts.
func (e *Estate) ucsChassis(d int) (chassis []int, blades map[int][]int) {
	blades = map[int][]int{}
	for h, host := range e.Hosts {
		if host.UCSDomain != d {
			continue
		}
		var c, b int
		if _, err := fmt.Sscanf(host.Blade, "chassis-%d/blade-%d", &c, &b); err != nil {
			continue
		}
		if _, ok := blades[c]; !ok {
			chassis = append(chassis, c)
		}
		blades[c] = append(blades[c], h)
	}
	sort.Ints(chassis)
	return chassis, blades
}

// fiServerPort is the FI server port of chassis c's IOM link l (1-based).
func fiServerPort(c, l int) int { return (c-1)*iomLinks + l }

// ucsServerLinkBad: host h's fabric side i (0 = A) is the planted bad link.
func (e *Estate) ucsServerLinkBad(h, i int) bool {
	return e.Fault(FaultUCSServerLink) && h == 0 && i == 0
}

// ucsServerPorts writes one of the server-port classes; false when class is
// not one of them.
func (e *Estate) ucsServerPorts(b *bytes.Buffer, class string, now time.Time) bool {
	switch class {
	case "etherSwitchIntFIo", "etherServerIntFIo", "etherErrStats", "etherTxStats", "adaptorVnicStats":
	default:
		return false
	}
	stats := class == "etherErrStats" || class == "etherTxStats" || class == "adaptorVnicStats"
	if stats && e.Fault(FaultUCSNoStats) {
		return true
	}
	t := float64(now.Unix() - now.Unix()%60)
	since := max(t-float64(e.started.Unix()), 0)
	at := now.Truncate(time.Minute).UTC().Format("2006-01-02T15:04:05.000")
	// A blade link carries about 60 MB/s each way; an FI server port the sum of its chassis' blades over its links.
	const bladeRate = 6e7
	for d := 0; d < e.Scale.UCSDomains; d++ {
		sys := 1001 + d
		chassis, blades := e.ucsChassis(d)
		for _, c := range chassis {
			for i, side := range []string{"A", "B"} {
				iom := i + 1
				linkRate := bladeRate * float64(len(blades[c])) / iomLinks
				for l := 1; l <= iomLinks; l++ {
					nif := fmt.Sprintf("compute/sys-%d/chassis-%d/slot-%d/fabric/port-%d", sys, c, iom, l)
					fip := fmt.Sprintf("compute/sys-%d/switch-%s/slot-1/switch-ether/port-%d", sys, side, fiServerPort(c, l))
					switch class {
					case "etherSwitchIntFIo":
						fmt.Fprintf(b, `<etherSwitchIntFIo dn="%s" chassisId="%d" slotId="%d" portId="%d" switchId="%s" peerDn="%s" peerSlotId="1" peerPortId="%d" operState="up" operSpeed="10gbps"/>`,
							nif, c, iom, l, side, fip, fiServerPort(c, l))
					case "etherErrStats":
						for _, dn := range []string{fip, nif} {
							fmt.Fprintf(b, `<etherErrStats dn="%s/err-stats" fcs="0" rcv="0" xmit="0" outDiscard="0" align="0" underSize="0" timeCollected="%s"/>`, dn, at)
						}
					case "etherTxStats":
						fmt.Fprintf(b, `<etherTxStats dn="%s/tx-stats" totalBytes="%.0f" totalPackets="%.0f" timeCollected="%s"/>`, fip, linkRate*t*(1+0.02*noise(fip, 0)), linkRate*t/2048, at)
						fmt.Fprintf(b, `<etherTxStats dn="%s/tx-stats" totalBytes="%.0f" totalPackets="%.0f" timeCollected="%s"/>`, nif, linkRate*0.8*t*(1+0.02*noise(nif, 0)), linkRate*0.8*t/2048, at)
					}
				}
				for _, h := range blades[c] {
					var bl int
					fmt.Sscanf(e.Hosts[h].Blade[strings.Index(e.Hosts[h].Blade, "/blade-")+7:], "%d", &bl)
					hif := fmt.Sprintf("compute/sys-%d/chassis-%d/slot-%d/host/port-%d", sys, c, iom, bl)
					switch class {
					case "etherServerIntFIo":
						fmt.Fprintf(b, `<etherServerIntFIo dn="%s" chassisId="%d" slotId="%d" portId="%d" peerDn="compute/sys-%d/%s/adaptor-1/ext-eth-%d" operState="up"/>`,
							hif, c, iom, bl, sys, e.Hosts[h].Blade, iom)
					case "etherErrStats":
						crc := 0.0
						if e.ucsServerLinkBad(h, i) {
							crc = 0.5 * since
						}
						fmt.Fprintf(b, `<etherErrStats dn="%s/err-stats" fcs="%.0f" rcv="%.0f" xmit="0" outDiscard="0" align="0" underSize="0" timeCollected="%s"/>`, hif, crc, crc, at)
					case "adaptorVnicStats":
						vn := fmt.Sprintf("compute/sys-%d/%s/adaptor-1/host-fc-%d", sys, e.Hosts[h].Blade, iom)
						errs := 0.0
						if e.ucsServerLinkBad(h, i) {
							errs = 0.5 * since
						}
						by := bladeRate * 0.4 * t * (1 + 0.02*noise(vn, 0))
						fmt.Fprintf(b, `<adaptorVnicStats dn="%s/vnic-stats" bytesRx="%.0f" bytesTx="%.0f" packetsRx="%.0f" packetsTx="%.0f" errorsRx="%.0f" errorsTx="0" droppedRx="0" droppedTx="0" timeCollected="%s"/>`,
							vn, by, by*0.7, by/2048, by*0.7/2048, errs, at)
					}
				}
			}
		}
	}
	return true
}

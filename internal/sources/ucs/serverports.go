package ucs

// The blade side of each vHBA's path (docs/ucs.md, "Server ports, IOMs and
// VIC"): VIC adapter -> IOM host (backplane) port -> IOM fabric port -> FI
// server port -> FI -> FC uplink. The MDS never sees this segment: a bad
// backplane lane, IOM or FI server port loses FCoE frames only UCS counts.
//
// Hourly, with the inventory (2 calls, both domains-wide on Central):
//   - etherSwitchIntFIo: IOM (or FEX) fabric ports, each cabled to one FI
//     server port (peerDn), with state and speed;
//   - etherServerIntFIo: IOM host ports, each wired to one server adaptor
//     port (peerDn ".../chassis-1/blade-3/adaptor-1/ext-eth-1").
//
// UCS Manager also gets adaptorHostFcIf (1 call) so the VIC counters of each
// host-fc interface name their vHBA's WWPN; Central already reads it.
//
// Every 5 minutes, only when the hourly read got counters (UCS Central 2.0
// and later keep none), 3 calls, each filtered by dn to the ports above:
//   - etherErrStats (FCS = CRC, rcv, xmit, outDiscard) on FI server ports
//     and IOM fabric and host ports;
//   - etherTxStats (totalBytes) on FI server ports and IOM fabric ports:
//     the two directions of each FI-IOM link;
//   - adaptorVnicStats on host-fc interfaces: the VIC's own count per vHBA.
//
// Class and attribute names are from the UCS Manager object model
// (ucsmsdk); on site the probe says which ones answered.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// IOMLink is one IOM (or FEX) fabric port and the FI server port at the
// other end of its cable.
type IOMLink struct {
	FI      string `json:"fi"`      // A or B
	Chassis string `json:"chassis"` // "chassis-1" or "fex-101"
	IOM     string `json:"iom"`     // IOM slot, "1"
	Port    string `json:"port"`    // IOM fabric port, "1" ("1/2" breakout)
	FIPort  string `json:"fi_port"` // FI server port, "1/17"; "" when UCS names no peer
	State   string `json:"state"`
	Speed   int    `json:"speed_gbps,omitempty"`
}

// IOMHostPort is one IOM host (backplane) port and the server adaptor port
// wired to it.
type IOMHostPort struct {
	FI      string `json:"fi"`
	Chassis string `json:"chassis"`
	IOM     string `json:"iom"`
	Port    string `json:"port"`
	Server  string `json:"server"`            // "chassis-1/blade-3", as ServerKey gives it
	Adaptor string `json:"adaptor,omitempty"` // "adaptor-1/ext-eth-1"
	State   string `json:"state"`
}

var (
	// iomPortDn: an IOM or FEX port, ".../chassis-1/slot-1/fabric/port-3"
	// (fabric = toward the FI) or ".../chassis-1/slot-1/host/port-5"
	// (host = backplane toward a blade); breakout adds "aggr-port-<n>/".
	iomPortDn = regexp.MustCompile(`((?:chassis|fex)-\d+)/slot-(\d+)/(fabric|host)/(?:aggr-port-(\d+)/)?port-(\d+)$`)
	// fiEthDn: an FI Ethernet port, ".../switch-A/slot-1/switch-ether/port-17".
	fiEthDn = regexp.MustCompile(`switch-([ABab])/slot-(\d+)/switch-ether/(?:aggr-port-(\d+)/)?port-(\d+)$`)
	// adaptorPeer: a server adaptor port, ".../chassis-1/blade-3/adaptor-1/ext-eth-1".
	adaptorPeer = regexp.MustCompile(`((?:chassis-\d+/blade-\d+)|(?:rack-unit-\d+))/(adaptor-\d+/ext-eth-\d+)$`)
	// hostFcDn: a VIC vHBA interface, ".../chassis-1/blade-3/adaptor-1/host-fc-1".
	hostFcDn = regexp.MustCompile(`((?:chassis-\d+/blade-\d+)|(?:rack-unit-\d+))/(adaptor-\d+/host-fc-\d+)$`)
	// serverKeyRe finds the server part of a dn or pnDn.
	serverKeyRe = regexp.MustCompile(`(chassis-\d+/blade-\d+|rack-unit-\d+)`)
)

// ServerKey gives the server part of a UCS dn ("sys/chassis-1/blade-3",
// "compute/sys-1001/chassis-1/blade-3/adaptor-1" -> "chassis-1/blade-3"),
// the label the server-port series carry; "" when the dn names no server.
func ServerKey(dn string) string {
	return serverKeyRe.FindString(dn)
}

func slotPort(slot, aggr, port string) string {
	if aggr != "" {
		return slot + "/" + aggr + "/" + port
	}
	return slot + "/" + port
}

// iomPort parses an IOM port dn: chassis, IOM slot, kind (fabric/host), port.
func iomPort(dn string) (chassis, iom, kind, port string, ok bool) {
	m := iomPortDn.FindStringSubmatch(dn)
	if m == nil {
		return "", "", "", "", false
	}
	port = m[5]
	if m[4] != "" {
		port = m[4] + "/" + m[5]
	}
	return m[1], m[2], m[3], port, true
}

// fiEthPort parses an FI Ethernet port dn: FI side and "slot/port".
func fiEthPort(dn string) (fi, port string, ok bool) {
	m := fiEthDn.FindStringSubmatch(dn)
	if m == nil {
		return "", "", false
	}
	return strings.ToUpper(m[1]), slotPort(m[2], m[3], m[4]), true
}

// Part of an inventory read by the server-port classes.
const partServerPorts = "server_ports"

// readServerPorts reads the IOM fabric and host ports (hourly). key gives
// the domain key of a dn. Best effort: a refused class keeps the last read
// (keepUnread), an absent one leaves the part empty with one line.
func (c *Client) readServerPorts(ctx context.Context, s *Session, doms map[string]*Inventory, key func(dn string) string) {
	if !c.src.UCS.ServerPortsOn() {
		return
	}
	nifs, err := s.Resolve(ctx, "etherSwitchIntFIo")
	if err != nil {
		markUnread(doms, partServerPorts)
		if errors.Is(err, ErrClassAbsent) {
			return // absentLine said so
		}
		c.issue("class_refused", c.src.Name, "etherSwitchIntFIo refused ("+err.Error()+"): IOM links to the FI server ports kept from the last read")
		return
	}
	side := map[string]string{} // domain key|chassis|iom -> FI
	for _, m := range nifs {
		dn := m.get("dn")
		ch, iom, kind, port, ok := iomPort(dn)
		inv := doms[key(dn)]
		if !ok || kind != "fabric" || inv == nil {
			continue
		}
		l := IOMLink{Chassis: ch, IOM: iom, Port: port, State: m.get("operState"), Speed: gbps(m.get("operSpeed"))}
		if fi, fp, ok := fiEthPort(m.get("peerDn")); ok {
			l.FI, l.FIPort = fi, fp
		} else {
			l.FI = fiSide(m.getAny("switchId", "peerSwitchId"))
			if ps, pp := m.get("peerSlotId"), m.get("peerPortId"); ps != "" && ps != "0" && pp != "" && pp != "0" {
				l.FIPort = slotPort(ps, strings.Trim(m.get("peerAggrPortId"), "0"), pp)
			}
		}
		if l.FI != "A" && l.FI != "B" {
			continue
		}
		side[key(dn)+"|"+ch+"|"+iom] = l.FI
		inv.ServerLinks = append(inv.ServerLinks, l)
	}
	hifs, err := s.Resolve(ctx, "etherServerIntFIo")
	if err != nil {
		if !errors.Is(err, ErrClassAbsent) {
			c.issue("class_refused", c.src.Name, "etherServerIntFIo refused ("+err.Error()+"): IOM host ports (which blade on which IOM port) left out this hour")
		}
	}
	for _, m := range hifs {
		dn := m.get("dn")
		ch, iom, kind, port, ok := iomPort(dn)
		inv := doms[key(dn)]
		if !ok || kind != "host" || inv == nil {
			continue
		}
		pm := adaptorPeer.FindStringSubmatch(m.get("peerDn"))
		if pm == nil {
			continue // a host port with no server behind it (empty slot)
		}
		fi := side[key(dn)+"|"+ch+"|"+iom]
		if fi == "" {
			fi = fiSide(m.get("switchId"))
		}
		inv.HostPorts = append(inv.HostPorts, IOMHostPort{FI: fi, Chassis: ch, IOM: iom, Port: port, Server: pm[1], Adaptor: pm[2], State: m.get("operState")})
	}
	for _, inv := range doms {
		inv.ServerPortsRead = true
	}
}

// readHostIfs (UCS Manager): which VIC host-fc interface carries each vHBA
// WWPN (adaptorHostFcIf), so the VIC counters name their vHBA. One call an
// hour, only with server_ports on; Central fills HostIf from the same class
// in its main read.
func (c *Client) readHostIfs(ctx context.Context, s *Session, inv *Inventory) {
	if !c.src.UCS.ServerPortsOn() || len(inv.VHBAs) == 0 {
		return
	}
	ifs, err := s.Resolve(ctx, "adaptorHostFcIf")
	if err != nil {
		return
	}
	byWWPN := map[string]string{}
	for _, m := range ifs {
		w, _ := usableWWPN(m.getAny("wwn", "pwwn", "wwpn", "addr"))
		if hm := hostFcDn.FindStringSubmatch(m.get("dn")); hm != nil && w != "" {
			byWWPN[w] = hm[2]
		}
	}
	for i := range inv.VHBAs {
		if h := byWWPN[inv.VHBAs[i].WWPN]; h != "" && inv.VHBAs[i].HostIf == "" {
			inv.VHBAs[i].HostIf = h
		}
	}
}

// LinkStats is one server-side port's counters (cumulative, as UCS keeps
// them): Name is the series prefix (sanset_ucs_server_port_,
// sanset_ucs_iom_port_, sanset_ucs_vhba_), Labels its labels after
// instance and source.
type LinkStats struct {
	Domain string
	Name   string
	Labels [][2]string
	At     time.Time
	Values map[string]float64
}

// linkFields maps UCS counter attributes to the series name part, per class.
var linkFields = map[string][][2]string{
	"etherErrStats":    {{"fcs", "crc_errors"}, {"rcv", "rx_errors"}, {"xmit", "tx_errors"}, {"outDiscard", "out_discards"}},
	"etherTxStats":     {{"totalBytes", "tx_bytes"}},
	"adaptorVnicStats": {{"bytesRx", "rx_bytes"}, {"bytesTx", "tx_bytes"}, {"errorsRx", "rx_errors"}, {"errorsTx", "tx_errors"}, {"droppedRx", "rx_dropped"}, {"droppedTx", "tx_dropped"}},
}

// The 5-minute reads, each filtered by dn (wcard is a regular expression on
// UCS; a server that ignores the filter answers every port, and the ones
// SANset does not know are left out here).
var linkClasses = []struct {
	class  string
	filter *filter
}{
	{"etherErrStats", &filter{op: "wcard", class: "etherErrStats", prop: "dn", value: "(switch-ether|/fabric|/host)/"}},
	{"etherTxStats", &filter{op: "wcard", class: "etherTxStats", prop: "dn", value: "(switch-ether|/fabric)/"}},
	{"adaptorVnicStats", &filter{op: "wcard", class: "adaptorVnicStats", prop: "dn", value: "/host-fc-"}},
}

// linkIndex finds what an inventory knows about a stats dn's port.
type linkIndex struct {
	fiPort map[string]IOMLink     // domain|fi|fiPort
	nif    map[string]IOMLink     // domain|chassis|iom|port
	hif    map[string]IOMHostPort // domain|chassis|iom|port
	vhba   map[string]VHBA        // domain|server|adaptor-n/host-fc-m
}

func newLinkIndex(invs []*Inventory) linkIndex {
	x := linkIndex{fiPort: map[string]IOMLink{}, nif: map[string]IOMLink{}, hif: map[string]IOMHostPort{}, vhba: map[string]VHBA{}}
	for _, inv := range invs {
		for _, l := range inv.ServerLinks {
			x.nif[inv.Domain+"|"+l.Chassis+"|"+l.IOM+"|"+l.Port] = l
			if l.FIPort != "" {
				x.fiPort[inv.Domain+"|"+l.FI+"|"+l.FIPort] = l
			}
		}
		for _, h := range inv.HostPorts {
			x.hif[inv.Domain+"|"+h.Chassis+"|"+h.IOM+"|"+h.Port] = h
		}
		for _, v := range inv.VHBAs {
			if v.HostIf != "" {
				x.vhba[inv.Domain+"|"+ServerKey(v.Server)+"|"+v.HostIf] = v
			}
		}
	}
	return x
}

// readLinkStats reads the server-port, IOM and VIC counters (every 5
// minutes). ok: at least one known port answered.
func readLinkStats(ctx context.Context, s *Session, invs []*Inventory, dom func(dn string) string, now time.Time) (out []LinkStats, ok bool) {
	x := newLinkIndex(invs)
	byKey := map[string]*LinkStats{}
	var order []string
	put := func(d, name string, labels [][2]string, at time.Time) *LinkStats {
		k := d + "|" + name
		for _, l := range labels {
			k += "|" + l[1]
		}
		ls := byKey[k]
		if ls == nil {
			ls = &LinkStats{Domain: d, Name: name, Labels: labels, At: at, Values: map[string]float64{}}
			byKey[k] = ls
			order = append(order, k)
		}
		return ls
	}
	for _, lc := range linkClasses {
		rows, err := s.ResolveFilter(ctx, lc.class, lc.filter)
		if err != nil {
			if errors.Is(err, ErrClassAbsent) {
				// No data manager keeps statistics (UCS Central 2.0+): the
				// other two counter classes are not asked either.
				break
			}
			continue
		}
		for _, m := range rows {
			dn := m.get("dn")
			d := dom(dn)
			i := strings.LastIndex(dn, "/")
			if d == "" || i < 0 {
				continue
			}
			parent := dn[:i]
			at := ucsTime(m.get("timeCollected"), now)
			var ls *LinkStats
			if fi, fp, isFI := fiEthPort(parent); isFI {
				l, known := x.fiPort[d+"|"+fi+"|"+fp]
				if !known {
					continue // an FI uplink or appliance port, not a server port
				}
				ls = put(d, "sanset_ucs_server_port_", [][2]string{{"fi", fi}, {"port", fp}, {"chassis", l.Chassis}, {"iom", l.IOM}}, at)
			} else if ch, iom, kind, port, isIOM := iomPort(parent); isIOM {
				if kind == "fabric" {
					l, known := x.nif[d+"|"+ch+"|"+iom+"|"+port]
					if !known {
						continue
					}
					ls = put(d, "sanset_ucs_iom_port_", [][2]string{{"fi", l.FI}, {"chassis", ch}, {"iom", iom}, {"port", port}, {"kind", "fabric"}}, at)
				} else {
					h, known := x.hif[d+"|"+ch+"|"+iom+"|"+port]
					if !known {
						continue // no server behind it
					}
					ls = put(d, "sanset_ucs_iom_port_", [][2]string{{"fi", h.FI}, {"chassis", ch}, {"iom", iom}, {"port", port}, {"kind", "host"}, {"server", h.Server}}, at)
				}
			} else if hm := hostFcDn.FindStringSubmatch(parent); hm != nil {
				v := x.vhba[d+"|"+hm[1]+"|"+hm[2]]
				name := v.Name
				if name == "" {
					name = hm[2]
				}
				ls = put(d, "sanset_ucs_vhba_", [][2]string{{"fi", v.FI}, {"server", hm[1]}, {"vhba", name}, {"wwpn", v.WWPN}}, at)
			} else {
				continue
			}
			for _, f := range linkFields[lc.class] {
				if v, err := strconv.ParseFloat(m.get(f[0]), 64); err == nil && v >= 0 {
					ls.Values[f[1]] = v
					ok = true
				}
			}
		}
	}
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, ok
}

// linkSamples turns the counters into samples, at the time UCS collected
// them. Empty labels (a vHBA the inventory does not name) are left out.
func linkSamples(src string, stats []LinkStats) []metrics.Sample {
	var out []metrics.Sample
	for _, ls := range stats {
		l := []metrics.Label{metrics.L("instance", ls.Domain), metrics.L("source", src)}
		for _, kv := range ls.Labels {
			if kv[1] != "" {
				l = append(l, metrics.L(kv[0], kv[1]))
			}
		}
		names := make([]string, 0, len(ls.Values))
		for n := range ls.Values {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			out = append(out, metrics.NewSample(ls.Name+n+"_total", ls.Values[n], ls.At, slices.Clone(l)...))
		}
	}
	return out
}

// serverPortSamples: state and speed of each FI server port (IOM fabric
// link) and IOM host port, from the hourly read, re-emitted every cycle.
func serverPortSamples(src string, invs []*Inventory, now time.Time) []metrics.Sample {
	up := func(state string) float64 {
		if strings.EqualFold(state, "up") || strings.EqualFold(state, "link-up") {
			return 1
		}
		return 0
	}
	var out []metrics.Sample
	for _, inv := range invs {
		for _, l := range inv.ServerLinks {
			lb := []metrics.Label{metrics.L("instance", inv.Domain), metrics.L("source", src), metrics.L("fi", l.FI), metrics.L("port", l.FIPort),
				metrics.L("chassis", l.Chassis), metrics.L("iom", l.IOM), metrics.L("iom_port", l.Port)}
			out = append(out, metrics.NewSample("sanset_ucs_server_port_up", up(l.State), now, lb...))
			if l.Speed > 0 {
				out = append(out, metrics.NewSample("sanset_ucs_server_port_speed_gbps", float64(l.Speed), now, lb...))
			}
		}
		for _, h := range inv.HostPorts {
			out = append(out, metrics.NewSample("sanset_ucs_iom_port_up", up(h.State), now, metrics.L("instance", inv.Domain), metrics.L("source", src),
				metrics.L("fi", h.FI), metrics.L("chassis", h.Chassis), metrics.L("iom", h.IOM), metrics.L("port", h.Port), metrics.L("kind", "host"), metrics.L("server", h.Server)))
		}
	}
	return out
}

// probeServerPorts prints what the server-port reads found.
func probeServerPorts(r *probe.Report, invs []*Inventory, links []LinkStats, ok bool) {
	nl, nh, nv, hostIf := 0, 0, 0, 0
	for _, inv := range invs {
		nl += len(inv.ServerLinks)
		nh += len(inv.HostPorts)
		nv += len(inv.VHBAs)
		for _, v := range inv.VHBAs {
			if v.HostIf != "" {
				hostIf++
			}
		}
	}
	r.Note("FI server ports (etherSwitchIntFIo: IOM fabric port -> FI server port)", strconv.Itoa(nl))
	r.Note("IOM host ports with a blade (etherServerIntFIo)", strconv.Itoa(nh))
	r.Note("vHBAs with their VIC interface (adaptorHostFcIf dn)", fmt.Sprintf("%d of %d", hostIf, nv))
	if nl == 0 {
		r.Check(probe.Warn, "ucs server ports", "no IOM fabric port read: etherSwitchIntFIo refused, absent or empty here; the blade side of the path is not shown")
	}
	if !ok {
		r.Note("server-port, IOM and VIC counters (etherErrStats, etherTxStats, adaptorVnicStats)", "NOT available from this source (UCS Central 2.0+ keeps no statistics): add a mode: manager source per UCS Manager domain for them")
		return
	}
	per := map[string]int{}
	for _, ls := range links {
		per[ls.Name]++
	}
	r.Note("server-port, IOM and VIC counters (etherErrStats, etherTxStats, adaptorVnicStats)",
		fmt.Sprintf("available: %d FI server ports, %d IOM ports, %d vHBAs", per["sanset_ucs_server_port_"], per["sanset_ucs_iom_port_"], per["sanset_ucs_vhba_"]))
}

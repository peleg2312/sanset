package ucs

import (
	"context"
	"regexp"
	"strings"
)

// sanPcDn: a SAN port-channel, "fabric/san/A/pc-10" (UCS Manager) or the
// same under "compute/sys-<id>/" (Central).
var sanPcDn = regexp.MustCompile(`san/([ABab])/pc-(\d+)$`)

// readSanPCs reads the FC uplink port-channels (fabricFcSanPc, one call):
// state and speed of each channel. Best effort, like setPortChannels.
func readSanPCs(ctx context.Context, s *Session, doms map[string]*Inventory, key func(dn string) string) {
	pcs, err := s.Resolve(ctx, "fabricFcSanPc")
	if err != nil {
		markUnread(doms, partPCs)
		return
	}
	for _, m := range pcs {
		pm := sanPcDn.FindStringSubmatch(m.get("dn"))
		if pm == nil {
			continue
		}
		inv := doms[key(m.get("dn"))]
		if inv == nil {
			continue
		}
		inv.PortChannels = append(inv.PortChannels, PortChannel{FI: strings.ToUpper(pm[1]), ID: pm[2], Name: m.get("name"), State: m.get("operState"), Speed: gbps(m.get("operSpeed"))})
	}
}

// serverKey is the physical server part of a dn: "chassis-1/blade-3" or
// "rack-unit-7", the same whether the dn came from UCS Manager
// ("sys/chassis-1/blade-3") or Central ("compute/sys-1008/chassis-1/blade-3").
var serverKey = regexp.MustCompile(`(chassis-\d+/blade-\d+|rack-unit-\d+)`)

// readCircuits reads the FC virtual circuits (dcxVc with transport fc,
// one call) and sets each vHBA's Pinned: the FC uplink or SAN
// port-channel the FI sends it through ("show service-profile circuit").
// Best effort: UCS Central's object model has dcxVc but may not hold it;
// then Circuits stays false and the path falls back to the fabric logins.
func readCircuits(ctx context.Context, s *Session, doms map[string]*Inventory, key func(dn string) string) {
	vcs, err := s.ResolveFilter(ctx, "dcxVc", &filter{op: "eq", class: "dcxVc", prop: "transport", value: "fc"})
	if err != nil {
		markUnread(doms, partCircuits)
		return
	}
	if len(vcs) == 0 {
		return
	}
	type vk struct{ server, fi, vhba string }
	idx := map[string]map[vk]*VHBA{}
	for dk, inv := range doms {
		m := map[vk]*VHBA{}
		for i := range inv.VHBAs {
			v := &inv.VHBAs[i]
			if sk := serverKey.FindString(v.Server); sk != "" {
				m[vk{sk, v.FI, v.Name}] = v
			}
		}
		idx[dk] = m
	}
	for _, m := range vcs {
		if t := m.get("transport"); t != "" && !strings.Contains(t, "fc") {
			continue
		}
		dk := key(m.get("dn"))
		inv := doms[dk]
		if inv == nil {
			continue
		}
		inv.Circuits = true
		sk := serverKey.FindString(m.get("dn"))
		v := idx[dk][vk{sk, fiSide(m.getAny("switchId", "fiId", "fabricId")), m.get("vnic")}]
		if v == nil {
			continue
		}
		v.Pinned = borderPort(m.get("operBorderSlotId"), m.get("operBorderAggrPortId"), m.get("operBorderPortId"))
		if vs := vsanID(m.get("vnet")); vs > 0 && v.VSAN == 0 {
			v.VSAN, v.VSANFrom = vs, "dcxVc vnet"
		}
	}
}

// borderPort names the uplink a circuit leaves through: slot 0 means a
// port-channel ("pc-10"), else "slot/port" or "slot/aggr/port" (breakout).
func borderPort(slot, aggr, port string) string {
	if port == "" || port == "0" {
		return ""
	}
	if slot == "0" || slot == "" {
		return "pc-" + port
	}
	if aggr != "" && aggr != "0" {
		return slot + "/" + aggr + "/" + port
	}
	return slot + "/" + port
}

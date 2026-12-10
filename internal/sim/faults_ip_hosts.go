package sim

import (
	"sort"
	"strings"
)

// FaultIPHosts: the last host cluster (by name) reaches its PowerMax devices
// over iSCSI and its NetApp LUNs over iSCSI, not FC, as a live site mixes
// transports. Its hosts keep their FC HBAs (zoned, logged in), the way ESXi
// hosts with both do. Unisphere gives that cluster's masking views the port
// group PG_ISCSI with Ethernet ports (SE-1G:0, SE-1G:1: no WWPN, not in the
// FC port list); Harvest lists its hosts' igroups as protocol iscsi with an
// IQN. SANset must draw no HBA, fabric or array-port lane for them and
// switch impact must not count them (internal/topology/ethernet_lanes.go).
const FaultIPHosts = "ip-hosts"

func init() { FaultModes = append(FaultModes, FaultIPHosts) }

// ipCluster is the host cluster that uses iSCSI under ip-hosts ("" when the
// mode is off or there are no clusters).
func (e *Estate) ipCluster() string {
	if !e.Fault(FaultIPHosts) {
		return ""
	}
	var cls, na []string // all clusters; those with NetApp hosts
	seen := map[string]bool{}
	for _, h := range e.Hosts {
		if !seen[h.Cluster] {
			seen[h.Cluster] = true
			cls = append(cls, h.Cluster)
			if e.NetAppHosts[h.Name] {
				na = append(na, h.Cluster)
			}
		}
	}
	if len(cls) < 2 { // keep one cluster on FC, so both kinds stay in the estate
		return ""
	}
	if len(na) > 0 { // one cluster that has both a PowerMax and a NetApp side
		cls = na
	}
	sort.Strings(cls)
	return cls[len(cls)-1]
}

// ipHostIQN is the iSCSI initiator name of a host under ip-hosts.
func ipHostIQN(h *Host) string {
	return "iqn.1998-01.com.vmware:" + strings.SplitN(h.Name, ".", 2)[0]
}

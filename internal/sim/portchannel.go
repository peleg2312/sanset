package sim

import "fmt"

// Port-channel members (docs/portchannel.md): each ISL port-channel has four
// 32G members on module 16, answered by "show port-channel database". One
// port-channel always carries its traffic unevenly: port-channel1 of the
// first switch sends about two thirds of a member's line rate down its
// first member and little down the others (the peer outlier
// "uneven traffic across members of one port-channel").

const pcMembers = 4

// pcMemberName: port-channel pc's k-th member (fc16/1-4 for port-channel1).
func pcMemberName(pc, k int) string { return fmt.Sprintf("fc16/%d", (pc-1)*pcMembers+k+1) }

// UnevenPortChannel is the planted uneven port-channel: switch index, port-channel, loaded member.
func (e *Estate) UnevenPortChannel() (sw int, pc string, member string) {
	return 0, "port-channel1", pcMemberName(1, 0)
}

func (e *Estate) unevenPC(sw, pc int) bool { return sw == 0 && pc == 1 }

// pcMemberRates splits a port-channel's rate (bytes/s) over its members:
// evenly, or with the first member carrying about 66% of 32 Gbps.
func pcMemberRates(uneven bool, rate float64) []float64 {
	out := make([]float64, pcMembers)
	for k := range out {
		out[k] = rate / pcMembers
	}
	if uneven {
		out[0], out[1], out[2], out[3] = 2.65e9, 0.25e9, 0.3e9, 0.22e9
	}
	return out
}

// portChannelDB answers "show port-channel database" (layout as
// internal/sources/mds/testdata/port_channel_database.json).
func portChannelDB() map[string]any {
	var rows []any
	for pc := 1; pc <= islPortChannels; pc++ {
		var ms []any
		for k := 0; k < pcMembers; k++ {
			st := "up"
			if k == 0 {
				st = "up *"
			}
			ms = append(ms, map[string]any{"port": pcMemberName(pc, k), "port_status": st})
		}
		rows = append(rows, map[string]any{"port_channel": fmt.Sprintf("port-channel%d", pc), "admin_channel_mode": "active", "oper_channel_mode": "active",
			"first_oper_port": pcMemberName(pc, 0), "total_ports": fmt.Sprint(pcMembers), "up_ports": fmt.Sprint(pcMembers),
			"TABLE_member": map[string]any{"ROW_member": ms}})
	}
	return map[string]any{"TABLE_port_channel": map[string]any{"ROW_port_channel": rows}}
}

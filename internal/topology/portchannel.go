package topology

import (
	"context"
	"sort"
)

// Port-channel membership (docs/portchannel.md), from the MDS
// "show port-channel database". The table came without a schema bump: a
// snapshot built before it has no table, and Known is false.

// PortChannel is one port-channel of a switch and its member ports.
type PortChannel struct {
	Switch, Name, State, Speed string
	Members                    []PCMember
}

// PCMember is one member port, with its state and speed from switch_ports.
type PCMember struct {
	Port, State, Speed string
}

// PortChannels is every switch's port-channels with members.
type PortChannels struct {
	// Known: the snapshot has the membership table (built by a release that reads it).
	Known bool
	List  []PortChannel // by switch, then port-channel
	// MemberOf: switch/member port -> port-channel.
	MemberOf map[string]string
}

// BySwitch returns one switch's port-channels.
func (p *PortChannels) BySwitch(sw string) []PortChannel {
	var out []PortChannel
	for _, pc := range p.List {
		if pc.Switch == sw {
			out = append(out, pc)
		}
	}
	return out
}

// PortChannels reads the membership once per snapshot.
func (s *Snapshot) PortChannels(ctx context.Context) (*PortChannels, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	if s.pcs != nil {
		return s.pcs, nil
	}
	out := &PortChannels{MemberOf: map[string]string{}}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='port_channel_members'").Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		s.pcs = out
		return out, nil
	}
	out.Known = true
	rows, err := s.db.QueryContext(ctx, `
SELECT m.switch, m.channel, COALESCE(pc.state,''), COALESCE(pc.speed,''), m.member, COALESCE(m.state, p.state, ''), COALESCE(p.speed,'')
FROM port_channel_members m
LEFT JOIN switch_ports pc ON pc.switch = m.switch AND pc.port = m.channel
LEFT JOIN switch_ports p ON p.switch = m.switch AND p.port = m.member`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := map[string]int{}
	for rows.Next() {
		var sw, ch, chState, chSpeed string
		var m PCMember
		if err := rows.Scan(&sw, &ch, &chState, &chSpeed, &m.Port, &m.State, &m.Speed); err != nil {
			return nil, err
		}
		k := sw + "/" + ch
		i, ok := idx[k]
		if !ok {
			i = len(out.List)
			idx[k] = i
			out.List = append(out.List, PortChannel{Switch: sw, Name: ch, State: chState, Speed: chSpeed})
		}
		out.List[i].Members = append(out.List[i].Members, m)
		out.MemberOf[sw+"/"+m.Port] = ch
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out.List, func(i, j int) bool {
		a, b := out.List[i], out.List[j]
		if a.Switch != b.Switch {
			return a.Switch < b.Switch
		}
		return portLess(a.Name, b.Name)
	})
	for _, pc := range out.List {
		sort.Slice(pc.Members, func(i, j int) bool { return portLess(pc.Members[i].Port, pc.Members[j].Port) })
	}
	s.pcs = out
	return out, nil
}

package topology

import (
	"fmt"
	"sort"
	"strings"
)

// ChangePortChannel: a member port joined or left an MDS port-channel, or a
// member's state changed ("fc1/3 left port-channel5 on mds-a-01").
//
// The comparison reads the stored membership (port_channel_members, from
// "show port-channel database"), never metric labels: a member's
// port_kind label is not kept across a collector restart. A switch is
// compared only when both builds read it (both_sw) and both hold at least
// one member for it: the first read after a collector restart that the
// switch refused or failed leaves no membership, and that is not every
// member leaving. A switch whose inventory is stale keeps its last copy, so
// it shows no change either.
const ChangePortChannel = "portchannel"

// pcMember is one member row of one build, keyed by spelling-free names.
type pcMember struct {
	sw, channel, member, state string // names as stored (the newer build's)
}

func (d *differ) portChannels(l *changeLog) {
	if !d.hasTable("main.", "port_channel_members") || !d.hasTable("p.", "port_channel_members") {
		return
	}
	read := func(s string) map[string]pcMember {
		out := map[string]pcMember{}
		for _, r := range d.query(`SELECT m.switch, m.channel, m.member, COALESCE(m.state,'') FROM ` + s + `port_channel_members m
WHERE m.switch IN (SELECT name FROM both_sw)
  AND m.switch IN (SELECT DISTINCT switch FROM main.port_channel_members)
  AND m.switch IN (SELECT DISTINCT switch FROM p.port_channel_members)`) {
			// A member is one port of one switch: the key is the switch and the
			// member (spelled either way), its channel is a value, so a member
			// moved from one channel to another is one row.
			out[r[0]+"\x00"+portNameKey(r[2])] = pcMember{r[0], r[1], r[2], r[3]}
		}
		return out
	}
	old, cur := read("p."), read("main.")
	if d.err != nil {
		return
	}
	// The ports HBAs log in on (FLOGI names the port-channel), so a chart of
	// a VM behind it shows the change: ref the channel in that spelling too.
	loginPort := map[string]string{}
	for _, r := range d.query(`SELECT DISTINCT switch, port FROM main.fabric_logins WHERE switch IN (SELECT DISTINCT switch FROM main.port_channel_members)`) {
		loginPort[r[0]+"\x00"+portNameKey(r[1])] = r[1]
	}
	refs := func(m pcMember, channels ...string) []string {
		out := []string{"switch:" + m.sw, "port:" + m.sw + "/" + m.member}
		for _, ch := range channels {
			out = append(out, "port:"+m.sw+"/"+ch)
			if lp := loginPort[m.sw+"\x00"+portNameKey(ch)]; lp != "" && lp != ch {
				out = append(out, "port:"+m.sw+"/"+lp)
			}
		}
		return out
	}
	keys := make([]string, 0, len(old)+len(cur))
	for k := range old {
		keys = append(keys, k)
	}
	for k := range cur {
		if _, ok := old[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		o, inOld := old[k]
		n, inNew := cur[k]
		switch {
		case !inOld:
			l.add(ChangePortChannel, "joined", n.sw+" "+n.member,
				fmt.Sprintf("%s joined %s on %s%s", n.member, n.channel, n.sw, pcStateText(n.state)), refs(n, n.channel)...)
		case !inNew:
			l.add(ChangePortChannel, "left", o.sw+" "+o.member,
				fmt.Sprintf("%s left %s on %s", o.member, o.channel, o.sw), refs(o, o.channel)...)
		case portNameKey(o.channel) != portNameKey(n.channel):
			l.add(ChangePortChannel, "moved", n.sw+" "+n.member,
				fmt.Sprintf("%s left %s and joined %s on %s", n.member, o.channel, n.channel, n.sw), refs(n, o.channel, n.channel)...)
		default:
			// State: only when both builds say it (a version that gives no
			// state is "not known", not a change), and not a spelling.
			os, ns := pcState(o.state), pcState(n.state)
			if os == "" || ns == "" || os == ns {
				continue
			}
			act := "member " + ns
			if ns != "up" && ns != "down" {
				act = "member state changed"
			}
			l.add(ChangePortChannel, act, n.sw+" "+n.member,
				fmt.Sprintf("%s of %s on %s went %s (was %s)", n.member, n.channel, n.sw, ns, os), refs(n, n.channel)...)
		}
	}
}

// pcState folds the switch's member state words: "up", "Up", "UP",
// "up(active)" are up; "down", "nonoperational", "suspended" stay as said.
func pcState(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexAny(s, " (["); i > 0 {
		s = s[:i]
	}
	switch s {
	case "", "-", "--", "n/a", "unknown":
		return ""
	case "up", "active", "trunking", "operational":
		return "up"
	}
	return s
}

func pcStateText(s string) string {
	if st := pcState(s); st != "" && st != "up" {
		return " (" + st + ")"
	}
	return ""
}

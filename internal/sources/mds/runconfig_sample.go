package mds

import (
	"fmt"
	"strings"
)

// SampleSpec describes a made-up running config, for sansim and the
// browser demo (never used against a real switch).
type SampleSpec struct {
	Switch string
	Fabric string // A | B
	Index  int    // the switch's position, so switches change on different days
	VSAN   int
	Ports  int // fc1/1 .. fc1/Ports
	Zones  []Zone
	// Day is days since 1970-01-01 UTC: the config changes a little each day.
	Day int
	// Drift: this switch strays from the fabric's port-monitor policy (golden compare).
	Drift bool
}

// SampleConfig prints an NX-OS-like running config. It changes slightly
// with the day: one port shut, a zone's members, a port-monitor threshold
// and, every few days, a feature or NTP server.
func SampleConfig(s SampleSpec) string {
	var b strings.Builder
	d := s.Day + 3*s.Index
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	w("!Command: show running-config")
	w("!Running configuration last done at: Mon Dec  7 02:%02d:11 2026", s.Index)
	w("!Time: Tue Dec  8 01:%02d:40 2026", s.Index)
	w("")
	w("version 9.4(1)")
	w("power redundancy-mode redundant")
	for _, f := range []string{"npiv", "fport-channel-trunk", "telnet", "nxapi", "analytics"} {
		if f == "telnet" {
			continue
		}
		if f == "analytics" && d%9 == 4 {
			continue // turned off for a day
		}
		w("feature %s", f)
	}
	w("role name storage-ro")
	w("  description read-only for storage tools")
	w("  rule 1 permit show")
	w("username admin password 5 $5$Ab3dE$Q1w2e3r4t5y6u7i8o9p0  role network-admin")
	w("username sanset password 5 $5$Zx9yW$k%04dlmnopqrstuvwx  role network-operator", d%2) // rotated: masked anyway
	w("ip domain-lookup")
	w("tacacs-server key 7 \"Fewhg1234\"")
	w("tacacs-server host 10.20.1.11 key 7 \"Fewhg1234\"")
	w("aaa group server tacacs+ ISE")
	w("    server 10.20.1.11")
	w("snmp-server user admin network-admin auth md5 0x8f1a2b3c4d5e6f708192a3b4c5d6e7f8 priv aes-128 0x11223344556677889900aabbccddeeff localizedkey")
	w("snmp-server community nmsRO group network-operator")
	w("snmp-server host 10.20.5.40 traps version 2c nmsRO")
	ntp := "10.20.0.10"
	if d%11 == 6 {
		ntp = "10.20.0.12"
	}
	w("ntp server %s use-vrf management", ntp)
	w("ntp server 10.20.0.11 use-vrf management")
	w("logging server 10.20.5.41 6 use-vrf management")
	w("system default switchport trunk mode auto")
	w("port-monitor name fabricmon_edge_policy")
	w("  logical-type edge")
	rising := 10
	if s.Drift {
		rising = 20
	}
	w("  counter link-loss poll-interval 30 delta rising-threshold 5 event 4 falling-threshold 1 event 4 alerts syslog rmon")
	w("  counter credit-loss-reco poll-interval 1 delta rising-threshold 1 event 4 falling-threshold 0 event 4 alerts syslog rmon")
	w("  counter tx-credit-not-available poll-interval 1 delta rising-threshold %d event 4 falling-threshold 0 event 4 alerts syslog rmon portguard flap", rising+d%3)
	w("  counter tx-slowport-oper-delay poll-interval 1 absolute rising-threshold 50 event 4 falling-threshold 0 event 4 alerts syslog rmon")
	w("port-monitor activate fabricmon_edge_policy")
	w("vsan database")
	w("  vsan %d name VSAN_%s_PROD", s.VSAN, s.Fabric)
	for p := 1; p <= s.Ports; p++ {
		w("  vsan %d interface fc1/%d", s.VSAN, p)
	}
	w("fcdomain fcid database")
	w("  vsan %d wwn 20:01:00:3a:9c:%02x:00:01 fcid 0x%02x0000 dynamic", s.VSAN, s.Index, s.Index+1)
	w("device-alias database")
	for i, z := range s.Zones {
		if i >= 20 {
			break
		}
		if len(z.Members) > 0 {
			w("  device-alias name %s pwwn %s", strings.TrimPrefix(z.Name, "z_"), z.Members[0])
		}
	}
	w("device-alias commit")
	w("zone mode enhanced vsan %d", s.VSAN)
	extra := (d / 2) % 3 // a zone added, then removed again
	for i, z := range s.Zones {
		w("zone name %s vsan %d", z.Name, s.VSAN)
		for j, m := range z.Members {
			if i == d%len(s.Zones) && j == len(z.Members)-1 && len(z.Members) > 2 && d%4 == 1 {
				continue // a target removed from one zone for a day
			}
			w("    member pwwn %s", m)
		}
	}
	if extra == 1 && len(s.Zones) > 0 {
		w("zone name z_migration_%d vsan %d", s.Index, s.VSAN)
		w("    member pwwn %s", s.Zones[0].Members[0])
	}
	w("zoneset name zs_%s vsan %d", strings.ToLower(s.Fabric), s.VSAN)
	for _, z := range s.Zones {
		w("    member %s", z.Name)
	}
	if extra == 1 && len(s.Zones) > 0 {
		w("    member z_migration_%d", s.Index)
	}
	w("zoneset activate name zs_%s vsan %d", strings.ToLower(s.Fabric), s.VSAN)
	w("interface mgmt0")
	w("  ip address 10.20.%d.%d/24", 2+map[string]int{"A": 0, "B": 1}[s.Fabric], 10+s.Index)
	shut := d%s.Ports + 1
	for p := 1; p <= s.Ports; p++ {
		w("interface fc1/%d", p)
		w("  switchport speed 32000")
		w("  switchport description port %d", p)
		if p == shut {
			w("  shutdown")
		} else {
			w("  no shutdown")
		}
	}
	w("switchname %s", s.Switch)
	w("boot kickstart bootflash:/m9700-sf4ek9-kickstart-mz.9.4.1.bin")
	return b.String()
}

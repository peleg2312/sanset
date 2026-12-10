package topology

// markFIPortChannelLogins names the FI behind an F port-channel. Site
// 2026-12-10: UCS FIs in NPV mode reach the MDS through F port-channels (TF
// trunking); the FI logs in on the port-channel with the channel's own pWWN,
// which UCS Central does not list as an uplink, so the login read as an
// unknown device and the switch's Connected tab showed no FI. On a port
// where every other login is a vHBA behind one FI, an unknown login (no
// host, array or FI) is that FI's own.
func markFIPortChannelLogins(ports []SwitchPort) {
	for i := range ports {
		ls := ports[i].Logins
		fi, vhbas, ok := "", 0, true
		for _, l := range ls {
			switch {
			case l.ViaFI != "":
				if fi != "" && fi != l.ViaFI {
					ok = false
				}
				fi, vhbas = l.ViaFI, vhbas+1
			case l.FI != "" || l.Host != "" || l.Array != "":
				ok = false
			}
		}
		if !ok || vhbas == 0 {
			continue
		}
		for k := range ls {
			if ls[k].ViaFI == "" {
				ls[k].FI = fi
			}
		}
	}
}

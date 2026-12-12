package api

// The UCS fabric interconnect step of the VM diagnosis (docs/diagnosis.md,
// docs/ucs.md): for each FI the VM's vHBAs go through, its SAN uplinks or
// port-channel: how many are down, their load and errors from UCS's own
// counters (when the source keeps them), the same at the MDS port each
// uplink lands on, and open UCS faults on those ports. The FI sits between
// the HBAs and the MDS, so like a switch port it explains a slow VM only
// when the array answers normally.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

// Limits on the FI step. Errors are per hour (UCS counters roll over the
// hour faster than the MDS's 24-hour CRC check): any is a warning, 10 an
// hour means frames are lost every few minutes.
const (
	fiErrWarn, fiErrBad = 1, 10
)

// fiDiag is what the FI step read: UCS health per FI and the MDS end of its uplinks.
type fiDiag struct {
	fis                       []FIHealth
	fabric                    map[string]string      // domain/side -> the MDS fabric its vHBAs log in to
	faults                    map[string]string      // item name -> its first open fault in full, for the verdict
	land                      map[string][][2]string // domain/side -> MDS switch and port its lane's uplinks land on
	mUtil, mUtilPk, mTW, mCRC map[string]float64     // MDS side, by switch/port
	// blades: the blade side of each vHBA on the paths (VIC, IOM host
	// port, the chassis' FI server ports; fi_server.go), by WWPN.
	blades map[string]*BladeLink
	// mdsFI: the MDS end of each FI uplink ("mds-a-02 fc1/46") -> the FI
	// uplink ("FI-A ucs-dc17 uplink 1/30"), and its speed in Gbps.
	mdsFI    map[string]string
	upSpeeds map[string]int
}

// fiQueries starts the FI step's reads in q (one goroutine: the UCS
// queries of fiHealth, then the MDS ports the uplinks land on). Nil when
// no path of the VM goes through a known FI.
func (s *Server) fiQueries(q *queries, t *topology.Snapshot, d *topology.VMDetail) *fiDiag {
	var paths []topology.PathRow
	fd := &fiDiag{fabric: map[string]string{}, land: map[string][][2]string{}, faults: map[string]string{}, mdsFI: map[string]string{}, upSpeeds: map[string]int{}}
	for _, p := range d.Paths {
		if p.UCSDomain != "" && p.WWPN != "" {
			paths = append(paths, p)
			if p.Fabric != "" {
				fd.fabric[p.UCSDomain+"/"+p.FISide] = p.Fabric
			}
		}
	}
	if len(paths) == 0 {
		return nil
	}
	q.wg.Add(1)
	go func() {
		defer logx.Recover("diagnose_fi:53")
		defer q.wg.Done()
		try := func(query string, key func(map[string]string) string) map[string]float64 {
			q.sem <- struct{}{}
			defer func() { <-q.sem }()
			v, err := q.s.instant(q.ctx, query, key)
			if err != nil {
				q.mu.Lock()
				q.errs = append(q.errs, err.Error())
				q.mu.Unlock()
			}
			return v
		}
		fis := s.fiHealth(q.ctx, paths, try)
		var keys []bladeKey
		for _, p := range paths {
			if p.UCSServer != "" {
				keys = append(keys, bladeKey{WWPN: p.WWPN, Domain: p.UCSDomain, Side: p.FISide, Server: p.UCSServer})
			}
		}
		blades := bladeLinks(try, keys)
		// Where each lane's uplinks (or port-channel) land on the MDS.
		ports := map[[2]string]bool{}
		if t != nil {
			for _, h := range fis {
				p, err := t.FIDetail(q.ctx, h.Domain, h.Side)
				if err != nil {
					continue
				}
				mine := map[string]bool{}
				for _, u := range h.Uplinks {
					mine[u] = true
				}
				seen := map[[2]string]bool{}
				add := func(sw, port string) {
					k := [2]string{sw, port}
					if sw == "" || seen[k] {
						return
					}
					seen[k], ports[k] = true, true
					fd.land[h.Domain+"/"+h.Side] = append(fd.land[h.Domain+"/"+h.Side], k)
				}
				for _, u := range p.Uplinks {
					if u.Switch != "" && u.SwitchPort != "" {
						q.mu.Lock()
						fd.mdsFI[u.Switch+" "+u.SwitchPort] = "FI-" + h.Side + " " + h.Domain + " uplink " + u.Port
						if u.Speed > 0 {
							fd.upSpeeds[u.Switch+" "+u.SwitchPort] = u.Speed
						}
						q.mu.Unlock()
					}
					if mine[u.Port] {
						add(u.Switch, u.SwitchPort)
					}
				}
				for _, pc := range p.PortChannels {
					if pc.ID == h.PortChannel {
						add(pc.Switch, pc.SwitchPort)
					}
				}
			}
		}
		if len(ports) > 0 {
			var sws, pts []string
			for k := range ports {
				sws, pts = append(sws, k[0]), append(pts, k[1])
			}
			sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
			key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
			by := "max by (instance, port) "
			parallel(
				func() { fd.mUtil = try(by+"(avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key) },
				func() { fd.mUtilPk = try(by+"(max_over_time(sanset_mds_port_utilization_ratio"+sel+"[24h]))", key) },
				func() { fd.mTW = try(by+"("+counterInc("sanset_mds_port_txwait_total", sel, "15m")+")", key) },
				func() { fd.mCRC = try(by+"("+counterInc("sanset_mds_port_crc_errors_total", sel, "1h")+")", key) },
			)
		}
		q.mu.Lock()
		fd.fis, fd.blades = fis, blades
		q.mu.Unlock()
	}()
	return fd
}

// items builds one item per FI on the VM's paths.
func (fd *fiDiag) items() []DiagItem {
	if fd == nil {
		return nil
	}
	var out []DiagItem
	for _, h := range fd.fis {
		id := h.Domain + "/" + h.Side
		var checks []Check
		name := "FI-" + h.Side + " " + h.Domain
		// Uplinks down: of the uplinks (or port-channel members) the vHBAs leave through.
		n, down := float64(len(h.Uplinks)), float64(len(h.Down))
		dc := Check{Label: "Uplinks down", Unit: "count", State: "nodata"}
		if n > 0 {
			dc = limitCheck("Uplinks down", "count", &down, nil, 1, n)
			switch {
			case down == n:
				dc.Note = "every uplink of the lane is down: its vHBAs have no way out of the FI"
			case down > 0:
				what := "its uplinks"
				if h.PortChannel != "" {
					what = "port-channel " + h.PortChannel
				}
				dc.Note = fmt.Sprintf("%s runs on %d of %d (%s down)", what, int(n-down), int(n), strings.Join(h.Down, ", "))
			}
		} else {
			dc.Note = "UCS does not say which uplinks the vHBAs use"
		}
		checks = append(checks, dc)
		pct := func(v *float64) *float64 {
			if v == nil {
				return nil
			}
			x := *v * 100
			return &x
		}
		util := limitCheck("Utilisation (UCS counters)", "%", pct(h.Util), nil, lim().PortWarn, lim().PortBad)
		errs := limitCheck("Errors, last hour (UCS: CRC, discards, link failures)", "count", h.Errors, nil, fiErrWarn, fiErrBad)
		if util.State == "nodata" {
			util.Note = "UCS Central gives no port counters; showing the MDS port the uplink lands on"
		}
		if errs.State == "nodata" {
			errs.Note = "UCS Central gives no port counters; see CRC at the MDS end"
		}
		if errs.State == "bad" || errs.State == "warn" {
			errs.Note = "bad SFP or cable on the uplink: frames are dropped and retried"
		}
		checks = append(checks, util, errs)
		// The MDS end: the busiest landing port, CRC errors summed.
		var mu, mpk, mtw, mcrc *float64
		for _, k := range fd.land[id] {
			pid := k[0] + "/" + k[1]
			mx := func(dst **float64, m map[string]float64, scale float64) {
				if v, ok := m[pid]; ok {
					v *= scale
					if *dst == nil || v > **dst {
						*dst = &v
					}
				}
			}
			mx(&mu, fd.mUtil, 100)
			mx(&mpk, fd.mUtilPk, 100)
			mx(&mtw, fd.mTW, txwaitTick/window*100)
			if v, ok := fd.mCRC[pid]; ok {
				if mcrc == nil {
					mcrc = new(float64)
				}
				*mcrc += v
			}
		}
		if mtw != nil {
			*mtw = min(*mtw, 100)
		}
		mUtil := limitCheck("Utilisation at the MDS end", "%", mu, mpk, lim().PortWarn, lim().PortBad)
		mTW := limitCheck("TxWait at the MDS end (FI slow to return credits)", "%", mtw, nil, lim().TxWaitWarn, lim().TxWaitBad)
		mCRC := limitCheck("CRC errors at the MDS end, last hour", "count", mcrc, nil, fiErrWarn, fiErrBad)
		if len(fd.land[id]) == 0 {
			mUtil.Note = "no uplink of this FI logged in on a polled MDS port"
		}
		checks = append(checks, mUtil, mTW, mCRC)
		// Some uplinks down hurts when the ones left are busy: then it is bad.
		if dc.State == "warn" && (in(util.State, "warn", "bad") || in(mUtil.State, "warn", "bad")) {
			dc.State = "bad"
			dc.Note += ", and the ones left are busy"
			checks[0] = dc
		}
		// Open UCS faults on the lane's ports: major or critical is bad.
		var major, other []FIFault
		for _, f := range h.Faults {
			if f.Severity == "critical" || f.Severity == "major" {
				major = append(major, f)
			} else {
				other = append(other, f)
			}
		}
		fc := Check{Label: "Open UCS faults on its uplinks", Unit: "count", Warn: 1, Bad: 1, State: "ok"}
		nf := float64(len(major))
		fc.Now = &nf
		switch {
		case len(major) > 0:
			fc.State, fc.Note = "bad", major[0].Port+" "+major[0].Code+" ("+major[0].Severity+")"
			fd.faults[name] = faultText(major[0])
		case len(other) > 0:
			no := float64(len(other))
			fc.Now, fc.State, fc.Note = &no, "warn", other[0].Port+" "+other[0].Code+" ("+other[0].Severity+")"
			fd.faults[name] = faultText(other[0])
		}
		checks = append(checks, fc)
		checks = append(checks, fd.bladeChecks(h)...)
		sub := "uplinks " + strings.Join(h.Uplinks, ", ")
		if h.PortChannel != "" {
			sub = fmt.Sprintf("SAN port-channel %s (%d uplinks)", h.PortChannel, len(h.Uplinks))
		}
		if len(fd.land[id]) == 1 {
			sub += " to " + fd.land[id][0][0] + " " + fd.land[id][0][1]
		}
		out = append(out, DiagItem{Name: name, Sub: sub, Fabric: fd.fabric[id],
			Link: "/fabric/fi/" + h.Domain + "/" + h.Side, Checks: checks})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fabric+out[i].Name < out[j].Fabric+out[j].Name })
	return out
}

// notCollected is what the FI step cannot see.
func (fd *fiDiag) notCollected() []string {
	if fd == nil || len(fd.fis) == 0 {
		return nil
	}
	out := []string{"Latency per vHBA inside the fabric interconnect: UCS keeps no such counter, so the FI is judged by its uplinks' state, load, errors and faults."}
	stats := false
	for _, h := range fd.fis {
		stats = stats || h.Util != nil || h.Errors != nil
	}
	bstats := false
	for _, b := range fd.blades {
		bstats = bstats || b.StatsAvailable
	}
	if len(fd.blades) > 0 && !bstats {
		out = append(out, "UCS counters of the blade side (VIC vHBA, IOM host port, FI server ports): the source keeps none (UCS Central 2.0 and later), so only their up/down state is checked; a UCS Manager source per domain gives them.")
	}
	if !stats {
		out = append(out, "UCS port counters for the FI uplinks: the source keeps none (UCS Central 2.0 and later), so their load and errors are read at the MDS port each uplink lands on.")
	}
	return out
}

func faultText(f FIFault) string {
	s := f.Port + " " + f.Code + " (" + f.Severity + ")"
	if f.Descr != "" {
		s += ": " + f.Descr
	}
	return s
}

// fiVerdict rules in the FI causes, after credit loss and before the other
// fabric causes: an uplink down with the rest busy, uplinks near line rate,
// uplink errors, a major fault. Like switch ports, only for a slow VM whose
// array answers normally (the array causes are ruled in first).
func fiVerdict(fd *fiDiag, slow bool, find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string)) {
	if !slow {
		return
	}
	busiest := func(it *DiagItem) *Check {
		var b *Check
		for i := range it.Checks {
			c := &it.Checks[i]
			if strings.HasPrefix(c.Label, "Utilisation") && c.Now != nil && (b == nil || *c.Now > *b.Now) {
				b = c
			}
		}
		return b
	}
	faultLine := func(it *DiagItem) string {
		if fd != nil && fd.faults[it.Name] != "" {
			return " UCS reports " + fd.faults[it.Name] + "."
		}
		return ""
	}
	if it, c := find("fi", "Uplinks down", "bad"); it != nil && c.Now != nil && *c.Now >= c.Bad {
		set("fi", "fi-uplink-down", fmt.Sprintf("Every uplink of %s on this VM's path is down", it.Name),
			fmt.Sprintf("%s: the vHBAs on this FI cannot reach the fabric, so all I/O goes through the other FI with no redundancy.%s", strings.ToUpper(c.Note[:1])+c.Note[1:], faultLine(it)),
			"In UCS Manager, check the FI's FC uplinks and SAN port-channel (Equipment > Fabric Interconnects > FC ports) and the open faults.",
			"On the MDS: show port-channel summary and show interface brief for the ports they land on; check the SFPs and cables.",
			"Until fixed, the VM's hosts have one fabric: do not reboot or zone the other side.")
	}
	if it, c := find("fi", "Uplinks down", "bad"); it != nil {
		if u := busiest(it); u != nil && (u.State == "warn" || u.State == "bad") {
			set("fi", "fi-uplink-down", fmt.Sprintf("%s: %s, the uplinks left are %s busy", it.Name, strings.TrimSuffix(c.Note, ", and the ones left are busy"), pctText(u.Now)),
				fmt.Sprintf("The uplinks that are up carry the whole load of the FI's vHBAs, so frames queue on the way to the switch. The array answers normally.%s", faultLine(it)),
				"Bring the down uplinks back: check their SFPs and cables, and the open UCS faults on them.",
				"On the MDS: show port-channel summary (members down?) and show interface for the member ports.",
				"Meanwhile, re-pin some vHBAs to another uplink or port-channel in UCS, or move busy VMs to hosts on another domain.")
		}
	}
	if it, c := find("fi", "Utilisation", "bad"); it != nil {
		where := "UCS's own counters"
		if strings.Contains(c.Label, "MDS") {
			where = "the MDS port they land on"
		}
		set("fi", "fi-uplink-busy", fmt.Sprintf("The uplinks of %s are near line rate (%s)", it.Name, pctText(c.Now)),
			fmt.Sprintf("Its %s is close to full (read from %s), so frames from every vHBA pinned to it wait in the FI for room on its uplinks. The array answers normally; the time is lost between the host and the switch.", it.Sub, where),
			"Rebalance pinning in UCS: spread the vHBAs over more uplinks or port-channels (the FI page shows how many are pinned where).",
			"Add uplinks to the SAN port-channel, or check they run at their full speed (show port-channel summary on the MDS, operating speed in UCS).",
			"Find the busiest hosts behind this FI (the FI page lists them) and spread them over both domains.")
	}
	for _, label := range []string{"Errors, last hour", "CRC errors at the MDS end"} {
		if it, c := find("fi", label, "bad"); it != nil {
			end := "the FI receives"
			if strings.Contains(label, "MDS") {
				end = "the MDS receives from the FI"
			}
			set("fi", "fi-port-errors", fmt.Sprintf("Bit errors on an uplink of %s: %s in the last hour", it.Name, num(c.Now)),
				fmt.Sprintf("Corrupt or lost frames that %s are dropped, and the host retries those I/Os after a timeout, so some take seconds.%s", end, faultLine(it)),
				"Check the uplink's SFP and cable at both ends: the FI page names the port; on the MDS, show interface for its port and its Rx power.",
				"Replace or reseat the SFP or cable. If the port is in a port-channel, shutting that one member moves its traffic to the others.")
		}
	}
	for _, label := range []string{"Blade link errors", "Chassis links to this FI", "Errors on the chassis' FI server ports"} {
		if it, c := find("fi", label, "bad"); it != nil {
			set("fi", "fi-server-link", fmt.Sprintf("The blade side of %s loses frames: %s", it.Name, c.Note),
				"Between the host's VIC adapter and the fabric interconnect (the blade's backplane lane, its IOM and the IOM's cables to the FI server ports) UCS counts errors or a link down on this VM's path. The MDS never sees this segment, so the switch ports look clean; the HBA on this side is slow while the other one is fine.",
				"In UCS Manager open the chassis' IOM on this side (Equipment > Chassis > IO Modules): host port and fabric port errors, and the FI server ports (Equipment > Fabric Interconnects > Ethernet ports, server role).",
				"A host port or VIC with errors: reseat the blade, or move the vHBA to the other VIC port; an IOM fabric port or FI server port: check that cable and its optic.",
				"Until fixed, mark the host's paths on this HBA standby if the other fabric has room.")
		}
	}
	if it, c := find("fi", "Open UCS faults", "bad"); it != nil {
		sev := "major"
		if strings.Contains(c.Note, "(critical)") {
			sev = "critical"
		}
		full := c.Note
		if fd != nil && fd.faults[it.Name] != "" {
			full = fd.faults[it.Name]
		}
		set("fi", "fi-fault", fmt.Sprintf("UCS reports a %s fault on an uplink of %s", sev, it.Name),
			fmt.Sprintf("%s. Its counters look clean, but a degraded port loses or slows frames in bursts. The array answers normally.", full),
			"Open the fault in UCS Manager (Admin > Faults) and follow its recommended action.",
			"Check the port's SFP and cable, and on the MDS the port it lands on (show interface, show port-channel summary).")
	}
}

// bladeChecks are the FI step's checks of the blade side of the vHBAs on
// FI h: errors on the VIC and IOM host port, the chassis' links to the FI
// (up, errors, load). Nothing when no vHBA's server is known.
func (fd *fiDiag) bladeChecks(h FIHealth) []Check {
	var bs []*BladeLink
	for _, b := range fd.blades {
		if b.Domain == h.Domain && b.Side == h.Side {
			bs = append(bs, b)
		}
	}
	if len(bs) == 0 {
		return nil
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].Server+bs[i].WWPN < bs[j].Server+bs[j].WWPN })
	var errs, linkErr, util *float64
	worst, worstLink := "", ""
	var worstV float64 = -1
	links, up := 0, 0
	seenChassis := map[string]bool{}
	for _, b := range bs {
		if e := b.bladeErrors(); e != nil {
			if errs == nil {
				errs = new(float64)
			}
			*errs += *e
			if *e > worstV {
				worstV = *e
				var parts []string
				if b.HostPortErrors != nil && *b.HostPortErrors > 0 {
					parts = append(parts, fmt.Sprintf("IOM %s host port %s: %s", b.IOM, b.HostPort, num(b.HostPortErrors)))
				}
				if v := sumPtr(b.VHBAErrors, b.VHBADropped); v != nil && *v > 0 {
					parts = append(parts, "VIC vHBA …"+tail(b.WWPN, 5)+": "+num(v))
				}
				worst = b.Server
				if len(parts) > 0 {
					worst += " (" + strings.Join(parts, "; ") + ")"
				}
			}
		}
		key := b.Chassis + "/" + b.IOM
		if seenChassis[key] {
			continue
		}
		seenChassis[key] = true
		links, up = links+b.Links, up+b.LinksUp
		if b.LinkErrors != nil {
			if linkErr == nil {
				linkErr = new(float64)
			}
			*linkErr += *b.LinkErrors
			if *b.LinkErrors > 0 {
				worstLink = b.Chassis
			}
		}
		if b.LinkUtil != nil && (util == nil || *b.LinkUtil > *util) {
			x := *b.LinkUtil
			util = &x
		}
	}
	noStats := "UCS Central keeps no counters for the blade side; a UCS Manager source per domain gives them"
	be := limitCheck("Blade link errors, last hour (VIC and IOM host port)", "count", errs, nil, fiErrWarn, fiErrBad)
	switch {
	case be.State == "nodata":
		be.Note = noStats
	case be.State == "bad" || be.State == "warn":
		be.Note = worst
	}
	down := float64(links - up)
	lc := Check{Label: "Chassis links to this FI down (IOM to FI server port)", Unit: "count", State: "nodata", Note: "UCS reports no server ports for this chassis"}
	if links > 0 {
		lc = limitCheck("Chassis links to this FI down (IOM to FI server port)", "count", &down, nil, 1, float64(links))
		if down > 0 {
			lc.Note = fmt.Sprintf("%d of %d links of %s down", int(down), links, strings.Join(chassisNames(seenChassis), ", "))
		}
	}
	se := limitCheck("Errors on the chassis' FI server ports, last hour", "count", linkErr, nil, fiErrWarn, fiErrBad)
	if se.State == "nodata" {
		se.Note = noStats
	} else if worstLink != "" && (se.State == "bad" || se.State == "warn") {
		se.Note = "the links of " + worstLink + ": IOM fabric ports or FI server ports, a cable or optic between them"
	}
	pct := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		x := *v * 100
		return &x
	}
	su := limitCheck("Utilisation of the chassis' FI server ports", "%", pct(util), nil, lim().PortWarn, lim().PortBad)
	if su.State == "nodata" {
		su.Note = noStats
	}
	return []Check{be, lc, se, su}
}

// chassisNames lists "chassis-1 IOM 1" of chassis/iom keys.
func chassisNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		c, iom, _ := strings.Cut(k, "/")
		if iom != "" {
			c += " IOM " + iom
		}
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

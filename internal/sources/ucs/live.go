package ucs

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// PortStats is the counters of one FI FC uplink port ("1/25") or SAN
// port-channel ("pc-10"), cumulative as UCS keeps them (fcStats, fcErrStats).
type PortStats struct {
	Domain, FI, Port string
	At               time.Time // timeCollected when sane, else read time
	Values           map[string]float64
}

// Fault is one open UCS fault on an FI FC port or SAN port-channel.
type Fault struct {
	Domain, FI, Port string
	Code, Severity   string
	Descr            string
	Created          time.Time
}

// Live is what the 5-minute cycle reads: port counters (when the source
// keeps them) and open faults.
type Live struct {
	Stats []PortStats
	// StatsAvailable: fcStats answered with at least one FI port. UCS
	// Central 2.0 and later removed statistics, so this is usually false
	// there; UCS Manager has them.
	StatsAvailable bool
	Faults         []Fault
	FaultsRead     bool
	At             time.Time
}

// statFields maps UCS counter attributes to the metric name part.
var statFields = map[string][][2]string{
	"fcStats": {{"bytesRx", "rx_bytes"}, {"bytesTx", "tx_bytes"}, {"packetsRx", "rx_frames"}, {"packetsTx", "tx_frames"}},
	"fcErrStats": {{"crcRx", "crc_errors"}, {"discardRx", "rx_discards"}, {"discardTx", "tx_discards"}, {"linkFailures", "link_failures"},
		{"signalLosses", "signal_losses"}, {"syncLosses", "sync_losses"}, {"rx", "rx_errors"}, {"tx", "tx_errors"}},
}

// portOf names the FI and port of a stats or fault dn: the dn minus its
// last part ("/stats", "/err-stats", "/fault-F0277") is an fcPIo or a
// SAN port-channel.
func portOf(dn string) (fi, port string, ok bool) {
	i := strings.LastIndex(dn, "/")
	if i < 0 {
		return "", "", false
	}
	parent := dn[:i]
	if pm := fcPortDn.FindStringSubmatch(parent); pm != nil {
		port = pm[2] + "/" + pm[4]
		if pm[3] != "" {
			port = pm[2] + "/" + pm[3] + "/" + pm[4]
		}
		return strings.ToUpper(pm[1]), port, true
	}
	if pm := sanPcDn.FindStringSubmatch(parent); pm != nil {
		return strings.ToUpper(pm[1]), "pc-" + pm[2], true
	}
	return "", "", false
}

// ucsTime reads a UCS time ("2026-12-08T21:55:00.000", no zone). UCS
// writes the FI's local time without a zone, so a time more than 25
// minutes from now is not trusted and now is used (zones differ by 30 min
// or more; a 15-minute stats reporting interval plus drift stays inside). Some versions add a zone
// ("...000Z", "...000+02:00"); that is read as written. now zero (fault
// created times): any parsed time is kept.
func ucsTime(v string, now time.Time) time.Time {
	v = strings.TrimSpace(v)
	for _, f := range []string{"2006-01-02T15:04:05.000", "2006-01-02T15:04:05", time.RFC3339Nano, "2006-01-02T15:04:05.000Z0700", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(f, v); err == nil {
			if now.IsZero() {
				return t
			}
			if d := now.Sub(t); d < 25*time.Minute && d > -25*time.Minute {
				return t
			}
			break
		}
	}
	return now
}

// faultFilter keeps only faults on FI FC ports and SAN port-channels.
var faultFilter = &filter{op: "wcard", class: "faultInst", prop: "dn", value: "(switch-fc|fabric/san)/"}

var faultParent = regexp.MustCompile(`/fault-[^/]+$`)

// readLive reads port counters (when wantStats) and open faults. dom gives
// the domain name of a dn. Each part is best effort: a class the source
// refuses is left out, never an error for the whole cycle.
func readLive(ctx context.Context, s *Session, dom func(dn string) string, wantStats bool, now time.Time) Live {
	lv := Live{At: now}
	if wantStats {
		byPort := map[[3]string]*PortStats{}
		var order [][3]string
		for _, class := range []string{"fcStats", "fcErrStats"} {
			rows, err := s.Resolve(ctx, class)
			if err != nil {
				continue
			}
			for _, m := range rows {
				fi, port, ok := portOf(m.get("dn"))
				d := dom(m.get("dn"))
				if !ok || d == "" {
					continue
				}
				k := [3]string{d, fi, port}
				ps := byPort[k]
				if ps == nil {
					ps = &PortStats{Domain: d, FI: fi, Port: port, At: ucsTime(m.get("timeCollected"), now), Values: map[string]float64{}}
					byPort[k] = ps
					order = append(order, k)
				}
				for _, f := range statFields[class] {
					if v, err := strconv.ParseFloat(m.get(f[0]), 64); err == nil && v >= 0 {
						ps.Values[f[1]] = v
					}
				}
				if class == "fcStats" {
					lv.StatsAvailable = true
				}
			}
		}
		for _, k := range order {
			lv.Stats = append(lv.Stats, *byPort[k])
		}
	}
	faults, err := s.ResolveFilter(ctx, "faultInst", faultFilter)
	if err == nil {
		lv.FaultsRead = true
		for _, m := range faults {
			sev := strings.ToLower(m.get("severity"))
			if sev == "cleared" || sev == "info" || sev == "" {
				continue
			}
			dn := faultParent.ReplaceAllString(m.get("dn"), "/x")
			fi, port, ok := portOf(dn)
			d := dom(m.get("dn"))
			if !ok || d == "" {
				continue
			}
			lv.Faults = append(lv.Faults, Fault{Domain: d, FI: fi, Port: port, Code: m.get("code"), Severity: sev,
				Descr: m.get("descr"), Created: ucsTime(m.get("created"), time.Time{})})
		}
	}
	return lv
}

// liveSamples turns a live read into samples. Counters carry the time UCS
// collected them; faults and availability now (re-emitted every cycle).
func liveSamples(src string, lv Live, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, ps := range lv.Stats {
		l := []metrics.Label{metrics.L("instance", ps.Domain), metrics.L("source", src), metrics.L("fi", ps.FI), metrics.L("port", ps.Port)}
		for _, fs := range [][][2]string{statFields["fcStats"], statFields["fcErrStats"]} {
			for _, f := range fs {
				if v, ok := ps.Values[f[1]]; ok {
					out = append(out, metrics.NewSample("sanset_ucs_fc_port_"+f[1]+"_total", v, ps.At, l...))
				}
			}
		}
	}
	avail := 0.0
	if lv.StatsAvailable {
		avail = 1
	}
	out = append(out, metrics.NewSample("sanset_ucs_stats_available", avail, now, metrics.L("instance", src), metrics.L("source", src)))
	if lv.FaultsRead {
		for _, f := range lv.Faults {
			d := f.Descr
			if len(d) > 160 {
				d = d[:160]
			}
			out = append(out, metrics.NewSample("sanset_ucs_fault", 1, now, metrics.L("instance", f.Domain), metrics.L("source", src), metrics.L("fi", f.FI),
				metrics.L("port", f.Port), metrics.L("code", f.Code), metrics.L("severity", f.Severity), metrics.L("descr", d)))
		}
	}
	return out
}

// inventorySamples: per FI uplink and SAN port-channel, state and speed;
// per FI, how many vHBAs are pinned to each uplink or port-channel (when
// the source reports circuits). Re-emitted every cycle.
func inventorySamples(src string, invs []*Inventory, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	up := func(state string) float64 {
		if strings.EqualFold(state, "up") || strings.EqualFold(state, "link-up") {
			return 1
		}
		return 0
	}
	for _, inv := range invs {
		for _, u := range inv.Uplinks {
			l := []metrics.Label{metrics.L("instance", inv.Domain), metrics.L("source", src), metrics.L("fi", u.FI), metrics.L("port", u.Port), metrics.L("pc", u.PortChannel)}
			out = append(out, metrics.NewSample("sanset_ucs_fc_uplink_up", up(u.State), now, l...))
			if u.Speed > 0 {
				out = append(out, metrics.NewSample("sanset_ucs_fc_uplink_speed_gbps", float64(u.Speed), now, l...))
			}
		}
		for _, pc := range inv.PortChannels {
			l := []metrics.Label{metrics.L("instance", inv.Domain), metrics.L("source", src), metrics.L("fi", pc.FI), metrics.L("pc", pc.ID)}
			out = append(out, metrics.NewSample("sanset_ucs_san_pc_up", up(pc.State), now, l...))
			if pc.Speed > 0 {
				out = append(out, metrics.NewSample("sanset_ucs_san_pc_speed_gbps", float64(pc.Speed), now, l...))
			}
		}
		if inv.Circuits {
			pins := map[[2]string]int{}
			for _, v := range inv.VHBAs {
				pins[[2]string{v.FI, v.Pinned}]++
			}
			for k, n := range pins {
				out = append(out, metrics.NewSample("sanset_ucs_vhbas_pinned", float64(n), now,
					metrics.L("instance", inv.Domain), metrics.L("source", src), metrics.L("fi", k[0]), metrics.L("pinned", k[1])))
			}
		}
	}
	return out
}

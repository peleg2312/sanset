package api

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// The ESXi log step names paths the way ESXi does (vmhba2:C0:T1:L5) and
// status codes as hex (H:0x0 D:0x28 P:0x0). Here each path's HBA is mapped to
// the array ports it reaches and the zone that allows it (esx_its from a
// vCenter source, zoning), and each status is said in words.
//
// The target number T is ESXi's own per-HBA numbering. A vCenter source
// reads it with each path (the path's vmhbaN:C:T:L, no extra call) and keeps
// it on each HBA-to-array-port pair (esx_its.target), so "vmhba2 T1" names
// exactly one array port and its zone. Without it (kuparashit only, or an
// older snapshot) an HBA with paths to several array ports lists them all
// ("T1 = one of FA-1D:4, FA-2D:4").

var reHBAOfPath = regexp.MustCompile(`\b(vmhba\d+):C\d+:T(\d+):L\d+\b`)

// scsiStatusText decodes "H:0x0 D:0x28 P:0x0 sense 0x6 0x29 0x0".
func scsiStatusText(code string) string {
	host := map[string]string{"0x1": "no connect", "0x2": "bus busy", "0x3": "time out", "0x5": "abort (the command timed out and ESXi aborted it)",
		"0x7": "internal error", "0x8": "reset (bus or target reset)", "0xb": "soft error, retry", "0xc": "requeue"}
	dev := map[string]string{"0x2": "check condition", "0x8": "busy", "0x18": "reservation conflict", "0x28": "QUEUE FULL (task set full: the array port's queue is full)"}
	plug := map[string]string{"0x1": "NMP path failover", "0x5": "NMP no device", "0x7": "NMP error"}
	sense := map[string]string{"0x1": "recovered error", "0x2": "not ready", "0x3": "medium error", "0x4": "hardware error", "0x5": "illegal request",
		"0x6": "unit attention", "0x7": "data protect", "0xb": "aborted command"}
	var out []string
	f := strings.Fields(code)
	for i := 0; i < len(f); i++ {
		k, v, ok := strings.Cut(f[i], ":")
		if ok {
			m := map[string]map[string]string{"H": host, "D": dev, "P": plug}[k]
			if t := m[strings.ToLower(v)]; t != "" {
				out = append(out, f[i]+" "+t)
			}
			continue
		}
		if f[i] == "sense" && i+1 < len(f) {
			if t := sense[strings.ToLower(f[i+1])]; t != "" {
				out = append(out, "sense key "+f[i+1]+" "+t)
			}
			i += 3
		}
	}
	return strings.Join(out, "; ")
}

// hbaTarget is one array port an HBA has paths to, and the zone allowing
// it. T is ESXi's target number of the port on that HBA, -1 when unknown.
type hbaTarget struct {
	Port, Zone string
	T          int
}

// hbaTargets reads, for one host, each HBA's array ports (esx_its) named by
// their port (PowerMax FA port or NetApp LIF) and the zone holding both.
func hbaTargets(ctx context.Context, t *topology.Snapshot, vc, host string) map[string][]hbaTarget {
	if t == nil || !t.HasTable(ctx, "esx_its") {
		return nil
	}
	tcol := "-1" // a snapshot from before esx_its.target
	if t.HasColumn(ctx, "esx_its", "target") {
		tcol = "COALESCE(e.target, -1)"
	}
	rows, err := t.Rows(ctx, `SELECT e.hba AS hba, e.target_wwpn AS tw, `+tcol+` AS tn,
  COALESCE((SELECT p.array || ' ' || p.port FROM pmax_ports p WHERE p.wwpn = lower(e.target_wwpn) LIMIT 1),
           (SELECT l.cluster || ' ' || l.name FROM ontap_lifs l WHERE l.wwpn = lower(e.target_wwpn) LIMIT 1), '') AS port,
  COALESCE((SELECT z.name FROM zone_members a JOIN zone_members b ON b.zone_id = a.zone_id JOIN zones z ON z.id = a.zone_id
            WHERE a.wwpn = lower(e.hba_wwpn) AND b.wwpn = lower(e.target_wwpn) LIMIT 1), '') AS zone
 FROM esx_its e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ? ORDER BY e.hba, e.idx`, vc, host)
	if err != nil {
		return nil
	}
	out := map[string][]hbaTarget{}
	for _, r := range rows {
		port := rowStr(r, "port")
		if port == "" {
			port = "…" + tail(rowStr(r, "tw"), 5)
		} else if i := strings.IndexByte(port, ' '); i > 0 {
			port = port[i+1:] // the array is named by the LUN already
		}
		tn := -1
		if v, ok := r["tn"]; ok {
			tn = int(anyInt(v))
		}
		out[rowStr(r, "hba")] = append(out[rowStr(r, "hba")], hbaTarget{port, rowStr(r, "zone"), tn})
	}
	return out
}

// logPathText says where each path of a log item goes: "vmhba2:C0:T1 =
// FA-1D:4 (zone z_esx01_hba0)" or "= one of FA-1D:4, FA-2D:4".
func logPathText(paths []string, by map[string][]hbaTarget) string {
	seen := map[string]bool{}
	var parts []string
	for _, p := range paths {
		m := reHBAOfPath.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		key := m[1] + ":T" + m[2]
		if seen[key] {
			continue
		}
		seen[key] = true
		ts := by[m[1]]
		if len(ts) == 0 {
			continue
		}
		if tn, err := strconv.Atoi(m[2]); err == nil {
			var exact []hbaTarget
			for _, x := range ts {
				if x.T == tn {
					exact = append(exact, x)
				}
			}
			if len(exact) > 0 { // the vCenter source read T: exactly this port
				ts = exact
			}
		}
		var ports, zones []string
		for _, x := range ts {
			ports = append(ports, x.Port)
			if x.Zone != "" {
				zones = append(zones, x.Zone)
			}
		}
		ports, zones = uniq(ports), uniq(zones)
		sort.Strings(ports)
		sort.Strings(zones)
		s := m[1] + " T" + m[2] + " = "
		if len(ports) == 1 {
			s += ports[0]
		} else {
			s += "one of " + strings.Join(ports, ", ")
		}
		if len(zones) > 0 {
			s += fmt.Sprintf(" (zone %s)", strings.Join(zones, ", "))
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// logPathChecks adds to the log step the array port and zone behind each
// path, and the failed commands' status in words.
func logPathChecks(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, h *DiagHop) {
	if h == nil {
		return
	}
	by := hbaTargets(ctx, t, d.VC, d.Host)
	for i := range h.Items {
		it := &h.Items[i]
		if txt := logPathText(reHBAOfPath.FindAllString(it.Sub, -1), by); txt != "" {
			it.Sub += "; " + txt
		}
		if c := findCheck(it, "Other failed commands"); c != nil && strings.HasPrefix(c.Note, "last: ") {
			if w := scsiStatusText(strings.TrimPrefix(c.Note, "last: ")); w != "" {
				c.Note += " (" + w + ")"
			}
		}
		if c := findCheck(it, "QUEUE FULL"); c != nil && c.Now != nil && *c.Now > 0 && c.Note == "" {
			c.Note = "D:0x28 task set full or D:0x8 busy: the array port's queue is full"
		}
	}
}

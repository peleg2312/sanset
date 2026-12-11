package topology

// NVMe-oF paths (docs/nvme-paths.md). An ESXi host reaches an NVMe
// namespace through controllers of the array's subsystem: NVMe/FC over the
// same HBA port as SCSI (so through the FI and the MDS, zoned like FC), or
// NVMe/TCP over the IP network (no HBA, FI or switch port). The export
// (kuparashit nvme records, or a direct vCenter source) names each
// controller: adapter, transport, subsystem NQN, address, and per namespace
// the device id ESXi lists and the ANA state of the path.
//
// Build: nvme_ctrls and nvme_paths hold that per host; nvmeLanes makes the
// VM lanes say the same (TCP-only namespaces get one lane with no HBA, so
// fabric, switch and FI failures do not cut them; FC namespaces keep only
// the HBAs that have a controller). Read: addNVMe puts the controllers on
// each path row (PathRow.NVMe), the ANA state on the FC targets, and the
// transport. NVMeSubsystems and NVMePaths list them for the NVMe page,
// the host and LUN pages, search and the nvme_paths tool.

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// nvmeSchema is added to the schema (no version bump: readers check hasTable).
const nvmeSchema = `
-- NVMe-oF controllers per host (docs/nvme-paths.md): transport fc, tcp, rdma or ''; address: TCP/RDMA ip:port,
-- FC the array port WWPN; host_wwpn: FC, the adapter's WWPN.
CREATE TABLE nvme_ctrls (host_id INTEGER NOT NULL, idx INTEGER NOT NULL, adapter TEXT NOT NULL, transport TEXT NOT NULL,
  subnqn TEXT NOT NULL, name TEXT NOT NULL, number INTEGER, address TEXT NOT NULL, host_wwpn TEXT NOT NULL,
  PRIMARY KEY (host_id, idx)) WITHOUT ROWID;
CREATE INDEX nvme_ctrls_nqn ON nvme_ctrls(subnqn);
-- Each namespace a controller serves: the device (lun_id), its namespace id and the ANA state of that path.
CREATE TABLE nvme_paths (host_id INTEGER NOT NULL, lun_id INTEGER NOT NULL, idx INTEGER NOT NULL, nsid INTEGER, ana TEXT NOT NULL,
  PRIMARY KEY (host_id, lun_id, idx)) WITHOUT ROWID;
CREATE INDEX nvme_paths_lun ON nvme_paths(lun_id);
`

// NVMePath is one NVMe controller path of a device on a host.
type NVMePath struct {
	Adapter   string // vmhba65
	Transport string // fc, tcp, rdma or ""
	SubNQN    string
	// Controller is ESXi's controller name; Number its number (-1 not given).
	Controller string `json:",omitempty"`
	Number     int
	// Address: TCP/RDMA ip:port; FC the array port WWPN.
	Address  string `json:",omitempty"`
	HostWWPN string `json:",omitempty"`
	NSID     int    // -1 not given
	ANA      string // optimized, non-optimized, inaccessible, persistent-loss, change or "" (not given)
	// Subsystem: what the NQN names on the array side (ONTAP subsystem name, PowerMax serial, PowerFlex system id).
	Subsystem string `json:",omitempty"`
	Vendor    string `json:",omitempty"` // netapp, powermax, powerflex, vast or ""
}

// buildNVMe stores each host's controllers and namespace paths. A
// namespace whose device is not in the topology (no lun id) is skipped.
func buildNVMe(w *writer, st *Stats, exports []*kuparashit.Export, hostID map[kuparashit.Ref]int64, lunID map[string]int64) {
	for _, e := range exports {
		for _, name := range sortedKeys(e.ESX) {
			h := e.ESX[name]
			if len(h.NVMe) == 0 {
				continue
			}
			id, ok := hostID[kuparashit.Ref{VC: e.VC, Name: name}]
			if !ok {
				continue
			}
			for i, c := range h.NVMe {
				w.exec("INSERT INTO nvme_ctrls(host_id,idx,adapter,transport,subnqn,name,number,address,host_wwpn) VALUES(?,?,?,?,?,?,?,?,?)",
					id, i, c.Adapter, c.Transport, c.SubNQN, c.Name, nonNeg(c.Number), c.Address, c.HostWWPN)
				st.NVMeCtrls++
				for _, n := range c.Namespaces {
					l, ok := lunID[n.Device]
					if !ok {
						continue
					}
					w.exec("INSERT OR IGNORE INTO nvme_paths(host_id,lun_id,idx,nsid,ana) VALUES(?,?,?,?,?)", id, l, i, nonNeg(n.NSID), n.ANA)
					st.NVMePaths++
				}
			}
		}
	}
}

// nvmeLanes makes the VM lanes of NVMe namespaces follow the host's
// controllers. Runs after ethernetLanes and vastLanes (it has the last word:
// ESXi's own controllers beat what masking or igroups suggest).
//
//   - A namespace the host reaches through TCP or RDMA controllers only:
//     one lane per VM with no HBA (wwpn ”), also on a host with no HBA.
//   - A namespace with an NVMe/FC controller: lanes only on the HBAs whose
//     WWPN a controller names (all HBAs when no controller names one).
func nvmeLanes(w *writer, st *Stats) {
	if st.NVMePaths == 0 { // no NVMe host: nothing to change (keeps the build as fast as before)
		return
	}
	for _, q := range []string{
		`CREATE TEMP TABLE nv_pair (host_id INTEGER NOT NULL, lun_id INTEGER NOT NULL, fc INTEGER NOT NULL, PRIMARY KEY (host_id, lun_id)) WITHOUT ROWID`,
		`INSERT INTO nv_pair SELECT p.host_id, p.lun_id, max(c.transport = 'fc') FROM nvme_paths p JOIN nvme_ctrls c ON c.host_id = p.host_id AND c.idx = p.idx GROUP BY 1, 2`,
		`CREATE TEMP TABLE nv_fc (host_id INTEGER NOT NULL, lun_id INTEGER NOT NULL, wwpn TEXT NOT NULL, PRIMARY KEY (host_id, lun_id, wwpn)) WITHOUT ROWID`,
		`INSERT OR IGNORE INTO nv_fc SELECT p.host_id, p.lun_id, c.host_wwpn FROM nvme_paths p JOIN nvme_ctrls c ON c.host_id = p.host_id AND c.idx = p.idx
WHERE c.transport = 'fc' AND c.host_wwpn != '' AND EXISTS (SELECT 1 FROM hbas b WHERE b.host_id = p.host_id AND b.wwpn = c.host_wwpn)`,
		// TCP/RDMA only.
		`DELETE FROM vm_paths WHERE lun_id IN (SELECT lun_id FROM nv_pair) AND EXISTS (SELECT 1 FROM nv_pair n WHERE n.fc = 0 AND n.host_id = vm_paths.host_id AND n.lun_id = vm_paths.lun_id)`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT v.id, l.id, 'datastore', v.host_id, '', 1
FROM vm_datastores vd JOIN vms v ON v.id = vd.vm_id JOIN ds_devices dd ON dd.ds_id = vd.ds_id JOIN luns l ON l.naa = dd.naa
JOIN nv_pair n ON n.host_id = v.host_id AND n.lun_id = l.id AND n.fc = 0`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT v.id, r.lun_id, 'rdm', v.host_id, '', 1 FROM vm_rdms r JOIN vms v ON v.id = r.vm_id
JOIN nv_pair n ON n.host_id = v.host_id AND n.lun_id = r.lun_id AND n.fc = 0`,
		// NVMe/FC: lanes back on the controllers' HBAs where an earlier step folded them to '' (igroups, masking) ...
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT p.vm_id, p.lun_id, p.via, p.host_id, f.wwpn, 1 FROM vm_paths p JOIN nv_fc f ON f.host_id = p.host_id AND f.lun_id = p.lun_id WHERE p.wwpn = ''`,
		`DELETE FROM vm_paths WHERE lun_id IN (SELECT lun_id FROM nv_fc) AND wwpn = '' AND EXISTS (SELECT 1 FROM nv_fc f WHERE f.host_id = vm_paths.host_id AND f.lun_id = vm_paths.lun_id)`,
		// ... and none on an HBA no controller names.
		`DELETE FROM vm_paths WHERE lun_id IN (SELECT lun_id FROM nv_fc) AND wwpn != '' AND EXISTS (SELECT 1 FROM nv_fc f WHERE f.host_id = vm_paths.host_id AND f.lun_id = vm_paths.lun_id)
  AND NOT EXISTS (SELECT 1 FROM nv_fc f WHERE f.host_id = vm_paths.host_id AND f.lun_id = vm_paths.lun_id AND f.wwpn = vm_paths.wwpn)`,
		`UPDATE vm_paths SET host_sees_lun = 1 WHERE lun_id IN (SELECT lun_id FROM nv_pair) AND host_sees_lun = 0 AND EXISTS (SELECT 1 FROM nv_pair n WHERE n.host_id = vm_paths.host_id AND n.lun_id = vm_paths.lun_id)`,
		`DELETE FROM issues WHERE kind = 'path_host_blind' AND EXISTS (SELECT 1 FROM nv_pair n JOIN luns l ON l.id = n.lun_id JOIN hosts h ON h.id = n.host_id
  WHERE instr(issues.detail, 'host ' || h.name || ' does not see ' || l.naa || ' (') = 1)`,
		`DROP TABLE nv_fc`,
		`DROP TABLE nv_pair`,
	} {
		w.exec(q)
	}
	if w.err == nil {
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM vm_paths").Scan(&st.Paths)
	}
	if w.err == nil {
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM issues").Scan(&w.issues)
	}
}

// nvmeSearch adds one search row per subsystem NQN (it opens the NVMe page
// on that subsystem) and the NQNs to the LUN list text of their namespaces,
// so the LUN list filter finds a subsystem's namespaces. Runs after addLUNText.
func nvmeSearch(w *writer) {
	for _, r := range w.read(`SELECT c.subnqn, count(DISTINCT c.host_id), count(DISTINCT p.lun_id), group_concat(DISTINCT c.transport)
FROM nvme_ctrls c LEFT JOIN nvme_paths p ON p.host_id = c.host_id AND p.idx = c.idx WHERE c.subnqn != '' GROUP BY c.subnqn ORDER BY c.subnqn`, 4) {
		vendor, id := NQNTarget(r[0])
		place := strings.TrimSpace(vendorName(vendor) + " " + id)
		w.searchAt("nqn", "/nvme?nqn="+url.QueryEscape(r[0]), r[0], strings.ReplaceAll(r[3], ",", " ")+" "+id,
			fmt.Sprintf("%s · %s hosts · %s namespaces", firstOf(place, "NVMe subsystem"), r[1], r[2]))
	}
	w.exec(`UPDATE luns SET q = q || ' ' || lower((SELECT group_concat(DISTINCT c.subnqn) FROM nvme_paths p JOIN nvme_ctrls c ON c.host_id = p.host_id AND c.idx = p.idx WHERE p.lun_id = luns.id))
WHERE id IN (SELECT lun_id FROM nvme_paths)`)
}

func vendorName(v string) string {
	switch v {
	case "netapp":
		return "NetApp"
	case "powermax":
		return "PowerMax"
	case "powerflex":
		return "PowerFlex"
	case "vast":
		return "VAST"
	}
	return ""
}

var (
	nqnSerial  = regexp.MustCompile(`(\d{12})$`)
	nqnHex16   = regexp.MustCompile(`([0-9a-f]{16})$`)
	nqnSubsys  = regexp.MustCompile(`:subsystem\.(.+)$`)
	nqnDellVol = regexp.MustCompile(`(?i)powermax|symmetrix|vmax`)
)

// NQNTarget reads what a subsystem NQN says of the array: NetApp ONTAP
// (nqn.1992-08.com.netapp:sn.<id>:subsystem.<name>: the subsystem name),
// PowerMax (nqn.1988-11.com.dell:powermax:00:<serial>, the 12-digit serial
// at the end; assumed form), PowerFlex (…dell:powerflex…<system id>, 16 hex)
// or VAST (com.vastdata). "", "" when not known.
func NQNTarget(nqn string) (vendor, id string) {
	l := strings.ToLower(strings.TrimSpace(nqn))
	switch {
	case strings.Contains(l, "com.netapp"):
		if m := nqnSubsys.FindStringSubmatch(nqn); m != nil {
			return "netapp", m[1]
		}
		return "netapp", ""
	case strings.Contains(l, "com.dell") && nqnDellVol.MatchString(l), strings.Contains(l, "com.emc"):
		if m := nqnSerial.FindStringSubmatch(l); m != nil {
			return "powermax", m[1]
		}
		return "powermax", ""
	case strings.Contains(l, "powerflex"), strings.Contains(l, "scaleio"):
		if m := nqnHex16.FindStringSubmatch(l); m != nil {
			return "powerflex", m[1]
		}
		return "powerflex", ""
	case strings.Contains(l, "vastdata"):
		return "vast", ""
	}
	return "", ""
}

// pmaxNVMeIndex finds the ESXi eui.* device of a PowerMax device on NVMe
// when Unisphere gives no NGUID. The NGUID's layout is not published; one
// sample (Dell KB 000213232) reads "0302" + the ASCII of "S" and the device
// id + "0000976" + the array serial's digits. So: an eui.* device holding
// the ASCII hex of the device id and ending in the array serial's last 4
// digits, and only when exactly one does (a guess, said so in the
// nvme_powermax issue with its own form).
type pmaxNVMeIndex map[string][]string // hex of a 5-char device id -> eui devices

func newPmaxNVMeIndex(lunID map[string]int64) pmaxNVMeIndex {
	ix := pmaxNVMeIndex{}
	for naa := range lunID {
		h, ok := strings.CutPrefix(naa, "eui.")
		if !ok {
			h, ok = strings.CutPrefix(naa, "naa.") // bare hex: not an NAA 6 (PowerMax and NetApp SCSI ids start with 6)
			ok = ok && !strings.HasPrefix(h, "6")
		}
		if !ok || len(h) != 32 || !strings.Contains(h, "0097") {
			continue
		}
		for i := 0; i+10 <= len(h); i += 2 {
			b, err := hex.DecodeString(h[i : i+10])
			if err != nil || !devIDLike(b) {
				continue
			}
			k := h[i : i+10]
			ix[k] = append(ix[k], naa)
		}
	}
	for k := range ix {
		sort.Strings(ix[k])
	}
	return ix
}

func devIDLike(b []byte) bool {
	for _, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// find is the one eui device of device dev on array serial, or "".
func (ix pmaxNVMeIndex) find(serial, dev string) string {
	dev = strings.ToUpper(strings.TrimPrefix(strings.TrimPrefix(dev, "0x"), "0X"))
	if len(dev) < 5 { // some Unisphere answers drop the leading zeros ("11B" for 0011B)
		dev = strings.Repeat("0", 5-len(dev)) + dev
	}
	if len(dev) != 5 || len(serial) < 4 {
		return ""
	}
	tail := serial[len(serial)-4:]
	got := ""
	for _, naa := range ix[hex.EncodeToString([]byte(strings.ToUpper(dev)))] {
		if strings.HasSuffix(naa, tail) {
			if got != "" && got != naa {
				return ""
			}
			got = naa
		}
	}
	return got
}

// pmaxNVMeLUN is the lun of a PowerMax device that NVMe hosts see, and how
// it was found: by the NGUID Unisphere gives (eui.<nguid>), else by the
// device id and serial inside an eui.* id (guess).
func pmaxNVMeLUN(v unisphere.Volume, array string, lunID map[string]int64, ix pmaxNVMeIndex) (int64, string) {
	if v.NGUID != "" {
		if l, ok := lunID["eui."+v.NGUID]; ok {
			return l, "nguid"
		}
		if l, ok := lunID["naa."+v.NGUID]; ok && v.NGUID[0] != '6' { // listed as bare hex (NormNAA writes naa.<hex>)
			return l, "nguid"
		}
	}
	if ix != nil {
		if naa := ix.find(array, v.ID); naa != "" {
			return lunID[naa], "device id and serial"
		}
	}
	return 0, ""
}

// addNVMe puts the NVMe controller paths on rows whose host reaches the
// device over NVMe: rows with no HBA get the TCP/RDMA paths (all when there
// are none), rows with an HBA the FC paths of that HBA (or that name none).
// On FC rows the ANA state marks the zoned target it names (Target.ALUA).
func (s *Snapshot) addNVMe(ctx context.Context, rows []PathRow) error {
	if len(rows) == 0 || !s.hasTable(ctx, "nvme_paths") {
		return nil
	}
	var naas []string
	seen := map[string]bool{}
	for _, r := range rows {
		if !seen[r.NAA] {
			seen[r.NAA] = true
			naas = append(naas, r.NAA)
		}
	}
	type key struct{ vc, host, naa string }
	got := map[key][]NVMePath{}
	err := s.eachIn(ctx, `SELECT c.name, h.name, l.naa, k.adapter, k.transport, k.subnqn, k.name, COALESCE(k.number,-1), k.address, k.host_wwpn,
  COALESCE(p.nsid,-1), p.ana
FROM luns l JOIN nvme_paths p ON p.lun_id = l.id JOIN nvme_ctrls k ON k.host_id = p.host_id AND k.idx = p.idx
JOIN hosts h ON h.id = p.host_id JOIN vcenters c ON c.id = h.vc_id WHERE l.naa IN (%s) ORDER BY h.id, k.idx`, naas, func(rs *sql.Rows) error {
		var k key
		var p NVMePath
		if err := rs.Scan(&k.vc, &k.host, &k.naa, &p.Adapter, &p.Transport, &p.SubNQN, &p.Controller, &p.Number, &p.Address, &p.HostWWPN, &p.NSID, &p.ANA); err != nil {
			return err
		}
		p.Vendor, p.Subsystem = NQNTarget(p.SubNQN)
		got[k] = append(got[k], p)
		return nil
	})
	if err != nil || len(got) == 0 {
		return err
	}
	for i := range rows {
		r := &rows[i]
		ps := got[key{r.VC, r.Host, r.NAA}]
		if len(ps) == 0 {
			continue
		}
		var fc, other []NVMePath
		for _, p := range ps {
			if p.Transport == "fc" {
				fc = append(fc, p)
			} else {
				other = append(other, p)
			}
		}
		if r.WWPN == "" {
			r.NVMe = other
			if len(other) == 0 {
				r.NVMe = fc
			}
			continue
		}
		for _, p := range fc {
			if p.HostWWPN == "" || p.HostWWPN == r.WWPN {
				r.NVMe = append(r.NVMe, p)
			}
		}
	}
	return nil
}

// markANA sets, on an FC row with NVMe paths, each target's ALUA from the
// ANA state of the controller at that array port: the source's word, which
// beats the node-ownership guess of markALUA.
func markANA(r *PathRow) {
	for _, p := range r.NVMe {
		if p.Transport != "fc" || p.Address == "" {
			continue
		}
		for j := range r.Targets {
			if r.Targets[j].WWPN != p.Address {
				continue
			}
			switch p.ANA {
			case kuparashit.ANAOptimized:
				r.Targets[j].ALUA = ALUAOptimized
			case kuparashit.ANANonOptimized:
				r.Targets[j].ALUA = ALUANonOptimized
			case kuparashit.ANAInaccessible, kuparashit.ANALost:
				r.Targets[j].PathState = "dead"
			}
		}
	}
}

// nvmeTransport is the transport of a row with NVMe paths: TCP or RDMA when
// the row has no HBA, FC when it has one. ok false: no NVMe paths.
func nvmeTransport(r *PathRow) (string, string, bool) {
	if len(r.NVMe) == 0 {
		return "", "", false
	}
	if r.WWPN != "" {
		return TransportFC, "", true
	}
	t := "NVMe/TCP"
	if r.NVMe[0].Transport == "rdma" {
		t = "NVMe/RDMA"
	}
	return TransportIP, t + " to subsystem " + r.NVMe[0].SubNQN, true
}

// nvmeHostLanes says, for one device, which hosts reach it over TCP/RDMA
// only (one lane, no HBA) and which HBAs carry it for hosts with NVMe/FC
// controllers that name their WWPN (HostLUNPaths, like nvmeLanes).
func (s *Snapshot) nvmeHostLanes(ctx context.Context, naa string) (tcpOnly map[string]bool, fcWWPNs map[string]map[string]bool, err error) {
	if !s.hasTable(ctx, "nvme_paths") {
		return nil, nil, nil
	}
	tcpOnly, fcWWPNs = map[string]bool{}, map[string]map[string]bool{}
	fcAny := map[string]bool{}
	err = s.each(ctx, `SELECT c.name || '/' || h.name, k.transport, k.host_wwpn FROM luns l JOIN nvme_paths p ON p.lun_id = l.id
JOIN nvme_ctrls k ON k.host_id = p.host_id AND k.idx = p.idx JOIN hosts h ON h.id = p.host_id JOIN vcenters c ON c.id = h.vc_id WHERE l.naa = ?`, func(rs *sql.Rows) error {
		var hk, tr, w string
		if err := rs.Scan(&hk, &tr, &w); err != nil {
			return err
		}
		if tr == "fc" {
			fcAny[hk] = true
			if w != "" {
				if fcWWPNs[hk] == nil {
					fcWWPNs[hk] = map[string]bool{}
				}
				fcWWPNs[hk][w] = true
			}
			return nil
		}
		tcpOnly[hk] = true
		return nil
	}, naa)
	for hk := range fcAny {
		delete(tcpOnly, hk)
	}
	return tcpOnly, fcWWPNs, err
}

// NVMeSubsystem is one subsystem NQN as the hosts see it.
type NVMeSubsystem struct {
	NQN        string
	Vendor     string // from the NQN: netapp, powermax, powerflex, vast or ""
	ID         string // from the NQN: ONTAP subsystem name, PowerMax serial, PowerFlex system id
	Array      string // the array or cluster of its namespaces (topology), "" when not linked
	Transports []string
	Hosts      int
	Namespaces int // devices
	Paths      int // host x controller x namespace
	Optimized  int
	NonOpt     int // non-optimized
	Down       int // inaccessible or persistent loss
	NoState    int // ANA not given
	Unlinked   int // namespaces whose device no array source knows
}

// NVMeSubsystems lists the subsystems hosts are connected to, by NQN.
// q filters by NQN, array or vendor (any part, any case).
func (s *Snapshot) NVMeSubsystems(ctx context.Context, q string) ([]NVMeSubsystem, error) {
	out := []NVMeSubsystem{}
	if !s.hasTable(ctx, "nvme_ctrls") {
		return out, nil
	}
	err := s.each(ctx, `SELECT c.subnqn, group_concat(DISTINCT c.transport), count(DISTINCT c.host_id), count(DISTINCT p.lun_id), count(p.lun_id),
  sum(p.ana = 'optimized'), sum(p.ana = 'non-optimized'), sum(p.ana IN ('inaccessible','persistent-loss')), sum(p.ana = ''),
  COALESCE(max(NULLIF(l.pm_array,'')), max(NULLIF(l.sys,'')), ''),
  count(DISTINCT CASE WHEN l.pm_array = '' AND l.sys = '' THEN l.id END)
FROM nvme_ctrls c LEFT JOIN nvme_paths p ON p.host_id = c.host_id AND p.idx = c.idx LEFT JOIN luns l ON l.id = p.lun_id
GROUP BY c.subnqn ORDER BY c.subnqn`, func(rs *sql.Rows) error {
		var x NVMeSubsystem
		var tr string
		var opt, non, down, none sql.NullInt64
		if err := rs.Scan(&x.NQN, &tr, &x.Hosts, &x.Namespaces, &x.Paths, &opt, &non, &down, &none, &x.Array, &x.Unlinked); err != nil {
			return err
		}
		x.Optimized, x.NonOpt, x.Down, x.NoState = int(opt.Int64), int(non.Int64), int(down.Int64), int(none.Int64)
		for _, t := range strings.Split(tr, ",") {
			if t != "" {
				x.Transports = append(x.Transports, t)
			}
		}
		sort.Strings(x.Transports)
		x.Vendor, x.ID = NQNTarget(x.NQN)
		if ql := strings.ToLower(strings.TrimSpace(q)); ql != "" &&
			!strings.Contains(strings.ToLower(x.NQN+" "+x.Array+" "+x.Vendor+" "+x.ID+" "+strings.Join(x.Transports, " ")), ql) {
			return nil
		}
		out = append(out, x)
		return nil
	})
	return out, err
}

// NVMeFilter picks NVMe path rows.
type NVMeFilter struct {
	NQN, VC, Host, NAA string
	// State: "problem" (not optimized: non-optimized, inaccessible, lost, change), or one ANA state.
	State     string
	Transport string // fc, tcp, rdma
}

// NVMeRow is one host, controller and namespace.
type NVMeRow struct {
	VC, Host, Cluster string
	NAA               string // the device ESXi lists
	Platform, Array   string // from the device: powermax, netapp, powerflex, vast and its array or cluster
	NVMePath
}

// NVMePaths lists host x controller x namespace rows, by vCenter, host,
// device and controller, limit at a time, and the total.
func (s *Snapshot) NVMePaths(ctx context.Context, f NVMeFilter, limit, offset int) ([]NVMeRow, int, error) {
	out := []NVMeRow{}
	if !s.hasTable(ctx, "nvme_paths") {
		return out, 0, nil
	}
	where := []string{"1=1"}
	var args []any
	if f.NQN != "" {
		where, args = append(where, "k.subnqn = ?"), append(args, f.NQN)
	}
	if f.VC != "" {
		where, args = append(where, "c.name = ?"), append(args, f.VC)
	}
	if f.Host != "" {
		where, args = append(where, "h.name = ?"), append(args, f.Host)
	}
	if f.NAA != "" {
		where, args = append(where, "l.naa = ?"), append(args, f.NAA)
	}
	if f.Transport != "" {
		where, args = append(where, "k.transport = ?"), append(args, f.Transport)
	}
	switch f.State {
	case "":
	case "problem":
		where = append(where, "p.ana IN ('non-optimized','inaccessible','persistent-loss','change')")
	default:
		where, args = append(where, "p.ana = ?"), append(args, f.State)
	}
	from := ` FROM nvme_paths p JOIN nvme_ctrls k ON k.host_id = p.host_id AND k.idx = p.idx JOIN hosts h ON h.id = p.host_id
JOIN vcenters c ON c.id = h.vc_id JOIN luns l ON l.id = p.lun_id WHERE ` + strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*)"+from, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT c.name, h.name, COALESCE(h.cluster,''), l.naa, l.pm_array, l.sys,
  EXISTS(SELECT 1 FROM ontap_luns o WHERE o.lun_id = l.id), EXISTS(SELECT 1 FROM pflex_volumes x WHERE x.lun_id = l.id),
  k.adapter, k.transport, k.subnqn, k.name, COALESCE(k.number,-1), k.address, k.host_wwpn, COALESCE(p.nsid,-1), p.ana` + from +
		` ORDER BY c.name, h.name, l.naa, k.idx LIMIT ? OFFSET ?`
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		var r NVMeRow
		var sys string
		var onta, pf bool
		if err := rs.Scan(&r.VC, &r.Host, &r.Cluster, &r.NAA, &r.Array, &sys, &onta, &pf, &r.Adapter, &r.Transport, &r.SubNQN, &r.Controller,
			&r.Number, &r.Address, &r.HostWWPN, &r.NSID, &r.ANA); err != nil {
			return err
		}
		switch {
		case r.Array != "":
			r.Platform = PlatPowerMax
		case onta:
			r.Platform, r.Array = "netapp", sys
		case pf:
			r.Platform, r.Array = PlatPowerFlex, sys
		case sys != "":
			r.Platform, r.Array = "vast", sys
		}
		r.Vendor, r.Subsystem = NQNTarget(r.SubNQN)
		out = append(out, r)
		return nil
	}, append(args, limit, offset)...)
	return out, total, err
}

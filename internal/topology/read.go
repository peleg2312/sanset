package topology

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/peleg2312/sanset/internal/analysis"
)

// Snapshot is a read-only handle on a topology.db.
type Snapshot struct {
	db *stmtDB

	tmMu        sync.Mutex
	tmPortNames map[string]string // array target port names for the time machine (timemachine_read.go), cached as reclaim

	mu       sync.Mutex
	reclaim  *Reclaim              // cached: a snapshot never changes
	holdings []Holding             // cached, as reclaim
	sgPorts  map[GroupKey][]string // cached, as reclaim
	islHosts *ISLHosts             // cached, as reclaim
	devMap   *DeviceMap            // cached, as reclaim
	attrMu   sync.Mutex
	attrs    *analysis.AttrIndex // every VM's path attributes, cached as reclaim (pathattrs.go)
	ocpMu    sync.Mutex
	ocpCov   *OCPCoverage // cached, as reclaim
	ocpKnown *ocpArrays   // arrays and systems the snapshot read, for why a PV is not linked (under ocpMu)

	swMu     sync.Mutex
	switches []Switch // cached: the flows and switch pages read it on every request

	pcs  *PortChannels // cached: port-channel members (portchannel.go), under swMu
	fmap *FabricMap    // cached: ISLs and hardware (fabricmap.go), under swMu

	lunMu      sync.Mutex
	searchMu   sync.Mutex
	searchIdx  []searchRow // cached: every name in the search index (searchindex.go)
	searchWarm atomic.Bool // the index is being built in the background (Open): searches don't wait for it
	lunIdx     []lunIdxRow // cached: the LUN list's sort and filter keys (lunindex.go)

	impMu   sync.Mutex
	impBase *impactBase    // cached: impact's HBA, zoning and masking maps (impact.go); callers get a copy
	impUnk  map[string]int // cached: impact's "not judged" lane counts per query (impactUnknown)
}

// Open opens a snapshot read-only and checks its schema version.
func Open(path string) (*Snapshot, error) {
	db, err := sql.Open("sqlite", "file:"+path+readDSN)
	if err != nil {
		return nil, err
	}
	// Keep the connections (and their page caches) between requests.
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(16)
	var v string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='schema_version'").Scan(&v); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if v != fmt.Sprint(SchemaVersion) {
		db.Close()
		return nil, fmt.Errorf("open %s: schema %s, this build reads %d", path, v, SchemaVersion)
	}
	s := &Snapshot{db: newStmtDB(db)}
	s.warmSearch()
	return s, nil
}

// Close releases the file.
func (s *Snapshot) Close() error { return s.db.Close() }

// PathRow is one hop set of a VM's path to one device through one HBA.
type PathRow struct {
	VM, VC, Host, Cluster, FI, WWPN, NAA, Via, LUNKind string
	HostSeesLUN                                        bool
	// Fabric hop, from the MDS FLOGI database. Empty when the HBA is not logged in to a polled switch.
	Fabric, Switch, SwitchPort string
	VSAN                       int
	// FabricSite: the data center of Switch (docs/sites.md), "" without sites.
	// Each site has its own fabrics A and B, so a zone link needs it (fsite).
	FabricSite string `json:",omitempty"`
	// Targets are the WWPNs zoned with this HBA (array ports), with where they log in.
	Targets []Target
	// UCSDomain and FISide: the fabric interconnect carrying this vHBA (from UCS), if known.
	UCSDomain, FISide string
	// UCSServer: the UCS server carrying this vHBA ("chassis-1/blade-3",
	// as the server-port series label it; ucs.ServerKey), "" when unknown.
	UCSServer string `json:",omitempty"`
	// FIPortChannel and FIUplinks: the FI's SAN port-channel and FC uplink
	// ports the vHBA leaves through (fiuplinks.go); SwitchPCMembers: the
	// MDS ports of SwitchPort when it is a port-channel.
	FIPortChannel string   `json:",omitempty"`
	FIUplinks     []string `json:",omitempty"`
	// FIPinnedBy says how FIUplinks was found: "ucs" (the FI's own
	// pinning, dcxVc), "logins" (the FI uplink logged in on the vHBA's MDS
	// port) or "only" (the FI's only port-channel). "" when not known.
	FIPinnedBy string `json:",omitempty"`
	// FIUplinksDown: those of FIUplinks (or of the port-channel) that UCS
	// reports not up: a port-channel running on fewer members.
	FIUplinksDown   []string `json:",omitempty"`
	SwitchPCMembers []string `json:",omitempty"`
	// FIUplinkMDS: for each FI uplink that logged in on a polled MDS, "switch
	// port" of the MDS end (game days: the member to shut is there).
	FIUplinkMDS []string `json:",omitempty"`
	// Array, Device and StorageGroups: the PowerMax device behind the LUN, if Unisphere knows it.
	Array, Device string
	StorageGroups []string
	// SRP: the PowerMax storage resource pool the device draws from. Not in
	// the topology (Unisphere's group list does not say which SRP a group
	// uses): the API sets it when the array has exactly one SRP with
	// capacity numbers (api/vmsrp.go), the usual case. "" otherwise.
	SRP string `json:",omitempty"`
	// Platform behind the device: powermax, powerflex, netapp, or "" (not known).
	// PowerFlex is reached over IP by the ESXi SDC, never through the FC fabric:
	// its rows carry no WWPN and no fabric hop, one row per device.
	Platform string
	// PFSystem, PFPool and PFVolume: the PowerFlex volume behind the device.
	PFSystem, PFPool, PFVolume string
	// VASTCluster and VASTVolume: the VAST block volume behind the device
	// (platform "vast": NVMe/TCP, one row per device, no fabric hop).
	VASTCluster string `json:",omitempty"`
	VASTVolume  string `json:",omitempty"`
	// NetAppSerial: the ONTAP LUN serial (hex) inside a NetApp NAA, for Harvest's lun_labels.
	NetAppSerial string
	// NetApp: the ONTAP cluster, SVM, volume and LUN behind the device, when
	// Harvest reports it (nil: Harvest not read, or it does not list the serial).
	NetApp *NALUN `json:",omitempty"`
	// Transport is how the host reaches the device: "fc" (HBA, fabric, array
	// ports), "ip" (PowerFlex SDC, NetApp iSCSI or NVMe/TCP) or "unknown"
	// (TransportWhy says why). Only "fc" rows carry HBA, fabric hop and
	// array ports; the others are one row per device with no WWPN.
	Transport, TransportWhy string `json:",omitempty"`
	// otherZoned: the HBA is zoned, but only to ports of another vendor than the device's.
	otherZoned bool
	// FabricPolled: at least one MDS switch is polled, so an HBA with no login
	// is really not logged in (false: no switch data at all, or a switch is unread and may hold its
	// login: the fabric hop is unknown).
	FabricPolled bool
	// LoginUnknown: why an HBA logged in nowhere SANset read is not called
	// logged out (a configured switch is unread or not answering, or one
	// fabric only is polled). Then FabricPolled is false: not a failure.
	LoginUnknown string `json:",omitempty"`
	// ZonesRead: some switch of this HBA's fabric reported its active zoneset,
	// so an empty Targets means "not zoned" rather than "not known".
	ZonesRead bool
	// PortGroups: the PowerMax port groups of the device's masking views for
	// this HBA, when Unisphere's masking was read. Targets then holds only
	// their ports; Unmasked holds the zoned ports outside them, which carry
	// none of this device's I/O. Empty Targets with Unmasked set: the HBA is
	// zoned, but to no port that serves the device (no path).
	PortGroups []string `json:",omitempty"`
	Unmasked   []Target `json:",omitempty"`
	// ReportingNodes: for a NetApp LUN whose LUN map was read, the nodes that
	// report it to this HBA (Selective LUN Map). Targets then holds only LIFs
	// on these nodes; zoned LIFs on other nodes move to Unmasked (no path).
	ReportingNodes []string `json:",omitempty"`
	// ESXPaths: the paths ESXi itself reports for the device through this
	// HBA (a direct vCenter source, esxits.go): each array port and its
	// state. ESXPathsRead: the host's real paths are known, so an empty
	// ESXPaths means ESXi has no path to the device through this HBA.
	ESXPaths     []ESXPath `json:",omitempty"`
	ESXPathsRead bool      `json:",omitempty"`
	// NVMe: the host's NVMe controller paths to the device on this lane
	// (nvme.go): TCP/RDMA on a row with no HBA, NVMe/FC on the HBA's row.
	NVMe []NVMePath `json:",omitempty"`
}

// Target is one port zoned with a host HBA.
type Target struct {
	WWPN, Switch, SwitchPort, Zone string
	// Fabric: the fabric of the switch the target port logs in on ("" when unknown).
	Fabric string `json:",omitempty"`
	// Array and FEPort: the PowerMax front-end port with this WWPN ("FA-1D:4"), if Unisphere listed it.
	Array, FEPort string
	// Vendor from the WWPN: powermax (Dell EMC OUI or listed by Unisphere),
	// netapp (OUI 00:a0:98 or listed by Harvest as an FC LIF), or "".
	Vendor string
	// Note says why a PowerMax target has no array port (pmaxports.go).
	Note string `json:",omitempty"`
	// The ONTAP FC LIF with this WWPN, when Harvest lists it (fc_lif_labels):
	// cluster, SVM, LIF name, home node and port, state ("up", "down").
	Cluster  string `json:",omitempty"`
	SVM      string `json:",omitempty"`
	LIF      string `json:",omitempty"`
	HomeNode string `json:",omitempty"`
	HomePort string `json:",omitempty"`
	LIFState string `json:",omitempty"`
	// Node and Port: where the LIF is now when Harvest says (it differs from
	// home after a failover or migration); "" when it names the home only.
	Node string `json:",omitempty"`
	Port string `json:",omitempty"`
	// ALUA: for a NetApp LIF, whether it is on the node that owns the LUN
	// (ALUAOptimized) or not (ALUANonOptimized); "" when a node is unknown.
	ALUA string `json:",omitempty"`
	// PathState: what ESXi says of its path to the device through this port
	// (active, standby, dead, off) when a vCenter source reads the host;
	// "" when not known (esxits.go).
	PathState string `json:",omitempty"`
	// ESXHBA and ESXT: ESXi's adapter and target number for this port
	// ("vmhba2" and 1 of vmhba2:C0:T1:L5), when the vCenter source read it.
	ESXHBA string `json:",omitempty"`
	ESXT   *int   `json:",omitempty"`
}

// setVendor names the target's vendor: PowerMax when Unisphere lists the
// port, NetApp when Harvest lists the LIF, else from the WWPN's OUI.
func (t *Target) setVendor() {
	switch {
	case t.Array != "":
		t.Vendor = "powermax"
	case t.Cluster != "":
		t.Vendor = "netapp"
	default:
		t.Vendor = wwpnVendor(t.WWPN)
	}
}

// wwpnVendor names the storage vendor of a target port from its WWPN.
// NAA type 5 WWPNs carry the OUI in nibbles 2-7 (PowerMax: 5000097...), NAA
// type 2 in bytes 3-5 (ONTAP FC LIFs: 20:xx:00:a0:98:...).
func wwpnVendor(w string) string {
	h := strings.ToLower(strings.ReplaceAll(w, ":", ""))
	switch {
	case len(h) == 16 && h[0] == '5' && h[1:7] == "000097":
		return "powermax"
	case len(h) == 16 && h[0] == '5' && h[1:7] == "00a098", len(h) == 16 && h[0] == '2' && h[4:10] == "00a098":
		return "netapp"
	}
	return ""
}

// VMPath returns every VM → host → HBA → device row for one VM.
func (s *Snapshot) VMPath(ctx context.Context, vc, vm string) ([]PathRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT v.name, c.name, h.name, COALESCE(h.cluster,''), COALESCE(h.fi,''), p.wwpn, l.naa, p.via, l.kind, p.host_sees_lun
FROM vms v
JOIN vcenters c ON c.id = v.vc_id
JOIN vm_paths p ON p.vm_id = v.id
JOIN hosts h ON h.id = p.host_id
JOIN luns l ON l.id = p.lun_id
WHERE c.name = ? AND v.name = ?
ORDER BY p.via, l.naa, p.wwpn`, vc, vm)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PathRow
	for rows.Next() {
		var r PathRow
		if err := rows.Scan(&r.VM, &r.VC, &r.Host, &r.Cluster, &r.FI, &r.WWPN, &r.NAA, &r.Via, &r.LUNKind, &r.HostSeesLUN); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.enrichPaths(ctx, out)
}

// enrichPaths adds the device, fabric hop, zoned array ports, masking and FI
// uplinks to bare host-to-device rows.
func (s *Snapshot) enrichPaths(ctx context.Context, out []PathRow) ([]PathRow, error) {
	if err := s.addDevice(ctx, out); err != nil {
		return nil, err
	}
	out = ipPaths(out)
	if err := s.addNVMe(ctx, out); err != nil {
		return nil, err
	}
	if err := s.addFabric(ctx, out); err != nil {
		return nil, err
	}
	for i := range out {
		all := out[i].Targets
		out[i].Targets = targetsFor(&out[i], all)
		out[i].otherZoned = len(all) > 0 && len(out[i].Targets) == 0
	}
	out = s.addTransport(ctx, out)
	if err := s.maskPaths(ctx, out); err != nil {
		return nil, err
	}
	if err := s.reportPaths(ctx, out); err != nil {
		return nil, err
	}
	if err := s.addESXPaths(ctx, out); err != nil {
		return nil, err
	}
	for i := range out {
		markALUA(&out[i])
		markANA(&out[i])
	}
	if err := s.addFIUplinks(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// HostLUNPaths is the path rows of hosts that see the device (host LUN list)
// but are not in skip (host names whose VMs were already read): one row per
// host HBA, at most limit hosts, by vCenter and host name. Via is "masked".
// PowerFlex devices give none (SDCs reach them over IP, not by HBA).
// hosts is how many hosts were read.
func (s *Snapshot) HostLUNPaths(ctx context.Context, naa string, skip map[string]bool, limit int) (rows []PathRow, hosts int, err error) {
	var pf int
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM pflex_volumes p JOIN luns l ON l.id = p.lun_id WHERE l.naa = ?", naa).Scan(&pf); err != nil || pf > 0 {
		return nil, 0, err
	}
	var out []PathRow
	seen := map[string]bool{}
	ipRow := map[string]bool{}
	tcpOnly, fcWWPNs, err := s.nvmeHostLanes(ctx, naa) // NVMe hosts: lanes as their controllers say (nvme.go)
	if err != nil {
		return nil, 0, err
	}
	rs, err := s.db.QueryContext(ctx, `
SELECT c.name, h.name, COALESCE(h.cluster,''), COALESCE(h.fi,''), l.kind, COALESCE(b.wwpn,'')
FROM luns l JOIN host_luns hl ON hl.lun_id = l.id JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id
LEFT JOIN hbas b ON b.host_id = h.id
WHERE l.naa = ? ORDER BY c.name, h.name, b.wwpn`, naa)
	if err != nil {
		return nil, 0, err
	}
	defer rs.Close()
	for rs.Next() {
		var vc, host, cl, fi, kind, w string
		if err = rs.Scan(&vc, &host, &cl, &fi, &kind, &w); err != nil {
			return nil, 0, err
		}
		if skip[host] {
			continue
		}
		if !seen[vc+"/"+host] {
			if len(seen) >= limit {
				break
			}
			seen[vc+"/"+host] = true
		}
		if hk := vc + "/" + host; tcpOnly[hk] || fcWWPNs[hk] != nil && !fcWWPNs[hk][w] {
			if tcpOnly[hk] && !ipRow[hk] {
				ipRow[hk] = true
				out = append(out, PathRow{VC: vc, Host: host, Cluster: cl, FI: fi, NAA: naa, Via: "masked", LUNKind: kind, HostSeesLUN: true})
			}
			continue
		}
		if w == "" {
			continue
		}
		out = append(out, PathRow{VC: vc, Host: host, Cluster: cl, FI: fi, WWPN: w, NAA: naa, Via: "masked", LUNKind: kind, HostSeesLUN: true})
	}
	if err = rs.Err(); err != nil {
		return nil, 0, err
	}
	rs.Close()
	rows, err = s.enrichPaths(ctx, out)
	return rows, len(seen), err
}

// ipPaths folds the per-HBA rows of PowerFlex devices into one row per
// device with no WWPN: the SDC reaches PowerFlex over IP, not through an HBA.
func ipPaths(rows []PathRow) []PathRow {
	out := rows[:0]
	seen := map[string]int{}
	for _, r := range rows {
		if r.Platform != "powerflex" {
			out = append(out, r)
			continue
		}
		if i, ok := seen[r.NAA]; ok {
			out[i].HostSeesLUN = out[i].HostSeesLUN || r.HostSeesLUN
			continue
		}
		seen[r.NAA] = len(out)
		r.WWPN = ""
		out = append(out, r)
	}
	return out
}

// targetsFor keeps the zoned ports that can serve this row's device: the
// ports of its PowerMax array, or the NetApp ports for a NetApp LUN. A port of
// another known vendor never serves it (a NetApp iSCSI LUN on a host that
// also has FC zoned to PowerMax is not on those ports). Ports whose vendor is
// not known (not listed by Unisphere or Harvest, no known OUI) stay when
// none match.
func targetsFor(r *PathRow, ts []Target) []Target {
	if len(ts) == 0 || r.Platform == "" {
		return ts
	}
	cl := "" // the NetApp LUN's cluster: only that cluster's LIFs serve it
	if r.NetApp != nil {
		cl = r.NetApp.Cluster
	}
	var keep, unknown []Target
	for _, t := range ts {
		v := t.Vendor
		if t.Array != "" {
			v = "powermax"
		}
		switch {
		case v == "":
			unknown = append(unknown, t)
		case v == r.Platform && (r.Platform != "powermax" || t.Array == "" || r.Array == "" || t.Array == r.Array) &&
			(r.Platform != "netapp" || t.Cluster == "" || cl == "" || t.Cluster == cl):
			keep = append(keep, t)
		case v == r.Platform: // the vendor's port of another array or cluster: as before, only when nothing fits
			unknown = append(unknown, t)
		}
	}
	if len(keep) == 0 {
		return unknown
	}
	return keep
}

// addDevice fills the array device and storage groups of each row. It reads
// every device of the path in three queries, not two or three per device.
func (s *Snapshot) addDevice(ctx context.Context, rows []PathRow) error {
	var naas, euis []string
	seen := map[string]bool{}
	for _, r := range rows {
		if !seen[r.NAA] {
			seen[r.NAA] = true
			naas = append(naas, r.NAA)
		}
	}
	pm, err := s.pmaxVolumes(ctx, naas)
	if err != nil {
		return err
	}
	for _, n := range naas {
		if pm[n] == nil && NetAppSerial(n) == "" {
			euis = append(euis, n)
		}
	}
	nas, err := s.netappLUNs(ctx, naas)
	if err != nil {
		return err
	}
	pfs := map[string]*PFVolume{}
	// As pflexVolume (the lowest volume id per device), without the SDC mappings a path row does not show.
	err = s.eachIn(ctx, `SELECT l.naa, p.system, p.name, COALESCE(p.pool,'')
FROM luns l JOIN pflex_volumes p ON p.lun_id = l.id WHERE l.naa IN (%s) ORDER BY l.naa, p.id`, euis, func(rs *sql.Rows) error {
		var naa string
		var v PFVolume
		if err := rs.Scan(&naa, &v.System, &v.Name, &v.Pool); err != nil {
			return err
		}
		if pfs[naa] == nil {
			pfs[naa] = &v
		}
		return nil
	})
	if err != nil {
		return err
	}
	vasts := map[string][2]string{}
	if len(euis) > 0 && s.hasTable(ctx, "vast_volumes") {
		err = s.eachIn(ctx, `SELECT l.naa, x.cluster, x.name FROM luns l JOIN vast_volumes x ON x.lun_id = l.id WHERE l.naa IN (%s) ORDER BY l.naa, x.id`, euis, func(rs *sql.Rows) error {
			var naa, cl, name string
			if err := rs.Scan(&naa, &cl, &name); err != nil {
				return err
			}
			if _, ok := vasts[naa]; !ok {
				vasts[naa] = [2]string{cl, name}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for i := range rows {
		if v := pm[rows[i].NAA]; v != nil {
			rows[i].Array, rows[i].Device, rows[i].StorageGroups = v.Array, v.Device, v.StorageGroups
			rows[i].Platform = "powermax"
			continue
		}
		if sr := NetAppSerial(rows[i].NAA); sr != "" {
			rows[i].Platform, rows[i].NetAppSerial, rows[i].NetApp = "netapp", sr, nas[rows[i].NAA]
			continue
		}
		if na := nas[rows[i].NAA]; na != nil && na.NVMe {
			// A NetApp NVMe namespace (eui.*): NetApp, though no 600a0980 serial.
			rows[i].Platform, rows[i].NetApp = "netapp", na
			continue
		}
		if pf := pfs[rows[i].NAA]; pf != nil {
			rows[i].Platform, rows[i].PFSystem, rows[i].PFPool, rows[i].PFVolume = "powerflex", pf.System, pf.Pool, pf.Name
			continue
		}
		if v, ok := vasts[rows[i].NAA]; ok {
			rows[i].Platform, rows[i].VASTCluster, rows[i].VASTVolume = "vast", v[0], v[1]
		}
	}
	return nil
}

// pmaxVolumes is pmaxVolume for many devices in two queries: the PowerMax
// device behind each NAA (the lowest volume id when several share it) and
// its storage groups. NAAs with no device are left out.
func (s *Snapshot) pmaxVolumes(ctx context.Context, naas []string) (map[string]*PMVolume, error) {
	out := map[string]*PMVolume{}
	byID := map[int64]*PMVolume{}
	var ids []string
	err := s.eachIn(ctx, `SELECT l.naa, m.id, m.source, m.array, m.dev_id, COALESCE(m.name,''), COALESCE(m.size_bytes,0)
FROM luns l JOIN pmax_volumes m ON m.lun_id = l.id WHERE l.naa IN (%s) ORDER BY l.naa, m.id`, naas, func(rs *sql.Rows) error {
		var naa string
		var id int64
		var v PMVolume
		if err := rs.Scan(&naa, &id, &v.Unisphere, &v.Array, &v.Device, &v.Name, &v.SizeBytes); err != nil {
			return err
		}
		if out[naa] == nil {
			out[naa], byID[id] = &v, &v
			ids = append(ids, fmt.Sprint(id))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.eachIn(ctx, "SELECT volume, sg FROM pmax_vol_sgs WHERE volume IN (%s) ORDER BY volume, sg", ids, func(rs *sql.Rows) error {
		var id int64
		var sg string
		if err := rs.Scan(&id, &sg); err != nil {
			return err
		}
		v := byID[id]
		v.StorageGroups = append(v.StorageGroups, sg)
		return nil
	})
	return out, err
}

// inChunk bounds the bound parameters of one IN (...) list.
const inChunk = 500

// eachIn runs q, whose one %s is replaced by an IN list of placeholders,
// over keys in chunks, and calls fn for each row. No keys, no query.
func (s *Snapshot) eachIn(ctx context.Context, q string, keys []string, fn func(*sql.Rows) error) error {
	for len(keys) > 0 {
		n := min(len(keys), inChunk)
		args := make([]any, n)
		for i, k := range keys[:n] {
			args[i] = k
		}
		keys = keys[n:]
		rows, err := s.db.QueryContext(ctx, fmt.Sprintf(q, strings.TrimSuffix(strings.Repeat("?,", n), ",")), args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			if err := fn(rows); err != nil {
				rows.Close()
				return err
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// NetAppSerial is the ONTAP LUN serial (hex) inside a NetApp device id, or "".
// ONTAP builds the NAA as 600a0980 followed by the hex of the 12-character
// serial, which Harvest exports as lun_labels{serial_hex}.
func NetAppSerial(naa string) string {
	const pre = "naa.600a0980"
	naa = strings.ToLower(naa)
	if !strings.HasPrefix(naa, pre) || len(naa) != len(pre)+24 {
		return ""
	}
	return naa[len(pre):]
}

// addFabric fills the MDS hop and zoned targets of each row. It reads every
// HBA of the path in four queries, not three per HBA.
func (s *Snapshot) addFabric(ctx context.Context, rows []PathRow) error {
	type hop struct {
		fabric, sw, port string
		domain, fi       string
		server           string
		vsan             int
		targets          []Target
	}
	// Zones read per fabric, and each switch's fabric. With sites every site
	// has its own fabrics A and B (fabricDom): fabric A read at one site says
	// nothing about fabric A at the other.
	zonesRead := map[string]bool{}
	swFab := map[string]string{}
	swPlain := map[string]string{} // switch -> its fabric letter, for targets
	swSite := map[string]string{}  // switch -> its site, for zone links
	zr, err := s.db.QueryContext(ctx, "SELECT name, fabric, site, zones_read FROM switches")
	if err != nil {
		return err
	}
	for zr.Next() {
		var name, f, site string
		var r bool
		if err := zr.Scan(&name, &f, &site, &r); err != nil {
			zr.Close()
			return err
		}
		fd := fabricDom(site, f)
		swFab[name] = fd
		swPlain[name] = f
		swSite[name] = site
		zonesRead[fd] = zonesRead[fd] || r
	}
	zr.Close()
	// A switch that carries both fabrics (one per VSAN, "A+B") read its
	// zones for both; its rows take their fabric from their login.
	if s.hasTable(ctx, "switch_fabrics") {
		if err := s.each(ctx, "SELECT f.site, f.fabric FROM switch_fabrics f JOIN switches w ON w.name = f.switch WHERE w.zones_read = 1", func(rs *sql.Rows) error {
			var site, f string
			if err := rs.Scan(&site, &f); err != nil {
				return err
			}
			zonesRead[fabricDom(site, f)] = true
			return nil
		}); err != nil {
			return err
		}
	}
	tgtFab := func(t Target) string {
		f := swPlain[t.Switch]
		if !strings.Contains(f, "+") {
			return f
		}
		var lf string
		if err := s.db.QueryRowContext(ctx, "SELECT fabric FROM fabric_logins WHERE wwpn = ? AND switch = ? LIMIT 1", t.WWPN, t.Switch).Scan(&lf); err == nil {
			return lf
		}
		return ""
	}
	done := map[string]*hop{}
	var wwpns []string
	for _, r := range rows {
		if r.WWPN != "" && done[r.WWPN] == nil { // "": PowerFlex over IP
			done[r.WWPN] = &hop{}
			wwpns = append(wwpns, r.WWPN)
		}
	}
	// The first login of each WWPN by switch and port.
	logged := map[string]bool{}
	// wwpn_hop first: the login impact and the fabric checks follow (a fresh
	// switch's login before an unreachable switch's old one).
	err = s.eachIn(ctx, `SELECT l.wwpn, l.fabric, l.switch, l.port, COALESCE(l.vsan,0) FROM fabric_logins l
LEFT JOIN wwpn_hop h ON h.wwpn = l.wwpn AND h.switch = l.switch AND h.port = l.port
WHERE l.wwpn IN (%s) ORDER BY l.wwpn, h.wwpn IS NULL, l.switch, l.port`, wwpns, func(rs *sql.Rows) error {
		var w string
		var h hop
		if err := rs.Scan(&w, &h.fabric, &h.sw, &h.port, &h.vsan); err != nil {
			return err
		}
		if !logged[w] {
			logged[w] = true
			d := done[w]
			d.fabric, d.sw, d.port, d.vsan = h.fabric, h.sw, h.port, h.vsan
		}
		return nil
	})
	if err != nil {
		return err
	}
	err = s.eachIn(ctx, "SELECT wwpn, domain, fi, COALESCE(server,'') FROM ucs_vhbas WHERE wwpn IN (%s)", wwpns, func(rs *sql.Rows) error {
		var w, dom, fi, server string
		if err := rs.Scan(&w, &dom, &fi, &server); err != nil {
			return err
		}
		done[w].domain, done[w].fi, done[w].server = dom, fi, ucsServerKey(server)
		return nil
	})
	if err != nil {
		return err
	}
	tg, err := s.zonedWithAll(ctx, wwpns)
	if err != nil {
		return err
	}
	unknown := map[string]string{}
	if s.hasTable(ctx, "hba_login_unknown") {
		err = s.eachIn(ctx, "SELECT wwpn, why FROM hba_login_unknown WHERE wwpn IN (%s)", wwpns, func(rs *sql.Rows) error {
			var w, why string
			if err := rs.Scan(&w, &why); err != nil {
				return err
			}
			unknown[w] = why
			return nil
		})
		if err != nil {
			return err
		}
	}
	for i := range rows {
		h := done[rows[i].WWPN]
		if h == nil {
			continue
		}
		r := &rows[i]
		r.Fabric, r.Switch, r.SwitchPort, r.VSAN, r.Targets = h.fabric, h.sw, h.port, h.vsan, tg[r.WWPN]
		r.FabricSite = swSite[h.sw]
		for j := range r.Targets {
			// The target's own fabric (its switch's), also when this HBA is not logged in.
			r.Targets[j].Fabric = tgtFab(r.Targets[j])
		}
		r.ZonesRead = h.sw != "" && (zonesRead[swFab[h.sw]] || zonesRead[fabricDom(swSite[h.sw], h.fabric)])
		r.FabricPolled = len(zonesRead) > 0
		if why := unknown[r.WWPN]; why != "" && h.sw == "" {
			r.FabricPolled, r.LoginUnknown = false, why
		}
		r.UCSDomain, r.FISide, r.UCSServer = h.domain, h.fi, h.server
	}
	// An HBA that logged in nowhere while a switch is unread (or one fabric only is polled) may be logged in
	// there: its login is not known, so it is no "not logged in" (hba_login_unknown, as the issues say).
	if s.hasTable(ctx, "hba_login_unknown") {
		unk := map[string]bool{}
		if err := s.eachIn(ctx, "SELECT wwpn FROM hba_login_unknown WHERE wwpn IN (%s)", wwpns, func(rs *sql.Rows) error {
			var w string
			if err := rs.Scan(&w); err != nil {
				return err
			}
			unk[w] = true
			return nil
		}); err != nil {
			return err
		}
		for i := range rows {
			if unk[rows[i].WWPN] && rows[i].Switch == "" {
				rows[i].FabricPolled = false
			}
		}
	}
	if have, err := s.pmaxPortsRead(ctx); err == nil {
		notePortsUnread(rows, have)
	}
	return nil
}

// zonedWithAll lists, for each of wwpns, the non-host WWPNs that share an
// active zone with it, in WWPN order. A WWPN zoned with nothing is left out.
func (s *Snapshot) zonedWithAll(ctx context.Context, wwpns []string) (map[string][]Target, error) {
	out := map[string][]Target{}
	// The LIF's current node and port: a snapshot built before they were kept lacks the columns.
	curNode, curPort := "''", "''"
	if s.hasColumn(ctx, "ontap_lifs", "node") {
		curNode, curPort = "COALESCE(na.node,'')", "COALESCE(na.port,'')"
	}
	err := s.eachIn(ctx, `
SELECT m1.wwpn, m2.wwpn, COALESCE(fl.switch,''), COALESCE(fl.port,''), MIN(z.name), COALESCE(pp.array,''), COALESCE(pp.port,''),
  COALESCE(na.cluster,''), COALESCE(na.svm,''), COALESCE(na.name,''), COALESCE(na.home_node,''), COALESCE(na.home_port,''), COALESCE(na.state,''), `+curNode+`, `+curPort+`
FROM zone_members m1
JOIN zone_members m2 ON m2.zone_id = m1.zone_id AND m2.wwpn != m1.wwpn
JOIN zones z ON z.id = m1.zone_id
LEFT JOIN fabric_logins fl ON fl.wwpn = m2.wwpn
LEFT JOIN pmax_ports pp ON pp.wwpn = m2.wwpn
LEFT JOIN ontap_lifs na ON na.wwpn = m2.wwpn
WHERE m1.wwpn IN (%s) AND NOT EXISTS (SELECT 1 FROM initiators h WHERE h.wwpn = m2.wwpn)
GROUP BY m1.wwpn, m2.wwpn ORDER BY m1.wwpn, m2.wwpn`, wwpns, func(rs *sql.Rows) error {
		var w string
		var t Target
		if err := rs.Scan(&w, &t.WWPN, &t.Switch, &t.SwitchPort, &t.Zone, &t.Array, &t.FEPort,
			&t.Cluster, &t.SVM, &t.LIF, &t.HomeNode, &t.HomePort, &t.LIFState, &t.Node, &t.Port); err != nil {
			return err
		}
		t.setVendor()
		out[w] = append(out[w], t)
		return nil
	})
	return out, err
}

// LUNUsers answers "can I remove this LUN": every VM that reaches it, and how.
func (s *Snapshot) LUNUsers(ctx context.Context, naa string) (kind string, vms []string, err error) {
	var id int64
	if err = s.db.QueryRowContext(ctx, "SELECT id, kind FROM luns WHERE naa = ?", naa).Scan(&id, &kind); err != nil {
		return "", nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT c.name || '/' || v.name FROM vm_paths p
JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id
WHERE p.lun_id = ? ORDER BY 1`, id)
	if err != nil {
		return kind, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return kind, nil, err
		}
		vms = append(vms, n)
	}
	return kind, vms, rows.Err()
}

// Hit is one search result.
// Ref is the object's key for the kinds vm, host, datastore, lun, pvc and
// vcenter, and the UI page to open (it starts with "/") for the rest.
// Where says where it lives: its vCenter, array, cluster or fabric.
// System is the storage system of a LUN hit: its PowerMax array or
// PowerFlex system, so same-looking devices on two systems tell apart.
// Page is the UI page a datastore hit opens: its LUN's page (the VMs on it).
type Hit struct {
	Kind, Ref, Name, Where string
	System                 string `json:",omitempty"`
	Page                   string `json:",omitempty"`
}

const searchMatches = 300

// Search limits: a pasted paragraph is cut, so a query of hundreds of short
// terms cannot hold a replica for seconds (500 one-letter terms took 1.8 s).
const (
	searchMaxBytes = 256
	searchMaxTerms = 8
)

// searchTerms splits what was typed into the terms to match. Repeated terms
// count once; quotes and brackets around a term are dropped.
func searchTerms(q string) []string {
	if len(q) > searchMaxBytes {
		q = q[:searchMaxBytes]
		for !utf8.ValidString(q) { // do not cut a character in two
			q = q[:len(q)-1]
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, t := range strings.Fields(q) {
		t = strings.Trim(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, t), `"'“”‘’,;()[]{}<>`)
		for _, t := range switchPort(t) {
			if t == "" || seen[strings.ToLower(t)] {
				continue
			}
			seen[strings.ToLower(t)] = true
			if out = append(out, t); len(out) == searchMaxTerms {
				return out
			}
		}
	}
	return out
}

// switchPort splits a switch port written as one word, "mds-a01:fc1/5" or
// "mds-a01/fc1/5", into the switch and the port the index holds.
func switchPort(t string) []string {
	l := strings.ToLower(t)
	for _, sep := range []string{":fc", "/fc", ":vfc", "/vfc", ":port-channel", "/port-channel"} {
		if i := strings.Index(l, sep); i > 0 {
			return []string{t[:i], t[i+1:]}
		}
	}
	return []string{t}
}

// termForms is the term and, when it looks like an ID another tool prints
// differently, the form the index holds:
//   - a WWN with dashes or dots ("20-00-00-25-B5-0A-00-00", Windows and
//     Brocade style) or with 0x ("0x20000025b50a0000");
//   - a Linux multipath WWID ("360000970000120000001533030303031": "3" and
//     the 32 hex digits of the NAA) as the NAA.
//
// The term itself is always kept: "db-01" stays a name.
func termForms(t string) []string {
	l := strings.ToLower(t)
	if strings.HasPrefix(l, "0x") && isHex(l[2:]) {
		return []string{t, l[2:]}
	}
	if len(l) == 33 && l[0] == '3' && isHex(l) {
		return []string{t, "naa." + l[1:]}
	}
	// A bare hex NAA or EUI, whole or its start, typed without "naa." or
	// "eui.": also as the LUN's name, so the LUN ranks before the datastores
	// and VMs that list it (8 digits at least: "001A5" is a device id).
	if len(l) >= 8 && isHex(l) {
		return []string{t, "naa." + l, "eui." + l}
	}
	if parts := strings.FieldsFunc(l, func(r rune) bool { return r == '-' || r == '.' }); len(parts) == 4 &&
		strings.Count(l, "-")+strings.Count(l, ".") == 3 && len(strings.Join(parts, "")) == 16 && isHex(strings.Join(parts, "")) {
		// A WWN in groups of four ("2000-0025-b50a-0000", "2000.0025.b50a.0000").
		return []string{t, strings.Join(parts, "")}
	}
	if parts := strings.FieldsFunc(l, func(r rune) bool { return r == '-' || r == '.' }); len(parts) >= 3 &&
		strings.Count(l, "-")+strings.Count(l, ".") == len(parts)-1 {
		for i, p := range parts {
			// Pairs of hex digits; the last may be half typed ("20-00-0").
			if !isHex(p) || len(p) > 2 || len(p) < 2 && i < len(parts)-1 {
				return []string{t}
			}
		}
		return []string{t, strings.Join(parts, ":")}
	}
	return []string{t}
}

func isHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return s != ""
}

// Search matches names, WWPNs and NAAs: the start of a word first, then any
// part of a name. A name typed in full comes first, even among thousands of longer names that start with it.
func (s *Snapshot) Search(ctx context.Context, q string, limit int) ([]Hit, error) {
	typed := dropSystemLabel(searchTerms(q))
	var terms, exact []string
	quote := func(t string) string { return `"` + strings.ReplaceAll(t, `"`, `""`) + `"` }
	for _, t := range typed {
		var alt []string
		for _, f := range termForms(t) {
			alt = append(alt, quote(f)+"*")
		}
		if len(alt) == 1 {
			terms = append(terms, alt[0])
		} else {
			terms = append(terms, "("+strings.Join(alt, " OR ")+")")
		}
		exact = append(exact, quote(t))
	}
	if len(terms) == 0 {
		return nil, nil
	}
	// The name as typed, whole: only the first searchMatches prefix hits are
	// ranked, so "web1" would be lost among 400 "web1xx" names without this.
	first, err := s.nameHits(ctx, "name : ("+strings.Join(exact, " ")+")")
	if err != nil {
		return nil, err
	}
	whole := first[:0]
	inWhole := map[string]bool{}
	for _, h := range first {
		if strings.EqualFold(h.Name, strings.Join(typed, " ")) {
			whole = append(whole, h)
			inWhole[h.Kind+"\x00"+h.Ref] = true
		}
	}
	// An array by the short serial the UI shows ("0020"): it
	// would rank after hundreds of devices whose id starts the same way.
	if len(typed) == 1 {
		arr, err := s.nameHits(ctx, "extra : "+exact[0])
		if err != nil {
			return nil, err
		}
		for _, h := range arr {
			// A system found by name above is not listed twice (a PowerFlex
			// system named like its gateway matched both).
			if h.Kind == "array" && !inWhole[h.Kind+"\x00"+h.Ref] {
				whole = append(whole, h)
				inWhole[h.Kind+"\x00"+h.Ref] = true
			}
		}
	}
	hits, err := s.search(ctx, terms, limit)
	if err != nil {
		return nil, err
	}
	if len(whole) > 0 {
		seen := map[string]bool{}
		for _, h := range whole {
			seen[h.Kind+"\x00"+h.Ref] = true
		}
		for _, h := range hits {
			if !seen[h.Kind+"\x00"+h.Ref] {
				whole = append(whole, h)
			}
		}
		hits = whole
		if limit > 0 && len(hits) > limit {
			hits = hits[:limit]
		}
	}
	// Then the names that hold the terms anywhere (not at a word start).
	if limit > 0 && len(hits) < limit {
		seen := map[string]bool{}
		for _, h := range hits {
			seen[h.Kind+"\x00"+h.Ref] = true
		}
		more, err := s.containsHits(ctx, typed, seen, limit-len(hits))
		if err != nil {
			return nil, err
		}
		hits = append(hits, more...)
	}
	if len(typed) == 1 && isWWPN(typed[0]) {
		sortWWPNHits(hits)
	}
	return s.hitSystems(ctx, hits)
}

// isWWPN says the term is a WWPN: 16 hex digits, bare or with "0x", or the
// start of one written in groups ("20:00:00:25:b5", "2000-0025-b50a-0000").
// A bare shorter hex string is left alone: it may be an array serial.
func isWWPN(t string) bool {
	l := strings.ToLower(t)
	if strings.HasPrefix(l, "0x") {
		return len(l) == 18 && isHex(l[2:])
	}
	b := strings.NewReplacer(":", "", "-", "", ".", "").Replace(l)
	if b == l {
		return len(b) == 16 && isHex(b)
	}
	return len(b) >= 8 && len(b) <= 16 && isHex(b)
}

// wwpnKindRank orders the hits of a WWPN: what owns it first (the host
// with that HBA, the array port, the NetApp LIF), then the target WWPN, then
// the switch port it logs in on (whose name says nothing of the WWPN).
var wwpnKindRank = map[string]int{"host": 0, "feport": 1, "lif": 1, "target": 2, "port": 3}

func sortWWPNHits(hits []Hit) {
	rank := func(k string) int {
		if r, ok := wwpnKindRank[k]; ok {
			return r
		}
		return 4
	}
	sort.SliceStable(hits, func(i, j int) bool { return rank(hits[i].Kind) < rank(hits[j].Kind) })
}

func (s *Snapshot) search(ctx context.Context, terms []string, limit int) ([]Hit, error) {
	// Rank only the first searchMatches hits on the name and the first on
	// any column (host, datastore, WWPNs, NAAs): name hits first, then the
	// shortest name (the closest to what was typed). Ranking every match of
	// a short prefix such as "naa.6000" (26k devices) took over 100 ms.
	m := strings.Join(terms, " AND ") // FTS5 joins a group in brackets only with an explicit AND
	// Name hits rank before every other hit, so when the name match alone
	// gives a full page the all-column match cannot change it: skip it. A
	// short ID prefix ("naa.6000") then costs one prefix scan, not three.
	if limit > 0 {
		hits, err := s.nameHits(ctx, "name : ("+m+")")
		if err != nil {
			return nil, err
		}
		if len(hits) >= limit {
			return hits[:limit], nil
		}
	}
	rows, err := s.db.QueryContext(ctx, `
WITH n AS (SELECT rowid AS r FROM search WHERE search MATCH ? LIMIT `+fmt.Sprint(searchMatches)+`),
     a AS (SELECT rowid AS r FROM search WHERE search MATCH ? LIMIT `+fmt.Sprint(searchMatches)+`)
SELECT kind, ref, name, place FROM search WHERE rowid IN (SELECT r FROM n UNION SELECT r FROM a)
ORDER BY rowid NOT IN (SELECT r FROM n), length(name), name LIMIT ?`, "name : ("+m+")", m, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Kind, &h.Ref, &h.Name, &h.Where); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// hitSystems names the storage system of each LUN hit and the LUN page of
// each datastore hit (one indexed read each; a page of hits is at most 100).
func (s *Snapshot) hitSystems(ctx context.Context, hits []Hit) ([]Hit, error) {
	for i := range hits {
		if hits[i].Kind == "datastore" {
			vc, name, _ := strings.Cut(hits[i].Ref, "/")
			var naa string
			err := s.db.QueryRowContext(ctx, `SELECT COALESCE(d.naa,'') FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE c.name = ? AND d.name = ?`, vc, name).Scan(&naa)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if naa != "" {
				hits[i].Page = lunPage(naa)
			}
			continue
		}
		if hits[i].Kind != "lun" {
			continue
		}
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(l.pm_array,''),
  (SELECT 'PowerFlex ' || f.system FROM pflex_volumes f WHERE f.lun_id = l.id LIMIT 1), '') FROM luns l WHERE l.naa = ?`, hits[i].Ref).Scan(&hits[i].System)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return hits, nil
}

// nameHits returns the first searchMatches hits of a name match, in the
// order Search ranks them: the shortest name first, then by name (SQLite's
// length() counts characters, its BINARY collation compares bytes).
func (s *Snapshot) nameHits(ctx context.Context, match string) ([]Hit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, ref, name, place FROM search WHERE search MATCH ? LIMIT `+fmt.Sprint(searchMatches), match)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Kind, &h.Ref, &h.Name, &h.Where); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		li, lj := utf8.RuneCountInString(out[i].Name), utf8.RuneCountInString(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// IssueCounts returns how many of each data problem the build found.
func (s *Snapshot) IssueCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT kind, count(*) FROM issues GROUP BY kind")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

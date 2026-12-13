// Package topology builds topology.db: a read-only SQLite snapshot of the
// estate that API replicas download and swap in atomically. The collector
// builds it after each inventory sync; nothing ever updates it in place.
package topology

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/peleg2312/sanset/internal/atomicfile"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/sources/vast"
	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// SchemaVersion goes up on every incompatible schema change.
const SchemaVersion = 26

const schema = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE vcenters (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, snapshot_hash TEXT NOT NULL,
  multi_ds INTEGER NOT NULL DEFAULT 0); -- 1 = some VM lists several datastores; 0 = one per VM, so VM counts per datastore are a floor
CREATE TABLE hosts (
  id INTEGER PRIMARY KEY, vc_id INTEGER NOT NULL REFERENCES vcenters(id),
  name TEXT NOT NULL, cluster TEXT, fi TEXT, url TEXT,
  luns_sig TEXT NOT NULL DEFAULT '', -- digest of the devices the host sees, so the change history compares only hosts whose list changed
  UNIQUE (vc_id, name));
CREATE INDEX hosts_name ON hosts(name);
CREATE INDEX hosts_cluster ON hosts(cluster, name);
CREATE TABLE host_down (host_id INTEGER PRIMARY KEY, why TEXT NOT NULL); -- hosts in maintenance mode, disconnected or not responding
CREATE TABLE hbas (wwpn TEXT NOT NULL, host_id INTEGER NOT NULL REFERENCES hosts(id), PRIMARY KEY (wwpn, host_id)) WITHOUT ROWID;
CREATE INDEX hbas_host ON hbas(host_id);
CREATE TABLE datastores (
  id INTEGER PRIMARY KEY, vc_id INTEGER NOT NULL REFERENCES vcenters(id),
  name TEXT NOT NULL, naa TEXT, ds_cluster TEXT, size_bytes INTEGER, url TEXT,
  not_san TEXT NOT NULL DEFAULT '', -- NFS export or vSAN id the export gave instead of a device
  UNIQUE (vc_id, name));
-- every device a datastore sits on (a VMFS may span several extents); naa is the head
CREATE TABLE ds_devices (naa TEXT NOT NULL, ds_id INTEGER NOT NULL, PRIMARY KEY (naa, ds_id)) WITHOUT ROWID;
CREATE INDEX ds_devices_ds ON ds_devices(ds_id);
CREATE INDEX datastores_naa ON datastores(naa);
CREATE TABLE vms (
  id INTEGER PRIMARY KEY, vc_id INTEGER NOT NULL REFERENCES vcenters(id),
  name TEXT NOT NULL, host_id INTEGER REFERENCES hosts(id), datastore_id INTEGER REFERENCES datastores(id), url TEXT,
  -- copies of the host's and datastore's names, so list pages sort on an index
  cluster TEXT NOT NULL DEFAULT '', host_name TEXT NOT NULL DEFAULT '', ds_name TEXT NOT NULL DEFAULT '',
  -- fabrics the VM's working lanes go through (from MDS logins); NULL = not known (fewer than 2 fabrics polled)
  fabrics INTEGER,
  rdm_sig TEXT NOT NULL DEFAULT '', -- digest of the VM's RDMs (change history)
  UNIQUE (vc_id, name));
CREATE INDEX vms_cluster_sort ON vms(cluster, host_name, name);
CREATE INDEX vms_host_sort ON vms(host_name, name);
CREATE INDEX vms_ds_sort ON vms(ds_name, name);
CREATE INDEX vms_host ON vms(host_id);
CREATE INDEX vms_name ON vms(name);
CREATE INDEX vms_datastore ON vms(datastore_id);
-- LUNs get an integer id so the big link tables stay small (1.3M host_luns rows at full scale).
CREATE TABLE luns (
  id INTEGER PRIMARY KEY, naa TEXT NOT NULL UNIQUE, kind TEXT NOT NULL, rdm_no_hosts INTEGER NOT NULL,
  host_count INTEGER NOT NULL, datastore_count INTEGER NOT NULL, rdm_vm_count INTEGER NOT NULL);
CREATE INDEX luns_kind ON luns(kind);
-- mp: the host's multipathing for the LUN (mp_profiles), NULL when the export has none (docs/multipath.md).
CREATE TABLE host_luns (lun_id INTEGER NOT NULL, host_id INTEGER NOT NULL, mp INTEGER, PRIMARY KEY (lun_id, host_id)) WITHOUT ROWID;
-- Distinct multipath records (most LUNs of a host share one); NULL = not in the export.
CREATE TABLE mp_profiles (id INTEGER PRIMARY KEY, psp TEXT, satp TEXT, rr_iops INTEGER, qdepth INTEGER,
  paths INTEGER, active INTEGER, standby INTEGER, dead INTEGER);
-- HBA details when the export gives them.
CREATE TABLE hba_info (wwpn TEXT NOT NULL, host_id INTEGER NOT NULL, model TEXT NOT NULL, driver TEXT NOT NULL, firmware TEXT NOT NULL,
  PRIMARY KEY (wwpn, host_id)) WITHOUT ROWID;
CREATE INDEX host_luns_host ON host_luns(host_id, lun_id);
-- Real ESXi FC paths from a direct vCenter source (docs/vcenter.md): each host's HBA-to-array-port
-- pairs (idx = position in the export's fc_paths), and per multipath profile the device's paths
-- as "<idx><state letter>..." (A active, S standby, D dead, O off). Empty without a vCenter source;
-- an older snapshot has neither table (hasTable). target: ESXi's target number T of the pair on its HBA
-- (vmhba2:C0:T1:L5), NULL when the export does not say (an older snapshot has no such column: hasColumn).
CREATE TABLE esx_its (host_id INTEGER NOT NULL, idx INTEGER NOT NULL, hba TEXT NOT NULL, hba_wwpn TEXT NOT NULL,
  target_wwpn TEXT NOT NULL, target_wwnn TEXT NOT NULL, active INTEGER NOT NULL, standby INTEGER NOT NULL, dead INTEGER NOT NULL,
  target INTEGER,
  PRIMARY KEY (host_id, idx)) WITHOUT ROWID;
CREATE TABLE mp_its (mp INTEGER PRIMARY KEY, it TEXT NOT NULL);
CREATE TABLE vm_rdms (vm_id INTEGER NOT NULL, lun_id INTEGER NOT NULL, PRIMARY KEY (vm_id, lun_id)) WITHOUT ROWID;
CREATE INDEX vm_rdms_lun ON vm_rdms(lun_id);
-- every datastore the export names for a VM; home = 1 for vms.datastore_id
CREATE TABLE vm_datastores (vm_id INTEGER NOT NULL, ds_id INTEGER NOT NULL, home INTEGER NOT NULL, PRIMARY KEY (vm_id, ds_id)) WITHOUT ROWID;
CREATE INDEX vm_datastores_ds ON vm_datastores(ds_id);
-- Precomputed VM -> device path: one row per VM, device and host HBA.
-- Later steps extend it outward (FI, MDS port, array port, storage group) by joining on wwpn and naa.
CREATE TABLE vm_paths (
  vm_id INTEGER NOT NULL, lun_id INTEGER NOT NULL, via TEXT NOT NULL,  -- via: datastore | rdm
  host_id INTEGER NOT NULL, wwpn TEXT NOT NULL,
  host_sees_lun INTEGER NOT NULL,                                       -- 0 = broken path (host does not see it)
  PRIMARY KEY (vm_id, lun_id, wwpn)) WITHOUT ROWID;
CREATE INDEX vm_paths_lun ON vm_paths(lun_id);
CREATE INDEX vm_paths_host ON vm_paths(host_id);
-- Fabric (MDS): switch ports, FLOGI/FDISC logins, active zones. Joined to hbas on wwpn.
-- site: the switch's data center when sites are set (docs/sites.md). Each site has
-- its own fabrics A and B, so a fabric is site + letter: zones, FCIDs and
-- aliases resolve only among switches of the same site and letter.
CREATE TABLE switches (name TEXT PRIMARY KEY, fabric TEXT NOT NULL, collected TEXT NOT NULL, zones_read INTEGER NOT NULL,
  analytics_ports TEXT NOT NULL DEFAULT '', analytics_note TEXT NOT NULL DEFAULT '', site TEXT NOT NULL DEFAULT '',
  flogi_state TEXT NOT NULL DEFAULT '', flogi_why TEXT NOT NULL DEFAULT ''); -- flogi_*: how the FLOGI read went (mds.Flogi*); '' = old inventory; added without a schema bump, readers check the column
-- Fabric per VSAN (vsanfabric.go, docs/vsan-fabrics.md): switch_fabrics has one row per
-- fabric of each switch (two for a switch that carries fabric A and B as two VSANs;
-- switches.fabric then says "A+B"), vsan_fabrics how each VSAN's fabric was decided,
-- port_fabrics the fabric of each port of such a two-fabric switch. Added without a
-- schema bump: readers check the tables exist (switchFabricsSQL, portFabricSQL).
CREATE TABLE switch_fabrics (switch TEXT NOT NULL, site TEXT NOT NULL, fabric TEXT NOT NULL, PRIMARY KEY (switch, fabric)) WITHOUT ROWID;
CREATE TABLE vsan_fabrics (switch TEXT NOT NULL, vsan INTEGER NOT NULL, fabric TEXT NOT NULL, how TEXT NOT NULL, PRIMARY KEY (switch, vsan)) WITHOUT ROWID;
CREATE TABLE port_fabrics (switch TEXT NOT NULL, port TEXT NOT NULL, fabric TEXT NOT NULL, PRIMARY KEY (switch, port)) WITHOUT ROWID;
CREATE TABLE switch_ports (
  switch TEXT NOT NULL, port TEXT NOT NULL, vsan INTEGER, state TEXT, mode TEXT, speed TEXT, port_wwn TEXT,
  logins INTEGER NOT NULL, PRIMARY KEY (switch, port)) WITHOUT ROWID;
-- Port-channel members ("show port-channel database"); added without a schema bump: readers check the table exists.
CREATE TABLE port_channel_members (switch TEXT NOT NULL, channel TEXT NOT NULL, member TEXT NOT NULL, state TEXT,
  PRIMARY KEY (switch, channel, member)) WITHOUT ROWID;
CREATE TABLE fabric_logins (
  wwpn TEXT NOT NULL, switch TEXT NOT NULL, fabric TEXT NOT NULL, port TEXT NOT NULL, vsan INTEGER, fcid TEXT,
  PRIMARY KEY (wwpn, switch, port)) WITHOUT ROWID;
CREATE INDEX fabric_logins_port ON fabric_logins(switch, port);
CREATE INDEX fabric_logins_fcid ON fabric_logins(fabric, fcid);
-- One fabric hop per WWPN (the first login when a WWPN shows on two switches), for impact queries.
CREATE TABLE wwpn_hop (wwpn TEXT PRIMARY KEY, fabric TEXT NOT NULL, switch TEXT NOT NULL, port TEXT NOT NULL) WITHOUT ROWID;
CREATE INDEX wwpn_hop_switch ON wwpn_hop(switch, port);
CREATE TABLE zones (id INTEGER PRIMARY KEY, fabric TEXT NOT NULL, vsan INTEGER, zoneset TEXT, name TEXT NOT NULL, site TEXT NOT NULL DEFAULT '', UNIQUE (site, fabric, vsan, name));
CREATE TABLE zone_members (wwpn TEXT NOT NULL, zone_id INTEGER NOT NULL, PRIMARY KEY (wwpn, zone_id)) WITHOUT ROWID;
CREATE INDEX zone_members_zone ON zone_members(zone_id, wwpn);
-- The device-alias database per fabric, and how each zone member not given by
-- pWWN was given (fwwn, fcid, interface, device-alias), with the WWPN it
-- resolved to ('' = unresolved). For the Zones page (docs/fabric-pages.md).
-- Added without a schema bump: readers check the tables exist.
CREATE TABLE device_aliases (site TEXT NOT NULL, fabric TEXT NOT NULL, name TEXT NOT NULL, wwpn TEXT NOT NULL, PRIMARY KEY (site, fabric, name)) WITHOUT ROWID;
CREATE INDEX device_aliases_wwpn ON device_aliases(wwpn);
CREATE TABLE zone_refs (zone_id INTEGER NOT NULL, kind TEXT NOT NULL, given TEXT NOT NULL, wwpn TEXT NOT NULL);
CREATE INDEX zone_refs_zone ON zone_refs(zone_id);
-- ISL peers ("show topology") and switch hardware (docs/fabric-map.md); added
-- without a schema bump: readers check the tables exist. peer_switch is the
-- polled switch the far end was matched to ('' = not one SANset polls).
CREATE TABLE isl_peers (switch TEXT NOT NULL, port TEXT NOT NULL, vsan INTEGER, peer_switch TEXT NOT NULL, peer_port TEXT NOT NULL,
  peer_name TEXT NOT NULL, peer_ip TEXT NOT NULL, peer_domain INTEGER, PRIMARY KEY (switch, port)) WITHOUT ROWID;
CREATE TABLE switch_hw (switch TEXT PRIMARY KEY, hostname TEXT NOT NULL, mgmt_ip TEXT NOT NULL, version TEXT NOT NULL,
  isls_read INTEGER NOT NULL, hw TEXT) WITHOUT ROWID;
-- UCS: which fabric interconnect (domain, side A/B) carries each server vHBA.
-- Host HBAs logged in to no switch SANset read while a configured switch is
-- unread (or only one fabric is polled): whether they are logged in is not
-- known, so they are no "hba_not_logged_in" alarm and no single-fabric VM.
-- Added without a schema bump: readers check the table exists.
CREATE TABLE hba_login_unknown (wwpn TEXT PRIMARY KEY, why TEXT NOT NULL) WITHOUT ROWID;
-- HBAs logged in whose every zoned array port (PowerMax FE port, ONTAP FC LIF) is logged in nowhere or is a LIF
-- that is down: they carry no I/O, so they do not count toward a VM's fabrics. Added without a schema bump.
CREATE TABLE hba_targets_down (wwpn TEXT PRIMARY KEY) WITHOUT ROWID;
-- One row while a configured switch is unread (or one fabric only is polled):
-- a WWPN logged in nowhere (array port too) may be logged in there.
CREATE TABLE mds_logins_unknown (why TEXT NOT NULL);
CREATE TABLE ucs_vhbas (wwpn TEXT PRIMARY KEY, domain TEXT NOT NULL, fi TEXT NOT NULL, vhba TEXT, profile TEXT, server TEXT) WITHOUT ROWID;
CREATE INDEX ucs_vhbas_fi ON ucs_vhbas(domain, fi);
-- WWPNs known to be initiators: ESXi HBAs, UCS vHBAs and PowerMax initiator
-- group members that are no array port. A zone member in it is never taken
-- for an array target (a multi-initiator zone with a bare-metal or Windows host).
CREATE TABLE initiators (wwpn TEXT PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE ucs_uplinks (domain TEXT NOT NULL, fi TEXT NOT NULL, port TEXT NOT NULL, state TEXT, wwpn TEXT, pc TEXT NOT NULL DEFAULT '', PRIMARY KEY (domain, fi, port)) WITHOUT ROWID;
-- FI uplink speed and SFP (fcPIo), SAN port-channels (fabricFcSanPc) and
-- vHBA pinning (dcxVc, "1/25" or "pc-10"). Separate tables, so a reader of
-- an older snapshot without them (hasTable) just shows less. docs/ucs.md.
CREATE TABLE ucs_domain_state (domain TEXT PRIMARY KEY, reason TEXT NOT NULL, since INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE ucs_uplink_info (domain TEXT NOT NULL, fi TEXT NOT NULL, port TEXT NOT NULL, speed INTEGER NOT NULL, max_speed INTEGER NOT NULL, xcvr TEXT NOT NULL, PRIMARY KEY (domain, fi, port)) WITHOUT ROWID;
CREATE TABLE ucs_pcs (domain TEXT NOT NULL, fi TEXT NOT NULL, pc TEXT NOT NULL, name TEXT NOT NULL, state TEXT NOT NULL, speed INTEGER NOT NULL, PRIMARY KEY (domain, fi, pc)) WITHOUT ROWID;
CREATE TABLE ucs_pins (wwpn TEXT PRIMARY KEY, domain TEXT NOT NULL, fi TEXT NOT NULL, pinned TEXT NOT NULL) WITHOUT ROWID;
CREATE INDEX ucs_pins_fi ON ucs_pins(domain, fi, pinned);
-- vHBA VSAN vs the trunk it rides (vsantrunk.go); added without a schema bump: readers check the tables exist.
CREATE TABLE ucs_vhba_vsans (wwpn TEXT PRIMARY KEY, domain TEXT NOT NULL, fi TEXT NOT NULL, vsan INTEGER NOT NULL, src TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE mds_trunk_vsans (switch TEXT NOT NULL, port TEXT NOT NULL, up TEXT NOT NULL, PRIMARY KEY (switch, port)) WITHOUT ROWID;
CREATE TABLE vhba_vsan_trunk (wwpn TEXT PRIMARY KEY, domain TEXT NOT NULL, fi TEXT NOT NULL, vsan INTEGER NOT NULL, status TEXT NOT NULL, ports TEXT NOT NULL, carried TEXT NOT NULL) WITHOUT ROWID;
-- PowerFlex volumes and their SDC mappings. lun_id links a volume to the device ESXi hosts see.
CREATE TABLE pflex_volumes (
  id INTEGER PRIMARY KEY, source TEXT NOT NULL, system TEXT NOT NULL, system_id TEXT NOT NULL, vol_id TEXT NOT NULL, name TEXT NOT NULL,
  pool TEXT, pool_id TEXT, size_bytes INTEGER, type TEXT, snapshot INTEGER NOT NULL, lun_id INTEGER, sdc_count INTEGER NOT NULL,
  alloc_bytes INTEGER, -- space held in the pool (VTree in use); NULL = not reported
  UNIQUE (source, vol_id));
CREATE INDEX pflex_volumes_lun ON pflex_volumes(lun_id);
CREATE TABLE pflex_maps (volume INTEGER NOT NULL, sdc TEXT NOT NULL, ip TEXT, os TEXT,
  limit_iops INTEGER, limit_mbps INTEGER, -- the mapping's I/O limit on this SDC: 0 = unlimited, NULL = not known
  PRIMARY KEY (volume, sdc)) WITHOUT ROWID;
CREATE INDEX pflex_volumes_vol ON pflex_volumes(vol_id);
-- PowerFlex protection domains, pools and SDSs (storage servers), for the SDS-down impact.
-- Health columns are as the hourly inventory read them (read_at); health_read = 0: not read.
CREATE TABLE pflex_sdcs (source TEXT NOT NULL, system TEXT NOT NULL, sdc_id TEXT NOT NULL, name TEXT NOT NULL, ips TEXT, guid TEXT,
  state TEXT, version TEXT, os TEXT, host_id INTEGER, how TEXT, volumes INTEGER NOT NULL DEFAULT 0,
  ocp_cluster TEXT, ocp_node TEXT, PRIMARY KEY (system, sdc_id)) WITHOUT ROWID;
CREATE TABLE pflex_pds (source TEXT NOT NULL, system TEXT NOT NULL, pd_id TEXT NOT NULL, name TEXT NOT NULL, state TEXT,
  PRIMARY KEY (source, pd_id)) WITHOUT ROWID;
CREATE TABLE pflex_pools (source TEXT NOT NULL, system TEXT NOT NULL, pool_id TEXT NOT NULL, name TEXT NOT NULL, pd_id TEXT,
  spare_pct INTEGER NOT NULL, raw_bytes INTEGER NOT NULL, degraded_bytes INTEGER NOT NULL, rebuild_bps INTEGER NOT NULL,
  health_read INTEGER NOT NULL, read_at TEXT NOT NULL, scheme TEXT NOT NULL DEFAULT '', PRIMARY KEY (source, pool_id)) WITHOUT ROWID;
CREATE TABLE pflex_sds (source TEXT NOT NULL, system TEXT NOT NULL, sds_id TEXT NOT NULL, name TEXT NOT NULL, pd_id TEXT,
  fault_set TEXT, state TEXT, mdm_conn TEXT, PRIMARY KEY (source, sds_id)) WITHOUT ROWID;
-- Capacity each SDS gives each pool (sum of its disks; 0 = disk sizes not reported).
CREATE TABLE pflex_sds_pools (source TEXT NOT NULL, sds_id TEXT NOT NULL, pool_id TEXT NOT NULL, disks INTEGER NOT NULL,
  bytes INTEGER NOT NULL, PRIMARY KEY (source, sds_id, pool_id)) WITHOUT ROWID;
-- PowerMax devices (from Unisphere) and their storage groups, linked to the LUN by NAA.
CREATE TABLE pmax_volumes (
  id INTEGER PRIMARY KEY, source TEXT NOT NULL, array TEXT NOT NULL, dev_id TEXT NOT NULL, name TEXT,
  naa TEXT, size_bytes INTEGER, lun_id INTEGER,
  alloc_bytes INTEGER, -- space held in the SRP (allocated_percent of size); NULL = not reported
  sgs_sig TEXT NOT NULL DEFAULT '', -- digest of the device's storage groups (change history)
  UNIQUE (array, dev_id));
CREATE INDEX pmax_volumes_lun ON pmax_volumes(lun_id);
CREATE INDEX pmax_volumes_naa ON pmax_volumes(naa);
CREATE TABLE pmax_vol_sgs (volume INTEGER NOT NULL, sg TEXT NOT NULL, PRIMARY KEY (volume, sg)) WITHOUT ROWID;
-- PowerMax front-end ports by WWPN: maps a zoned target to its FEPort and FEDirector metrics.
CREATE TABLE pmax_ports (wwpn TEXT NOT NULL, array TEXT NOT NULL, port TEXT NOT NULL, PRIMARY KEY (wwpn, array)) WITHOUT ROWID;
CREATE INDEX pmax_vol_sgs_sg ON pmax_vol_sgs(sg, volume);
-- PowerMax masking: which array ports serve a storage group to which initiators.
-- pmax_masking_read lists the arrays whose masking was read; on other arrays
-- impact judges lanes by zoning alone.
CREATE TABLE pmax_masking_read (array TEXT PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE pmax_mviews (array TEXT NOT NULL, name TEXT NOT NULL, sg TEXT NOT NULL, pg TEXT NOT NULL, ig TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (array, name)) WITHOUT ROWID;
CREATE TABLE pmax_pg_ports (array TEXT NOT NULL, pg TEXT NOT NULL, port TEXT NOT NULL, wwpn TEXT, PRIMARY KEY (array, pg, port)) WITHOUT ROWID;
CREATE TABLE pmax_ig_wwpns (array TEXT NOT NULL, ig TEXT NOT NULL, wwpn TEXT NOT NULL, PRIMARY KEY (array, ig, wwpn)) WITHOUT ROWID;
-- Port groups whose ports are all Ethernet (iSCSI, NVMe/TCP): a device masked only through them is not served over FC.
-- A snapshot built before it has no such table (readers check).
CREATE TABLE pmax_pg_ip (array TEXT NOT NULL, pg TEXT NOT NULL, PRIMARY KEY (array, pg)) WITHOUT ROWID;
-- NetApp ONTAP volumes and LUNs, from Harvest's labels (sources/ontap). lun_id links
-- a LUN to the device ESXi sees: naa.600a0980 + the hex of its serial.
CREATE TABLE ontap_volumes (cluster TEXT NOT NULL, svm TEXT NOT NULL, name TEXT NOT NULL, aggr TEXT, node TEXT, type TEXT,
  size_bytes INTEGER, PRIMARY KEY (cluster, svm, name)) WITHOUT ROWID;
CREATE TABLE ontap_luns (
  id INTEGER PRIMARY KEY, cluster TEXT NOT NULL, svm TEXT NOT NULL, volume TEXT NOT NULL, name TEXT NOT NULL,
  node TEXT, serial TEXT, size_bytes INTEGER, lun_id INTEGER, UNIQUE (cluster, svm, volume, name));
CREATE INDEX ontap_luns_lun ON ontap_luns(lun_id);
-- linkTridentEconomy looks LUNs up by name and by volume once per Trident PV:
-- without these the build scans every ONTAP LUN per PV (16 s at twice the site).
CREATE INDEX ontap_luns_name ON ontap_luns(name);
CREATE INDEX ontap_luns_volume ON ontap_luns(volume);
-- NetApp ONTAP FC LIFs (array target ports), from Harvest's fc_lif_labels (schema 12).
CREATE TABLE ontap_lifs (wwpn TEXT PRIMARY KEY, cluster TEXT NOT NULL, svm TEXT NOT NULL, name TEXT NOT NULL,
  home_node TEXT, home_port TEXT, state TEXT, node TEXT, port TEXT) WITHOUT ROWID; -- node, port: where the LIF is now (readers check the column)
-- NetApp initiator groups with their protocol (fcp, iscsi, mixed), one row per initiator
-- (a WWPN in colon form or an IQN), from Harvest's igroup_labels. Added without a schema
-- bump: readers check for the table (Snapshot.igroups).
CREATE TABLE ontap_igroups (cluster TEXT NOT NULL, svm TEXT NOT NULL, igroup TEXT NOT NULL, protocol TEXT NOT NULL, initiator TEXT NOT NULL);
CREATE INDEX ontap_igroups_init ON ontap_igroups(initiator);
CREATE INDEX ontap_igroups_svm ON ontap_igroups(cluster, svm);
-- NetApp LUN maps with their reporting nodes (Selective LUN Map), one row per node, from
-- SANset's lun_map template (lun_map_labels). No schema bump: readers check for the table.
CREATE TABLE ontap_lun_maps (cluster TEXT NOT NULL, svm TEXT NOT NULL, volume TEXT NOT NULL, lun TEXT NOT NULL, igroup TEXT NOT NULL, node TEXT NOT NULL);
-- NetApp NVMe namespaces (NVMe/FC, NVMe/TCP) from Harvest's namespace_labels; each also has an
-- ontap_luns row. form: which candidate eui id matched the ESXi device. No schema bump: readers check the table.
CREATE TABLE ontap_namespaces (cluster TEXT NOT NULL, svm TEXT NOT NULL, volume TEXT NOT NULL, name TEXT NOT NULL,
  uuid TEXT, nsid TEXT, subsystem TEXT, form TEXT, lun_id INTEGER);
CREATE INDEX ontap_namespaces_lun ON ontap_namespaces(lun_id);
CREATE INDEX ontap_lun_maps_lun ON ontap_lun_maps(cluster, svm, volume, lun);
-- OpenShift persistent volumes, linked to the LUN (or PowerFlex volume) behind them.
CREATE TABLE ocp_clusters (name TEXT PRIMARY KEY, collected TEXT NOT NULL);
-- OpenShift clusters that do not count as read in this build: configured but
-- no inventory, or an inventory older than OCPMaxAge (schema 13). While any
-- is listed, nothing is "safe" on OpenShift's word.
CREATE TABLE ocp_unread (name TEXT PRIMARY KEY, why TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE ocp_pvs (
  id INTEGER PRIMARY KEY, cluster TEXT NOT NULL, name TEXT NOT NULL, claim TEXT, storage_class TEXT, driver TEXT,
  size_bytes INTEGER, phase TEXT, lun_id INTEGER, pflex_volume INTEGER, pods INTEGER NOT NULL, handle TEXT,
  ontap_volume TEXT, protocol TEXT, ontap_lun TEXT, UNIQUE (cluster, name));
CREATE INDEX ocp_pvs_lun ON ocp_pvs(lun_id);
CREATE INDEX ocp_pvs_pflex ON ocp_pvs(pflex_volume);
CREATE INDEX ocp_pvs_ontap ON ocp_pvs(ontap_volume);
CREATE TABLE ocp_pods (pv INTEGER NOT NULL, pod TEXT NOT NULL, PRIMARY KEY (pv, pod)) WITHOUT ROWID;
-- Data problems found while building (dangling names, conflicts, stale RDMs).
CREATE TABLE issues (kind TEXT NOT NULL, vc TEXT, object TEXT NOT NULL, detail TEXT NOT NULL);
` + vastSchema + nvmeSchema + unreadSchema + changesSchema + checksSchema + versionsSchema + configsSchema + sitesSchema + `
-- place: where the object lives (vCenter, array, cluster), shown with the hit.
CREATE VIRTUAL TABLE search USING fts5(kind UNINDEXED, ref UNINDEXED, name, extra, place UNINDEXED, tokenize = 'unicode61 tokenchars ''-_.:''');
`

// Stats summarises one build.
type Stats struct {
	VCenters, Hosts, HBAs, VMs, Datastores, LUNs, HostLUNs, Paths, Issues int
	// PFSDCHostLUNs: host-volume pairs taken from PowerFlex SDC mappings (sdcHostLUNs).
	PFSDCHostLUNs                                   int
	Switches, Logins, Zones                         int
	PowerMaxVolumes, PowerMaxLinked                 int
	PFVolumes, PFMatched                            int
	PVs, PVsMatched, PVsONTAP                       int
	ONTAPLUNs, ONTAPLinked, ONTAPLIFs               int
	ONTAPNoNAA                                      int // NetApp LUNs without a serial (KindNoNAA rows)
	VASTVolumes, VASTLinked, VASTPVs, VASTPVsLinked int // VAST block volumes, and those linked to a host's eui.* device
	ONTAPNamespaces, ONTAPNSLinked                  int // NVMe namespaces, and those linked to an ESXi eui.* device
	NVMeCtrls, NVMePaths, PowerMaxNVMe              int // ESXi NVMe controllers, their namespace paths, PowerMax devices linked to an NVMe namespace
	VHBAs                                           int
	Changes                                         int // changes recorded against the previous snapshot
	ChangesTook                                     time.Duration
	Duration                                        time.Duration
	SHA256                                          string
}

// Build writes a complete topology.db at path: it builds a temp file next to
// it, then renames it over the old one so readers never see a half file. It
// also writes path+".sha256" for replicas to verify the download.
// Inputs from collectors other than kuparashit may be empty: the paths then stop at the HBA.
func Build(ctx context.Context, path string, exports []*kuparashit.Export, in Inputs) (Stats, error) {
	t0 := time.Now()
	// A temp name unique to this pod and process: two collectors sharing
	// one volume (a leader change overlap) must not write the same file.
	tmp := atomicfile.TempPath(path)
	atomicfile.RemoveStale(path, time.Hour)
	// The change history continues from the previous snapshot only when it
	// can be read and has a schema this build knows. A corrupt file or one
	// from a newer version (after a rollback) starts the history afresh.
	prev := ""
	if _, err := os.Stat(path); err == nil {
		if v, err := FileSchema(path); err != nil || v > SchemaVersion || v <= 0 {
			slog.Warn("topology: previous snapshot unreadable, building without history", "schema", v, "err", err)
		} else if n, _ := FileVCenters(path); n == 0 && len(exports) > 0 {
			// The first VMware inventory after a start without one (the
			// kuparashit API did not answer at first): every VM, host and
			// LUN would show as "added". History starts here instead.
			slog.Info("topology: first vCenter inventory, change history starts now")
		} else {
			prev = path
		}
	}
	st, err := build(ctx, tmp, exports, in, prev)
	if err != nil {
		_ = os.Remove(tmp)
		return st, err
	}
	// Any later failure (disk full while syncing or writing the checksum)
	// removes the temp file too: its name is unique per build, so each
	// failed try left a full-size file on the disk that was already full.
	built := false
	defer func() {
		if !built {
			_ = os.Remove(tmp)
		}
	}()
	if err := syncFile(tmp); err != nil {
		return st, err
	}
	sum, err := fileSHA256(tmp)
	if err != nil {
		return st, err
	}
	// The checksum file and the db change together under swapMu, so a
	// download (OpenSnapshot) never pairs one build's file with another's sum.
	swapMu.Lock()
	oldSum, oldErr := os.ReadFile(path + ".sha256")
	err = writeAtomic(path+".sha256", []byte(sum+"  "+filepath.Base(path)+"\n"))
	if err == nil {
		err = os.Rename(tmp, path)
		if err != nil {
			// The old db stays: put its checksum back, or replicas would
			// refuse every download (old file, new sum) until the next build.
			if oldErr == nil {
				_ = writeAtomic(path+".sha256", oldSum)
			} else {
				_ = os.Remove(path + ".sha256")
			}
		}
	}
	swapMu.Unlock()
	if err != nil {
		return st, err
	}
	built = true // renamed: nothing left to remove
	if err := syncDir(filepath.Dir(path)); err != nil {
		return st, err
	}
	st.SHA256 = sum
	st.Duration = time.Since(t0)
	return st, nil
}

// BuildInPlace writes the snapshot straight to path, with no temporary file,
// checksum or rename. Only for the browser demo (cmd/sanset-wasm), whose
// in-memory file system has none of those.
func BuildInPlace(ctx context.Context, path string, exports []*kuparashit.Export, in Inputs) (Stats, error) {
	t0 := time.Now()
	st, err := build(ctx, path, exports, in, "")
	st.Duration = time.Since(t0)
	return st, err
}

// Inputs are the saved inventories of the other collectors.
type Inputs struct {
	Fabric    []*mds.Inventory
	PowerFlex []*powerflex.Inventory
	OpenShift []*ocp.Inventory
	UCS       []*ucs.Inventory
	PowerMax  []*unisphere.Inventory
	VAST      []*vast.Inventory
	ONTAP     *ontap.Inventory // from Harvest; nil when there is none
	// EMS are the saved ONTAP EMS events (Harvest). They go to the change
	// history only and are not part of Key: a new event never forces a build.
	EMS []ontap.Event
	// VCEvents are the saved vCenter events of the vcenter sources
	// (reconfigurations, vMotions). Change history only, not part of Key,
	// like EMS: they show at the next build.
	VCEvents []*vcevents.File
	// MinQueueDepth is the device queue depth floor for the mp_queue_depth
	// check (collector.min_queue_depth; 0 = DefaultMinQueueDepth).
	MinQueueDepth int
	// VSphere: thresholds of the datastore and ESXi config-max checks (config vsphere.*, vsphere.go).
	VSphere VSphereLimits
	// Configs are the kept daily running-config copies of the switches.
	Configs []*mds.ConfigHistory
	// PortMonitor: reference overrides for the port-monitor audit
	// (collector.port_monitor, docs/port-monitor.md).
	PortMonitor config.PortMonitor
	// OCPExpected are the configured OpenShift sources. Each must have a
	// fresh inventory before a device counts as not used by OpenShift.
	OCPExpected []string
	// MDSExpected are the configured MDS switches. One with no saved
	// inventory leaves the logins of its HBAs unknown: they are not
	// reported "not logged in to any polled switch".
	MDSExpected []string
	// VSANFabrics: mds.vsan_fabrics per switch (switch -> VSAN -> A|B) for a
	// switch that carries both fabrics, one per VSAN (vsanfabric.go).
	VSANFabrics map[string]map[int]string
	// PowerMaxExpected and PowerFlexExpected are the configured Unisphere
	// and PowerFlex sources. One with no readable inventory (never read,
	// deleted or corrupt) is recorded as unread (issue inventory_unread, meta
	// MetaUnreadInventories): its objects are unknown, not absent.
	PowerMaxExpected  []string
	PowerFlexExpected []string
	// Sites give each object its data center (nil: no sites). VCSource is
	// the kuparashit source's name, the source of every vCenter.
	Sites    SiteRules
	VCSource string
	// At is the build time recorded in the snapshot (zero: now). Only the
	// demo sets it, to build a history of past snapshots.
	At time.Time
}

// MetaUnreadVCenters is the meta key listing vCenters whose export could
// not be read (comma separated, empty when all were read).
const MetaUnreadVCenters = "vcenters_unread"

// MetaUnreadSwitches lists the configured MDS switches never read (or read
// with no logins), comma separated. A window on a switch, port, array or FI
// is then judged with part of the fabric missing (impactStale says so).
const MetaUnreadSwitches = "switches_unread"

// LoadInputs reads the inventories the collectors saved in dir. A missing dir gives empty inputs.
func LoadInputs(dir string) (Inputs, error) {
	var in Inputs
	var err error
	if in.Fabric, err = mds.LoadDir(dir); err != nil {
		return in, err
	}
	if in.PowerFlex, err = powerflex.LoadDir(dir); err != nil {
		return in, err
	}
	if in.OpenShift, err = ocp.LoadDir(dir); err != nil {
		return in, err
	}
	if in.UCS, err = ucs.LoadDir(dir); err != nil {
		return in, err
	}
	if in.PowerMax, err = unisphere.LoadDir(dir); err != nil {
		return in, err
	}
	if in.VAST, err = vast.LoadDir(dir); err != nil {
		return in, err
	}
	if in.Configs, err = mds.LoadConfigs(dir); err != nil {
		return in, err
	}
	if in.ONTAP, err = ontap.Load(dir); err != nil {
		// A broken Harvest inventory file loses the NetApp side only, until
		// the hourly ONTAP job saves it again; every other source still builds.
		sources.Problem("ontap", "harvest", "inventory_unreadable", fmt.Sprintf("%v: NetApp left out of the topology until the next hourly save", err))
		in.ONTAP = nil
	}
	if f, err := ontap.LoadEvents(dir); err == nil && f != nil {
		in.EMS = f.Events
	} // a broken events file only loses the events
	in.VCEvents = vcevents.LoadAll(dir)
	return in, nil
}

// Only keeps the inventories of the named sources (the configured ones), so
// the files a removed source left behind no longer show in the topology.
// ONTAP comes from Harvest, not from a SANset source, and is kept.
func (in Inputs) Only(sources map[string]bool) Inputs {
	out := in
	out.Fabric = keep(in.Fabric, func(x *mds.Inventory) string { return x.Switch }, sources)
	out.Configs = keep(in.Configs, func(x *mds.ConfigHistory) string { return x.Switch }, sources)
	out.PowerFlex = keep(in.PowerFlex, func(x *powerflex.Inventory) string { return x.Name }, sources)
	out.OpenShift = keep(in.OpenShift, func(x *ocp.Inventory) string { return x.Cluster }, sources)
	out.PowerMax = keep(in.PowerMax, func(x *unisphere.Inventory) string { return x.Source }, sources)
	out.VAST = keep(in.VAST, func(x *vast.Inventory) string { return x.Name }, sources)
	out.VCEvents = keep(in.VCEvents, func(x *vcevents.File) string { return x.Source }, sources)
	out.UCS = keep(in.UCS, func(x *ucs.Inventory) string {
		if x.Source != "" {
			return x.Source
		}
		return x.Domain
	}, sources)
	return out
}

func keep[T any](in []T, name func(T) string, sources map[string]bool) []T {
	var out []T
	for _, x := range in {
		if sources[name(x)] {
			out = append(out, x)
		}
	}
	return out
}

// Key identifies the inputs' content, to skip rebuilds when nothing changed.
func (in Inputs) Key() string {
	k := ""
	for _, f := range in.Fabric {
		k += "mds/" + f.Switch + ":" + f.Hash() + ";"
	}
	for _, p := range in.PowerFlex {
		k += "powerflex/" + p.Name + ":" + p.Hash() + ";"
	}
	for _, o := range in.OpenShift {
		k += "ocp/" + o.Cluster + ":" + o.Hash() + ";"
	}
	for _, u := range in.UCS {
		k += "ucs/" + u.Domain + ":" + u.Hash() + ";"
		if u.Stale { // the FI page shows "stale since": rebuild when it starts or ends
			k += "ucs-stale/" + u.Domain + ":" + u.StaleSince.UTC().Format(time.RFC3339) + ";"
		}
	}
	for _, u := range in.PowerMax {
		k += "powermax/" + u.Source + ":" + u.Hash() + ";"
	}
	for _, v := range in.VAST {
		k += "vast/" + v.Name + ":" + v.Hash() + ";"
	}
	if in.ONTAP != nil {
		k += "ontap:" + in.ONTAP.Hash() + ";"
	}
	k += mds.ConfigsKey(in.Configs)
	if in.VSphere != (VSphereLimits{}) { // a changed threshold changes the checks: rebuild
		k += fmt.Sprintf("vsphere:%v;", in.VSphere)
	}
	if in.Sites != nil {
		k += "sites:" + in.Sites.Key() + ">" + in.VCSource + ";"
	}
	// A cluster added, removed or gone stale changes the verdicts: rebuild.
	k += "ocp-expected:" + strings.Join(in.OCPExpected, ",") + ";"
	for _, u := range in.ocpUnread(time.Now()) {
		k += "ocp-unread:" + u[0] + ";"
	}
	// A switch that goes stale or is still unread changes which login and
	// zoneset copy count: rebuild.
	for _, n := range in.mdsUnread() {
		k += "mds-unread:" + n + ";"
	}
	for _, n := range in.inventoriesUnread() {
		k += "inv-unread:" + n + ";"
	}
	for _, f := range in.Fabric {
		if mdsStale(f, time.Now()) {
			k += "mds-stale:" + f.Switch + ";"
		}
	}
	return k
}

// OCPMaxAge: an OpenShift inventory older than this at build time does not
// count as read. The collector reads each cluster hourly.
const OCPMaxAge = 3 * time.Hour

// ocpUnread lists the OpenShift clusters that do not count as read at time
// at, as {name, why}, sorted by name: configured but no inventory, or an
// inventory older than OCPMaxAge.
func (in Inputs) ocpUnread(at time.Time) [][2]string {
	read := map[string]time.Time{}
	for _, o := range in.OpenShift {
		read[o.Cluster] = o.Collected
	}
	var out [][2]string
	seen := map[string]bool{}
	for _, n := range in.OCPExpected {
		if _, ok := read[n]; !ok && !seen[n] {
			seen[n] = true
			out = append(out, [2]string{n, "not read"})
		}
	}
	for n, t := range read {
		if at.Sub(t) > OCPMaxAge {
			out = append(out, [2]string{n, "last read " + t.Local().Format("2006-01-02 15:04 MST")})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// MDSMaxAge: a switch inventory older than this at build time is stale
// (the switch has not answered for hours; its collector reads hourly). Its
// logins are kept (an HBA is not called logged out because its switch is
// unreachable), but a fresh switch's login of the same WWPN wins (the HBA
// moved) and its zoneset copy gives way to a fresher one.
const MDSMaxAge = 3 * time.Hour

func mdsStale(inv *mds.Inventory, at time.Time) bool {
	return !inv.Collected.IsZero() && at.Sub(inv.Collected) > MDSMaxAge
}

// zonesAt is when inv's zones were read (Collected for files saved before ZonesAt).
func zonesAt(inv *mds.Inventory) time.Time {
	if !inv.ZonesAt.IsZero() {
		return inv.ZonesAt
	}
	return inv.Collected
}

// mdsUnread lists the configured switches with no saved inventory, sorted, and the switches whose
// inventory holds up F ports but no login at all (the fabric-login read failed: its ports are known,
// who is logged in is not, so no HBA may be called "not logged in" or on one fabric while it is out).
func (in Inputs) mdsUnread() []string {
	have := map[string]bool{}
	var out []string
	for _, f := range in.Fabric {
		have[f.Switch] = true
		if f.FlogiState == "" && len(f.Logins) == 0 && slices.ContainsFunc(f.Ports, func(p mds.Port) bool {
			return strings.EqualFold(p.State, "up") && strings.EqualFold(p.Mode, "F")
		}) && !slices.Contains(out, f.Switch) {
			out = append(out, f.Switch)
		}
	}
	for _, n := range in.MDSExpected {
		if !have[n] && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// build writes the snapshot to file. prev, if set, is the snapshot it
// replaces: the change history is carried over and extended from it.
func build(ctx context.Context, file string, exports []*kuparashit.Export, in Inputs, prev string) (st Stats, err error) {
	exports = withoutExcluded(exports, in) // Settings > NetApp (netapp_exclude.go)
	in, pfShared := qualifyPFSystems(in)   // same PowerFlex system name at two sites (samesys.go)
	in, ucsShared := qualifyUCSDomains(in) // same UCS domain name on two Centrals (samesys.go)
	at := in.At
	if at.IsZero() {
		at = time.Now()
	}
	db, err := sql.Open("sqlite", "file:"+file+"?_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)&_pragma=foreign_keys(OFF)")
	if err != nil {
		return st, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return st, fmt.Errorf("schema: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()
	w := &writer{tx: tx, ctx: ctx, stmts: map[string]*sql.Stmt{}}
	defer w.close()
	w.pfShared(pfShared)
	w.ucsShared(ucsShared)

	// An export that did not parse and has no good copy is left out, but
	// recorded: while any vCenter is unread, no LUN is called safe to remove.
	var unread []string
	read := make([]*kuparashit.Export, 0, len(exports))
	for _, e := range exports {
		if e.Unread {
			unread = append(unread, e.VC)
			msg := "export did not parse"
			if len(e.Problems) > 0 {
				msg = e.Problems[0]
			}
			w.issue("vcenter_unread", e.VC, filepath.Base(e.File), msg)
			continue
		}
		read = append(read, e)
	}
	exports = read
	exports, joined := mergeSameVC(exports)
	for _, j := range joined {
		w.issue("vcenter_split_export", j.VC, j.Files, j.Note)
	}
	recordPartial(w, exports)
	sort.Strings(unread)
	w.exec("INSERT INTO meta(key,value) VALUES(?,?)", MetaUnreadVCenters, strings.Join(unread, ","))
	w.exec("INSERT INTO meta(key,value) VALUES(?,?)", MetaUnreadSwitches, strings.Join(in.mdsUnread(), ","))

	// Stable order so two builds from the same input give the same ids.
	sort.Slice(exports, func(i, j int) bool { return exports[i].VC < exports[j].VC })
	sdcOn := sdcDeviceHosts(exports, in.PowerFlex) // before the control devices are dropped
	exports = dropSDCDevices(exports, in.PowerFlex)
	exports = canonPFDevices(exports, in.PowerFlex)
	luns := kuparashit.Classify(exports)

	lunID := make(map[string]int64, len(luns))
	for i, naa := range sortedKeys(luns) {
		l := luns[naa]
		id := int64(i + 1)
		lunID[naa] = id
		w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,?,?,?,?)",
			id, naa, l.Kind, boolInt(l.RDMNoHosts), len(l.Hosts), len(l.Datastores), len(l.RDMVMs))
		st.LUNs++ // its search row is written last (searchRows), with its array
		if l.Kind == kuparashit.KindConflict {
			w.issue("lun_conflict", "", naa, "LUN is both a datastore and an RDM")
		}
		if l.RDMNoHosts {
			w.issue("rdm_no_hosts", "", naa, "RDM that no host sees (stale)")
		}
	}

	hostID := map[kuparashit.Ref]int64{}
	dsID := map[kuparashit.Ref]int64{}
	hostWWPNs := map[int64][]string{}
	hostName := map[int64]Ref{}
	hostSees := map[int64]map[int64]bool{}
	var nextHost, nextDS, nextVM int64
	mpID := map[kuparashit.PathInfo]int64{}

	for vcIdx, e := range exports {
		vcID := int64(vcIdx + 1)
		w.exec("INSERT INTO vcenters(id,name,snapshot_hash,multi_ds) VALUES(?,?,?,?)", vcID, e.VC, e.Hash, boolInt(e.MultiDatastore()))
		w.search("vcenter", e.VC, e.VC, "")
		st.VCenters++

		// Each ESXi cluster once, so a cluster name finds its VM list (not one host of it).
		seenCl := map[string]bool{}
		for _, name := range sortedKeys(e.ESX) {
			if c := e.ESX[name].Cluster; c != "" && !seenCl[c] {
				seenCl[c] = true
				w.searchAt("cluster", "/o/vm-cluster?cluster="+url.QueryEscape(c)+"&vc="+url.QueryEscape(e.VC), c, "", e.VC)
			}
		}
		for _, name := range sortedKeys(e.ESX) {
			h := e.ESX[name]
			nextHost++
			id := nextHost
			hostID[kuparashit.Ref{VC: e.VC, Name: name}] = id
			w.exec("INSERT INTO hosts(id,vc_id,name,cluster,fi,url,luns_sig) VALUES(?,?,?,?,?,?,?)", id, vcID, name, h.Cluster, h.FI, webURL(h.URL), sig(h.LUNs))
			w.searchAt("host", ref(e.VC, name), name, strings.Join(append(append([]string{h.Cluster, h.FI}, h.PWWNs...), bareWWPNs(h.PWWNs)...), " "), e.VC)
			st.Hosts++
			for _, p := range h.PWWNs {
				w.exec("INSERT INTO hbas(wwpn,host_id) VALUES(?,?)", p, id)
				st.HBAs++
			}
			if h.Down != "" {
				w.exec("INSERT INTO host_down(host_id,why) VALUES(?,?)", id, h.Down)
			}
			hostWWPNs[id] = h.PWWNs
			hostName[id] = Ref{e.VC, name}
			for _, b := range h.HBAs {
				if b.WWPN != "" {
					w.exec("INSERT OR IGNORE INTO hba_info(wwpn,host_id,model,driver,firmware) VALUES(?,?,?,?,?)", b.WWPN, id, b.Model, b.Driver, b.Firmware)
				}
			}
			for i, it := range h.ITs {
				var tn any // NULL: the export does not say
				if it.Target != nil {
					tn = *it.Target
				}
				w.exec("INSERT INTO esx_its(host_id,idx,hba,hba_wwpn,target_wwpn,target_wwnn,active,standby,dead,target) VALUES(?,?,?,?,?,?,?,?,?,?)",
					id, i, it.HBA, it.HBAWWPN, it.TargetWWPN, it.TargetWWNN, it.Active, it.Standby, it.Dead, tn)
			}
			sees := make(map[int64]bool, len(h.LUNs))
			for i, n := range h.LUNs {
				if sees[lunID[n]] {
					// The same device twice (a direct vCenter read gives eui.X
					// where kuparashit gives X, canonPFDevices made both eui.X):
					// the first record stands.
					continue
				}
				var mp any
				if p := h.PathOf(i); p.Known() {
					pid, ok := mpID[p]
					if !ok {
						pid = int64(len(mpID) + 1)
						mpID[p] = pid
						w.exec("INSERT INTO mp_profiles(id,psp,satp,rr_iops,qdepth,paths,active,standby,dead) VALUES(?,?,?,?,?,?,?,?,?)", pid,
							nullable(p.PSP()), nullable(p.SATP()), nonNeg(int(p.RRIOPS)), nonNeg(int(p.QueueDepth)), nonNeg(p.TotalPaths()),
							nonNeg(int(p.Active)), nonNeg(int(p.Standby)), nonNeg(int(p.Dead)))
						if it := p.IT(); it != "" {
							w.exec("INSERT INTO mp_its(mp,it) VALUES(?,?)", pid, it)
						}
					}
					mp = pid
				}
				w.exec("INSERT INTO host_luns(lun_id,host_id,mp) VALUES(?,?,?)", lunID[n], id, mp)
				sees[lunID[n]] = true
				st.HostLUNs++
			}
			hostSees[id] = sees
		}

		for _, name := range sortedKeys(e.DS) {
			d := e.DS[name]
			nextDS++
			dsID[kuparashit.Ref{VC: e.VC, Name: name}] = nextDS
			w.exec("INSERT INTO datastores(id,vc_id,name,naa,ds_cluster,size_bytes,url,not_san) VALUES(?,?,?,?,?,?,?,?)",
				nextDS, vcID, name, nullable(d.NAA), d.Cluster, int64(d.Size), webURL(d.URL), d.NotSAN)
			text := d.Cluster
			for _, n := range d.Devices() {
				w.exec("INSERT OR IGNORE INTO ds_devices(naa,ds_id) VALUES(?,?)", n, nextDS)
				text += " " + n + " " + bareID(n)
			}
			w.searchAt("datastore", ref(e.VC, name), name, text, e.VC)
			st.Datastores++
			switch {
			case d.NotSAN != "":
				// NFS or vSAN: no SAN device, nothing to map. Not a data problem.
			case d.NAA == "":
				w.issue("datastore_without_naa", e.VC, name, "datastore has no naa")
			}
		}

		for _, name := range sortedKeys(e.VMs) {
			v := e.VMs[name]
			nextVM++
			vmID := nextVM
			hid, okH := hostID[kuparashit.Ref{VC: e.VC, Name: v.Hostname}]
			did, okD := dsID[kuparashit.Ref{VC: e.VC, Name: v.Datastore}]
			if !okH {
				w.issue("vm_unknown_host", e.VC, name, fmt.Sprintf("host %q not in export", v.Hostname))
			}
			if v.Datastore != "" && !okD {
				w.issue("vm_unknown_datastore", e.VC, name, fmt.Sprintf("datastore %q not in export", v.Datastore))
			}
			cluster := ""
			if okH {
				cluster = e.ESX[v.Hostname].Cluster
			}
			w.exec("INSERT INTO vms(id,vc_id,name,host_id,datastore_id,url,cluster,host_name,ds_name,rdm_sig) VALUES(?,?,?,?,?,?,?,?,?,?)",
				vmID, vcID, name, nullID(hid, okH), nullID(did, okD), webURL(v.URL), cluster, v.Hostname, v.Datastore, sig(v.NAAs))
			w.searchAt("vm", ref(e.VC, name), name, v.Hostname+" "+v.Datastore+" "+strings.Join(v.NAAs, " "), e.VC)
			st.VMs++
			rdmSeen := make(map[int64]bool, len(v.NAAs))
			for _, n := range v.NAAs {
				// One row per device: two spellings of one device (eui.X from a
				// direct vCenter read, X from kuparashit) end as one id, and a
				// second INSERT failed the whole build (UNIQUE, SQLite 1555).
				if id, ok := lunID[n]; ok && !rdmSeen[id] {
					rdmSeen[id] = true
					w.exec("INSERT INTO vm_rdms(vm_id,lun_id) VALUES(?,?)", vmID, id)
				}
			}
			// Every datastore the export names (home first): each device gets paths.
			var dsNAAs []string
			for i, dn := range v.AllDatastores() {
				id, ok := dsID[kuparashit.Ref{VC: e.VC, Name: dn}]
				if !ok {
					if i > 0 {
						w.issue("vm_unknown_datastore", e.VC, name, fmt.Sprintf("datastore %q not in export", dn))
					}
					continue
				}
				w.exec("INSERT OR IGNORE INTO vm_datastores(vm_id,ds_id,home) VALUES(?,?,?)", vmID, id, boolInt(i == 0))
				for _, naa := range e.DS[dn].Devices() { // every extent
					if !slices.Contains(dsNAAs, naa) {
						dsNAAs = append(dsNAAs, naa)
					}
				}
			}

			if !okH {
				continue // no host, no path
			}
			type dev struct{ naa, via string }
			var devs []dev
			for _, dn := range dsNAAs {
				devs = append(devs, dev{dn, "datastore"})
			}
			for _, n := range v.NAAs {
				devs = append(devs, dev{n, "rdm"})
			}
			for _, d := range devs {
				sees := hostSees[hid][lunID[d.naa]]
				if !sees {
					w.issue("path_host_blind", e.VC, name, fmt.Sprintf("host %s does not see %s (%s)", v.Hostname, d.naa, d.via))
				}
				for _, p := range hostWWPNs[hid] {
					w.exec("INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun) VALUES(?,?,?,?,?,?)",
						vmID, lunID[d.naa], d.via, hid, p, boolInt(sees))
					st.Paths++
				}
			}
		}
	}

	buildNVMe(w, &st, exports, hostID, lunID)
	swSite := switchSites(in, hostWWPNs, hostName)
	fm := resolveVSANFabrics(in.Fabric, in.UCS, in.VSANFabrics, swSite)
	buildFabric(w, &st, in.Fabric, fm, hostWWPNs, hostName, swSite, at, in.mdsUnread())
	buildConfigs(w, in.Configs, in.Fabric)
	buildUCS(w, &st, in.UCS)
	matchNoWWPNVHBAs(w, in.UCS)
	inferVHBAs(w)
	vsanTrunks(w)
	if !flogiKnown(in.Fabric) {
		loginUnknownBehindFIs(w)
	}
	resolveShortSerials(w, in.PowerMax, in.OpenShift, lunID)
	addOpenShiftDevices(w, &st, in.OpenShift, lunID)
	in.PowerMax = freshestArrays(in.PowerMax)
	markStaleInventories(w, in, at)
	markUnreadInventories(w, in)
	arrayOnly := addArrayOnlyDevices(w, &st, in.PowerMax, lunID)
	buildPowerMax(w, &st, in.PowerMax, lunID, arrayOnly)
	pfRows := buildPowerFlex(w, &st, in.PowerFlex, lunID)
	sdcHostLUNs(w, &st, in.PowerFlex, pfRows, sdcOn, hostID, newOCPNodeIndex(in.OpenShift))
	ipLanes(w, &st)
	buildOpenShift(w, &st, in.OpenShift, lunID, pfRows)
	buildOCPNodes(w, in.OpenShift) // node paths, multipath, attachments, fencing (ocpnodes.go)
	for _, u := range in.ocpUnread(at) {
		w.exec("INSERT INTO ocp_unread(name,why) VALUES(?,?)", u[0], u[1])
	}
	buildONTAP(w, &st, in.ONTAP, lunID)
	buildVAST(w, &st, in.VAST, lunID)
	ethernetLanes(w, &st) // after the igroups and the masking are in
	vastLanes(w)          // NVMe/TCP: no fabric
	nvmeLanes(w, &st)     // ESXi NVMe controllers: TCP lanes without HBA, FC on the controllers' HBAs
	linkVASTPVs(w, &st)   // VAST CSI PVs to their volume, view and quota
	buildUnread(w, in, lunID)
	linkTridentEconomy(w)
	w.exec(`INSERT OR IGNORE INTO initiators(wwpn) SELECT wwpn FROM hbas UNION
SELECT wwpn FROM (SELECT wwpn FROM ucs_vhbas UNION SELECT wwpn FROM pmax_ig_wwpns)
WHERE wwpn NOT IN (SELECT wwpn FROM pmax_ports UNION SELECT wwpn FROM ontap_lifs)`)
	markFabrics(w, fm) // after ipLanes (PowerFlex lanes use no fabric), the array ports and the ONTAP LIFs
	markOpenShiftUse(w)
	addCounts(w)
	addSites(w, exports, in)
	addLUNText(w)
	searchRows(w)
	nvmeSearch(w)
	w.minQD = in.MinQueueDepth
	buildVersions(w, exports, in)
	buildVSphere(w, exports, in.VSphere)
	buildPortMonitor(w, in.Configs, in.Fabric, in.PortMonitor) // after addSites: twins within a site
	buildZoneSmart(w, in.Fabric, fm, in.Configs)               // smart zoning per VSAN, fcalias database and their checks (zones_smart.go)
	zoneMask(w)                                                // zoned vs masked per host, array and fabric (zonemask.go), read by its checks
	// SRDF modes, MDM, SDS and disk states for the Dell checks (dell_extras.go).
	buildDellExtras(w, in)
	runChecks(w, at.UTC().Format(time.RFC3339))

	st.Issues = w.issues

	for k, v := range map[string]string{
		"schema_version": fmt.Sprint(SchemaVersion),
		"built_at":       at.UTC().Format(time.RFC3339),
	} {
		w.exec("INSERT INTO meta(key,value) VALUES(?,?)", k, v)
	}
	if w.err != nil {
		return st, w.err
	}
	if err = tx.Commit(); err != nil {
		return st, err
	}
	tc := time.Now()
	if st.Changes, err = recordChanges(ctx, db, prev, at, in.EMS, in.VCEvents); err != nil && prev != "" {
		// The previous snapshot could not be compared (corrupt, odd schema):
		// keep the new build and start the history from here.
		slog.Warn("topology: change history not carried over", "err", err)
		for _, q := range []string{"DELETE FROM change_refs", "DELETE FROM changes"} {
			if _, err = db.ExecContext(ctx, q); err != nil {
				return st, err
			}
		}
		st.Changes, err = recordChanges(ctx, db, "", at, in.EMS, in.VCEvents)
	}
	if err != nil {
		return st, err
	}
	nc, err := addConfigChanges(ctx, db)
	if err != nil {
		return st, fmt.Errorf("config changes: %w", err)
	}
	st.Changes += nc
	st.ChangesTook = time.Since(tc)
	for _, q := range []string{"INSERT INTO search(search) VALUES('optimize')", "ANALYZE", "PRAGMA journal_mode=DELETE"} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return st, fmt.Errorf("%s: %w", q, err)
		}
	}
	return st, nil
}

// writer keeps prepared statements and the first error, so the build reads as a list of inserts.
type writer struct {
	tx     *sql.Tx
	ctx    context.Context
	stmts  map[string]*sql.Stmt
	err    error
	issues int
	minQD  int // queue depth floor for mp_queue_depth (Inputs.MinQueueDepth)
}

// nonNeg is n, or NULL when it is negative (not given).
func nonNeg(n int) any {
	if n < 0 {
		return nil
	}
	return n
}

func (w *writer) exec(q string, args ...any) {
	if w.err != nil {
		return
	}
	s, ok := w.stmts[q]
	if !ok {
		s, w.err = w.tx.PrepareContext(w.ctx, q)
		if w.err != nil {
			return
		}
		w.stmts[q] = s
	}
	if _, err := s.ExecContext(w.ctx, args...); err != nil {
		w.err = fmt.Errorf("%s: %w", q, err)
	}
}

func (w *writer) search(kind, ref, name, extra string) {
	w.searchAt(kind, ref, name, extra, "")
}

// searchAt adds a search row with where the object lives (place).
func (w *writer) searchAt(kind, ref, name, extra, place string) {
	if kind != "lun" {
		if p := nameParts(name); p != "" {
			extra += " " + p
		}
	}
	w.exec("INSERT INTO search(kind,ref,name,extra,place) VALUES(?,?,?,?,?)", kind, ref, name, extra, place)
}

// nameParts are the words inside a name joined by "-", "_" or "."
// ("prd-sql-001" -> "sql 001"), so a search for "sql" finds it: the index
// keeps such a name as one word, and search matches the start of a word. The
// first part is left out (the name itself starts with it), and so are short
// numbers ("01" would match half the estate).
func nameParts(name string) string {
	var out []string
	for _, f := range strings.Fields(name) {
		ps := strings.FieldsFunc(f, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
		for i, p := range ps {
			if i > 0 && utf8.RuneCountInString(p) >= 2 && (len(p) >= 3 || strings.IndexFunc(p, unicode.IsLetter) >= 0) {
				out = append(out, p)
			}
		}
	}
	return strings.Join(out, " ")
}

func (w *writer) issue(kind, vc, object, detail string) {
	w.exec("INSERT INTO issues(kind,vc,object,detail) VALUES(?,?,?,?)", kind, vc, object, detail)
	w.issues++
}

func (w *writer) close() {
	for _, s := range w.stmts {
		s.Close()
	}
}

func ref(vc, name string) string { return vc + "/" + name }

// sig is a short digest of a set of names (order does not matter).
func sig(names []string) string {
	if len(names) == 0 {
		return ""
	}
	s := append([]string(nil), names...)
	sort.Strings(s)
	h := sha256.New()
	for _, n := range s {
		io.WriteString(h, n)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullID(id int64, ok bool) any {
	if !ok {
		return nil
	}
	return id
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeAtomic(path string, b []byte) error {
	return atomicfile.WriteFile(path, b, 0o644)
}

// syncFile flushes a file to disk, so a crash after the rename cannot leave
// a renamed but empty or torn file.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncDir flushes a directory entry (the rename itself).
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// RepairChecksum settles path and path+".sha256" at collector start. After a
// crash between Build's two renames the checksum is one build's and the file
// another's; a file damaged on disk no longer matches its checksum either.
// When they differ, a file SQLite finds intact gets a new checksum
// (repaired); a damaged one is removed with its checksum (removed), so the
// collector builds at once instead of serving it. No snapshot is not an error.
func RepairChecksum(path string) (repaired, removed bool, err error) {
	swapMu.Lock()
	defer swapMu.Unlock()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return false, false, err
	}
	if b, err := os.ReadFile(path + ".sha256"); err == nil && len(b) >= 64 && string(b[:64]) == sum {
		return false, false, nil
	}
	if err := quickCheck(path); err != nil {
		slog.Warn("topology: saved snapshot is damaged; removing it", "err", err)
		os.Remove(path + ".sha256")
		return false, true, os.Remove(path)
	}
	return true, false, writeAtomic(path+".sha256", []byte(sum+"  "+filepath.Base(path)+"\n"))
}

// quickCheck runs SQLite's quick_check on the file (read only).
func quickCheck(path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRow("PRAGMA quick_check(1)").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return errors.New("quick_check: " + res)
	}
	return nil
}

// swapMu orders the snapshot swap in Build against OpenSnapshot.
var swapMu sync.RWMutex

// OpenSnapshot opens the snapshot file at path for serving, with its
// checksum, both from the same build.
func OpenSnapshot(path string) (*os.File, string, error) {
	swapMu.RLock()
	defer swapMu.RUnlock()
	sum, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return nil, "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	return f, string(sum[:min(64, len(sum))]), nil
}

// SnapshotIntact reports whether the snapshot at path matches its .sha256
// file. A crash between the two renames of Build, or a damaged disk, leaves
// a pair that never matches: every API download would fail its checksum
// until the next build.
func SnapshotIntact(path string) bool {
	f, sum, err := OpenSnapshot(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == sum
}

// FileSchema reads the schema version recorded in a snapshot file.
func FileSchema(path string) (int, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='schema_version'").Scan(&v); err != nil {
		return 0, err
	}
	return atoi(v), nil
}

// FileVCenters counts the vCenters in a saved topology file (an error when
// there is no readable file).
func FileVCenters(path string) (int, error) {
	if _, err := os.Stat(path); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int
	err = db.QueryRow("SELECT count(*) FROM vcenters").Scan(&n)
	return n, err
}

// Ref names an object inside one vCenter.
type Ref struct{ VC, Name string }

// buildFabric loads the MDS inventories and flags host HBAs the fabric does
// not know. Zones are keyed by fabric+VSAN+name, so reading the same zoneset
// from several switches of one fabric stores it once.
//
// With sites, every site has its own fabrics A and B: the fabric of a login,
// zone or alias is site + letter (fabricDom), so the same zone name, FCID or
// alias at two sites never mixes.
func buildFabric(w *writer, st *Stats, fabric []*mds.Inventory, fm *fabricMap, hostWWPNs map[int64][]string, hostName map[int64]Ref, swSite map[string]string, at time.Time, unread []string) {
	if len(fabric) == 0 {
		return
	}
	// One spelling per port: the switch's "show interface" name (portnames.go).
	fabric = canonPorts(fabric)
	sort.Slice(fabric, func(i, j int) bool { return fabric[i].Switch < fabric[j].Switch })
	loggedIn := map[string]string{} // wwpn -> fabric (of its hop)
	// hop: the one login per WWPN that paths and impact follow. A WWPN seen
	// on two switches (an HBA moved while its old switch is unreachable and
	// keeps its last FLOGI list) follows the fresh switch; else the first
	// by switch and port.
	type hopT struct {
		fabric, sw, port string
		stale            bool
	}
	hop := map[string]hopT{}
	var hopOrder []string
	zoned := map[string]bool{}
	zonesRead := map[string]bool{} // fabric -> some switch reported its zoneset
	zoneID := map[string]int64{}
	// Zone members by fcid resolve through the FLOGI database of the same
	// fabric and VSAN; fabric-port (fwwn) members through the switch port
	// with that WWN: every WWPN logged in on it.
	byFCID := map[string]string{}      // fabric/vsan/fcid -> wwpn
	byFCIDAny := map[string][]string{} // fabric/fcid -> wwpns (zone VSAN not given)
	byPortWWN := map[string][]string{} // port wwn -> wwpns logged in on it
	// Interface members ("interface fc1/5 swwn X"): the logins on that port
	// of the switch whose WWN is X. Device-alias members: the fabric's
	// device-alias database (the same on every switch of a fabric).
	bySwitchPort := map[string][]string{} // switch wwn/port -> wwpns
	aliases := map[string]string{}        // fabric/alias -> wwpn
	byDomainPort := map[string][]string{} // fabric/vsan/domain/port -> wwpns (FCID domain of the login)
	// The fabric of a row is the fabric of its VSAN (vsanfabric.go): one
	// letter for most switches, two on a switch that carries both fabrics.
	letter := func(inv *mds.Inventory, vsan int) string { return fm.of(inv.Switch, vsan) }
	dom := func(inv *mds.Inventory, vsan int) string { return fabricDom(swSite[inv.Switch], letter(inv, vsan)) }
	// A fabric letter whose switches sit at two sites (one zoneset spread
	// over both sites, as the simulator has it; whether the real site does
	// is not decided here): a zone read at one site may name a switch
	// (domain-id), an FCID or an alias only the other site's switches
	// know. xs keeps those by letter and site; a lookup that finds nothing
	// in the zone's own site takes the answer when exactly one other site
	// has one.
	xs := newCrossSite()
	// loginVSANs: the VSANs each WWPN is logged in on, per fabric. A zone
	// of VSAN 10 does not zone a WWPN logged in only on VSAN 20.
	loginVSANs := map[string][]int{} // fabric/wwpn -> vsans
	for _, inv := range fabric {
		w.exec("INSERT INTO switches(name,fabric,collected,zones_read,analytics_ports,analytics_note,site,flogi_state,flogi_why) VALUES(?,?,?,?,?,?,?,?,?)", inv.Switch, fm.switchLabel(inv.Switch), inv.Collected.UTC().Format(time.RFC3339), boolInt(inv.ZonesRead), strings.Join(inv.AnalyticsPorts, " "), inv.AnalyticsNote, swSite[inv.Switch], inv.FlogiState, inv.FlogiWhy)
		st.Switches++
		perPort := map[string]int{}
		seenPortLogin := map[string]bool{}
		portWWN := map[string]string{}
		for _, p := range inv.Ports {
			if p.PortWWN != "" {
				portWWN[p.Name] = p.PortWWN
			}
		}
		for _, l := range inv.Logins {
			lf := letter(inv, l.VSAN)
			fd := dom(inv, l.VSAN)
			w.exec("INSERT OR IGNORE INTO fabric_logins(wwpn,switch,fabric,port,vsan,fcid) VALUES(?,?,?,?,?,?)", l.WWPN, inv.Switch, lf, l.Port, l.VSAN, l.FCID)
			if h, ok := hop[l.WWPN]; !ok || h.stale && !mdsStale(inv, at) {
				if !ok {
					hopOrder = append(hopOrder, l.WWPN)
				}
				hop[l.WWPN] = hopT{lf, inv.Switch, l.Port, mdsStale(inv, at)}
				loggedIn[l.WWPN] = fd
			}
			// A WWPN on a TF trunk logs in once per VSAN (an FI's own
			// login): the port's count is of distinct WWPNs.
			if pk := l.Port + "\x00" + l.WWPN; !seenPortLogin[pk] {
				seenPortLogin[pk] = true
				perPort[l.Port]++
			}
			st.Logins++
			if k := fd + "/" + l.WWPN; !slices.Contains(loginVSANs[k], l.VSAN) {
				loginVSANs[k] = append(loginVSANs[k], l.VSAN)
			}
			if l.FCID != "" {
				byFCID[fmt.Sprintf("%s/%d/%s", fd, l.VSAN, l.FCID)] = l.WWPN
				xs.add("fcid", fmt.Sprintf("%s/%d/%s", lf, l.VSAN, l.FCID), swSite[inv.Switch], l.WWPN)
				k := fd + "/" + l.FCID
				if !slices.Contains(byFCIDAny[k], l.WWPN) {
					byFCIDAny[k] = append(byFCIDAny[k], l.WWPN)
				}
			}
			if pw := portWWN[l.Port]; pw != "" {
				byPortWWN[pw] = append(byPortWWN[pw], l.WWPN) // port WWNs are unique worldwide: no site or fabric needed
			}
			if d := mds.FCIDDomain(l.FCID); d > 0 { // "interface fc1/5 domain-id 10" zone members
				k := fmt.Sprintf("%s/%d/%d/%s", fd, l.VSAN, d, zonePort(l.Port))
				byDomainPort[k] = append(byDomainPort[k], l.WWPN)
				xs.add("dom", fmt.Sprintf("%s/%d/%d/%s", lf, l.VSAN, d, zonePort(l.Port)), swSite[inv.Switch], l.WWPN)
			}
			if inv.SwitchWWN != "" {
				k := inv.SwitchWWN + "/" + zonePort(l.Port) // switch WWNs are unique worldwide too
				bySwitchPort[k] = append(bySwitchPort[k], l.WWPN)
			}
		}
		// The device-alias database is the switch's, for all its VSANs: on
		// a switch that carries both fabrics it serves both.
		for _, lf := range fm.letters(inv.Switch) {
			fd := fabricDom(swSite[inv.Switch], lf)
			for a, ww := range inv.Aliases {
				aliases[fd+"/"+a] = ww
				xs.add("alias", lf+"/"+a, swSite[inv.Switch], ww)
				w.exec("INSERT OR IGNORE INTO device_aliases(site,fabric,name,wwpn) VALUES(?,?,?,?)", swSite[inv.Switch], lf, a, ww)
			}
		}
		for _, p := range inv.Ports {
			w.exec("INSERT OR IGNORE INTO switch_ports(switch,port,vsan,state,mode,speed,port_wwn,logins) VALUES(?,?,?,?,?,?,?,?)",
				inv.Switch, p.Name, p.VSAN, p.State, p.Mode, p.Speed, nullable(p.PortWWN), perPort[p.Name])
			if p.TrunkKnown {
				w.exec("INSERT OR IGNORE INTO mds_trunk_vsans(switch,port,up) VALUES(?,?,?)", inv.Switch, p.Name, intList(p.TrunkUp))
			}
		}
		for _, pc := range inv.PortChannels {
			for _, m := range pc.Members {
				w.exec("INSERT OR IGNORE INTO port_channel_members(switch,channel,member,state) VALUES(?,?,?,?)", inv.Switch, pc.Name, m.Port, nullable(m.State))
			}
		}
		if inv.ZonesRead {
			for _, lf := range fm.letters(inv.Switch) {
				zonesRead[fabricDom(swSite[inv.Switch], lf)] = true
			}
		}
	}
	writeVSANFabrics(w, fabric, fm, swSite)
	buildISLs(w, fabric)
	// The active zoneset is fabric-wide (per VSAN): any switch's copy will
	// do, and the freshest wins. A switch whose zone read keeps failing (or
	// that is unreachable) keeps an old copy: its version of a zone gives
	// way to a fresher one, and a zone only it still lists is dropped when
	// a copy of that VSAN at least MDSMaxAge newer no longer has it (the zone
	// was deleted). Copies read within MDSMaxAge of each other are merged
	// (a segmented fabric has two zonesets).
	zoneLetter := map[string]bool{} // letter/vsan/name: zones counted once over sites
	// addMembers stores the members of zone id. A member logged in on this
	// fabric, but only on VSANs other than the one it is zoned in (vsanOf),
	// is not zoned by it: the zone lists it as such (zone_refs kind "vsan",
	// no WWPN) and the count is returned.
	addMembers := func(id int64, fd string, members []string, vsanOf func(string) int) int {
		bad := 0
		seen := map[string]bool{}
		for _, m := range members {
			if seen[m] {
				continue
			}
			seen[m] = true
			v := vsanOf(m)
			if vs := loginVSANs[fd+"/"+m]; v > 0 && len(vs) > 0 && !slices.Contains(vs, v) {
				bad++
				w.exec("INSERT INTO zone_refs(zone_id,kind,given,wwpn) VALUES(?,?,?,?)", id, "vsan",
					fmt.Sprintf("%s (zoned in VSAN %d, logged in on VSAN %s)", m, v, joinInts(vs)), "")
				continue
			}
			w.exec("INSERT OR IGNORE INTO zone_members(wwpn,zone_id) VALUES(?,?)", m, id)
			zoned[m] = true
		}
		return bad
	}
	zinv := slices.Clone(fabric)
	sort.SliceStable(zinv, func(i, j int) bool { return zonesAt(zinv[i]).After(zonesAt(zinv[j])) })
	newest := map[string]time.Time{} // fabric/vsan -> freshest zone read
	for _, inv := range zinv {
		for _, z := range inv.Zones {
			k := fmt.Sprintf("%s/%d", dom(inv, z.VSAN), z.VSAN)
			if t := zonesAt(inv); t.After(newest[k]) {
				newest[k] = t
			}
		}
	}
	zsm := newZoneSmart() // smart-zoning roles and fcalias names per zone (zones_smart.go)
	for _, inv := range zinv {
		for _, z := range inv.Zones {
			fd, zf := dom(inv, z.VSAN), letter(inv, z.VSAN)
			key := fmt.Sprintf("%s/%d/%s", fd, z.VSAN, z.Name)
			if _, dup := zoneID[key]; dup {
				continue
			}
			if n := newest[fmt.Sprintf("%s/%d", fd, z.VSAN)]; !zonesAt(inv).IsZero() && n.Sub(zonesAt(inv)) > MDSMaxAge {
				continue // only an old copy lists it: deleted since
			}
			id := int64(len(zoneID) + 1)
			zoneID[key] = id
			w.exec("INSERT INTO zones(id,fabric,vsan,zoneset,name,site) VALUES(?,?,?,?,?,?)", id, zf, z.VSAN, z.Zoneset, z.Name, swSite[inv.Switch])
			if lk := fmt.Sprintf("%s/%d/%s", zf, z.VSAN, z.Name); !zoneLetter[lk] { // the same zone at two sites counts once
				zoneLetter[lk] = true
				st.Zones++
			}
			site := swSite[inv.Switch]
			var members []string
			for _, m := range z.Members {
				if ws := byPortWWN[m]; len(ws) > 0 {
					members = append(members, ws...) // an fwwn member: the switch port's logins
					for _, x := range ws {
						w.exec("INSERT INTO zone_refs(zone_id,kind,given,wwpn) VALUES(?,?,?,?)", id, "fwwn", m, x)
					}
					continue
				}
				members = append(members, m)
			}
			unresolved := z.Unresolved
			byFCIDOf := func(f string) (string, bool) {
				if ww, ok := byFCID[fmt.Sprintf("%s/%d/%s", fd, z.VSAN, f)]; ok {
					return ww, true
				}
				if ws := byFCIDAny[fd+"/"+f]; z.VSAN == 0 && len(ws) == 1 {
					return ws[0], true
				}
				if ws := xs.get("fcid", fmt.Sprintf("%s/%d/%s", zf, z.VSAN, f), site); len(ws) == 1 {
					return ws[0], true
				}
				return "", false
			}
			for _, f := range z.FCIDs { // inventories saved before Refs
				ww, ok := byFCIDOf(f)
				if ok {
					members = append(members, ww)
					unresolved--
				}
				w.exec("INSERT INTO zone_refs(zone_id,kind,given,wwpn) VALUES(?,?,?,?)", id, "fcid", f, ww)
			}
			for _, r := range z.Refs {
				var got []string
				switch {
				case r.Port != "" && r.SWWN == "" && r.Domain > 0:
					// Not the reporting switch: the switch whose domain the logins' FCIDs carry.
					got = byDomainPort[fmt.Sprintf("%s/%d/%d/%s", fd, z.VSAN, r.Domain, zonePort(r.Port))]
					if len(got) == 0 {
						got = xs.get("dom", fmt.Sprintf("%s/%d/%d/%s", zf, z.VSAN, r.Domain, zonePort(r.Port)), site)
					}
				case r.Port != "":
					sw := r.SWWN
					if sw == "" {
						sw = inv.SwitchWWN // no swwn given: the switch that reported the zone
					}
					got = bySwitchPort[sw+"/"+zonePort(r.Port)]
				case r.Alias != "":
					if ww := aliases[fd+"/"+r.Alias]; ww != "" {
						got = []string{ww}
					} else if ws := xs.get("alias", zf+"/"+r.Alias, site); len(ws) == 1 {
						got = ws
					}
				}
				if len(got) == 0 && r.FCID != "" {
					if ww, ok := byFCIDOf(r.FCID); ok {
						got = []string{ww}
					}
				}
				if len(got) > 0 {
					members = append(members, got...)
					unresolved--
				}
				zsm.ref(id, r, got)
				kind, given := refGiven(r)
				if len(got) == 0 {
					w.exec("INSERT INTO zone_refs(zone_id,kind,given,wwpn) VALUES(?,?,?,?)", id, kind, given, "")
				}
				for _, x := range got {
					w.exec("INSERT INTO zone_refs(zone_id,kind,given,wwpn) VALUES(?,?,?,?)", id, kind, given, x)
				}
			}
			zsm.zone(id, z, members)
			if n := addMembers(id, fd, members, func(string) int { return z.VSAN }); n > 0 {
				w.issue("zone_vsan_mismatch", "", key, fmt.Sprintf("%d members logged in on another VSAN than the zone's VSAN %d: not zoned by it", n, z.VSAN))
			}
			if unresolved > 0 {
				w.issue("zone_member_unresolved", "", key, fmt.Sprintf("%d members without a pWWN (device-alias, fcid or interface that matches no login)", unresolved))
			}
		}
	}
	zsm.write(w)
	// IVR zones (docs/mds.md): members of several VSANs, each zoned in its
	// own VSAN. Stored as zones with no VSAN and zoneset "IVR <name>"; the
	// freshest switch's copy wins, as for the regular zoneset.
	// IVR zones are kept under the switch's (first) fabric.
	ivrDom := func(inv *mds.Inventory) string { return fabricDom(swSite[inv.Switch], fm.letters(inv.Switch)[0]) }
	newestIVR := map[string]time.Time{}
	for _, inv := range zinv {
		if t, fd := zonesAt(inv), ivrDom(inv); len(inv.IVRZones) > 0 && t.After(newestIVR[fd]) {
			newestIVR[fd] = t
		}
	}
	for _, inv := range zinv {
		fd, site, ivrL := ivrDom(inv), swSite[inv.Switch], fm.letters(inv.Switch)[0]
		if n := newestIVR[fd]; len(inv.IVRZones) > 0 && !zonesAt(inv).IsZero() && n.Sub(zonesAt(inv)) > MDSMaxAge {
			continue // an old copy: the fresh one rules
		}
		for _, z := range inv.IVRZones {
			key := fd + "/ivr/" + z.Name
			if _, dup := zoneID[key]; dup {
				continue
			}
			id := int64(len(zoneID) + 1)
			zoneID[key] = id
			w.exec("INSERT INTO zones(id,fabric,vsan,zoneset,name,site) VALUES(?,?,NULL,?,?,?)", id, ivrL, "IVR "+z.Zoneset, z.Name, site)
			if lk := ivrL + "/ivr/" + z.Name; !zoneLetter[lk] {
				zoneLetter[lk] = true
				st.Zones++
			}
			var members []string
			vsanOf := map[string]int{}
			unresolved := 0
			for _, m := range z.Members {
				ww := m.WWPN
				if ww == "" && m.Alias != "" {
					ww = aliases[fd+"/"+m.Alias]
					if ws := xs.get("alias", ivrL+"/"+m.Alias, site); ww == "" && len(ws) == 1 {
						ww = ws[0]
					}
					w.exec("INSERT INTO zone_refs(zone_id,kind,given,wwpn) VALUES(?,?,?,?)", id, "device-alias", m.Alias, ww)
				}
				if ww == "" {
					unresolved++
					continue
				}
				members = append(members, ww)
				vsanOf[ww] = m.VSAN
			}
			if n := addMembers(id, fd, members, func(w string) int { return vsanOf[w] }); n > 0 {
				w.issue("zone_vsan_mismatch", "", key, fmt.Sprintf("%d IVR members logged in on another VSAN than the one the IVR zone names: not zoned by it", n))
			}
			if unresolved > 0 {
				w.issue("zone_member_unresolved", "", key, fmt.Sprintf("%d IVR members without a pWWN (device-alias that matches no alias)", unresolved))
			}
		}
	}
	for _, ww := range hopOrder {
		h := hop[ww]
		w.exec("INSERT INTO wwpn_hop(wwpn,fabric,switch,port) VALUES(?,?,?,?)", ww, h.fabric, h.sw, h.port)
	}
	// Whether an HBA logged in nowhere is really logged out: not known while
	// a configured switch is unread, nor when only one fabric is polled.
	letters := map[string]bool{}
	for _, inv := range fabric {
		for _, f := range fm.letters(inv.Switch) {
			if f != "" {
				letters[f] = true
			}
		}
	}
	// A switch that has not answered for hours is as unread as one never
	// read: its saved FLOGI list cannot say who logged in since.
	var stale []string
	for _, inv := range fabric {
		if mdsStale(inv, at) {
			stale = append(stale, inv.Switch)
		}
	}
	// A switch that says its FLOGI was not read (mds.FlogiState: refused, NPV,
	// failed) is the fact; the guess from "no logins, ports up" is only for
	// old inventories without it (mdsUnread).
	var noFlogi []string
	for _, inv := range fabric {
		if inv.FlogiState != "" && inv.FlogiState != mds.FlogiRead {
			t := "switch " + inv.Switch + " (" + inv.FlogiState + ")"
			if inv.FlogiWhy != "" {
				t = "switch " + inv.Switch + " logins not read (" + inv.FlogiState + "): " + inv.FlogiWhy
			}
			noFlogi = append(noFlogi, t)
		}
	}
	why := ""
	switch {
	case len(noFlogi) > 0:
		why = strings.Join(noFlogi, "; ") + ": the HBA may log in there"
	case len(unread) > 0:
		why = "switch " + strings.Join(unread, ", ") + " not read yet: it may log in there"
	case len(stale) > 0:
		why = "switch " + strings.Join(stale, ", ") + " not answering: it may log in there"
	case len(letters) == 1:
		for f := range letters {
			why = "only fabric " + f + " is polled: it may log in to the other fabric"
		}
	}
	if why != "" {
		w.exec("INSERT INTO mds_logins_unknown(why) VALUES(?)", why)
	}
	ids := make([]int64, 0, len(hostWWPNs))
	for id := range hostWWPNs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	// A host in maintenance mode, disconnected or not responding has its HBAs logged out on purpose.
	down := map[int64]bool{}
	for _, r := range w.read("SELECT host_id FROM host_down", 1) {
		if n, err := strconv.ParseInt(r[0], 10, 64); err == nil {
			down[n] = true
		}
	}
	for _, id := range ids {
		h := hostName[id]
		for _, p := range hostWWPNs[id] {
			f, in := loggedIn[p]
			if !in && down[id] {
				continue
			}
			switch {
			case !in && why != "":
				w.issue("hba_login_unknown", h.VC, h.Name, fmt.Sprintf("HBA %s is not logged in to any switch SANset read; %s", p, why))
				w.exec("INSERT OR IGNORE INTO hba_login_unknown(wwpn,why) VALUES(?,?)", p, why)
			case !in:
				w.issue("hba_not_logged_in", h.VC, h.Name, fmt.Sprintf("HBA %s is not logged in to any polled switch", p))
			case zonesRead[f] && !zoned[p]:
				w.issue("hba_not_zoned", h.VC, h.Name, fmt.Sprintf("HBA %s is in no active zone", p))
			}
		}
	}
}

// ipLanes turns the per-HBA path rows of PowerFlex devices into one row per
// VM and device with WWPN "": the ESXi SDC reaches PowerFlex over IP, not
// through an HBA, so switch, FI and fabric impact and the single-fabric check
// must not count them. A device is PowerFlex as on the VM page (ipPaths): an
// eui. name, a PowerFlex volume, no PowerMax device. Hosts with no HBA get
// the row too. Runs after buildPowerFlex linked the volumes.
func ipLanes(w *writer, st *Stats) {
	for _, q := range []string{
		`CREATE TEMP TABLE pf_luns (id INTEGER PRIMARY KEY)`,
		`INSERT INTO pf_luns SELECT DISTINCT l.id FROM luns l JOIN pflex_volumes f ON f.lun_id = l.id
WHERE NOT EXISTS (SELECT 1 FROM pmax_volumes m WHERE m.lun_id = l.id)`,
		// A volume the system maps to no SDC says nothing about a host (powerflex_unmapped_in_use names
		// that); a host that lists other PowerFlex volumes is no proof of "does not see" for it, as an
		// export that leaves out eui. devices (or a null mapping on a 5.x system) is no evidence.
		`CREATE TEMP TABLE pf_nomap (id INTEGER PRIMARY KEY)`,
		`INSERT INTO pf_nomap SELECT DISTINCT f.lun_id FROM pflex_volumes f WHERE f.lun_id IN (SELECT id FROM pf_luns)
AND NOT EXISTS (SELECT 1 FROM pflex_maps m WHERE m.volume = f.id)`,
		`DELETE FROM vm_paths WHERE lun_id IN (SELECT id FROM pf_luns)`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT v.id, l.id, 'datastore', v.host_id, '', (EXISTS (SELECT 1 FROM host_luns hl WHERE hl.lun_id = l.id AND hl.host_id = v.host_id) OR (l.id IN (SELECT id FROM pf_nomap) AND EXISTS (SELECT 1 FROM host_luns h2 JOIN pf_luns f2 ON f2.id = h2.lun_id WHERE h2.host_id = v.host_id)))
FROM vm_datastores vd JOIN vms v ON v.id = vd.vm_id JOIN ds_devices dd ON dd.ds_id = vd.ds_id JOIN luns l ON l.naa = dd.naa
WHERE v.host_id IS NOT NULL AND l.id IN (SELECT id FROM pf_luns)`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT v.id, r.lun_id, 'rdm', v.host_id, '', (EXISTS (SELECT 1 FROM host_luns hl WHERE hl.lun_id = r.lun_id AND hl.host_id = v.host_id) OR (r.lun_id IN (SELECT id FROM pf_nomap) AND EXISTS (SELECT 1 FROM host_luns h2 JOIN pf_luns f2 ON f2.id = h2.lun_id WHERE h2.host_id = v.host_id)))
FROM vm_rdms r JOIN vms v ON v.id = r.vm_id
WHERE v.host_id IS NOT NULL AND r.lun_id IN (SELECT id FROM pf_luns)`,
		// The FC pass above judged these devices by the host LUN list
		// alone, before sdcHostLUNs added the SDC mappings: its "host does
		// not see" lines for them are said again from the IP lanes.
		`DELETE FROM issues WHERE kind = 'path_host_blind' AND EXISTS (SELECT 1 FROM pf_luns f JOIN luns l ON l.id = f.id
  WHERE instr(issues.detail, ' ' || l.naa || ' (') > 0)`,
		`INSERT INTO issues(kind,vc,object,detail) SELECT DISTINCT 'path_host_blind', c.name, v.name, 'host ' || h.name || ' does not see ' || l.naa || ' (' || p.via || ')'
FROM vm_paths p JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id JOIN hosts h ON h.id = p.host_id JOIN luns l ON l.id = p.lun_id
WHERE p.wwpn = '' AND p.host_sees_lun = 0 AND p.lun_id IN (SELECT id FROM pf_luns)`,
		`DROP TABLE pf_nomap`,
		`DROP TABLE pf_luns`,
	} {
		w.exec(q)
	}
	if w.err == nil {
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM vm_paths").Scan(&st.Paths)
	}
	if w.err == nil { // path_host_blind lines were taken back and said again
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM issues").Scan(&w.issues)
	}
}

// markFabrics counts, per VM, the fabrics its working lanes go through, and
// flags a VM whose storage reaches one fabric only: losing that fabric takes
// its disks away. Only when both fabrics were polled; otherwise every VM
// would look single-fabric.
func markFabrics(w *writer, fm *fabricMap) {
	seen := map[string]bool{}
	for sw := range fm.byName {
		for _, f := range fm.letters(sw) {
			seen[f] = true
		}
	}
	if len(seen) < 2 {
		return
	}
	// An HBA is "working" for a fabric when some array port it is zoned to can
	// serve it. Zoned to 4 ports of which 3 are down it still works; to ports
	// that are all down (logged in nowhere, or a LIF that is down) it does not.
	// Not judged while a switch is unread (its logins may be there).
	w.exec(`INSERT INTO hba_targets_down(wwpn)
WITH known(wwpn, live) AS (
    SELECT p.wwpn, h.wwpn IS NOT NULL FROM pmax_ports p LEFT JOIN wwpn_hop h ON h.wwpn = p.wwpn
    UNION ALL SELECT l.wwpn, h.wwpn IS NOT NULL AND lower(COALESCE(l.state, '')) IN ('', 'up', 'online') FROM ontap_lifs l LEFT JOIN wwpn_hop h ON h.wwpn = l.wwpn)
SELECT m1.wwpn FROM zone_members m1 JOIN wwpn_hop h ON h.wwpn = m1.wwpn JOIN hbas b ON b.wwpn = m1.wwpn
JOIN zone_members m2 ON m2.zone_id = m1.zone_id AND m2.wwpn != m1.wwpn JOIN known k ON k.wwpn = m2.wwpn
WHERE NOT EXISTS (SELECT 1 FROM mds_logins_unknown)
GROUP BY m1.wwpn HAVING max(k.live) = 0`)
	// Only VMs with an FC lane: a VM on PowerFlex alone uses no fabric (NULL, not 0 or 1).
	w.exec(`UPDATE vms SET fabrics = (SELECT count(DISTINCT h.fabric) FROM vm_paths p JOIN wwpn_hop h ON h.wwpn = p.wwpn
WHERE p.vm_id = vms.id AND p.host_sees_lun = 1 AND p.wwpn NOT IN (SELECT wwpn FROM hba_targets_down)) WHERE EXISTS (SELECT 1 FROM vm_paths p WHERE p.vm_id = vms.id AND p.wwpn != '')`)
	// A VM with a lane on an HBA whose login is not known (its switch is
	// unread) may well use the other fabric: not known, not one fabric.
	w.exec(`UPDATE vms SET fabrics = NULL WHERE fabrics = 1 AND EXISTS (SELECT 1 FROM vm_paths p
WHERE p.vm_id = vms.id AND p.host_sees_lun = 1 AND p.wwpn IN (SELECT wwpn FROM hba_login_unknown))`)
	w.exec(`INSERT INTO issues(kind,vc,object,detail)
SELECT 'single_fabric', c.name, v.name, 'every working path goes through fabric ' ||
  (SELECT min(h.fabric) FROM vm_paths p JOIN wwpn_hop h ON h.wwpn = p.wwpn WHERE p.vm_id = v.id AND p.host_sees_lun = 1
    AND p.wwpn NOT IN (SELECT wwpn FROM hba_targets_down)) ||
  ': if that fabric goes down, this VM loses its disks'
FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.fabrics = 1`)
	if w.err == nil {
		var n int
		if err := w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM issues WHERE kind = 'single_fabric'").Scan(&n); err != nil {
			w.err = err
		}
		w.issues += n
	}
}

// addCounts stores the per-row counts the list pages show, sort and filter
// on, so they read a column on an index instead of running a correlated
// subquery over every row (sorting 26k LUNs by VM count took ~0.5 s). Run
// last, after every table they count is complete. The indexes end in the
// name (or naa) so pages keep a stable order.
func addCounts(w *writer) {
	for _, q := range []string{
		"ALTER TABLE luns ADD COLUMN vm_count INTEGER NOT NULL DEFAULT 0",   // VMs whose path reaches the LUN
		"ALTER TABLE vms ADD COLUMN rdm_count INTEGER NOT NULL DEFAULT 0",   // RDMs
		"ALTER TABLE vms ADD COLUMN path_count INTEGER NOT NULL DEFAULT 0",  // vm_paths rows
		"ALTER TABLE vms ADD COLUMN problem INTEGER NOT NULL DEFAULT 0",     // no host, one fabric, or a blind path
		"ALTER TABLE hosts ADD COLUMN lun_count INTEGER NOT NULL DEFAULT 0", // devices the host sees
		"UPDATE luns SET vm_count = (SELECT count(DISTINCT p.vm_id) FROM vm_paths p WHERE p.lun_id = luns.id)",
		"UPDATE vms SET rdm_count = (SELECT count(*) FROM vm_rdms r WHERE r.vm_id = vms.id)",
		"UPDATE vms SET path_count = (SELECT count(*) FROM vm_paths p WHERE p.vm_id = vms.id)",
		`UPDATE vms SET problem = (host_id IS NULL OR COALESCE(fabrics, 0) = 1
  OR EXISTS (SELECT 1 FROM vm_paths p WHERE p.vm_id = vms.id AND p.host_sees_lun = 0))`,
		"UPDATE hosts SET lun_count = (SELECT count(*) FROM host_luns hl WHERE hl.host_id = hosts.id)",
		// What a LUN row shows and the list sorts on, worked out once here
		// rather than per LUN on every sorted list (57k devices at full scale).
		"ALTER TABLE luns ADD COLUMN pm_array TEXT NOT NULL DEFAULT ''",     // PowerMax array of its device
		"ALTER TABLE luns ADD COLUMN pm_group TEXT NOT NULL DEFAULT ''",     // first storage group of its device
		"ALTER TABLE luns ADD COLUMN size_bytes INTEGER NOT NULL DEFAULT 0", // datastore, else PowerMax or PowerFlex size
		"ALTER TABLE luns ADD COLUMN cluster TEXT NOT NULL DEFAULT ''",      // first compute cluster (by name) whose hosts see it
		"UPDATE luns AS l SET pm_array = " + lunArraySQL + ", pm_group = " + lunGroupSQL + ", size_bytes = " + lunSizeSQL,
		`UPDATE luns SET cluster = COALESCE((SELECT min(h.cluster) FROM host_luns hl JOIN hosts h ON h.id = hl.host_id
  WHERE hl.lun_id = luns.id AND COALESCE(h.cluster,'') != ''), '')`,
		"CREATE INDEX luns_size ON luns(size_bytes, naa)",
		"CREATE INDEX luns_group ON luns(pm_group, naa)",
		// Storage group -> hosts that see its devices (the neighbours page's shared ports).
		`CREATE TABLE pmax_sg_hosts (array TEXT NOT NULL, sg TEXT NOT NULL, host_id INTEGER NOT NULL,
  PRIMARY KEY (array, sg, host_id)) WITHOUT ROWID`,
		`INSERT INTO pmax_sg_hosts(array, sg, host_id) SELECT DISTINCT v.array, g.sg, hl.host_id FROM pmax_vol_sgs g
JOIN pmax_volumes v ON v.id = g.volume JOIN host_luns hl ON hl.lun_id = v.lun_id`,
		"CREATE INDEX luns_vm_count ON luns(vm_count, naa)",
		"CREATE INDEX luns_host_count ON luns(host_count, naa)",
		"CREATE INDEX vms_rdm_count ON vms(rdm_count, name)",
		"CREATE INDEX vms_problem ON vms(problem, name)",
		"CREATE INDEX hosts_lun_count ON hosts(lun_count, name)",
	} {
		w.exec(q)
	}
}

// KindOpenShift marks a device an OpenShift PV sits on and no datastore or
// RDM uses. ESXi hosts may still see it (a storage group shared with
// bare-metal nodes); it is never "unused".
const KindOpenShift = "openshift"

// KindNoHost marks a device that no ESXi host reports and no OpenShift PV
// sits on: a PowerMax device in no storage group or masked only to hosts
// SANset does not read, a NetApp LUN no ESXi host sees, a PowerFlex volume
// no ESXi host reports. Never "unused": other hosts may use it.
const KindNoHost = "no_host"

// markOpenShiftUse turns an "unused" LUN (hosts see it, no datastore or RDM)
// into an OpenShift one when a PV sits on it: the full simulation listed 265
// such LUNs as unused although OpenShift had data on them.
//
// A Trident ontap-san PV (iSCSI or FC) is linked by its FlexVol, not its
// LUN: Trident puts one LUN in a FlexVol named by the PV's internalName. Its
// LUN is OpenShift's too, or the device page and Reclaim would call it free.
func markOpenShiftUse(w *writer) {
	w.exec(`UPDATE luns SET kind = '` + KindOpenShift + `' WHERE kind IN ('` + kuparashit.KindUnused + `', '` + KindNoHost + `')
  AND (EXISTS (SELECT 1 FROM ocp_pvs o WHERE o.lun_id = luns.id) OR id IN (` + tridentLUNs + `))`)
}

// linkTridentEconomy links a Trident ontap-san-economy PV to its LUN. That
// driver puts many PVs' LUNs in one shared FlexVol (trident_lun_pool_...),
// and the PV's internalName is the LUN's name, not a FlexVol's, so
// tridentLUNs finds nothing and the LUN looked unused (offered on Reclaim).
// Trident names are unique (they carry the PV's UUID).
// It then sets the PV's real FlexVol (ontap_volume) from the LUN found, so
// latency by volume works; the LUN name stays in ontap_lun. A PV of unknown
// backend type whose internalName is no FlexVol but is a LUN name is treated
// the same.
func linkTridentEconomy(w *writer) {
	w.exec(tridentEconomySQL)
	w.exec(tridentEconomyVolSQL)
}

const tridentEconomyVolSQL = `UPDATE ocp_pvs SET ontap_lun = COALESCE(ontap_lun, ontap_volume),
  ontap_volume = COALESCE((SELECT n.volume FROM ontap_luns n WHERE n.lun_id = ocp_pvs.lun_id ORDER BY n.id LIMIT 1), ontap_volume)
WHERE lun_id IS NOT NULL AND COALESCE(protocol, '') != 'file'
  AND (ontap_lun IS NOT NULL OR (ontap_volume IS NOT NULL AND NOT EXISTS (SELECT 1 FROM ontap_luns m WHERE m.volume = ocp_pvs.ontap_volume)))`

// tridentEconomySQL runs two lookups per PV: by LUN name and by volume, each
// on its own index (ontap_luns_name, ontap_luns_volume).
const tridentEconomySQL = `UPDATE ocp_pvs SET lun_id = (SELECT n.lun_id FROM ontap_luns n WHERE n.name = COALESCE(ocp_pvs.ontap_lun, ocp_pvs.ontap_volume) AND n.lun_id IS NOT NULL ORDER BY n.id LIMIT 1)
WHERE lun_id IS NULL AND COALESCE(ontap_lun, ontap_volume) IS NOT NULL AND COALESCE(protocol, '') != 'file'
  AND NOT EXISTS (SELECT 1 FROM ontap_luns m WHERE m.volume = ocp_pvs.ontap_volume)`

// tridentLUNs selects the ids of the ONTAP LUNs in a FlexVol a Trident block
// PV names (ocp_pvs.ontap_volume). NFS PVs (protocol file) have no LUN.
const tridentLUNs = `SELECT n.lun_id FROM ontap_luns n JOIN ocp_pvs o ON o.ontap_volume = n.volume
  WHERE n.lun_id IS NOT NULL AND o.ontap_lun IS NULL AND COALESCE(o.protocol, '') != 'file'`

// addArrayOnlyDevices adds a LUN row for each PowerMax device that no ESXi
// host or OpenShift PV reports, so its device page opens and Reclaim lists the
// ones in no storage group. The full simulation had 854 such devices, invisible.
func addArrayOnlyDevices(w *writer, st *Stats, invs []*unisphere.Inventory, lunID map[string]int64) map[string]bool {
	var naas []string
	seen := map[string]bool{}
	var nvIx pmaxNVMeIndex // a device NVMe hosts see (nvme.go) is not array-only
	for _, inv := range invs {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if v.NAA == "" || seen[v.NAA] {
					continue
				}
				seen[v.NAA] = true
				if _, ok := lunID[v.NAA]; !ok {
					if nvIx == nil {
						nvIx = newPmaxNVMeIndex(lunID)
					}
					if _, form := pmaxNVMeLUN(v, a.Array, lunID, nvIx); form != "" {
						continue
					}
					naas = append(naas, v.NAA)
				}
			}
		}
	}
	sort.Strings(naas)
	next := int64(len(lunID))
	for _, naa := range naas {
		next++
		lunID[naa] = next
		w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", next, naa, KindNoHost)
		st.LUNs++
	}
	added := make(map[string]bool, len(naas))
	for _, n := range naas {
		added[n] = true
	}
	return added
}

// addOpenShiftDevices adds a LUN row for each device an OpenShift PV sits on
// (PowerMax CSI or static FC) that no ESXi host reports, so the PV links to
// its array, device and storage groups and the device page opens. The full
// simulation had 9,300 PowerMax PVs and none linked before this.
func addOpenShiftDevices(w *writer, st *Stats, clusters []*ocp.Inventory, lunID map[string]int64) {
	var naas []string
	seen := map[string]bool{}
	for _, inv := range clusters {
		for _, pv := range inv.PVs {
			if pv.NAA == "" || seen[pv.NAA] {
				continue
			}
			seen[pv.NAA] = true
			if _, ok := lunID[pv.NAA]; !ok {
				naas = append(naas, pv.NAA)
			}
		}
	}
	sort.Strings(naas)
	next := int64(len(lunID))
	for _, naa := range naas {
		next++
		lunID[naa] = next
		w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", next, naa, KindOpenShift)
		st.LUNs++
	}
}

// buildPowerMax stores each array's devices and storage groups and links a
// device to the LUN ESXi hosts report by its NAA (the effective WWN).
// arrayOnly are the devices no host reports (addArrayOnlyDevices): linked to
// their own LUN row, not counted as linked.
func buildPowerMax(w *writer, st *Stats, invs []*unisphere.Inventory, lunID map[string]int64, arrayOnly map[string]bool) {
	sort.Slice(invs, func(i, j int) bool { return invs[i].Source < invs[j].Source })
	id := int64(0)
	seen := map[string]int64{} // array/device -> row id: an array two Unisphere servers report is stored once
	var nvIx pmaxNVMeIndex     // NVMe namespaces by device id (nvme.go), built when first needed
	nvForms := map[string]int{}
	linkedVol := map[int64]bool{} // row ids linked to a LUN
	// Devices with their own identity first, then those that borrow another
	// device's (SRDF/Metro R2, migration target): where two devices share an
	// NAA, readers take the lowest row id, so the LUN's device is the one the
	// identity belongs to, not whichever array sorts first.
	for _, borrowed := range []bool{false, true} {
		for _, inv := range invs {
			for _, a := range inv.Arrays {
				for _, v := range a.Volumes {
					if v.Borrowed != borrowed {
						continue
					}
					if first, ok := seen[a.Array+"\x00"+v.ID]; ok {
						for _, sg := range v.SGs {
							w.exec("INSERT OR IGNORE INTO pmax_vol_sgs(volume,sg) VALUES(?,?)", first, sg)
						}
						// The extra server only fills what the first one lacks.
						w.exec("UPDATE pmax_volumes SET name=COALESCE(name,?), alloc_bytes=COALESCE(alloc_bytes,?), size_bytes=CASE WHEN size_bytes=0 THEN ? ELSE size_bytes END WHERE id=?",
							nullable(v.Name), v.AllocBytes, v.SizeBytes, first)
						// The NAA, and the LUN it names, the same way.
						if l, ok := lunID[v.NAA]; ok && v.NAA != "" && !linkedVol[first] {
							linkedVol[first] = true
							if !arrayOnly[v.NAA] {
								st.PowerMaxLinked++
							}
							w.exec("UPDATE pmax_volumes SET naa=COALESCE(naa,?), lun_id=COALESCE(lun_id,?) WHERE id=?", v.NAA, l, first)
						}
						continue
					}
					id++
					seen[a.Array+"\x00"+v.ID] = id
					var lun any
					if l, ok := lunID[v.NAA]; ok && v.NAA != "" {
						lun = l
						if !arrayOnly[v.NAA] {
							st.PowerMaxLinked++
						}
					} else if !borrowed {
						if nvIx == nil {
							nvIx = newPmaxNVMeIndex(lunID)
						}
						if l, form := pmaxNVMeLUN(v, a.Array, lunID, nvIx); form != "" {
							lun = l
							st.PowerMaxLinked++
							st.PowerMaxNVMe++
							nvForms[form]++
						}
					}
					linkedVol[id] = lun != nil
					w.exec("INSERT OR IGNORE INTO pmax_volumes(id,source,array,dev_id,name,naa,size_bytes,lun_id,alloc_bytes,sgs_sig) VALUES(?,?,?,?,?,?,?,?,?,?)",
						id, inv.Source, a.Array, v.ID, nullable(v.Name), nullable(v.NAA), v.SizeBytes, lun, v.AllocBytes, sig(v.SGs))
					for _, sg := range v.SGs {
						w.exec("INSERT OR IGNORE INTO pmax_vol_sgs(volume,sg) VALUES(?,?)", id, sg)
					}
					st.PowerMaxVolumes++
				}
			}
		}
	}
	if st.PowerMaxNVMe > 0 {
		w.issue("nvme_powermax", "", "", fmt.Sprintf("%d PowerMax devices linked to an ESXi NVMe namespace (by nguid %d, by device id and serial %d)",
			st.PowerMaxNVMe, nvForms["nguid"], nvForms["device id and serial"]))
	}
	// An array two servers report: the port list of any of them resolves the
	// port groups of all (the extra server may have read none).
	allPorts := map[string][]unisphere.Port{}
	for _, inv := range invs {
		for _, a := range inv.Arrays {
			allPorts[a.Array] = append(allPorts[a.Array], a.Ports...)
		}
	}
	for _, inv := range invs {
		for _, a := range inv.Arrays {
			for _, p := range a.Ports {
				w.exec("INSERT OR IGNORE INTO pmax_ports(wwpn,array,port) VALUES(?,?,?)", kuparashit.NormWWPN(p.WWPN), a.Array, p.ID)
			}
			a.Ports = allPorts[a.Array]
			buildMasking(w, a)
		}
	}
}

// buildMasking stores one array's masking views, port group ports (with the
// WWPN of each, from the array's port list) and initiator group WWPNs.
func buildMasking(w *writer, a unisphere.ArrayInventory) {
	if a.Masking == nil {
		return
	}
	w.exec("INSERT OR IGNORE INTO pmax_masking_read(array) VALUES(?)", a.Array)
	for _, v := range a.Masking.Views {
		w.exec("INSERT OR IGNORE INTO pmax_mviews(array,name,sg,pg,ig) VALUES(?,?,?,?,?)", a.Array, v.ID, v.SG, v.PG, v.IG)
	}
	wwpn := map[string]string{} // "FA-1D:4" and "1D:4" -> WWPN
	for _, p := range a.Ports {
		id := strings.ToUpper(p.ID)
		wwpn[id] = kuparashit.NormWWPN(p.WWPN)
		if _, short, ok := strings.Cut(id, "-"); ok {
			wwpn[short] = kuparashit.NormWWPN(p.WWPN)
		}
	}
	for _, pg := range a.Masking.PortGroups {
		ethernet := len(pg.Ports) > 0
		for _, port := range pg.Ports {
			p := strings.ToUpper(port)
			wv, ok := wwpn[p]
			if !ok {
				if _, short, cut := strings.Cut(p, "-"); cut {
					wv, ok = wwpn[short]
				}
			}
			ethernet = ethernet && !ok && ethernetPort(p, len(a.Ports) > 0)
			w.exec("INSERT INTO pmax_pg_ports(array,pg,port,wwpn) VALUES(?,?,?,?) ON CONFLICT(array,pg,port) DO UPDATE SET wwpn=COALESCE(wwpn,excluded.wwpn)", a.Array, pg.ID, port, nullable(map[bool]string{true: wv}[ok]))
		}
		if ethernet {
			w.exec("INSERT OR IGNORE INTO pmax_pg_ip(array,pg) VALUES(?,?)", a.Array, pg.ID)
		}
	}
	for _, ig := range a.Masking.Initiators {
		for _, x := range ig.WWPNs {
			w.exec("INSERT OR IGNORE INTO pmax_ig_wwpns(array,ig,wwpn) VALUES(?,?,?)", a.Array, ig.ID, kuparashit.NormWWPN(x))
		}
	}
}

// ethernetPort says a port group member is an iSCSI or NVMe/TCP port, not FC:
// its director emulation is SE (Ethernet; as PyU4V and Unisphere name the
// iSCSI and NVMe/TCP directors), or it is an OR port (PowerMax 2500/8500:
// one open-systems director for FC, iSCSI and NVMe/TCP modules) that the
// array's FC port list does not have (portsKnown: that list was read; a
// guess: Unisphere may spell an OR port's type in a field we do not read).
// Ports of FA and FN directors are FC, listed or not (the port list is
// capped per hour).
func ethernetPort(port string, portsKnown bool) bool {
	em, _, ok := strings.Cut(strings.ToUpper(port), "-")
	switch {
	case !ok:
		return false
	case em == "SE":
		return true
	case em == "OR":
		return portsKnown
	}
	return false
}

// buildPowerFlex stores volumes and SDC mappings and links each volume to the
// device ESXi hosts report, trying both orders of system id and volume id.
// It returns the row of each volume, keyed by "system id/volume id" and by bare
// volume id; a bare id two systems share is left out (it would pick one at random).
func buildPowerFlex(w *writer, st *Stats, pf []*powerflex.Inventory, lunID map[string]int64) map[string]pfRow {
	sort.Slice(pf, func(i, j int) bool { return pf[i].Name < pf[j].Name })
	rows := map[string]pfRow{}
	bare := map[string]int{} // bare volume id -> systems that have it
	tail := pfTailMatches(pf, lunID)
	var next int64
	for _, inv := range pf {
		sdc := map[string]powerflex.SDC{}
		for _, s := range inv.SDCs {
			sdc[s.ID] = s
		}
		sdcName := pfSDCNames(inv.SDCs)
		// The same name the collector labels the pool's metrics with
		// ("PD/pool" where a name repeats across protection domains).
		pool := inv.PoolLabels()
		buildPowerFlexNodes(w, inv)
		seenVol := make(map[string]bool, len(inv.Volumes))
		for _, v := range inv.Volumes {
			// The same volume twice (one bad answer) failed the whole build on
			// the table's unique key: the second copy is left out and reported.
			if seenVol[v.ID] {
				w.issue("duplicate_object", "", inv.Name+"/"+v.ID, "PowerFlex volume listed twice in the inventory: one kept")
				continue
			}
			seenVol[v.ID] = true
			next++
			var lun any
			ids := inv.DeviceIDs(v.ID)
			for _, id := range ids {
				if l, ok := lunID[id]; ok {
					lun = l
					st.PFMatched++
					break
				}
			}
			if lun == nil {
				// kuparashit may list the device as bare hex (no "eui."), which
				// NormNAA writes as naa.<hex>.
				for _, id := range ids {
					if l, ok := lunID["naa."+strings.TrimPrefix(id, "eui.")]; ok {
						lun = l
						st.PFMatched++
						break
					}
				}
			}
			if l, ok := tail[powerflex.Hex16(v.ID)]; lun == nil && ok {
				lun = l
				st.PFMatched++
			}
			if lun == nil {
				// No ESXi host reports it: give it a LUN row of its own, so
				// the LUN list (?array=system) and the device page show it.
				id := int64(len(lunID) + 1)
				lunID[ids[0]] = id
				w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", id, ids[0], KindNoHost)
				st.LUNs++
				lun = id
			}
			w.exec("INSERT INTO pflex_volumes(id,source,system,system_id,vol_id,name,pool,pool_id,size_bytes,type,snapshot,lun_id,sdc_count,alloc_bytes) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
				next, inv.Name, inv.System, strings.ToLower(inv.SystemID), v.ID, v.Name, pool[v.PoolID], v.PoolID, v.SizeInKb*1024, v.VolumeType, boolInt(v.IsSnapshot()), lun, max(len(v.SDCs), boolInt(v.AllSDCs)), v.AllocBytes)
			r := pfRow{id: next, lun: lun}
			rows[strings.ToLower(inv.SystemID)+"/"+strings.ToLower(v.ID)] = r
			rows[strings.ToLower(v.ID)] = r
			bare[strings.ToLower(v.ID)]++
			st.PFVolumes++
			if v.AllSDCs && len(v.SDCs) == 0 {
				// Mapped to every SDC, but no SDC was listed to expand to (list
				// unread or empty, NVMe hosts only): never "mapped to nothing".
				// No OS: the delete check says "check first".
				w.exec("INSERT OR IGNORE INTO pflex_maps(volume,sdc,ip,os) VALUES(?,?,?,?)", next, "all SDCs (map to all)", "", "")
			}
			for _, id := range v.SDCs {
				s := sdc[id]
				name := s.Name
				if n := sdcName[id]; n != "" {
					name = n // a name two SDCs share gets their ids
				}
				if name == "" {
					name = id
				}
				lim := v.Limits[id] // nil pointers: not known
				w.exec("INSERT OR IGNORE INTO pflex_maps(volume,sdc,ip,os,limit_iops,limit_mbps) VALUES(?,?,?,?,?,?)", next, name, s.IP, s.OS, lim.IOPS, lim.MBps)
			}
		}
	}
	unmappedInUse(w)
	for id, n := range bare {
		if n > 1 {
			delete(rows, id)
		}
	}
	return rows
}

// pfSDCNames is the name each SDC of one system is listed by in pflex_maps
// (keyed by volume and name): its name, or its id when it has none. A name
// two SDCs share (a stale SDC object of a reinstalled host, a host and an
// NVMe host entry, names differing only in blanks) gets " (id)" on each, so
// the second mapping is not dropped as a duplicate: losing a Linux SDC behind
// an ESXi one of the same name hid a non-VMware user from the delete check.
func pfSDCNames(sdcs []powerflex.SDC) map[string]string {
	n := map[string]int{}
	for _, s := range sdcs {
		n[strings.TrimSpace(s.Name)]++
	}
	out := make(map[string]string, len(sdcs))
	for _, s := range sdcs {
		name := strings.TrimSpace(s.Name)
		switch {
		case name == "":
			name = s.ID
		case n[name] > 1:
			name += " (" + s.ID + ")"
		}
		out[s.ID] = name
	}
	return out
}

// dropSDCDevices takes the PowerFlex SDC control device (eui.<system id><SDC
// id>, size 0, one per ESXi host running the SDC) out of the host LUN lists:
// it is no volume, and kept it would be one "unused LUN, unmask from 1 host"
// per ESXi host on Reclaim and the LUN list. Exports are shared with the
// loader's cache, so a changed one is a copy.
func dropSDCDevices(exports []*kuparashit.Export, pf []*powerflex.Inventory) []*kuparashit.Export {
	ghost := map[string]bool{}
	for _, inv := range pf {
		for _, id := range inv.SDCDeviceIDs() {
			ghost[id] = true
			ghost["naa."+id[4:]] = true // listed as bare hex, read as naa.
		}
	}
	if len(ghost) == 0 {
		return exports
	}
	for _, inv := range pf { // never drop a real volume's device
		for _, v := range inv.Volumes {
			for _, id := range inv.DeviceIDs(v.ID) {
				delete(ghost, id)
				delete(ghost, "naa."+id[4:])
			}
		}
	}
	out := make([]*kuparashit.Export, len(exports))
	for i, e := range exports {
		out[i] = e
		var esx map[string]kuparashit.Host
		for name, h := range e.ESX {
			if !slices.ContainsFunc(h.LUNs, func(n string) bool { return ghost[n] }) {
				continue
			}
			if esx == nil {
				esx = maps.Clone(e.ESX)
			}
			var luns []string
			var mp []kuparashit.PathInfo
			for j, n := range h.LUNs {
				if ghost[n] {
					continue
				}
				luns = append(luns, n)
				if j < len(h.MP) {
					mp = append(mp, h.MP[j])
				}
			}
			h.LUNs, h.MP = luns, mp
			if len(h.MP) == 0 {
				h.MP = nil
			}
			esx[name] = h
		}
		if esx != nil {
			c := *e
			c.ESX = esx
			out[i] = &c
		}
	}
	return out
}

// canonPFDevices writes a PowerFlex volume's device given as bare hex (which
// NormNAA reads as naa.<hex>) as its eui. id, in host lists, datastores and
// RDMs alike: one export script gives "eui.X" on the datastore and "X" in
// the host list, and the host then read as not seeing its own datastore
// (plus a second, "unused" LUN). Copies what it changes (shared exports).
func canonPFDevices(exports []*kuparashit.Export, pf []*powerflex.Inventory) []*kuparashit.Export {
	to := map[string]string{}
	for _, inv := range pf {
		for _, v := range inv.Volumes {
			for _, id := range inv.DeviceIDs(v.ID) {
				to["naa."+id[4:]] = id
			}
		}
	}
	// With no PowerFlex source loaded (or a volume it does not list) the eui.
	// form still shows in a direct vCenter read: bare 32 hex from kuparashit
	// is the same device, so it takes the eui. spelling too.
	euiHex := func(n string) {
		if h, ok := strings.CutPrefix(n, "eui."); ok && len(h) == 32 && isHex(h) {
			to["naa."+h] = n
		}
	}
	for _, e := range exports {
		for _, h := range e.ESX {
			for _, n := range h.LUNs {
				euiHex(n)
			}
		}
		for _, v := range e.VMs {
			for _, n := range v.NAAs {
				euiHex(n)
			}
		}
		for _, d := range e.DS {
			euiHex(d.NAA)
			for _, n := range d.Extents {
				euiHex(n)
			}
		}
	}
	if len(to) == 0 {
		return exports
	}
	fix := func(l []string) ([]string, bool) {
		i := slices.IndexFunc(l, func(n string) bool { _, ok := to[n]; return ok })
		if i < 0 {
			return l, false
		}
		out := slices.Clone(l)
		for j, n := range out {
			if c, ok := to[n]; ok {
				out[j] = c
			}
		}
		return out, true
	}
	// fixSet is fix for lists with no index alignment (RDMs, extents): a
	// device named both ways (kuparashit's X and a direct vCenter's eui.X,
	// joined by MergeDirect) is kept once.
	fixSet := func(l []string) ([]string, bool) {
		out, ok := fix(l)
		if !ok {
			return l, false
		}
		seen := make(map[string]bool, len(out))
		return slices.DeleteFunc(out, func(n string) bool {
			if seen[n] {
				return true
			}
			seen[n] = true
			return false
		}), true
	}
	out := make([]*kuparashit.Export, len(exports))
	for i, e := range exports {
		out[i] = e
		c := *e
		changed := false
		esxCloned := false
		for name, h := range e.ESX {
			if l, ok := fix(h.LUNs); ok {
				if !esxCloned {
					c.ESX, esxCloned = maps.Clone(e.ESX), true
				}
				h.LUNs = l
				c.ESX[name] = h
				changed = true
			}
		}
		vmCloned := false
		for name, v := range e.VMs {
			if l, ok := fixSet(v.NAAs); ok {
				if !vmCloned {
					c.VMs, vmCloned = maps.Clone(e.VMs), true
				}
				v.NAAs = l
				c.VMs[name] = v
				changed = true
			}
		}
		dsCloned := false
		for name, d := range e.DS {
			n, ok1 := to[d.NAA]
			x, ok2 := fixSet(d.Extents)
			if !ok1 && !ok2 {
				continue
			}
			if !dsCloned {
				c.DS, dsCloned = maps.Clone(e.DS), true
			}
			if ok1 {
				d.NAA = n
			}
			d.Extents = x
			c.DS[name] = d
			changed = true
		}
		if changed {
			out[i] = &c
		}
	}
	return out
}

// sdcDeviceHosts is, per SDC control device id (eui.<system id><SDC id>), the
// ESXi hosts that list it: that host runs that SDC. Read before
// dropSDCDevices takes the devices out of the host lists.
func sdcDeviceHosts(exports []*kuparashit.Export, pf []*powerflex.Inventory) map[string][]kuparashit.Ref {
	ghost := map[string]string{} // as listed -> eui. id
	for _, inv := range pf {
		for _, id := range inv.SDCDeviceIDs() {
			ghost[id] = id
			ghost["naa."+id[4:]] = id
		}
	}
	out := map[string][]kuparashit.Ref{}
	if len(ghost) == 0 {
		return out
	}
	for _, e := range exports {
		for name, h := range e.ESX {
			for _, n := range h.LUNs {
				if id, ok := ghost[n]; ok {
					out[id] = append(out[id], kuparashit.Ref{VC: e.VC, Name: name})
				}
			}
		}
	}
	return out
}

// sdcHostLUNs makes an ESXi host see the PowerFlex volumes mapped to its SDC,
// whatever its LUN list says. The ESXi SDC presents every volume mapped to it,
// but a kuparashit export may list a host's devices by naa only (no eui.), or
// spell the eui. id as bare hex (read as naa.<hex>): the VM then read "the host
// does not see the volume" on every PowerFlex disk. A host is the SDC that
// (1) shows the SDC's control device in its list, else (2) carries the SDC's
// name (whole or before the first dot, when only one host has it) or (3) is
// named by the SDC's IP. Also takes a host's naa.<hex> spelling of a linked
// Runs after buildPowerFlex, before ipLanes.
func sdcHostLUNs(w *writer, st *Stats, pf []*powerflex.Inventory, rows map[string]pfRow, sdcOn map[string][]kuparashit.Ref, hostID map[kuparashit.Ref]int64, nodes ocpNodeIndex) {
	// Host names: whole and short, lower case; a name two hosts share is no match.
	byName := map[string][]int64{}
	for r, id := range hostID {
		n := strings.ToLower(strings.TrimSpace(r.Name))
		byName[n] = append(byName[n], id)
		if i := strings.IndexByte(n, '.'); i > 0 && net.ParseIP(n) == nil {
			if s := n[:i]; s != n {
				byName["short:"+s] = append(byName["short:"+s], id)
			}
		}
	}
	one := func(k string) (int64, bool) {
		if ids := byName[k]; len(ids) == 1 {
			return ids[0], true
		}
		return 0, false
	}
	added := 0
	for _, inv := range pf {
		sdcHost := map[string]int64{}
		how := map[string]string{}
		var unmatched []string
		var esxi []string // SDC ids running on an ESXi host, for map-to-all volumes
		for _, s := range inv.SDCs {
			if s.ID == "" {
				continue
			}
			var hid int64
			var ok bool
			for _, r := range sdcOn["eui."+powerflex.Hex16(inv.SystemID)+powerflex.Hex16(s.ID)] {
				if hid, ok = hostID[r]; ok {
					how[s.ID] = "control device"
					break
				}
			}
			name := strings.ToLower(strings.TrimSpace(s.Name))
			if !ok && name != "" {
				how[s.ID] = "name"
				if hid, ok = one(name); !ok {
					short := name
					if i := strings.IndexByte(name, '.'); i > 0 && net.ParseIP(name) == nil {
						short = name[:i]
					}
					hid, ok = one("short:" + short)
				}
			}
			if !ok && s.IP != "" {
				how[s.ID] = "IP"
				hid, ok = one(strings.ToLower(strings.TrimSpace(s.IP)))
			}
			if !ok && name != "" {
				how[s.ID] = "name"
				// (4) a host name inside the SDC name ("sdc-esx-r01-02",
				// "ESX01_SDC"): exactly one host found among its parts.
				hid, ok = sdcNameParts(name, one)
			}
			if ok {
				sdcHost[s.ID] = hid
				esxi = append(esxi, s.ID)
			} else {
				unmatched = append(unmatched, s.ID)
			}
		}
		// (5) by the volumes mapped to it: the one host whose device list holds
		// clearly most of them (an RDM is mapped to few hosts, so it tells).
		if len(unmatched) > 0 {
			taken := map[int64]bool{}
			for _, h := range sdcHost {
				taken[h] = true
			}
			mapped := map[string][]any{}
			for _, v := range inv.Volumes {
				r, ok := rows[strings.ToLower(inv.SystemID)+"/"+strings.ToLower(v.ID)]
				if !ok || r.lun == nil {
					continue
				}
				for _, id := range v.SDCs {
					mapped[id] = append(mapped[id], r.lun)
				}
			}
			for _, id := range unmatched {
				if hid, ok := sdcByVolumes(w, mapped[id], taken); ok {
					how[id] = "mapped volumes"
					sdcHost[id] = hid
					taken[hid] = true
					esxi = append(esxi, id)
				}
			}
		}
		storeSDCs(w, inv, sdcHost, how, nodes)
		if len(sdcHost) == 0 {
			continue
		}
		for _, v := range inv.Volumes {
			r, ok := rows[strings.ToLower(inv.SystemID)+"/"+strings.ToLower(v.ID)]
			if !ok || r.lun == nil {
				continue
			}
			sdcs := v.SDCs
			if v.AllSDCs && len(sdcs) == 0 {
				sdcs = esxi
			}
			for _, id := range sdcs {
				if hid, ok := sdcHost[id]; ok {
					w.exec("INSERT OR IGNORE INTO host_luns(lun_id,host_id,mp) VALUES(?,?,NULL)", r.lun, hid)
					added++
				}
			}
		}
	}
	w.exec(`UPDATE luns SET host_count = (SELECT count(*) FROM host_luns hl WHERE hl.lun_id = luns.id)
WHERE id IN (SELECT lun_id FROM pflex_volumes WHERE lun_id IS NOT NULL)`)
	// A volume given a LUN row for want of an ESXi report, then found mapped to
	// ESXi SDCs: hosts see it, so it is "unused", never "No host" with 16 hosts.
	w.exec(`UPDATE luns SET kind = '` + kuparashit.KindUnused + `' WHERE kind = '` + KindNoHost + `' AND host_count > 0
AND id IN (SELECT lun_id FROM pflex_volumes WHERE lun_id IS NOT NULL)`)
	st.PFSDCHostLUNs = added
	if w.err == nil {
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM host_luns").Scan(&st.HostLUNs)
	}
}

// storeSDCs keeps every SDC of a system for the array page: addresses, GUID,
// state, version, the ESXi host it was matched to (and how) and the number of
// volumes mapped to it.
func storeSDCs(w *writer, inv *powerflex.Inventory, host map[string]int64, how map[string]string, nodes ocpNodeIndex) {
	vols := map[string]int{}
	for _, v := range inv.Volumes {
		for _, id := range v.SDCs {
			vols[id]++
		}
	}
	for _, s := range inv.SDCs {
		if s.ID == "" {
			continue
		}
		ips := s.IPs
		if len(ips) == 0 && s.IP != "" {
			ips = []string{s.IP}
		}
		var hid, oc, on any
		h := ""
		if id, ok := host[s.ID]; ok {
			hid, h = id, how[s.ID]
		} else if n, by, ok := nodes.match(s, ips); ok {
			oc, on, h = n[0], n[1], by
		}
		w.exec("INSERT OR IGNORE INTO pflex_sdcs(source,system,sdc_id,name,ips,guid,state,version,os,host_id,how,volumes,ocp_cluster,ocp_node) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
			inv.Name, inv.System, s.ID, cmp.Or(strings.TrimSpace(s.Name), s.ID), strings.Join(ips, ", "), s.GUID, s.State, s.Version, cmp.Or(s.OS, s.HostType), hid, h, vols[s.ID], oc, on)
	}
}

// ocpNodeIndex finds the OpenShift node an SDC runs on: by the node's CSI
// node id (csi-vxflexos gives the SDC GUID), its name (whole or short), an
// address, or a node name inside the SDC name. Keys a key two nodes share
// are no match.
type ocpNodeIndex map[string][][2]string

func newOCPNodeIndex(invs []*ocp.Inventory) ocpNodeIndex {
	x := ocpNodeIndex{}
	add := func(k string, v [2]string) {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" && !slices.Contains(x[k], v) {
			x[k] = append(x[k], v)
		}
	}
	for _, inv := range invs {
		for _, n := range inv.Nodes {
			v := [2]string{inv.Cluster, n.Name}
			add(n.Name, v)
			if i := strings.IndexByte(n.Name, '.'); i > 0 && net.ParseIP(n.Name) == nil {
				add("short:"+n.Name[:i], v)
			}
			for _, a := range n.Addrs {
				add(a, v)
				if i := strings.IndexByte(a, '.'); i > 0 && net.ParseIP(a) == nil {
					add("short:"+a[:i], v)
				}
			}
			for _, id := range n.CSI {
				add("csi:"+id, v)
			}
		}
	}
	return x
}

func (x ocpNodeIndex) one(k string) ([2]string, bool) {
	if v := x[strings.ToLower(strings.TrimSpace(k))]; len(v) == 1 {
		return v[0], true
	}
	return [2]string{}, false
}

func (x ocpNodeIndex) match(s powerflex.SDC, ips []string) ([2]string, string, bool) {
	if len(x) == 0 {
		return [2]string{}, "", false
	}
	if s.GUID != "" {
		if v, ok := x.one("csi:" + s.GUID); ok {
			return v, "OpenShift CSI node id (SDC GUID)", true
		}
		// csi-vxflexos may give "<guid>" or "<node>-<guid>"-like ids.
		g := strings.ToLower(s.GUID)
		var hit [][2]string
		for k, v := range x {
			if strings.HasPrefix(k, "csi:") && strings.Contains(k, g) && len(v) == 1 && !slices.Contains(hit, v[0]) {
				hit = append(hit, v[0])
			}
		}
		if len(hit) == 1 {
			return hit[0], "OpenShift CSI node id (SDC GUID)", true
		}
	}
	name := strings.ToLower(strings.TrimSpace(s.Name))
	if name != "" {
		if v, ok := x.one(name); ok {
			return v, "OpenShift node name", true
		}
		short := name
		if i := strings.IndexByte(name, '.'); i > 0 && net.ParseIP(name) == nil {
			short = name[:i]
		}
		if v, ok := x.one("short:" + short); ok {
			return v, "OpenShift node name", true
		}
	}
	for _, ip := range ips {
		if v, ok := x.one(ip); ok {
			return v, "OpenShift node address", true
		}
	}
	if name != "" {
		parts := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == ' ' || r == '/' })
		var hit [][2]string
		for i := range parts {
			for j := i + 1; j <= len(parts); j++ {
				k := strings.Join(parts[i:j], "-")
				if len(k) < 4 {
					continue
				}
				for _, key := range []string{k, "short:" + k} {
					if v, ok := x.one(key); ok && !slices.Contains(hit, v) {
						hit = append(hit, v)
					}
				}
			}
		}
		if len(hit) == 1 {
			return hit[0], "OpenShift node name", true
		}
	}
	return [2]string{}, "", false
}

// sdcNameParts finds the one host named by a part of an SDC name.
func sdcNameParts(name string, one func(string) (int64, bool)) (int64, bool) {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == ' ' || r == '/' })
	var found int64
	n := 0
	seen := map[int64]bool{}
	for i := range parts {
		for j := i + 1; j <= len(parts); j++ {
			k := strings.Join(parts[i:j], "-")
			if len(k) < 4 {
				continue
			}
			for _, key := range []string{k, "short:" + k} {
				if h, ok := one(key); ok && !seen[h] {
					seen[h] = true
					found = h
					n++
				}
			}
		}
	}
	return found, n == 1
}

// sdcByVolumes picks the host whose device list holds the most of an SDC's
// mapped volumes: at least 2 (or the only one mapped), more than any other host,
// and a host no other SDC already took.
func sdcByVolumes(w *writer, luns []any, taken map[int64]bool) (int64, bool) {
	if len(luns) == 0 || w.err != nil {
		return 0, false
	}
	q := "SELECT host_id, count(*) c FROM host_luns WHERE lun_id IN (?" + strings.Repeat(",?", len(luns)-1) + ") GROUP BY host_id ORDER BY c DESC LIMIT 3"
	rows, err := w.tx.QueryContext(w.ctx, q, luns...)
	if err != nil {
		return 0, false
	}
	defer rows.Close()
	type hc struct{ h, c int64 }
	var got []hc
	for rows.Next() {
		var x hc
		if rows.Scan(&x.h, &x.c) == nil && !taken[x.h] {
			got = append(got, x)
		}
	}
	if len(got) == 0 {
		return 0, false
	}
	need := int64(2)
	if len(luns) == 1 {
		need = 1
	}
	if got[0].c < need || (len(got) > 1 && got[1].c == got[0].c) {
		return 0, false
	}
	return got[0].h, true
}

// pfTailMatches links volumes whose host device is not eui.<system id><volume id>
// (a system id written another way, or a prefix that is not the system id)
// by the last 16 digits alone, which Dell documents as the volume id. Only
// when that is unambiguous: one volume with the id over all systems, one
// 32-digit eui. device ending in it, and that device no exact match of
// another volume. Keyed by Hex16(volume id).
func pfTailMatches(pf []*powerflex.Inventory, lunID map[string]int64) map[string]int64 {
	vols := map[string]int{}
	exact := map[string]bool{}
	for _, inv := range pf {
		for _, v := range inv.Volumes {
			vols[powerflex.Hex16(v.ID)]++
			for _, id := range inv.DeviceIDs(v.ID) {
				exact[id] = true
			}
		}
	}
	devs := map[string][]int64{}
	for naa, id := range lunID {
		if hex, ok := strings.CutPrefix(naa, "eui."); ok && len(hex) == 32 && !exact[naa] {
			devs[hex[16:]] = append(devs[hex[16:]], id)
		}
	}
	out := map[string]int64{}
	for v, n := range vols {
		if n == 1 && len(devs[v]) == 1 {
			out[v] = devs[v][0]
		}
	}
	return out
}

// buildPowerFlexNodes stores the protection domains, pools, SDSs and the
// capacity each SDS gives each pool, for the SDS-down impact.
func buildPowerFlexNodes(w *writer, inv *powerflex.Inventory) {
	at := inv.Collected.UTC().Format(time.RFC3339)
	for _, d := range inv.PDs {
		w.exec("INSERT OR IGNORE INTO pflex_pds(source,system,pd_id,name,state) VALUES(?,?,?,?,?)", inv.Name, inv.System, d.ID, cmp.Or(d.Name, d.ID), d.State)
	}
	for _, p := range inv.Pools {
		var raw, deg, reb int64
		read := 0
		if h := p.Health; h != nil {
			raw, deg, reb, read = h.RawBytes, h.DegradedBytes, h.RebuildBps, 1
		}
		w.exec("INSERT OR IGNORE INTO pflex_pools(source,system,pool_id,name,pd_id,spare_pct,raw_bytes,degraded_bytes,rebuild_bps,health_read,read_at,scheme) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
			inv.Name, inv.System, p.ID, p.Name, p.PDID, p.SparePct, raw, deg, reb, read, at, p.Scheme)
	}
	for _, s := range inv.SDSs {
		w.exec("INSERT OR IGNORE INTO pflex_sds(source,system,sds_id,name,pd_id,fault_set,state,mdm_conn) VALUES(?,?,?,?,?,?,?,?)",
			inv.Name, inv.System, s.ID, cmp.Or(s.Name, s.ID), s.PDID, s.FaultSet, s.State, s.MDMConn)
	}
	type sp struct{ sds, pool string }
	type agg struct {
		disks int
		bytes int64
		sized bool
	}
	per := map[sp]*agg{}
	var keys []sp
	for _, d := range inv.Devices {
		k := sp{d.SDSID, d.PoolID}
		a := per[k]
		if a == nil {
			a = &agg{sized: true}
			per[k] = a
			keys = append(keys, k)
		}
		a.disks++
		a.bytes += d.MaxKb * 1024
		a.sized = a.sized && d.MaxKb > 0
	}
	for _, k := range keys {
		a := per[k]
		if !a.sized {
			a.bytes = 0
		}
		w.exec("INSERT OR IGNORE INTO pflex_sds_pools(source,sds_id,pool_id,disks,bytes) VALUES(?,?,?,?,?)", inv.Name, k.sds, k.pool, a.disks, a.bytes)
	}
}

// unmappedInUse sorts the unmapped PowerFlex volumes ESXi knows: one that
// hosts still see, or a datastore or RDM names, is a risk (the hosts lost it,
// or the mapping was removed by mistake), not a reclaim candidate.
func unmappedInUse(w *writer) {
	rows := w.read(`SELECT p.system, p.name, l.naa, l.datastore_count, l.rdm_vm_count, l.host_count,
 COALESCE((SELECT group_concat(c.name || '/' || d.name, ', ') FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id JOIN vcenters c ON c.id = d.vc_id WHERE dd.naa = l.naa), ''),
 COALESCE((SELECT group_concat(n, ', ') FROM (SELECT c.name || '/' || v.name n FROM vm_rdms r JOIN vms v ON v.id = r.vm_id
   JOIN vcenters c ON c.id = v.vc_id WHERE r.lun_id = l.id ORDER BY 1 LIMIT 3)), '')
FROM pflex_volumes p JOIN luns l ON l.id = p.lun_id WHERE p.sdc_count = 0 ORDER BY p.id`, 8)
	for _, r := range rows {
		vol := r[0] + "/" + r[1]
		var use []string
		if r[6] != "" {
			use = append(use, "datastore "+r[6])
		}
		if r[7] != "" {
			use = append(use, "RDM of "+r[7])
		}
		if len(use) == 0 && r[5] != "0" {
			use = append(use, r[5]+" ESXi hosts still see it")
		}
		if len(use) == 0 {
			w.issue("powerflex_volume_unmapped", "", vol, "volume is mapped to no SDC (reclaim candidate)")
			continue
		}
		w.issue("powerflex_unmapped_in_use", "", r[2], "PowerFlex "+vol+" is mapped to no SDC but ESXi uses it: "+strings.Join(use, "; "))
	}
}

type pfRow struct {
	id  int64
	lun any // int64 or nil
}

// buildOpenShift stores PVs and the pods that mount them, linked to the LUN
// (PowerMax or static FC by NAA) or the PowerFlex volume behind each.
func buildOpenShift(w *writer, st *Stats, clusters []*ocp.Inventory, lunID map[string]int64, pf map[string]pfRow) {
	sort.Slice(clusters, func(i, j int) bool { return clusters[i].Cluster < clusters[j].Cluster })
	naaOf := make(map[int64]string, len(lunID))
	for n, id := range lunID {
		naaOf[id] = n
	}
	var next int64
	for _, inv := range clusters {
		w.exec("INSERT INTO ocp_clusters(name,collected) VALUES(?,?)", inv.Cluster, inv.Collected.UTC().Format(time.RFC3339))
		// A cluster name typed in the header search opens its volumes, not the first claim's LUN.
		w.searchAt("ocp", "/ocp?cluster="+url.QueryEscape(inv.Cluster), inv.Cluster, "", "OpenShift")
		seenPV := make(map[string]bool, len(inv.PVs))
		for _, pv := range inv.PVs {
			if seenPV[pv.Name] { // as for PowerFlex volumes: one copy, reported
				w.issue("duplicate_object", "", inv.Cluster+"/"+pv.Name, "OpenShift PV listed twice in the inventory: one kept")
				continue
			}
			seenPV[pv.Name] = true
			next++
			var lun, pfv any
			if pv.NAA != "" {
				if id, ok := lunID[pv.NAA]; ok {
					lun = id
				}
			}
			if pv.PFVolume != "" {
				key := pv.PFVolume
				if pv.PFSystem != "" {
					key = pv.PFSystem + "/" + pv.PFVolume
				}
				if r, ok := pf[key]; ok {
					pfv, lun = r.id, r.lun
				}
			}
			if lun != nil || pfv != nil {
				st.PVsMatched++
			}
			w.exec("INSERT INTO ocp_pvs(id,cluster,name,claim,storage_class,driver,size_bytes,phase,lun_id,pflex_volume,pods,handle,ontap_volume,protocol,ontap_lun) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
				next, inv.Cluster, pv.Name, pv.Claim, pv.StorageClass, pv.Driver, pv.SizeBytes, pv.Phase, lun, pfv, podCount(inv, pv), nullable(pv.Handle),
				nullable(pv.ONTAPVolume), nullable(pv.Protocol), nullable(pv.ONTAPLUN))
			if r := pv.VAST; r != nil {
				w.exec(`INSERT INTO ocp_vast(pv,kind,want_cluster,path,root,volume,volume_id,nguid,quota_id,view_id,tenant,vip_pool,subsystem,protocol)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, next, r.Kind, nullable(r.Cluster), nullable(r.Path), nullable(r.Root), nullable(r.Volume), nullable(r.VolumeID),
					nullable(r.NGUID), nullable(r.QuotaID), nullable(r.ViewID), nullable(r.Tenant), nullable(r.VIPPool), nullable(r.Subsystem), nullable(r.Protocol))
			}
			if (pv.ONTAPVolume != "" || pv.ONTAPLUN != "") && pv.Protocol == "block" {
				st.PVsONTAP++
			}
			st.PVs++
			for _, pod := range pv.Pods {
				w.exec("INSERT OR IGNORE INTO ocp_pods(pv,pod) VALUES(?,?)", next, pod)
			}
			if id, ok := lun.(int64); ok && pv.Claim != "" {
				// The search hit opens the device page, which lists the claim.
				w.searchAt("pvc", naaOf[id], pv.Claim, inv.Cluster+" "+pv.Name, "OpenShift "+inv.Cluster)
			} else if pv.Claim != "" {
				// No device: the hit opens the OpenShift volumes page on this PV.
				w.searchAt("pvc", "ocp:"+inv.Cluster+"/"+pv.Name, pv.Claim, inv.Cluster+" "+pv.Name, "OpenShift "+inv.Cluster)
			}
			if (pv.Phase == "Released" || pv.Phase == "Available" || pv.Phase == "Failed") && (pv.NAA != "" || pv.PFVolume != "" || ((pv.ONTAPVolume != "" || pv.ONTAPLUN != "") && pv.Protocol == "block")) {
				w.issue("pv_unbound", inv.Cluster, pv.Name, fmt.Sprintf("PV is %s and still holds a LUN (reclaim candidate)", pv.Phase))
			}
		}
	}
}

// buildUCS stores each domain's vHBAs (WWPN -> FI side) and FC uplinks.
func buildUCS(w *writer, st *Stats, domains []*ucs.Inventory) {
	sort.Slice(domains, func(i, j int) bool { return domains[i].Domain < domains[j].Domain })
	seenVHBA := map[string]bool{} // INSERT OR IGNORE keeps one row per WWPN: count that
	for _, d := range domains {
		if d.Stale {
			w.exec("INSERT OR REPLACE INTO ucs_domain_state(domain,reason,since) VALUES(?,?,?)", d.Domain, d.StaleReason, d.StaleSince.Unix())
		}
		for _, v := range d.VHBAs {
			if v.WWPN == "" {
				continue // no readable WWPN (ucs.VHBA doc): not a ucs_vhbas row
			}
			if !seenVHBA[v.WWPN] {
				w.exec("INSERT OR IGNORE INTO ucs_vhbas(wwpn,domain,fi,vhba,profile,server) VALUES(?,?,?,?,?,?)", v.WWPN, d.Domain, v.FI, v.Name, v.Profile, v.Server)
			} else {
				// Another source lists it too: it only fills what the first lacks. The FI moves with its domain.
				w.exec("UPDATE ucs_vhbas SET domain=?, fi=? WHERE wwpn=? AND fi='' AND ?<>''", d.Domain, v.FI, v.WWPN, v.FI)
				w.exec("UPDATE ucs_vhbas SET vhba=CASE WHEN COALESCE(vhba,'')='' THEN ? ELSE vhba END, profile=CASE WHEN COALESCE(profile,'')='' THEN ? ELSE profile END, server=CASE WHEN COALESCE(server,'')='' THEN ? ELSE server END WHERE wwpn=?",
					v.Name, v.Profile, v.Server, v.WWPN)
			}
			if !seenVHBA[v.WWPN] {
				seenVHBA[v.WWPN] = true
				st.VHBAs++
			}
		}
		for _, u := range d.Uplinks {
			w.exec("INSERT OR IGNORE INTO ucs_uplinks(domain,fi,port,state,wwpn,pc) VALUES(?,?,?,?,?,?)", d.Domain, u.FI, u.Port, u.State, nullable(u.WWPN), u.PortChannel)
			if u.Speed > 0 || u.MaxSpeed > 0 || u.Xcvr != "" {
				w.exec("INSERT OR IGNORE INTO ucs_uplink_info(domain,fi,port,speed,max_speed,xcvr) VALUES(?,?,?,?,?,?)", d.Domain, u.FI, u.Port, u.Speed, u.MaxSpeed, u.Xcvr)
			}
		}
		for _, pc := range d.PortChannels {
			w.exec("INSERT OR IGNORE INTO ucs_pcs(domain,fi,pc,name,state,speed) VALUES(?,?,?,?,?,?)", d.Domain, pc.FI, pc.ID, pc.Name, pc.State, pc.Speed)
		}
		for _, v := range d.VHBAs {
			if v.Pinned != "" {
				w.exec("INSERT OR IGNORE INTO ucs_pins(wwpn,domain,fi,pinned) VALUES(?,?,?,?)", v.WWPN, d.Domain, v.FI, v.Pinned)
			}
			if v.VSAN > 0 && v.WWPN != "" {
				w.exec("INSERT OR IGNORE INTO ucs_vhba_vsans(wwpn,domain,fi,vsan,src) VALUES(?,?,?,?,?)", v.WWPN, d.Domain, v.FI, v.VSAN, v.VSANFrom)
			}
		}
	}
}

// flogiKnown: every switch SANset read says how its FLOGI read went
// (mds.Inventory.FlogiState), so the "FI uplinks log in nowhere" guess
// (loginUnknownBehindFIs) is not needed. Without switches it is not known.
func flogiKnown(fabric []*mds.Inventory) bool {
	return len(fabric) > 0 && !slices.ContainsFunc(fabric, func(i *mds.Inventory) bool { return i.FlogiState == "" })
}

// matchNoWWPNVHBAs joins the vHBAs UCS gave no readable WWPN for (WWPN "",
// keyed by profile, name and FI) to their ESXi host by service profile name
// (or the host's short name) and takes the host's HBA on that FI: the one
// logged in on the fabric of the same letter, else the host's only HBA left.
// The row then carries the vHBA, profile and server names and the FI page
// counts it. What stays unmatched is left to inferVHBAs.
func matchNoWWPNVHBAs(w *writer, domains []*ucs.Inventory) {
	type nv struct{ domain, fi, name, profile, server string }
	var todo []nv
	for _, d := range domains {
		for _, v := range d.VHBAs {
			if v.WWPN == "" && v.Profile != "" && v.FI != "" {
				todo = append(todo, nv{d.Domain, v.FI, v.Name, v.Profile, v.Server})
			}
		}
	}
	if len(todo) == 0 || w.err != nil {
		return
	}
	short := func(s string) string {
		s, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(s)), ".")
		return s
	}
	// host short name -> its HBAs not yet on a vHBA, with the fabric they logged in on
	type hb struct{ wwpn, fabric string }
	byHost := map[string][]hb{}
	for _, r := range w.read(`SELECT h.name, b.wwpn, COALESCE((SELECT p.fabric FROM wwpn_hop p WHERE p.wwpn = b.wwpn), '')
FROM hbas b JOIN hosts h ON h.id = b.host_id WHERE NOT EXISTS (SELECT 1 FROM ucs_vhbas v WHERE v.wwpn = b.wwpn) ORDER BY h.name, b.wwpn`, 3) {
		byHost[short(r[0])] = append(byHost[short(r[0])], hb{r[1], r[2]})
	}
	left := map[string]int{} // host -> vHBAs of it still to place
	for _, v := range todo {
		left[short(v.profile)]++
	}
	for _, v := range todo {
		k := short(v.profile)
		hbas := byHost[k]
		pick := -1
		for i, h := range hbas {
			if h.fabric != "" && strings.EqualFold(h.fabric, v.fi) {
				pick = i
				break
			}
		}
		if pick < 0 && len(hbas) == 1 && left[k] == 1 {
			pick = 0
		}
		left[k]--
		if pick < 0 {
			continue
		}
		w.exec("INSERT OR IGNORE INTO ucs_vhbas(wwpn,domain,fi,vhba,profile,server) VALUES(?,?,?,?,?,?)", hbas[pick].wwpn, v.domain, v.fi, v.name, v.profile, v.server)
		byHost[k] = append(hbas[:pick:pick], hbas[pick+1:]...)
	}
}

// inferVHBAs places an ESXi HBA that UCS gave no readable WWPN for (N/A,
// zeros: ucs-odd-wwpns) on the FI whose uplink it logged in on: an FI in NPV
// mode carries a server's FLOGI on the same MDS port as its own uplink login.
// The row has no vHBA, profile or server name (the FI page says "login only").
// Without it such a server vanished from its FI page and from "what breaks if
// this FI reboots". An HBA on no uplink's port, or on ports of two FIs, stays out.
func inferVHBAs(w *writer) {
	w.exec(`INSERT OR IGNORE INTO ucs_vhbas(wwpn,domain,fi,vhba,profile,server)
SELECT b.wwpn, min(x.domain), min(x.fi), '', '', ''
FROM hbas b JOIN wwpn_hop p ON p.wwpn = b.wwpn
JOIN (SELECT u.domain AS domain, u.fi AS fi, l.switch AS sw, l.port AS port FROM ucs_uplinks u JOIN fabric_logins l ON l.wwpn = u.wwpn) x ON x.sw = p.switch AND x.port = p.port
WHERE NOT EXISTS (SELECT 1 FROM ucs_vhbas v WHERE v.wwpn = b.wwpn)
GROUP BY b.wwpn HAVING count(DISTINCT x.domain || '/' || x.fi) = 1`)
}

// loginUnknownBehindFIs: an ESXi HBA logged in nowhere whose FI has uplinks
// up in UCS but none of them logged in on any polled switch is not "logged
// out": those uplinks end on a switch SANset did not read (an NPV-mode MDS
// refuses FLOGI). Not known, so not "not logged in", "one fabric" or a path
// SANset calls down. Runs after buildUCS, before the fabric counts (markFabrics).
func loginUnknownBehindFIs(w *writer) {
	const why = "its FI's uplinks log in on no switch SANset read (an NPV-mode or unread switch?): it may be logged in there"
	w.exec(`INSERT OR IGNORE INTO hba_login_unknown(wwpn,why)
SELECT b.wwpn, ? FROM hbas b JOIN ucs_vhbas v ON v.wwpn = b.wwpn
WHERE NOT EXISTS (SELECT 1 FROM wwpn_hop h WHERE h.wwpn = b.wwpn)
AND EXISTS (SELECT 1 FROM ucs_uplinks u WHERE u.domain = v.domain AND u.fi = v.fi AND COALESCE(u.wwpn,'') <> '')
AND NOT EXISTS (SELECT 1 FROM ucs_uplinks u JOIN fabric_logins l ON l.wwpn = u.wwpn WHERE u.domain = v.domain AND u.fi = v.fi)`, why)
	w.exec(`UPDATE issues SET detail = 'HBA ' || substr(detail, 5, 23) || ' is not logged in to any switch SANset read; ' || (SELECT u.why FROM hba_login_unknown u WHERE u.wwpn = substr(issues.detail, 5, 23)), kind = 'hba_login_unknown'
WHERE kind = 'hba_not_logged_in' AND substr(detail, 5, 23) IN (SELECT wwpn FROM hba_login_unknown)`)
	w.exec(`INSERT INTO mds_logins_unknown(why) SELECT ? WHERE NOT EXISTS (SELECT 1 FROM mds_logins_unknown) AND EXISTS (SELECT 1 FROM hba_login_unknown)`, why)
}

// webURL keeps a link from the exports ("Open in vCenter") only when it is
// http(s): the UI puts it in an href, and a javascript: or data: link set by
// whoever writes the exports would run in SANset's page.
func webURL(s string) string {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || (!strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http")) || u.Host == "" {
		return ""
	}
	return s
}

// zonePort names a switch port the same way in FLOGI and in zone members:
// "port-channel2", "san-port-channel2" and "Port-Channel 2" are one port.
func zonePort(p string) string { return portNameKey(p) }

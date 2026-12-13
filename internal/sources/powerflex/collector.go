package powerflex

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources"
)

// Volume is one PowerFlex volume and the SDCs it is mapped to.
type Volume struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	SizeInKb   int64    `json:"sizeInKb"`
	PoolID     string   `json:"storagePoolId"`
	VolumeType string   `json:"volumeType"`
	Ancestor   string   `json:"ancestorVolumeId,omitempty"` // set on snapshots
	SDCs       []string `json:"sdcs"`                       // SDC ids
	VTree      string   `json:"vtreeId,omitempty"`          // the volume and its snapshots
	// AllocBytes is the space the volume holds in its pool (its VTree's
	// netCapacityInUseInKb) when the VTree holds this volume only. Nil when
	// not known: the gateway refused the read, or snapshots share the VTree.
	AllocBytes *int64 `json:"alloc_bytes,omitempty"`
	// AllSDCs: the volume is mapped to every SDC (mappingToAllSdcsEnabled,
	// an old ScaleIO way to share a datastore). The gateway may then list no
	// SDC in mappedSdcInfo; SDCs holds every SDC of the system instead
	// (expandMapAll), so it is never taken for a volume no host can reach.
	AllSDCs bool `json:"all_sdcs,omitempty"`
	// Limits: the I/O limits each mapping sets on its SDC (mappedSdcInfo
	// limitIops, limitBwInMbps), by SDC id, from the same Volume answer (no
	// extra call). Only SDCs with at least one limit field read are listed;
	// a field the gateway left out (some versions, 5.x) stays nil = not known.
	Limits map[string]SDCLimit `json:"limits,omitempty"`
	// sizeUnread is the sizeInKb the gateway sent when it was no number
	// ("N/A", null on a volume being created): the collector keeps the last
	// known size and reports it.
	sizeUnread string
}

// wireVolume is a volume as the gateway sends it.
type wireVolume struct {
	Volume
	Size   lnum `json:"sizeInKb"` // shadows Volume.SizeInKb: "104857600", 1.048576e+08 and null all read
	Mapped []struct {
		SdcID     string `json:"sdcId"`
		LimitIOPS lnum   `json:"limitIops"`
		LimitBw   lnum   `json:"limitBwInMbps"`
		// Some gateways send the bandwidth as KB/s instead of limitBwInMbps.
		LimitKBs lnum `json:"bandwidthLimitInKbps"`
	} `json:"mappedSdcInfo"` // null and [] both mean mapped to nothing (unless MapAll)
	MapAll lbool `json:"mappingToAllSdcsEnabled"`
}

// SDCLimit is the I/O limit one volume mapping puts on one SDC: the most
// IOPS and MB/s that SDC may push to the volume. 0 = unlimited; nil = the
// gateway did not send the field (not known, never "unlimited").
type SDCLimit struct {
	IOPS *int64 `json:"iops,omitempty"`
	MBps *int64 `json:"mbps,omitempty"`
}

// limitOf reads one limit field: nil when absent, null, not a number or negative.
func limitOf(n lnum) *int64 {
	if !n.OK || n.V < 0 {
		return nil
	}
	v := n.Int()
	return &v
}

// mappings is the SDC ids the volume is mapped to (unsorted, blanks left
// out) and the limits each mapping sets, from mappedSdcInfo.
func (v wireVolume) mappings() (sdcs []string, lim map[string]SDCLimit) {
	for _, m := range v.Mapped {
		id := strings.TrimSpace(m.SdcID)
		if id == "" {
			continue
		}
		sdcs = append(sdcs, id)
		l := SDCLimit{IOPS: limitOf(m.LimitIOPS), MBps: limitOf(m.LimitBw)}
		if l.MBps == nil {
			if kb := limitOf(m.LimitKBs); kb != nil {
				mb := *kb / 1024
				l.MBps = &mb
			}
		}
		if l.IOPS != nil || l.MBps != nil {
			if lim == nil {
				lim = map[string]SDCLimit{}
			}
			lim[id] = l
		}
	}
	return sdcs, lim
}

// wireDevice is a disk as the gateway sends it.
type wireDevice struct {
	Device
	Max lnum `json:"maxCapacityInKb"`
}

// SDC is one host running the PowerFlex client (an ESXi host or not).
type SDC struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	IP    string `json:"sdcIp"`
	GUID  string `json:"sdcGuid"`
	OS    string `json:"osType"`
	State string `json:"mdmConnectionState"`
	// HostType is SdcHost or NVMeHost (4.5+); NQN is an NVMe/TCP host's name.
	HostType string `json:"hostType,omitempty"`
	NQN      string `json:"nqn,omitempty"`
	// IPs: every address (sdcIps; multi-homed SDCs), Version: the SDC
	// driver version (versionInfo), for the array page's SDC list.
	IPs     []string `json:"sdcIps,omitempty"`
	Version string   `json:"versionInfo,omitempty"`
}

// UnmarshalJSON reads an SDC; when SdcIp is empty (multi-homed SDCs and
// 4.x NVMe hosts list their addresses in SdcIps only: goscaleio
// types/v1 Sdc has both) the first listed address is the IP.
func (s *SDC) UnmarshalJSON(b []byte) error {
	type plain SDC
	var w struct {
		plain
		// The driver version under other names: softwareVersionInfo (3.6+
		// gateways) and installedSoftwareVersionInfo; versionInfo wins.
		Software  string `json:"softwareVersionInfo,omitempty"`
		Installed string `json:"installedSoftwareVersionInfo,omitempty"`
		// sdcIps as a list, or one address as a plain string (shadows plain.IPs).
		IPList json.RawMessage `json:"sdcIps"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*s = SDC(w.plain)
	var ips []string
	if json.Unmarshal(w.IPList, &ips) != nil {
		var one string
		if json.Unmarshal(w.IPList, &one) == nil && strings.TrimSpace(one) != "" {
			ips = []string{one}
		}
	}
	s.IPs = ips
	s.Version = strings.TrimSpace(cmpOr(s.Version, cmpOr(w.Software, w.Installed)))
	s.State = strings.TrimSpace(s.State)
	s.IP = strings.TrimSpace(s.IP)
	if s.IP == "" {
		for _, ip := range s.IPs {
			if ip = strings.TrimSpace(ip); ip != "" {
				s.IP = ip
				break
			}
		}
	}
	return nil
}

// IsSnapshot says whether the volume is a snapshot: it has an ancestor, or
// the gateway types it Snapshot (goscaleio VolumeType; a snapshot whose
// ancestor was removed may keep no ancestorVolumeId).
func (v Volume) IsSnapshot() bool {
	return strings.TrimSpace(v.Ancestor) != "" || strings.EqualFold(v.VolumeType, "Snapshot")
}

// Pool is one storage pool.
type Pool struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	PDID string `json:"protectionDomainId,omitempty"`
	// SparePct is the share of raw capacity held back to rebuild a lost SDS (0 = not reported).
	SparePct int `json:"sparePercentage,omitempty"`
	// Scheme is a 5.x (Gen2) pool's erasure coding, such as TwoPlusTwo; "" on 3.x and 4.x (2-copy mirror).
	Scheme string `json:"protectionScheme,omitempty"`
	// Health at inventory time (one statistics call, best effort): nil = not read.
	Health *PoolHealth `json:"health,omitempty"`
	// Settings: rebuild and rebalance switches and I/O priority policies,
	// capacity alert thresholds and PowerFlex's own capacity state, from the
	// same pool list (risk.go). Nil = the gateway did not send them.
	Settings *PoolSettings `json:"settings,omitempty"`
}

// PoolHealth is a pool's protection state when the inventory was read.
type PoolHealth struct {
	DegradedBytes int64 `json:"degraded_bytes"` // degraded healthy + degraded failed + failed
	RebuildBps    int64 `json:"rebuild_bps"`    // rebuild traffic, bytes per second
	RawBytes      int64 `json:"raw_bytes"`      // maxCapacityInKb (both copies); 0 = not reported
	// UsedPct: usable (net) capacity in use, % (netCapacityInUseInKb over
	// it plus netUnusedCapacityInKb), same statistics call; nil = not sent.
	UsedPct *float64 `json:"used_pct,omitempty"`
}

// ProtectionDomain is a set of SDSs that mirror each other's data.
type ProtectionDomain struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"protectionDomainState,omitempty"` // Active, Inactive, ...
}

// Inventory is what the topology needs from one system; saved hourly as JSON.
type Inventory struct {
	Name     string `json:"name"` // source name
	SystemID string `json:"system_id"`
	System   string `json:"system"` // system name
	Version  string `json:"version"`
	// Gen2: a PowerFlex 5.x (erasure-coded) system, read through /dtapi metrics.
	Gen2      bool      `json:"gen2,omitempty"`
	Collected time.Time `json:"collected"`
	Pools     []Pool    `json:"pools"`
	Volumes   []Volume  `json:"volumes"`
	SDCs      []SDC     `json:"sdcs"`
	// Devices and SDSs: the disks behind each pool and the servers holding
	// them, so the 5-minute cycle can say which SDS has a slow disk. Read best
	// effort: a gateway that refuses them only loses the per-disk check.
	Devices []Device `json:"devices,omitempty"`
	SDSs    []SDS    `json:"sdss,omitempty"`
	// PDs: protection domains (best effort), for the SDS-down impact.
	PDs []ProtectionDomain `json:"pds,omitempty"`
	// MDM: the MDM cluster's state from the System object (nil = not read; mdm.go).
	MDM *MDMCluster `json:"mdm,omitempty"`
	// Problems: objects or values the gateway sent that SANset cannot read,
	// one plain line each (left out or kept at the last known value). Logged
	// by the collector and shown by the probe; not saved.
	Problems []string `json:"-"`
}

// Device is one disk an SDS contributes to a pool.
type Device struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	SDSID  string `json:"sdsId"`
	PoolID string `json:"storagePoolId"`
	MaxKb  int64  `json:"maxCapacityInKb,omitempty"` // disk capacity (0 = not reported)
	// ErrorState and State as the Device list sends them (NoError, Normal ...); "" = not sent.
	ErrorState string `json:"errorState,omitempty"`
	State      string `json:"deviceState,omitempty"`
}

// SDS is one PowerFlex storage server.
type SDS struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	PDID     string `json:"protectionDomainId,omitempty"`
	FaultSet string `json:"faultSetId,omitempty"`
	State    string `json:"sdsState,omitempty"`           // Normal, RemovePending, ...
	MDMConn  string `json:"mdmConnectionState,omitempty"` // Connected, Disconnected
	// Maintenance: maintenanceState (NoMaintenance, SetMaintenanceInProgress,
	// InMaintenance ...); Version: softwareVersionInfo. "" = not sent.
	Maintenance string `json:"maintenanceState,omitempty"`
	Version     string `json:"softwareVersionInfo,omitempty"`
	// MaintenanceType: maintenanceType (NoMaintenance, InstantMaintenance,
	// ProtectedMaintenance), same Sds list; "" = not sent (risk.go).
	MaintenanceType string `json:"maintenanceType,omitempty"`
}

// SDSStateBad says whether an SDS / 5.x storage node state is clearly bad.
// Only known-bad words count: an unknown value is unknown, not down.
func SDSStateBad(state string) bool {
	st := strings.ToLower(strings.TrimSpace(state))
	for _, w := range []string{"disconnect", "fail", "error", "down", "offline", "critical", "unreachable", "inactive", "removepending", "removing"} {
		if strings.Contains(st, w) {
			return true
		}
	}
	return false
}

// SDSStateKnown says whether SANset recognises a state as healthy or bad.
func SDSStateKnown(state string) bool {
	st := strings.ToLower(strings.TrimSpace(state))
	switch st {
	case "", "normal", "active", "online", "up", "healthy", "removepending", "pending", "maintenance", "inmaintenance":
		return true
	}
	return SDSStateBad(st)
}

// Hash is stable for the same content (Collected excluded).
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes dir/powerflex-<name>.json atomically.
func (inv *Inventory) Save(dir string) error {
	return sources.SaveJSON(dir, "powerflex-"+inv.Name+".json", inv)
}

// LoadDir reads every saved PowerFlex inventory in dir.
func LoadDir(dir string) ([]*Inventory, error) {
	// One unreadable file is left out and reported, not the whole build.
	return sources.LoadJSONFiles[Inventory](dir, "powerflex-", config.TypePowerFlex, nil)
}

// DeviceIDs are the ids an ESXi host may show for this volume. The SDC
// presents "eui." plus the system id and the volume id, 16 hex each
// (e.g. eui.8c40194f563e090f2902b2d600000011 for volume 2902b2d600000011:
// Dell KB 000264404 matches the last 16 digits to the volume id). The
// reverse order is tried too. Ids are lower case and padded to 16 digits,
// as ESXi prints them.
func (inv *Inventory) DeviceIDs(volID string) []string {
	s, v := Hex16(inv.SystemID), Hex16(volID)
	ids := []string{"eui." + s + v, "eui." + v + s}
	if len(s) == 16 && len(v) == 16 {
		// PowerFlex NVMe/TCP: the namespace NGUID is the volume id, Dell's
		// OUI 64b94e and the last 10 hex digits of the system id
		// (dell/csi-vxflexos v2.19 buildNGUID); ESXi shows it as eui.<nguid>.
		ids = append(ids, "eui."+v+"64b94e"+s[6:])
	}
	return ids
}

// SDCDeviceIDs are the ids of the size-0 control device the ESXi SDC driver
// shows on each host: "eui." plus the system id and the SDC's own id. It is
// no volume, so it is no LUN (else every ESXi host would carry an "unused
// LUN" to unmask).
func (inv *Inventory) SDCDeviceIDs() []string {
	var out []string
	for _, c := range inv.SDCs {
		if c.ID != "" {
			out = append(out, "eui."+Hex16(inv.SystemID)+Hex16(c.ID))
		}
	}
	return out
}

// Hex16 is a PowerFlex id as it appears inside an ESXi eui. name: lower
// case, 16 hex digits (a shorter id is zero-padded on the left).
func Hex16(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if n := len(id); n > 0 && n < 16 {
		id = strings.Repeat("0", 16-n) + id
	}
	return id
}

var versionRe = regexp.MustCompile(`R(\d+)_\d+|(?:^|[^\d.])(\d+)\.\d+`)

// major reads the major version from systemVersionName, such as
// "DellEMC PowerFlex Version: R4_6.0.0" (4) or "5.0.0.123" (5); 0 if unknown.
func major(v string) int {
	m := versionRe.FindStringSubmatch(v)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1] + m[2])
	return n
}

// ReadInventory reads system, pools, volumes and SDCs (4 GET calls), then the
// space each VTree holds (1 statistics call), SDSs, devices, protection domains and pool health (4 more, best effort).
// A 5.x (Gen2) system reads storage nodes instead of SDSs and its numbers from /dtapi (gen2.go).
func (c *Client) ReadInventory(ctx context.Context, now time.Time) (*Inventory, error) {
	inv := &Inventory{Name: c.src.Name, Collected: now}
	var systems []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Version    string `json:"systemVersionName"`
		GenType    string `json:"genType"`
		MDMCluster struct {
			Master struct {
				VersionInfo string `json:"versionInfo"`
			} `json:"master"`
			wireMDM
		} `json:"mdmCluster"`
	}
	if err := c.get(ctx, "/api/types/System/instances", &systems); err != nil {
		if isMissing(err) {
			return nil, fmt.Errorf("powerflex: the System list is %w (%w): is this the gateway or PowerFlex Manager address?", errNotHere, err)
		}
		return nil, err
	}
	if len(systems) != 1 {
		return nil, fmt.Errorf("powerflex: gateway reports %d systems, want 1 (one source per system)", len(systems))
	}
	s0 := systems[0]
	inv.SystemID, inv.System, inv.Version = s0.ID, s0.Name, cmpOr(s0.Version, s0.MDMCluster.Master.VersionInfo)
	inv.Gen2 = isGen2(s0.GenType, s0.MDMCluster.Master.VersionInfo, s0.Version)
	inv.MDM = s0.MDMCluster.wireMDM.cluster(s0.MDMCluster.Master.VersionInfo) // same call, extra fields (mdm.go)
	c.mu.Lock()
	c.gen2 = inv.Gen2
	c.mu.Unlock()
	if inv.System == "" {
		// A system with no name: its id, so the "system" label and the
		// topology still tell it from the other systems (volume and pool
		// names repeat across systems and are keyed by system everywhere).
		inv.System = s0.ID
	}
	c.setIDs(s0.ID, nil, nil)
	// Protection domains first: where the pool or SDS list is not on this
	// version they are read through each domain.
	pds, badP, errP := c.listPDs(ctx)
	if errP == nil {
		ids := []string{}
		for _, d := range pds {
			ids = append(ids, d.ID)
		}
		c.setIDs("", ids, nil)
	}
	pools, bad, err := c.listPools(ctx)
	if err != nil {
		return nil, err
	}
	inv.problem(bad, "storage pools")
	poolsOfGroup, states, rawKb := map[string][]string{}, map[string]string{}, map[string]int64{}
	var badSpare []string
	for _, p := range pools {
		p.Pool.SparePct = int(p.Spare.Int())
		p.Pool.Settings = p.settings() // same answer, extra fields (risk.go)
		if p.Spare.sent() {
			badSpare = append(badSpare, fmt.Sprintf("%s=%s", cmpOr(p.Name, p.ID), p.Spare.Raw))
		}
		inv.Pools = append(inv.Pools, p.Pool)
		if p.DeviceGroup != "" {
			poolsOfGroup[p.DeviceGroup] = append(poolsOfGroup[p.DeviceGroup], p.ID)
		}
		states[p.ID] = p.Health
		rawKb[p.ID] = int64(max(p.RawGB.V, p.RawGb.V) * 1024 * 1024)
	}
	// genType "EC" is on pools, protection domains and volumes, not on the
	// system object (goscaleio types/v1 System has no genType; csi-vxflexos
	// decides Gen2 from the protection domains). A 5.x system whose version
	// string SANset cannot read is still found here.
	if !inv.Gen2 && slices.ContainsFunc(pools, func(p gen2Pool) bool { return strings.EqualFold(p.GenType, "EC") }) {
		inv.Gen2 = true
		c.mu.Lock()
		c.gen2 = true
		c.mu.Unlock()
	}
	if len(badSpare) > 0 {
		inv.Problems = append(inv.Problems, fmt.Sprintf("%d pools with a spare percentage SANset cannot read (%s): read as 0", len(badSpare), preview(badSpare)))
	}
	{
		ids := []string{}
		for _, p := range pools {
			ids = append(ids, p.ID)
		}
		c.setIDs("", nil, ids)
	}
	if inv.Version == "" {
		inv.Version = c.readVersion(ctx)
	}
	vols, volProblems, err := c.readVolumes(ctx)
	if err != nil {
		return nil, err
	}
	inv.Volumes = vols
	inv.Problems = append(inv.Problems, volProblems...)
	// Best effort: without it Reclaim shows provisioned size only. A volume
	// deleted between the list and this call makes the gateway refuse it:
	// list again (1 GET) and ask once more for the volumes still there.
	space := func() error {
		if inv.Gen2 {
			return c.readGen2Space(ctx, inv.Volumes, 2000)
		}
		return c.readAllocated(ctx, inv.Volumes)
	}
	if IsGone(space()) {
		if again, _, err := c.readVolumes(ctx); err == nil {
			inv.Volumes = again
			space()
		}
	}
	inv.SDCs, bad, err = c.listSDCs(ctx)
	if err != nil {
		return nil, err
	}
	inv.problem(bad, "SDCs")
	sort.Slice(inv.SDCs, func(i, j int) bool { return inv.SDCs[i].ID < inv.SDCs[j].ID })
	inv.expandMapAll()
	sort.Slice(inv.Pools, func(i, j int) bool { return inv.Pools[i].ID < inv.Pools[j].ID })
	// Best effort: without them only the per-disk latency check is lost.
	if inv.Gen2 {
		c.readGen2Nodes(ctx, inv, poolsOfGroup)
	} else {
		sdss, badS, err1 := c.listSDSs(ctx)
		wdevs, badD, err2 := c.listDevices(ctx)
		inv.optional("The SDS list", "SDS-down impact and the disk list are left out", err1)
		inv.optional("The disk list", "the per-disk latency check is left out", err2)
		if err1 == nil && err2 == nil {
			inv.problem(badS, "SDSs")
			inv.problem(badD, "disks")
			devs := make([]Device, 0, len(wdevs))
			for _, d := range wdevs {
				d.Device.MaxKb = d.Max.Int()
				devs = append(devs, d.Device)
			}
			sort.Slice(devs, func(i, j int) bool { return devs[i].ID < devs[j].ID })
			sort.Slice(sdss, func(i, j int) bool { return sdss[i].ID < sdss[j].ID })
			inv.Devices, inv.SDSs = devs, sdss
		}
	}
	inv.optional("The protection domain list", "domains are shown by id", errP)
	if errP == nil {
		inv.problem(badP, "protection domains")
		sort.Slice(pds, func(i, j int) bool { return pds[i].ID < pds[j].ID })
		inv.PDs = pds
	}
	if inv.Gen2 {
		c.readGen2PoolHealth(ctx, inv, states, rawKb)
	} else {
		c.readPoolHealth(ctx, inv.Pools)
	}
	return inv, nil
}

// problem notes objects of one kind that could not be read and were left out.
func (inv *Inventory) problem(bad []string, what string) {
	if len(bad) > 0 {
		inv.Problems = append(inv.Problems, fmt.Sprintf("%d %s SANset cannot read: left out (ids %s)", len(bad), what, preview(bad)))
	}
}

// readVolumes lists the volumes with the SDCs each is mapped to, sorted by
// id (1 GET). Each volume is read on its own: one that cannot be read is
// left out, and the lines say why.
func (c *Client) readVolumes(ctx context.Context) ([]Volume, []string, error) {
	vols, bad, err := c.listVolumes(ctx)
	if err != nil {
		return nil, nil, err
	}
	var problems []string
	if len(bad) > 0 {
		problems = append(problems, fmt.Sprintf("%d volumes SANset cannot read: left out (ids %s)", len(bad), preview(bad)))
	}
	var badSize []string
	out := make([]Volume, 0, len(vols))
	for _, v := range vols {
		vol := v.Volume
		// A volume with no name (null, "" or blanks: made through the API
		// without one) is shown and labelled by its id. With "" every unnamed
		// volume of a system shared one "system/" key in the latency cells
		// and the change list (names are unique per system, ids too).
		if vol.Name = strings.TrimSpace(vol.Name); vol.Name == "" {
			vol.Name = vol.ID
		}
		vol.SizeInKb = v.Size.Int()
		if !v.Size.OK {
			vol.sizeUnread = cmpOr(v.Size.Raw, "absent")
			badSize = append(badSize, fmt.Sprintf("%s=%s", cmpOr(v.Name, v.ID), vol.sizeUnread))
		}
		vol.SDCs = nil
		vol.AllSDCs = v.MapAll.V
		vol.SDCs, vol.Limits = v.mappings()
		sort.Strings(vol.SDCs)
		vol.SDCs = slices.Compact(vol.SDCs)
		out = append(out, vol)
	}
	if len(badSize) > 0 {
		problems = append(problems, fmt.Sprintf("%d volumes with a size SANset cannot read (%s): last known size kept, else 0", len(badSize), preview(badSize)))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, problems, nil
}

// LimitSamples: the per-SDC QoS limits of the volumes (inventory values, sent
// every cycle) and their count per system, sent also when 0 so "read, no
// limits" differs from "not read".
func LimitSamples(inv *Inventory, now time.Time) []metrics.Sample {
	poolName := inv.PoolLabels()
	sdcName := make(map[string]string, len(inv.SDCs))
	for _, s := range inv.SDCs {
		sdcName[s.ID] = cmpOr(strings.TrimSpace(s.Name), s.ID)
	}
	var out []metrics.Sample
	n := 0
	for _, v := range inv.Volumes {
		ids := make([]string, 0, len(v.Limits))
		for id, l := range v.Limits {
			if l.IOPS != nil && *l.IOPS > 0 || l.MBps != nil && *l.MBps > 0 { // 0 = unlimited
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			l := v.Limits[id]
			n++
			labels := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", poolName[v.PoolID]),
				metrics.L("volume", v.Name), metrics.L("volume_id", v.ID), metrics.L("sdc", cmpOr(sdcName[id], id))}
			if l.IOPS != nil && *l.IOPS > 0 {
				out = append(out, metrics.NewSample("sanset_powerflex_volume_sdc_limit_iops", float64(*l.IOPS), now, labels...))
			}
			if l.MBps != nil && *l.MBps > 0 {
				out = append(out, metrics.NewSample("sanset_powerflex_volume_sdc_limit_mbs", float64(*l.MBps), now, labels...))
			}
		}
	}
	return append(out, metrics.NewSample("sanset_powerflex_sdc_limits", float64(n), now,
		metrics.L("instance", inv.Name), metrics.L("system", inv.System)))
}

// poolHealthProps say whether a pool is degraded or rebuilding.
var poolHealthProps = []string{"maxCapacityInKb", "degradedHealthyCapacityInKb", "degradedFailedCapacityInKb", "failedCapacityInKb",
	"fwdRebuildReadBwc", "fwdRebuildWriteBwc", "bckRebuildReadBwc", "bckRebuildWriteBwc", "normRebuildReadBwc", "normRebuildWriteBwc",
	// Usable space in use, against the pool's capacity alert thresholds (risk.go).
	"netCapacityInUseInKb", "netUnusedCapacityInKb"}

// readPoolHealth sets Health on each pool from one statistics call. A
// refused call leaves it nil: the SDS-down impact then says "check first".
func (c *Client) readPoolHealth(ctx context.Context, pools []Pool) {
	if len(pools) == 0 {
		return
	}
	ids := make([]string, len(pools))
	for i, p := range pools {
		ids[i] = p.ID
	}
	out := Stats{}
	if c.query(ctx, []selected{{"StoragePool", ids, poolHealthProps}}, &out) != nil {
		return
	}
	for i, p := range pools {
		if h := PoolHealthOf(out["StoragePool"][p.ID]); h != nil {
			pools[i].Health = h
		}
	}
}

// PoolHealthOf reads a pool's degraded capacity and rebuild rate; nil when
// none of the degraded fields is there.
func PoolHealthOf(props map[string]json.RawMessage) *PoolHealth {
	if props == nil {
		return nil
	}
	h := &PoolHealth{}
	seen := false
	for _, k := range []string{"degradedHealthyCapacityInKb", "degradedFailedCapacityInKb", "failedCapacityInKb"} {
		if kb, ok := num(props[k]); ok {
			h.DegradedBytes += int64(kb * 1024)
			seen = true
		}
	}
	if !seen {
		return nil
	}
	if kb, ok := num(props["maxCapacityInKb"]); ok {
		h.RawBytes = int64(kb * 1024)
	}
	h.UsedPct = netUsedPct(props)
	for _, k := range []string{"fwdRebuildReadBwc", "fwdRebuildWriteBwc", "bckRebuildReadBwc", "bckRebuildWriteBwc", "normRebuildReadBwc", "normRebuildWriteBwc"} {
		var b BWC
		if json.Unmarshal(props[k], &b) == nil {
			if _, bps, ok := b.Rate(); ok {
				h.RebuildBps += int64(bps)
			}
		}
	}
	return h
}

// vtreeProps is the space a VTree (a volume and its snapshots) holds in its
// pool. Assumed name; the probe shows whether the gateway returns it.
var vtreeProps = []string{"netCapacityInUseInKb"}

// readAllocated sets AllocBytes on each volume that is alone in its VTree,
// from one statistics call. A refused call or a missing value leaves it nil.
func (c *Client) readAllocated(ctx context.Context, vols []Volume) error {
	per := map[string]int{}
	var ids []string
	for _, v := range vols {
		if v.VTree == "" {
			continue
		}
		if per[v.VTree] == 0 {
			ids = append(ids, v.VTree)
		}
		per[v.VTree]++
	}
	if len(ids) == 0 {
		return nil
	}
	out := Stats{}
	if err := c.query(ctx, []selected{{"VTree", ids, vtreeProps}}, &out); err != nil {
		return err
	}
	for i, v := range vols {
		if per[v.VTree] != 1 {
			continue
		}
		if kb, ok := num(out["VTree"][v.VTree]["netCapacityInUseInKb"]); ok && kb >= 0 {
			b := int64(kb * 1024)
			vols[i].AllocBytes = &b
		}
	}
	return nil
}

// BWC is PowerFlex's windowed counter: numOccured operations carrying
// totalWeightInKb over the last numSeconds.
type BWC struct {
	NumOccured      float64 `json:"numOccured"`
	NumSeconds      float64 `json:"numSeconds"`
	TotalWeightInKb float64 `json:"totalWeightInKb"`
}

// Rate gives operations/s and bytes/s.
func (b BWC) Rate() (iops, bps float64, ok bool) {
	if b.NumSeconds <= 0 {
		return 0, 0, false
	}
	return b.NumOccured / b.NumSeconds, b.TotalWeightInKb * 1024 / b.NumSeconds, true
}

// AvgLatencyUs reads a latency BWC (userDataSdc*Latency), where the weight is
// the summed latency in microseconds. Assumed; check against the GUI on site.
func (b BWC) AvgLatencyUs() (float64, bool) {
	if b.NumOccured <= 0 {
		return 0, false
	}
	return b.TotalWeightInKb / b.NumOccured, true
}

var volumeProps = []string{"userDataReadBwc", "userDataWriteBwc", "userDataSdcReadLatency", "userDataSdcWriteLatency"}
var poolProps = []string{"maxCapacityInKb", "capacityInUseInKb", "capacityAvailableForVolumeAllocationInKb",
	// Net (usable) capacity: one copy of the 2-copy mesh mirror (docs/powerflex.md).
	"netCapacityInUseInKb", "netUnusedCapacityInKb",
	// User I/O and the background work that competes with it (Dell KB 000059280):
	// rebuild after a disk or node failure, rebalance after one is added or removed.
	"primaryReadBwc", "primaryWriteBwc",
	"fwdRebuildReadBwc", "fwdRebuildWriteBwc", "bckRebuildReadBwc", "bckRebuildWriteBwc", "normRebuildReadBwc", "normRebuildWriteBwc",
	"rebalanceReadBwc", "rebalanceWriteBwc",
	"degradedHealthyCapacityInKb", "degradedFailedCapacityInKb", "failedCapacityInKb"}

// deviceProps are the per-disk latency meters (scli --query_device_latency_meters).
// Assumed names; the probe shows whether the gateway returns them.
var deviceProps = []string{"avgReadLatencyInMicrosec", "avgWriteLatencyInMicrosec",
	// Rebalance traffic per disk, summed per SDS and pool (sdsRebalance): which SDS a rebalance
	// moves data to or from (a new SDS). Same call, two more properties per disk.
	"rebalanceReadBwc", "rebalanceWriteBwc"}

type selected struct {
	Type       string   `json:"type"`
	IDs        []string `json:"ids"`
	Properties []string `json:"properties"`
}

// Stats is one querySelectedStatistics answer: type -> id -> property -> value.
type Stats map[string]map[string]map[string]json.RawMessage

// QueryStats reads the volume and pool statistics for the given ids in one call.
func (c *Client) QueryStats(ctx context.Context, volIDs, poolIDs []string) (Stats, error) {
	var list []selected
	if len(volIDs) > 0 {
		list = append(list, selected{"Volume", volIDs, volumeProps})
	}
	if len(poolIDs) > 0 {
		list = append(list, selected{"StoragePool", poolIDs, poolProps})
	}
	out := Stats{}
	if len(list) == 0 {
		return out, nil
	}
	err := c.query(ctx, list, &out)
	return out, err
}

// QueryDeviceStats reads the latency meters of the given disks in one call.
func (c *Client) QueryDeviceStats(ctx context.Context, ids []string) (Stats, error) {
	out := Stats{}
	if len(ids) == 0 {
		return out, nil
	}
	err := c.query(ctx, []selected{{"Device", ids, deviceProps}}, &out)
	return out, err
}

// Collector runs the 5-minute cycle for one system.
type Collector struct {
	c        *Client
	Dir      string
	inv      *Inventory
	invAt    time.Time
	lastHash string
	// Batch is the most volume ids per statistics call.
	Batch int
	guard sources.Guard
	// skipped: lines in the last inventory's Problems.
	skipped int
	// recheckAt: when the volume list was last re-read because volumes
	// lacked statistics (gone.go).
	recheckAt time.Time
}

// NewCollector wraps a client.
func NewCollector(c *Client, dir string) *Collector { return &Collector{c: c, Dir: dir, Batch: 2000} }

// allow says whether inv may replace the last good inventory (in memory, or
// saved by an earlier run). A refused read leaves col.inv on the last good one.
func (col *Collector) allow(inv *Inventory) bool {
	prev := col.inv
	if prev == nil && col.Dir != "" {
		prev = loadFile(filepath.Join(col.Dir, sources.SafeName("powerflex-"+inv.Name+".json")))
	}
	if prev == nil {
		return true
	}
	if col.guard.Allow(config.TypePowerFlex, inv.Name, "volumes", len(prev.Volumes), len(inv.Volumes)) {
		return true
	}
	if col.inv == nil {
		col.inv = prev // serve the saved one; invAt stays zero so the next cycle reads again
	}
	return false
}

// loadFile reads one saved inventory; nil when missing or unreadable.
func loadFile(p string) *Inventory {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var inv Inventory
	if json.Unmarshal(b, &inv) != nil {
		return nil
	}
	return &inv
}

// Result of one cycle.
type Result struct {
	Samples   []metrics.Sample // 3.x/4.x: collection time (the gateway keeps no history); 5.x: the /dtapi timestamp
	State     []metrics.Sample
	Pull      metrics.PullResult
	Inventory *Inventory // set when a changed inventory was read
}

// Cycle reads the inventory hourly and the statistics of every known volume and pool.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0, t0 := col.c.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypePowerFlex, Instance: src.Name}}
	var errs []error
	if col.inv == nil || now.Sub(col.invAt) >= time.Hour {
		inv, err := col.c.ReadInventory(ctx, now)
		if err == nil && !col.allow(inv) {
			// An empty or much thinner volume list (MDM switchover) keeps
			// the last good inventory; the next cycle reads again.
			inv = nil
		}
		if err != nil {
			errs = append(errs, err)
		} else if inv != nil {
			prev := col.inv
			if prev == nil && col.Dir != "" && slices.ContainsFunc(inv.Volumes, func(v Volume) bool { return v.sizeUnread != "" }) {
				prev = loadFile(filepath.Join(col.Dir, sources.SafeName("powerflex-"+inv.Name+".json"))) // after a restart
			}
			keepSizes(inv, prev)
			for _, p := range inv.Problems {
				slog.Warn("powerflex: "+p, "instance", src.Name)
			}
			col.skipped = len(inv.Problems)
			col.inv, col.invAt = inv, now
			metrics.SourceInfo(config.TypePowerFlex, col.c.src.Name, inv.Version) // 3.6 and 4.6 both on site
			// Saved on every (hourly) read: a lost or broken file comes back
			// within the hour. The build key ignores collected: no rebuild.
			if col.Dir != "" {
				if err := inv.Save(col.Dir); err != nil {
					errs = append(errs, err)
				}
			}
			if h := inv.Hash(); h != col.lastHash {
				col.lastHash, r.Inventory = h, inv
			}
		}
	}
	inv := col.inv
	if inv == nil {
		return col.finish(r, t0, c0, errors.Join(errs...))
	}

	volIDs := make([]string, len(inv.Volumes))
	for i, v := range inv.Volumes {
		volIDs[i] = v.ID
	}
	poolIDs := make([]string, len(inv.Pools))
	for i, p := range inv.Pools {
		poolIDs[i] = p.ID
	}
	got := Stats{"Volume": {}, "StoragePool": {}}
	// at: the samples' time. Gen1 keeps no history (collection time); 5.x
	// answers carry the source timestamp (no-gap rule 2).
	at := now
	var srcAt time.Time
	fetch := func(vols, pools []string) {
		for i := 0; i == 0 || i < len(vols); i += col.Batch {
			end := min(i+col.Batch, len(vols))
			p := pools
			if i > 0 {
				p = nil
			}
			var st Stats
			var err error
			if inv.Gen2 {
				var t time.Time
				if col.c.dtapiMissing() {
					st, err = col.c.QueryStats(ctx, vols[i:end], p)
				} else {
					st, t, err = col.c.gen2Stats(ctx, vols[i:end], p)
					srcAt = later(srcAt, t)
					// /dtapi is not on this server (404/405/501/303/HTML): the
					// Gen1 query, remembered for an hour.
					if err != nil && isMissing(err) {
						if st1, err1 := col.c.QueryStats(ctx, vols[i:end], p); err1 == nil {
							col.c.learnSet("dtapi", 1)
							st, err = st1, nil
						}
					}
				}
			} else {
				st, err = col.c.QueryStats(ctx, vols[i:end], p)
			}
			if err != nil {
				errs = append(errs, err)
			}
			for typ, m := range st {
				if got[typ] == nil {
					got[typ] = map[string]map[string]json.RawMessage{}
				}
				for id, v := range m {
					got[typ][id] = v
				}
			}
		}
	}
	nErr := len(errs)
	fetch(volIDs, poolIDs)
	// Upgraded to 5.x since the last inventory: the old statistics call now
	// refuses EC objects. Read the inventory again next cycle instead of in
	// up to an hour, so the gap is one cycle.
	if !inv.Gen2 && upgradedToGen2(errs[nErr:]) {
		col.invAt = time.Time{}
	}
	missingOf := func() []string {
		var m []string
		for _, id := range volIDs {
			if got["Volume"][id] == nil {
				m = append(m, id)
			}
		}
		return m
	}
	missing := missingOf()
	// Volumes deleted since the inventory (a PVC deleted in OpenShift): the
	// gateway refused a batch for them or left them out. Read the volume
	// list again, drop them, and ask for the rest (gone.go).
	refused := anyGone(errs[nErr:])
	pruned := false
	if refused || len(missing) > 0 && len(missing) < len(volIDs) {
		if _, changed := col.dropDeleted(ctx, now, refused); changed {
			inv, pruned = col.inv, true
			col.lastHash, r.Inventory = inv.Hash(), inv // the topology drops the deleted volumes now, not in up to an hour
			volIDs = volIDs[:0]
			for _, v := range inv.Volumes {
				volIDs = append(volIDs, v.ID)
			}
			missing = missingOf()
		}
		if pruned || refused {
			// A refusal named a volume that is gone now: not the source's fault.
			errs = append(errs[:nErr], withoutGone(errs[nErr:])...)
		}
	}
	// No-gap rule 4: re-fetch volumes that did not answer, once. After a
	// refused batch the pools of the first batch are asked again too.
	if len(missing) > 0 && (pruned || len(missing) < len(volIDs)) {
		var pools []string
		if len(got["StoragePool"]) < len(poolIDs) {
			pools = poolIDs
		}
		fetch(missing, pools)
	}
	// Disk latency: best effort, one call per batch; a refusal only loses that check.
	if len(inv.Devices) > 0 && inv.Gen2 {
		if st, err := col.c.gen2DeviceStats(ctx, inv); err == nil {
			got["Device"] = st["Device"]
		}
	} else if len(inv.Devices) > 0 {
		got["Device"] = map[string]map[string]json.RawMessage{}
		for i := 0; i < len(inv.Devices); i += col.Batch {
			end := min(i+col.Batch, len(inv.Devices))
			ids := make([]string, 0, end-i)
			for _, d := range inv.Devices[i:end] {
				ids = append(ids, d.ID)
			}
			st, err := col.c.QueryDeviceStats(ctx, ids)
			if err != nil {
				break
			}
			for id, v := range st["Device"] {
				got["Device"][id] = v
			}
		}
	}
	// A source time in the future or over 15 minutes old is a clock problem: use ours.
	if !srcAt.IsZero() && !srcAt.After(now.Add(time.Minute)) && now.Sub(srcAt) < 15*time.Minute {
		at = srcAt
	}
	r.Samples = Samples(inv, got, at)
	recv := 0
	for _, id := range volIDs {
		if got["Volume"][id] != nil {
			recv++
		}
	}
	r.Pull.Objects = recv + len(got["StoragePool"])
	r.Pull.Progress = 1
	if len(volIDs) > 0 {
		r.Pull.Progress = float64(recv) / float64(len(volIDs))
		if recv < len(volIDs) {
			// Volumes come and go (a PVC deleted, a volume removed by hand):
			// a volume with no statistics is "fewer objects" only on real
			// evidence, a statistics call that failed or nothing at all
			// answered. Otherwise it was removed since the volume list (read
			// again at most every RecheckEvery) or gives no numbers (unmapped,
			// idle on 5.x): a note, the source stays working.
			if err := sources.Absent(config.TypePowerFlex, src.Name, fetchFailed(errs[nErr:]), recv, len(volIDs), "volumes in statistics",
				fmt.Sprintf("removed since the last volume list, read again within %v, or unmapped/idle", RecheckEvery), httpx.ErrIncomplete); err != nil {
				errs = append(errs, err)
			} else {
				r.Pull.Progress = 1 // all there is answered: not "finished 98%"
			}
		}
	}
	base := []metrics.Label{metrics.L("instance", src.Name), metrics.L("system", inv.System)}
	r.State = append(r.State,
		// Always written (also 0), so a re-emitted old count never outlives the fix.
		metrics.NewSample("sanset_pull_missing_objects", float64(len(volIDs)-recv), now,
			metrics.L("source", config.TypePowerFlex), metrics.L("instance", src.Name)),
		// Kinds of objects or values the last inventory could not read (log says which); 0 = none.
		metrics.NewSample("sanset_pull_unreadable_objects", float64(col.skipped), now,
			metrics.L("source", config.TypePowerFlex), metrics.L("instance", src.Name)),
		metrics.NewSample("sanset_powerflex_volumes", float64(len(inv.Volumes)), now, base...),
		metrics.NewSample("sanset_powerflex_sdcs", float64(len(inv.SDCs)), now, base...))
	r.State = append(r.State, poolProvisioned(inv, now)...) // from the inventory's volumes, no call (mdm.go)
	r.State = append(r.State, LimitSamples(inv, now)...)
	return col.finish(r, t0, c0, errors.Join(errs...))
}

// keepSizes gives a volume whose size the gateway sent as no number the size
// the previous inventory had for it (0 when there is none).
func keepSizes(inv, prev *Inventory) {
	if prev == nil {
		return
	}
	var old map[string]int64
	for i, v := range inv.Volumes {
		if v.sizeUnread == "" {
			continue
		}
		if old == nil {
			old = make(map[string]int64, len(prev.Volumes))
			for _, p := range prev.Volumes {
				old[p.ID] = p.SizeInKb
			}
		}
		inv.Volumes[i].SizeInKb = old[v.ID]
	}
}

// upgradedToGen2 says whether a statistics error is a 5.x gateway refusing
// the Gen1 call for an EC object ("... has GenType EC, which is not supported by this API").
func upgradedToGen2(errs []error) bool {
	for _, err := range errs {
		if err != nil && strings.Contains(err.Error(), "GenType EC") {
			return true
		}
	}
	return false
}

func (col *Collector) finish(r Result, t0 time.Time, c0 httpx.Stats, err error) (Result, error) {
	c1 := col.c.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

// PoolLabels gives each pool id the name SANset shows and puts in the
// "pool" metric label: the pool name, or "PD/pool" where that name is used in
// more than one protection domain of the system (PowerFlex keeps pool names
// unique per protection domain only). Without it two pools named SP1 wrote
// one series, each overwriting the other's capacity and rebuild numbers.
func (inv *Inventory) PoolLabels() map[string]string {
	pds := map[string]map[string]bool{} // pool name -> protection domains using it
	for _, p := range inv.Pools {
		if pds[p.Name] == nil {
			pds[p.Name] = map[string]bool{}
		}
		pds[p.Name][p.PDID] = true
	}
	pdName := map[string]string{}
	for _, d := range inv.PDs {
		pdName[d.ID] = cmpOr(d.Name, d.ID)
	}
	out := make(map[string]string, len(inv.Pools))
	for _, p := range inv.Pools {
		name := cmpOr(p.Name, p.ID)
		if len(pds[p.Name]) > 1 {
			name = cmpOr(pdName[p.PDID], cmpOr(p.PDID, "?")) + "/" + name
		}
		out[p.ID] = name
	}
	return out
}

// Samples turns a statistics answer into samples.
func Samples(inv *Inventory, st Stats, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	poolName := inv.PoolLabels()
	for _, v := range inv.Volumes {
		props := st["Volume"][v.ID]
		if props == nil {
			continue
		}
		labels := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", poolName[v.PoolID]), metrics.L("volume", v.Name), metrics.L("volume_id", v.ID)}
		for _, dir := range []string{"read", "write"} {
			D := strings.ToUpper(dir[:1]) + dir[1:]
			var bw, lat BWC
			if json.Unmarshal(props["userData"+D+"Bwc"], &bw) == nil {
				if iops, bps, ok := bw.Rate(); ok {
					out = append(out,
						metrics.NewSample("sanset_powerflex_volume_"+dir+"_iops", iops, now, labels...),
						metrics.NewSample("sanset_powerflex_volume_"+dir+"_bytes_per_second", bps, now, labels...))
				}
			}
			if json.Unmarshal(props["userDataSdc"+D+"Latency"], &lat) == nil {
				if us, ok := lat.AvgLatencyUs(); ok {
					out = append(out, metrics.NewSample("sanset_powerflex_volume_"+dir+"_latency_ms", us/1000, now, labels...))
				}
			}
		}
	}
	for _, p := range inv.Pools {
		props := st["StoragePool"][p.ID]
		if props == nil {
			continue
		}
		labels := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", poolName[p.ID])}
		for _, c := range poolCapacity(props, p.SparePct) {
			out = append(out, metrics.NewSample(c.name, c.bytes, now, labels...))
		}
	}
	out = append(out, poolActivity(inv, st, now)...)
	out = append(out, diskLatency(inv, st, now)...)
	out = append(out, sdsRebalance(inv, st, now)...)
	out = append(out, sdsStates(inv, now)...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type capSample struct {
	name  string
	bytes float64
}

// poolCapacity reports a pool's usable capacity, not raw. maxCapacityInKb
// and capacityInUseInKb count both copies of the mesh mirror. Usable comes
// from the gateway's net fields (used = netCapacityInUseInKb, total = net
// used + netUnusedCapacityInKb, which leave the spare out); without them,
// raw less the spare share, / 2 (2-copy mirror, an on-site assumption:
// docs/powerflex.md). Raw is kept as *_raw_* metrics.
func poolCapacity(props map[string]json.RawMessage, sparePct int) []capSample {
	kb := func(prop string) (float64, bool) {
		v, ok := num(props[prop])
		return v * 1024, ok
	}
	var out []capSample
	rawMax, okMax := kb("maxCapacityInKb")
	rawUsed, okUsed := kb("capacityInUseInKb")
	netUsed, okNU := kb("netCapacityInUseInKb")
	netFree, okNF := kb("netUnusedCapacityInKb")
	if okMax {
		out = append(out, capSample{"sanset_powerflex_pool_raw_capacity_bytes", rawMax})
	}
	if okUsed {
		out = append(out, capSample{"sanset_powerflex_pool_raw_used_bytes", rawUsed})
	}
	switch {
	case okNU && okNF:
		out = append(out, capSample{"sanset_powerflex_pool_capacity_bytes", netUsed + netFree}, capSample{"sanset_powerflex_pool_used_bytes", netUsed})
	case okMax && okUsed:
		out = append(out, capSample{"sanset_powerflex_pool_capacity_bytes", rawMax * (1 - float64(min(max(sparePct, 0), 99))/100) / 2}, capSample{"sanset_powerflex_pool_used_bytes", rawUsed / 2})
	}
	if v, ok := kb("capacityAvailableForVolumeAllocationInKb"); ok {
		out = append(out, capSample{"sanset_powerflex_pool_allocatable_bytes", v}) // already net
	}
	return out
}

// poolActivity is each pool's user IOPS, rebuild and rebalance traffic and
// the capacity not fully protected, the inputs of the "is PowerFlex busy
// healing itself" check.
func poolActivity(inv *Inventory, st Stats, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	poolName := inv.PoolLabels()
	for _, p := range inv.Pools {
		props := st["StoragePool"][p.ID]
		if props == nil {
			continue
		}
		labels := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", poolName[p.ID])}
		rate := func(keys ...string) (iops, bps float64, ok bool) {
			for _, k := range keys {
				var b BWC
				if json.Unmarshal(props[k], &b) != nil {
					continue
				}
				if i, by, good := b.Rate(); good {
					iops, bps, ok = iops+i, bps+by, true
				}
			}
			return
		}
		if i, _, ok := rate("primaryReadBwc"); ok {
			out = append(out, metrics.NewSample("sanset_powerflex_pool_read_iops", i, now, labels...))
		}
		if i, _, ok := rate("primaryWriteBwc"); ok {
			out = append(out, metrics.NewSample("sanset_powerflex_pool_write_iops", i, now, labels...))
		}
		if _, b, ok := rate("fwdRebuildReadBwc", "fwdRebuildWriteBwc", "bckRebuildReadBwc", "bckRebuildWriteBwc", "normRebuildReadBwc", "normRebuildWriteBwc"); ok {
			out = append(out, metrics.NewSample("sanset_powerflex_pool_rebuild_bytes_per_second", b, now, labels...))
		}
		if _, b, ok := rate("rebalanceReadBwc", "rebalanceWriteBwc"); ok {
			out = append(out, metrics.NewSample("sanset_powerflex_pool_rebalance_bytes_per_second", b, now, labels...))
		}
		var deg float64
		seen := false
		for _, k := range []string{"degradedHealthyCapacityInKb", "degradedFailedCapacityInKb", "failedCapacityInKb"} {
			if kb, ok := num(props[k]); ok {
				deg, seen = deg+kb*1024, true
			}
		}
		if seen {
			out = append(out, metrics.NewSample("sanset_powerflex_pool_degraded_bytes", deg, now, labels...))
		}
	}
	return out
}

// diskLatency is the slowest disk of each SDS in each pool: one series per
// SDS and pool rather than per disk, enough to name the server with the bad disk.
func diskLatency(inv *Inventory, st Stats, now time.Time) []metrics.Sample {
	if len(st["Device"]) == 0 {
		return nil
	}
	sdsName, poolName := map[string]string{}, inv.PoolLabels()
	for _, s := range inv.SDSs {
		sdsName[s.ID] = s.Name
	}
	type key struct{ sds, pool, dir string }
	worst := map[key]float64{}
	for _, d := range inv.Devices {
		props := st["Device"][d.ID]
		if props == nil {
			continue
		}
		for dir, prop := range map[string]string{"read": "avgReadLatencyInMicrosec", "write": "avgWriteLatencyInMicrosec"} {
			us, ok := num(props[prop])
			if !ok {
				continue
			}
			k := key{sdsName[d.SDSID], poolName[d.PoolID], dir}
			if k.sds == "" {
				k.sds = d.SDSID
			}
			if v, ok := worst[k]; !ok || us/1000 > v {
				worst[k] = us / 1000
			}
		}
	}
	keys := make([]key, 0, len(worst))
	for k := range worst {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.sds+"\x00"+a.pool+"\x00"+a.dir < b.sds+"\x00"+b.pool+"\x00"+b.dir
	})
	var out []metrics.Sample
	for _, k := range keys {
		ms := worst[k]
		out = append(out, metrics.NewSample("sanset_powerflex_sds_disk_"+k.dir+"_latency_ms", ms, now,
			metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", k.pool), metrics.L("sds", k.sds)))
	}
	return out
}

// Probe logs in, reads the inventory and one statistics call.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypePowerFlex, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	if err := rec.Step("login", func() (int, error) { return 0, c.Login(ctx) }); err != nil {
		return rec.Finish(err)
	}
	c.mu.Lock()
	rec.R.Note("auth", map[string]string{"bearer": "4.x /rest/auth/login", "basic": "3.x /api/login"}[c.mode])
	c.mu.Unlock()
	var inv *Inventory
	if err := rec.Step("inventory (system, pools, volumes, sdcs)", func() (n int, err error) {
		inv, err = c.ReadInventory(ctx, now)
		if inv != nil {
			n = len(inv.Volumes) + len(inv.SDCs) + len(inv.Pools)
		}
		return n, err
	}); err != nil {
		return rec.Finish(err)
	}
	rec.R.Version = inv.Version
	for _, p := range inv.Problems {
		rec.R.Check(probe.Warn, "unreadable data", p)
	}
	rec.R.Note("volumes", strconv.Itoa(len(inv.Volumes)))
	rec.R.Note("sdcs", strconv.Itoa(len(inv.SDCs)))
	rec.R.Note("system id", inv.SystemID)
	osTypes := map[string]int{}
	for _, s := range inv.SDCs {
		osTypes[cmp.Or(s.OS, "(empty)")]++
	}
	var osl []string
	for _, k := range slices.Sorted(maps.Keys(osTypes)) {
		osl = append(osl, fmt.Sprintf("%s %d", k, osTypes[k]))
	}
	rec.R.Note("sdc os types", strings.Join(osl, ", "))
	unk := map[string]bool{}
	for _, n := range inv.SDSs {
		if !SDSStateKnown(n.State) {
			unk[n.State] = true
		}
	}
	if len(unk) > 0 {
		rec.R.Check(probe.Warn, "unknown node states", fmt.Sprintf("storage nodes report states SANset does not know (%s): they are not counted as down", strings.Join(slices.Sorted(maps.Keys(unk)), ", ")))
	}
	pds := map[string]map[string]bool{} // pool name -> protection domains
	for _, p := range inv.Pools {
		if pds[p.Name] == nil {
			pds[p.Name] = map[string]bool{}
		}
		pds[p.Name][p.PDID] = true
	}
	var dup []string
	for _, k := range slices.Sorted(maps.Keys(pds)) {
		if len(pds[k]) > 1 {
			dup = append(dup, fmt.Sprintf("%s (%d)", k, len(pds[k])))
		}
	}
	rec.R.Note("pool names in several protection domains", cmp.Or(strings.Join(dup, ", "), "none"))
	col := NewCollector(c, "")
	col.inv, col.invAt = inv, now
	var res Result
	err := rec.Step("statistics", func() (int, error) {
		var err error
		res, err = col.Cycle(ctx, now)
		return res.Pull.Objects, err
	})
	rec.R.Objects = res.Pull.Objects
	rec.R.Note("samples", strconv.Itoa(len(res.Samples)))
	c.mu.Lock()
	if inv.Gen2 {
		rec.R.Note("statistics query", "5.x /dtapi metrics")
	} else {
		rec.R.Note("statistics query", map[bool]string{false: "bulk", true: "per-type"}[c.perType])
	}
	c.mu.Unlock()
	rec.R.Note("generation", map[bool]string{false: "Gen1 (3.x/4.x)", true: "Gen2 (5.x, erasure coding)"}[inv.Gen2])
	if n := inv.mapAllCount(); n > 0 {
		rec.R.Note("mapped to all SDCs", fmt.Sprintf("%d volumes have mappingToAllSdcsEnabled: counted as mapped to every SDC (%d), never as unmapped", n, len(inv.SDCs)))
	}
	c.mu.Lock()
	if c.poolNamesErr != "" {
		rec.R.Check(probe.Warn, "5.x pool metrics", "the pool metric names SANset asks were refused ("+c.poolNamesErr+"): read all pool metrics instead (1 call, larger answer)")
	}
	c.mu.Unlock()
	if inv.Gen2 {
		c.probeGen2(ctx, rec, inv)
		return rec.Finish(err)
	}
	c.probeNetCapacity(ctx, rec, inv)
	return rec.Finish(err)
}

// probeNetCapacity asks, for the field check only, the net (after data
// reduction) capacity of pools and of up to 50 VTrees, which reclaim will
// need. Each is its own call so an unknown property cannot hide the other.
// Best effort: noted, never failing the probe.
func (c *Client) probeNetCapacity(ctx context.Context, rec *probe.Recorder, inv *Inventory) {
	var pools []string
	for _, p := range inv.Pools {
		pools = append(pools, p.ID)
	}
	if len(pools) > 0 {
		rec.Step("pool net capacity (field check)", func() (int, error) {
			out := Stats{}
			err := c.query(ctx, []selected{{"StoragePool", pools, []string{"netCapacityInUseInKb", "netUnusedCapacityInKb"}}}, &out)
			return len(out["StoragePool"]), err
		})
	}
	var vts []struct {
		ID string `json:"id"`
	}
	if rec.Step("vtrees (field check)", func() (int, error) { return len(vts), c.get(ctx, "/api/types/VTree/instances", &vts) }) != nil || len(vts) == 0 {
		return
	}
	ids := make([]string, 0, 50)
	for _, v := range vts[:min(50, len(vts))] {
		ids = append(ids, v.ID)
	}
	rec.Step("vtree net capacity (field check)", func() (int, error) {
		out := Stats{}
		err := c.query(ctx, []selected{{"VTree", ids, []string{"netCapacityInUseInKb", "baseNetCapacityInUseInKb", "snapNetCapacityInUseInKb"}}}, &out)
		return len(out["VTree"]), err
	})
}

// fetchFailed: a statistics call itself failed (not a refusal that only
// named volumes removed since the list).
func fetchFailed(errs []error) bool {
	return len(withoutGone(errs)) > 0
}

// sdsRebalance is each SDS's rebalance traffic in each pool, bytes/s: the
// sum of its disks' rebalance read and write (Device rebalanceReadBwc /
// rebalanceWriteBwc). One series per SDS and pool, only where it moves data.
func sdsRebalance(inv *Inventory, st Stats, now time.Time) []metrics.Sample {
	if len(st["Device"]) == 0 {
		return nil
	}
	sdsName, poolName := map[string]string{}, inv.PoolLabels()
	for _, s := range inv.SDSs {
		sdsName[s.ID] = s.Name
	}
	type key struct{ sds, pool string }
	sum := map[key]float64{}
	for _, d := range inv.Devices {
		props := st["Device"][d.ID]
		if props == nil {
			continue
		}
		for _, prop := range []string{"rebalanceReadBwc", "rebalanceWriteBwc"} {
			var bw BWC
			if json.Unmarshal(props[prop], &bw) != nil {
				continue
			}
			if _, bps, ok := bw.Rate(); ok && bps > 0 {
				k := key{cmp.Or(sdsName[d.SDSID], d.SDSID), poolName[d.PoolID]}
				sum[k] += bps
			}
		}
	}
	keys := make([]key, 0, len(sum))
	for k := range sum {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].sds+"\x00"+keys[i].pool < keys[j].sds+"\x00"+keys[j].pool })
	var out []metrics.Sample
	for _, k := range keys {
		out = append(out, metrics.NewSample("sanset_powerflex_sds_rebalance_bytes_per_second", sum[k], now,
			metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", k.pool), metrics.L("sds", k.sds)))
	}
	return out
}

// sdsStates is each SDS's state from the inventory as a gauge (1, the state
// a label), sent every cycle like the rest (no-gap rule 1): the diagnosis
// names a failed SDS without waiting for the hourly topology build.
func sdsStates(inv *Inventory, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, s := range inv.SDSs {
		st := s.State
		if s.MDMConn != "" && !strings.EqualFold(s.MDMConn, "connected") {
			st = s.MDMConn // cut off from the MDM: down whatever its last state said
		}
		if st == "" {
			continue
		}
		out = append(out, metrics.NewSample("sanset_powerflex_sds_state", 1, now,
			metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("sds", cmp.Or(s.Name, s.ID)), metrics.L("state", st)))
	}
	return out
}

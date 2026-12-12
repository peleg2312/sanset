package vast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
)

// Inventory is what SANset keeps of one VAST cluster (saved hourly as
// vast-<source>.json for the topology build).
type Inventory struct {
	Name      string    `json:"name"`    // source name
	Cluster   string    `json:"cluster"` // cluster name
	GUID      string    `json:"guid,omitempty"`
	PSNT      string    `json:"psnt,omitempty"`
	Version   string    `json:"version,omitempty"`
	API       string    `json:"api,omitempty"` // the API root that answered: /api/v5 ...
	State     string    `json:"state,omitempty"`
	Collected time.Time `json:"collected"`
	Capacity  Capacity  `json:"capacity"`
	CNodes    []Node    `json:"cnodes,omitempty"`
	DNodes    []Node    `json:"dnodes,omitempty"`
	Tenants   []string  `json:"tenants,omitempty"`
	VIPPools  []VIPPool `json:"vip_pools,omitempty"`
	Views     []View    `json:"views,omitempty"`
	Quotas    []Quota   `json:"quotas,omitempty"`
	Volumes   []Volume  `json:"volumes,omitempty"`
	Hosts     []Host    `json:"hosts,omitempty"`
	// QoSPolicies: VMS QoS policies (qospolicies/); QoSRead says the call
	// answered (an empty list then means "read, none").
	QoSPolicies []QoSPolicy `json:"qos_policies,omitempty"`
	QoSRead     bool        `json:"qos_read,omitempty"`
	// Mapping says how volume-to-host mappings were read: "blockmappings",
	// "volume field", "per host" or "" (no block on this cluster/version).
	Mapping string `json:"mapping,omitempty"`
	// Problems are parts that could not be read (logged; probe shows them).
	Problems []string `json:"-"`
	// Absent are collections this version does not have (404), for probe.
	Absent []string `json:"-"`
}

// Capacity of the cluster in bytes; 0 = not reported.
type Capacity struct {
	PhysicalBytes     int64   `json:"physical_bytes,omitempty"`      // usable physical space
	PhysicalUsedBytes int64   `json:"physical_used_bytes,omitempty"` // after data reduction
	LogicalBytes      int64   `json:"logical_bytes,omitempty"`
	LogicalUsedBytes  int64   `json:"logical_used_bytes,omitempty"` // what clients wrote
	DRR               float64 `json:"drr,omitempty"`                // data reduction ratio (logical/physical used)
}

// Node is a CNode or DNode.
type Node struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	IP    string `json:"ip,omitempty"`
	State string `json:"state,omitempty"`
	Box   string `json:"box,omitempty"`
}

// VIPPool is a pool of virtual IPs clients connect to.
type VIPPool struct {
	Name  string   `json:"name"`
	Role  string   `json:"role,omitempty"`
	CNode []string `json:"cnodes,omitempty"`
}

// View is a VAST view: a path exported over NFS, SMB, S3, or a block subsystem.
type View struct {
	ID        string   `json:"id"`
	Path      string   `json:"path"`
	Name      string   `json:"name,omitempty"` // alias, share or bucket name
	Tenant    string   `json:"tenant,omitempty"`
	Protocols []string `json:"protocols,omitempty"`
	UsedBytes int64    `json:"used_bytes,omitempty"` // logical
	QoSPolicy string   `json:"qos_policy,omitempty"` // the QoS policy's id or name as VMS sent it ("" = none)
}

// Block says whether the view is a block (NVMe/TCP) subsystem.
func (v View) Block() bool {
	for _, p := range v.Protocols {
		if strings.EqualFold(p, "BLOCK") || strings.Contains(strings.ToUpper(p), "NVME") {
			return true
		}
	}
	return false
}

// Quota is a directory quota.
type Quota struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Path      string `json:"path"`
	Tenant    string `json:"tenant,omitempty"`
	HardBytes int64  `json:"hard_bytes,omitempty"`
	SoftBytes int64  `json:"soft_bytes,omitempty"`
	UsedBytes int64  `json:"used_bytes,omitempty"`
}

// Volume is a block volume (NVMe namespace).
type Volume struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	UUID      string   `json:"uuid,omitempty"`
	NGUID     string   `json:"nguid,omitempty"`
	SizeBytes int64    `json:"size_bytes,omitempty"`
	UsedBytes int64    `json:"used_bytes,omitempty"`
	View      string   `json:"view,omitempty"` // the subsystem view's path or name
	ViewID    string   `json:"view_id,omitempty"`
	Tenant    string   `json:"tenant,omitempty"`
	State     string   `json:"state,omitempty"`
	Hosts     []string `json:"hosts,omitempty"` // block host ids
	// HostCount is VMS's own count (mapped_block_host_count): a volume
	// whose hosts were not read still says whether it is mapped.
	HostCount int `json:"host_count,omitempty"`
}

// Host is a block host (an NVMe initiator: an ESXi host, an OpenShift node).
type Host struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	NQN    string `json:"nqn,omitempty"`
	Tenant string `json:"tenant,omitempty"`
	OS     string `json:"os,omitempty"`
	// Volumes is VMS's own count of mapped volumes.
	Volumes int `json:"volumes,omitempty"`
}

// Hash is stable for the same content (Collected excluded).
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes dir/vast-<name>.json atomically.
func (inv *Inventory) Save(dir string) error {
	return sources.SaveJSON(dir, "vast-"+inv.Name+".json", inv)
}

// LoadDir reads every saved VAST inventory in dir.
func LoadDir(dir string) ([]*Inventory, error) {
	return sources.LoadJSONFiles[Inventory](dir, "vast-", config.TypeVAST, nil)
}

// Field selections: only what SANset uses (the load rules). A version that
// refuses fields= is asked without it (Client.List).
var (
	fCluster = []string{"id", "name", "guid", "psnt", "sw_version", "build", "version", "state", "status",
		"physical_space", "physical_space_tb", "usable_capacity", "usable_capacity_tb", "usable_capacity_bytes",
		"physical_space_in_use", "physical_space_in_use_tb", "logical_space", "logical_space_tb",
		"logical_space_in_use", "logical_space_in_use_tb", "drr", "drr_text", "data_reduction_ratio",
		"rd_iops", "wr_iops", "rd_bw", "wr_bw", "rd_latency", "wr_latency", "iops", "bw", "latency"}
	fNode   = []string{"id", "name", "hostname", "ip", "mgmt_ip", "data_ip", "state", "status", "enabled", "cbox", "dbox", "box"}
	fView   = []string{"id", "path", "alias", "name", "share", "bucket", "tenant_name", "tenant", "protocols", "logical_capacity", "used_capacity", "qos_policy_id", "qos_policy"}
	fQuota  = []string{"id", "name", "path", "tenant_name", "tenant", "hard_limit", "soft_limit", "used_capacity", "used_effective_capacity"}
	fVolume = []string{"id", "name", "uuid", "nguid", "size", "capacity", "used", "used_capacity", "view_id", "view", "view_path", "full_path", "tenant_name", "state", "mapped_block_host_count", "block_hosts", "block_host_ids", "hosts"}
	fHost   = []string{"id", "name", "nqn", "tenant_name", "os_type", "os", "mapped_volume_count"}
)

// ReadInventory reads the whole inventory: one paged list per collection.
// Only clusters/ must answer; a collection this version does not have (404)
// is left empty and named in Absent; a refused one (403) is a Problem.
func (c *Client) ReadInventory(ctx context.Context, now time.Time) (*Inventory, error) {
	inv := &Inventory{Name: c.src.Name, Collected: now}
	cls, err := c.List(ctx, "clusters", nil, fCluster)
	if err != nil {
		return nil, fmt.Errorf("vast clusters: %w", err)
	}
	if len(cls) == 0 {
		return nil, fmt.Errorf("vast clusters: the VMS lists no cluster")
	}
	cl := obj(cls[0])
	inv.Cluster = firstNonEmpty(cl.str("name"), c.src.Name)
	inv.GUID, inv.PSNT = cl.str("guid"), cl.str("psnt")
	inv.Version = cl.str("sw_version", "build", "version", "sys_version")
	inv.State = cl.str("state", "status")
	inv.API = c.Base()
	inv.Capacity = capacityOf(cl)

	read := func(coll string, fields []string, q url.Values) []map[string]json.RawMessage {
		items, err := c.List(ctx, coll, q, fields)
		switch {
		case err != nil && missing(err):
			inv.Absent = append(inv.Absent, coll)
		case err != nil:
			inv.Problems = append(inv.Problems, fmt.Sprintf("%s not read: %v", coll, err))
		}
		return items
	}
	for _, m := range read("cnodes", fNode, nil) {
		inv.CNodes = append(inv.CNodes, nodeOf(obj(m), "cbox"))
	}
	for _, m := range read("dnodes", fNode, nil) {
		inv.DNodes = append(inv.DNodes, nodeOf(obj(m), "dbox"))
	}
	for _, m := range read("tenants", []string{"id", "name"}, nil) {
		if n := obj(m).str("name"); n != "" {
			inv.Tenants = append(inv.Tenants, n)
		}
	}
	for _, m := range read("vippools", []string{"id", "name", "role", "cnode_ids", "cnodes"}, nil) {
		o := obj(m)
		inv.VIPPools = append(inv.VIPPools, VIPPool{Name: o.str("name"), Role: o.str("role"), CNode: o.list("cnode_ids", "cnodes")})
	}
	viewPath := map[string]string{}
	for _, m := range read("views", fView, nil) {
		o := obj(m)
		v := View{ID: o.str("id"), Path: o.str("path"), Name: o.str("alias", "share", "bucket", "name"), Tenant: o.str("tenant_name", "tenant"),
			Protocols: o.list("protocols")}
		if b, ok := o.bytes("logical_capacity", "used_capacity"); ok {
			v.UsedBytes = b
		}
		v.QoSPolicy = o.str("qos_policy_id", "qos_policy")
		if v.Path == "" && v.ID == "" {
			continue
		}
		viewPath[v.ID] = firstNonEmpty(v.Path, v.Name)
		inv.Views = append(inv.Views, v)
	}
	for _, m := range read("quotas", fQuota, nil) {
		o := obj(m)
		q := Quota{ID: o.str("id"), Name: o.str("name"), Path: o.str("path"), Tenant: o.str("tenant_name", "tenant")}
		q.HardBytes, _ = o.bytes("hard_limit")
		q.SoftBytes, _ = o.bytes("soft_limit")
		q.UsedBytes, _ = o.bytes("used_effective_capacity", "used_capacity")
		if q.Path != "" {
			inv.Quotas = append(inv.Quotas, q)
		}
	}
	vols := read("volumes", fVolume, nil)
	for _, m := range vols {
		o := obj(m)
		v := Volume{ID: o.str("id"), Name: o.str("name"), UUID: o.str("uuid"), NGUID: o.str("nguid", "eui", "eui64"),
			ViewID: o.str("view_id", "view.id"), Tenant: o.str("tenant_name", "tenant"), State: o.str("state")}
		v.SizeBytes, _ = o.bytes("size")
		if u, ok := o.bytes("used", "used_capacity", "capacity.used", "capacity.logical_used", "capacity"); ok {
			v.UsedBytes = u
		}
		v.View = firstNonEmpty(viewPath[v.ViewID], o.str("view_path", "view.path", "view.name"))
		if v.View == "" {
			if fp := o.str("full_path"); fp != "" {
				if i := strings.LastIndex(fp, "/"); i > 0 {
					v.View = fp[:i]
				}
			}
		}
		if n, ok := o.num("mapped_block_host_count"); ok {
			v.HostCount = int(n)
		}
		v.Hosts = o.list("block_host_ids", "block_hosts", "hosts")
		if v.ID == "" || v.Name == "" {
			continue
		}
		inv.Volumes = append(inv.Volumes, v)
	}
	for _, m := range read("blockhosts", fHost, nil) {
		o := obj(m)
		h := Host{ID: o.str("id"), Name: o.str("name"), NQN: o.str("nqn"), Tenant: o.str("tenant_name", "tenant"), OS: o.str("os_type", "os")}
		if n, ok := o.num("mapped_volume_count"); ok {
			h.Volumes = int(n)
		}
		if h.ID != "" {
			inv.Hosts = append(inv.Hosts, h)
		}
	}
	if len(inv.Volumes) > 0 {
		c.readMappings(ctx, inv)
	}
	c.readQoS(ctx, inv)
	sort.Slice(inv.Volumes, func(i, j int) bool { return inv.Volumes[i].ID < inv.Volumes[j].ID })
	return inv, nil
}

func nodeOf(o obj, box string) Node {
	n := Node{ID: o.str("id"), Name: o.str("name", "hostname"), IP: o.str("mgmt_ip", "ip", "data_ip"), State: o.str("state", "status"), Box: o.str(box, "box")}
	return n
}

func capacityOf(cl obj) Capacity {
	var c Capacity
	c.PhysicalBytes, _ = cl.bytes("usable_capacity", "physical_space")
	c.PhysicalUsedBytes, _ = cl.bytes("physical_space_in_use")
	c.LogicalBytes, _ = cl.bytes("logical_space")
	c.LogicalUsedBytes, _ = cl.bytes("logical_space_in_use")
	if r, ok := cl.num("drr", "data_reduction_ratio"); ok && r > 0 {
		c.DRR = r
	} else if t := cl.str("drr_text"); t != "" { // "3.2:1"
		var f float64
		if _, err := fmt.Sscanf(t, "%f", &f); err == nil && f > 0 {
			c.DRR = f
		}
	}
	if c.DRR == 0 && c.PhysicalUsedBytes > 0 && c.LogicalUsedBytes > 0 {
		c.DRR = float64(c.LogicalUsedBytes) / float64(c.PhysicalUsedBytes)
	}
	return c
}

// maxHostReads caps the per-host mapping reads in one inventory: hosts past
// it keep the mappings read before (the next hourly read goes on).
const maxHostReads = 300

// readMappings fills Volume.Hosts. In order: the blockmappings collection
// (one paged list), the volumes' own host field (already read), and last
// one volumes/?block_hosts__id=<host> list per host that has volumes.
func (c *Client) readMappings(ctx context.Context, inv *Inventory) {
	byID := map[string]int{}
	for i, v := range inv.Volumes {
		byID[v.ID] = i
	}
	maps, err := c.List(ctx, "blockmappings", nil, nil)
	if err == nil && len(maps) > 0 {
		n := 0
		for _, m := range maps {
			o := obj(m)
			vol := o.str("volume_id", "volume.id", "volume")
			host := o.str("block_host_id", "host_id", "blockhost_id", "block_host.id", "host.id", "block_host", "host")
			if i, ok := byID[vol]; ok && host != "" {
				inv.Volumes[i].Hosts = appendUniq(inv.Volumes[i].Hosts, host)
				n++
			}
		}
		if n > 0 {
			inv.Mapping = "blockmappings"
			return
		}
	} else if err != nil && !missing(err) {
		inv.Problems = append(inv.Problems, fmt.Sprintf("blockmappings not read: %v", err))
	}
	// Host ids may come back as names in the volume field: turn names into ids.
	hostID := map[string]string{}
	for _, h := range inv.Hosts {
		hostID[h.ID], hostID[h.Name] = h.ID, h.ID
	}
	any := false
	for i, v := range inv.Volumes {
		var ids []string
		for _, h := range v.Hosts {
			if id := hostID[h]; id != "" {
				ids = appendUniq(ids, id)
			}
		}
		inv.Volumes[i].Hosts = ids
		any = any || len(ids) > 0
	}
	if any {
		inv.Mapping = "volume field"
		return
	}
	read := 0
	for _, h := range inv.Hosts {
		if h.Volumes == 0 || read >= maxHostReads {
			continue
		}
		read++
		items, err := c.List(ctx, "volumes", url.Values{"block_hosts__id": {h.ID}}, []string{"id"})
		if err != nil {
			if !missing(err) {
				inv.Problems = append(inv.Problems, fmt.Sprintf("volumes of block host %s not read: %v", h.Name, err))
			}
			continue
		}
		for _, m := range items {
			if i, ok := byID[obj(m).str("id")]; ok {
				inv.Volumes[i].Hosts = appendUniq(inv.Volumes[i].Hosts, h.ID)
			}
		}
	}
	if read > 0 {
		inv.Mapping = "per host"
	}
}

func appendUniq(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// DeviceIDs are the ids a host may list for the volume: ESXi shows an NVMe
// namespace as eui.<NGUID, 32 hex>; the NGUID may come with dashes, and some
// hosts print it byte-swapped like a UUID. The volume UUID is tried last.
func (v Volume) DeviceIDs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(h string) {
		if (len(h) == 32 || len(h) == 16) && !seen[h] {
			seen[h] = true
			out = append(out, "eui."+h)
		}
	}
	for _, id := range []string{v.NGUID, v.UUID} {
		h := hexOnly(id)
		if len(h) != 32 {
			add(h)
			continue
		}
		add(h)
		b, _ := hex.DecodeString(h)
		sw := append([]byte(nil), b...)
		for _, r := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
			for i, j := r[0], r[1]-1; i < j; i, j = i+1, j-1 {
				sw[i], sw[j] = sw[j], sw[i]
			}
		}
		add(hex.EncodeToString(sw))
	}
	return out
}

func hexOnly(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, p := range []string{"eui.", "nguid.", "0x"} {
		s = strings.TrimPrefix(s, p)
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			b.WriteRune(r)
		case r == '-' || r == ':' || r == ' ' || r == '{' || r == '}':
		default:
			return ""
		}
	}
	return b.String()
}

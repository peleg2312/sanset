package powerflex

// PowerFlex 5.x (Gen2, erasure-coded "EC" systems).
//
// What changed from 4.x, from Dell's own clients (PyPowerFlex 2.x gen2
// objects, goscaleio GetMetrics, csi-powerflex PowerFlexGen2, the Ansible
// storagepool_v2 sample) and docs/versions.md:
//   - Login is the same PowerFlex Manager bearer login (POST /rest/auth/login).
//   - Inventory stays under /api/types/<Type>/instances. Objects carry
//     genType "EC". SDSs are gone: storage nodes are /api/types/Node, and
//     disks belong to a device group (deviceGroupId, nodeId), which a pool
//     points at (pool deviceGroupId). Pools report spHealthState and
//     protectionScheme (TwoPlusTwo, EightPlusTwo).
//   - querySelectedStatistics refuses EC objects ("has GenType EC, which is
//     not supported by this API"). Numbers come from one POST to
//     /dtapi/rest/v1/metrics/query per resource type:
//     {"resource_type":"volume","ids":[...],"metrics":[...]} ->
//     {"format":"ID_TIMESTAMP_METRIC","timestamps":["2025-08-25T05:24:06Z"],
//      "resources":[{"id":..,"metrics":[{"name":..,"values":[..]}]}]}
//     Values are numbers or numeric strings.
//   - The version check: the REST API version alone is not enough (a 4.5
//     system behind a 5.x PowerFlex Manager reports API 5.x). The system's
//     own version (mdmCluster.master.versionInfo, systemVersionName) or
//     genType "EC" decides.
//
// To keep everything downstream one code path, the Gen2 answers are turned
// into the Gen1 statistics shape (BWC windows of one second, *InKb fields).
// Units are assumptions the probe checks on site: bandwidth KB/s (Dell's
// CSI exports host_*_bandwidth as kbps), latency microseconds, capacity bytes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/probe"
)

const pathMetrics = "/dtapi/rest/v1/metrics/query"

// Metric names Dell's own clients ask for (PyPowerFlex VolumeConstantsGen2,
// StorageNodeConstants; csi-powerflex; Ansible storagepool_v2 sample).
var (
	gen2VolumeMetrics = []string{"host_read_iops", "host_write_iops", "host_read_bandwidth", "host_write_bandwidth",
		"avg_host_read_latency", "avg_host_write_latency"}
	gen2VolumeSpace = []string{"logical_used"}
	gen2PoolMetrics = []string{"physical_total", "physical_used", "physical_free", "raw_used", "logical_used"}
	gen2NodeMetrics = []string{"avg_device_read_latency", "avg_device_write_latency"}
	// gen2PoolActivity are assumed names (Gen1 had primary*/rebuild*/rebalance*
	// windows on the pool). Asked in their own call so an unknown name cannot
	// lose the capacity numbers; a refusal stops asking (Client.noPoolActivity).
	gen2PoolActivity = []string{"host_read_iops", "host_write_iops", "rebuild_bandwidth", "rebalance_bandwidth"}
)

// gen2Answer is one /dtapi metrics answer.
type gen2Answer struct {
	// Timestamps are RFC 3339 strings; epoch numbers are read too (parseTime).
	Timestamps []json.RawMessage `json:"timestamps"`
	Resources  []struct {
		ID      string `json:"id"`
		Metrics []struct {
			Name string `json:"name"`
			// Values: an array (null entries skipped), or one bare value.
			Values json.RawMessage `json:"values"`
		} `json:"metrics"`
	} `json:"resources"`
}

// gen2Values is id -> metric -> latest value.
type gen2Values map[string]map[string]float64

// parse keeps each metric's last value (the newest timestamp) and returns
// that timestamp (zero when absent or unreadable).
func (a gen2Answer) parse(out gen2Values) time.Time {
	for _, r := range a.Resources {
		m := out[r.ID]
		if m == nil {
			m = map[string]float64{}
			out[r.ID] = m
		}
		for _, x := range r.Metrics {
			var vals []json.RawMessage
			if json.Unmarshal(x.Values, &vals) != nil {
				vals = []json.RawMessage{x.Values}
			}
			for i := len(vals) - 1; i >= 0; i-- {
				if v, ok := num(vals[i]); ok {
					m[x.Name] = v
					break
				}
			}
		}
	}
	if len(a.Timestamps) == 0 {
		return time.Time{}
	}
	return parseTime(a.Timestamps[len(a.Timestamps)-1])
}

// queryMetrics asks one resource type's metrics for ids in one POST.
func (c *Client) queryMetrics(ctx context.Context, resType string, ids, names []string) (gen2Values, time.Time, error) {
	out := gen2Values{}
	if len(ids) == 0 {
		return out, time.Time{}, nil
	}
	if c.dtapiMissing() {
		return nil, time.Time{}, fmt.Errorf("powerflex 5.x metrics (%s): /dtapi is %w (learned earlier this hour)", resType, errNotHere)
	}
	var a gen2Answer
	body := metricsBody(resType, ids, names)
	if err := c.withLogin(ctx, func() error { a = gen2Answer{}; return c.http.PostJSON(ctx, pathMetrics, body, &a) }); err != nil {
		if isMissing(err) {
			c.learnSet("dtapi", 1)
		}
		return nil, time.Time{}, fmt.Errorf("powerflex 5.x metrics (%s): %w", resType, err)
	}
	return out, a.parse(out), nil
}

// isGen2 decides from the system object: genType "EC", or a 5.x component version.
func isGen2(genType, versionInfo, systemVersion string) bool {
	if strings.EqualFold(genType, "EC") {
		return true
	}
	return major(versionInfo) >= 5 || major(systemVersion) >= 5
}

// gen2Pool is the pool object fields only Gen2 has.
type gen2Pool struct {
	Pool
	// Spare shadows Pool.SparePct: 13, 13.0 and "13" all read; another value is reported.
	Spare       lnum   `json:"sparePercentage"`
	DeviceGroup string `json:"deviceGroupId"`
	Health      string `json:"spHealthState"`
	GenType     string `json:"genType"` // "EC" on 5.x
	RawGB       lnum   `json:"rawSizeGB"`
	RawGb       lnum   `json:"rawSizeGb"` // the Ansible docs spell it both ways
	wirePoolSettings
}

// gen2Device is one 5.x disk: it belongs to a device group (and node).
type gen2Device struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Node  string `json:"nodeId"`
	SDS   string `json:"sdsId"`
	Group string `json:"deviceGroupId"`
	Pool  string `json:"storagePoolId"`
	MaxKb lnum   `json:"maxCapacityInKb"`
	CapGB lnum   `json:"capacityInGb"`
}

// readGen2Nodes reads storage nodes and their disks (best effort). Each disk
// becomes one Device per pool of its device group, so the per-disk latency
// and the node-down impact work as for SDSs.
func (c *Client) readGen2Nodes(ctx context.Context, inv *Inventory, poolsOfGroup map[string][]string) {
	// PyPowerFlex (gen2/storage_node.py): the 5.x storage node entity is "Node".
	// Where a server lacks it the SDS list is the next way.
	nodes, _, err := listAlt[map[string]json.RawMessage](ctx, c, "Node",
		[]string{"/api/types/Node/instances", "/api/types/Sds/instances"}, nil)
	if err != nil {
		inv.optional("The storage node list", "node-down impact and the per-disk latency check are left out", err)
		return
	}
	devs, badDevs, err := listAlt[gen2Device](ctx, c, "Device2", []string{"/api/types/Device/instances"},
		fanOf("StoragePool", func() []string { _, _, p := c.ids(); return p }, "Device"))
	if err != nil {
		inv.optional("The disk list", "the per-disk latency check is left out", err)
		return
	}
	if len(badDevs) > 0 {
		inv.Problems = append(inv.Problems, fmt.Sprintf("%d disks SANset cannot read: left out (%s)", len(badDevs), preview(badDevs)))
	}
	str := func(m map[string]json.RawMessage, keys ...string) string {
		for _, k := range keys {
			var s string
			if json.Unmarshal(m[k], &s) == nil && s != "" {
				return s
			}
		}
		return ""
	}
	for _, n := range nodes {
		s := SDS{ID: str(n, "id"), Name: str(n, "name"), PDID: str(n, "protectionDomainId"), FaultSet: str(n, "faultSetId"),
			State: str(n, "nodeState", "sdsState", "state"), MDMConn: str(n, "mdmConnectionState")}
		if s.ID != "" {
			inv.SDSs = append(inv.SDSs, s)
		}
	}
	for _, d := range devs {
		node := cmpOr(d.Node, d.SDS)
		kb := d.MaxKb.Int()
		if kb == 0 && d.CapGB.V > 0 {
			kb = int64(d.CapGB.V * 1024 * 1024)
		}
		pools := poolsOfGroup[d.Group]
		if d.Pool != "" {
			pools = []string{d.Pool}
		}
		for _, p := range pools {
			inv.Devices = append(inv.Devices, Device{ID: d.ID, Name: d.Name, SDSID: node, PoolID: p, MaxKb: kb})
		}
	}
	sort.Slice(inv.SDSs, func(i, j int) bool { return inv.SDSs[i].ID < inv.SDSs[j].ID })
	sort.SliceStable(inv.Devices, func(i, j int) bool { return inv.Devices[i].ID < inv.Devices[j].ID })
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// readGen2Space sets AllocBytes from each volume's logical_used (one call per
// batch, best effort). Gen2 reports it per volume, so snapshots need no VTree rule.
func (c *Client) readGen2Space(ctx context.Context, vols []Volume, batch int) error {
	for i := 0; i < len(vols); i += batch {
		end := min(i+batch, len(vols))
		ids := make([]string, 0, end-i)
		for _, v := range vols[i:end] {
			ids = append(ids, v.ID)
		}
		got, _, err := c.queryMetrics(ctx, "volume", ids, gen2VolumeSpace)
		if err != nil {
			return err
		}
		for k := i; k < end; k++ {
			if b, ok := got[vols[k].ID]["logical_used"]; ok && b >= 0 {
				n := int64(b)
				vols[k].AllocBytes = &n
			}
		}
	}
	return nil
}

// readGen2PoolHealth sets Health from spHealthState. Gen2 reports a state, not
// degraded bytes: a pool not "Protected" counts its used data as not fully
// protected (an upper bound, so the impact page says "check first").
func (c *Client) readGen2PoolHealth(ctx context.Context, inv *Inventory, states map[string]string, rawKb map[string]int64) {
	ids := make([]string, len(inv.Pools))
	for i, p := range inv.Pools {
		ids[i] = p.ID
	}
	got, _, err := c.poolMetrics(ctx, ids)
	if err != nil {
		got = gen2Values{}
	}
	for i, p := range inv.Pools {
		st, ok := states[p.ID]
		if !ok || st == "" {
			continue
		}
		h := &PoolHealth{RawBytes: rawKb[p.ID] * 1024}
		if h.RawBytes == 0 {
			h.RawBytes = int64(got[p.ID]["physical_total"])
		}
		if deg := gen2Degraded(st, got[p.ID]["logical_used"]); deg > 0 {
			h.DegradedBytes = int64(deg)
			if strings.Contains(strings.ToLower(st), "rebuild") {
				h.RebuildBps = 1 // state only: rate not reported
			}
		}
		inv.Pools[i].Health = h
	}
}

// gen2Degraded is the bytes counted as not fully protected for a pool in
// state st (spHealthState): 0 when "Protected", else its used data (at least
// 1, so a pool with no used number still counts as degraded).
func gen2Degraded(st string, logicalUsed float64) float64 {
	if strings.EqualFold(st, "Protected") {
		return 0
	}
	return max(1, logicalUsed)
}

// gen2Stats reads one batch of the 5-minute numbers and turns them into the
// Gen1 shape. pools and nodes are only asked when non-empty.
func (c *Client) gen2Stats(ctx context.Context, volIDs, poolIDs []string) (Stats, time.Time, error) {
	out := Stats{}
	var at time.Time
	var errs []error
	if len(volIDs) > 0 {
		v, t, err := c.queryMetrics(ctx, "volume", volIDs, gen2VolumeMetrics)
		if err != nil {
			errs = append(errs, err)
		}
		at = later(at, t)
		out["Volume"] = map[string]map[string]json.RawMessage{}
		for id, m := range v {
			out["Volume"][id] = gen2VolumeProps(m)
		}
	}
	if len(poolIDs) > 0 {
		p, t, err := c.poolMetrics(ctx, poolIDs)
		if err != nil {
			errs = append(errs, err)
		}
		at = later(at, t)
		c.mu.Lock()
		skip := c.noPoolActivity
		c.mu.Unlock()
		if !skip {
			act, _, err := c.queryMetrics(ctx, "storage_pool", poolIDs, gen2PoolActivity)
			var se *httpx.StatusError
			if err != nil && errors.As(err, &se) && se.Code == http.StatusBadRequest {
				c.mu.Lock()
				c.noPoolActivity = true
				c.mu.Unlock()
			}
			for id, m := range act {
				if p[id] == nil {
					p[id] = map[string]float64{}
				}
				for k, x := range m {
					p[id]["act:"+k] = x
				}
			}
		}
		// Gen2 reports no degraded bytes, only each pool's spHealthState in
		// the pool list. One GET (pools are few) gives the 5-minute "data not
		// fully protected" number Gen1 pools have, so the VM diagnosis and
		// the degraded alert do not go blind after an upgrade to 5.x.
		// Best effort: a refused read only loses that number.
		var pl []gen2Pool
		var plErr error = errors.New("not read")
		if p != nil {
			pl, _, plErr = c.listPools(ctx)
		}
		if plErr == nil {
			asked := map[string]bool{}
			for _, id := range poolIDs {
				asked[id] = true
			}
			for _, x := range pl {
				if !asked[x.ID] || x.Health == "" {
					continue
				}
				if p[x.ID] == nil {
					p[x.ID] = map[string]float64{}
				}
				p[x.ID]["state:degraded"] = gen2Degraded(x.Health, p[x.ID]["logical_used"])
			}
		}
		out["StoragePool"] = map[string]map[string]json.RawMessage{}
		for id, m := range p {
			out["StoragePool"][id] = gen2PoolProps(m)
		}
	}
	return out, at, errors.Join(errs...)
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// bwc is a one-second window: n operations carrying kb.
func bwc(n, kb float64) json.RawMessage {
	return raw(BWC{NumOccured: n, NumSeconds: 1, TotalWeightInKb: kb})
}

func gen2VolumeProps(m map[string]float64) map[string]json.RawMessage {
	props := map[string]json.RawMessage{}
	for _, d := range []string{"read", "write"} {
		D := strings.ToUpper(d[:1]) + d[1:]
		iops, okI := m["host_"+d+"_iops"]
		kbps, okB := m["host_"+d+"_bandwidth"]
		if okI || okB {
			props["userData"+D+"Bwc"] = bwc(iops, kbps)
		}
		if us, ok := m["avg_host_"+d+"_latency"]; ok && okI {
			props["userDataSdc"+D+"Latency"] = bwc(iops, us*iops)
		}
	}
	return props
}

func gen2PoolProps(m map[string]float64) map[string]json.RawMessage {
	props := map[string]json.RawMessage{}
	kb := func(prop, metric string) {
		if v, ok := m[metric]; ok {
			props[prop] = raw(v / 1024)
		}
	}
	// Net (usable, after protection) capacity: physical_*. Raw: raw_used.
	kb("netCapacityInUseInKb", "physical_used")
	kb("netUnusedCapacityInKb", "physical_free")
	kb("capacityAvailableForVolumeAllocationInKb", "physical_free")
	kb("capacityInUseInKb", "raw_used")
	if v, ok := m["act:host_read_iops"]; ok {
		props["primaryReadBwc"] = bwc(v, 0)
	}
	if v, ok := m["act:host_write_iops"]; ok {
		props["primaryWriteBwc"] = bwc(v, 0)
	}
	if v, ok := m["act:rebuild_bandwidth"]; ok {
		props["normRebuildReadBwc"] = bwc(0, v)
	}
	if v, ok := m["act:rebalance_bandwidth"]; ok {
		props["rebalanceReadBwc"] = bwc(0, v)
	}
	if v, ok := m["state:degraded"]; ok {
		props["degradedHealthyCapacityInKb"] = raw(v / 1024)
	}
	return props
}

// gen2DeviceStats gives each disk its node's average disk latency: Gen2 has
// it per storage node (StorageNodeConstants), not per disk.
func (c *Client) gen2DeviceStats(ctx context.Context, inv *Inventory) (Stats, error) {
	nodes := map[string]bool{}
	var ids []string
	for _, d := range inv.Devices {
		if d.SDSID != "" && !nodes[d.SDSID] {
			nodes[d.SDSID] = true
			ids = append(ids, d.SDSID)
		}
	}
	got, _, err := c.queryMetrics(ctx, "storage_node", ids, gen2NodeMetrics)
	if err != nil {
		return nil, err
	}
	out := Stats{"Device": {}}
	for _, d := range inv.Devices {
		m := got[d.SDSID]
		if m == nil {
			continue
		}
		props := map[string]json.RawMessage{}
		if v, ok := m["avg_device_read_latency"]; ok {
			props["avgReadLatencyInMicrosec"] = raw(v)
		}
		if v, ok := m["avg_device_write_latency"]; ok {
			props["avgWriteLatencyInMicrosec"] = raw(v)
		}
		out["Device"][d.ID] = props
	}
	return out, nil
}

// probeGen2 checks, on a 5.x system, the names and units gen2.go assumes.
// Each answer is a probe note (internal/probe/site.go turns them into checks).
// About 6 calls; best effort, never failing the probe.
func (c *Client) probeGen2(ctx context.Context, rec *probe.Recorder, inv *Inventory) {
	var apiVer string
	if c.get(ctx, "/api/version", &apiVer) == nil {
		rec.R.Note("api version", apiVer)
	}
	nvme := 0
	for _, s := range inv.SDCs {
		if strings.EqualFold(s.HostType, "NVMeHost") || s.NQN != "" {
			nvme++
		}
	}
	if nvme > 0 {
		rec.R.Note("5.x NVMe hosts", fmt.Sprintf("CHECK: %d NVMe/TCP hosts. SANset assumes ESXi names their namespaces eui.<system id><volume id> like SDC volumes: compare one in esxcli storage core device list", nvme))
	} else {
		rec.R.Note("5.x NVMe hosts", "none (SDC only)")
	}
	var ids []string
	for _, v := range inv.Volumes[:min(50, len(inv.Volumes))] {
		ids = append(ids, v.ID)
	}
	rec.Step("5.x volume metrics (field check)", func() (int, error) {
		got, _, err := c.queryMetrics(ctx, "volume", ids, append(append([]string{}, gen2VolumeMetrics...), gen2VolumeSpace...))
		if err != nil {
			rec.R.Note("5.x volume metrics", "missing: "+err.Error())
			return 0, err
		}
		seen := map[string]bool{}
		var rl, wl, n float64
		for _, m := range got {
			for k := range m {
				seen[k] = true
			}
			if m["host_read_iops"]+m["host_write_iops"] > 0 {
				rl, wl, n = rl+m["avg_host_read_latency"], wl+m["avg_host_write_latency"], n+1
			}
		}
		var miss []string
		for _, k := range append(append([]string{}, gen2VolumeMetrics...), gen2VolumeSpace...) {
			if !seen[k] {
				miss = append(miss, k)
			}
		}
		if len(miss) > 0 {
			rec.R.Note("5.x volume metrics", "missing: "+strings.Join(miss, ", "))
		} else {
			rec.R.Note("5.x volume metrics", fmt.Sprintf("all %d names answered for %d volumes", len(seen), len(got)))
		}
		if n > 0 {
			rec.R.Note("5.x latency sample", fmt.Sprintf("compare with PowerFlex Manager: busy volumes average read %.0f, write %.0f (read as microseconds, so %.2f / %.2f ms)", rl/n, wl/n, rl/n/1000, wl/n/1000))
		}
		return len(got), nil
	})
	var pools []struct {
		ID     string  `json:"id"`
		PhysGB float64 `json:"physicalSizeGB"`
		Physgb float64 `json:"physicalSizeGb"`
	}
	if c.get(ctx, "/api/types/StoragePool/instances", &pools) == nil && len(pools) > 0 {
		p := pools[0]
		if got, _, err := c.queryMetrics(ctx, "storage_pool", []string{p.ID}, []string{"physical_total"}); err == nil {
			gb := max(p.PhysGB, p.Physgb)
			if tot, ok := got[p.ID]["physical_total"]; ok && gb > 0 {
				r := tot / (gb * (1 << 30))
				switch {
				case r > 0.5 && r < 2: // spare and rounding aside; KB or MB would be 1024 times off
					rec.R.Note("5.x capacity unit", fmt.Sprintf("bytes (physical_total %.0f = %.0f GB)", tot, gb))
				default:
					rec.R.Note("5.x capacity unit", fmt.Sprintf("CHECK: physical_total %.0f vs physicalSizeGB %.0f (ratio %.4g); SANset reads bytes", tot, gb, r))
				}
			}
		}
		_, _, err := c.queryMetrics(ctx, "storage_pool", []string{p.ID}, gen2PoolActivity)
		if err != nil {
			rec.R.Note("5.x pool activity", "CHECK: refused ("+err.Error()+"): pool IOPS and rebuild rate not read, pool state still is")
		} else {
			rec.R.Note("5.x pool activity", "answered: "+strings.Join(gen2PoolActivity, ", "))
		}
	}
	if len(inv.SDSs) > 0 {
		got, _, err := c.queryMetrics(ctx, "storage_node", []string{inv.SDSs[0].ID}, gen2NodeMetrics)
		switch {
		case err != nil:
			rec.R.Note("5.x node disk latency", "missing: "+err.Error())
		case len(got[inv.SDSs[0].ID]) == 0:
			rec.R.Note("5.x node disk latency", "missing: no values for "+strings.Join(gen2NodeMetrics, ", "))
		default:
			rec.R.Note("5.x node disk latency", fmt.Sprintf("answered for node %s", inv.SDSs[0].Name))
		}
	}
}

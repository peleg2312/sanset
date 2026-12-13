package api

// Array decommission check (docs/decommission.md): for one PowerMax array,
// NetApp cluster, PowerFlex system or VAST cluster, everything that still
// touches it and what to do next, grouped by owner. "Empty" only when nothing
// is presented, zoned or replicated, no VM or PV uses it and every device had
// no I/O for api.decommission.idle_days; a source SANset could not read is
// named and keeps the verdict at "cannot tell". Reads the topology snapshot
// and the metrics store only; no source is called.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
	"github.com/peleg2312/sanset/internal/weakmap"
)

var decomCfg atomic.Pointer[config.Decommission]

// SetDecommission sets the decommission check's idle rule (api.decommission).
func SetDecommission(c config.Decommission) {
	c = c.WithDefaults()
	decomCfg.Store(&c)
}

func decomConf() config.Decommission {
	if p := decomCfg.Load(); p != nil {
		return *p
	}
	return config.DefaultDecommission
}

const (
	decomTTL     = 10 * time.Minute // the I/O windows span weeks: no need to read them every minute
	decomListMax = 500              // rows per list in one answer
)

// Device I/O states over the idle window.
const (
	ioBusy   = "busy"   // I/O in the last day
	ioQuiet  = "quiet"  // no I/O for some days, fewer than the window
	ioIdle   = "idle"   // no I/O for the whole window
	ioShort  = "short"  // quiet, but its numbers start less than the window ago (or have gaps)
	ioNoData = "nodata" // no I/O numbers
)

// devIO is one device's I/O over the window.
type devIO struct {
	State string
	Days  int     // days since the last I/O seen (busy: 0); for short, the days its numbers cover
	Peak  float64 // the newest day's highest IOPS
	Scope string  // device | group | volume | lun
}

// DecomDev is one device with its I/O.
type DecomDev struct {
	topology.DecomDevice
	IO       string   // busy | quiet | idle | short | nodata
	DaysIdle *int     `json:",omitempty"`
	PeakIOPS *float64 `json:",omitempty"`
	IOScope  string   `json:",omitempty"` // device, or group when the array gives only group numbers
	Owner    string   `json:",omitempty"`
}

// DecomItem is one thing still on the array, with the next step.
type DecomItem struct {
	Kind   string // vm | pv | hosts | mask | zone | paths | replication | snapshots | devices
	Object string
	Detail string
	Next   string
}

// DecomOwner is the "not yet" list of one owner.
type DecomOwner struct {
	Owner, By string // By: name (an api.owners rule), use (who uses it), team (storage or fabric work)
	Items     []DecomItem
	Count     int
}

// DecomSnap is a snapshot count that holds the array's data.
type DecomSnap struct {
	Object string // storage group, svm/volume
	Kind   string // SnapVX | ONTAP
	Count  float64
}

// DecomResp is the answer of /api/arrays/{name}/decommission.
type DecomResp struct {
	Platform, Name string
	Site           string `json:",omitempty"`
	Verdict        string // empty | not_yet | cannot_tell
	Headline       string
	IdleDays       int
	IdleIOPS       float64
	Counts         map[string]int
	Owners         []DecomOwner
	Missing        []string // what SANset could not read
	Checked        []string
	Devices        []DecomDev
	Hosts          []topology.DecomHost
	VMs            []topology.DecomVM
	PVs            []topology.DecomPV
	Masks          []topology.DecomMask
	Zones          []topology.DecomZone
	Ports          []topology.DecomPort
	ESXPaths       []topology.DecomESXPath
	Repl           []ReplItem
	Snapshots      []DecomSnap
	Truncated      map[string]int `json:",omitempty"` // list -> its full length, when cut
	At             time.Time
	allDevices     []DecomDev // every device, in order, before the cut: decom_devices.go pages them
}

// decomIn is what decideDecom reads: pure inputs, for tests.
type decomIn struct {
	inv         *topology.DecomInv
	io          map[string]devIO // by device Ref; nil: not read
	ioErr       string
	ioNote      string // why there are no numbers for the platform at all
	repl        []ReplItem
	replMissing []string
	replChecked []string
	snaps       []DecomSnap
	unread      *topology.ArrayUnread
	days        int
	floor       float64
	rules       []ownerRule
	now         time.Time
}

var decomCaches weakmap.Map[Server, *cache[*DecomResp]] // not kept past its server

func (s *Server) decomCache() *cache[*DecomResp] {
	return decomCaches.LoadOrStore(s, &cache[*DecomResp]{})
}

// arrayDecommission answers GET /api/arrays/{name}/decommission[?platform=].
func (s *Server) arrayDecommission(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	resp, err := s.Decommission(r.Context(), ref.Snap, r.PathValue("name"), r.URL.Query().Get("platform"))
	if err != nil {
		var nf notFoundErr
		if errors.As(err, &nf) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, resp)
}

type notFoundErr struct{ msg string }

func (e notFoundErr) Error() string { return e.msg }

// findArray picks the array row by name and optional platform.
func (s *Server) findArray(t *topology.Snapshot, name, plat string) (*ArrayRow, error) {
	set, err := s.arraysFor(t)
	if err != nil {
		return nil, err
	}
	plat = normPlatform(plat)
	for i := range set.rows {
		x := &set.rows[i]
		if x.Name == name && (plat == "" || x.Platform == plat) {
			return x, nil
		}
	}
	return nil, notFoundErr{fmt.Sprintf("no array, PowerFlex system, NetApp cluster or VAST cluster named %s", name)}
}

// Decommission runs the check for one array (cached per snapshot for decomTTL).
func (s *Server) Decommission(ctx context.Context, t *topology.Snapshot, name, plat string) (*DecomResp, error) {
	row, err := s.findArray(t, name, plat)
	if err != nil {
		return nil, err
	}
	sha, _ := s.Snaps.Info()
	c := decomConf()
	key := fmt.Sprintf("%s|%s|%s|%d|%g", sha, row.Platform, row.Name, c.IdleDays, c.IdleIOPS)
	return s.decomCache().getTTL(key, decomTTL, held(s.Snaps, t, func() (*DecomResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return s.loadDecom(ctx, t, *row, c)
	}))
}

func (s *Server) loadDecom(ctx context.Context, t *topology.Snapshot, row ArrayRow, c config.Decommission) (*DecomResp, error) {
	inv, err := t.DecomInventory(ctx, row.Platform, row.Name)
	if err != nil {
		return nil, err
	}
	in := decomIn{inv: inv, days: c.IdleDays, floor: c.IdleIOPS, rules: compileOwners(s.owners()), now: evalAt(ctx), unread: row.NotRead}
	if s.Metrics == nil {
		in.ioErr = "metrics store not configured"
		in.replMissing = []string{"replication and snapshots (metrics store not configured)"}
	} else {
		in.io, err = s.decomIO(ctx, inv, c.IdleDays, c.IdleIOPS)
		if err != nil {
			in.io, in.ioErr = nil, err.Error()
		} else if inv.Platform == topology.PlatVAST {
			in.ioNote = "SANset reads no per-volume I/O numbers from VAST"
		}
		g := s.guard("", nil)
		in.repl, in.snaps, in.replMissing, in.replChecked = decomRepl(g, inv)
	}
	out := decideDecom(in)
	out.Site = row.Site
	return out, nil
}

// decomRepl picks the replication and snapshots that hold the array.
func decomRepl(g *delGuard, inv *topology.DecomInv) (items []ReplItem, snaps []DecomSnap, missing, checked []string) {
	switch inv.Platform {
	case topology.PlatPowerFlex:
		return nil, nil, []string{"replication (SANset does not read PowerFlex replication)"}, nil
	case topology.PlatVAST:
		return nil, nil, []string{"replication and snapshots (SANset does not read them from VAST)"}, nil
	}
	if g.repl == nil {
		return nil, nil, []string{"replication and snapshots (not read: " + g.replErr + ")"}, nil
	}
	r := g.repl
	svms := map[string]bool{}
	for _, d := range inv.Devices {
		if inv.Platform == topology.PlatONTAP && len(d.Groups) > 0 {
			svm, _, _ := strings.Cut(d.Groups[0], "/")
			svms[svm] = true
		}
	}
	for _, it := range r.Items {
		switch {
		case it.Kind == "srdf" && inv.Platform == topology.PlatPowerMax && (it.System == inv.Name || it.Remote == inv.Name):
			items = append(items, it)
		case it.Kind == "snapmirror" && inv.Platform == topology.PlatONTAP:
			src, _, _ := strings.Cut(it.Source, ":")
			if it.System == inv.Name || it.SourceCluster == inv.Name || (it.SourceCluster == "" && svms[src]) {
				items = append(items, it)
			}
		}
	}
	switch inv.Platform {
	case topology.PlatPowerMax:
		for k, n := range r.pmSnaps {
			if a, sg, ok := strings.Cut(k, "/"); ok && a == inv.Name && n > 0 {
				snaps = append(snaps, DecomSnap{Object: sg, Kind: "SnapVX", Count: n})
			}
		}
		switch {
		case r.pmUnread[inv.Name]:
			missing = append(missing, "SRDF and SnapVX (Unisphere did not answer the replication read of this array)")
		default:
			if r.srdfRead {
				checked = append(checked, "SRDF (Unisphere)")
			} else {
				missing = append(missing, "SRDF (the read failed)")
			}
			if r.snapRead {
				checked = append(checked, "SnapVX snapshots (Unisphere)")
			} else {
				missing = append(missing, "SnapVX snapshots (the read failed)")
			}
		}
		var bad []string
		for k := range r.pmUnreadSG {
			if a, sg, ok := strings.Cut(k, "/"); ok && a == inv.Name {
				bad = append(bad, sg)
			}
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			missing = append(missing, "SRDF and SnapVX of storage groups "+strings.Join(bad, ", ")+" (their read failed)")
		}
	case topology.PlatONTAP:
		for k, n := range r.naSnaps {
			parts := strings.SplitN(k, "/", 3)
			if len(parts) == 3 && parts[0] == inv.Name && n > 0 {
				snaps = append(snaps, DecomSnap{Object: parts[1] + "/" + parts[2], Kind: "ONTAP", Count: n})
			}
		}
		if r.smRead {
			checked = append(checked, "SnapMirror (Harvest)")
		} else {
			missing = append(missing, "SnapMirror (the read failed)")
		}
		if r.snapRead {
			checked = append(checked, "ONTAP snapshots (Harvest)")
		} else {
			missing = append(missing, "ONTAP snapshots (the read failed)")
		}
	}
	slices.SortFunc(snaps, func(a, b DecomSnap) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Object, b.Object))
	})
	return items, snaps, missing, checked
}

// ioSeries is one I/O read: a query builder over a window and the series key.
type ioSeries struct {
	q   func(win string) string
	key func(map[string]string) string
}

// decomIO reads every device's I/O: the last day (an instant read), then one
// point per day back to the window's start (one range read per metric).
func (s *Server) decomIO(ctx context.Context, inv *topology.DecomInv, days int, floor float64) (map[string]devIO, error) {
	now := evalAt(ctx)
	sel := func(label string) string { return fmt.Sprintf(`{%s=%q}`, label, inv.Name) }
	read := func(x ioSeries) (map[string]*float64, map[string][][2]float64, error) {
		recent, err := s.instant(ctx, x.q("1d"), x.key)
		if err != nil {
			return nil, nil, err
		}
		ser, err := s.Metrics.QueryRange(ctx, x.q("1d"), now.Add(-time.Duration(days)*24*time.Hour), now, 24*time.Hour)
		if err != nil {
			return nil, nil, err
		}
		rec := map[string]*float64{}
		for k, v := range recent {
			v := v
			rec[k] = &v
		}
		pts := map[string][][2]float64{}
		for _, x2 := range ser {
			k := x.key(x2.Labels)
			pts[k] = mergePts(pts[k], x2.Points)
		}
		return rec, pts, nil
	}
	maxOf := func(metric, sel, by string) func(string) string {
		return func(win string) string {
			return fmt.Sprintf("max by (%s) (max_over_time(%s%s[%s]))", by, metric, sel, win)
		}
	}
	out := map[string]devIO{}
	switch inv.Platform {
	case topology.PlatPowerMax:
		drec, dpts, err := read(ioSeries{maxOf("sanset_powermax_device_io_rate", sel("array"), "array, device"), func(l map[string]string) string { return l["device"] }})
		if err != nil {
			return nil, err
		}
		grec, gpts, err := read(ioSeries{maxOf("sanset_powermax_storage_group_host_ios", sel("array"), "array, id"), func(l map[string]string) string { return l["id"] }})
		if err != nil {
			return nil, err
		}
		for _, d := range inv.Devices {
			if _, ok := dpts[d.Ref]; ok || drec[d.Ref] != nil {
				x := idleRun(drec[d.Ref], dpts[d.Ref], now, days, floor)
				x.Scope = "device"
				out[d.Ref] = x
				continue
			}
			// No numbers of its own: its storage groups' (the busiest of them).
			var best *devIO
			for _, g := range d.Groups {
				if _, ok := gpts[g]; !ok && grec[g] == nil {
					continue
				}
				x := idleRun(grec[g], gpts[g], now, days, floor)
				if best == nil || ioWorse(x, *best) {
					best = &x
				}
			}
			if best == nil {
				out[d.Ref] = devIO{State: ioNoData}
				continue
			}
			best.Scope = "group"
			out[d.Ref] = *best
		}
	case topology.PlatONTAP:
		q := func(win string) string {
			return "max by (" + naLUNBy + ") " + naOps(func(m string) string { return "max_over_time(" + m + sel("cluster") + "[" + win + "])" })
		}
		rec, pts, err := read(ioSeries{q, naLUNKey})
		if err != nil {
			return nil, err
		}
		for _, d := range inv.Devices {
			k := naKeyStr(inv.Name, d.Ref)
			if _, ok := pts[k]; !ok && rec[k] == nil {
				out[d.Ref] = devIO{State: ioNoData}
				continue
			}
			x := idleRun(rec[k], pts[k], now, days, floor)
			x.Scope = "lun"
			out[d.Ref] = x
		}
	case topology.PlatPowerFlex:
		key := func(l map[string]string) string { return l["volume"] }
		var recs []map[string]*float64
		var ptss []map[string][][2]float64
		for _, m := range []string{"sanset_powerflex_volume_write_iops", "sanset_powerflex_volume_read_iops"} {
			rec, pts, err := read(ioSeries{maxOf(m, sel("system"), "system, volume"), key})
			if err != nil {
				return nil, err
			}
			recs, ptss = append(recs, rec), append(ptss, pts)
		}
		for _, d := range inv.Devices {
			var r *float64
			var p [][2]float64
			for i := range recs {
				if v := recs[i][d.Ref]; v != nil && (r == nil || *v > *r) {
					r = v
				}
				p = maxPts(p, ptss[i][d.Ref])
			}
			if r == nil && len(p) == 0 {
				out[d.Ref] = devIO{State: ioNoData}
				continue
			}
			x := idleRun(r, p, now, days, floor)
			x.Scope = "volume"
			out[d.Ref] = x
		}
	case topology.PlatVAST:
		for _, d := range inv.Devices {
			out[d.Ref] = devIO{State: ioNoData}
		}
	}
	return out, nil
}

// mergePts adds points of a second series with the same key (the highest per time).
func mergePts(a, b [][2]float64) [][2]float64 { return maxPts(a, b) }

func maxPts(a, b [][2]float64) [][2]float64 {
	if len(a) == 0 {
		return b
	}
	m := map[float64]float64{}
	for _, p := range a {
		m[p[0]] = p[1]
	}
	for _, p := range b {
		if v, ok := m[p[0]]; !ok || p[1] > v {
			m[p[0]] = p[1]
		}
	}
	out := make([][2]float64, 0, len(m))
	for t, v := range m {
		out = append(out, [2]float64{t, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// ioWorse: x shows more recent I/O than y (or less known).
func ioWorse(x, y devIO) bool {
	rank := map[string]int{ioBusy: 0, ioQuiet: 1, ioNoData: 2, ioShort: 3, ioIdle: 4}
	if rank[x.State] != rank[y.State] {
		return rank[x.State] < rank[y.State]
	}
	return x.Days < y.Days
}

// idleRun judges one series: recent is the highest IOPS in the last day
// (nil: no sample), pts one point per day (the highest of the day ending at
// the point's time). Days of no I/O count back from now to the newest day at
// or over floor; numbers that start (or stop) less than days ago are "short",
// never idle. Pure, for tests.
func idleRun(recent *float64, pts [][2]float64, now time.Time, days int, floor float64) devIO {
	if recent != nil && math.IsNaN(*recent) {
		recent = nil
	}
	if recent == nil && len(pts) == 0 {
		return devIO{State: ioNoData}
	}
	// No sample in the last day and the newest daily point is older than a
	// day and a half: the metric stopped (collector or source down), zeros
	// before that prove nothing about today.
	if recent == nil {
		newest := math.Inf(-1)
		for _, p := range pts {
			if !math.IsNaN(p[1]) {
				newest = math.Max(newest, p[0])
			}
		}
		if newest < float64(now.Unix())-1.5*86400 {
			return devIO{State: ioNoData}
		}
	}
	if recent != nil && *recent >= floor {
		return devIO{State: ioBusy, Peak: *recent}
	}
	out := devIO{}
	if recent != nil {
		out.Peak = *recent
	}
	ps := append([][2]float64(nil), pts...)
	sort.Slice(ps, func(i, j int) bool { return ps[i][0] > ps[j][0] })
	const day = 86400.0
	n := float64(now.Unix())
	covered := n // how far back the numbers reach without a gap
	if recent == nil && len(ps) > 0 {
		covered = ps[0][0]
	}
	for _, p := range ps {
		if math.IsNaN(p[1]) {
			continue
		}
		if p[0] < covered-1.5*day { // a missing day: what lies before it is not proof
			break
		}
		if p[1] >= floor {
			out.Days = int((n - p[0]) / day)
			if out.Days < 1 {
				return devIO{State: ioBusy, Peak: p[1]}
			}
			out.State = ioQuiet
			if out.Days >= days {
				out.State = ioIdle
			}
			return out
		}
		covered = p[0] - day // this point's own day
	}
	out.Days = int(math.Round((n - covered) / day))
	if out.Days >= days {
		out.State, out.Days = ioIdle, days
		return out
	}
	out.State = ioShort
	return out
}

// decideDecom turns the inventory, I/O and replication into the verdict,
// the "not yet" list by owner and what was not read. Pure, for tests.
func decideDecom(in decomIn) *DecomResp {
	inv := in.inv
	out := &DecomResp{Platform: inv.Platform, Name: inv.Name, IdleDays: in.days, IdleIOPS: in.floor, Counts: map[string]int{},
		Owners: []DecomOwner{}, Missing: []string{}, Checked: []string{}, Devices: []DecomDev{}, Hosts: inv.Hosts, VMs: inv.VMs, PVs: inv.PVs,
		Masks: inv.Masks, Zones: inv.Zones, Ports: inv.Ports, ESXPaths: inv.ESXPaths, Repl: in.repl, Snapshots: in.snaps, At: in.now}
	if out.Repl == nil {
		out.Repl = []ReplItem{}
	}
	if out.Snapshots == nil {
		out.Snapshots = []DecomSnap{}
	}
	owners := map[string]*DecomOwner{}
	var order []string
	addItem := func(owner, by string, it DecomItem) {
		if owner == "" {
			owner, by = "No owner known", "none"
		}
		o := owners[owner]
		if o == nil {
			o = &DecomOwner{Owner: owner, By: by}
			owners[owner] = o
			order = append(order, owner)
		}
		o.Items = append(o.Items, it)
		o.Count++
	}
	own := func(h topology.Holding) (string, string) { return ownerOf(in.rules, &h) }
	const storageTeam, fabricTeam = "Storage team", "Fabric team"
	plat := arrayPlatformWord(inv.Platform)

	// 1. VMs with a disk on it.
	for _, v := range inv.VMs {
		o, by := own(topology.Holding{Cluster: v.Cluster})
		var steps []string
		if len(v.Datastores) > 0 {
			steps = append(steps, "Storage vMotion its disks off "+strings.Join(v.Datastores, ", "))
		}
		if v.RDMs > 0 {
			steps = append(steps, fmt.Sprintf("copy the data of its %s to devices on another array and remove the RDMs", dplural(v.RDMs, "RDM")))
		}
		addItem(o, by, DecomItem{Kind: "vm", Object: v.VC + "/" + v.Name, Detail: fmt.Sprintf("on host %s, %s on this %s", v.Host, dplural(v.Devices, "device"), plat),
			Next: upFirst(strings.Join(steps, ", then ")) + "."})
	}
	out.Counts["vms"] = len(inv.VMs)
	// 2. OpenShift PVs.
	for _, p := range inv.PVs {
		o, by := own(topology.Holding{OCP: p.Cluster, Namespace: p.Namespace})
		next := "Copy the data to a claim on another storage class, then delete the claim and its PV."
		if p.Phase == "Released" || p.Phase == "Available" || p.Phase == "Failed" {
			next = "Not bound (" + p.Phase + "): delete the PV and its volume once nobody needs the data."
		}
		obj := p.Cluster + "/" + cmp.Or(p.Claim, p.Name)
		addItem(o, by, DecomItem{Kind: "pv", Object: obj, Detail: fmt.Sprintf("PV %s on %s, %s", p.Name, cmp.Or(p.Device, "this "+plat), dplural(p.Pods, "pod")), Next: next})
	}
	out.Counts["pvs"] = len(inv.PVs)
	// 3. ESXi hosts that still see devices: one line per cluster.
	type clHosts struct {
		vc, cl       string
		hosts, devs  int
		withVM       int
		noVMExamples []string
	}
	cls := map[string]*clHosts{}
	var clOrder []string
	for _, h := range inv.Hosts {
		k := h.VC + "/" + h.Cluster
		c := cls[k]
		if c == nil {
			c = &clHosts{vc: h.VC, cl: h.Cluster}
			cls[k] = c
			clOrder = append(clOrder, k)
		}
		c.hosts++
		c.devs = max(c.devs, h.Devices)
		if h.VMs > 0 {
			c.withVM++
		}
	}
	unusedDS := map[string][]string{}
	for _, d := range inv.Devices {
		if d.VMs == 0 && len(d.Datastores) > 0 && d.Cluster != "" {
			for _, ds := range d.Datastores {
				if len(unusedDS[d.Cluster]) < decomExamplesAPI {
					unusedDS[d.Cluster] = append(unusedDS[d.Cluster], ds)
				}
			}
		}
	}
	for _, k := range clOrder {
		c := cls[k]
		o, by := own(topology.Holding{Cluster: c.cl})
		name := cmp.Or(c.cl, "no cluster")
		next := "After the VMs are moved: unmount and detach the datastores, remove the devices from masking, then rescan the HBAs."
		if ds := unusedDS[c.vc+"/"+c.cl]; len(ds) > 0 {
			next = "Unmount and detach the datastores no VM uses (" + strings.Join(ds, ", ") + "), remove the devices from masking, then rescan the HBAs."
		}
		addItem(o, by, DecomItem{Kind: "hosts", Object: c.vc + "/" + name,
			Detail: fmt.Sprintf("%s see up to %s of this %s", dplural(c.hosts, "ESXi host"), dplural(c.devs, "device"), plat), Next: next})
	}
	out.Counts["hosts"] = len(inv.Hosts)
	// 4. Masking.
	for _, m := range inv.Masks {
		o, by := storageTeam, "team"
		if m.Group != "" {
			if x, b := own(topology.Holding{Platform: "powermax", Groups: []string{m.Group}}); b == "name" {
				o, by = x, b
			}
		}
		var next, detail string
		switch m.Kind {
		case "masking view":
			detail = fmt.Sprintf("storage group %s (%s) to port group %s, %s", m.Group, dplural(m.Devices, "device"), m.Ports, dplural(m.Initiators, "initiator"))
			next = "Delete masking view " + m.Name + " once its hosts no longer use the devices; then the storage group, port group and initiator group if nothing else uses them."
		case "igroup map":
			detail = fmt.Sprintf("%s mapped to %s", dplural(m.Devices, "LUN"), dplural(m.Initiators, "initiator"))
			next = "Unmap the LUNs from igroup " + m.Name + ", then delete the igroup if it maps nothing else."
		case "SDC mapping":
			detail = fmt.Sprintf("%s mapped", dplural(m.Devices, "volume"))
			next = "Unmap the volumes from SDC " + m.Name + "."
		default:
			detail = fmt.Sprintf("%s mapped", dplural(m.Devices, "volume"))
			next = "Remove host " + m.Name + " from the volumes."
		}
		if len(m.Hosts) > 0 {
			detail += "; hosts " + strings.Join(m.Hosts, ", ")
		}
		addItem(o, by, DecomItem{Kind: "mask", Object: m.Kind + " " + m.Name, Detail: detail, Next: next})
	}
	out.Counts["masks"] = len(inv.Masks)
	// 5. Zones that hold its ports.
	for _, z := range inv.Zones {
		who := "no other member"
		if len(z.Hosts) > 0 {
			who = "hosts " + strings.Join(headN(z.Hosts, 4), ", ")
			if len(z.Hosts) > 4 {
				who += fmt.Sprintf(" and %d more", len(z.Hosts)-4)
			}
		} else if len(z.Initiators) > 0 {
			who = dplural(len(z.Initiators), "other member")
		}
		fab := "fabric " + z.Fabric
		if z.Site != "" {
			fab = z.Site + " " + fab
		}
		next := fmt.Sprintf("Remove the array ports (%s) from the zone, or delete it if nothing else is left in it, then activate the zone set on %s. With fcaliases or device-aliases, remove the alias member.",
			strings.Join(z.ArrayPorts, ", "), fab)
		addItem(fabricTeam, "team", DecomItem{Kind: "zone", Object: fmt.Sprintf("%s (%s, VSAN %d)", z.Name, fab, z.VSAN),
			Detail: fmt.Sprintf("%s; %d of %d logged in now", who, z.LoggedIn, len(z.Initiators)), Next: next})
	}
	out.Counts["zones"] = len(inv.Zones)
	// 6. Live ESXi paths to its ports (vCenter source).
	for _, p := range inv.ESXPaths {
		o, by := own(topology.Holding{Cluster: p.Cluster})
		addItem(o, by, DecomItem{Kind: "paths", Object: p.VC + "/" + p.Host, Detail: fmt.Sprintf("%s to its ports, %d active", dplural(p.Paths, "FC path"), p.Active),
			Next: "Rescan the host's HBAs after the devices are unmasked and the zones removed; the paths must go."})
	}
	out.Counts["paths"] = len(inv.ESXPaths)
	// 7. Replication.
	for _, it := range in.repl {
		o, by := storageTeam, "team"
		if it.Kind == "srdf" {
			if x, b := own(topology.Holding{Platform: "powermax", Groups: []string{it.Object}}); b == "name" {
				o, by = x, b
			}
		}
		var obj, detail, next string
		switch it.Kind {
		case "srdf":
			obj = "SRDF " + it.Object + " (RDF group " + it.Group + ")"
			if it.System == inv.Name {
				detail = "pairs with " + arrayName(it.Remote)
			} else {
				detail = "remote copy of " + it.Object + " on " + arrayName(it.System) + " lands here"
			}
			next = "Suspend and delete the SRDF pairs, then remove the RDF group if it carries nothing else."
		default:
			obj = "SnapMirror " + it.Source + " → " + it.Object
			detail = cmp.Or(it.State, it.Problem)
			next = "Break and delete the relationship (and release it on the source)."
		}
		if it.State != "" && it.Kind == "srdf" {
			detail += " (" + it.State + ")"
		}
		addItem(o, by, DecomItem{Kind: "replication", Object: obj, Detail: detail, Next: next})
	}
	out.Counts["replication"] = len(in.repl)
	// 8. Snapshots.
	for _, sn := range in.snaps {
		o, by := storageTeam, "team"
		next := "Unlink and terminate the SnapVX snapshots, after checking nobody needs them as a restore point."
		if sn.Kind == "ONTAP" {
			next = "Delete the volume's snapshots (and its snapshot policy), after checking nobody needs them as a restore point."
		} else if x, b := own(topology.Holding{Platform: "powermax", Groups: []string{sn.Object}}); b == "name" {
			o, by = x, b
		}
		addItem(o, by, DecomItem{Kind: "snapshots", Object: sn.Object, Detail: fmt.Sprintf("%s %s snapshots", fmtCount(sn.Count), sn.Kind), Next: next})
	}
	out.Counts["snapshots"] = len(in.snaps)
	// 9. Devices and their I/O.
	type devGroup struct {
		owner, by, group, state string
		n, days, maxDays        int
		peak                    float64
	}
	dg := map[string]*devGroup{}
	var dgOrder []string
	nodata, short := 0, 0
	for _, d := range inv.Devices {
		dd := DecomDev{DecomDevice: d}
		h := topology.Holding{Platform: inv.Platform, Groups: d.Groups, Cluster: clusterName(d.Cluster), OCP: d.OCP, Namespace: d.Namespace}
		if inv.Platform != topology.PlatPowerMax {
			h.Groups = nil
		}
		dd.Owner, _ = own(h)
		var x devIO
		switch {
		case in.io == nil:
			x = devIO{State: ioNoData}
		default:
			x = in.io[d.Ref]
			if x.State == "" {
				x.State = ioNoData
			}
		}
		dd.IO, dd.IOScope = x.State, x.Scope
		if x.State != ioNoData {
			days, peak := x.Days, x.Peak
			dd.DaysIdle, dd.PeakIOPS = &days, &peak
		}
		out.Devices = append(out.Devices, dd)
		out.Counts["devices"]++
		out.Counts["io_"+x.State]++
		switch x.State {
		case ioNoData:
			nodata++
			continue
		case ioShort:
			short++
			continue
		case ioIdle:
			continue
		}
		o, by := own(h)
		if by != "name" {
			o, by = storageTeam, "team"
			if d.Cluster != "" || d.OCP != "" {
				o, by = own(h)
			}
		}
		grp := ""
		if len(d.Groups) > 0 {
			grp = d.Groups[0]
		}
		k := o + "\x00" + grp + "\x00" + x.State
		g := dg[k]
		if g == nil {
			g = &devGroup{owner: o, by: by, group: grp, state: x.State, days: math.MaxInt}
			dg[k] = g
			dgOrder = append(dgOrder, k)
		}
		g.n++
		g.peak = math.Max(g.peak, x.Peak)
		g.days, g.maxDays = min(g.days, x.Days), max(g.maxDays, x.Days)
	}
	for _, k := range dgOrder {
		g := dg[k]
		obj := dplural(g.n, "device")
		if g.group != "" {
			obj += " in " + g.group
		}
		var detail, next string
		if g.state == ioBusy {
			detail = fmt.Sprintf("I/O in the last day (up to %s IOPS)", fmtCount(g.peak))
			next = "Find what still reads or writes them (hosts, VMs, PVs above, or a host SANset does not see) and move it."
		} else {
			detail = fmt.Sprintf("no I/O for %s", daysRange(g.days, g.maxDays))
			wait := in.days - g.days
			next = fmt.Sprintf("Wait: they count as unused after %d days without I/O (%d more days, about %s).", in.days, wait, in.now.Add(time.Duration(wait)*24*time.Hour).Format("2 Jan"))
		}
		addItem(g.owner, g.by, DecomItem{Kind: "devices", Object: obj, Detail: detail, Next: next})
	}
	// What was not read.
	if in.unread != nil {
		out.Missing = append(out.Missing, fmt.Sprintf("the array itself: %s (%s)", cmp.Or(in.unread.Reason, in.unread.State), in.unread.Source))
	}
	switch {
	case inv.Platform == topology.PlatPowerMax && !inv.MaskingRead:
		out.Missing = append(out.Missing, "masking views (Unisphere gave none for this array; hosts that see its devices are listed instead)")
	case inv.Platform == topology.PlatONTAP && !inv.MaskingRead:
		out.Missing = append(out.Missing, "LUN maps and igroups (Harvest gave none for this cluster; hosts that see its LUNs are listed instead)")
	default:
		out.Checked = append(out.Checked, map[string]string{topology.PlatPowerMax: "masking views (Unisphere)", topology.PlatONTAP: "LUN maps and igroups (Harvest)",
			topology.PlatPowerFlex: "SDC mappings (PowerFlex)", topology.PlatVAST: "host mappings (VAST)"}[inv.Platform])
	}
	if inv.FC {
		switch {
		case inv.NoSwitches:
			out.Missing = append(out.Missing, "zoning and fabric logins (no MDS switch is read)")
		case len(inv.SwitchesUnread) > 0:
			out.Missing = append(out.Missing, "zones on "+dplural(len(inv.SwitchesUnread), "switch")+" ("+strings.Join(headN(inv.SwitchesUnread, 5), ", ")+")")
		default:
			out.Checked = append(out.Checked, "zones and fabric logins (MDS)")
		}
	}
	switch {
	case in.io == nil:
		out.Missing = append(out.Missing, "device I/O (not read: "+in.ioErr+")")
	case in.ioNote != "":
		out.Missing = append(out.Missing, "device I/O ("+in.ioNote+")")
	default:
		if nodata > 0 {
			out.Missing = append(out.Missing, fmt.Sprintf("I/O numbers for %s", dplural(nodata, "device")))
		}
		if short > 0 {
			out.Missing = append(out.Missing, fmt.Sprintf("%s with no I/O so far, but numbers for fewer than %d days", dplural(short, "device"), in.days))
		}
		out.Checked = append(out.Checked, fmt.Sprintf("I/O of every device over %d days", in.days))
	}
	out.Missing = append(out.Missing, in.replMissing...)
	out.Checked = append(out.Checked, in.replChecked...)
	if inv.NoNAA > 0 {
		out.Missing = append(out.Missing, fmt.Sprintf("which hosts use %s (Harvest gives no serial)", dplural(inv.NoNAA, "LUN")))
	}
	if len(inv.OCPUnread) > 0 {
		out.Missing = append(out.Missing, "PVs of OpenShift clusters not read: "+strings.Join(inv.OCPUnread, ", "))
	}
	if len(inv.VCUnread) > 0 {
		out.Missing = append(out.Missing, "VMs and hosts of vCenters whose export is missing: "+strings.Join(inv.VCUnread, ", "))
	}
	// Owners: the most items first; the teams after the people who use it.
	for _, k := range order {
		out.Owners = append(out.Owners, *owners[k])
	}
	slices.SortStableFunc(out.Owners, func(a, b DecomOwner) int {
		ta, tb := a.By == "team", b.By == "team"
		if ta != tb {
			if ta {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Owner, b.Owner))
	})
	blockers := 0
	for _, o := range out.Owners {
		blockers += o.Count
	}
	out.Counts["not_yet"] = blockers
	switch {
	case blockers > 0:
		out.Verdict = "not_yet"
		out.Headline = "Not yet: " + decomSummary(out.Counts, in.days) + "."
	case len(out.Missing) > 0:
		out.Verdict = "cannot_tell"
		out.Headline = "Nothing found on it, but SANset cannot call it empty: it could not read " + out.Missing[0] + "."
	default:
		out.Verdict = "empty"
		out.Headline = fmt.Sprintf("Empty: nothing is presented, zoned or replicated, no VM or PV uses it, and every device had no I/O for %d days.", in.days)
		if len(inv.Devices) == 0 {
			out.Headline = "Empty: it holds no device, and nothing is zoned or replicated to it."
		}
	}
	out.Truncated = map[string]int{}
	cut := func(name string, n int) int {
		if n > decomListMax {
			out.Truncated[name] = n
			return decomListMax
		}
		return n
	}
	// Devices: the ones holding the check up first.
	rank := map[string]int{ioBusy: 0, ioQuiet: 1, ioNoData: 2, ioShort: 3, ioIdle: 4}
	slices.SortStableFunc(out.Devices, func(a, b DecomDev) int {
		ua, ub := a.VMs+a.PVs+a.Hosts+a.Masked, b.VMs+b.PVs+b.Hosts+b.Masked
		return cmp.Or(cmp.Compare(rank[a.IO], rank[b.IO]), cmp.Compare(ub, ua), cmp.Compare(a.Ref, b.Ref))
	})
	out.allDevices = out.Devices
	out.Devices = out.Devices[:cut("Devices", len(out.Devices))]
	out.Hosts = out.Hosts[:cut("Hosts", len(out.Hosts))]
	out.VMs = out.VMs[:cut("VMs", len(out.VMs))]
	out.PVs = out.PVs[:cut("PVs", len(out.PVs))]
	out.Zones = out.Zones[:cut("Zones", len(out.Zones))]
	out.ESXPaths = out.ESXPaths[:cut("ESXPaths", len(out.ESXPaths))]
	for i := range out.Owners {
		if len(out.Owners[i].Items) > decomListMax {
			out.Owners[i].Items = out.Owners[i].Items[:decomListMax]
		}
	}
	return out
}

const decomExamplesAPI = 3

func clusterName(vcCluster string) string {
	if _, cl, ok := strings.Cut(vcCluster, "/"); ok {
		return cl
	}
	return vcCluster
}

func headN(v []string, n int) []string {
	if len(v) > n {
		return v[:n]
	}
	return v
}

func upFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func dplural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	switch {
	case strings.HasSuffix(word, "ch"), strings.HasSuffix(word, "sh"), strings.HasSuffix(word, "s"):
		return fmt.Sprintf("%s %ses", fmtCount(float64(n)), word)
	case strings.HasSuffix(word, "y") && !strings.HasSuffix(word, "ay"):
		return fmt.Sprintf("%s %sies", fmtCount(float64(n)), word[:len(word)-1])
	}
	return fmt.Sprintf("%s %ss", fmtCount(float64(n)), word)
}

func daysRange(a, b int) string {
	if a == b {
		return dplural(a, "day")
	}
	return fmt.Sprintf("%d to %d days", a, b)
}

func arrayPlatformWord(p string) string {
	switch p {
	case topology.PlatPowerMax:
		return "array"
	case topology.PlatONTAP:
		return "cluster"
	case topology.PlatPowerFlex:
		return "system"
	}
	return "cluster"
}

// decomSummary counts what holds the array up, in words.
func decomSummary(c map[string]int, days int) string {
	var parts []string
	for _, x := range []struct{ k, w string }{{"vms", "VM"}, {"pvs", "OpenShift PV"}, {"masks", "masking entry"}, {"zones", "zone"},
		{"replication", "replication pair"}, {"snapshots", "snapshot set"}, {"paths", "host with live paths"}} {
		if n := c[x.k]; n > 0 {
			parts = append(parts, dplural(n, x.w))
		}
	}
	if n := c["io_busy"]; n > 0 {
		parts = append(parts, dplural(n, "device")+" with I/O in the last day")
	}
	if n := c["io_quiet"]; n > 0 {
		parts = append(parts, fmt.Sprintf("%s quiet for less than %d days", dplural(n, "device"), days))
	}
	if len(parts) == 0 && c["hosts"] > 0 {
		parts = append(parts, dplural(c["hosts"], "ESXi host")+" still see its devices")
	}
	if len(parts) == 0 {
		return "something still uses it"
	}
	return strings.Join(parts, ", ")
}

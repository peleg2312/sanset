package api

// Protection coverage gaps (docs/protection.md): storage with no copy at
// all. A PowerMax storage group with no SRDF pair and no SnapVX snapshot
// (on it or on a parent group of its devices), an ONTAP volume that is in
// no SnapMirror relationship and has no snapshot and no snapshot policy,
// and an OpenShift PV whose device or volume is one of those. Grouped by
// owner with the capacity owner rules. The verdicts are SANset's own;
// everything comes from data already read (replication.go, the topology).

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// ProtGap is one object with no copy.
type ProtGap struct {
	Platform string // powermax | netapp | openshift
	System   string // array, ONTAP cluster, OpenShift cluster
	Object   string // storage group, svm:volume, namespace/claim
	Bytes    int64
	Devices  int    `json:",omitempty"` // PowerMax: devices in the group
	Backing  string `json:",omitempty"` // OpenShift: what is behind the PV
	// PVs: OpenShift PVs on this group or volume, counted with it, not as
	// rows of their own (WP8 F118: a Trident PV and its ONTAP volume are one
	// object). Claims names the first ones.
	PVs     int    `json:",omitempty"`
	Claims  string `json:",omitempty"`
	Owner   string
	OwnerBy string
	Why     string
}

// ProtOwner sums one owner's gaps.
type ProtOwner struct {
	Owner string
	Gaps  int
	Bytes int64
}

// ProtCount: per platform, how many objects were checked and how many have no copy.
type ProtCount struct {
	Checked, Gaps int
	Bytes         int64
}

type protResp struct {
	Items      []ProtGap
	Total      int
	Owners     []ProtOwner // most bytes first
	Counts     map[string]ProtCount
	NotChecked []string // what could not be checked, and why
	Errors     []string `json:",omitempty"`
	At         time.Time
}

// protIn is what the rules read.
type protIn struct {
	hs        []topology.Holding
	vols      []topology.ONTAPVolumeUse
	pvs       []topology.PVBacking
	srdf      map[string]bool    // array/sg with an SRDF pair
	pmSnaps   map[string]float64 // array/sg -> SnapVX snapshots
	mirrored  map[string]bool    // svm:volume in a SnapMirror relationship (source or destination)
	naSnaps   map[string]float64 // cluster/svm/volume -> snapshots
	naPolicy  map[string]string  // cluster/svm/volume -> snapshot policy (Harvest volume_labels), when read
	naSize    map[string]float64 // cluster/svm/volume -> size from Harvest, when the topology has none
	pmRead    bool               // SRDF and SnapVX were read
	pmUnread  map[string]bool    // arrays whose SRDF and SnapVX the collector could not read: no gap claimed there
	naRead    bool               // SnapMirror and volume snapshots were read
	ownerOf   func(*topology.Holding) (string, string)
	notChkd   []string
	hasPFlex  bool
	pvsLoaded bool
}

// noSnapPolicy: ONTAP's name for "no scheduled snapshots".
func noSnapPolicy(p string) bool { return p == "" || strings.EqualFold(p, "none") || p == "-" }

func classifyProtection(in *protIn) *protResp {
	out := &protResp{Items: []ProtGap{}, Counts: map[string]ProtCount{}, NotChecked: slices.Clone(in.notChkd)}
	count := func(p string, gap bool, b int64) {
		c := out.Counts[p]
		c.Checked++
		if gap {
			c.Gaps++
			c.Bytes += b
		}
		out.Counts[p] = c
	}
	// PowerMax: per storage group. A device is covered when any group it is
	// in (child or parent) has SRDF or snapshots; a group is a gap when none
	// of its devices is.
	pmGap := map[string]bool{} // array/sg with no copy, for the PVs
	gapAt := map[string]int{}  // "pm:array/sg" or "na:volume" -> index in out.Items
	if in.pmRead {
		type acc struct {
			array, sg    string
			bytes        int64
			devs         int
			covered      bool
			owner        map[string]int64
			by           map[string]string
			bestO, bestB string
		}
		groups := map[string]*acc{}
		for i := range in.hs {
			h := &in.hs[i]
			if h.Platform != "powermax" || len(h.Groups) == 0 || in.pmUnread[h.Array] {
				continue
			}
			cov := false
			for _, g := range h.Groups {
				k := h.Array + "/" + g
				cov = cov || in.srdf[k] || in.pmSnaps[k] > 0
			}
			o, by := in.ownerOf(h)
			for _, g := range h.Groups {
				k := h.Array + "/" + g
				a := groups[k]
				if a == nil {
					a = &acc{array: h.Array, sg: g, owner: map[string]int64{}, by: map[string]string{}}
					groups[k] = a
				}
				a.bytes += h.Bytes
				a.devs++
				a.covered = a.covered || cov
				a.owner[o] += h.Bytes
				a.by[o] = by
			}
		}
		for k, a := range groups {
			count("powermax", !a.covered, a.bytes)
			if a.covered {
				continue
			}
			pmGap[k] = true
			var top int64 = -1
			for o, n := range a.owner {
				if n > top || n == top && o < a.bestO {
					a.bestO, a.bestB, top = o, a.by[o], n
				}
			}
			gapAt["pm:"+k] = len(out.Items)
			out.Items = append(out.Items, ProtGap{Platform: "powermax", System: a.array, Object: a.sg, Bytes: a.bytes, Devices: a.devs,
				Owner: a.bestO, OwnerBy: a.bestB, Why: "no SRDF pair and no SnapVX snapshot"})
		}
	}
	// ONTAP volumes: DP volumes are copies themselves; root volumes hold no data.
	naGap := map[string]bool{} // volume name with no copy, for Trident PVs
	if in.naRead {
		for _, v := range in.vols {
			if strings.EqualFold(v.Type, "dp") || v.Name == "vol0" || strings.HasSuffix(v.Name, "_root") {
				continue
			}
			k := v.Cluster + "/" + v.SVM + "/" + v.Name
			if v.Bytes == 0 {
				v.Bytes = int64(in.naSize[k])
			}
			policy, polKnown := in.naPolicy[k]
			cov := in.mirrored[v.SVM+":"+v.Name] || in.naSnaps[k] > 0 || polKnown && !noSnapPolicy(policy)
			count("netapp", !cov, v.Bytes)
			if cov {
				continue
			}
			naGap[v.Name] = true
			h := topology.Holding{Cluster: v.Cluster2, OCP: v.OCP, Namespace: v.Namespace}
			o, by := in.ownerOf(&h)
			why := "no SnapMirror and no snapshots"
			if polKnown {
				why += ", snapshot policy none"
			}
			gapAt["na:"+v.Name] = len(out.Items)
			out.Items = append(out.Items, ProtGap{Platform: "netapp", System: v.Cluster, Object: v.SVM + ":" + v.Name, Bytes: v.Bytes,
				Owner: o, OwnerBy: by, Why: why})
		}
	}
	// OpenShift PVs on a device or volume with no copy.
	if in.pvsLoaded {
		for _, p := range in.pvs {
			var backing string
			known := false
			at := -1
			switch {
			case p.Array != "" && in.pmRead && !in.pmUnread[p.Array]:
				known = true
				gap := len(p.Groups) > 0
				for _, g := range p.Groups {
					gap = gap && pmGap[p.Array+"/"+g]
				}
				if gap {
					backing = "PowerMax " + p.Array + " " + p.Groups[0]
					if i, ok := gapAt["pm:"+p.Array+"/"+p.Groups[0]]; ok {
						at = i
					}
				}
			case p.ONTAPVolume != "" && in.naRead:
				known = true
				if naGap[p.ONTAPVolume] {
					backing = "ONTAP volume " + p.ONTAPVolume
					if i, ok := gapAt["na:"+p.ONTAPVolume]; ok {
						at = i
					}
				}
			}
			if !known {
				continue
			}
			count("openshift", backing != "", p.Bytes)
			if backing == "" {
				continue
			}
			claim := cmp.Or(p.Claim, p.PV) + " (" + p.Cluster + ")"
			if at >= 0 {
				// Its group or volume is already a row: the PV is counted there, once.
				it := &out.Items[at]
				it.PVs++
				switch {
				case it.PVs == 1:
					it.Claims = claim
				case it.PVs <= 3:
					it.Claims += ", " + claim
				}
				continue
			}
			h := topology.Holding{OCP: p.Cluster, Namespace: p.Namespace}
			o, by := in.ownerOf(&h)
			out.Items = append(out.Items, ProtGap{Platform: "openshift", System: p.Cluster, Object: cmp.Or(p.Claim, p.PV), Bytes: p.Bytes,
				Backing: backing, Owner: o, OwnerBy: by, Why: "its " + strings.SplitN(backing, " ", 2)[0] + " storage has no copy"})
		}
	}
	slices.SortFunc(out.Items, func(a, b ProtGap) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.System, b.System), cmp.Compare(a.Object, b.Object))
	})
	byOwner := map[string]*ProtOwner{}
	for _, it := range out.Items {
		if it.Platform == "openshift" {
			continue // its device or volume is already counted
		}
		o := byOwner[it.Owner]
		if o == nil {
			o = &ProtOwner{Owner: it.Owner}
			byOwner[it.Owner] = o
		}
		o.Gaps++
		o.Bytes += it.Bytes
	}
	for _, o := range byOwner {
		out.Owners = append(out.Owners, *o)
	}
	slices.SortFunc(out.Owners, func(a, b ProtOwner) int { return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Owner, b.Owner)) })
	if out.Owners == nil {
		out.Owners = []ProtOwner{}
	}
	if in.hasPFlex {
		out.NotChecked = append(out.NotChecked, "PowerFlex: snapshot policies and snapshot links are not read, so PowerFlex volumes are not listed")
	}
	return out
}

// loadProtection gathers the inputs: the topology and the replication reads.
func (s *Server) loadProtection(ctx context.Context, t *topology.Snapshot) (*protResp, error) {
	in := &protIn{srdf: map[string]bool{}, mirrored: map[string]bool{}, naPolicy: map[string]string{}}
	var errs []string
	hs, err := t.Holdings(ctx)
	if err != nil {
		return nil, err
	}
	in.hs = hs
	for i := range hs {
		in.hasPFlex = in.hasPFlex || hs[i].Platform == "powerflex"
	}
	if in.vols, err = t.ONTAPVolumeUses(ctx); err != nil {
		errs = append(errs, "ONTAP volumes: "+err.Error())
	}
	if in.pvs, err = t.PVBackings(ctx); err != nil {
		errs = append(errs, "OpenShift PVs: "+err.Error())
	} else {
		in.pvsLoaded = true
	}
	cr := compileOwners(s.owners())
	in.ownerOf = func(h *topology.Holding) (string, string) { return ownerOf(cr, h) }
	if s.Metrics == nil {
		in.notChkd = append(in.notChkd, "PowerMax and NetApp: no metrics store, so SRDF, SnapVX and SnapMirror are unknown")
		return classifyProtection(in), nil
	}
	repl, err := s.replCache.get("", func() (*replSet, error) {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadReplication(c)
	})
	if err != nil {
		in.notChkd = append(in.notChkd, "PowerMax and NetApp: replication not read: "+err.Error())
		return classifyProtection(in), nil
	}
	in.pmRead = repl.srdfRead && repl.snapRead
	in.naRead = repl.smRead && repl.naSnaps != nil
	if !in.pmRead {
		in.notChkd = append(in.notChkd, "PowerMax: SRDF or SnapVX snapshots not read")
	}
	if len(repl.pmUnread) > 0 {
		in.pmUnread = repl.pmUnread
		in.notChkd = append(in.notChkd, "PowerMax "+strings.Join(slices.Sorted(maps.Keys(repl.pmUnread)), ", ")+": Unisphere did not answer the SRDF and SnapVX read, so their storage groups are not judged")
	}
	if !in.naRead {
		in.notChkd = append(in.notChkd, "NetApp: SnapMirror or volume snapshots not read")
	}
	for _, it := range repl.Items {
		switch it.Kind {
		case "srdf":
			in.srdf[it.System+"/"+it.Object] = true
		case "snapmirror":
			in.mirrored[it.Object], in.mirrored[it.Source] = true, true
		}
	}
	in.pmSnaps, in.naSnaps, in.naSize = repl.pmSnaps, repl.naSnaps, repl.naSize
	// The snapshot policy, when Harvest's volume_labels has it (optional).
	now := time.Now()
	if ser, err := s.Metrics.QueryRange(ctx, "max by (cluster, svm, volume, snapshot_policy) (last_over_time(volume_labels[2h]))", now, now, time.Minute); err == nil {
		for _, x := range ser {
			if p, ok := x.Labels["snapshot_policy"]; ok && len(x.Points) > 0 {
				in.naPolicy[x.Labels["cluster"]+"/"+x.Labels["svm"]+"/"+x.Labels["volume"]] = p
			}
		}
	}
	out := classifyProtection(in)
	out.Errors = errs
	return out, nil
}

func (s *Server) protectionFor(t *topology.Snapshot) (*protResp, error) {
	sha, _ := s.Snaps.Info()
	return s.protCache.get(sha, func() (*protResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return s.loadProtection(ctx, t)
	})
}

// protection answers /api/protection?platform=&owner=&system=&q=&offset=&limit=.
// system is one array serial or cluster (the Replication page's array filter).
func (s *Server) protection(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	all, err := s.protectionFor(ref.Snap)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	q := r.URL.Query()
	writeJSON(w, filterProtection(all, q.Get("platform"), q.Get("owner"), q.Get("system"), q.Get("q"), page(r)))
}

func filterProtection(all *protResp, platform, owner, system, text string, p topology.Page) *protResp {
	text = strings.ToLower(strings.TrimSpace(text))
	out := *all
	out.Items = []ProtGap{}
	out.Total = 0
	out.At = time.Now().UTC()
	for _, it := range all.Items {
		// "openshift": the rows OpenShift PVs are on (their group or volume holds them).
		plat := platform != "" && it.Platform != platform && !(platform == "openshift" && it.PVs > 0)
		if plat || owner != "" && it.Owner != owner || system != "" && it.System != system {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(it.System+" "+it.Object+" "+it.Owner+" "+it.Backing+" "+it.Claims), text) {
			continue
		}
		if out.Total >= p.Offset && len(out.Items) < p.Limit {
			out.Items = append(out.Items, it)
		}
		out.Total++
	}
	if len(out.Owners) > 50 {
		out.Owners = out.Owners[:50]
	}
	return &out
}

// protectionTool: MCP protection_gaps.
func (s *Server) protectionTool(platform, owner, q string, limit int) (any, error) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	all, err := s.protectionFor(ref.Snap)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return filterProtection(all, platform, owner, "", q, topology.Page{Limit: limit}), nil
}

func protSummary(p *protResp) string {
	if p == nil {
		return ""
	}
	var parts []string
	for _, k := range []string{"powermax", "netapp"} {
		if c, ok := p.Counts[k]; ok && c.Gaps > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.Gaps, map[string]string{"powermax": "PowerMax groups", "netapp": "ONTAP volumes"}[k]))
		}
	}
	// OpenShift PVs sit on those groups and volumes: said apart, not added.
	out := strings.Join(parts, ", ")
	if c, ok := p.Counts["openshift"]; ok && c.Gaps > 0 {
		if out != "" {
			out += fmt.Sprintf(" (%d OpenShift PVs on them)", c.Gaps)
		} else {
			out = fmt.Sprintf("%d OpenShift PVs", c.Gaps)
		}
	}
	return out
}

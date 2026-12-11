package api

// What the slow VMs share (docs/bubbleup.md): the slow VMs now against all
// VMs, over every attribute of their SAN path (vCenter, cluster, host, FI,
// HBA driver and firmware, switch, ISL, array, director, front-end port, storage group, PowerFlex
// pool, ONTAP node and aggregate, datastore). An attribute most slow VMs
// have and few VMs overall have is where to look first. The path attributes
// are built once per snapshot (topology.PathAttrs); each answer is a count.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/analysis"
	"github.com/peleg2312/sanset/internal/topology"
)

// SharedAttr is one path attribute the slow VMs share more than all VMs do.
type SharedAttr struct {
	analysis.Lift
	Label string // "director", "storage group"
	Name  string // the value for people ("FA-1D on PowerMax 000120000123")
	Text  string // "82% of slow VMs use director FA-1D on PowerMax 000120000123; 3% of all VMs do"
	Link  string `json:",omitempty"`
}

// sharedResp is GET /api/estate/slow/shared.
type sharedResp struct {
	SlowVMs, AllVMs int
	Unknown         int // slow VMs not in the topology
	Shared          []SharedAttr
	// Verdict: one line, or empty when nothing stands out.
	Verdict string
	TookMs  int64
	At      time.Time
}

var attrLabel = map[string]string{
	topology.AttrVCenter: "vCenter", topology.AttrCluster: "cluster", topology.AttrHost: "ESXi host",
	topology.AttrDatastore: "datastore", topology.AttrFI: "fabric interconnect", topology.AttrSwitch: "MDS switch",
	topology.AttrISL: "ISLs of switch", topology.AttrArray: "array", topology.AttrDirector: "director",
	topology.AttrFEPort: "front-end port", topology.AttrSG: "storage group", topology.AttrPFSystem: "PowerFlex system",
	topology.AttrPFPool: "PowerFlex pool", topology.AttrONTAP: "ONTAP cluster", topology.AttrONTAPNode: "ONTAP node",
	topology.AttrONTAPAggr: "ONTAP aggregate", topology.AttrHBADriver: "HBA driver", topology.AttrHBAFW: "HBA firmware",
}

// attrName shows a value: array ids shortened, vCenter prefixes kept off.
func attrName(kind, v string) (name, link string) {
	switch kind {
	case topology.AttrCluster, topology.AttrDatastore:
		_, n := splitVMKey(v)
		return n, ""
	case topology.AttrHost:
		vc, n := splitVMKey(v)
		return n, "/hosts/" + vc + "/" + n
	case topology.AttrArray:
		return arrayName(v), "/luns?array=" + v
	case topology.AttrDirector, topology.AttrFEPort:
		arr, p, _ := strings.Cut(v, " ")
		if strings.Contains(p, ":") {
			return p + " on " + arrayName(arr), objHref("pmax-port", "array", arr, "port", p)
		}
		return p + " on " + arrayName(arr), objHref("pmax-director", "array", arr, "director", p)
	case topology.AttrSG:
		arr, sg, _ := strings.Cut(v, "/")
		return sg + " on " + arrayName(arr), objHref("pmax-sg", "array", arr, "sg", sg)
	}
	return v, ""
}

// shareText is the line for one attribute.
func shareText(l SharedAttr) string {
	verb := "use"
	switch l.Kind {
	case topology.AttrHost, topology.AttrCluster, topology.AttrVCenter:
		verb = "run on"
	case topology.AttrDatastore, topology.AttrSG, topology.AttrPFPool, topology.AttrONTAPAggr:
		verb = "sit on"
	}
	return fmt.Sprintf("%.0f%% of slow VMs %s %s %s; %s of all VMs do", l.SlowPct, verb, l.Label, l.Name, pctShort(l.AllPct))
}

func pctShort(p float64) string {
	if p < 1 {
		return "under 1%"
	}
	return fmt.Sprintf("%.0f%%", p)
}

func (s *Server) slowShared(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	site, err := siteParam(w, r, ref.Snap)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var vcAt map[string]string
	if site != "" {
		vcAt = nameSitesOf(r, ref.Snap)
	}
	out, err := s.sharedFor(ref.Snap, ref.SHA, site, vcAt)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, out)
}

// sharedFor: with site set (and vcAt, the names at each site), only that
// site's slow VMs and the site's VMs as the "all" they are compared with.
func (s *Server) sharedFor(t *topology.Snapshot, sha, site string, vcAt map[string]string) (*sharedResp, error) {
	return s.shareCache.get("shared|"+sha+"|"+s.freshSig()+"|"+site, held(s.Snaps, t, func() (*sharedResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ss, err := s.slowFor(t, true)
		if err != nil {
			return nil, err
		}
		ix, err := t.PathAttrs(ctx)
		if err != nil {
			return nil, err
		}
		slow := ss.slow
		if site != "" {
			here := func(k string) bool { vc, _ := splitVMKey(k); return vcAt[vc] == site }
			ix = ix.Restrict(here)
			slow = slices.DeleteFunc(slices.Clone(slow), func(k string) bool { return !here(k) })
		}
		return sharedOf(ix, slow), nil
	}))
}

// sharedOf ranks what the slow VMs share. Pure: the tests and the
// investigation agent call it with their own sets.
func sharedOf(ix *analysis.AttrIndex, slow []string) *sharedResp {
	t0 := time.Now()
	res := ix.BubbleUp(slow, analysis.BubbleOpts{})
	out := &sharedResp{SlowVMs: res.SlowItems, AllVMs: res.AllItems, Unknown: res.Unknown, Shared: []SharedAttr{}, At: time.Now()}
	for _, l := range res.Lifts {
		a := SharedAttr{Lift: l, Label: attrLabel[l.Kind]}
		if a.Label == "" {
			a.Label = l.Kind
		}
		a.Name, a.Link = attrName(l.Kind, l.Value)
		a.Same = nil
		for _, x := range l.Same { // "kind value" -> "label name"
			k, v, _ := strings.Cut(x, " ")
			n, _ := attrName(k, v)
			a.Same = append(a.Same, attrLabel[k]+" "+n)
		}
		a.Text = shareText(a)
		out.Shared = append(out.Shared, a)
	}
	switch {
	case out.SlowVMs < 3:
		out.Verdict = ""
	case len(out.Shared) == 0:
		out.Verdict = "The slow VMs share no part of the path more than all VMs do: no single component stands out."
	default:
		var parts []string
		for _, a := range out.Shared[:min(3, len(out.Shared))] {
			parts = append(parts, fmt.Sprintf("%s %s (%.0f%% of slow VMs, %s of all)", a.Label, a.Name, a.SlowPct, pctShort(a.AllPct)))
		}
		out.Verdict = "Most slow VMs share " + strings.Join(parts, "; ") + ". Shared is not proof: open one of them to see if it is off."
	}
	out.TookMs = time.Since(t0).Milliseconds()
	return out
}

package api

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
)

// advEstateSet is every object SANset knows a version of, for the advisories.
type advEstateSet struct {
	objects  []advisory.Object
	coverage []advCoverage
	errors   []string
}

// Versions come from what the collectors already publish (no new calls):
//   - PowerMax: sanset_powermax_array_info{array, model, ucode} (Unisphere's
//     array details, read with the hourly inventory);
//   - MDS, PowerFlex, UCS Central: sanset_source_info{version};
//   - ONTAP: Harvest's node_labels{version} (assumption: docs/advisories.md).
//
// Features: SRDF and SnapVX from the replication state, SAN Analytics and
// port speeds from the topology. ESXi builds and HBA firmware are not polled.
func (s *Server) advEstate(ctx context.Context) (*advEstateSet, error) {
	return s.advCache.getTTL("", 5*time.Minute, func() (*advEstateSet, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return s.loadAdvEstate(ctx)
	})
}

var reONTAPVersion = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?(?:(?:P|RC|D|X)\d+)?`)

func (s *Server) loadAdvEstate(ctx context.Context) (*advEstateSet, error) {
	out := &advEstateSet{}
	type q struct {
		query string
		rows  []map[string]string
		vals  []float64
		err   error
	}
	qs := map[string]*q{
		"pmax":  {query: "max by (instance, array, model, ucode) (last_over_time(sanset_powermax_array_info[3h]))"},
		"src":   {query: "max by (source, instance, version) (last_over_time(sanset_source_info[1d]))"},
		"ontap": {query: "max by (cluster, node, version) (last_over_time(node_labels[3h]))"},
		"srdf":  {query: "count by (array) (last_over_time(sanset_powermax_srdf_state[3h]))"},
		"snap":  {query: "max by (array) (last_over_time(sanset_powermax_sg_snapshots[3h]))"},
	}
	if s.Metrics != nil {
		var fns []func()
		for _, x := range qs {
			x := x
			fns = append(fns, func() {
				now := time.Now()
				ser, err := s.Metrics.QueryRange(ctx, x.query, now, now, time.Minute)
				if err != nil {
					x.err = err
					return
				}
				for _, sr := range ser {
					if n := len(sr.Points); n > 0 {
						x.rows = append(x.rows, sr.Labels)
						x.vals = append(x.vals, sr.Points[n-1][1])
					}
				}
			})
		}
		parallel(fns...)
		for _, k := range []string{"pmax", "src", "ontap", "srdf", "snap"} {
			if qs[k].err != nil {
				out.errors = append(out.errors, fmt.Sprintf("versions (%s): %s", k, shortErr(qs[k].err)))
			}
		}
	} else {
		out.errors = append(out.errors, "metrics store not configured: no versions known")
		for _, x := range qs {
			x.err = fmt.Errorf("no metrics")
		}
	}
	// Topology: which objects exist, so ones with no version are counted.
	var arrays, pflex map[string]string
	var ontapClusters []string
	var switches []string
	san := map[string]bool{}
	speeds := map[string]map[string]bool{}
	hosts := 0
	if t, err := s.Snaps.Get(); err == nil {
		if so, err := t.SourceObjects(ctx); err == nil {
			arrays, pflex = so.Arrays, so.PowerFlex
		}
		ontapClusters, _ = t.ONTAPClusters(ctx)
		if sw, err := t.Switches(ctx); err == nil {
			for _, x := range sw {
				switches = append(switches, x.Name)
				san[x.Name] = len(x.AnalyticsPorts) > 0
			}
		}
		speeds, _ = t.PortSpeeds(ctx)
		if sm, err := t.Summary(ctx); err == nil {
			hosts = sm.Hosts
		}
	}
	// PowerMax arrays.
	srdf, snaps := map[string]bool{}, map[string]bool{}
	for i, l := range qs["srdf"].rows {
		srdf[l["array"]] = qs["srdf"].vals[i] > 0
	}
	for i, l := range qs["snap"].rows {
		snaps[l["array"]] = qs["snap"].vals[i] > 0
	}
	// An upgrade inside the query window leaves two series (old and new
	// version) for a while: keep the higher version.
	seen := map[string]bool{}
	newer := func(product, name, ver string) bool {
		for i := range out.objects {
			o := &out.objects[i]
			if o.Product == product && o.Name == name {
				if ver != "" && (o.Version == "" || advisory.Compare(ver, o.Version) > 0) {
					o.Version = ver
				}
				return true
			}
		}
		return false
	}
	pmKnown := func() map[string]bool {
		k := map[string]bool{}
		if qs["srdf"].err == nil {
			k["srdf"] = true
		}
		if qs["snap"].err == nil {
			k["snapvx"] = true
		}
		return k
	}
	addPM := func(array, where, model, ver string) {
		if seen[array] {
			newer("powermax", array, ver)
			return
		}
		seen[array] = true
		out.objects = append(out.objects, advisory.Object{Product: "powermax", Name: array, Where: where, Model: strings.ReplaceAll(model, "_", " "), Version: ver,
			Link: "/capacity", Features: map[string]bool{"srdf": srdf[array], "snapvx": snaps[array]}, Known: pmKnown()})
	}
	for _, l := range qs["pmax"].rows {
		addPM(l["array"], l["instance"], l["model"], l["ucode"])
	}
	for _, a := range sortedKeys(arrays) {
		addPM(a, arrays[a], "", "")
	}
	// Source versions: MDS per switch, PowerFlex per gateway, UCS Central.
	srcVer := map[string]map[string]string{}
	for _, l := range qs["src"].rows {
		if srcVer[l["source"]] == nil {
			srcVer[l["source"]] = map[string]string{}
		}
		srcVer[l["source"]][l["instance"]] = l["version"]
	}
	mdsSeen := map[string]bool{}
	addMDS := func(name, ver string) {
		if mdsSeen[name] {
			newer("mds", name, ver)
			return
		}
		mdsSeen[name] = true
		f := map[string]bool{"san_analytics": san[name], "port_64g": speeds[name]["64"], "port_32g": speeds[name]["32"]}
		k := map[string]bool{}
		if _, ok := san[name]; ok {
			k["san_analytics"] = true
		}
		if len(speeds[name]) > 0 {
			k["port_64g"], k["port_32g"] = true, true
		}
		out.objects = append(out.objects, advisory.Object{Product: "mds", Name: name, Version: ver, Link: "/fabric/" + name, Features: f, Known: k})
	}
	for _, n := range sortedKeys(srcVer["mds"]) {
		addMDS(n, srcVer["mds"][n])
	}
	for _, n := range switches {
		addMDS(n, "")
	}
	pfSeen := map[string]bool{}
	for _, sys := range sortedKeys(pflex) {
		pfSeen[sys] = true
		out.objects = append(out.objects, advisory.Object{Product: "powerflex", Name: sys, Where: pflex[sys], Version: srcVer["powerflex"][pflex[sys]]})
	}
	for _, gw := range sortedKeys(srcVer["powerflex"]) {
		used := false
		for _, src := range pflex {
			used = used || src == gw
		}
		if !used && !pfSeen[gw] {
			out.objects = append(out.objects, advisory.Object{Product: "powerflex", Name: gw, Where: gw, Version: srcVer["powerflex"][gw]})
		}
	}
	for _, n := range sortedKeys(srcVer["ucs"]) {
		out.objects = append(out.objects, advisory.Object{Product: "ucs", Name: n, Version: srcVer["ucs"][n]})
	}
	// ONTAP nodes (Harvest), and clusters Harvest gave no version for.
	naSeen := map[string]bool{}
	for _, l := range qs["ontap"].rows {
		v := reONTAPVersion.FindString(l["version"])
		name := l["node"]
		if name == "" {
			name = l["cluster"]
		}
		naSeen[l["cluster"]] = true
		out.objects = append(out.objects, advisory.Object{Product: "ontap", Name: name, Where: l["cluster"], Version: v})
	}
	for _, c := range ontapClusters {
		if !naSeen[c] {
			out.objects = append(out.objects, advisory.Object{Product: "ontap", Name: c, Where: c})
		}
	}
	sort.SliceStable(out.objects, func(i, j int) bool {
		a, b := out.objects[i], out.objects[j]
		if a.Product != b.Product {
			return a.Product < b.Product
		}
		return a.Name < b.Name
	})
	// Coverage: what SANset can and cannot match.
	count := map[string][2]int{}
	for _, o := range out.objects {
		c := count[o.Product]
		if o.Version != "" {
			c[0]++
		} else {
			c[1]++
		}
		count[o.Product] = c
	}
	notes := map[string]string{
		"powermax":  "ucode and model from Unisphere's array details (hourly)",
		"mds":       "NX-OS release from show version",
		"powerflex": "the gateway's PowerFlex version, for every system behind it",
		"ontap":     "Harvest node_labels version",
		"ucs":       "UCS Central version only: fabric interconnect firmware is not polled",
	}
	for _, p := range []string{"powermax", "ontap", "mds", "powerflex", "ucs"} {
		c := count[p]
		n := notes[p]
		if c[1] > 0 {
			n = advNoVersionNote(c[1], n)
		}
		out.coverage = append(out.coverage, advCoverage{Product: p, Name: advisory.ProductName(p), Known: c[0], NoVersion: c[1], Note: n})
	}
	out.coverage = append(out.coverage,
		advCoverage{Product: "esxi", Name: "ESXi", NoVersion: hosts, Note: "ESXi builds are not polled: ESXi rules cannot match yet"},
		advCoverage{Product: "hba", Name: "HBA", Note: "HBA driver and firmware are not polled: HBA rules cannot match yet"})
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// advNoVersionNote: "18 with no version yet (from Harvest node_labels version)".
// The source note starts lower case ("the gateway's ..."), so it is not a sentence of its own.
func advNoVersionNote(n int, from string) string {
	return fmt.Sprintf("%d with no version yet (source: %s)", n, from)
}

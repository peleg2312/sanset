package sim

import (
	"fmt"
	"net/http"
	"strconv"
)

// simRDF is one replicated storage group of a simulated array.
type simRDF struct {
	SG, State string
	Group     int
}

// rdfPairs: the first storage groups of each array replicate: two SRDF/S
// in group 10, one SRDF/A in group 20, and on the first array one more in
// group 30, suspended.
func (e *Estate) rdfPairs(a int) []simRDF {
	sgs := sortedKeys(e.SGs[a])
	var out []simRDF
	for i, sg := range sgs {
		switch {
		case i < 2 && e.metroBias(a): // -fault unisphere-metro-bias (metro.go)
			out = append(out, simRDF{sg, "ActiveBias", 10})
		case i < 2:
			out = append(out, simRDF{sg, "Synchronized", 10})
		case i == 2:
			out = append(out, simRDF{sg, "Consistent", 20})
		case i == 3 && a == 0:
			out = append(out, simRDF{sg, "Suspended", 30})
		}
	}
	return out
}

// snapCount is a storage group's SnapVX snapshot count: one in five groups
// has a few, and one group of the first array has too many.
func (e *Estate) snapCount(a int, sg string) int {
	if a == 0 && sg == sortedKeys(e.SGs[a])[len(e.SGs[a])-1] {
		return 248
	}
	if fnvIdx(sg+"hassnap", 5) != 0 {
		return 0 // most groups have no snapshots
	}
	return 1 + fnvIdx(sg+"snap", 8)
}

// replicationRoutes serves Unisphere's classic replication API (GET only):
// RDF groups, replicated storage groups, their SRDF state and snapshots.
func (e *Estate) replicationRoutes(mux *http.ServeMux, byID map[string]int) {
	base := "GET /univmax/restapi/101/replication/symmetrix/{id}"
	remote := func(a int) string { return e.ArrayIDs[(a+1)%len(e.ArrayIDs)] }
	groups := map[int][2]string{10: {"PROD_SYNC", "Synchronous"}, 20: {"DR_ASYNC", "Asynchronous"}, 30: {"APP_DR", "Asynchronous"}}
	arr := func(w http.ResponseWriter, r *http.Request) (int, bool) {
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
		}
		return a, ok
	}
	mux.HandleFunc(base+"/rdf_group", func(w http.ResponseWriter, r *http.Request) {
		a, ok := arr(w, r)
		if !ok {
			return
		}
		list := []any{map[string]any{"rdfgNumber": 10, "label": "PROD_SYNC"}, map[string]any{"rdfgNumber": 20, "label": "DR_ASYNC"}}
		if a == 0 {
			list = append(list, map[string]any{"rdfgNumber": 30, "label": "APP_DR"})
		}
		writeJSON(w, map[string]any{"rdfGroupID": list})
	})
	mux.HandleFunc(base+"/rdf_group/{n}", func(w http.ResponseWriter, r *http.Request) {
		a, ok := arr(w, r)
		if !ok {
			return
		}
		n, _ := strconv.Atoi(r.PathValue("n"))
		g, ok := groups[n]
		if !ok || (n == 30 && a != 0) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, e.metroGroup(a, n, map[string]any{"rdfgNumber": n, "label": g[0], "remoteRdfgNumber": n, "remoteSymmetrix": remote(a), "numDevices": 24,
			"modes": []string{g[1]}, "type": "Dynamic", "async": g[1] == "Asynchronous", "metro": false}))
	})
	mux.HandleFunc(base+"/storagegroup", func(w http.ResponseWriter, r *http.Request) {
		a, ok := arr(w, r)
		if !ok {
			return
		}
		var names []string
		for _, sg := range sortedKeys(e.SGs[a]) {
			if e.snapCount(a, sg) > 0 || len(e.pairsOf(a, sg)) > 0 {
				names = append(names, sg)
			}
		}
		writeJSON(w, map[string]any{"name": names})
	})
	mux.HandleFunc(base+"/storagegroup/{sg}", func(w http.ResponseWriter, r *http.Request) {
		a, ok := arr(w, r)
		if !ok {
			return
		}
		sg := r.PathValue("sg")
		if _, ok := e.SGs[a][sg]; !ok {
			http.NotFound(w, r)
			return
		}
		n := e.snapCount(a, sg)
		snaps := make([]string, n)
		for i := range snaps {
			snaps[i] = fmt.Sprintf("snap_%03d", i)
		}
		writeJSON(w, map[string]any{"storageGroupName": sg, "symmetrixId": e.ArrayIDs[a], "rdf": len(e.pairsOf(a, sg)) > 0,
			"numSnapVXSnapshots": n, "snapVXSnapshots": snaps})
	})
	mux.HandleFunc(base+"/storagegroup/{sg}/rdf_group", func(w http.ResponseWriter, r *http.Request) {
		a, ok := arr(w, r)
		if !ok {
			return
		}
		var ns []int
		for _, p := range e.pairsOf(a, r.PathValue("sg")) {
			ns = append(ns, p.Group)
		}
		writeJSON(w, map[string]any{"rdfgs": ns})
	})
	mux.HandleFunc(base+"/storagegroup/{sg}/rdf_group/{n}", func(w http.ResponseWriter, r *http.Request) {
		a, ok := arr(w, r)
		if !ok {
			return
		}
		n, _ := strconv.Atoi(r.PathValue("n"))
		for _, p := range e.pairsOf(a, r.PathValue("sg")) {
			if p.Group != n {
				continue
			}
			tracks := 0
			if p.State == "Suspended" {
				tracks = 500000 + fnvIdx(p.SG, 400000)
			}
			writeJSON(w, map[string]any{"storageGroupName": p.SG, "symmetrixId": e.ArrayIDs[a], "rdfGroupNumber": n, "states": []string{p.State},
				"modes": []string{groups[n][1]}, "volumeRdfTypes": []string{"R1"}, "largerRdfSides": []string{"Equal"}, "totalTracks": tracks})
			return
		}
		http.NotFound(w, r)
	})
}

func (e *Estate) pairsOf(a int, sg string) []simRDF {
	var out []simRDF
	for _, p := range e.rdfPairs(a) {
		if p.SG == sg {
			out = append(out, p)
		}
	}
	return out
}

package api

import (
	"fmt"
	"strings"
)

// PowerMax write pending and SRDF/S write time in the VM diagnosis.
//
// Write pending: writes land in cache and are destaged later. Near the
// array's write-pending limit PowerMax delays new host writes; reads are
// served as usual. SRDF/S (and Metro): a write is acknowledged only after
// the remote array has it, so every write carries the RDF round trip.
// Both show as slow writes with normal reads.

// Cache write pending, % of cache (not yet a setting).
const (
	wpWarn = 50.0
	wpBad  = 70.0
)

// pmaxWriteQueries asks for array write pending and, for the VM's groups,
// their synchronous RDF groups and those groups' write time.
func pmaxWriteQueries(q *queries, groups map[[2]string]bool, wpNow, wpPeak, gSync, rdfsNow, rdfsNorm, rdfsPeak *map[string]float64) {
	var arr, sgs []string
	for k := range groups {
		arr, sgs = append(arr, k[0]), append(sgs, k[1])
	}
	as := fmt.Sprintf("{array=~%s}", metricRE(uniq(arr)))
	akey := func(l map[string]string) string { return l["array"] }
	q.run("max by (array) (avg_over_time(sanset_powermax_array_percent_cache_wp"+as+"[15m]))", akey, wpNow)
	q.run("max by (array) (max_over_time(sanset_powermax_array_percent_cache_wp"+as+"[24h]))", akey, wpPeak)
	// Replication state is hourly and re-emitted; mode is checked in Go.
	ss := fmt.Sprintf("{array=~%s,sg=~%s}", metricRE(uniq(arr)), metricRE(uniq(sgs)))
	q.run("max by (array, sg, rdf_group, mode) (last_over_time(sanset_powermax_srdf_state"+ss+"[2h]))", func(l map[string]string) string {
		if !syncMode(l["mode"]) {
			return ""
		}
		return l["array"] + "/" + l["sg"] + "/" + l["rdf_group"]
	}, gSync)
	gkey := func(l map[string]string) string { return l["array"] + "/" + l["rdf_group"] }
	by := "max by (array, rdf_group) "
	q.run(by+"(avg_over_time(sanset_powermax_rdfs_response_time"+as+"[15m]))", gkey, rdfsNow)
	q.run(norm28(by+"(quantile_over_time(0.5, sanset_powermax_rdfs_response_time"+as+"[28d]))"), gkey, rdfsNorm)
	q.run(by+"(max_over_time(sanset_powermax_rdfs_response_time"+as+"[24h]))", gkey, rdfsPeak)
}

// syncMode: SRDF/S or SRDF/Metro (Unisphere "Synchronous", "Active").
func syncMode(mode string) bool {
	for _, m := range strings.Split(strings.ToLower(mode), ",") {
		if m = strings.TrimSpace(m); m == "synchronous" || m == "active" {
			return true
		}
	}
	return false
}

func writePendingCheck(now, peak *float64) Check {
	c := limitCheck("Cache write pending", "%", now, peak, wpWarn, wpBad)
	c.Note = fmt.Sprintf("share of cache waiting to be written; PowerMax delays writes near its limit (warn %.0f%%, bad %.0f%%)", wpWarn, wpBad)
	if c.State == "nodata" {
		c.Note = "not reported (Unisphere Array category)"
	}
	return c
}

// srdfSyncCheck is the SRDF/S write time of the group's synchronous RDF
// group; ok is false when the group is not in one. Bad when it is off its
// normal (2x and 1 ms) or carries half the group's write response.
func srdfSyncCheck(array, sg string, gSync, now, norm, peak map[string]float64, groupWrite *float64) (Check, bool) {
	var rdfg string
	for k := range gSync {
		if a, rest, _ := strings.Cut(k, "/"); a == array {
			if s, g, _ := strings.Cut(rest, "/"); s == sg && (rdfg == "" || g < rdfg) {
				rdfg = g
			}
		}
	}
	if rdfg == "" {
		return Check{}, false
	}
	id := array + "/" + rdfg
	c := Check{Label: "SRDF/S write time", Unit: "ms", Now: ptr(now, id), Normal: ptr(norm, id), Peak: ptr(peak, id), State: "nodata",
		Note: "RDF group " + rdfg + ": time each write waits for the remote array"}
	if c.Now == nil {
		c.Note = "RDF group " + rdfg + ": not reported (Unisphere RDFS category)"
		return c, true
	}
	c.State = ratioCheck(c.Now, c.Normal, 1)
	if c.State == "ok" && groupWrite != nil && *c.Now >= 1 && *c.Now >= 0.5**groupWrite && isSlow(groupWrite, nil) {
		c.State = "bad"
	}
	return c, true
}

// pmaxWriteVerdict: the group's writes are slow and its reads are not.
// Write pending near the limit comes first (the array holds every write),
// then the SRDF/S round trip.
func pmaxWriteVerdict(d *Diagnosis, resp string, arraySlow *Check, find func(k, label string, states ...string) (*DiagItem, *Check),
	set func(key, code, title, detail string, next ...string)) {
	if resp != "Write response" {
		return
	}
	it, c := find("group", resp, "bad", "warn")
	if it == nil || c != arraySlow {
		return
	}
	quiet := "" // reads slow too: write pending is recorded, never the fallback (diagnose_rank.go)
	if rd := findCheck(it, "Read response"); rd == nil || rd.State != "ok" {
		quiet = "?"
	}
	if pi, wp := find("pool", "Cache write pending", "bad"); pi != nil {
		set(quiet+"pool", "pmax-write-pending", fmt.Sprintf("The array's cache is near its write-pending limit (%s)", pctText(wp.Now)),
			fmt.Sprintf("Write pending on %s is %s of cache, so PowerMax holds back new writes until it destages. Group %s writes take %s%s; its reads are normal.",
				pi.Sub, pctText(wp.Now), it.Name, msText(c.Now), againstNorm(c.Normal)),
			"Find what writes the most on this array now (storage groups by write IOPS): a backup, restore or load job.",
			"Check the back end in Unisphere: drive or engine faults, SRDF/A spillover, compression.")
	}
	if sc := findCheck(it, "SRDF/S"); sc != nil && sc.State == "bad" && quiet == "" {
		set("group", "pmax-srdf-sync", fmt.Sprintf("Storage group %s waits for SRDF/S: remote write time %s", it.Name, msText(sc.Now)),
			fmt.Sprintf("Each write waits for the remote array (%s%s). Group writes take %s; its reads are normal.",
				msText(sc.Now), againstNorm(sc.Normal), msText(c.Now)),
			"Check the RDF links in Unisphere: link errors, a link down, RDF director busy, distance or a busy remote array.",
			"If the remote copy can lag a little, SRDF/A removes this cost from every write.")
	}
}

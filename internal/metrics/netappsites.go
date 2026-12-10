package metrics

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// Two NetApp clusters at two sites may carry the same name (and the same SVM
// and volume names). Harvest tells them apart by its datacenter label, but
// every NetApp key is cluster/svm/volume, so they merged into one.
//
// When sites are configured (sites: or source site:) and one cluster name is
// reported under two or more datacenter labels that are themselves site names
// (case-insensitive), the name is "shared": its answer series get the cluster
// "name@datacenter" in this one place (VMClient.QueryRange, like the vserver
// fix in harvestsvm.go), so the inventory, topology, pages and links all key
// the two apart. Names that are unique stay exactly as they were (old links
// keep working). The datacenter labels of one cluster polled twice (a ZAPI to
// Rest move: "sim" and "sim-b") are not site names, so they do not split it.
// Guess: Harvest's datacenter label is the site name; a site that names its
// datacenters otherwise keeps the old merged key (and the Sources page says so).

type naSiteState struct {
	sites  map[string]string // lower-case site name -> as configured
	shared map[string]bool   // cluster names held at two sites
	found  map[string][]string
	read   bool // found was read at least once (SetNetAppDatacenters)
}

var naSites atomic.Pointer[naSiteState]

// SetNetAppSites sets the configured site names (called on every config load,
// like SetNetAppExclude). The datacenter labels last found are kept.
func SetNetAppSites(names []string) {
	st := &naSiteState{sites: map[string]string{}}
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			st.sites[strings.ToLower(n)] = n
		}
	}
	if old := naSites.Load(); old != nil {
		st.found, st.read = old.found, old.read
	}
	st.recompute()
	naSites.Store(st)
}

func (st *naSiteState) recompute() {
	st.shared = map[string]bool{}
	for c, dcs := range st.found {
		n := 0
		for _, d := range dcs {
			if _, ok := st.sites[strings.ToLower(d)]; ok {
				n++
			}
		}
		if n >= 2 {
			st.shared[c] = true
		}
	}
}

// SetNetAppDatacenters records which datacenter labels each cluster name has.
func SetNetAppDatacenters(found map[string][]string) {
	st := &naSiteState{sites: map[string]string{}, found: found, read: true}
	if old := naSites.Load(); old != nil {
		st.sites = old.sites
	}
	st.recompute()
	naSites.Store(st)
}

// NetAppSitesPending is true while sites are configured but the datacenter
// labels were not read yet (a pod just started): NetApp keys are still the
// plain cluster names then, and would change to name@site a minute later.
// Whatever keeps state by those keys (incidents) waits.
func NetAppSitesPending() bool {
	st := naSites.Load()
	return st != nil && len(st.sites) >= 2 && !st.read
}

// SharedNetAppClusters lists the names held at two sites (for the UI and probe).
func SharedNetAppClusters() []string {
	st := naSites.Load()
	if st == nil {
		return nil
	}
	var out []string
	for c := range st.shared {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// RefreshNetAppSites reads, with one small query, which datacenter labels each
// cluster has, and keeps the answer. It does nothing without configured sites.
func RefreshNetAppSites(ctx context.Context, q *VMClient, now time.Time) error {
	if st := naSites.Load(); st == nil || len(st.sites) < 2 {
		return nil
	}
	ser, err := q.QueryRange(ctx, `count by (cluster, datacenter) (last_over_time(volume_labels[6h]))`, now, now, time.Minute)
	if err != nil {
		return err
	}
	found := map[string][]string{}
	for _, s := range ser {
		c, d := s.Labels["cluster"], s.Labels["datacenter"]
		if c != "" && d != "" {
			found[c] = append(found[c], d)
		}
	}
	SetNetAppDatacenters(found)
	return nil
}

// QualifyNetApp is the key name of a cluster seen under datacenter dc.
func QualifyNetApp(cluster, dc string) string {
	st := naSites.Load()
	if st == nil || !st.shared[cluster] || dc == "" {
		return cluster
	}
	if site, ok := st.sites[strings.ToLower(dc)]; ok {
		return cluster + "@" + site
	}
	return cluster
}

// SplitNetApp is the cluster and site of a name from QualifyNetApp (site ""
// for a plain name).
func SplitNetApp(name string) (cluster, site string) {
	if i := strings.LastIndex(name, "@"); i > 0 {
		if st := naSites.Load(); st != nil && st.shared[name[:i]] {
			return name[:i], name[i+1:]
		}
	}
	return name, ""
}

func netAppSharedAny() bool {
	st := naSites.Load()
	return st != nil && len(st.shared) > 0
}

var clusterMatchRE = regexp.MustCompile(`\bcluster(=~?)"((?:[^"\\]|\\.)*)"`)

// netAppSiteQuery rewrites a Harvest query so the answer carries the
// datacenter label and a selector naming "name@site" reads that site's series:
// label lists naming cluster also name datacenter; cluster="a@s" becomes
// cluster="a",datacenter=~"(?i)s"; in a regex "a@s" becomes "a" (both sites'
// series come back, the caller's key picks its own).
func netAppSiteQuery(q string) string {
	if !netAppSharedAny() {
		return q
	}
	q = labelListRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := labelListRE.FindStringSubmatch(m)
		var has, hasCluster bool
		for _, l := range strings.Split(sub[3], ",") {
			switch strings.TrimSpace(l) {
			case "datacenter":
				has = true
			case "cluster":
				hasCluster = true
			}
		}
		if has || !hasCluster {
			return m
		}
		return sub[1] + sub[2] + "(" + sub[3] + ", datacenter)"
	})
	return clusterMatchRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := clusterMatchRE.FindStringSubmatch(m)
		if !strings.Contains(sub[2], "@") {
			return m
		}
		if sub[1] == "=" {
			if c, s := SplitNetApp(sub[2]); s != "" {
				return `cluster="` + c + `",datacenter=~"(?i)` + regexp.QuoteMeta(s) + `"`
			}
			return m
		}
		parts := strings.Split(sub[2], "|")
		for i, p := range parts {
			if c, s := SplitNetApp(p); s != "" {
				parts[i] = c
			}
		}
		return `cluster=~"` + strings.Join(parts, "|") + `"`
	})
}

// qualifyNetAppSeries gives the series of a shared cluster name the
// "name@site" cluster, from their datacenter label.
func qualifyNetAppSeries(ser []Series) {
	if !netAppSharedAny() {
		return
	}
	for _, s := range ser {
		if c := s.Labels["cluster"]; c != "" {
			s.Labels["cluster"] = QualifyNetApp(c, s.Labels["datacenter"])
		}
	}
}

// SiteNames lists the configured sites: the sites list and every source's site.
func SiteNames(sites []config.Site, srcs []config.Source) []string {
	var out []string
	for _, s := range sites {
		out = append(out, s.Name)
	}
	for _, s := range srcs {
		if s.Site != "" {
			out = append(out, s.Site)
		}
	}
	return out
}

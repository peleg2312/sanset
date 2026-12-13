package api

// Settings > NetApp (docs/netapp-exclude.md): every NetApp cluster and SVM
// Harvest reports, and the ones SANset leaves out. SANset never changes
// Harvest: it only stops reading what is excluded (metrics.NetAppExcluded).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
	"github.com/peleg2312/sanset/internal/weakmap"
)

// NetAppSVM is one SVM Harvest reports.
type NetAppSVM struct {
	Name     string `json:"name"`
	Volumes  int    `json:"volumes"`
	LUNs     int    `json:"luns"`
	Excluded bool   `json:"excluded"`
	Missing  bool   `json:"missing,omitempty"` // excluded but no longer in Harvest
}

// NetAppCluster is one cluster Harvest reports, with its SVMs.
type NetAppCluster struct {
	Name       string      `json:"name"`
	Datacenter string      `json:"datacenter,omitempty"` // Harvest's datacenter label
	Volumes    int         `json:"volumes"`
	LUNs       int         `json:"luns"`
	Excluded   bool        `json:"excluded"`
	Missing    bool        `json:"missing,omitempty"`
	SVMs       []NetAppSVM `json:"svms"`
}

type netappFoundResp struct {
	Clusters []NetAppCluster `json:"clusters"`
	// Feeds: per cluster and kind of data, which reader SANset uses and why
	// (metrics.NetAppFeeds; empty when only Harvest is read).
	Feeds []metrics.NetAppFeed `json:"feeds"`
	// Addresses: each NetApp source, what its address was found to be and
	// what each cluster behind it gets.
	Addresses []NetAppAddress `json:"addresses"`
	Error     string          `json:"error,omitempty"`
}

// NetAppAddress is one NetApp source (an address and an account).
type NetAppAddress struct {
	Source   string               `json:"source"`
	Kind     string               `json:"kind"` // ontap | aiqum | console | harvest | "" (not found yet)
	Version  string               `json:"version,omitempty"`
	Clusters []NetAppAddressState `json:"clusters"`
}

// NetAppAddressState is what one cluster behind an address gets.
type NetAppAddressState struct {
	Cluster string `json:"cluster"`
	State   string `json:"state"` // read | read_directly | excluded | no_gateway | failed
	Why     string `json:"why"`
}

// netappAddresses reads the NetApp sources' status series.
func (s *Server) netappAddresses(ctx context.Context, now time.Time) []NetAppAddress {
	out := []NetAppAddress{}
	if s.Metrics == nil {
		return out
	}
	info, err := s.Metrics.QueryRange(ctx, "max by (instance, kind, version) (last_over_time(sanset_netapp_address_info[15m]))", now, now, time.Minute)
	if err != nil {
		return out
	}
	idx := map[string]int{}
	for _, x := range info {
		idx[x.Labels["instance"]] = len(out)
		out = append(out, NetAppAddress{Source: x.Labels["instance"], Kind: x.Labels["kind"], Version: x.Labels["version"], Clusters: []NetAppAddressState{}})
	}
	st, _ := s.Metrics.QueryRange(ctx, "max by (instance, cluster, state, why) (last_over_time(sanset_netapp_cluster_state[15m]))", now, now, time.Minute)
	for _, x := range st {
		i, ok := idx[x.Labels["instance"]]
		if !ok {
			continue
		}
		out[i].Clusters = append(out[i].Clusters, NetAppAddressState{Cluster: x.Labels["cluster"], State: x.Labels["state"], Why: x.Labels["why"]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	for i := range out {
		sort.Slice(out[i].Clusters, func(a, b int) bool { return out[i].Clusters[a].Cluster < out[i].Clusters[b].Cluster })
	}
	return out
}

// The reads: one series per volume and per LUN (max: two pollers of one
// cluster export each series twice), counted per cluster and SVM.
const (
	naFoundVols = "count by (cluster, svm, datacenter) (max by (cluster, svm, datacenter, volume) (last_over_time(volume_labels[6h])))"
	naFoundLUNs = "count by (cluster, svm, datacenter) (max by (" + naLUNBy + ", datacenter) (last_over_time({__name__=~\"lun_labels|lun_serial_labels\"}[6h])))"
	// naFoundAny: every cluster and SVM any Harvest object names, so a
	// cluster with performance, aggregate or node series and no volume or
	// LUN labels (another template, a ZAPI poller) is listed too: the Arrays
	// page shows those. Counted 0 volumes and LUNs.
	naFoundAny = "count by (cluster, svm, datacenter) (last_over_time({__name__=~\"aggr_space_total|aggr_labels|node_labels|node_cpu_busy|cluster_new_status|cluster_labels|svm_labels|vserver_labels|volume_total_ops|volume_read_ops|volume_size_total|lun_total_ops|namespace_labels|fcp_lif_total_ops|qos_ops\"}[6h]))"
)

// netappFound serves GET /api/settings/netapp.
func (s *Server) netappFound(w http.ResponseWriter, r *http.Request) {
	out := netappFoundResp{Clusters: []NetAppCluster{}, Feeds: metrics.NetAppFeeds(), Addresses: []NetAppAddress{}}
	if out.Feeds == nil {
		out.Feeds = []metrics.NetAppFeed{}
	}
	var ex []config.NetAppExclude
	if s.Settings != nil {
		if base, ov, _, err := s.readSettings(r.Context()); err == nil {
			ex = ov.Apply(base).NetAppExclude
		}
	}
	if s.Metrics == nil {
		out.Error = "No metrics database is set, so SANset cannot read Harvest."
	} else {
		// The reads take 0.3-0.7 s at full scale; the tree (with the exclude
		// list, which a save changes) is built per request from a copy kept 1 minute.
		f, _ := naFoundCaches.LoadOrStore(s, &cache[*naFound]{}).getTTL("found", time.Minute, func() (*naFound, error) {
			return s.loadNAFound(context.WithoutCancel(r.Context())), nil
		})
		out.Error, out.Addresses = f.err, f.addrs
		vols, luns, known := f.vols, f.luns, f.known
		out.Clusters = netappTree(slices.Concat(vols, known), luns, ex)
	}
	if out.Error == "" && len(out.Clusters) == 0 {
		out.Error = "No NetApp source (Harvest, a cluster, Unified Manager or Console) reports volumes in the last 6 hours."
	}
	if out.Clusters == nil {
		out.Clusters = netappTree(nil, nil, ex)
	}
	writeJSON(w, out)
}

// zeroed is the series with their values set to 0: they name a cluster or
// SVM but count no volume.
func zeroed(ser []metrics.Series) []metrics.Series {
	for i := range ser {
		ser[i].Points = [][2]float64{{0, 0}}
	}
	return ser
}

// netappTree builds the cluster list from the counts, with every excluded
// cluster and SVM listed even when Harvest no longer has it (so it can be
// taken off the list).
func netappTree(vols, luns []metrics.Series, ex []config.NetAppExclude) []NetAppCluster {
	type key struct{ c, s string }
	cl := map[string]*NetAppCluster{}
	svm := map[key]*NetAppSVM{}
	get := func(c, sv, dc string) (*NetAppCluster, *NetAppSVM) {
		x := cl[c]
		if x == nil {
			x = &NetAppCluster{Name: c}
			cl[c] = x
		}
		if x.Datacenter == "" {
			x.Datacenter = dc
		}
		if sv == "" {
			return x, nil
		}
		y := svm[key{c, sv}]
		if y == nil {
			y = &NetAppSVM{Name: sv}
			svm[key{c, sv}] = y
		}
		return x, y
	}
	add := func(ser []metrics.Series, lun bool) {
		for _, s := range ser {
			c := s.Labels["cluster"]
			if c == "" {
				continue
			}
			sv := s.Labels["svm"]
			if sv == "" {
				sv = s.Labels["vserver"]
			}
			v, ok := lastPoint(s)
			if !ok {
				continue
			}
			x, y := get(c, sv, s.Labels["datacenter"])
			if lun {
				x.LUNs += int(v)
				if y != nil {
					y.LUNs += int(v)
				}
			} else {
				x.Volumes += int(v)
				if y != nil {
					y.Volumes += int(v)
				}
			}
		}
	}
	add(vols, false)
	add(luns, true)
	for _, e := range ex {
		_, found := cl[e.Cluster]
		x, y := get(e.Cluster, e.SVM, "")
		if y == nil {
			x.Excluded, x.Missing = true, !found
			continue
		}
		y.Excluded = true
		y.Missing = y.Volumes == 0 && y.LUNs == 0
	}
	for k, y := range svm {
		cl[k.c].SVMs = append(cl[k.c].SVMs, *y)
	}
	out := make([]NetAppCluster, 0, len(cl))
	for _, x := range cl {
		if x.SVMs == nil {
			x.SVMs = []NetAppSVM{}
		}
		sort.Slice(x.SVMs, func(i, j int) bool { return x.SVMs[i].Name < x.SVMs[j].Name })
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// setNetAppExclude saves the exclude list (Settings > NetApp).
func setNetAppExclude(ov *config.Overlay, v json.RawMessage, reset bool, before *config.Config) (string, error) {
	if reset {
		if ov.NetAppExclude == nil {
			return "", nil
		}
		ov.NetAppExclude = nil
		return "NetApp exclude list back to config.yaml", nil
	}
	var in []config.NetAppExclude
	d := json.NewDecoder(strings.NewReader(string(v)))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("netapp_exclude: %w", err)
	}
	if in == nil {
		in = []config.NetAppExclude{}
	}
	if len(in) > 5000 {
		return "", errors.New("netapp_exclude: at most 5000 entries")
	}
	// A cluster that is left out whole needs no SVM lines of its own.
	whole := map[string]bool{}
	for _, e := range in {
		if e.SVM == "" {
			whole[e.Cluster] = true
		}
	}
	in = slices.DeleteFunc(in, func(e config.NetAppExclude) bool { return e.SVM != "" && whole[e.Cluster] })
	slices.SortFunc(in, func(a, b config.NetAppExclude) int {
		if c := strings.Compare(a.Cluster, b.Cluster); c != 0 {
			return c
		}
		return strings.Compare(a.SVM, b.SVM)
	})
	if err := config.CheckNetAppExclude(in); err != nil {
		return "", err
	}
	if slices.Equal(in, before.NetAppExclude) {
		return "", nil
	}
	ov.NetAppExclude = &in
	var c, s int
	for _, e := range in {
		if e.SVM == "" {
			c++
		} else {
			s++
		}
	}
	return fmt.Sprintf("NetApp left out: %d cluster%s, %d SVM%s", c, plural(c), s, plural(s)), nil
}

var naExMu sync.Mutex

// naSwapUntil: until then a new snapshot drops every cached answer (after an
// exclude list change, for two topology builds and the API's download).
var naSwapUntil atomic.Int64

const naSwapFor = 20 * time.Minute

// applyNetAppExclude sets the exclude list for every Harvest read and, when
// it changed, drops every cached answer: they hold the old clusters.
func (s *Server) applyNetAppExclude(l []config.NetAppExclude) {
	naExMu.Lock()
	defer naExMu.Unlock()
	if slices.Equal(l, s.naExcl) {
		return
	}
	s.naExcl = append([]config.NetAppExclude{}, l...)
	metrics.SetNetAppExclude(l)
	s.resetAllCaches()
	// The topology drops them at its next build, minutes later: answers
	// cached in between still hold them, so the next snapshots (for
	// naSwapFor) drop every cached answer too.
	naSwapUntil.Store(time.Now().Add(naSwapFor).Unix())
	if s.Snaps != nil {
		s.Snaps.SetOnSwap(func() {
			if time.Now().Unix() < naSwapUntil.Load() {
				s.resetAllCaches()
			}
		})
	}
}

type cacheResetter interface{ reset() }

// resetAllCaches resets every cache field of the Server.
func (s *Server) resetAllCaches() {
	v := reflect.ValueOf(s).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() != reflect.Struct {
			continue
		}
		p := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Interface()
		if r, ok := p.(cacheResetter); ok {
			r.reset()
		}
	}
}

func (s *Server) snapsGet() (*topology.Snapshot, error) {
	if s.Snaps == nil {
		return nil, errors.New("no topology")
	}
	return s.Snaps.Get()
}

// naFound is what the NetApp settings tab reads from Harvest and the topology.
type naFound struct {
	vols, luns, known []metrics.Series
	addrs             []NetAppAddress
	err               string
}

// naFoundCaches: one per server, not kept past it (a key made of the
// server's address could be found again by a later server at that address).
var naFoundCaches weakmap.Map[Server, *cache[*naFound]]

func (s *Server) loadNAFound(parent context.Context) *naFound {
	f := &naFound{}
	ctx, cancel := context.WithTimeout(metrics.WithAllNetApp(parent), 30*time.Second)
	defer cancel()
	now := time.Now()
	// The three reads go at once (one page: under 300 ms at full scale).
	var vols, luns, all []metrics.Series
	var verr, lerr, aerr error
	parallel(
		func() { vols, verr = s.Metrics.QueryRange(ctx, naFoundVols, now, now, time.Minute) },
		func() { luns, lerr = s.Metrics.QueryRange(ctx, naFoundLUNs, now, now, time.Minute) },
		func() { all, aerr = s.Metrics.QueryRange(ctx, naFoundAny, now, now, time.Minute) },
	)
	err := verr
	if err == nil {
		err = lerr
	}
	if err != nil {
		f.err = "Could not read Harvest: " + err.Error()
	}
	// The rest of what names a cluster or SVM: any Harvest object, and
	// the topology (clusters Harvest stopped reporting, kept up to 7 days).
	var known []metrics.Series
	if aerr == nil {
		known = zeroed(all)
	}
	// Clusters a NetApp source leaves out (excluded: not polled) still show.
	f.addrs = s.netappAddresses(ctx, now)
	for _, a := range f.addrs {
		for _, c := range a.Clusters {
			known = append(known, metrics.Series{Labels: map[string]string{"cluster": c.Cluster}, Points: [][2]float64{{0, 0}}})
		}
	}
	if t, terr := s.snapsGet(); terr == nil && t != nil {
		if pairs, perr := t.ONTAPClusterSVMs(ctx); perr == nil {
			for _, p := range pairs {
				known = append(known, metrics.Series{Labels: map[string]string{"cluster": p[0], "svm": p[1]}, Points: [][2]float64{{0, 0}}})
			}
		}
	}
	f.vols, f.luns, f.known = vols, luns, known
	return f
}

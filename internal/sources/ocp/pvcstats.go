package ocp

// PVC fullness: what the filesystem inside each PVC holds, which the array
// never sees ("PVC 97% full, array volume 20%"). Read from the cluster's
// Prometheus or Thanos querier (kubelet_volume_stats_*): two read-only
// instant queries every 15 minutes, written as sanset_pvc_used_bytes and
// sanset_pvc_capacity_bytes{instance, namespace, pvc}.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// PVCStatsEvery is how often the PVC fullness is read.
const PVCStatsEvery = 15 * time.Minute

// PVCQueries are the two queries, max by claim (a claim mounted on several
// nodes is reported by each kubelet). The claim's namespace is in
// exported_namespace when a Prometheus scraped the kubelet without
// honor_labels; cluster is kept to tell a Thanos that answers for several
// clusters (ACM observability, a central Thanos) from the cluster's own.
var PVCQueries = map[string]string{
	"sanset_pvc_used_bytes":     "max by (cluster, namespace, exported_namespace, persistentvolumeclaim) (kubelet_volume_stats_used_bytes)",
	"sanset_pvc_capacity_bytes": "max by (cluster, namespace, exported_namespace, persistentvolumeclaim) (kubelet_volume_stats_capacity_bytes)",
}

// PVCQuery is the query for name, narrowed by the source's thanos_selector
// (label matchers such as cluster="ocp-prod-01") when one is set.
func PVCQuery(name, selector string) string {
	q := PVCQueries[name]
	if selector = strings.Trim(strings.TrimSpace(selector), "{}"); selector != "" {
		q = strings.Replace(q, "_bytes)", "_bytes{"+selector+"})", 1)
	}
	return q
}

// newThanos is the client of the cluster's Thanos querier, or nil when none is set.
func newThanos(src config.Source, transport http.RoundTripper) (*httpx.Client, error) {
	if src.OCP.ThanosURL == "" {
		return nil, nil
	}
	// The querier's route is served by the ingress router, whose certificate
	// is signed by the ingress CA, not by the API server's: its own CA file
	// when set, else the source's (a bundle holding both works for both).
	return httpx.New(httpx.Options{
		BaseURL: src.OCP.ThanosURL,
		// A Thanos query over 12k PVCs can take long to start answering:
		// wait up to the cycle deadline, never re-ask a timed-out query.
		ResponseHeaderTimeout: src.Deadline(),
		NoTimeoutRetry:        true,
		CAFile:                cmp.Or(src.OCP.ThanosCAFile, src.CAFile),
		TLSServerName:         "",
		InsecureSkipVerify:    src.InsecureSkipVerify,
		Budget:                sched.NewBudget(1, 1),
		Source:                src.Type, Instance: src.Name,
		Retries: src.Budget.RetryCount(),
		Auth: func(r *http.Request) {
			tok, _ := src.ThanosToken()
			r.Header.Set("Authorization", "Bearer "+tok)
		},
		Transport: transport,
	})
}

// promVector is a Prometheus instant query answer.
type promVector struct {
	Status string `json:"status"`
	// Error, ErrorType: a failed query answered with 200 (some proxies).
	Error     string `json:"error"`
	ErrorType string `json:"errorType"`
	// Warnings: Thanos answered with what it had while a store (a
	// Prometheus replica, a sidecar) did not answer: some claims are missing.
	Warnings []string `json:"warnings"`
	Data     struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// ParseVector turns an instant query answer into samples named name,
// stamped with Prometheus' own evaluation time (no-gap rule 2). An answer
// whose series carry more than one cluster label value is refused: the
// claims of other clusters would be stored as this cluster's (a Thanos
// shared by several clusters needs openshift.thanos_selector).
func ParseVector(v *promVector, name, cluster string) ([]metrics.Sample, error) {
	out, _, err := parseVector(v, name, cluster)
	return out, err
}

// pickCluster chooses, among the cluster label values a shared (ACM central)
// Thanos answered with, the one that is this source's cluster: the same name
// ignoring case, else the only value that contains the source name or is
// contained in it (min 3 letters). "" when none or several fit.
func pickCluster(names []string, cluster string) string {
	for _, n := range names {
		if strings.EqualFold(n, cluster) {
			return n
		}
	}
	lc, hit := strings.ToLower(cluster), ""
	for _, n := range names {
		ln := strings.ToLower(n)
		if len(ln) >= 3 && len(lc) >= 3 && (strings.Contains(ln, lc) || strings.Contains(lc, ln)) {
			if hit != "" {
				return ""
			}
			hit = n
		}
	}
	return hit
}

// parseVector is ParseVector that also says which cluster label it kept when
// the answer held several (a central Thanos: found by the "cluster" label).
func parseVector(v *promVector, name, cluster string) ([]metrics.Sample, string, error) {
	if v.Status != "success" {
		if v.Error != "" {
			return nil, "", fmt.Errorf("thanos: %s: %s", cmp.Or(v.ErrorType, v.Status), v.Error)
		}
		return nil, "", fmt.Errorf("thanos: status %q", v.Status)
	}
	type key struct{ ns, pvc string }
	type val struct {
		v  float64
		at time.Time
	}
	got := map[key]val{}
	var order []key
	clusters := map[string]bool{}
	for _, r := range v.Data.Result {
		if c := r.Metric["cluster"]; c != "" {
			clusters[c] = true
		}
	}
	picked := ""
	if len(clusters) > 1 {
		picked = pickCluster(slices.Sorted(maps.Keys(clusters)), cluster)
	}
	for _, r := range v.Data.Result {
		if picked != "" && r.Metric["cluster"] != picked {
			continue
		}
		ns, pvc := cmp.Or(r.Metric["exported_namespace"], r.Metric["namespace"]), r.Metric["persistentvolumeclaim"]
		if ns == "" || pvc == "" {
			continue
		}
		ts, _ := r.Value[0].(float64)
		s, _ := r.Value[1].(string)
		x, err := strconv.ParseFloat(s, 64)
		// "NaN" and "+Inf" parse but are no size (a kubelet that lost
		// the volume's stats): left out, the last value is re-emitted.
		if err != nil || ts == 0 || math.IsNaN(x) || math.IsInf(x, 0) {
			continue
		}
		k := key{ns, pvc}
		old, ok := got[k]
		if !ok {
			order = append(order, k)
		}
		if !ok || x > old.v {
			got[k] = val{x, time.Unix(0, int64(ts*1e9)).UTC()}
		}
	}
	if len(clusters) > 1 && picked == "" {
		names := slices.Sorted(maps.Keys(clusters))
		eg := names[0]
		for _, n := range names {
			if strings.EqualFold(n, cluster) {
				eg = n
			}
		}
		return nil, "", fmt.Errorf("%w: %d clusters (%s): set openshift.thanos_selector, e.g. cluster=%q", ErrThanosShared, len(names), strings.Join(names[:min(len(names), 5)], ", "), eg)
	}
	out := make([]metrics.Sample, 0, len(order))
	for _, k := range order {
		g := got[k]
		out = append(out, metrics.NewSample(name, g.v, g.at, metrics.L("instance", cluster), metrics.L("namespace", k.ns), metrics.L("pvc", k.pvc)))
	}
	return out, picked, nil
}

// ErrThanosShared: the Thanos querier answered for more than one cluster.
var ErrThanosShared = errors.New("thanos answers for more than one cluster; PVC fullness not stored")

// ReadPVCStats runs the two queries. warn is Thanos' own warning when it
// answered with part of its stores (partial response): the values that came
// are kept, and the rest keep their last value until it ages out.
func ReadPVCStats(ctx context.Context, h *httpx.Client, cluster, selector string) (out []metrics.Sample, warn string, err error) {
	for _, name := range []string{"sanset_pvc_used_bytes", "sanset_pvc_capacity_bytes"} {
		var v promVector
		if err := h.GetJSON(ctx, "/api/v1/query?"+url.Values{"query": {PVCQuery(name, selector)}}.Encode(), &v); err != nil {
			return nil, "", fmt.Errorf("thanos %s: %w", name, err)
		}
		ss, picked, err := parseVector(&v, name, cluster)
		if err != nil {
			return nil, "", err
		}
		if picked != "" && warn == "" {
			warn = "Thanos is shared by several clusters: using the series with cluster=" + picked + " (set thanos_selector to ask for them only)"
		}
		if len(v.Warnings) > 0 && warn == "" {
			warn = "Thanos answered partly: " + v.Warnings[0]
		}
		out = append(out, ss...)
	}
	return out, warn, nil
}

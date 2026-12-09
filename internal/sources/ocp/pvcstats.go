package ocp

// PVC fullness: what the filesystem inside each PVC holds, which the array
// never sees ("PVC 97% full, array volume 20%"). Read from the cluster's
// Prometheus or Thanos querier (kubelet_volume_stats_*): two read-only
// instant queries every 15 minutes, written as sanset_pvc_used_bytes and
// sanset_pvc_capacity_bytes{instance, namespace, pvc}.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// PVCStatsEvery is how often the PVC fullness is read.
const PVCStatsEvery = 15 * time.Minute

// PVCQueries are the two queries, max by claim (a claim mounted on several
// nodes is reported by each kubelet).
var PVCQueries = map[string]string{
	"sanset_pvc_used_bytes":     "max by (namespace, persistentvolumeclaim) (kubelet_volume_stats_used_bytes)",
	"sanset_pvc_capacity_bytes": "max by (namespace, persistentvolumeclaim) (kubelet_volume_stats_capacity_bytes)",
}

// newThanos is the client of the cluster's Thanos querier, or nil when none is set.
func newThanos(src config.Source, transport http.RoundTripper) (*httpx.Client, error) {
	if src.OCP.ThanosURL == "" {
		return nil, nil
	}
	return httpx.New(httpx.Options{
		BaseURL:            src.OCP.ThanosURL,
		CAFile:             src.CAFile,
		TLSServerName:      "",
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(1, 1),
		Source:             src.Type, Instance: src.Name,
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
	Data   struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// ParseVector turns an instant query answer into samples named name,
// stamped with Prometheus' own evaluation time (no-gap rule 2).
func ParseVector(v *promVector, name, cluster string) ([]metrics.Sample, error) {
	if v.Status != "success" {
		return nil, fmt.Errorf("thanos: status %q", v.Status)
	}
	var out []metrics.Sample
	for _, r := range v.Data.Result {
		ns, pvc := r.Metric["namespace"], r.Metric["persistentvolumeclaim"]
		if ns == "" || pvc == "" {
			continue
		}
		ts, _ := r.Value[0].(float64)
		s, _ := r.Value[1].(string)
		val, err := strconv.ParseFloat(s, 64)
		// "NaN" and "+Inf" parse but are no size (a kubelet that lost
		// the volume's stats): left out, the last value is re-emitted.
		if err != nil || ts == 0 || math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		at := time.Unix(0, int64(ts*1e9)).UTC()
		out = append(out, metrics.NewSample(name, val, at, metrics.L("instance", cluster), metrics.L("namespace", ns), metrics.L("pvc", pvc)))
	}
	return out, nil
}

// ReadPVCStats runs the two queries.
func ReadPVCStats(ctx context.Context, h *httpx.Client, cluster string) ([]metrics.Sample, error) {
	var out []metrics.Sample
	for _, name := range []string{"sanset_pvc_used_bytes", "sanset_pvc_capacity_bytes"} {
		var v promVector
		if err := h.GetJSON(ctx, "/api/v1/query?"+url.Values{"query": {PVCQueries[name]}}.Encode(), &v); err != nil {
			return nil, fmt.Errorf("thanos %s: %w", name, err)
		}
		ss, err := ParseVector(&v, name, cluster)
		if err != nil {
			return nil, err
		}
		out = append(out, ss...)
	}
	return out, nil
}

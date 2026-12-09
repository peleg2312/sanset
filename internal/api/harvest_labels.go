package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Harvest's database or exporter answered and has NetApp series, but not
// under the names and labels SANset keys LUNs by. Every NetApp page reads
// lun_* by (cluster, svm, volume, lun); the Settings test said "found
// lun_labels for N LUNs" and the pages then stayed empty.
//
// Harvest's own templates rename ONTAP's vserver to svm (^vserver => svm,
// netapp.github.io/harvest configure-templates) in every version; a site
// template without the rename exports vserver. global_prefix on the
// Prometheus exporter (netapp.github.io/harvest prometheus-exporter) puts a
// prefix before every name (netapp_lun_labels).

// harvestLabelCounts are how many lun_labels series carry each label.
type harvestLabelCounts struct {
	Total, SVM, Vserver, Cluster, LUNOrPath int
}

// harvestLabelWarning is the line for a Harvest whose lun_labels SANset
// cannot key, or "".
func harvestLabelWarning(c harvestLabelCounts) string {
	if c.Total == 0 {
		return ""
	}
	var why []string
	if c.Cluster == 0 {
		why = append(why, "no 'cluster' label (Harvest adds it from the poller; a relabel rule in the scraper may drop or rename it)")
	}
	switch {
	case c.SVM == 0 && c.Vserver > 0:
		why = append(why, "no 'svm' label: this Harvest template exports 'vserver' (Harvest's own templates rename it with '^vserver => svm'). SANset's inventory reads vserver, but latency, IOPS and neighbour pages select svm and stay empty: add the rename to the template")
	case c.SVM == 0:
		why = append(why, "no 'svm' label: SANset cannot tell which SVM a LUN is in")
	case c.SVM < c.Total:
		why = append(why, fmt.Sprintf("%d of %d LUNs have no 'svm' label", c.Total-c.SVM, c.Total))
	}
	if c.LUNOrPath == 0 {
		why = append(why, "neither a 'lun' nor a 'path' label: SANset cannot name the LUNs")
	}
	if len(why) == 0 {
		return ""
	}
	return fmt.Sprintf("Harvest metrics found (%d LUNs), but %s.", c.Total, strings.Join(why, "; "))
}

// harvestPrefixDetail names a global_prefix when lun_labels is missing but
// <prefix>lun_labels is there. names: metric name -> series.
func harvestPrefixDetail(names map[string]int) string {
	var pre []string
	for n := range names {
		if p, ok := strings.CutSuffix(n, "lun_labels"); ok && p != "" {
			pre = append(pre, p)
		}
	}
	if len(pre) == 0 {
		return ""
	}
	sort.Strings(pre)
	return "Harvest metrics found under a prefix (" + strings.Join(pre, " ") + "lun_labels): Harvest's Prometheus exporter has global_prefix set. SANset reads Harvest's own names (lun_labels): remove global_prefix, or point SANset at a database without it."
}

// promVector runs an instant query and returns each result's labels and
// value. Read only (GET).
func promVector(ctx context.Context, hc *http.Client, auth func(*http.Request), base, expr string) ([]map[string]string, []float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?query="+url.QueryEscape(expr), nil)
	if err != nil {
		return nil, nil, err
	}
	auth(req)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil || body.Status != "success" {
		return nil, nil, fmt.Errorf("not a Prometheus query answer")
	}
	var ls []map[string]string
	var vs []float64
	for _, r := range body.Data.Result {
		s, _ := r.Value[1].(string)
		f, _ := strconv.ParseFloat(s, 64)
		ls, vs = append(ls, r.Metric), append(vs, f)
	}
	return ls, vs, nil
}

// harvestDBLabels counts lun_labels series per label in Harvest's database:
// one count query per label, each over the last 2 hours.
func harvestDBLabels(ctx context.Context, hc *http.Client, auth func(*http.Request), base string, total int) (harvestLabelCounts, error) {
	c := harvestLabelCounts{Total: total}
	for _, q := range []struct {
		sel string
		n   *int
	}{
		// Plain PromQL: Harvest's database may be Prometheus, not VictoriaMetrics.
		{`count(last_over_time(lun_labels{svm!=""}[2h]))`, &c.SVM},
		{`count(last_over_time(lun_labels{vserver!=""}[2h]))`, &c.Vserver},
		{`count(last_over_time(lun_labels{cluster!=""}[2h]))`, &c.Cluster},
		{`count(last_over_time(lun_labels{lun!=""}[2h]) or last_over_time(lun_labels{path!=""}[2h]))`, &c.LUNOrPath},
	} {
		_, v, err := promVector(ctx, hc, auth, base, q.sel)
		if err != nil {
			return c, err
		}
		if len(v) > 0 {
			*q.n = int(v[0])
		}
	}
	return c, nil
}

// harvestDBPrefix looks for <prefix>lun_labels when lun_labels is missing.
func harvestDBPrefix(ctx context.Context, hc *http.Client, auth func(*http.Request), base string) string {
	ls, vs, err := promVector(ctx, hc, auth, base, `count by (__name__) (last_over_time({__name__=~".+_lun_labels"}[2h]))`)
	if err != nil {
		return ""
	}
	names := map[string]int{}
	for i, l := range ls {
		names[l["__name__"]] = int(vs[i])
	}
	return harvestPrefixDetail(names)
}

// exporterLabelCounts counts lun_labels samples per label in one scrape.
func exporterLabelCounts(labels []map[string]string) harvestLabelCounts {
	var c harvestLabelCounts
	for _, l := range labels {
		c.Total++
		if l["svm"] != "" {
			c.SVM++
		}
		if l["vserver"] != "" {
			c.Vserver++
		}
		if l["cluster"] != "" {
			c.Cluster++
		}
		if l["lun"] != "" || l["path"] != "" {
			c.LUNOrPath++
		}
	}
	return c
}

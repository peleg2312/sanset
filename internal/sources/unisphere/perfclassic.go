package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
)

// Classic performance API (Unisphere 9.2, 10.0: no enhanced
// /systems/{id}/performance-categories). PyU4V 9.2.1.6 and 10.5 performance.py:
//
//	POST /univmax/restapi/performance/{Category}/keys     {"symmetrixId", "directorId"?}
//	     -> {"storageGroupInfo": [{"storageGroupId", "firstAvailableDate", "lastAvailableDate"}]}
//	        feDirectorInfo [{directorId}], fePortInfo [{portId}] (one director), srpInfo [{srpId}]
//	GET  /univmax/restapi/performance/Array/keys          -> {"arrayInfo": [{"symmetrixId"}]}
//	POST /univmax/restapi/performance/{Category}/metrics
//	     {"symmetrixId", "storageGroupId"|"directorId"+"portId"|"directorId"|"srpId", "dataFormat": "Average",
//	      "startDate": ms, "endDate": ms, "metrics": [...]}
//	     -> {"resultList": {"result": [{"timestamp": ms, "<Metric>": v}]}, "id", "count", "maxPageSize"} (iterator)
//
// One POST per instance: bounded by MaxClassicPerfCalls per read; the
// instances not reached are said plainly and rotate in next cycle.

// MaxClassicPerfCalls bounds the per-instance metric POSTs of one category read.
const MaxClassicPerfCalls = 250

type classicCat struct {
	keysPath, infoKey, idKey string
	own                      bool // GET keys, one instance: the array
}

var classicCats = map[string]classicCat{
	"StorageGroup": {keysPath: "StorageGroup", infoKey: "storageGroupInfo", idKey: "storageGroupId"},
	"FEDirector":   {keysPath: "FEDirector", infoKey: "feDirectorInfo", idKey: "directorId"},
	"FEPort":       {keysPath: "FEPort", infoKey: "fePortInfo", idKey: "portId"},
	"SRP":          {keysPath: "SRP", infoKey: "srpInfo", idKey: "srpId"},
	"Array":        {keysPath: "Array", infoKey: "arrayInfo", idKey: "symmetrixId", own: true},
}

func classicPerfPaths() []string {
	var out []string
	for k := range classicCats {
		out = append(out, "/univmax/restapi/performance/"+k+"/keys", "/univmax/restapi/performance/"+k+"/metrics")
	}
	return out
}

var errNoClassicPerf = errors.New("no classic performance reading for this category")

// classicMetricNames are the metric names asked per category.
func classicMetricNames(category string, kpi bool) []string {
	if category == "Array" {
		return []string{"PercentCacheWP", "WPCount"}
	}
	var out []string
	for _, n := range CategoryKeep[category] {
		if kpi && n == "AllocatedCapacity" { // the one non-KPI name
			continue
		}
		if deepOnly(category, n) { // diagnosis fields: enhanced API only
			continue
		}
		out = append(out, n)
	}
	return out
}

// classicInstances lists the instances of a category (keys call).
func (c *Client) classicInstances(ctx context.Context, array, category string) ([]string, error) {
	cc := classicCats[category]
	base := "/univmax/restapi/performance/" + cc.keysPath + "/keys"
	read := func(body map[string]any) ([]map[string]any, error) {
		var out map[string]json.RawMessage
		var err error
		if cc.own {
			err = c.http.GetJSON(ctx, base, &out)
		} else {
			err = c.http.PostJSON(ctx, base, body, &out)
		}
		if err != nil {
			return nil, err
		}
		var items []map[string]any
		json.Unmarshal(out[cc.infoKey], &items)
		return items, nil
	}
	if category == "FEPort" {
		dirs, err := c.classicInstances(ctx, array, "FEDirector")
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, d := range dirs {
			items, err := read(map[string]any{"symmetrixId": array, "directorId": d})
			if err != nil {
				return ids, err
			}
			for _, it := range items {
				if p := strOf(it["portId"]); p != "" {
					ids = append(ids, d+":"+p)
				}
			}
		}
		return ids, nil
	}
	items, err := read(map[string]any{"symmetrixId": array})
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, it := range items {
		if cc.own {
			ids = append(ids, array)
		} else if s := strOf(it[cc.idKey]); s != "" {
			ids = append(ids, s)
		}
	}
	return ids, nil
}

// idFilter returns the ids of an "id in (a;b)" filter.
func idFilter(filters []string) []string {
	for _, f := range filters {
		if v, ok := strings.CutPrefix(f, "id in ("); ok {
			return strings.Split(strings.TrimSuffix(v, ")"), ";")
		}
	}
	return nil
}

// categoryClassic is categoryAsk for a Unisphere without the enhanced
// performance API.
func (c *Client) categoryClassic(ctx context.Context, array, category string, filters []string, keep func(string) bool, kpi bool) (CategoryMetrics, error) {
	m := CategoryMetrics{keep: keep}
	if _, ok := classicCats[category]; !ok {
		return m, errNoClassicPerf
	}
	ids := idFilter(filters)
	if len(ids) == 0 {
		var err error
		if ids, err = c.classicInstances(ctx, array, category); err != nil {
			return m, err
		}
	}
	// Rotate so every instance is reached over cycles when there are more than the cap.
	if len(ids) > MaxClassicPerfCalls {
		c.perfCur.Lock()
		if c.perfPos == nil {
			c.perfPos = map[string]int{}
		}
		k := array + "/" + category
		off := c.perfPos[k] % len(ids)
		c.perfPos[k] = off + MaxClassicPerfCalls
		c.perfCur.Unlock()
		ids = append(slices.Clone(ids[off:]), ids[:off]...)
		sources.Problem(config.TypeUnisphere, c.src.Name, "perf_classic_partial",
			fmt.Sprintf("array %s %s: this Unisphere has no enhanced performance API; the classic one is read one %s at a time, %d of %d this cycle (the rest next cycles)", array, category, strings.ToLower(category), MaxClassicPerfCalls, len(ids)))
		ids = ids[:MaxClassicPerfCalls]
	}
	to := time.Now()
	from := to.Add(-15 * time.Minute)
	if h := windowHours(filters); h > 0 {
		from = to.Add(-time.Duration(h) * time.Hour)
	}
	names := classicMetricNames(category, kpi || c.kpiOnly.Load())
	for _, id := range ids {
		body := map[string]any{"symmetrixId": array, "dataFormat": "Average", "metrics": names,
			"startDate": from.UnixMilli(), "endDate": to.UnixMilli()}
		switch category {
		case "StorageGroup":
			body["storageGroupId"] = id
		case "FEDirector":
			body["directorId"] = id
		case "FEPort":
			d, p, _ := strings.Cut(id, ":")
			body["directorId"], body["portId"] = d, p
		case "SRP":
			body["srpId"] = id
		}
		rows, err := c.classicMetrics(ctx, category, body)
		if _, bad := isBadRequest(err); bad && !kpi && !c.kpiOnly.Load() && category != "Array" {
			body["metrics"] = classicMetricNames(category, true) // AllocatedCapacity is not a KPI
			if rows, err = c.classicMetrics(ctx, category, body); err == nil {
				c.kpiOnly.Store(true)
			}
		}
		if err != nil {
			if isMissingPath(err) || len(m.MetricInstances) == 0 && id == ids[0] {
				return m, err
			}
			slog.Warn("unisphere classic performance", "source", c.src.Name, "array", array, "category", category, "id", id, "err", err)
			continue
		}
		inst := metricInstance{ID: id}
		for _, r := range rows {
			row := map[string]json.RawMessage{}
			for k, v := range r {
				b, _ := json.Marshal(v)
				row[k] = b
			}
			inst.Metrics = append(inst.Metrics, row)
		}
		if len(inst.Metrics) > 0 {
			m.MetricInstances = append(m.MetricInstances, inst)
		}
	}
	m.ID = category
	return m, nil
}

// classicMetrics POSTs one metrics query and reads every page of the iterator.
func (c *Client) classicMetrics(ctx context.Context, category string, body map[string]any) ([]map[string]any, error) {
	var first iterPage
	if err := c.http.PostJSON(ctx, "/univmax/restapi/performance/"+category+"/metrics", body, &first); err != nil {
		return nil, err
	}
	res := first.ResultList.Result
	for page := 0; first.ID != "" && first.Count > len(res) && page < maxIteratorPages; page++ {
		size := max(first.MaxPageSize, 1)
		from, to := len(res)+1, min(len(res)+size, first.Count)
		var next struct {
			Result []map[string]any `json:"result"`
		}
		p := "/univmax/restapi/common/Iterator/" + url.PathEscape(first.ID) + "/page?from=" + strconv.Itoa(from) + "&to=" + strconv.Itoa(to)
		if err := c.http.GetJSON(ctx, p, &next); err != nil {
			return nil, err
		}
		if len(next.Result) == 0 {
			break
		}
		res = append(res, next.Result...)
	}
	return res, nil
}

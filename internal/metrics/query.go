package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// VMClient queries VictoriaMetrics through vmauth (Prometheus query API).
// The API uses it for latency charts, the gap checker for sample counts.
type VMClient struct {
	URL    string // e.g. http://vmauth:8427
	Client *http.Client
}

// defaultClient is shared by every VMClient without its own Client, so the
// process keeps one pool of keep-alive connections to vmauth. A client per
// query left a Transport (and its idle connections and file descriptors)
// behind on every call.
var defaultClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		Proxy:               nil, // dark site: never through a proxy
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	},
}

// Series is one time series: its labels and [unix seconds, value] points.
type Series struct {
	Labels map[string]string
	Points [][2]float64
}

// QueryRange runs a PromQL range query.
func (c *VMClient) QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	v := url.Values{
		"query": {q},
		"start": {strconv.FormatInt(start.Unix(), 10)},
		"end":   {strconv.FormatInt(end.Unix(), 10)},
		"step":  {strconv.Itoa(int(step.Seconds())) + "s"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/api/v1/query_range?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	hc := c.Client
	if hc == nil {
		hc = defaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values points            `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("metrics: HTTP %d: %w", resp.StatusCode, err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("metrics: %s", body.Error)
	}
	out := make([]Series, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		if r.Values == nil {
			r.Values = points{}
		}
		out = append(out, Series{Labels: r.Metric, Points: r.Values})
	}
	return out, nil
}

// points are the [unix seconds, "value"] pairs of one query_range series.
// They decode straight into floats, by hand, one call per series: decoding
// into [][2]any allocated an interface and a string per point, and the
// estate-wide queries return hundreds of thousands of points. Points whose
// value does not parse are skipped.
type points [][2]float64

func (ps *points) UnmarshalJSON(b []byte) error {
	bad := func() error { return fmt.Errorf("metrics: values are not [time, \"value\"] pairs: %.60s", b) }
	b = bytes.TrimSpace(b)
	if string(b) == "null" {
		*ps = nil
		return nil
	}
	if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
		return bad()
	}
	out := make(points, 0, bytes.Count(b, []byte("]"))-1)
	rest := bytes.TrimSpace(b[1 : len(b)-1])
	for len(rest) > 0 {
		if rest[0] != '[' {
			return bad()
		}
		end := bytes.IndexByte(rest, ']')
		if end < 0 {
			return bad()
		}
		ts, val, ok := bytes.Cut(rest[1:end], []byte(","))
		if !ok {
			return bad()
		}
		rest = bytes.TrimSpace(rest[end+1:])
		if len(rest) > 0 {
			if rest[0] != ',' {
				return bad()
			}
			rest = bytes.TrimSpace(rest[1:])
		}
		t, _ := strconv.ParseFloat(string(bytes.TrimSpace(ts)), 64)
		val = bytes.TrimSpace(val)
		if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
			continue // values are strings in the Prometheus API
		}
		v, err := strconv.ParseFloat(string(val[1:len(val)-1]), 64)
		if err != nil {
			continue
		}
		out = append(out, [2]float64{t, v})
	}
	*ps = out
	return nil
}

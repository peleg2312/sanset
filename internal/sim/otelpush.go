package sim

// PowerMax 10.5 telemetry (docs/powermax-telemetry.md): an array on a 10.5
// Unisphere server (Estate.UniVersion) pushes its performance numbers to the
// collector's OTLP/HTTP receiver. Each push is built from the same
// per-category answers the REST poller reads, so both paths carry the same
// numbers (TestTelemetryEqualsPoll relies on it). The names are a guess at
// Dell's (none published): powermax.<category>.<field>, response times in
// seconds, the array in the resource attribute powermax.array.id (without
// its leading zeros, as some senders write it).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/peleg2312/sanset/internal/otlp"
)

// TelemetryCategories are the categories a sim array streams.
var TelemetryCategories = []string{"StorageGroup", "FEPort", "FEDirector", "SRP", "Array", "BEDirector", "DiskGroup", "RDFDirector", "RDFS", "RDFA"}

// TelemetryArrays lists the arrays (estate index) that stream: those of the
// 10.5 Unisphere servers.
func (e *Estate) TelemetryArrays() []int {
	var out []int
	for a := range e.ArrayIDs {
		if e.Uni105(a % e.Scale.Unispheres) {
			out = append(out, a)
		}
	}
	return out
}

// OTLPArray is array a's push: every category's newest interval (hours 0)
// or the last hours, as OTLP gauges.
func (e *Estate) OTLPArray(ctx context.Context, a, hours int) ([]otlp.Resource, error) {
	id := e.ArrayIDs[a]
	h := e.Unisphere(a % e.Scale.Unispheres)
	res := otlp.Resource{Attrs: map[string]string{"powermax.array.id": strings.TrimLeft(id, "0"), "service.name": "powermaxos",
		"service.version": "10.5.0.0"}, Scope: "powermaxos.performance"}
	byName := map[string]*otlp.Metric{}
	var order []string
	for _, cat := range TelemetryCategories {
		u := "/univmax/rest/v1/systems/" + id + "/performance-categories/" + cat + "?metric_type=All"
		if hours > 0 {
			u += "&filter=" + urlEscape("time_range eq "+strconv.Itoa(hours))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil).WithContext(ctx))
		if rec.Code != http.StatusOK {
			continue // a category this array does not answer: not streamed either
		}
		var ans struct {
			MetricInstances []struct {
				ID      string           `json:"id"`
				Metrics []map[string]any `json:"metrics"`
			} `json:"metric_instances"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
			return nil, fmt.Errorf("%s %s: %w", id, cat, err)
		}
		for _, inst := range ans.MetricInstances {
			attrs := telAttrs(cat, inst.ID)
			for _, row := range inst.Metrics {
				var ts int64
				for k, v := range row {
					if strings.EqualFold(k, "timestamp") {
						f, _ := v.(float64)
						ts = int64(f) * int64(time.Millisecond)
					}
				}
				if ts == 0 {
					continue
				}
				for k, v := range row {
					f, ok := v.(float64)
					if !ok || strings.EqualFold(k, "timestamp") {
						continue
					}
					name, unit := "powermax."+telSnake(cat)+"."+telSnake(k), ""
					if strings.Contains(strings.ToLower(k), "responsetime") {
						f, unit = f/1000, "s"
					}
					m := byName[name]
					if m == nil {
						m = &otlp.Metric{Name: name, Unit: unit, Kind: otlp.Gauge}
						byName[name] = m
						order = append(order, name)
					}
					m.Points = append(m.Points, otlp.DataPoint{Attrs: attrs, Time: ts, Value: f})
				}
			}
		}
	}
	for _, n := range order {
		res.Metrics = append(res.Metrics, *byName[n])
	}
	return []otlp.Resource{res}, nil
}

// telAttrs names the component the way an OpenTelemetry sender would.
func telAttrs(cat, id string) map[string]string {
	switch cat {
	case "StorageGroup":
		return map[string]string{"storage_group.id": id}
	case "FEPort":
		if d, p, ok := strings.Cut(id, ":"); ok {
			return map[string]string{"director.id": d, "port.id": p}
		}
		return map[string]string{"port.id": id}
	case "FEDirector":
		return map[string]string{"director.id": id}
	case "SRP":
		return map[string]string{"srp.id": id}
	case "Array":
		return nil
	case "BEDirector", "RDFDirector":
		return map[string]string{"director.id": id}
	case "DiskGroup":
		return map[string]string{"disk_group.id": id}
	case "RDFS", "RDFA":
		return map[string]string{"rdf_group.id": id}
	}
	return map[string]string{"id": id}
}

// telSnake: "StorageGroup" -> "storage_group", "FEPort" -> "fe_port", "HostIOs" -> "host_ios".
func telSnake(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i, r := range rs {
		if unicode.IsUpper(r) {
			if i > 0 && (unicode.IsLower(rs[i-1]) || i+1 < len(rs) && unicode.IsUpper(rs[i-1]) && unicode.IsLower(rs[i+1]) && !(rs[i+1] == 's' && i+2 == len(rs))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// PushOTLP pushes every streaming array's newest numbers to url every
// interval until ctx ends (sansim -otlp-push). asJSON sends OTLP JSON
// instead of protobuf. stop, when set, says which arrays are silent now
// (a stream outage, for the fallback demo).
func (e *Estate) PushOTLP(ctx context.Context, url, token string, every time.Duration, asJSON bool, stop func(a int) bool) {
	arrays := e.TelemetryArrays()
	if len(arrays) == 0 {
		log.Printf("otlp push: no array streams (needs -unisphere-version some or 10.5)")
		return
	}
	log.Printf("otlp push: %d arrays to %s every %s", len(arrays), url, every)
	cl := &http.Client{Timeout: 30 * time.Second}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		for _, a := range arrays {
			if stop != nil && stop(a) {
				continue
			}
			if err := e.pushOne(ctx, cl, url, token, a, asJSON); err != nil && ctx.Err() == nil {
				log.Printf("otlp push %s: %v", e.ArrayIDs[a], err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (e *Estate) pushOne(ctx context.Context, cl *http.Client, url, token string, a int, asJSON bool) error {
	rs, err := e.OTLPArray(ctx, a, 0)
	if err != nil {
		return err
	}
	body, ct := otlp.EncodeProto(rs), "application/x-protobuf"
	if asJSON {
		body, ct = otlp.EncodeJSON(rs), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ct)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

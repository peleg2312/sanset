package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// History the API's baselines read: 28-day medians, 7-day and 24-hour peaks.
// The simulator only makes "now", so a fresh run has a few hours at most and
// the long-range queries look cheaper than on site. backfill copies each
// series that exists now back in time at 5-minute steps, at a normal level
// (the median of that metric over all series, +-30%), so today's bad day
// stands out against four normal weeks.
var backfillSets = []struct {
	days  int
	names []string
}{
	{28, []string{
		"sanset_vm_write_latency_ms", "sanset_vm_read_latency_ms", "sanset_vm_write_iops", "sanset_vm_read_iops",
		"sanset_powermax_storage_group_write_response_time", "sanset_powermax_storage_group_read_response_time",
		"sanset_powermax_storage_group_host_ios", "sanset_powermax_srp_response_time",
		"sanset_powerflex_volume_write_latency_ms", "sanset_powerflex_volume_read_latency_ms",
		"sanset_powerflex_volume_write_iops", "sanset_powerflex_volume_read_iops", "sanset_powerflex_pool_write_iops",
		"lun_avg_write_latency", "lun_avg_read_latency", "lun_total_ops",
	}},
	{2, []string{
		"sanset_powermax_fe_port_percent_busy", "sanset_powermax_fe_director_percent_busy",
		"sanset_powerflex_sds_disk_write_latency_ms", "sanset_mds_port_utilization_ratio",
	}},
}

func runBackfill(args []string) {
	fs := flag.NewFlagSet("backfill", flag.ExitOnError)
	vm := fs.String("vm", "http://127.0.0.1:8428", "VictoriaMetrics URL")
	scale := fs.Float64("days-scale", 1, "multiply the history length (0.25 = a quarter)")
	par := fs.Int("parallel", 4, "concurrent imports")
	plants := fs.String("plants", "", "fingerprint-plants.json from sansim's -dir: also write the planted storage groups' 5 weeks (docs/fingerprints.md)")
	fs.Parse(args)
	c := &http.Client{Timeout: 10 * time.Minute, Transport: &http.Transport{Proxy: nil}}
	var total atomic.Int64
	t0 := time.Now()
	for _, set := range backfillSets {
		for _, name := range set.names {
			days := time.Duration(float64(set.days)*(*scale)*24) * time.Hour
			n := backfillOne(c, *vm, name, days, *par)
			total.Add(n)
			log.Printf("backfill %s: %d samples over %v (%v so far)", name, n, days, time.Since(t0).Round(time.Second))
		}
	}
	if *plants != "" {
		n, err := backfillFPPlants(c, *vm, *plants)
		if err != nil {
			log.Printf("backfill fingerprint plants: %v", err)
		}
		total.Add(n)
	}
	log.Printf("backfill done: %d samples in %v", total.Load(), time.Since(t0).Round(time.Second))
}

type exported struct {
	Metric     map[string]string `json:"metric"`
	Values     []float64         `json:"values"`
	Timestamps []int64           `json:"timestamps"`
}

func backfillOne(c *http.Client, vm, name string, days time.Duration, par int) int64 {
	q := url.Values{"match[]": {name}, "start": {fmt.Sprint(time.Now().Add(-3 * time.Hour).Unix())}}
	resp, err := c.Get(vm + "/api/v1/export?" + q.Encode())
	if err != nil {
		log.Printf("export %s: %v", name, err)
		return 0
	}
	defer resp.Body.Close()
	var series []exported
	dec := json.NewDecoder(bufio.NewReaderSize(resp.Body, 1<<20))
	for {
		var s exported
		if err := dec.Decode(&s); err != nil {
			break
		}
		if len(s.Timestamps) > 0 {
			series = append(series, exported{Metric: s.Metric, Values: s.Values[len(s.Values)-1:], Timestamps: s.Timestamps[:1]})
		}
	}
	if len(series) == 0 {
		return 0
	}
	vals := make([]float64, len(series))
	for i, s := range series {
		vals[i] = s.Values[0]
	}
	sort.Float64s(vals)
	// Normal level: the median, or for latency the 20th percentile (on a bad
	// day a large minority of series is slow, which would pull the median up).
	norm := vals[len(vals)/2]
	if strings.Contains(name, "latency") || strings.Contains(name, "response_time") {
		norm = vals[len(vals)/5]
	}
	if norm == 0 {
		norm = vals[len(vals)*3/4]
	}
	const step = 5 * 60 * 1000
	var n atomic.Int64
	ch := make(chan []exported)
	var wg sync.WaitGroup
	for w := 0; w < par; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range ch {
				var b bytes.Buffer
				enc := json.NewEncoder(&b)
				for _, s := range batch {
					end := s.Timestamps[0] - s.Timestamps[0]%step - step
					start := end - days.Milliseconds()
					h := fnv.New64a()
					io.WriteString(h, fmt.Sprint(s.Metric))
					seed := h.Sum64()
					out := exported{Metric: s.Metric}
					for t := start; t <= end; t += step {
						// A daily wave and a little noise around the normal level.
						day := 1 + 0.25*math.Sin(float64(t%86400000)/86400000*2*math.Pi)
						x := float64((seed^uint64(t)*0x9E3779B97F4A7C15)>>11) / float64(1<<53)
						out.Timestamps = append(out.Timestamps, t)
						out.Values = append(out.Values, math.Round(norm*day*(0.7+0.6*x)*1000)/1000)
					}
					out.Metric["__name__"] = name
					enc.Encode(out)
					n.Add(int64(len(out.Values)))
				}
				r, err := c.Post(vm+"/api/v1/import", "application/json", &b)
				if err != nil {
					log.Printf("import %s: %v", name, err)
					continue
				}
				io.Copy(io.Discard, r.Body)
				r.Body.Close()
			}
		}()
	}
	for i := 0; i < len(series); i += 200 {
		ch <- series[i:min(len(series), i+200)]
	}
	close(ch)
	wg.Wait()
	return n.Load()
}

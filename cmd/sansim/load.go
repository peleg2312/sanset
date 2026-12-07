package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// sansim load: many people using the UI at once. Each virtual user opens a
// page (all of that page's API calls at once, as the UI does), waits a
// moment, and opens the next. At the end it prints, per endpoint, the count,
// errors and p50/p95/p99/max latency. VM and device pages favour slow VMs,
// the ones people open on a bad day.
//
//	sansim load -api http://127.0.0.1:18100 -users 50 -for 3m
func runLoad(args []string) {
	fs := flag.NewFlagSet("load", flag.ExitOnError)
	api := fs.String("api", "http://127.0.0.1:18100", "SANset API")
	users := fs.Int("users", 50, "people at once")
	dur := fs.Duration("for", 3*time.Minute, "how long")
	think := fs.Duration("think", time.Second, "average pause between pages")
	cold := fs.Bool("cold", false, "add a random nonce to cacheable list filters (defeats answer caches)")
	out := fs.String("json", "", "also write the results as JSON to this file")
	fs.Parse(args)
	c := &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 512}}

	get := func(path string, v any) error {
		r, err := c.Get(*api + path)
		if err != nil {
			return err
		}
		defer r.Body.Close()
		if r.StatusCode != 200 {
			b, _ := io.ReadAll(r.Body)
			return fmt.Errorf("%s: %d %s", path, r.StatusCode, b)
		}
		return json.NewDecoder(r.Body).Decode(v)
	}
	// What to open: the slowest VMs, some others, devices, switches, hosts.
	var vms struct {
		Rows []struct{ VC, Name string } `json:"rows"`
	}
	if err := get("/api/vms?sort=-lat&limit=500", &vms); err != nil {
		log.Fatal(err)
	}
	var other struct {
		Rows []struct{ VC, Name string } `json:"rows"`
	}
	get("/api/vms?offset=10000&limit=500", &other)
	var luns struct {
		Rows []struct{ NAA string } `json:"rows"`
	}
	get("/api/luns?limit=500&offset=5000", &luns)
	var hosts struct {
		Rows []struct{ VC, Name string } `json:"rows"`
	}
	get("/api/hosts?limit=200&offset=300", &hosts)
	var fab []struct{ Name, Fabric string }
	var fabAny any
	get("/api/fabric", &fabAny)
	b, _ := json.Marshal(fabAny)
	var fabWrap struct {
		Switches []struct{ Name, Fabric string } `json:"switches"`
	}
	if json.Unmarshal(b, &fabWrap) == nil {
		fab = fabWrap.Switches
	}
	log.Printf("load: %d slow VMs, %d other VMs, %d LUNs, %d hosts, %d switches", len(vms.Rows), len(other.Rows), len(luns.Rows), len(hosts.Rows), len(fab))
	if len(vms.Rows) == 0 { // no latency now (an Aria outage): any VMs
		vms = other
	}
	if len(vms.Rows) == 0 || len(luns.Rows) == 0 {
		log.Fatal("load: the API has no VMs or LUNs yet")
	}
	e := url.PathEscape
	pick := func(r *rand.Rand) (string, string) {
		if r.IntN(4) > 0 || len(other.Rows) == 0 {
			v := vms.Rows[r.IntN(len(vms.Rows))]
			return v.VC, v.Name
		}
		v := other.Rows[r.IntN(len(other.Rows))]
		return v.VC, v.Name
	}
	nonce := func(r *rand.Rand) string {
		if *cold {
			return fmt.Sprintf("&q=%d", r.IntN(9))
		}
		return ""
	}
	type page struct {
		name   string
		weight int
		calls  func(r *rand.Rand) []string
	}
	pages := []page{
		{"home", 6, func(r *rand.Rand) []string {
			return []string{"/api/summary", "/api/estate", "/api/insights", "/api/changes?since=24h&limit=6", "/api/sources"}
		}},
		{"vm", 14, func(r *rand.Rand) []string {
			vc, n := pick(r)
			p := "/api/vms/" + e(vc) + "/" + e(n)
			return []string{p, p + "/latency?range=24h", p + "/hops", p + "/diagnosis"}
		}},
		{"vms-sorted", 6, func(r *rand.Rand) []string {
			s := []string{"-lat", "-rlat", "-iops", "name"}[r.IntN(4)]
			return []string{fmt.Sprintf("/api/vms?sort=%s&offset=%d&limit=50%s", s, 50*r.IntN(40), nonce(r)), "/api/clusters"}
		}},
		{"vms-problems", 3, func(r *rand.Rand) []string {
			return []string{fmt.Sprintf("/api/vms?problems=1&sort=-lat&offset=%d&limit=50", 50*r.IntN(20))}
		}},
		{"luns", 4, func(r *rand.Rand) []string {
			s := []string{"-lat", "-iops", "", "size"}[r.IntN(4)]
			slow := []string{"", "&slow=1"}[r.IntN(2)]
			return []string{fmt.Sprintf("/api/luns?sort=%s%s&offset=%d&limit=50%s", s, slow, 50*r.IntN(20), nonce(r))}
		}},
		{"device", 5, func(r *rand.Rand) []string {
			n := e(luns.Rows[r.IntN(len(luns.Rows))].NAA)
			return []string{"/api/luns/" + n, "/api/luns/" + n + "/device-latency", "/api/luns/" + n + "/health"}
		}},
		{"host", 2, func(r *rand.Rand) []string {
			if len(hosts.Rows) == 0 {
				return []string{"/api/hosts?limit=50"}
			}
			h := hosts.Rows[r.IntN(len(hosts.Rows))]
			return []string{"/api/hosts/" + e(h.VC) + "/" + e(h.Name)}
		}},
		{"search", 4, func(r *rand.Rand) []string {
			q := []string{"vm0", fmt.Sprintf("vm%05d", 1+r.IntN(36000)), "esx-r0", "naa.6000", "SG_", "pvc-1", "mds-a"}[r.IntN(7)]
			return []string{"/api/search?limit=12&q=" + url.QueryEscape(q)}
		}},
		{"fabric", 3, func(r *rand.Rand) []string {
			c := []string{"/api/fabric", "/api/fabric/health"}
			if len(fab) > 0 {
				c = append(c, "/api/fabric/"+e(fab[r.IntN(len(fab))].Name))
			}
			return c
		}},
		{"flows", 2, func(r *rand.Rand) []string {
			show := []string{"slow", "all", "fabric"}[r.IntN(3)]
			return []string{fmt.Sprintf("/api/flows?show=%s&range=1h&offset=0&limit=50", show)}
		}},
		{"heatmap", 3, func(r *rand.Rand) []string {
			pl := []string{"", "powermax", "powerflex", "netapp", "vm"}[r.IntN(5)]
			rg := []string{"1h", "24h", "7d"}[r.IntN(3)]
			return []string{fmt.Sprintf("/api/heatmap?platform=%s&range=%s&limit=15", pl, rg)}
		}},
		{"neighbours", 3, func(r *rand.Rand) []string { return []string{"/api/neighbours"} }},
		{"impact", 2, func(r *rand.Rand) []string {
			if len(fab) > 0 && r.IntN(2) == 0 {
				return []string{"/api/impact?kind=switch&limit=15&value=" + url.QueryEscape(fab[r.IntN(len(fab))].Name)}
			}
			return []string{"/api/impact?kind=fabric&limit=15&value=" + []string{"A", "B"}[r.IntN(2)]}
		}},
		{"capacity", 2, func(r *rand.Rand) []string {
			return []string{"/api/capacity?window=30d", "/api/capacity/summary", "/api/capacity/owners?limit=50"}
		}},
		{"reclaim", 1, func(r *rand.Rand) []string {
			return []string{"/api/reclaim?limit=50", "/api/reclaim/netapp?limit=50"}
		}},
		{"checks", 1, func(r *rand.Rand) []string { return []string{"/api/checks", "/api/changes?limit=50"} }},
		{"ocp", 2, func(r *rand.Rand) []string {
			return []string{"/api/ocp", fmt.Sprintf("/api/ocp/pvs?sort=-lat&offset=%d&limit=50", 50*r.IntN(10))}
		}},
	}
	tot := 0
	for _, p := range pages {
		tot += p.weight
	}
	type sample struct {
		d   time.Duration
		err bool
	}
	var mu sync.Mutex
	res := map[string][]sample{}
	errs := map[string]string{}
	key := func(path string) string { // the endpoint, without ids and query
		p, _, _ := strings.Cut(path, "?")
		parts := strings.Split(p, "/")
		switch {
		case strings.HasPrefix(p, "/api/vms/") && len(parts) >= 5:
			p = "/api/vms/{vm}" + strings.TrimPrefix(strings.Join(parts[5:], "/"), "")
			if len(parts) > 5 {
				p = "/api/vms/{vm}/" + strings.Join(parts[5:], "/")
			}
		case strings.HasPrefix(p, "/api/luns/"):
			p = "/api/luns/{naa}"
			if len(parts) > 4 {
				p += "/" + parts[4]
			}
		case strings.HasPrefix(p, "/api/hosts/"):
			p = "/api/hosts/{host}"
		case strings.HasPrefix(p, "/api/fabric/") && parts[3] != "health":
			p = "/api/fabric/{switch}"
		}
		if strings.Contains(path, "sort=-") && (strings.HasPrefix(p, "/api/vms") || strings.HasPrefix(p, "/api/luns")) {
			p += " (metric sort)"
		}
		if strings.HasPrefix(p, "/api/heatmap") {
			q, _ := url.ParseQuery(strings.SplitN(path, "?", 2)[1])
			p += " " + q.Get("range")
		}
		return p
	}
	deadline := time.Now().Add(*dur)
	var wg sync.WaitGroup
	t0 := time.Now()
	for u := 0; u < *users; u++ {
		wg.Add(1)
		go func(u int) {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(u), 99))
			time.Sleep(time.Duration(r.IntN(int(*think/time.Millisecond)+1)) * time.Millisecond)
			for time.Now().Before(deadline) {
				n := r.IntN(tot)
				var p page
				for _, p = range pages {
					if n -= p.weight; n < 0 {
						break
					}
				}
				var cw sync.WaitGroup
				for _, path := range p.calls(r) {
					cw.Add(1)
					go func(path string) {
						defer cw.Done()
						s := time.Now()
						resp, err := c.Get(*api + path)
						bad := err != nil
						msg := ""
						if err == nil {
							_, err = io.Copy(io.Discard, resp.Body)
							resp.Body.Close()
							bad = err != nil || resp.StatusCode >= 500 || resp.StatusCode == 429
							if bad {
								msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
							}
						} else {
							msg = err.Error()
						}
						k := key(path)
						mu.Lock()
						res[k] = append(res[k], sample{time.Since(s), bad})
						if bad {
							errs[k] = msg
						}
						mu.Unlock()
					}(path)
				}
				cw.Wait()
				time.Sleep(time.Duration(r.ExpFloat64() * float64(*think)))
			}
		}(u)
	}
	wg.Wait()
	el := time.Since(t0)
	type row struct {
		Endpoint           string
		N, Errors          int
		P50, P95, P99, Max float64 // ms
		LastError          string  `json:",omitempty"`
	}
	var rows []row
	all := 0
	for k, ss := range res {
		ds := make([]float64, len(ss))
		ne := 0
		for i, s := range ss {
			ds[i] = float64(s.d.Microseconds()) / 1000
			if s.err {
				ne++
			}
		}
		sort.Float64s(ds)
		q := func(p float64) float64 { return ds[min(len(ds)-1, int(p*float64(len(ds))))] }
		rows = append(rows, row{k, len(ss), ne, q(0.5), q(0.95), q(0.99), ds[len(ds)-1], errs[k]})
		all += len(ss)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].P95 > rows[j].P95 })
	fmt.Printf("%d users, %v, %d requests, %.0f req/s\n\n", *users, el.Round(time.Second), all, float64(all)/el.Seconds())
	fmt.Printf("| Endpoint | Requests | Errors | p50 ms | p95 ms | p99 ms | max ms |\n| --- | --: | --: | --: | --: | --: | --: |\n")
	for _, r := range rows {
		fmt.Printf("| %s | %d | %d | %.0f | %.0f | %.0f | %.0f |\n", r.Endpoint, r.N, r.Errors, r.P50, r.P95, r.P99, r.Max)
	}
	for _, r := range rows {
		if r.LastError != "" {
			fmt.Printf("\n%s: %s", r.Endpoint, r.LastError)
		}
	}
	fmt.Println()
	if *out != "" {
		b, _ := json.MarshalIndent(rows, "", " ")
		os.WriteFile(*out, b, 0o644)
	}
}

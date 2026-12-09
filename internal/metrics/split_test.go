package metrics

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// names are n VM FQDNs, quoted as the API's metricRE does.
func longRE(n int) (string, []string) {
	var names, q []string
	for i := 0; i < n; i++ {
		v := fmt.Sprintf("prd-app-%04d.dc1.corp.example.com", i)
		names = append(names, v)
		q = append(q, regexp.QuoteMeta(v))
	}
	return strconv.Quote(strings.Join(q, "|")), names
}

func TestSplitQuery(t *testing.T) {
	re, names := longRE(500)
	vcRE := strconv.Quote("vc01|vc02|")
	cases := []struct {
		name  string
		q     string
		split bool
	}{
		{"by keeps vm", "max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms{vc=~" + vcRE + ",vm=~" + re + "}[28d]))", true},
		{"no aggregation", "sanset_vm_write_latency_ms{vm=~" + re + "}", true},
		{"twice, same list", "max by (vm) (a{vm=~" + re + "}) / max by (vm) (b{vm=~" + re + "})", true},
		{"28-day normal (and)", "(max by (vc, vm) (quantile_over_time(0.5, m{vc=~" + vcRE + ",vm=~" + re + "}[28d]))) and (max by (vc, vm) (count_over_time(m{vc=~" + vcRE + ",vm=~" + re + "}[1d] offset 72h)))", true},
		{"sum without by", "sum(sanset_vm_write_iops{vm=~" + re + "})", false},
		{"by other label", "max by (vc) (sanset_vm_write_iops{vm=~" + re + "})", false},
		{"without", "max without (vm) (sanset_vm_write_iops{vm=~" + re + "})", false},
		{"trailing by", "max(sanset_vm_write_iops{vm=~" + re + "}) by (vm)", false},
		{"short", "max by (vm) (x{vm=~\"a|b\"})", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parts := splitQuery(c.q, DefaultMaxQueryLen)
			if !c.split {
				if len(parts) != 1 || parts[0] != c.q {
					t.Fatalf("cut a query that cannot be cut: %d parts", len(parts))
				}
				return
			}
			if len(parts) < 2 {
				t.Fatalf("len %d not cut", len(c.q))
			}
			// Every name is in exactly one part; every part fits.
			seen := map[string]int{}
			for _, p := range parts {
				if len(p) > DefaultMaxQueryLen {
					t.Fatalf("part of %d bytes", len(p))
				}
				for _, m := range regexMatchers(p) {
					if m.label != "vm" {
						continue
					}
					re, err := strconv.Unquote(m.lit)
					if err != nil {
						t.Fatal(err)
					}
					rx := regexp.MustCompile("^(?:" + re + ")$")
					for _, n := range names {
						if rx.MatchString(n) {
							seen[n]++
						}
					}
					break
				}
			}
			for _, n := range names {
				if seen[n] != 1 {
					t.Fatalf("%s in %d parts", n, seen[n])
				}
			}
		})
	}
}

func TestSplitQueryFlagPrefix(t *testing.T) {
	var hx []string
	for i := 0; i < 1000; i++ {
		hx = append(hx, fmt.Sprintf("%024x", i))
	}
	q := "max by (cluster, serial_hex) (last_over_time(lun_labels{serial_hex=~\"(?i)" + strings.Join(hx, "|") + "\"}[2h]))"
	parts := splitQuery(q, DefaultMaxQueryLen)
	if len(parts) < 2 {
		t.Fatal("not cut")
	}
	for _, p := range parts {
		if !strings.Contains(p, `serial_hex=~"(?i)`) {
			t.Fatalf("part lost the (?i) flag: %.80s", p)
		}
	}
}

// A VictoriaMetrics with the default -search.maxQueryLen: the long query
// of 500 VM names is answered in parts, not refused.
func TestQueryRangeLongQuery(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.FormValue("query")
		if len(q) > 16384 {
			w.WriteHeader(422)
			fmt.Fprintf(w, `{"status":"error","errorType":"422","error":"too long query; got %d bytes; mustn't exceed -search.maxQueryLen=16384 bytes"}`, len(q))
			return
		}
		ms := regexMatchers(q)
		re, _ := strconv.Unquote(ms[len(ms)-1].lit)
		var res []string
		for _, n := range strings.Split(re, "|") {
			res = append(res, fmt.Sprintf(`{"metric":{"vm":%q},"values":[[1,"1"]]}`, strings.ReplaceAll(n, `\`, "")))
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer srv.Close()
	re, names := longRE(500)
	c := &VMClient{URL: srv.URL}
	s, err := c.QueryRange(context.Background(), "max by (vc, vm) (sanset_vm_write_latency_ms{vm=~"+re+"})", time.Unix(0, 0), time.Unix(0, 0), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != len(names) || calls < 2 {
		t.Fatalf("%d series in %d calls, want %d", len(s), calls, len(names))
	}
}

// Answers that are not JSON: vmauth's plain-text refusals and a proxy's
// HTML page. The page shows the reason, not "invalid character".
func TestQueryRangeNotJSON(t *testing.T) {
	cases := []struct {
		code int
		body string
		want string
	}{
		{400, "missing route for \"/api/v1/query_range\"\n", "missing route"},
		{200, "<html><head><title>Sign in</title></head></html>", "web page"},
		{502, "<html><body><h1>502 Bad Gateway</h1></body></html>", "HTTP 502"},
		{500, "", "empty answer"},
		{422, `{"status":"error","error":"cannot select more than -search.maxSamplesPerQuery=1000000000 samples"}`, "maxSamplesPerQuery"},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
			_, _ = w.Write([]byte(c.body))
		}))
		_, err := (&VMClient{URL: srv.URL}).QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Minute)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "invalid character") {
			t.Fatalf("%d %q: err %v, want %q", c.code, c.body, err, c.want)
		}
	}
}

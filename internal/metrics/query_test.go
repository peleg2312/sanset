package metrics

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPointsDecode(t *testing.T) {
	for _, tc := range []struct {
		in     string
		want   [][2]float64
		failed bool
	}{
		{`[[1765087500,"2.5"],[1765087800,"3"]]`, [][2]float64{{1765087500, 2.5}, {1765087800, 3}}, false},
		{` [ [ 1.25 , "3" ] , [2,"4"] ] `, [][2]float64{{1.25, 3}, {2, 4}}, false},
		{`[[1,"x"],[2,5],[3,"-1"]]`, [][2]float64{{3, -1}}, false}, // unparsable values are skipped
		{`[]`, [][2]float64{}, false},
		{`[[1,"+Inf"]]`, [][2]float64{{1, math.Inf(1)}}, false},
		{`[[1]]`, nil, true},
		{`[[1,"2"] [3,"4"]]`, nil, true},
		{`{"a":1}`, nil, true},
	} {
		var p points
		err := json.Unmarshal([]byte(tc.in), &p)
		if (err != nil) != tc.failed {
			t.Errorf("%s: err %v", tc.in, err)
			continue
		}
		if !tc.failed && !reflect.DeepEqual([][2]float64(p), tc.want) {
			t.Errorf("%s: got %v, want %v", tc.in, p, tc.want)
		}
	}
	var nan points
	if err := json.Unmarshal([]byte(`[[1,"NaN"]]`), &nan); err != nil || len(nan) != 1 || !math.IsNaN(nan[0][1]) {
		t.Errorf("NaN: %v %v", nan, err)
	}
}

func TestQueryRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[
{"metric":{"vm":"a"},"values":[[100,"1.5"],[400,"bad"],[700,"2"]]},
{"metric":{"vm":"b"},"values":[]}]}}`))
	}))
	defer srv.Close()
	got, err := (&VMClient{URL: srv.URL}).QueryRange(context.Background(), "q", time.Unix(0, 0), time.Unix(700, 0), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Labels["vm"] != "a" || len(got[0].Points) != 2 || got[0].Points[1] != [2]float64{700, 2} || len(got[1].Points) != 0 {
		t.Fatalf("%+v", got)
	}
}

// Queries go out as a POST form (a long VM regex would not fit a URL) with
// VictoriaMetrics' timeout set to what is left of the context deadline.
func TestQueryRangePostForm(t *testing.T) {
	type got struct {
		method, ctype, rawQuery string
		form                    map[string]string
	}
	var g got
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		g = got{method: r.Method, ctype: r.Header.Get("Content-Type"), rawQuery: r.URL.RawQuery, form: map[string]string{}}
		for _, k := range []string{"query", "start", "end", "step", "timeout"} {
			g.form[k] = r.PostForm.Get(k)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}))
	defer srv.Close()
	long := `sanset_vm_write_iops{vm=~"` + strings.Repeat("vm-name-0123456789|", 800) + `x"}`
	for _, tc := range []struct {
		name    string
		timeout time.Duration // 0: no deadline on the context
		want    []string      // acceptable timeout values
	}{
		{"no deadline uses the default", 0, []string{"30s", "29s"}},
		{"deadline in minutes", 3 * time.Minute, []string{"180s", "179s"}},
		{"sub-second deadline is at least 1s", 500 * time.Millisecond, []string{"1s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			c := &VMClient{URL: srv.URL}
			if _, err := c.QueryRange(ctx, long, time.Unix(100, 0), time.Unix(200, 0), time.Minute); err != nil {
				t.Fatal(err)
			}
			if g.method != http.MethodPost || g.ctype != "application/x-www-form-urlencoded" || g.rawQuery != "" {
				t.Fatalf("method %s type %q url query %q", g.method, g.ctype, g.rawQuery)
			}
			if g.form["query"] != long || g.form["start"] != "100" || g.form["end"] != "200" || g.form["step"] != "60s" {
				t.Fatalf("form %v", g.form)
			}
			if !slices.Contains(tc.want, g.form["timeout"]) {
				t.Fatalf("timeout %q, want one of %v", g.form["timeout"], tc.want)
			}
		})
	}
}

func TestQueryTimeout(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, tc := range []struct {
		left time.Duration
		want string
	}{
		{3 * time.Minute, "180s"},
		{29*time.Second + 900*time.Millisecond, "29s"},
		{999 * time.Millisecond, "1s"},
		{-time.Second, "1s"},
	} {
		ctx, cancel := context.WithDeadline(context.Background(), now.Add(tc.left))
		if got := queryTimeout(ctx, now); got != tc.want {
			t.Errorf("%v left: got %s, want %s", tc.left, got, tc.want)
		}
		cancel()
	}
}

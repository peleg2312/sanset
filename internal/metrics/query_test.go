package metrics

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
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

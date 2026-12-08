package collector

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// An array two Unisphere servers see is stored under the first by name.
// When that one has no device data (not registered for performance on the
// array) or fails, the device page's live read asks the other one.
func TestDeviceLatencyFallsBackToOtherUnisphere(t *testing.T) {
	pt := []unisphere.DevicePoint{{Time: time.Unix(0, 0), Values: map[string]float64{"ResponseTime": 1}}}
	for _, tc := range []struct {
		name    string
		answers map[string][]unisphere.DevicePoint
		errs    map[string]error
		want    string // source that answers; "" = the first's empty answer
		wantErr bool
	}{
		{"first has data", map[string][]unisphere.DevicePoint{"u1": pt, "u2": pt}, nil, "u1", false},
		{"first empty, second has data", map[string][]unisphere.DevicePoint{"u2": pt}, nil, "u2", false},
		{"first fails, second has data", map[string][]unisphere.DevicePoint{"u2": pt}, map[string]error{"u1": errors.New("400 not registered")}, "u2", false},
		{"all empty", nil, nil, "u1", false},
		{"all fail: first's error", nil, map[string]error{"u1": errors.New("a"), "u2": errors.New("b")}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			s, err := deviceFallback([]string{"u1", "u2"}, func(n string) ([]unisphere.DevicePoint, error) {
				asked = append(asked, n)
				return tc.answers[n], tc.errs[n]
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v", err)
			}
			if tc.wantErr {
				if err.Error() != "a" {
					t.Fatalf("want the first source's error, got %v", err)
				}
				return
			}
			if s.Unisphere != tc.want {
				t.Fatalf("answered by %q, want %q (asked %v)", s.Unisphere, tc.want, asked)
			}
			if tc.want == "u1" && len(tc.answers["u1"]) > 0 && len(asked) != 1 {
				t.Fatalf("asked %v; the first answer had data", asked)
			}
		})
	}
}

// pmaxOrder: the named source first, then the others that read the array
// (or have not read their inventory yet), skipping those that do not have it.
func TestPmaxOrder(t *testing.T) {
	var o ondemand
	has := func(arrays ...string) func(string) (bool, bool) {
		return func(a string) (bool, bool) {
			for _, x := range arrays {
				if x == a {
					return true, true
				}
			}
			return false, true
		}
	}
	o.setPMax("u3", nil, has("A"))
	o.setPMax("u1", nil, has("A"))
	o.setPMax("u2", nil, has("B"))
	o.setPMax("u4", nil, func(string) (bool, bool) { return false, false }) // no inventory yet
	// nil clients are fine here: pmaxOrder only reads names.
	got := o.pmaxOrder("u3", "A")
	want := []string{"u3", "u1", "u4"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if got := o.pmaxOrder("gone", "B"); len(got) != 2 || got[0] != "u2" || got[1] != "u4" {
		t.Fatalf("unknown primary: got %v", got)
	}
}

// End to end through the collector's handler with two Unisphere servers:
// the first answers an empty result list, the second has the device.
func TestDeviceHandlerFallback(t *testing.T) {
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"resultList":{"result":[]}}`))
	}))
	defer empty.Close()
	full := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"resultList":{"result":[{"timestamp":1700000000000,"ResponseTime":2.5}]}}`))
	}))
	defer full.Close()
	t.Setenv("UPW", "x")
	c := &Collector{}
	for _, s := range []struct{ name, url string }{{"unisphere-1", empty.URL}, {"unisphere-2", full.URL}} {
		cl, err := unisphere.New(testSource(s.name, s.url), nil)
		if err != nil {
			t.Fatal(err)
		}
		c.od.setPMax(s.name, cl, func(string) (bool, bool) { return true, true })
	}
	rec := httptest.NewRecorder()
	c.device(rec, httptest.NewRequest("GET", "/ondemand/powermax/device?source=unisphere-1&array=000120000001&device=00ABC", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d %s", rec.Code, rec.Body)
	}
	var out DeviceSeries
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Unisphere != "unisphere-2" || len(out.Points) != 1 || out.Device != "00ABC" {
		t.Fatalf("got %+v", out)
	}
}

func testSource(name, url string) config.Source {
	return config.Source{Name: name, Type: config.TypeUnisphere, URL: url, Username: "ro", PasswordEnv: "UPW"}
}

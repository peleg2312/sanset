package sim

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// unisphere-paging and unisphere-strict-select change the fake answers.
func TestUnisphereInvFaults3(t *testing.T) {
	get := func(e *Estate, path string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		e.Unisphere(0).ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	first := func(e *Estate) string {
		for a := range e.ArrayIDs {
			if a%e.Scale.Unispheres == 0 {
				return e.ArrayIDs[a]
			}
		}
		return ""
	}
	t.Run(FaultUniPaging, func(t *testing.T) {
		e := New(Small, 1)
		if err := e.SetFaults(FaultUniPaging); err != nil {
			t.Fatal(err)
		}
		a := first(e)
		for _, obj := range []string{"volumes", "storage-groups", "masking-views"} {
			path := "/univmax/rest/v1/systems/" + a + "/" + obj + "?select=id"
			total, seen, tok := -1, 0, ""
			for pages := 0; ; pages++ {
				p := path
				if tok != "" {
					p += "&resume_token=" + tok
				}
				code, b := get(e, p)
				var ans map[string]json.RawMessage
				if code != 200 || json.Unmarshal([]byte(b), &ans) != nil {
					t.Fatalf("%s: %d %.200s", obj, code, b)
				}
				var pg struct {
					Token     string `json:"resume_token"`
					Total     int    `json:"total_instances"`
					Remaining int    `json:"remaining_instances"`
				}
				json.Unmarshal(ans["paging"], &pg)
				for k, v := range ans {
					var l []any
					if k != "paging" && json.Unmarshal(v, &l) == nil {
						seen += len(l)
					}
				}
				total, tok = pg.Total, pg.Token
				if pages == 0 && pg.Remaining == 0 {
					t.Fatalf("%s: one page only %.200s", obj, b)
				}
				if pg.Remaining == 0 {
					break
				}
			}
			if seen != total || total == 0 {
				t.Errorf("%s: %d of %d objects over the pages", obj, seen, total)
			}
		}
	})
	t.Run(FaultUniStrictSelect, func(t *testing.T) {
		e := New(Small, 1)
		if err := e.SetFaults(FaultUniStrictSelect); err != nil {
			t.Fatal(err)
		}
		a := first(e)
		code, b := get(e, "/univmax/rest/v1/systems/"+a+"/volumes?select=id,allocated_percent")
		if code != 400 || !strings.Contains(b, `"httpStatusCode":400`) {
			t.Errorf("allocated_percent: %d %.200s", code, b)
		}
		code, b = get(e, "/univmax/rest/v1/systems/"+a+"/volumes?select=id,effective_wwn,cap_gb,effective_used_capacity_gb")
		if code != 200 || !strings.Contains(b, "effective_used_capacity_gb") || strings.Contains(b, "allocated_percent") || strings.Contains(b, `"storage_groups"`) {
			t.Errorf("vendor attributes: %d %.300s", code, b)
		}
		if code, b = get(e, "/univmax/rest/v1/systems/volumes/metadata"); code != 200 || !strings.Contains(b, `"effective_wwn"`) {
			t.Errorf("metadata: %d %.200s", code, b)
		}
	})
}

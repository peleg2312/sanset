package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type denilInner struct {
	Names []string
	N     *int
}
type denilOuter struct {
	Rows   []denilInner
	Tags   map[string][]string
	Any    any
	When   time.Time
	Raw    []byte
	hidden []string
	Skip   []string `json:"-"`
	Ptr    *denilInner
	Num    float64
}

func TestDenil(t *testing.T) {
	shared := []denilInner{{Names: nil}}
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil slice", []int(nil), `[]`},
		{"nil map", map[string]int(nil), `{}`},
		{"top nil", nil, `null`},
		{"struct nested", denilOuter{Rows: shared, Any: []string(nil), Ptr: &denilInner{}}, `{"Rows":[{"Names":[],"N":null}],"Tags":{},"Any":[],"When":"0001-01-01T00:00:00Z","Raw":null,"Ptr":{"Names":[],"N":null},"Num":0}`},
		{"map of lists", map[string]any{"A": []string(nil), "B": []int{1}, "C": nil}, `{"A":[],"B":[1],"C":null}`},
		{"pointer fields stay null", &denilInner{}, `{"Names":[],"N":null}`},
		{"scalar untouched", 3, `3`},
	}
	for _, c := range cases {
		b, err := json.Marshal(denil(c.in))
		if err != nil || string(b) != c.want {
			t.Errorf("%s: got %s (%v), want %s", c.name, b, err, c.want)
		}
	}
	if shared[0].Names != nil {
		t.Errorf("denil changed its input in place")
	}
}

func TestWriteJSONEmptyListsAreLists(t *testing.T) {
	w := httptest.NewRecorder()
	writeJSON(w, struct{ Errors, Rows []string }{})
	if got := strings.TrimSpace(w.Body.String()); got != `{"Errors":[],"Rows":[]}` {
		t.Errorf("empty lists written as %s", got)
	}
}

func BenchmarkDenil(b *testing.B) {
	rows := make([]denilInner, 20000)
	for i := range rows {
		rows[i] = denilInner{Names: []string{"a"}}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		denil(rows)
	}
}

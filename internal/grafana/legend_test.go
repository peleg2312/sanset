package grafana

import (
	"encoding/json"
	"strings"
	"testing"
)

// The SRP capacity series are labelled array and srp: a legend naming
// {{id}} showed every pool of an array under the same name.
func TestSRPLegendsNameThePool(t *testing.T) {
	var walk func(v any)
	n := 0
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if e, ok := x["expr"].(string); ok && strings.Contains(e, "sanset_powermax_srp_") && strings.Contains(e, "_bytes") {
				n++
				if lf, _ := x["legendFormat"].(string); !strings.Contains(lf, "{{srp}}") || strings.Contains(lf, "{{id}}") {
					t.Errorf("SRP capacity panel legend %q for %s", lf, e)
				}
			}
			for _, y := range x {
				walk(y)
			}
		case []any:
			for _, y := range x {
				walk(y)
			}
		}
	}
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	for p, b := range files {
		if !strings.HasSuffix(p, ".json") {
			continue
		}
		var v any
		if json.Unmarshal(b, &v) == nil {
			walk(v)
		}
	}
	if n == 0 {
		t.Fatal("no SRP capacity panel found")
	}
}

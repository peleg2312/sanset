package aria

import (
	"encoding/json"
	"testing"
)

// One property whose "values" holds a number, a boolean or null must not
// fail the whole 500-host answer: the other properties still read.
func TestPropContentOddValues(t *testing.T) {
	const body = `[
	 {"statKey":"a","values":["x"]},
	 {"statKey":"n","values":[5]},
	 {"statKey":"b","values":[true]},
	 {"statKey":"z","values":[null]},
	 {"statKey":{"key":"c"},"values":["y"]}]`
	var ps []propContent
	if err := json.Unmarshal([]byte(body), &ps); err != nil {
		t.Fatalf("answer failed to decode, every host property of the batch is lost: %v", err)
	}
	got := map[string]string{}
	for _, p := range ps {
		if v, ok := p.value(); ok {
			got[p.key()] = v
		}
	}
	if got["a"] != "x" || got["c"] != "y" || got["n"] != "5" || got["b"] != "true" {
		t.Errorf("got %v", got)
	}
}

// The bulk and single properties answers carry {"name","value"}; one number
// must not fail the whole batch, and string values stay as sent.
func TestPropertyListOddValues(t *testing.T) {
	var resp struct {
		Property []struct {
			Name  string
			Value anyText
		} `json:"property"`
	}
	if err := json.Unmarshal([]byte(`{"property":[{"name":"a","value":"x \"q\" é"},{"name":"n","value":7},{"name":"z","value":null}]}`), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Property[0].Value != `x "q" é` || resp.Property[1].Value != "7" || resp.Property[2].Value != "" {
		t.Errorf("%v", resp.Property)
	}
}

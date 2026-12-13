package unisphere

import (
	"encoding/json"
	"reflect"
	"testing"
)

func decodeAny(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A port group, host group or device with ONE member sent as a single value
// (not a one-element list) must still give that member.
func TestSingleValueWhereListExpected(t *testing.T) {
	pg, ok := parsePortGroup(decodeAny(t, `{"id":"PG1","symmetrixPortKey":{"directorId":"FA-1D","portId":"4"}}`))
	if !ok || !reflect.DeepEqual(pg.Ports, []string{"FA-1D:4"}) {
		t.Errorf("port group with one port object: ok=%v ports=%v", ok, pg.Ports)
	}
	pg, ok = parsePortGroup(decodeAny(t, `{"id":"PG1","ports":"FA-1D:4"}`))
	if !ok || len(pg.Ports) != 1 {
		t.Errorf("port group with one port string: ok=%v ports=%v", ok, pg.Ports)
	}
	ig, ok := parseHostGroup(decodeAny(t, `{"hostGroupId":"HG1","host":{"hostId":"h1","initiator":["10000090fa123456"]}}`), nil)
	if !ok || len(ig.WWPNs) != 1 {
		t.Errorf("host group with one host object: ok=%v wwpns=%v", ok, ig.WWPNs)
	}
	ig, ok = parseHostGroup(decodeAny(t, `{"hostGroupId":"HG1","host_ids":"h1"}`), map[string][]string{"h1": {"10:00:00:90:fa:12:34:56"}})
	if !ok || len(ig.WWPNs) != 1 {
		t.Errorf("host group with one host id string: ok=%v wwpns=%v", ok, ig.WWPNs)
	}
	if got := sgNames("SG1"); !reflect.DeepEqual(got, []string{"SG1"}) {
		t.Errorf("sgNames single string: %v", got)
	}
	if got := sgNames(map[string]any{"id": "SG1"}); !reflect.DeepEqual(got, []string{"SG1"}) {
		t.Errorf("sgNames single object: %v", got)
	}
}

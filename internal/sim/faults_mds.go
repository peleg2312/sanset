package sim

import (
	"bytes"
	"fmt"
	"strings"
)

// MDS fault modes (docs/simulation.md): NX-API answers as real switches
// send them, untidier than the default fake.
const (
	// FaultMDSBadJSON: switch 1 (mds-a02; switch 0 has nxapi-reject) copies a port description into its
	// "show interface" JSON unescaped: a raw tab, a "C:\data" backslash and
	// non-ASCII text. Strict JSON decoding fails the whole answer.
	FaultMDSBadJSON = "mds-bad-json"
	// FaultMDSZoneForms: fabric A's zoneset and device-alias database give
	// pWWNs without colons in upper case ("500009730000A001"), and one more
	// zone, z_fault_forms, has an interface member on a san-port-channel and
	// one given by domain id ("interface fc1/1 domain-id 2": switch 1's
	// port, on every switch's copy of the zoneset).
	FaultMDSZoneForms = "mds-zone-forms"
)

func init() { FaultModes = append(FaultModes, FaultMDSBadJSON, FaultMDSZoneForms) }

// MDSBadDescription is the description FaultMDSBadJSON plants, as the
// switch means it (tab, backslash and all).
const MDSBadDescription = "esx01\tvmhba2 C:\\data Zürich→DC2"

// mdsFaultJSON rewrites switch i's raw JSON answer for FaultMDSBadJSON.
func (e *Estate) mdsFaultJSON(i int, b []byte) []byte {
	if i != 1 || !e.Fault(FaultMDSBadJSON) {
		return b
	}
	// Raw, as NX-OS does it: no escaping at all.
	if bytes.Contains(b, []byte(`"description":""`)) {
		return bytes.Replace(b, []byte(`"description":""`), []byte(`"description":"`+MDSBadDescription+`"`), 1)
	}
	// Full scale: "show interface" is above 1 MB and goes out as XML, where
	// a raw tab is legal. The same untidy text then shows in a small answer
	// ("show version"), an extra key so nothing else changes.
	return bytes.Replace(b, []byte(`"chassis_id":"MDS 9706"`), []byte(`"chassis_id":"MDS 9706","description":"`+MDSBadDescription+`"`), 1)
}

// oddWWN prints a WWN the way some tools and releases do: no colons, upper case.
func oddWWN(s string) string { return strings.ToUpper(strings.ReplaceAll(s, ":", "")) }

// mdsFaultZoneset rewrites the zoneset (or the device-alias database) of
// switch i for FaultMDSZoneForms. Only fabric A.
func (e *Estate) mdsFaultZoneset(i int, body any) any {
	if _, fabric := e.SwitchName(i); fabric != "A" || !e.Fault(FaultMDSZoneForms) {
		return body
	}
	var conv func(v any) any
	conv = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(t))
			for k, x := range t {
				out[k] = conv(x)
				if s, ok := x.(string); ok && (k == "pwwn" || k == "wwn" && t["type"] == "pwwn") {
					out[k] = oddWWN(s)
				}
			}
			return out
		case []any:
			out := make([]any, len(t))
			for k, x := range t {
				out[k] = conv(x)
			}
			return out
		}
		return v
	}
	body = conv(body)
	zs, _ := dig(body, "TABLE_zoneset", "ROW_zoneset").(map[string]any)
	zones, _ := dig(zs, "TABLE_zone", "ROW_zone").([]any)
	if zs == nil || zones == nil {
		return body // the device-alias database: WWNs only
	}
	other := 0
	if e.Scale.Switches/2 > 1 {
		other = 1
	}
	zones = append(zones, map[string]any{"zone_name": "z_fault_forms", "zone_vsan_id": zs["zoneset_vsan_id"],
		"TABLE_zone_member": map[string]any{"ROW_zone_member": []any{
			map[string]any{"type": "interface", "intf_port_ch": "san-port-channel1", "wwn": e.SwitchWWN(0)},
			// The sim's FCIDs carry domain switch+1 (show flogi database).
			map[string]any{"type": "interface", "intf_fc": portName(0), "domain_id": fmt.Sprint(other + 1)},
		}}})
	zs["TABLE_zone"] = map[string]any{"ROW_zone": zones}
	return body
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

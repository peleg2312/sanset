package api

import (
	"encoding/hex"
	"sort"
	"strings"
	"testing"
)

// A NetApp LUN is found by serial_hex, else by the raw 12-character serial
// label (a custom Harvest template with only "serial"); the second query
// asks only for the serials the first did not find, with the raw serial
// regex-quoted (serials hold ?, +, / ...).
func TestLunLabelsBySerial(t *testing.T) {
	rawB := "wtP9x?PWlb5E"
	a, b := "77745e4d4c4a6c4a5a4a5a41", hex.EncodeToString([]byte(rawB))
	series := []map[string]string{
		{"cluster": "c1", "svm": "s", "volume": "v", "lun": "l1", "serial_hex": strings.ToUpper(a)},
		{"cluster": "c2", "svm": "s", "volume": "v", "lun": "l2", "serial": rawB},
	}
	var asked []string
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		asked = append(asked, q)
		out := map[string]float64{}
		for _, l := range series {
			if strings.Contains(q, "serial_hex=~") && l["serial_hex"] != "" && strings.Contains(strings.ToLower(q), strings.ToLower(l["serial_hex"])) {
				out[key(l)] = 1
			}
			if strings.Contains(q, `serial_hex="",serial=~`) && l["serial_hex"] == "" && strings.Contains(q, `wtP9x\\?PWlb5E`) {
				out[key(l)] = 1
			}
		}
		return out
	}
	got := lunLabelsBySerial(try, []string{a, strings.ToUpper(b), b}, "cluster", "svm", "volume", "lun")
	sort.Slice(got, func(i, j int) bool { return got[i]["lun"] < got[j]["lun"] })
	if len(got) != 2 || got[0]["serial_hex"] != a || got[0]["cluster"] != "c1" || got[1]["serial_hex"] != b || got[1]["cluster"] != "c2" {
		t.Fatalf("got %v (asked %q)", got, asked)
	}
	if len(asked) != 2 || strings.Contains(asked[1], "wtP9x") == false || strings.Contains(asked[1], string(must(hex.DecodeString(a)))) {
		t.Fatalf("second query must ask only the missing serial: %q", asked)
	}
	// Everything found by serial_hex: one query.
	asked = nil
	if got := lunLabelsBySerial(try, []string{a}, "cluster", "svm", "volume", "lun"); len(got) != 1 || len(asked) != 1 {
		t.Fatalf("got %v asked %q", got, asked)
	}
	if got := lunLabelsBySerial(try, nil, "cluster"); got != nil {
		t.Fatal("no serials, no query")
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// A serial that is not hex (a device id read oddly) is left out instead of
// breaking the query for every other LUN with its quote.
func TestLunLabelsBySerialNotHex(t *testing.T) {
	var asked []string
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		asked = append(asked, q)
		return nil
	}
	lunLabelsBySerial(try, []string{`77745e4d4c4a6c4a5a4a5a41`, `bad"serial\x`}, "cluster")
	if len(asked) == 0 || strings.Contains(asked[0], "bad") {
		t.Fatalf("asked %q", asked)
	}
	asked = nil
	if lunLabelsBySerial(try, []string{"N/A"}, "cluster"); len(asked) != 0 {
		t.Fatalf("asked %q", asked)
	}
}

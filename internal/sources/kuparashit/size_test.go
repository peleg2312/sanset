package kuparashit

import (
	"strings"
	"testing"
)

func TestParseSize(t *testing.T) {
	const (
		ki = int64(1) << 10
		gi = int64(1) << 30
		ti = int64(1) << 40
	)
	for _, c := range []struct {
		in   string
		want int64
		bad  bool
	}{
		{`1099511627776`, ti, false},
		{`1.5e3`, 1500, false},
		{`"2199023255552"`, 2 * ti, false},
		{`"1.65TB"`, 1814194185830, false}, // the site's value: 1.65 x 2^40
		{`"1.65 TB"`, 1814194185830, false},
		{`"1.65tb"`, 1814194185830, false},
		{`"2TiB"`, 2 * ti, false},
		{`"800 GB"`, 800 * gi, false},
		{`"800G"`, 800 * gi, false},
		{`"512 MB"`, 512 << 20, false},
		{`"4 KB"`, 4 * ki, false},
		{`"1 PB"`, 1 << 50, false},
		{`"100 bytes"`, 100, false},
		{`"1,65TB"`, 1814194185830, false}, // decimal comma
		{`"1,234,567"`, 1234567, false},    // thousands commas
		{`" 2 TB "`, 2 * ti, false},
		{`null`, 0, false},
		{`""`, 0, false},
		{`"n/a"`, 0, true},
		{`"TB"`, 0, true},
		{`"1.65 XB"`, 0, true},
		{`"-1 TB"`, 0, true},
		{`"1.2.3 TB"`, 0, true},
		{`true`, 0, true},
	} {
		got, err := ParseSize([]byte(c.in))
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("ParseSize(%s) = %d, %v; want %d, bad=%v", c.in, got, err, c.want, c.bad)
		}
	}
}

// One unreadable size must not fail the vCenter: the datastore keeps its
// device, its size is 0, and the export says which one.
func TestParseBadSizeKeepsFile(t *testing.T) {
	b := []byte(`{"vc":"FN","esx":{},"vms":{},"ds":{
		"ds1":{"naa":"naa.60000970000197900123533030304141","cluster":"c","size":"1.65TB"},
		"ds2":{"naa":"naa.60000970000197900123533030304142","cluster":"c","size":"lots"},
		"ds3":{"naa":"naa.60000970000197900123533030304143","cluster":"c","size":1024}}}`)
	e, err := Parse(b, "FN")
	if err != nil {
		t.Fatal(err)
	}
	if got := int64(e.DS["ds1"].Size); got != 1814194185830 {
		t.Errorf("ds1 size %d", got)
	}
	if d := e.DS["ds2"]; d.Size != 0 || d.NAA == "" || d.BadSize != `"lots"` {
		t.Errorf("ds2 %+v", d)
	}
	// 1024 with no unit is no datastore's bytes: read as GB, and said.
	if e.DS["ds3"].Size != 1<<40 {
		t.Errorf("ds3 size %d", e.DS["ds3"].Size)
	}
	if len(e.Problems) != 2 || !strings.Contains(e.Problems[1], `ds2="\"lots\""`) || !strings.Contains(e.Problems[0], "read as GB") {
		t.Errorf("problems %q", e.Problems)
	}
}

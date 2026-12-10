package sim

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// mdsBody pulls the body of the one output of an NX-API answer.
func rtMDSBody(t *testing.T, raw []byte) any {
	t.Helper()
	var doc struct {
		Ins struct {
			Outputs struct {
				Output json.RawMessage `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("answer: %v: %.200s", err, raw)
	}
	var o struct {
		Body any `json:"body"`
	}
	if err := json.Unmarshal(doc.Ins.Outputs.Output, &o); err != nil {
		t.Fatalf("output: %v: %.200s", err, doc.Ins.Outputs.Output)
	}
	return o.Body
}

// The JSON and the printed answer of the same command read to the same result.
func TestMDSTextJSONRoundTrip(t *testing.T) {
	e := New(Small, 1)
	h := e.MDS(0)
	for _, cmd := range []string{"show flogi database", "show zoneset active", "show interface transceiver details"} {
		js := rtMDSBody(t, mdsAsk(t, h, "cli_show", cmd))
		tx, ok := rtMDSBody(t, mdsAsk(t, h, "cli_show_ascii", cmd)).(string)
		if !ok || tx == "" {
			t.Errorf("%s: no printed answer", cmd)
			continue
		}
		var a, b any
		switch cmd {
		case "show flogi database":
			a, b = mds.ParseFLOGI(js), mds.ParseFLOGIText(tx)
			if n, has := mds.FLOGITotal(tx); !has || n != len(a.([]mds.Login)) {
				t.Errorf("flogi footer %d %v, rows %d", n, has, len(a.([]mds.Login)))
			}
		case "show zoneset active":
			a, b = mds.ParseZones(js), mds.ParseZonesText(tx)
		default:
			ja, tb := mds.ParseOptics(js), mds.ParseOpticsText(tx)
			if len(ja) != len(tb) {
				t.Errorf("optics: json %d ports, text %d", len(ja), len(tb))
			}
			for p, o := range ja {
				x := tb[p]
				if x == nil || fmt.Sprintf("%.2f %.2f", o.RxDBm, o.TxDBm) != fmt.Sprintf("%.2f %.2f", x.RxDBm, x.TxDBm) {
					t.Errorf("optics %s: json %+v text %+v", p, o, x)
					break
				}
			}
			continue
		}
		if reflect.ValueOf(a).Len() == 0 {
			t.Errorf("%s: JSON side empty, test proves nothing", cmd)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: json and text differ:\n json %.300v\n text %.300v", cmd, a, b)
		}
	}
}
